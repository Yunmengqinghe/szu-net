package cli

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type connectivity int

const (
	uncertain connectivity = iota
	reachable
	disconnected
)

type monitor struct {
	health      connectivity
	reconnect   *slog.Logger
	session     srun.Session
	changed     func() bool
	cfg         config.Config
	client      Client
	log         *slog.Logger
	probe       func(context.Context, config.Config) bool
	backoff     time.Duration // 仅按本周期失败次数递增
	delay       time.Duration // 面板显示的实际周期内等待
	paused      bool
	failures    int
	cycleStart  time.Time
	authAfter   time.Time // 门户限制在周期切换和配置重载时仍然有效
	lastSuccess time.Time
	lastIssue   string
}

func (m *monitor) resetFailures() {
	m.backoff, m.delay, m.failures = 0, 0, 0
	m.cycleStart = time.Time{}
}

// 周期末预留一次门户请求的超时时间，最长为周期的 10%。
func (m *monitor) retryDeadline() time.Time {
	return m.cycleStart.Add(m.cfg.Interval - min(m.cfg.Timeout, m.cfg.Interval/10))
}

// 退避和门户限频分别计时。周期边界只安排一次检查，不解除限频。
func (m *monitor) nextRetry(from time.Time) time.Duration {
	wait := max(m.backoff, m.authAfter.Sub(from))
	if from.Add(wait).Before(m.retryDeadline()) {
		m.delay = wait
		return wait
	}
	m.delay = 0
	return max(0, m.cycleStart.Add(m.cfg.Interval).Sub(from))
}

func (m *monitor) retry(log *slog.Logger, err error) (srun.Result, time.Duration, error) {
	now := time.Now()
	if m.cycleStart.IsZero() {
		m.cycleStart = now
	}
	var auth *srun.AuthError
	if errors.As(err, &auth) {
		switch auth.Kind {
		case srun.InvalidCredentials:
			return "", 0, err
		case srun.RateLimited:
			// 状态查询可能在限频期内收到另一条更短的限制。
			if until := now.Add(auth.RetryAfter); until.After(m.authAfter) {
				m.authAfter = until
			}
		case srun.AccountRestricted:
			m.authAfter = now.Add(m.cfg.Interval)
		}
	}
	m.failures++
	m.lastIssue = err.Error()
	m.backoff = min(max(20*time.Second, 2*m.backoff), m.cfg.BackoffCap())
	delay := m.nextRetry(now)
	if m.health != disconnected {
		m.health = uncertain
	}
	if now.Before(m.authAfter) {
		log.Warn(err.Error() + "，" + durationText(m.authAfter.Sub(now)) + "内不自动登录或注销，" + durationText(delay) + "后检查")
	} else {
		log.Warn(err.Error() + "，" + durationText(delay) + "后重试")
	}
	return "", delay, nil
}

// 返回下一轮前的等待时间。仅不可恢复的错误交给调用方退出。
func (m *monitor) round(ctx context.Context) (srun.Result, time.Duration, error) {
	if m.cycleStart.IsZero() {
		return m.check(ctx)
	}
	now := time.Now()
	end := m.cycleStart.Add(m.cfg.Interval)
	if !now.Before(end) {
		m.cycleStart, m.backoff, m.delay = now, 0, 0
	} else if !now.Before(m.retryDeadline()) {
		m.delay = 0
		return "", end.Sub(now), nil
	}
	// 跨周期的只读检查和周期内的重试都要给下个周期留出时间。
	retryCtx, cancel := context.WithDeadline(ctx, m.retryDeadline())
	defer cancel()
	result, next, err := m.check(retryCtx)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil && retryCtx.Err() != nil {
		return m.retry(m.log, errors.New("本轮重试超时，留待下个周期检查"))
	}
	return result, next, err
}

// 跨周期时继续查状态和测外网，不发起登录或注销。
func (m *monitor) holdAuthentication() (time.Duration, bool) {
	now := time.Now()
	if !now.Before(m.authAfter) {
		return 0, false
	}
	if m.cycleStart.IsZero() {
		m.cycleStart = now
	}
	return m.nextRetry(now), true
}

