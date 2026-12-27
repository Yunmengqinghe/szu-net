package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"szu-net/internal/autostart"
	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type fake struct {
	login  func(context.Context) (srun.Result, error)
	status func(context.Context) (srun.State, error)
}

func (f fake) Login(ctx context.Context, u, p, offlineIP string) (srun.Result, error) {
	if u != "001" || p != "fake" {
		panic("凭据合并错误")
	}
	return f.login(ctx)
}
func (f fake) Status(ctx context.Context) (srun.Session, error) {
	if f.status == nil {
		return srun.Session{State: srun.Offline, IP: "192.0.2.1"}, nil
	}
	state, err := f.status(ctx)
	return srun.Session{State: state, IP: "192.0.2.1"}, err
}

func configFile(t *testing.T, extra string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, "config.yaml")
	if err := os.WriteFile(path, []byte("username: '001'\npassword: fake\n"+extra), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNoRequests(t *testing.T) {
	path := configFile(t, "")
	for _, tc := range []struct {
		args []string
		code int
		want string
	}{
		{[]string{"-h", "-c", "missing"}, 0, "15m"},
		{[]string{"-bad"}, 2, "bad"},
		{[]string{"-u"}, 2, "-u"},
		{[]string{"status"}, 2, "位置参数"},
		{[]string{"login"}, 2, "位置参数"},
		{[]string{"watch"}, 2, "位置参数"},
		{[]string{"logout"}, 2, "位置参数"},
		{[]string{"-w"}, 2, "-w"},
		{[]string{"--help"}, 0, "--timeout"},
		{[]string{"--config", path, "-T", "-1s"}, 2, "login.timeout"},
		{[]string{"-c", path, "--retry-timeout=-1s"}, 2, "retry-timeout"},
		{[]string{"-c", "missing"}, 2, "missing"},
		{[]string{"-c="}, 2, "-c"},
		{[]string{"-c", path, "-t", "-1s"}, 2, "interval"},
		{[]string{"-c", path, "-p="}, 2, "password"},
		{[]string{"-l", "-c", "missing"}, 2, "missing"},
	} {
		var out, diag bytes.Buffer
		code := Run(context.Background(), tc.args, nil, &out, &diag)
		if code != tc.code || !strings.Contains(out.String()+diag.String(), tc.want) {
			t.Errorf("%s => %d %s %s", tc.args, code, &out, &diag)
		}
	}
}

func execute(ctx context.Context, f fake, args ...string) (int, string, string) {
	var out, diag bytes.Buffer
	code := run(ctx, args, func(timeout time.Duration) Client {
		if timeout != 10*time.Second {
			panic("timeout")
		}
		return f
	}, &out, &diag, nil, func(context.Context, config.Config) bool { return true })
	return code, out.String(), diag.String()
}

func TestSingleFailure(t *testing.T) {
	path := configFile(t, "login: {interval: 0, retry_timeout: 1m}")
	calls := 0
	f := fake{login: func(context.Context) (srun.Result, error) {
		calls++
		return "", &srun.Failure{Step: "challenge", Temporary: true}
	}}
	if code, _, _ := execute(t.Context(), f, "-c", path); code != 1 || calls != 1 {
		t.Fatal(code, calls)
	}
}
func TestPeriodicStatus(t *testing.T) {
	path := configFile(t, "")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		states := []srun.State{srun.Online, srun.Unknown, srun.Offline, srun.Online}
		checks, logins := 0, 0
		start := time.Now()
		f := fake{status: func(context.Context) (srun.State, error) {
			checks++
			if checks == 4 {
				cancel()
			}
			return states[checks-1], nil
		}, login: func(context.Context) (srun.Result, error) {
			logins++
			if checks != 3 {
				t.Fatal(checks)
			}
			return srun.LoggedIn, nil
		}}
		code, out, diag := execute(ctx, f, "--config", path, "-t", "5m")
		if code != 130 || time.Since(start) != 15*time.Minute || logins != 1 || checks != 4 || !strings.Contains(out, "已在线") {
			t.Fatal(checks, logins, code, out, diag)
		}
	})
}

