package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"szu-net/internal/autostart"
	"szu-net/internal/config"
	"szu-net/internal/platform"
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
	if o.checkConfig {
		data, err := config.Check(o.path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
		if data != nil {
			fmt.Fprintln(stdout, checkMigration)
		} else {
			fmt.Fprintln(stdout, checkOK)
		}
		return 0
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
	if o.path == "" && !o.status && !o.clear && o.autostart == "" {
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
			path := o.path
			if path == "" {
				if base, err := config.UserDir(); err == nil {
					path = filepath.Join(base, "config.yaml")
				}
			}
			if snapshot, active := activeState(path); active {
				panel(ctx, stdout, srun.Session{}, config.Config{Path: path}, true, "", snapshot)
			}
			return 2
		}
		session, e := newClient(c.Timeout).Status(ctx)
		net := "不可达"
		if probe(ctx, c) {
			net = "可用"
		}
		snapshot, running := activeState(c.Path)
		panel(ctx, stdout, session, c, running, net, snapshot)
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
		state, err := autostart.Inspect(ctx, o.path)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		printAutostart(stdout, state)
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
		// 只有系统服务确实在运行时，关闭自启动才会停掉监测，需要转回普通后台。
		service, e := autostart.Inspect(ctx, o.path)
		if e != nil || service.Running {
			if c, e := config.LoadStatus(o.path); e == nil {
				resume = c.Interval > 0 && busy(c.Path)
			}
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
	if o.autostart == "enable" && platform.IsOpenWrt() {
		check, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		for {
			service, err := autostart.Inspect(check, o.path)
			if s, active := activeState(o.path); err == nil && service.Enabled && active {
				if !s.Service {
					fmt.Fprintln(stdout, "普通后台监测仍在运行，系统服务将在下次开机时接管")
					break
				}
				if service.Running {
					break
				}
			}
			if !wait(check, 250*time.Millisecond) {
				return fail(1, errors.New("已注册自启动，但未确认 OpenWrt 服务接管监测，请用 -s 核对当前状态"))
			}
		}
	}
	state, err := autostart.Inspect(ctx, o.path)
	if err != nil {
		// 操作已经生效，查询状态失败不能报告成操作失败。
		state = autostart.State{Enabled: o.autostart == "enable"}
		log.Warn(action+"完成，但无法确认状态", "原因", err)
		fmt.Fprintln(stderr, "无法确认自启动状态：", err)
	} else {
		log.Info(action + "完成")
	}
	printAutostart(stdout, state)
	if resume {
		args := []string{}
		if o.path != "" {
			args = []string{"-c", o.path}
		}
		return detach(ctx, args, stdout, stderr)
	}
	return 0
}

// 与状态面板的“开机自启”和监测状态保持一致，成功操作后总是打印。
func printAutostart(out io.Writer, state autostart.State) {
	if state.Enabled {
		fmt.Fprintln(out, "自启动：已启用")
	} else {
		fmt.Fprintln(out, "自启动：未启用")
	}
	if !state.Installed {
		return
	}
	if state.Running {
		fmt.Fprintln(out, "服务：运行中")
	} else {
		fmt.Fprintln(out, "服务：未运行")
	}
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
	replacing := verify && busy(path)
	lock, code := claimSession(ctx, path, o.logout || verify, cfg.Interval == 0, stopOnly, stdout, stderr)
	if lock == nil {
		return code
	}
	defer lock.Close()
	var state *stateWriter
	if cfg.Interval > 0 {
		var runtimeDir string
		state, err = newStateWriter()
		if err == nil {
			defer state.close()
			runtimeDir = state.dir
		} else {
			settings.Warn("无法创建运行状态目录", "原因", err)
		}
		unregister, e := registerMonitor(path, runtimeDir)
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
		state: state, observed: info, lockPath: path, newClient: newClient, files: files, settings: settings,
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
	code = m.loop(ctx, o, verify, stdout, stderr)
	if replacing && code == 1 {
		fmt.Fprintln(stderr, "原监测已停止，请核对凭据后用原配置重新启动监测")
	}
	return code
}
