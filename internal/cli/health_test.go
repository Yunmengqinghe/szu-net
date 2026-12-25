package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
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
	path := configFile(t, "")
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
		if code != 130 || probes != 3 || logouts != 2 || logins != 1 {
			t.Fatal(code, probes, logouts, logins, out.String())
		}
	})
}

func TestSharedWindowAfterRestart(t *testing.T) {
	path := configFile(t, "") + ".lock"
	synctest.Test(t, func(t *testing.T) {
		f, err := acquire(path)
		if err != nil {
			t.Fatal(err)
		}
		m := monitor{log: slog.Default()}
		if err = m.loadWindow(f); err != nil {
			t.Fatal(err)
		}
		for range 4 {
			m.reserve()
		}
		if err = f.Close(); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Second)
		f, err = acquire(path)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		n := monitor{}
		if err = n.loadWindow(f); err != nil {
			t.Fatal(err)
		}
		if got, _ := n.reserve(); got != 59*time.Second {
			t.Fatal(got)
		}
	})
}

func TestReloadAndDuplicate(t *testing.T) {
	path := configFile(t, "")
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
		if code != 0 || logins != 1 || !strings.Contains(diag, "重新加载") {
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
	if !probeRound(t.Context(), client, c) {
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
		if checkNetwork(t.Context(), bad, c) || count.Load() != 3 || time.Since(start) != 10*time.Second {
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