func TestSingleRejection(t *testing.T) {
	for _, args := range [][]string{{"-t", "0", "-p", "fake"}, {}} {
		path := configFile(t, "login: {retry_timeout: 5m}")
		calls := 0
		f := fake{status: func(context.Context) (srun.State, error) { return srun.Offline, nil }, login: func(context.Context) (srun.Result, error) {
			calls++
			if calls > 1 {
				t.Fatal("重复提交")
			}
			return "", errors.New("拒绝")
		}}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		code, _, diag := execute(ctx, f, append(args, "-c", path)...)
		cancel()
		if code != 1 || calls != 1 || strings.Count(diag, "拒绝") != 1 {
			t.Fatal(code, diag)
		}
	}
}

func TestIntervalAndCancel(t *testing.T) {
	path := configFile(t, "login: {interval: 10m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
		defer cancel()
		calls := 0
		f := fake{login: func(context.Context) (srun.Result, error) { calls++; return "", &srun.Failure{Temporary: true} }}
		code, _, _ := execute(ctx, f, "-c", path)
		if code != 130 || calls != 1 {
			t.Fatal(code, calls)
		}
	})
}
func TestLevels(t *testing.T) {
	for _, level := range []string{"debug", "info", "warn", "error"} {
		path := configFile(t, "log: {level: "+level+"}")
		f := fake{login: func(context.Context) (srun.Result, error) { return srun.LoggedIn, nil }}
		code, out, diag := execute(context.Background(), f, "-c", path)
		data := readLogs(t)
		if strings.Contains(data, "[INFO] [认证]") != (level == "debug" || level == "info") || (level == "warn" || level == "error") && data != "" {
			t.Fatal(level, data)
		}
		if code != 0 || !strings.Contains(out, "登录成功") || strings.Contains(diag, "fake") || diag != "" {
			t.Fatal(code, out, diag)
		}
	}
}

func TestUnknownWithWorkingInternet(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := configFile(t, "")
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		f := fake{status: func(context.Context) (srun.State, error) {
			calls++
			if calls == 2 {
				cancel()
			}
			return srun.State(99), nil
		}, login: func(context.Context) (srun.Result, error) { t.Fatal("外网可用时不应登录"); return "", nil }}
		if code, _, _ := execute(ctx, f, "-c", path, "--interval=5m"); code != 130 {
			t.Fatal(code)
		}
	})
}

func (f fake) Logout(context.Context, string) (srun.Result, error) {
	panic("登录和监测不应调用注销")
}

func TestBackoffCapAndReset(t *testing.T) {
	path := configFile(t, "login: {retry_timeout: 0, interval: 10m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		start := time.Now()
		var starts []int64
		f := fake{status: func(context.Context) (srun.State, error) { return srun.Offline, nil },
			login: func(context.Context) (srun.Result, error) {
				starts = append(starts, int64(time.Since(start)/time.Second))
				switch len(starts) {
				case 7:
					return srun.LoggedIn, nil
				case 9:
					cancel()
				}
				return "", &srun.Failure{Step: "IP", Temporary: true}
			}}
		code, _, _ := execute(ctx, f, "-c", path)
		// 秒数从首次尝试开始计算。第七次成功，下一轮从 20 秒重新退避。
		want := []int64{0, 20, 60, 140, 300, 600, 620, 1220, 1240}
		if code != 130 || !slices.Equal(starts, want) {
			t.Fatal(code, starts)
		}
	})
}

