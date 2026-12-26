package srun

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
)

type Result string

const (
	LoggedIn      Result = "登录成功"
	LoggedOut     Result = "注销成功"
	AlreadyOnline Result = "已在线"
)

type State int

const (
	Unknown State = iota
	Online
	Offline
)

type Session struct {
	State                            State
	IP                               string
	Username, domain                 string
	Bytes, Seconds, Balance, Product string
}

var ErrIPChanged = errors.New("终端 IP 已变化，等待重新查询状态")

// 仅提取开头独立的 E 加四位数字，避免把门户回显的请求内容写入日志。
var portalErrorCode = regexp.MustCompile(`^(E[0-9]{4})($|[:：,，\s])`)

// 单次登录传空值，定时重连时核对本轮确认离线的 IP。
func (c *Client) Login(ctx context.Context, username, password, offlineIP string) (Result, error) {
	ip, err := c.ip(ctx)
	if err != nil {
		return "", err
	}
	if offlineIP != "" && ip != offlineIP {
		return "", ErrIPChanged
	}
	q := url.Values{"username": {username}, "ip": {ip}, "callback": {callback}}
	token, err := c.jsonp(ctx, "获取 challenge", "/cgi-bin/get_challenge", q)
	if err != nil {
		return "", err
	}
	if token["error"] == "ok" && strings.TrimSpace(token["challenge"]) == "" {
		return "", &Failure{Step: "获取 challenge", Reason: "challenge 为空"}
	}
	if token["error"] != "ok" {
		return "", errors.New("获取 challenge 失败：门户拒绝或 challenge 为空")
	}
	params, err := loginParams(username, password, ip, token["challenge"])
	if err != nil {
		return "", errors.New("生成认证字段失败")
	}
	reply, err := c.jsonp(ctx, submit, "/cgi-bin/srun_portal", params)
	if err != nil {
		return "", err
	}
	if reply["res"] != "ok" || reply["error"] != "" && reply["error"] != "ok" {
		// 只输出本地文案，门户返回的自由文本可能回显认证参数。
		for _, code := range []string{reply["error"], reply["error_msg"]} {
			switch code {
			case "password_error", "username_error", "user_not_found", "user_password_error", "账号或密码错误", "用户名或密码错误", "密码错误":
				return "", errors.New("账号或密码错误")
			case "account_locked":
				return "", errors.New("提交认证失败：账号已锁定")
			case "user_must_modify_password":
				return "", errors.New("提交认证失败：需要修改密码")
			case "vcode_error":
				return "", errors.New("提交认证失败：验证码错误")
			}
		}
		for _, field := range []string{reply["error"], reply["error_msg"]} {
			match := portalErrorCode.FindStringSubmatch(strings.TrimSpace(field))
			if match != nil && !strings.Contains(username, match[1]) && !strings.Contains(password, match[1]) {
				return "", errors.New("提交认证失败：门户拒绝认证（错误码 " + match[1] + "）")
			}
		}
		if reply["error_msg"] != "" {
			return "", errors.New("提交认证失败：门户拒绝认证，请在门户核对账号和认证要求")
		}
		return "", errors.New("提交认证失败：未知业务结果")
	}
	if reply["suc_msg"] == "ip_already_online_error" {
		return AlreadyOnline, nil
	}
	return LoggedIn, nil
}

func (c *Client) Status(ctx context.Context) (Session, error) {
	ip, err := c.ip(ctx)
	if err != nil {
		return Session{}, err
	}
	q := url.Values{"ip": {ip}, "callback": {callback}}
	reply, err := c.jsonp(ctx, "查询状态", "/cgi-bin/rad_user_info", q)
	if err != nil {
		return Session{}, err
	}
	// 依据深大 Portal.js，只认明确的离线错误码。
	if reply["error"] == "ok" && strings.TrimSpace(reply["user_name"]) != "" {
		return Session{State: Online, IP: ip, Bytes: reply["sum_bytes"], Seconds: reply["sum_seconds"], Balance: reply["user_balance"], Product: reply["products_name"], Username: reply["user_name"], domain: reply["domain"]}, nil
	}
	if reply["error"] == "not_online_error" && reply["user_name"] == "" {
		return Session{State: Offline, IP: ip}, nil
	}
	return Session{}, errors.New("门户状态未知")
}

// Logout 仅走 Portal.js 的普通注销流程，不调用带 unbind 的设备管理接口。
func (c *Client) Logout(ctx context.Context, username string) (Result, error) {
	session, err := c.Status(ctx)
	if err != nil {
		return "", err
	}
	if session.State == Offline {
		return "已离线", nil
	}
	if session.State != Online || session.Username == "" {
		return "", errors.New("状态未知，未提交注销")
	}
	account := session.Username
	if session.domain != "" {
		account += "@" + session.domain
	}
	if username != session.Username && username != account {
		return "", errors.New("在线账号与配置不匹配，未提交注销")
	}
	ip, err := c.ip(ctx)
	if err != nil {
		return "", err
	}
	if session.IP != ip {
		return "", errors.New("终端 IP 已变化，未提交注销")
	}
	params := url.Values{
		"action": {"logout"}, "username": {account}, "ip": {ip},
		"ac_id": {acID}, "callback": {callback},
	}
	reply, err := c.jsonp(ctx, logout, "/cgi-bin/srun_portal", params)
	if err != nil {
		return "", err
	}
	if reply["error"] == "" {
		return "", &Failure{Step: logout, Reason: "缺少门户确认", Submitted: true}
	}
	if reply["error"] != "ok" || reply["res"] != "" && reply["res"] != "ok" {
		return "", errors.New("门户拒绝注销")
	}

	// 门户可能延迟更新。只复查会话，不重复发送注销。
	for range 3 {
		select {
		case <-ctx.Done():
			return "", &Failure{Step: logout, Reason: "复查被取消", Submitted: true}
		case <-time.After(time.Second):
		}
		current, err := c.Status(ctx)
		if err != nil || current.IP != ip {
			break
		}
		if current.State == Offline {
			return LoggedOut, nil
		}
	}
	return "", &Failure{Step: logout, Reason: "未确认当前终端已离线", Submitted: true}
}
