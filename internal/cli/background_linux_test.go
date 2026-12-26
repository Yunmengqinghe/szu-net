package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fsnotify/fsnotify"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type backgroundClient struct {
	recoveryClient
	transport *srun.Client
}

// 一个 run 调用贯穿整个测试，虚拟时钟只加速等待。日志、配置写回、
// 限频文件和进程锁均走真实文件系统。模拟门户及检测站点不访问外网。
func TestBackgroundLifecycle(t *testing.T) {
	days := 1
	if os.Getenv("SZU_SOAK") == "background" {
		days = 90
	} else if os.Getenv("SZU_SOAK") == "year" {
		days = 365
	}
	path := configFile(t, "login: {interval: 10m}\nlog: {level: debug}")
	logDir := filepath.Join(filepath.Dir(path), ".szu_net", "logs")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Duration(days)*24*time.Hour)
		defer cancel()
		start := time.Now()
		var checks, logins, logouts, reloads, changes int
		var base sample
		nextSample := start.Add(6 * time.Hour)
		var logCount int
		sampleInterval := 6 * time.Hour
		if days > 1 {
			sampleInterval = 10 * 24 * time.Hour
			if days == 365 {
				sampleInterval = 30 * 24 * time.Hour
			}
		}
		sampleState := func() {
			day := time.Since(start).Hours() / 24
			snap := measure(t, fmt.Sprintf("day %.2f PID=%d checks=%d", day, os.Getpid(), checks), days == 1)
			if base.files == 0 {
				base = snap
			}
			if snap.heap > base.heap+1<<20 || snap.routines > base.routines+2 || snap.files > base.files+2 {
				t.Fatalf("background resource growth: base=%+v current=%+v", base, snap)
			}
			files, err := os.ReadDir(logDir)
			if err != nil {
				t.Fatal(err)
			}
			logCount = len(files)
			if logCount == 0 || logCount > 7 {
				t.Fatal("log retention", logCount)
			}
		}
		portal := recoveryClient{fake: fake{
			status: func(context.Context) (srun.State, error) {
				if !time.Now().Before(nextSample) {
					sampleState()
					nextSample = nextSample.Add(sampleInterval)
				}
				checks++
				if checks%10 == 0 {
					timeout := []string{"8s", "9s"}[changes%2]
					if _, err := config.LoadAndSave(path, config.Overrides{Timeout: &timeout}); err != nil {
						t.Fatal(err)
					}
					changes++
				}
				switch checks % 10 {
				case 1, 2:
					return srun.Unknown, errors.New("status unavailable")
				case 3, 4:
					return srun.Offline, nil
				default:
					return srun.Online, nil
				}
			},
			login: func(context.Context) (srun.Result, error) {
				logins++
				if checks%10 == 3 {
					return "", &srun.Failure{Temporary: true, Step: "login"}
				}
				return srun.LoggedIn, nil
			},
		}, logout: func() (srun.Result, error) {
			logouts++
			if checks%10 == 5 {
				return "", errors.New("logout failed")
			}
			return "注销成功", nil
		}}
		makeClient := func(timeout time.Duration) Client {
			reloads++
			// 同时构造生产环境使用的传输层，验证热加载不会把旧实例留在监测进程里。
			return &backgroundClient{recoveryClient: portal, transport: srun.New(timeout)}
		}
		probe := func(ctx context.Context, c config.Config) bool {
			code := 204
			if checks%10 == 5 || checks%10 == 6 {
				code = 503
			}
			client := &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: code, Body: http.NoBody, Request: r}, nil
			})}
			return (&networkProbe{client: client}).check(ctx, c)
		}
		// 虚拟时钟中不使用系统监听协程。配置在轮内原子替换，等待前即可发现。
		watch := func(string) *configWatch { return &configWatch{events: make(chan fsnotify.Event)} }
		code := run(ctx, []string{"-c", path}, makeClient, io.Discard, io.Discard, watch, probe)
		sampleState()
		if code != 130 || logins == 0 || logouts == 0 || reloads < 2 || reloads < changes || base.files == 0 {
			t.Fatal(code, checks, logins, logouts, reloads, changes)
		}
		t.Logf("days=%d checks=%d logins=%d logouts=%d reloads=%d logs=%d", days, checks, logins, logouts, reloads-1, logCount)
		f, err := acquire(path + ".lock")
		if err != nil || f == nil {
			t.Fatal("lock not released", err)
		}
		f.Close()
	})
}

// 每轮执行一次真实配置替换，虚拟时钟只加速等待。
func TestBackgroundRealReload(t *testing.T) {
	if os.Getenv("SZU_SOAK") != "reload" {
		t.Skip("set SZU_SOAK=reload")
	}
	synctest.Test(t, func(t *testing.T) {
		path := configFile(t, "login: {interval: 10m}")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var base sample
		var checks, created int
		portal := fake{status: func(context.Context) (srun.State, error) {
			checks++
			if checks%2000 == 0 {
				s := measure(t, fmt.Sprintf("PID=%d checks=%d", os.Getpid(), checks), false)
				if base.files == 0 {
					base = s
				}
				if s.heap > base.heap+1<<20 || s.files > base.files+2 || s.routines > base.routines+2 {
					t.Fatal("growth after reload", base, s)
				}
			}
			if checks == 10001 {
				cancel()
				return srun.Unknown, nil
			}
			timeout := []string{"5s", "8s"}[checks%2]
			if _, err := config.LoadAndSave(path, config.Overrides{Timeout: &timeout}); err != nil {
				t.Fatal(err)
			}
			return srun.Online, nil
		}}
		makeClient := func(d time.Duration) Client {
			created++
			return &backgroundClient{recoveryClient: recoveryClient{fake: portal}, transport: srun.New(d)}
		}
		code := run(ctx, []string{"-c", path}, makeClient, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool { return true })
		if code != 130 || created != 10001 {
			t.Fatal(code, created)
		}
	})
}