func TestRecoverDuringBackoff(t *testing.T) {
	path := configFile(t, "login: {retry_timeout: 5m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		calls, checks := 0, 0
		f := fake{status: func(context.Context) (srun.State, error) {
			checks++
			if checks == 1 {
				return srun.Offline, nil
			}
			return srun.Online, nil
		}, login: func(context.Context) (srun.Result, error) {
			calls++
			return "", &srun.Failure{Step: "challenge", Temporary: true}
		}}
		code, out, _ := execute(ctx, f, "--config", path, "-t", "5m")
		if code != 130 || calls != 1 || checks != 2 || !strings.Contains(out, "已在线") {
			t.Fatal(code, calls, checks, out)
		}
	})
}

func TestZeroIntervalOverridesSchedule(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	for _, args := range [][]string{{"-t", "0m"}, {"--interval=0m"}, {"-t", "default"}, {"-t", "0s"}, {"-t", "0"}} {
		calls := 0
		f := fake{
			status: func(context.Context) (srun.State, error) {
				t.Fatal("单次登录不应先查状态")
				return srun.Unknown, nil
			},
			login: func(context.Context) (srun.Result, error) {
				calls++
				return srun.LoggedIn, nil
			},
		}
		code, _, diag := execute(t.Context(), f, append([]string{"-c", path}, args...)...)
		if code != 0 || calls != 0 {
			t.Errorf("%v: code=%d calls=%d %s", args, code, calls, diag)
		}
	}
}

func TestSingleLoginAndAliases(t *testing.T) {
	path := configFile(t, "login: {retry_timeout: 1m}")
	calls := 0
	f := fake{status: func(context.Context) (srun.State, error) {
		if calls == 0 {
			t.Fatal("单次登录不应先查状态")
		}
		return srun.Unknown, nil
	}, login: func(context.Context) (srun.Result, error) { calls++; return srun.LoggedIn, nil }}
	var out, diag bytes.Buffer
	code := Run(context.Background(), []string{"--config=" + path, "-t", "0", "--username=other", "-u", "001", "--password", "fake", "-T", "2s", "--timeout=4s"}, func(d time.Duration) Client {
		if d != 4*time.Second {
			t.Fatal(d)
		}
		return f
	}, &out, &diag)
	if calls != 1 || code != 0 || !strings.Contains(out.String(), "登录成功") {
		t.Fatal(calls, code, out.String(), diag.String())
	}
}

func TestDailyLogs(t *testing.T) {
	path := configFile(t, "log: {max_days: 2, level: debug}")
	dir := filepath.Join(filepath.Dir(path), ".szu_net", "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		now := time.Now().In(logZone)
		name := func(delta int) string {
			return filepath.Join(dir, now.AddDate(0, 0, delta).Format(time.DateOnly)+".log")
		}
		for _, file := range []string{name(-2), name(-1), name(0), filepath.Join(dir, "notes.log"), filepath.Join(dir, "2000-99-99.log")} {
			if err := os.WriteFile(file, []byte("existing\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		calls := 0
		f := fake{status: func(context.Context) (srun.State, error) {
			calls++
			if calls == 3 {
				cancel()
			}
			return srun.Online, nil
		}}
		code, _, _ := execute(ctx, f, "-c", path, "-t", "24h")
		if code != 130 {
			t.Fatal(code)
		}
		for _, file := range []string{name(-2), name(-1)} {
			if _, err := os.Stat(file); !os.IsNotExist(err) {
				t.Fatal(file, err)
			}
		}
		for _, file := range []string{name(1), name(2), filepath.Join(dir, "notes.log"), filepath.Join(dir, "2000-99-99.log")} {
			if _, err := os.Stat(file); err != nil {
				t.Fatal(file, err)
			}
		}
	})
}

func TestFileLogAppendAndPrivacy(t *testing.T) {
	path := configFile(t, "log: {level: debug}")
	f := fake{login: func(context.Context) (srun.Result, error) { return srun.LoggedIn, nil }}
	dir := filepath.Join(filepath.Dir(path), ".szu_net", "logs")
	for range 2 {
		if code, _, diag := execute(context.Background(), f, "-c", path); code != 0 {
			t.Fatal(code, diag)
		}
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal(err, files)
	}
	data, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil || strings.Count(string(data), "登录成功") != 2 || !strings.Contains(string(data), "DEBUG") || strings.Contains(string(data), "fake") {
		t.Fatal(err, string(data))
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "config.yaml")); !os.IsNotExist(err) {
		t.Fatal("自动保存了凭据")
	}
}

func TestFirstRunWithoutCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	var out, diag bytes.Buffer
	if code := Run(context.Background(), nil, nil, &out, &diag); code != 2 {
		t.Fatal(code)
	}
	if info, err := os.Stat(filepath.Join(home, ".szu_net", "logs")); err != nil || !info.IsDir() {
		t.Fatal(err)
	}
	if c, err := config.LoadStatus(""); err != nil || c.Username != "" || c.Password != "" || len(c.URLs) != 2 || c.Interval != 0 || !strings.Contains(diag.String(), "-u 账号") {
		t.Fatal(err)
	}
}

