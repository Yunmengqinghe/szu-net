package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type recoveryClient struct {
	fake
	logout func() (srun.Result, error)
}

func (c recoveryClient) Logout(context.Context, string) (srun.Result, error) { return c.logout() }

func TestLogoutBackoffAndLoginWait(t *testing.T) {
	path := configFile(t, "login: {interval: 10m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 622*time.Second)
		defer cancel()
		start := time.Now()
		var probes, logouts, logins int
		client := recoveryClient{fake: fake{
			status: func(context.Context) (srun.State, error) { return srun.Online, nil },
			login:  func(context.Context) (srun.Result, error) { logins++; return srun.LoggedIn, nil },
		}, logout: func() (srun.Result, error) {
			logouts++
			if logouts == 1 {
				return "", errors.New("注销失败")
			}
			return "注销成功", nil
		}}
		var out bytes.Buffer
		code := run(ctx, []string{"-c", path}, func(time.Duration) Client { return client }, &out, &out, nil, func(context.Context, config.Config) bool {
			want := []int{0, 20, 620}
			if probes >= len(want) || time.Since(start) != time.Duration(want[probes])*time.Second {
				t.Fatal("检测时间异常", time.Since(start))
			}
			probes++
			return probes == 3
		})
		data := readLogs(t)
		for _, want := range []string{"[WARN] [重连] 外网持续不可达", "退出账号", "20 秒后复查", "[INFO] [重连] 已退出当前账号", "[INFO] [重连] 重新登录成功", "08:10:20 [INFO] [监测] 外网连接已恢复"} {
			if !strings.Contains(data, want) {
				t.Errorf("缺少 %q，日志为 %s", want, data)
			}
		}
		if strings.Contains(data, "[认证]") || strings.Count(data, "外网连接已恢复") != 1 {
			t.Fatal(data)
		}
		if code != 130 || probes != 3 || logouts != 2 || logins != 1 {
			t.Fatal(code, probes, logouts, logins, out.String())
		}
	})
}

func TestReloadAndDuplicate(t *testing.T) {
	path := configFile(t, "login: {interval: 10m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
		defer cancel()
		logins := 0
		f := fake{login: func(context.Context) (srun.Result, error) { logins++; return srun.LoggedIn, nil }}
		f.status = func(context.Context) (srun.State, error) {
			code, out, diag := execute(ctx, f, "-c", path, "-t", "0")
			if code != 0 || !strings.Contains(out, "已有进程") {
				t.Fatal(code, out, diag)
			}
			return srun.Online, nil
		}
		code, _, diag := execute(ctx, f, "-c", path)
		if code != 0 || logins != 0 {
			t.Fatal(code, logins, diag)
		}
	})
}

type probeTransport func(*http.Request) (*http.Response, error)

func (f probeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestProbeHealth(t *testing.T) {
	c := config.Config{URLs: []string{"https://a.test", "https://b.test"}, Attempts: 3, ProbeTimeout: time.Second}

	client := &http.Client{CheckRedirect: probeClient.CheckRedirect, Transport: probeTransport(func(r *http.Request) (*http.Response, error) {

		code := 503
		if r.URL.Host == "b.test" {
			code = 204
		}
		return &http.Response{StatusCode: code, Body: http.NoBody, Request: r}, nil
	})}
	if !(&networkProbe{client: client}).round(t.Context(), c) {
		t.Fatal("一个网站可用即可")
	}
	c.URLs = []string{"https://a.test"}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var count atomic.Int32
		bad := &http.Client{CheckRedirect: probeClient.CheckRedirect, Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
			count.Add(1)
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": []string{"https://portal.test"}}, Body: http.NoBody, Request: r}, nil
		})}
		if (&networkProbe{client: bad}).check(t.Context(), c) || count.Load() != 3 || time.Since(start) != 10*time.Second {
			t.Fatal("门户重定向不应视为成功", count.Load())
		}
	})
}

func TestAutostartRejectInvalid(t *testing.T) {
	for _, args := range [][]string{{"--autostart", "invalid"}, {"--autostart", "enable", "-l"}, {"--autostart", "enable", "-p", "fake"}} {
		if Run(t.Context(), args, nil, io.Discard, io.Discard) != 2 {
			t.Fatal("无效参数被接受")
		}
	}
}

func TestClearDoesNotCreateConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if Run(t.Context(), []string{"--clear-credentials"}, nil, io.Discard, io.Discard) != 0 {
		t.Fatal("清除失败")
	}
	if files, err := os.ReadDir(home); err != nil || len(files) > 0 {
		t.Fatal(files, err)
	}
}

func TestRecheckAfterUnconfirmedLogout(t *testing.T) {
	for _, tc := range []struct {
		name           string
		state          srun.State
		probes, logins int
	}{
		{"外网已恢复", srun.Online, 2, 0},
		{"门户确认离线", srun.Offline, 1, 1},
		{"门户状态未知", srun.Unknown, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := configFile(t, "login: {interval: 5m}")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 21*time.Second)
				defer cancel()
				var checks, probes, logouts, logins int
				client := recoveryClient{fake: fake{
					status: func(context.Context) (srun.State, error) {
						checks++
						if checks == 1 {
							return srun.Online, nil
						}
						return tc.state, nil
					},
					login: func(context.Context) (srun.Result, error) { logins++; return srun.LoggedIn, nil },
				}, logout: func() (srun.Result, error) { logouts++; return "", errors.New("未确认离线") }}
				code := run(ctx, []string{"-c", path}, func(time.Duration) Client { return client }, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool { probes++; return probes > 1 })
				if code != 130 || checks != 2 || probes != tc.probes || logins != tc.logins || logouts != 1 {
					t.Fatal(code, checks, probes, logins, logouts)
				}
			})
		})
	}
}

func TestClearStopsMonitorCleanly(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	f := fake{status: func(context.Context) (srun.State, error) {
		if err := config.ClearCredentials(path); err != nil {
			t.Fatal(err)
		}
		return srun.Offline, nil
	}}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	code, _, diag := execute(ctx, f, "-c", path)
	if code != 0 || diag != "" || busy(path) {
		t.Fatal(code, diag)
	}
}
