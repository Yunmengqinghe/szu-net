package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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
		{[]string{"-h", "-c", "missing"}, 0, "30m"},
		{[]string{"-bad"}, 2, "bad"},
		{[]string{"-u"}, 2, "-u"},
		{[]string{"status"}, 2, "位置参数"},
		{[]string{"login"}, 2, "位置参数"},
		{[]string{"watch"}, 2, "位置参数"},
		{[]string{"logout"}, 2, "位置参数"},
		{[]string{"-w"}, 2, "-w"},
		{[]string{"--help"}, 0, "--retry-timeout"},
		{[]string{"--config", path, "-T", "0"}, 2, "login.timeout"},
		{[]string{"-c", path, "--retry-timeout=-1s"}, 2, "retry_timeout"},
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
	code := Run(ctx, args, func(timeout time.Duration) Client {
		if timeout != 10*time.Second {
			panic("timeout")
		}
		return f
	}, &out, &diag)
	return code, out.String(), diag.String()
}

func TestRetry(t *testing.T) {
	path := configFile(t, "login: {retry_timeout: 5m}")
	for _, tc := range []struct {
		failures        int
		submitted       bool
		wantCalls, code int
		elapsed         time.Duration
	}{
		{2, false, 3, 0, 90 * time.Second},
		{9, false, 4, 1, 300 * time.Second},
		{1, true, 1, 1, 0},
	} {
		synctest.Test(t, func(t *testing.T) {
			calls := 0
			start := time.Now()
			f := fake{login: func(context.Context) (srun.Result, error) {
				calls++
				if calls <= tc.failures {
					return "", &srun.Failure{Step: "challenge", Reason: "HTTP 503", Temporary: true, Submitted: tc.submitted}
				}
				return srun.LoggedIn, nil
			}}
			code, out, diag := execute(context.Background(), f, "-c", path)
			if calls != tc.wantCalls || time.Since(start) != tc.elapsed || code != tc.code || code == 0 && !strings.Contains(out, "登录成功") || code == 1 && strings.Count(diag, "503") != 1 {
				t.Fatal(calls, code, out, diag)
			}
		})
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
			return srun.AlreadyOnline, nil
		}}
		code, out, diag := execute(ctx, f, "--config", path, "-t", "5m")
		if code != 130 || time.Since(start) != 15*time.Minute || logins != 1 || checks != 4 || !strings.Contains(diag, "WARN") || !strings.Contains(out, "已在线") {
			t.Fatal(checks, logins, code, out, diag)
		}
	})
}

func TestStopOnRejection(t *testing.T) {
	for _, args := range [][]string{{"-t", "30m"}, {}} {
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
	for _, retry := range []string{"0", "5m"} {
		path := configFile(t, "login: {interval: 30m, retry_timeout: "+retry+"}")
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			calls := 0
			start := time.Now()
			f := fake{login: func(context.Context) (srun.Result, error) {
				calls++
				if calls == 1 {
					time.Sleep(2 * time.Minute)
					if retry == "5m" {
						time.AfterFunc(time.Millisecond, cancel)
					}
					return "", &srun.Failure{Step: "IP", Temporary: true}
				}
				if time.Since(start) != 32*time.Minute {
					t.Fatal(time.Since(start))
				}
				time.AfterFunc(time.Second, cancel)
				return srun.AlreadyOnline, nil
			}}
			code, _, diag := execute(ctx, f, "-c", path)
			if code != 130 || retry == "5m" && calls != 1 || retry == "0" && calls != 2 {
				t.Fatal(calls, code, diag)
			}
		})
	}
}

func TestLevels(t *testing.T) {
	for _, level := range []string{"debug", "info", "warn", "error"} {
		path := configFile(t, "log: {level: "+level+"}")
		f := fake{login: func(context.Context) (srun.Result, error) { return srun.LoggedIn, nil }}
		code, out, diag := execute(context.Background(), f, "-c", path)
		if code != 0 || !strings.Contains(out, "登录成功") || strings.Contains(diag, "fake") || strings.Contains(diag, "DEBUG") != (level == "debug") || strings.Contains(diag, "INFO") != (level == "info" || level == "debug") {
			t.Fatal(code, out, diag)
		}
	}
}

func TestUnrecognizedState(t *testing.T) {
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
	}, login: func(context.Context) (srun.Result, error) { t.Fatal("未知状态不应登录"); return "", nil }}
	if code, _, _ := execute(ctx, f, "-c", path, "--interval=1ms"); code != 130 {
		t.Fatal(code)
	}
}

func (f fake) Logout(context.Context, string) (srun.Result, error) {
	panic("登录和监测不应调用注销")
}

func TestBackoffCapAndReset(t *testing.T) {
	path := configFile(t, "login: {retry_timeout: 20m, interval: 10m}")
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
		// 秒数从首次尝试开始计算。第七次成功，下一轮从 30 秒重新退避。
		want := []int64{0, 30, 90, 210, 450, 750, 1050, 1650, 1680}
		if code != 130 || !slices.Equal(starts, want) {
			t.Fatal(code, starts)
		}
	})
}