func TestLogFallback(t *testing.T) {
	path := configFile(t, "")
	base := filepath.Join(filepath.Dir(path), ".szu_net")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "logs"), []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	f := fake{login: func(context.Context) (srun.Result, error) { return srun.AlreadyOnline, nil }}
	code, out, diag := execute(context.Background(), f, "--config", path)
	if code != 0 || !strings.Contains(diag, "仅输出到终端") || !strings.Contains(out, "已在线") {
		t.Fatal(code, out, diag)
	}
}

func TestStatusFailureLoginFallback(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 75*time.Second)
		defer cancel()
		start := time.Now()
		var checks []int64
		f := fake{status: func(context.Context) (srun.State, error) {
			checks = append(checks, int64(time.Since(start)/time.Second))
			return srun.Unknown, errors.New("查询失败")
		}}
		logins, probes := 0, 0
		f.login = func(context.Context) (srun.Result, error) {
			logins++
			if logins < 3 {
				return "", errors.New("获取 IP 失败")
			}
			return srun.LoggedIn, nil
		}
		code := run(ctx, []string{"-c", path}, func(time.Duration) Client { return f }, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool { probes++; return false })
		if code != 130 || !slices.Equal(checks, []int64{0, 20, 60}) || probes != 3 || logins != 3 {
			t.Fatal(code, checks, probes, logins)
		}
	})
}
func TestFirstLoginSavesOnlyConfirmedCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, ".szu_net", "config.yaml")
	args := []string{"-t", "0", "--username", "001", "-p", "fake"}
	for _, f := range []fake{
		{login: func(context.Context) (srun.Result, error) { return srun.AlreadyOnline, nil }},
		{login: func(context.Context) (srun.Result, error) { return "", errors.New("拒绝") }},
	} {
		execute(context.Background(), f, args...)
		if c, err := config.LoadStatus(path); err != nil || c.Username != "" || c.Password != "" {
			t.Fatal("未认证凭据被保存", err)
		}
	}
	success := fake{login: func(context.Context) (srun.Result, error) { return srun.LoggedIn, nil }}
	code, out, diag := execute(context.Background(), success, args...)
	if code != 0 || !strings.Contains(out, "登录成功") || strings.Contains(diag, "fake") {
		t.Fatal(code, out, diag)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		t.Fatal(info.Mode())
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "retry_timeout") {
		t.Fatal("不应生成退避配置", err)
	}
	if code, _, diag := execute(context.Background(), success); code != 0 {
		t.Fatal(code, diag)
	}
}

