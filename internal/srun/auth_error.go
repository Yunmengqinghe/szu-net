package srun

import (
	"errors"
	"regexp"
	"strings"
	"time"
)

// 分类来自深大门户 static/themes/pro/js/{Portal,lang}.js。
// 分类和等待时间用于调度，不能根据展示文案决定是否停止监测。
type AuthKind uint8

const (
	Unclassified AuthKind = iota
	InvalidCredentials
	RateLimited
	AccountRestricted
	SessionConflict
	ServiceUnavailable
	ThirdPartyFailure
	ChallengeRejected
)

type AuthError struct {
	Kind         AuthKind
	Code         string
	RetryAfter   time.Duration
	step, reason string
}

func IsRateLimited(err error) bool {
	var auth *AuthError
	return errors.As(err, &auth) && auth.Kind == RateLimited
}

func (e *AuthError) Error() string {
	msg := e.step + "失败：" + e.reason
	if e.Code != "" {
		msg += "（错误码 " + e.Code + "）"
	}
	return msg
}

var portalErrorCode = regexp.MustCompile(`^(E[0-9]{4})($|[:：,，\s])`)

// 只接受独立数字码和已知标识符，绝不向日志传递门户自由文本。
func classify(code string) (AuthKind, string, time.Duration) {
	switch code {
	case "E2553", "E6506", "password_error", "user_password_error":
		return InvalidCredentials, "账号或密码错误", 0
	case "E2531", "E7001", "user_not_found":
		return InvalidCredentials, "用户不存在", 0
	case "E6501", "username_error":
		return InvalidCredentials, "用户名错误", 0
	case "E2532":
		return RateLimited, "认证间隔过短", 10 * time.Second
	case "E2533":
		return RateLimited, "密码错误次数超限", 5 * time.Minute
	case "speed_limit_error", "SpeedLimitError":
		return RateLimited, "认证请求过于频繁", 10 * time.Minute
	case "E6504":
		return RateLimited, "注销后需等待", time.Minute
	case "E6509":
		return RateLimited, "账号资料正在同步", 2 * time.Minute
	case "account_locked":
		return AccountRestricted, "账号已锁定", 0
	case "user_must_modify_password":
		return AccountRestricted, "需要修改密码", 0
	case "E2616", "E6508", "E3004":
		return AccountRestricted, "欠费或余额不足", 0
	case "E2534", "E2536", "E2606", "E2607", "E6520", "E6519":
		return AccountRestricted, "账号、产品或时段受限", 0
	case "E2611", "E2613", "E2614", "E2615", "E2841":
		return AccountRestricted, "设备或地址绑定不匹配", 0
	case "E6516", "E6517", "E3001":
		return AccountRestricted, "流量或时长已用尽", 0
	case "E2621", "E6512":
		return AccountRestricted, "在线数量达到上限", 0
	case "AuthenticationFailErrCode=05", "AuthenticationFailErrCode=16", "UseridError1":
		return AccountRestricted, "学生区账号或套餐不可用", 0
	case "E2620", "E6526", "E6511", "ip_already_online_error":
		return SessionConflict, "账号或 IP 已在线，需核对当前连接", 0
	case "E2901":
		return ThirdPartyFailure, "第三方认证异常", 0
	case "E6523", "E6525", "E3007", "no_response_data_error", "memory_db_error",
		"auth_resault_timeout_err", "the_server_is_not_responding", "srun_portal_server_error",
		"AuthResaultTimeoutErr", "MemoryDbError", "TheServerIsNotResponding", "NoResponseDataError",
		"SrunPortalServerError", "CHALLENGEFailedBASRespondTimeout", "INFOFailedBASRespondTimeout":
		return ServiceUnavailable, "认证服务异常或无响应", 0
	case "vcode_error":
		return ChallengeRejected, "验证码错误", 0
	case "challenge_expire_error", "timestamp_error", "E6522":
		return ChallengeRejected, "认证时间异常", 0
	}
	return Unclassified, "", 0
}

func authFailure(step string, reply map[string]string, username, password string) *AuthError {
	e := &AuthError{step: step, reason: "未知业务结果"}
	// 与门户翻译顺序一致。E2901 后面的 LDAP 提示不能覆盖第三方错误码。
	keys := []string{"ploy_msg", "ecode", "error_msg", "error"}
	// 有些响应把第三方异常或限频标识放在 error，附带信息可能只是通用密码提示。
	if kind, _, _ := classify(reply["error"]); kind == ThirdPartyFailure || kind == RateLimited || kind == AccountRestricted {
		keys[2], keys[3] = keys[3], keys[2]
	}
	for _, key := range keys {
		value := strings.TrimSpace(reply[key])
		// ecode 以数字 0 或 E0000 表示没有错误。
		if value == "" || value == "ok" || value == "0" || strings.HasPrefix(value, "E0000") {
			continue
		}
		if key != "error" {
			e.reason = "门户拒绝认证，请在门户核对账号和认证要求"
		}
		code := value
		match := portalErrorCode.FindStringSubmatch(value)
		if match != nil {
			code = match[1]
		}
		if (key == "error_msg" || key == "ploy_msg") && (strings.Contains(username, code) || strings.Contains(password, code)) {
			continue
		}
		kind, reason, wait := classify(code)
		if reason == "" {
			if match == nil {
				continue
			}
			reason = "门户拒绝认证"
		}
		e.Kind, e.reason, e.RetryAfter = kind, reason, wait
		if !strings.Contains(username, code) && !strings.Contains(password, code) {
			e.Code = code
		}
		return e
	}
	return e
}
