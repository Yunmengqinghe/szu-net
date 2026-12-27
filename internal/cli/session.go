package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime/debug"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/platform"
	"szu-net/internal/srun"
)

// 一次运行持有同一份生效配置，磁盘上的文件状态可独立变化。
type session struct {
	monitor
	state       *stateWriter
	stateFailed bool
	lockPath    string
	observed    os.FileInfo
	watcher     *configWatch
	newClient   func(time.Duration) Client
	files       *dailyLog
	settings    *slog.Logger
}

func (s *session) changedOnDisk() bool {
	return stopping(s.lockPath) || fileChanged(s.cfg.Path, s.observed)
}

func (m *session) loop(ctx context.Context, o options, verify bool, stdout, stderr io.Writer) int {
	log := m.files.logger("系统")
	auth := m.files.logger("认证")
	log.Info("szu-net 启动", "版本", version)
	defer log.Info("本地任务已停止")
	if m.cfg.Interval > 0 {
		m.settings.Info("配置加载成功，检查间隔 " + durationText(m.cfg.Interval))
	}
	m.settings.Debug("请求设置", "门户超时", m.cfg.Timeout)

	var reportedOnline bool
	var err error
	first := true
	trimIdle := m.cfg.Interval > 0 && platform.IsOpenWrt()
	var lastTrim time.Time
	var nextReport time.Time
	for ctx.Err() == nil {
		cfg := m.cfg
		if cfg.Interval > 0 && log.Enabled(ctx, slog.LevelDebug) && !time.Now().Before(nextReport) {
			logResources(log)
			nextReport = time.Now().Add(time.Hour)
		}
		var next time.Duration
		var result srun.Result
		manual := o.logout || cfg.Interval == 0 || first && verify
		action := m.reconnect
		if manual {
			action = auth
			if o.logout {
				auth.Info("用户主动退出账号")
				result, err = m.client.Logout(srun.WithSubmissionGuard(ctx, m.changedOnDisk), cfg.Username)
			} else {
				result, err = m.client.Login(srun.WithSubmissionGuard(ctx, m.changedOnDisk), cfg.Username, cfg.Password, "")
				next = cfg.Interval
			}
		} else {
			result, next, err = m.round(ctx)
		}
		if ctx.Err() != nil {
			var failure *srun.Failure
			if errors.As(err, &failure) && failure.Submitted {
				action.Warn("本地任务已停止，" + failure.Error())
				fmt.Fprintln(stderr, "本地任务已停止，"+failure.Error())
				return 130
			}
			break
		}
		if err != nil {
			action.Error(err.Error())
			fmt.Fprintln(stderr, err)
			return 1
		} else if result != "" {
			if first && verify && result == srun.AlreadyOnline {
				auth.Warn("当前已在线，无法验证新凭据，未保存配置")
				fmt.Fprintln(stderr, "当前已在线，无法验证新凭据。请先注销再更新账号或密码。")
				return 1
			}
			if manual {
				auth.Info(authMessage(result))
			}
			if result == srun.LoggedIn && first && verify {
				if saveErr := m.saveCredentials(o); saveErr != nil {
					msg := "无法保存账号密码：" + saveErr.Error()
					fmt.Fprintln(stderr, msg)
					m.settings.Warn(msg)
					if cfg.Interval > 0 {
						fmt.Fprintln(stdout, result)
						return 1
					}
				}
			}
			if result == srun.AlreadyOnline && cfg.Interval > 0 {
				m.files.rotate(time.Now())
				if !reportedOnline && (!first || m.session.Username == "") {
					fmt.Fprintln(stdout, result)
				}
				reportedOnline = true
			} else {
				if result != srun.AlreadyOnline {
					fmt.Fprintln(stdout, result)
				}
				reportedOnline = false
			}
		}
		if manual && result == srun.LoggedIn {
			m.lastSuccess = time.Now()
		}
		end := time.Now()
		m.publish(end.Add(next))
		if first && !o.logout {
			m.reportStartup(ctx, result, stdout)
			first = false
		}
		if cfg.Interval == 0 {
			return 0
		}
		// 路由器大部分时间在等待。网络请求和启动输出完成后归还临时堆页。
		// 配置变更导致立即复查时不回收，也不推迟原定的检查时间。
		if trimIdle && next >= 20*time.Second && end.Sub(lastTrim) >= 20*time.Second {
			debug.FreeOSMemory()
			lastTrim = end
		}
		if !m.awaitNext(ctx, end, next) {
			return 0
		}
	}
	fmt.Fprintln(stderr, "本地任务已停止")
	return 130
}

func authMessage(result srun.Result) string {
	if result == srun.LoggedOut {
		return "已退出当前账号"
	}
	return string(result)
}

// 登录期间文件可能已被另一个命令更新，避免覆盖它。
func (m *session) saveCredentials(o options) error {
	if m.changedOnDisk() {
		return errors.New("配置已变化")
	}
	before, previousErr := config.LoadStatus(o.path)
	updated, err := config.LoadAndSave(o.path, o.overrides)
	if err != nil {
		return err
	}
	if _, err = updated.SaveInitial(); err == nil {
		m.settings.Info(savedMessage(before, updated, previousErr))
		m.observed, _ = os.Stat(m.cfg.Path)
	}
	return err
}

func (m *session) reportStartup(ctx context.Context, result srun.Result, stdout io.Writer) {
	cfg := m.cfg
	shown := false
	if result != "" {
		session := m.session
		if cfg.Interval == 0 || result == srun.LoggedIn {
			session, _ = m.client.Status(ctx)
		}
		if session.State == srun.Online && session.Username != "" {
			panel(ctx, stdout, session, cfg, cfg.Interval > 0, "", monitorState{})
			shown = true
		}
	}
	if !shown && result == srun.AlreadyOnline && cfg.Interval == 0 {
		fmt.Fprintln(stdout, result)
	}
	if worker, ok := stdout.(*startup); ok && cfg.Interval > 0 {
		if result == "" && m.failures > 0 {
			fmt.Fprintln(stdout, "首轮检查未完成，将在后台重试")
		}
		if !shown && (result != "" || m.health == reachable) {
			fmt.Fprintln(stdout, "后台监测已启动")
		}
		worker.finish(0)
	}
}
