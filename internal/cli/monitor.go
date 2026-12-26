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
	health    connectivity
	reconnect *slog.Logger
	session   srun.Session
	changed   func() bool
	cfg       config.Config
	client    Client
	log       *slog.Logger
	probe     func(context.Context, config.Config) bool
	delay     time.Duration
	paused    bool
}

func (m *monitor) retry(log *slog.Logger, err error) (srun.Result, time.Duration, error) {
	limit := m.cfg.BackoffCap()
	if m.delay == 0 {
		m.delay = min(20*time.Second, limit)
	} else if m.delay >= limit/2 {
		m.delay = limit
	} else {
		m.delay *= 2
	}
	if m.health != disconnected {
		m.health = uncertain
	}
	log.Warn(err.Error() + "，" + durationText(m.delay) + "后复查")
	return "", m.delay, nil
}

// 返回下一轮前的等待时间。仅不可恢复的错误交给调用方退出。
func (m *monitor) round(ctx context.Context) (srun.Result, time.Duration, error) {
	c := m.cfg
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
			m.delay = 0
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

		m.reconnect.Warn("外网持续不可达，尝试退出账号，确认离线后重新登录")
		logout, err := m.client.Logout(ctx, c.Username)
		if err != nil {
			if ctx.Err() != nil {
				return "", 0, err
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
	if m.paused {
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
		var failure *srun.Failure
		if errors.Is(err, srun.ErrIPChanged) || errors.As(err, &failure) && failure.Temporary {
			return m.retry(m.reconnect, err)
		}
		return "", 0, err
	}
	if result != srun.LoggedIn && result != srun.AlreadyOnline {
		return "", 0, errors.New("未知登录结果")
	}
	if result == srun.LoggedIn {
		m.reconnect.Info("重新登录成功")
	} else {
		m.reconnect.Info("门户确认已在线")
	}
	m.delay = 0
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