func TestRollingLimit(t *testing.T) {
	path := configFile(t, "login: {interval: 1s}")
	for _, args := range [][]string{{}, {"--interval=1s"}} {
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
			defer cancel()
			start := time.Now()
			var starts []int64
			f := fake{status: func(context.Context) (srun.State, error) { return srun.Offline, nil }, login: func(context.Context) (srun.Result, error) {
				starts = append(starts, int64(time.Since(start)/time.Second))
				if len(starts) > 6 {
					t.Fatal("限频失效", starts)
				}
				return srun.LoggedIn, nil
			}}
			code, _, _ := execute(ctx, f, append(args, "-c", path)...)
			if code != 130 || !slices.Equal(starts, []int64{0, 1, 2, 60, 61, 62}) || time.Since(start) != 90*time.Second {
				t.Fatal(code, starts)
			}
		})
	}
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
	for _, args := range [][]string{{"-t", "0m"}, {"--interval=0m"}, {"-t", "0s"}, {"-t", "0"}} {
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
		if code != 0 || calls != 1 {
			t.Errorf("%v: code=%d calls=%d %s", args, code, calls, diag)
		}
	}
}

func TestSingleLoginAndAliases(t *testing.T) {
	path := configFile(t, "login: {retry_timeout: 1m}")
	calls := 0
	f := fake{status: func(context.Context) (srun.State, error) {
		t.Fatal("单次登录不应先查状态")
		return srun.Unknown, nil
	}, login: func(context.Context) (srun.Result, error) { calls++; return srun.LoggedIn, nil }}
	var out, diag bytes.Buffer
	code := Run(context.Background(), []string{"--config=" + path, "--username=other", "-u", "001", "--password", "fake", "-T", "2s", "--timeout=4s", "-r", "0"}, func(d time.Duration) Client {
		if d != 4*time.Second {
			t.Fatal(d)
		}
		return f
	}, &out, &diag)
	if calls != 1 || code != 0 || !strings.Contains(out.String(), "登录成功") {
		t.Fatal(calls, code, out.String(), diag.String())
	}
}

func TestRetryDeadline(t *testing.T) {
	path := configFile(t, "")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		calls := 0
		f := fake{login: func(ctx context.Context) (srun.Result, error) {
			calls++
			if calls == 2 {
				<-ctx.Done()
			}
			return "", &srun.Failure{Step: "IP", Temporary: true}
		}}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		code, _, diag := execute(ctx, f, "-c", path, "--retry-timeout=35s")
		if code != 1 || calls != 2 || time.Since(start) != 35*time.Second || !strings.Contains(diag, "重试时限") {
			t.Fatal(code, calls, diag)
		}
	})
}

func TestDailyLogs(t *testing.T) {
	path := configFile(t, "log: {max_days: 2}")
	dir := filepath.Join(filepath.Dir(path), ".szu_net", "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		now := time.Now()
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
	if _, err := os.Stat(filepath.Join(home, ".szu_net", "config.yaml")); !os.IsNotExist(err) {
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

func TestUnknownDoesNotTriggerRetry(t *testing.T) {
	path := configFile(t, "login: {interval: 5m, retry_timeout: 5m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		checks := 0
		f := fake{status: func(context.Context) (srun.State, error) {
			checks++
			return srun.Unknown, &srun.Failure{Step: "查询状态", Temporary: true}
		}}
		code, _, _ := execute(ctx, f, "-c", path)
		if code != 130 || checks != 1 {
			t.Fatal(code, checks)
		}
	})
}

func TestPeriodicRetryExpiry(t *testing.T) {
	path := configFile(t, "login: {interval: 30m, retry_timeout: 5m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 36*time.Minute)
		defer cancel()
		start := time.Now()
		var starts []int64
		f := fake{login: func(context.Context) (srun.Result, error) {
			starts = append(starts, int64(time.Since(start)/time.Second))
			if len(starts) == 5 {
				cancel()
			}
			return "", &srun.Failure{Step: "IP", Temporary: true}
		}}
		code, _, diag := execute(ctx, f, "-c", path)
		if code != 130 || !slices.Equal(starts, []int64{0, 30, 90, 210, 2100}) || !strings.Contains(diag, "达到重试时限") {
			t.Fatal(code, starts, diag)
		}
	})
}

func TestFirstLoginSavesOnlyConfirmedCredentials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, ".szu_net", "config.yaml")
	args := []string{"--username", "001", "-p", "fake", "-r", "5m"}
	for _, f := range []fake{
		{login: func(context.Context) (srun.Result, error) { return srun.AlreadyOnline, nil }},
		{login: func(context.Context) (srun.Result, error) { return "", errors.New("拒绝") }},
	} {
		execute(context.Background(), f, args...)
		if _, err := os.Stat(path); !os.IsNotExist(err) {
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
	if err != nil || strings.Contains(string(data), "retry") {
		t.Fatal("临时参数被保存", err)
	}
	if code, _, diag := execute(context.Background(), success); code != 0 {
		t.Fatal(code, diag)
	}
}

func TestFirstLoginNeverOverwrites(t *testing.T) {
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
		code, _, _ := execute(context.Background(), f, "-u", "001", "-p", "fake")
		if got, err := os.ReadFile(path); code != 0 || err != nil || string(got) != existing {
			t.Fatal("已有配置发生变化", code, err)
		}
	}
}

func TestInitialSaveFailureStillReportsLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	f := fake{login: func(context.Context) (srun.Result, error) {
		if err := os.Rename(filepath.Join(home, ".szu_net"), filepath.Join(home, "moved")); err != nil {
			t.Fatal(err)
		}
		return srun.LoggedIn, nil
	}}
	code, out, diag := execute(context.Background(), f, "-u", "001", "-p", "fake")
	if code != 0 || !strings.Contains(out, "登录成功") || !strings.Contains(diag, "无法保存") || strings.Contains(diag, "fake") {
		t.Fatal(code, out, diag)
	}
}