func (m *monitor) check(ctx context.Context) (srun.Result, time.Duration, error) {
	c := m.cfg
	ctx = srun.WithSubmissionGuard(ctx, m.changed)
	session, err := m.client.Status(ctx)
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if srun.IsRateLimited(err) {
		return m.retry(m.log, err)
	}
	unknown := err != nil || session.IP == "" || session.State != srun.Online && session.State != srun.Offline
	if unknown {
		if err == nil {
			err = errors.New("门户状态未知")
		}
		m.lastIssue = err.Error()
		m.log.Warn(m.lastIssue + "，检查外网连接")
		session = srun.Session{}
	}
	m.session = session
	if session.State != srun.Offline {
		if m.probe(ctx, c) {
			m.resetFailures()
			m.lastSuccess = time.Now()
			if unknown {
				m.health = reachable
				m.log.Info("外网可用，保留连接")
				return "", c.Interval, nil
			}
			switch m.health {
			case reachable:
				m.log.Debug("当前已在线，外网连接正常")
			case disconnected:
				m.log.Info("外网连接已恢复")
			default:
				m.log.Info("当前已在线，外网连接正常")
			}
			m.health = reachable
			return srun.AlreadyOnline, c.Interval, nil
		}
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		if m.paused && m.health != disconnected {
			m.log.Warn("外网不可达，自动认证已暂停")
		}
		m.health = disconnected
		if m.paused {
			return "", c.Interval, nil
		}
		if m.changed != nil && m.changed() {
			return "", 0, nil
		}

		if delay, held := m.holdAuthentication(); held {
			return "", delay, nil
		}
		if unknown {
			m.reconnect.Warn("门户状态未知且外网不可达，跳过注销，重新获取 IP 尝试登录")
		} else {
			m.reconnect.Warn("外网持续不可达，尝试退出账号，确认离线后重新登录")
			logout, err := m.client.Logout(ctx, c.Username)
			if err != nil {
				if ctx.Err() != nil {
					return "", 0, err
				}
				if errors.Is(err, srun.ErrSubmissionStopped) {
					return "", 0, nil
				}
				return m.retry(m.reconnect, err)
			}
			m.reconnect.Info(authMessage(logout))
		}
	} else {
		if m.health != disconnected {
			m.log.Warn("校园网已离线")
		}
		m.health = disconnected
	}
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if m.paused {
		return "", c.Interval, nil
	}
	if m.changed != nil && m.changed() {
		return "", 0, nil
	}

	if delay, held := m.holdAuthentication(); held {
		return "", delay, nil
	}
	m.reconnect.Debug("开始自动登录")
	result, err := m.client.Login(ctx, c.Username, c.Password, session.IP)
	if err != nil {
		if ctx.Err() != nil {
			return "", 0, err
		}
		if errors.Is(err, srun.ErrSubmissionStopped) {
			return "", 0, nil
		}
		var auth *srun.AuthError
		if errors.As(err, &auth) && auth.Kind == srun.SessionConflict {
			return m.confirmOnline(ctx, err)
		}
		return m.retry(m.reconnect, err)
	}
	if result == srun.AlreadyOnline {
		return m.confirmOnline(ctx, errors.New("门户提示已在线"))
	}
	if result != srun.LoggedIn {
		return m.retry(m.reconnect, errors.New("未知登录结果"))
	}
	m.reconnect.Info("重新登录成功")
	m.resetFailures()
	m.lastSuccess = time.Now()
	return result, c.Interval, nil
}

func (m *monitor) confirmOnline(ctx context.Context, cause error) (srun.Result, time.Duration, error) {
	current, err := m.client.Status(ctx)
	m.session = current
	if err == nil && current.State == srun.Online && current.IP != "" && current.Matches(m.cfg.Username) && m.probe(ctx, m.cfg) {
		m.health = reachable
		m.resetFailures()
		m.lastSuccess = time.Now()
		m.reconnect.Info("已确认当前账号在线，外网连接正常")
		return srun.AlreadyOnline, m.cfg.Interval, nil
	}
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if srun.IsRateLimited(err) {
		return m.retry(m.reconnect, err)
	}
	return m.retry(m.reconnect, errors.New(cause.Error()+"，未确认当前账号及外网连接"))
}

func wait(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return ctx.Err() == nil
	}
}