func TestFirstLoginRaceAndExplicitUpdate(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, ".szu_net", "config.yaml")
	const existing = "username: other\npassword: original\n# 留下这行\n"
	for _, late := range []bool{true, false} {
		f := fake{login: func(context.Context) (srun.Result, error) {
			if late {
				if err := os.WriteFile(path, []byte(existing), 0600); err != nil {
					t.Fatal(err)
				}
			}
			return srun.LoggedIn, nil
		}}
		code, _, _ := execute(context.Background(), f, "-u", "001", "-p", "fake", "-t", "0")
		got, err := os.ReadFile(path)
		if !late {
			cfg, loadErr := config.Load(path, config.Overrides{})
			if loadErr != nil || cfg.Username != "001" || cfg.Password != "fake" || !strings.Contains(string(got), "留下这行") {
				t.Fatal("账号密码更新失败", loadErr)
			}
		} else if code != 0 || err != nil || string(got) != existing {
			t.Fatal("已有配置发生变化", code, err)
		}
	}
}

func TestInitialSaveFailureStillReportsLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	f := fake{login: func(context.Context) (srun.Result, error) {
		// 认证期间目标路径被目录占用。Windows 不允许重命名含有打开锁文件的目录。
		if err := os.Remove(filepath.Join(home, ".szu_net", "config.yaml")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(home, ".szu_net", "config.yaml"), 0700); err != nil {
			t.Fatal(err)
		}
		return srun.LoggedIn, nil
	}}
	code, out, diag := execute(context.Background(), f, "-u", "001", "-p", "fake", "-t", "0")
	if code != 0 || !strings.Contains(out, "登录成功") || !strings.Contains(diag, "无法保存") || strings.Contains(diag, "fake") {
		t.Fatal(code, out, diag)
	}
}

func TestPersistAndResetSettings(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	success := fake{login: func(context.Context) (srun.Result, error) { return srun.LoggedIn, nil }}
	run := func(args ...string) {
		t.Helper()
		code := Run(t.Context(), append([]string{"-c", path}, args...), func(time.Duration) Client { return success }, &bytes.Buffer{}, &bytes.Buffer{})
		if code != 0 {
			t.Fatalf("exit %d", code)
		}
	}
	run("-t", "0m", "-T", "3s", "--log-level", "warn", "--log-max-days", "14")
	c, err := config.Load(path, config.Overrides{})
	if err != nil || c.Interval != 0 || c.Timeout != 3*time.Second || c.Level != "warn" || c.MaxDays != 14 {
		t.Fatal("未保存设置", err)
	}
	run("--clear-credentials")
	data, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(data), "fake") || !strings.Contains(string(data), `username: ""`) {
		t.Fatal("未清除凭据", err)
	}
	run("-u", "001", "-p", "fake", "-T", "0", "--log-level", "default", "--log-max-days", "0")
	c, err = config.Load(path, config.Overrides{})
	if err != nil || c.Timeout != 10*time.Second || c.Level != "info" || c.MaxDays != 7 {
		t.Fatal("未恢复默认值", err)
	}
}

