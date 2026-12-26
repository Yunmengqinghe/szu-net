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
	health       connectivity
	reconnect    *slog.Logger
	session      srun.Session
	changed      func() bool
	cfg          config.Config
	client       Client
	log          *slog.Logger
	probe        func(context.Context, config.Config) bool
	delay        time.Duration
	paused       bool
	rejected     string
	failures     int
	cycleStart   time.Time
	quickRetries int
	lastSuccess  time.Time
	lastIssue    string
}

func (m *monitor) suspended() bool { return m.paused || m.rejected != "" }

func (m *monitor) resetFailures() {
	m.delay, m.failures = 0, 0
	m.cycleStart = time.Time{}
	m.quickRetries = 0
}

// 每个检测周期最多提前复查五次。到期后重新从 20 秒开始，连续失败数保留到恢复。
func (m *monitor) retry(log *slog.Logger, err error) (srun.Result, time.Duration, error) {
	now := time.Now()
	if m.cycleStart.IsZero() || now.Sub(m.cycleStart) >= m.cfg.Interval {
		m.cycleStart = now
		m.quickRetries = 0
	}
	m.failures++
	m.lastIssue = err.Error()
	next := m.cfg.Interval - now.Sub(m.cycleStart)
	m.delay = 0
	if m.quickRetries < 5 {
		delay := min(20*time.Second<<m.quickRetries, m.cfg.BackoffCap())
		if delay < next {
			m.delay = delay
			next = delay
			m.quickRetries++
		}
	}
	if m.health != disconnected {
		m.health = uncertain
	}
	log.Warn(err.Error() + "，" + durationText(next) + "后复查")
	return "", next, nil
}

// 返回下一轮前的等待时间。仅不可恢复的错误交给调用方退出。
func (m *monitor) round(ctx context.Context) (srun.Result, time.Duration, error) {
	c := m.cfg
	ctx = srun.WithSubmissionGuard(ctx, m.changed)
	session, err := m.client.Status(ctx)
	m.session = session
	if err != nil {
		return m.retry(m.log, err)
	}
	if session.IP == "" || session.State != srun.Online && session.State != srun.Offline {
		return m.retry(m.log, errors.New("门户状态未知"))
	}
	if session.State == srun.Online {
		if m.probe(ctx, c) {
			switch m.health {
			case reachable:
				m.log.Debug("当前已在线，外网连接正常")
			case disconnected:
				m.log.Info("外网连接已恢复")
			default:
				m.log.Info("当前已在线，外网连接正常")
			}
			m.health = reachable
			m.resetFailures()
			m.lastSuccess = time.Now()
			return srun.AlreadyOnline, c.Interval, nil
		}
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		if m.suspended() && m.health != disconnected {
			m.log.Warn("外网不可达，自动认证已暂停")
		}
		m.health = disconnected
		if m.suspended() {
			return "", c.Interval, nil
		}
		if m.changed != nil && m.changed() {
			return "", 0, nil
		}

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
	} else {
		if m.health != disconnected {
			m.log.Warn("校园网已离线")
		}
		m.health = disconnected
	}
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if m.suspended() {
		return "", c.Interval, nil
	}
	if m.changed != nil && m.changed() {
		return "", 0, nil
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
		if srun.RecheckAfterLogin(err) {
			return m.retry(m.reconnect, err)
		}
		m.resetFailures()
		m.rejected = err.Error()
		m.reconnect.Error(m.rejected + "，暂停自动认证，等待更新账号或密码")
		return "", c.Interval, nil
	}
	if result != srun.LoggedIn && result != srun.AlreadyOnline {
		return "", 0, errors.New("未知登录结果")
	}
	if result == srun.LoggedIn {
		m.reconnect.Info("重新登录成功")
	} else {
		m.reconnect.Info("门户确认已在线")
	}
	m.resetFailures()
	m.lastSuccess = time.Now()
	return result, c.Interval, nil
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
