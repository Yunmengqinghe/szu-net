package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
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

var version = "dev"

func run(ctx context.Context, args []string, newClient func(time.Duration) Client, stdout, stderr io.Writer, watch func(string) *configWatch, probe func(context.Context, config.Config) bool) int {
	return dispatch(ctx, args, newClient, stdout, stderr, watch, probe, false)
}

func dispatch(ctx context.Context, args []string, newClient func(time.Duration) Client, stdout, stderr io.Writer, watch func(string) *configWatch, probe func(context.Context, config.Config) bool, detachAllowed bool) int {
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
	if o.version {
		fmt.Fprintf(stdout, "szu-net %s %s/%s\n", version, runtime.GOOS, runtime.GOARCH)
		return 0
	}
	if o.checkUpdate || o.upgrade || o.uninstall {
		if err := maintain(ctx, o, newClient, stdout, stderr); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	if detachAllowed && !o.logout && !o.status && !o.clear && o.autostart == "" {
		if c, e := config.Load(o.path, o.overrides); e == nil && c.Interval > 0 {
			return detach(ctx, args, stdout, stderr)
		}
	}
	if o.path == "" && !o.clear && o.autostart == "" {
		created, e := config.EnsureDefault()
		if e != nil {
			fmt.Fprintln(stderr, "无法初始化配置", e)
			return 2
		}
		if created {
			files := prepareLogs(stderr)
			if level := o.overrides.Level; level != nil {
				files.configure(config.Config{Level: *level})
			}
			files.logger("配置").Info("已生成默认配置")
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
		return manageStartup(ctx, o, stdout, stderr)
	}
	if o.clear {
		if err := config.ClearCredentials(o.path); err != nil {
			commandLogs(o.path, stderr).logger("配置").Error("清除账号密码失败", "原因", err)
			fmt.Fprintln(stderr, err)
			return 2
		}
		// 未创建默认配置时，清除操作保持无副作用。
		if c, err := config.LoadStatus(o.path); err == nil {
			if _, err := os.Stat(c.Path); err == nil {
				files := prepareLogs(stderr)
				files.configure(c)
				files.logger("配置").Info("已清除本地账号密码")
			}
		}
		fmt.Fprintln(stdout, "已清除本地账号密码")
		return 0
	}
	return runSession(ctx, o, newClient, stdout, stderr, watch, probe)
}

func manageStartup(ctx context.Context, o options, stdout, stderr io.Writer) int {
	if o.autostart == "status" {
		if err := autostart.Manage(ctx, o.autostart, o.path, stdout); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		return 0
	}
	files := commandLogs(o.path, stderr)
	log := files.logger("自启动")
	action := "关闭自启动"
	if o.autostart == "enable" {
		action = "开启自启动"
	}
	fail := func(code int, err error) int {
		log.Error(action+"失败", "原因", err)
		fmt.Fprintln(stderr, err)
		return code
	}
	var resume bool
	if o.autostart == "disable" {
		if c, e := config.Load(o.path, config.Overrides{}); e == nil {
			resume = c.Interval > 0 && busy(c.Path)
		}
	}

	if o.autostart == "enable" {
		c, e := config.Load(o.path, config.Overrides{})
		if e != nil {
			return fail(2, e)
		}
		o.path = c.Path
		if _, e = autostart.Inspect(ctx, c.Path); e != nil {
			return fail(1, e)
		}
		if c.Interval == 0 {
			interval := fmt.Sprintf("%dm", config.DefaultInterval/time.Minute)
			updated, e := config.LoadAndSave(c.Path, config.Overrides{Interval: &interval})
			if e != nil {
				return fail(2, e)
			}
			files.logger("配置").Info(savedMessage(c, updated, nil))
		}
	}
	if err := autostart.Manage(ctx, o.autostart, o.path, stdout); err != nil {
		return fail(1, err)
	}
	log.Info(action + "完成")
	if resume {
		args := []string{}
		if o.path != "" {
			args = []string{"-c", o.path}
		}
		return detach(ctx, args, stdout, stderr)
	}
	return 0
}

func runSession(ctx context.Context, o options, newClient func(time.Duration) Client, stdout, stderr io.Writer, watch func(string) *configWatch, probe func(context.Context, config.Config) bool) int {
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
	settings := files.logger("配置")
	save := !verify && !o.logout && o.overrides != (config.Overrides{})
	var before config.Config
	var previousErr error
	if save {
		before, previousErr = config.LoadStatus(o.path)
	}
	cfg, err := load(o.path, o.overrides)
	if err != nil {
		settings.Error("配置加载失败", "原因", err)
		if o.path == "" && o.overrides.Username == nil && o.overrides.Password == nil {
			if c, e := config.LoadStatus(""); e == nil && (c.Username == "" || c.Password == "") {
				fmt.Fprintln(stderr, "尚未设置账号和密码，请执行 ./szu-net -u 账号 -p 密码")
				return 2
			}
		}
		fmt.Fprintln(stderr, err)
		return 2
	}

	files.configure(cfg)
	if save {
		settings.Info(savedMessage(before, cfg, previousErr))
	}
	if o.logout {
		cfg.Interval = 0
	}
	path := canonicalPath(cfg.Path)
	lock, code := claimSession(ctx, path, o.logout || verify, cfg.Interval == 0, stopOnly, stdout, stderr)
	if lock == nil {
		return code
	}
	defer lock.Close()
	if cfg.Interval > 0 {
		unregister, e := registerMonitor(path)
		if e != nil {
			fmt.Fprintln(stderr, "无法记录监测归属", e)
		} else {
			defer unregister()
		}
	}

	info, _ := os.Stat(cfg.Path)

	m := session{
		monitor: monitor{
			probe: probe, cfg: cfg, client: newClient(cfg.Timeout),
			log: files.logger("监测"), reconnect: files.logger("重连"),
		},
		observed: info, lockPath: path, newClient: newClient, files: files, settings: settings,
	}
	m.changed = m.changedOnDisk
	if cfg.Interval > 0 && watch != nil {
		m.watcher = watch(cfg.Path)
		if m.watcher != nil {
			defer m.watcher.stop()
		} else {
			settings.Debug("文件事件不可用，使用轮询")
		}
	}
	return m.loop(ctx, o, verify, stdout, stderr)
}