func TestDefaultFlagsMatchInitialConfig(t *testing.T) {
	path := configFile(t, "login: {interval: 1m, timeout: 3s, retry_timeout: 2s}\nnetwork: {urls: [https://example.org], timeout: 2s, attempts: 4}\nlog: {level: warn, max_days: 20}\n")
	if _, err := config.EnsureDefault(); err != nil {
		t.Fatal(err)
	}
	initial, err := config.LoadStatus("")
	if err != nil {
		t.Fatal(err)
	}
	code, _, diag := execute(t.Context(), fake{}, "-c", path, "-t", "default", "-T", "default", "--network-urls", "default", "--network-timeout", "default", "--network-attempts", "default", "--log-level", "default", "--log-max-days", "default")
	if code != 0 {
		t.Fatal(code, diag)
	}
	got, err := config.Load(path, config.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "001" || got.Password != "fake" || got.Interval != initial.Interval || got.Timeout != initial.Timeout || strings.Join(got.URLs, ",") != strings.Join(initial.URLs, ",") || got.ProbeTimeout != initial.ProbeTimeout || got.Attempts != initial.Attempts || got.Level != initial.Level || got.MaxDays != initial.MaxDays {
		t.Fatal("命令行恢复值与首次生成的配置不一致")
	}
}

func TestRejectedUpdateStopsBeforeMonitoring(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	if err := os.WriteFile(path, []byte("username: '001'\npassword: previous\nlogin: {interval: 5m}"), 0600); err != nil {
		t.Fatal(err)
	}
	f := fake{login: func(context.Context) (srun.Result, error) { return "", errors.New("账号或密码错误") }, status: func(context.Context) (srun.State, error) {
		t.Fatal("凭据验证失败时不应监测")
		return srun.Unknown, nil
	}}
	code, _, diag := execute(t.Context(), f, "-c", path, "-p", "fake")
	c, err := config.Load(path, config.Overrides{})
	if code != 1 || !strings.Contains(diag, "账号或密码错误") || err != nil || c.Password != "previous" || busy(path) {
		t.Fatal(code, diag, err)
	}
}

func TestAutostartOutput(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd stub")
	}
	if _, err := os.Stat("/etc/openwrt_release"); err == nil {
		t.Skip("OpenWrt")
	}
	path := configFile(t, "login: {interval: 5m}")
	dir := filepath.Dir(path)
	t.Setenv("PATH", dir)
	stub := "#!/bin/sh\ncase \"$*\" in\n  *show*) printf 'UnitFileState=enabled\\nActiveState=active\\n' ;;\nesac\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args      []string
		want, not []string
	}{
		{[]string{"--autostart", "status"}, []string{"自启动：未启用"}, []string{"服务："}},
		{[]string{"--autostart", "enable"}, []string{"自启动：已启用", "服务：运行中"}, nil},
		{[]string{"--autostart", "status"}, []string{"自启动：已启用", "服务：运行中"}, nil},
		{[]string{"--autostart", "disable"}, []string{"自启动：未启用"}, []string{"服务："}},
		{[]string{"--autostart", "status"}, []string{"自启动：未启用"}, []string{"服务："}},
	} {
		code, out, diag := execute(t.Context(), fake{}, append([]string{"-c", path}, tc.args...)...)
		ok := code == 0
		for _, want := range tc.want {
			ok = ok && strings.Contains(out, want)
		}
		for _, not := range tc.not {
			ok = ok && !strings.Contains(out, not)
		}
		if !ok {
			t.Fatal(tc.args, code, out, diag)
		}
	}
}

func skipNonSystemd(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("systemd stub")
	}
	if _, err := os.Stat("/etc/openwrt_release"); err == nil {
		t.Skip("OpenWrt")
	}
}

// 操作已生效但查询状态失败时，不能报告成操作失败。
func TestAutostartStateQueryFailure(t *testing.T) {
	skipNonSystemd(t)
	path := configFile(t, "login: {interval: 5m}")
	dir := filepath.Dir(path)
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\ncase \"$*\" in\n  *show*) exit 1 ;;\nesac\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	code, out, diag := execute(t.Context(), fake{}, "-c", path, "--autostart", "enable")
	if code != 0 || !strings.Contains(out, "自启动：已启用") || strings.Contains(out, "服务：") || !strings.Contains(diag, "无法确认自启动状态") {
		t.Fatal(code, out, diag)
	}
}

// 注册失败时错误走 stderr 并返回非零，不打印成功状态。
func TestAutostartFailure(t *testing.T) {
	skipNonSystemd(t)
	path := configFile(t, "login: {interval: 5m}")
	dir := filepath.Dir(path)
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	code, out, diag := execute(t.Context(), fake{}, "-c", path, "--autostart", "enable")
	if code != 1 || strings.Contains(out, "自启动：") || diag == "" {
		t.Fatal(code, out, diag)
	}
}

