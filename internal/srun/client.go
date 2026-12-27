package srun

import (
	"context"
	"errors"
	"net/url"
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

func (s Session) Matches(username string) bool {
	return s.Username != "" && (username == s.Username || s.domain != "" && username == s.Username+"@"+s.domain)
}

var ErrIPChanged = errors.New("终端 IP 已变化，等待重新查询状态")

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
	challengeFailure := authFailure("获取 challenge", token, username, password)
	if token["error"] != "ok" || challengeFailure.Kind != Unclassified {
		return "", challengeFailure
	}
	if strings.TrimSpace(token["challenge"]) == "" {
		return "", &Failure{Step: "获取 challenge", Reason: "challenge 为空"}
	}
	params, err := loginParams(username, password, ip, token["challenge"])
	if err != nil {
		return "", errors.New("生成认证字段失败")
	}
	reply, err := c.jsonp(ctx, submit, "/cgi-bin/srun_portal", params)
	if err != nil {
		return "", err
	}
	// 已识别的拒绝码与成功字段冲突时，不能将新凭据当作已验证并保存。
	failure := authFailure(submit, reply, username, password)
	if reply["res"] != "ok" || reply["error"] != "" && reply["error"] != "ok" || failure.Kind != Unclassified {
		return "", failure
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
	// 状态查询也可能返回限频，不能将其当作普通未知状态后立即登录。
	if limit := authFailure("查询状态", reply, "", ""); limit.Kind == RateLimited {
		return Session{}, limit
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
	if !session.Matches(username) {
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
	if limit := authFailure(logout, reply, username, ""); limit.Kind == RateLimited {
		return "", limit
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
		if IsRateLimited(err) {
			return "", err
		}
		if err != nil || current.IP != ip {
			break
		}
		if current.State == Offline {
			return LoggedOut, nil
		}
	}
	return "", &Failure{Step: logout, Reason: "未确认当前终端已离线", Submitted: true}
}
