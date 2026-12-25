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

func Run(ctx context.Context, args []string, newClient func(time.Duration) Client, stdout, stderr io.Writer) int {
	return run(ctx, args, newClient, stdout, stderr, watchConfig, reachable)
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
	if o.autostart != "" {
		if o.autostart == "enable" {
			c, e := config.Load(o.path, config.Overrides{})
			if e != nil {
				fmt.Fprintln(stderr, e)
				return 2
			}
			o.path = c.Path
		}
		if err := autostart.Manage(ctx, o.autostart, o.path, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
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
	if o.logout {
		load = config.Load
	}
	cfg, err := load(o.path, o.overrides)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if o.logout {
		cfg.Interval = 0
		cfg.RetryTimeout = 0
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
		if o.logout {
			fmt.Fprintln(stderr, "请先停止监测再注销")
			return 2
		}
		fmt.Fprintln(stdout, "已有进程运行，监测进程将自动读取配置")
		return 0
	}
	defer lock.Close()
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
	log := slog.New(slog.NewTextHandler(io.MultiWriter(stderr, files), &slog.HandlerOptions{Level: &current}))
	log.Debug("请求设置", "timeout", cfg.Timeout, "retry_timeout", cfg.RetryTimeout)
	log.Info("启动", "logout", o.logout, "interval", cfg.Interval)
	m := monitor{changed: func() bool { return fileChanged(cfg.Path, info) }, probe: probe, cfg: cfg, client: newClient(cfg.Timeout), log: log}
	if err = m.loadWindow(lock); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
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
	var nextReport time.Time
	for ctx.Err() == nil {
		if cfg.Interval > 0 && log.Enabled(ctx, slog.LevelDebug) && !time.Now().Before(nextReport) {
			logResources(log)
			nextReport = time.Now().Add(time.Hour)
		}
		var next time.Duration
		var result srun.Result
		if o.logout || cfg.Interval == 0 {
			for {
				d, e := m.reserve()
				if e != nil {
					fmt.Fprintln(stderr, e)
					return 2
				}
				if d == 0 {
					break
				}
				if !wait(ctx, d) {
					return 130
				}
			}
			if o.logout {
				result, err = m.client.Logout(ctx, cfg.Username)
			} else {
				result, err = m.client.Login(ctx, cfg.Username, cfg.Password, "")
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
			if result == srun.LoggedIn {
				if saved, saveErr := cfg.SaveInitial(); saveErr != nil {
					const msg = "无法保存账号密码，请检查 ~/.szu_net 目录权限和文件系统"
					fmt.Fprintln(stderr, msg)
					results.Warn(msg)
				} else if saved {
					info, _ = os.Stat(cfg.Path)
					log.Info("账号密码已明文保存到 ~/.szu_net/config.yaml")
				}
			}
			if result == srun.AlreadyOnline && cfg.Interval > 0 {
				files.rotate(time.Now())
				log.Debug(string(result))
				if !reportedOnline {
					fmt.Fprintln(stdout, result)
				}
				reportedOnline = true
			} else {
				results.Info(string(result))
				fmt.Fprintln(stdout, result)
				reportedOnline = false
			}
		}
		if cfg.Interval == 0 {
			return 0
		}
		changed := watcher.wait(ctx, cfg.Path, info, next)
		if changed {
			updated, e := config.Load(cfg.Path, config.Overrides{})
			if e != nil {
				fmt.Fprintln(stderr, "配置无法加载，停止监测", e)
				return 2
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
	info, err := os.Stat(path)
	if err != nil {
		return previous != nil || !os.IsNotExist(err)
	}
	return previous == nil || !os.SameFile(previous, info) || !previous.ModTime().Equal(info.ModTime()) || previous.Size() != info.Size()
}
