package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type monitor struct {
	cfg    config.Config
	client Client
	log    *slog.Logger
	// 跨轮保留最近三次登录的开始时间，状态查询不占用次数。
	starts [3]time.Time
}

func (m *monitor) round(parent context.Context) (srun.Result, error) {
	ctx := parent
	var offlineIP string
	var lastErr error
	delay := 30 * time.Second
	for attempt := 0; ctx.Err() == nil; {
		// 单次登录直接认证。定时模式每次尝试前都要确认同一终端仍离线。
		if m.cfg.Interval > 0 {
			session, err := m.client.Status(ctx)
			if ctx.Err() != nil {
				break
			}
			if err != nil || (session.State != srun.Online && session.State != srun.Offline) || session.IP == "" {
				if err == nil {
					err = errors.New("门户状态未知")
				}
				m.log.Warn("状态未知，等待复查", "原因", err)
				return "", nil
			}
			if session.State == srun.Online {
				return srun.AlreadyOnline, nil
			}

			if offlineIP != "" && offlineIP != session.IP {
				return m.changedIP()
			}
			offlineIP = session.IP
		}

		if remaining := time.Until(m.starts[0].Add(time.Minute)); remaining > 0 {
			m.log.Info("一分钟内已尝试登录 3 次", "等待", remaining)
			if !wait(ctx, remaining) {
				break
			}
			continue
		}
		if attempt == 0 {
			m.log.Info("开始登录")
		}
		copy(m.starts[:], m.starts[1:])
		m.starts[len(m.starts)-1] = time.Now()
		result, err := m.client.Login(ctx, m.cfg.Username, m.cfg.Password, offlineIP)
		if errors.Is(err, srun.ErrIPChanged) {
			return m.changedIP()
		}
		if err == nil && result != srun.LoggedIn && result != srun.AlreadyOnline {
			return "", errors.New("未知登录结果")
		}
		if parent.Err() != nil {
			return result, err
		}
		if ctx.Err() != nil {
			var failure *srun.Failure
			if errors.As(err, &failure) && failure.Submitted {
				return "", &srun.Failure{Step: failure.Step, Reason: "达到重试时限", Temporary: true, Submitted: true}
			}
			break
		}
		if !srun.Retryable(err) || m.cfg.RetryTimeout == 0 {
			return result, err
		}
		lastErr = err
		if attempt == 0 {
			// 时限从首次可重试失败开始，覆盖退避、限频、复查和后续请求。
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(parent, m.cfg.RetryTimeout)
			defer cancel()
		}
		attempt++
		deadline, _ := ctx.Deadline()
		if time.Until(deadline) <= delay {
			m.log.Warn("剩余时间不足以再次重试，等待本轮时限")
			<-ctx.Done()
			break
		}
		m.log.Warn("提交前请求失败，等待重试", "次数", attempt, "等待", delay)
		if !wait(ctx, delay) {
			break
		}
		delay = min(2*delay, 5*time.Minute)
	}
	if parent.Err() != nil {
		return "", parent.Err()
	}
	return "", fmt.Errorf("达到重试时限：%w", lastErr)
}

func (m *monitor) changedIP() (srun.Result, error) {
	if m.cfg.Interval == 0 {
		return "", errors.New("终端 IP 已变化，未登录")
	}
	m.log.Warn(srun.ErrIPChanged.Error())
	return "", nil
}

// 每轮结束后才计时，避免慢请求导致连续触发。
func wait(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}