// 自启动服务未运行时关闭自启动，不应再派生一个普通后台进程。
func TestAutostartDisableWithoutRunningService(t *testing.T) {
	skipNonSystemd(t)
	path := configFile(t, "login: {interval: 5m}")
	dir := filepath.Dir(path)
	t.Setenv("PATH", dir)
	if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\ncase \"$*\" in\n  *show*) printf 'UnitFileState=enabled\\nActiveState=inactive\\n' ;;\nesac\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := autostart.Manage(t.Context(), "enable", path, io.Discard); err != nil {
		t.Fatal(err)
	}
	lock, err := acquire(canonicalPath(path) + ".lock")
	if err != nil || lock == nil {
		t.Fatal(err)
	}
	defer lock.Close()
	code, out, diag := execute(t.Context(), fake{}, "-c", path, "--autostart", "disable")
	if code != 0 || !strings.Contains(out, "自启动：未启用") || strings.Contains(out, "已有进程运行") {
		t.Fatal(code, out, diag)
	}
}

func TestPanelAutoLabel(t *testing.T) {
	skipNonSystemd(t)
	path := configFile(t, "login: {interval: 5m}")
	dir := filepath.Dir(path)
	t.Setenv("PATH", dir)
	write := func(script string) {
		if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("#!/bin/sh\nexit 0\n")
	if got := autoLabel(t.Context(), path); got != "未开启" {
		t.Fatal(got)
	}
	write("#!/bin/sh\ncase \"$*\" in\n  *show*) printf 'UnitFileState=enabled\\nActiveState=active\\n' ;;\nesac\nexit 0\n")
	if err := autostart.Manage(t.Context(), "enable", path, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := autoLabel(t.Context(), path); got != "已开启（服务运行中）" {
		t.Fatal(got)
	}
	write("#!/bin/sh\ncase \"$*\" in\n  *show*) printf 'UnitFileState=enabled\\nActiveState=inactive\\n' ;;\nesac\nexit 0\n")
	if got := autoLabel(t.Context(), path); got != "已开启（服务未运行）" {
		t.Fatal(got)
	}
	write("#!/bin/sh\nexit 1\n")
	if got := autoLabel(t.Context(), path); got != "未知" {
		t.Fatal(got)
	}
}

// 卸载预览不需要网络，检查统一的标签输出。
func TestUninstallPreviewOutput(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	home := filepath.Dir(path)
	t.Setenv("PATH", home)
	var out, diag bytes.Buffer
	if err := maintain(t.Context(), options{uninstall: true, path: path}, nil, &out, &diag); err != nil {
		t.Fatal(err, out.String(), diag.String())
	}
	s := out.String()
	for _, want := range []string{"程序：", "配置：" + path, "监测：未运行", "自启动：未启用", "仅预览。核对路径后加 --yes 执行"} {
		if !strings.Contains(s, want) {
			t.Fatal(want, s)
		}
	}
	for _, old := range []string{"程序  ", "配置  ", "监测 ", "已找到匹配的自启动项"} {
		if strings.Contains(s, old) {
			t.Fatal(old, s)
		}
	}
}

func TestAutostartDefaultAndExistingInterval(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd stub")
	}
	if _, err := os.Stat("/etc/openwrt_release"); err == nil {
		t.Skip("OpenWrt")
	}
	for _, tc := range []struct {
		input string
		want  time.Duration
	}{{"0", 15 * time.Minute}, {"5m", 5 * time.Minute}} {
		path := configFile(t, "login: {interval: "+tc.input+"}")
		dir := filepath.Dir(path)
		t.Setenv("PATH", dir)
		if err := os.WriteFile(filepath.Join(dir, "systemctl"), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
		code, _, diag := execute(t.Context(), fake{}, "-c", path, "--autostart", "enable")
		cfg, err := config.Load(path, config.Overrides{})
		if code != 0 || err != nil || cfg.Interval != tc.want {
			t.Fatal(code, diag, err, cfg.Interval)
		}
	}
}
