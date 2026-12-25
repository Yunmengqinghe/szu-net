package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"szu-net/internal/autostart"
	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type Client interface {
	Logout(context.Context, string) (srun.Result, error)
	Login(context.Context, string, string, string) (srun.Result, error)
	Status(context.Context) (srun.Session, error)
}

func run(ctx context.Context, args []string, newClient func(time.Duration) Client, stdout, stderr io.Writer, watch func(string) *configWatch, probe func(context.Context, config.Config) bool) int {
	o, err := parse(args)
	if errors.Is(err, flag.ErrHelp) {
		usage(stdout)
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		usage(stderr)
		return 2
	}
	if o.path == "" && !o.clear && o.autostart == "" {
		created, e := config.EnsureDefault()
		if e != nil {
			fmt.Fprintln(stderr, "无法初始化配置", e)
			return 2
		}
		if created {
			fmt.Fprintln(stdout, "已生成默认配置 ~/.szu_net/config.yaml")
		}
	}
	if o.status {
		c, e := config.LoadStatus(o.path)
		if e != nil {
			fmt.Fprintln(stderr, e)
			return 2
		}
		session, e := newClient(c.Timeout).Status(ctx)
		net := "不可达"
		if probe(ctx, c) {
			net = "可用"
		}
		panel(ctx, stdout, session, c, busy(c.Path), net)
		if e != nil {
			fmt.Fprintln(stderr, e)
			return 1
		}
		return 0
	}
	if o.autostart != "" {
		var resume bool
		if o.autostart == "disable" {
			if c, e := config.Load(o.path, config.Overrides{}); e == nil {
				resume = c.Interval > 0 && busy(c.Path)
			}
		}

		if o.autostart == "enable" {
			c, e := config.Load(o.path, config.Overrides{})
			if e != nil {
				fmt.Fprintln(stderr, e)
				return 2
			}
			o.path = c.Path
			if c.Interval == 0 {
				interval := fmt.Sprintf("%dm", config.DefaultInterval/time.Minute)
				if _, e = config.LoadAndSave(c.Path, config.Overrides{Interval: &interval}); e != nil {
					fmt.Fprintln(stderr, e)
					return 2
				}
			}
		}
		if err := autostart.Manage(ctx, o.autostart, o.path, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if resume {
			args := []string{}
			if o.path != "" {
				args = []string{"-c", o.path}
			}
			return detach(ctx, args, stdout, stderr)
		}
		return 0
	}
	if o.clear {
		if err := config.ClearCredentials(o.path); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		fmt.Fprintln(stdout, "已清除本地账号密码")
		return 0
	}
	files := prepareLogs(stderr)
	load := config.LoadAndSave
	stopOnly := false
	if raw := o.overrides.Interval; raw != nil && o.overrides.Username == nil && o.overrides.Password == nil && !o.logout {
		if d, e := time.ParseDuration(*raw); *raw == "default" || e == nil && d == 0 {
			load = config.StopMonitoring
			stopOnly = true
		}
	}
	verify := !o.logout && (o.overrides.Username != nil || o.overrides.Password != nil)
	if o.logout || verify {
		load = config.Load
	}
	cfg, err := load(o.path, o.overrides)
	if err != nil {
		if o.path == "" && o.overrides.Username == nil && o.overrides.Password == nil {
			if c, e := config.LoadStatus(""); e == nil && (c.Username == "" || c.Password == "") {
				fmt.Fprintln(stderr, "尚未设置账号和密码，请执行 ./szu-net -u 账号 -p 密码")
				return 2
			}
		}
		fmt.Fprintln(stderr, err)
		return 2
	}

	if o.logout {
		cfg.Interval = 0
	}
	path := cfg.Path
	if resolved, e := filepath.EvalSymlinks(path); e == nil {
		path = resolved
	}
	lock, e := acquire(path + ".lock")
	if e != nil {
		fmt.Fprintln(stderr, "无法锁定配置", e)
		return 2
	}
	if lock == nil {
		_, missing := os.Stat(path)
		if o.logout || verify || (cfg.Interval == 0 && (!stopOnly || os.IsNotExist(missing))) {
			marker := path + ".stop"
			if e = os.Mkdir(marker, 0700); e != nil {
				fmt.Fprintln(stderr, e)
				return 1
			}
			deadline := time.Now().Add(30 * time.Second)
			for lock == nil && time.Now().Before(deadline) && wait(ctx, 100*time.Millisecond) {
				lock, e = acquire(path + ".lock")
				if e != nil {
					break
				}
			}
			if cleanupErr := os.Remove(marker); cleanupErr != nil {
				if lock != nil {
					lock.Close()
				}
				fmt.Fprintln(stderr, cleanupErr)
				return 1
			}
			if lock == nil {
				fmt.Fprintln(stderr, "未能停止监测")
				return 2
			}
		} else {
			if stopOnly {
				fmt.Fprintln(stdout, "已关闭定时监测，已有进程将自动退出")
			} else {
				fmt.Fprintln(stdout, "已有进程运行，监测进程将自动读取配置")
			}
			return 0
		}
	}
	defer lock.Close()
	if stopOnly {
		fmt.Fprintln(stdout, "已关闭定时监测，保留当前连接")
		return 0
	}
	if cfg.Interval > 0 && stopping(path) {
		fmt.Fprintln(stderr, "监测正在停止，请稍后再试")
		return 1
	}
	info, _ := os.Stat(cfg.Path)
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.Level)); err != nil {
		fmt.Fprintln(stderr, "无效的 log.level")
		return 2
	}
	var current slog.LevelVar
	current.Set(level)
	files.maxDays = cfg.MaxDays
	results := slog.New(slog.NewTextHandler(files, nil))
	log := slog.New(slog.NewTextHandler(files, &slog.HandlerOptions{Level: &current}))
	log.Debug("请求设置", "timeout", cfg.Timeout)
	log.Info("启动", "logout", o.logout, "interval", cfg.Interval)
	m := monitor{changed: func() bool { return fileChanged(cfg.Path, info) }, probe: probe, cfg: cfg, client: newClient(cfg.Timeout), log: log}
	var watcher *configWatch
	if cfg.Interval > 0 && watch != nil {
		watcher = watch(cfg.Path)
		if watcher != nil {
			defer watcher.stop()
		} else {
			log.Debug("文件事件不可用，使用轮询")
		}
	}
	var reportedOnline bool
	first := true
	var nextReport time.Time
	for ctx.Err() == nil {
		if cfg.Interval > 0 && log.Enabled(ctx, slog.LevelDebug) && !time.Now().Before(nextReport) {
			logResources(log)
			nextReport = time.Now().Add(time.Hour)
		}
		var next time.Duration
		var result srun.Result
		if o.logout || cfg.Interval == 0 || first && verify {
			if o.logout {
				result, err = m.client.Logout(ctx, cfg.Username)
			} else {
				result, err = m.client.Login(ctx, cfg.Username, cfg.Password, "")
				next = cfg.Interval
			}
		} else {
			result, next, err = m.round(ctx)
		}
		if ctx.Err() != nil {
			var failure *srun.Failure
			if errors.As(err, &failure) && failure.Submitted {
				results.Warn("本地任务已停止，" + failure.Error())
				fmt.Fprintln(stderr, "本地任务已停止，"+failure.Error())
				return 130
			}
			break
		}
		if err != nil {
			results.Error(err.Error())
			fmt.Fprintln(stderr, err)
			return 1
		} else if result != "" {
			if first && verify && result == srun.AlreadyOnline {
				fmt.Fprintln(stderr, "当前已在线，无法验证新凭据。请先注销再更新账号或密码。")
				return 1
			}
			if result == srun.LoggedIn && first && verify {
				// 登录期间文件可能已被另一个命令更新，避免覆盖它。
				var saveErr error
				if fileChanged(cfg.Path, info) {
					saveErr = errors.New("配置已变化")
				} else {
					var updated config.Config
					updated, saveErr = config.LoadAndSave(o.path, o.overrides)
					if saveErr == nil {
						_, saveErr = updated.SaveInitial()
					}
				}
				if saveErr != nil {
					msg := "无法保存账号密码：" + saveErr.Error()
					fmt.Fprintln(stderr, msg)
					results.Warn(msg)
					if cfg.Interval > 0 {
						fmt.Fprintln(stdout, result)
						return 1
					}
				} else {
					info, _ = os.Stat(cfg.Path)
					log.Info("账号密码已明文保存到配置文件")
				}
			}
			if result == srun.AlreadyOnline && cfg.Interval > 0 {
				files.rotate(time.Now())
				log.Debug(string(result))
				if !reportedOnline && (!first || m.session.Username == "") {
					fmt.Fprintln(stdout, result)
				}
				reportedOnline = true
			} else {
				results.Info(string(result))
				if result != srun.AlreadyOnline {
					fmt.Fprintln(stdout, result)
				}
				reportedOnline = false
			}
		}
		if first && !o.logout {
			shown := false
			if result != "" {
				session := m.session
				if cfg.Interval == 0 || result == srun.LoggedIn {
					session, _ = m.client.Status(ctx)
				}
				if session.State == srun.Online && session.Username != "" {
					panel(ctx, stdout, session, cfg, cfg.Interval > 0, "")
					shown = true
				}
			}
			if !shown && result == srun.AlreadyOnline && cfg.Interval == 0 {
				fmt.Fprintln(stdout, result)
			}
			if worker, ok := stdout.(*startup); ok && cfg.Interval > 0 {
				if result == "" {
					fmt.Fprintln(stdout, "首轮检查未完成，将在后台重试")
				}
				if !shown && result != "" {
					fmt.Fprintln(stdout, "后台监测已启动")
				}
				worker.finish(0)
			}
			first = false
		}
		if cfg.Interval == 0 {
			return 0
		}
		changed := watcher.wait(ctx, cfg.Path, info, next)
		if changed {
			if stopping(path) {
				return 0
			}
			updated, e := config.Load(cfg.Path, config.Overrides{})
			if e != nil && errors.Is(e, config.ErrMissingCredentials) {
				results.Info("凭据已清除，停止监测")
				return 0
			}
			if e != nil {
				results.Error("配置无法加载，停止监测", "原因", e)
				fmt.Fprintln(stderr, "配置无法加载，停止监测", e)
				return 2
			}
			if updated.Interval == 0 {
				return 0
			}
			if e = level.UnmarshalText([]byte(updated.Level)); e != nil {
				return 2
			}
			current.Set(level)
			files.maxDays = updated.MaxDays
			files.day = ""
			if cfg.Timeout != updated.Timeout {
				m.client = newClient(updated.Timeout)
			}
			cfg = updated
			m.cfg = cfg
			info, _ = os.Stat(cfg.Path)
			log.Info("已重新加载配置", "interval", cfg.Interval)
		}
	}
	results.Info("本地任务已停止")
	fmt.Fprintln(stderr, "本地任务已停止")
	return 130
}

func fileChanged(path string, previous os.FileInfo) bool {
	if stopping(path) {
		return true
	}
	info, err := os.Stat(path)
	if err != nil {
		return previous != nil || !os.IsNotExist(err)
	}
	return previous == nil || !os.SameFile(previous, info) || !previous.ModTime().Equal(info.ModTime()) || previous.Size() != info.Size()
}

func stopping(path string) bool {
	info, err := os.Stat(path + ".stop")
	return err == nil && info.IsDir()
}
func busy(path string) bool {
	if resolved, e := filepath.EvalSymlinks(path); e == nil {
		path = resolved
	}
	if _, e := os.Stat(path + ".lock"); os.IsNotExist(e) {
		return false
	}
	f, e := acquire(path + ".lock")
	if f != nil {
		f.Close()
	}
	return e == nil && f == nil
}
