package cli

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type monitor struct {
	session srun.Session
	changed func() bool
	cfg     config.Config
	client  Client
	log     *slog.Logger
	probe   func(context.Context, config.Config) bool
	delay   time.Duration
}

func (m *monitor) retry(err error) (srun.Result, time.Duration, error) {
	limit := m.cfg.BackoffCap()
	if m.delay == 0 {
		m.delay = min(20*time.Second, limit)
	} else if m.delay >= limit/2 {
		m.delay = limit
	} else {
		m.delay *= 2
	}
	m.log.Warn("网络异常，等待复查", "原因", err, "等待", m.delay)
	return "", m.delay, nil
}

// 返回下一轮前的等待时间。仅不可恢复的错误交给调用方退出。
func (m *monitor) round(ctx context.Context) (srun.Result, time.Duration, error) {
	c := m.cfg
	session, err := m.client.Status(ctx)
	m.session = session
	if err != nil {
		return m.retry(err)
	}
	if session.IP == "" || session.State != srun.Online && session.State != srun.Offline {
		return m.retry(errors.New("门户状态未知"))
	}
	if session.State == srun.Online {
		if m.probe(ctx, c) {
			m.delay = 0
			return srun.AlreadyOnline, c.Interval, nil
		}
		if ctx.Err() != nil {
			return "", 0, ctx.Err()
		}
		if m.changed != nil && m.changed() {
			return "", 0, nil
		}

		m.log.Warn("外网持续不可达，尝试注销当前终端")
		if _, err = m.client.Logout(ctx, c.Username); err != nil {
			if ctx.Err() != nil {
				return "", 0, err
			}
			return m.retry(err)
		}
		// Logout 已复查离线。登录时仍核对原 IP，避免切换网络后误操作。
	}
	if ctx.Err() != nil {
		return "", 0, ctx.Err()
	}
	if m.changed != nil && m.changed() {
		return "", 0, nil
	}

	result, err := m.client.Login(ctx, c.Username, c.Password, session.IP)
	if err != nil {
		if ctx.Err() != nil {
			return "", 0, err
		}
		var failure *srun.Failure
		if errors.Is(err, srun.ErrIPChanged) || errors.As(err, &failure) && failure.Temporary {
			return m.retry(err)
		}
		return "", 0, err
	}
	if result != srun.LoggedIn && result != srun.AlreadyOnline {
		return "", 0, errors.New("未知登录结果")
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
