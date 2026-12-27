package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

func TestRetriesRestartEveryInterval(t *testing.T) {
	for _, tc := range []struct {
		interval string
		seconds  []int
	}{
		{"5m5s", []int{0, 20, 60, 140, 305, 325}},
		{"5m", []int{0, 20, 60, 140, 300, 320, 360, 440, 600, 620}},
		{"15m", []int{0, 20, 60, 140, 300, 600, 900, 920, 960, 1040, 1200, 1500, 1800, 1820}},
		{"1h", []int{0, 20, 60, 140, 300, 600, 900, 1200, 1500, 1800, 2100, 2400, 2700, 3000, 3300, 3600, 3620, 3660}},
	} {
		t.Run(tc.interval, func(t *testing.T) {
			path := configFile(t, "login: {interval: "+tc.interval+"}")
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), time.Duration(tc.seconds[len(tc.seconds)-1]+1)*time.Second)
				defer cancel()
				var times []int
				checks := 0
				c := fake{status: func(context.Context) (srun.State, error) { checks++; return srun.Offline, nil }, login: func(context.Context) (srun.Result, error) {
					times = append(times, int(time.Since(start)/time.Second))
					if checks != len(times) {
						t.Fatal("没有先查询状态")
					}
					return "", &srun.Failure{Submitted: true, Reason: "响应截断"}
				}}
				code, _, _ := execute(ctx, c, "-c", path)
				if code != 130 || !slices.Equal(times, tc.seconds) {
					t.Fatal(code, times)
				}
			})
		})
	}
}

func TestMonitorRetriesUncodedFailures(t *testing.T) {
	path := configFile(t, "login: {interval: 15m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 31*time.Minute)
		defer cancel()
		failures := []string{"账号或密码错误", "账号已锁定", "需要修改密码", "验证码错误", "获取 challenge 失败", "生成认证字段失败"}
		checks, logins := 0, 0
		c := fake{status: func(context.Context) (srun.State, error) {
			checks++
			return srun.Offline, nil
		}, login: func(context.Context) (srun.Result, error) {
			logins++
			if logins <= len(failures) {
				return "", errors.New(failures[logins-1])
			}
			if logins == len(failures)+1 {
				return srun.LoggedIn, nil
			}
			s, active := activeState(path)
			if !active || s.Suspended || s.Failures != 0 || s.Success.IsZero() {
				t.Fatal(s, active)
			}
			cancel()
			return srun.LoggedIn, nil
		}}
		code, _, _ := execute(ctx, c, "-c", path)
		if code != 130 || checks != len(failures)+2 || checks != logins {
			t.Fatal(code, checks, logins)
		}
	})
}

func TestRetryLeavesRoomForNextCycle(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 321*time.Second)
		defer cancel()
		start := time.Now()
		var times []int
		c := fake{login: func(ctx context.Context) (srun.Result, error) {
			times = append(times, int(time.Since(start)/time.Second))
			if len(times) == 2 {
				<-ctx.Done()
				if time.Since(start) != 290*time.Second {
					t.Fatal(time.Since(start))
				}
				return "", ctx.Err()
			}
			return "", errors.New("认证失败")
		}}
		code, _, _ := execute(ctx, c, "-c", path)
		if code != 130 || !slices.Equal(times, []int{0, 20, 300, 320}) {
			t.Fatal(code, times)
		}
	})
}

func TestStatusMissingAndInvalidConfigRemainPaused(t *testing.T) {
	configFile(t, "")
	if _, err := config.EnsureDefault(); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.LoadStatus("")
	path := cfg.Path
	original := []byte("username: '001'\npassword: fake\nlogin: {interval: 5m}")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 16*time.Minute)
		defer cancel()
		checks, logins := 0, 0
		c := fake{status: func(context.Context) (srun.State, error) {
			checks++
			switch checks {
			case 1:
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				return srun.Online, nil
			case 2:
				var out bytes.Buffer
				code := run(ctx, []string{"-s"}, demoFactory, &out, &out, nil, func(context.Context, config.Config) bool { return true })
				if _, err := os.Stat(path); !os.IsNotExist(err) || code != 0 || !strings.Contains(out.String(), "暂停认证") {
					t.Fatal(code, err, out.String())
				}
				if err := os.WriteFile(path, []byte("username: ["), 0600); err != nil {
					t.Fatal(err)
				}
			case 3:
				time.AfterFunc(time.Second, func() {
					if err := os.WriteFile(path, original, 0600); err != nil {
						t.Error(err)
					}
				})
			}
			return srun.Offline, nil
		}, login: func(context.Context) (srun.Result, error) {
			if checks != 4 {
				t.Fatal("配置无效时恢复认证", checks)
			}
			logins++
			cancel()
			return srun.LoggedIn, nil
		}}
		code, _, _ := execute(ctx, c)
		if code != 130 || logins != 1 {
			t.Fatal(code, logins)
		}
	})
}

func TestStopBeforeSubmission(t *testing.T) {
	for _, online := range []bool{true, false} {
		path := configFile(t, "login: {interval: 5m}")
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			ips, submits := 0, 0
			handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/srun_portal_success":
					ips++
					if online && ips == 3 {
						if err := config.ClearCredentials(path); err != nil {
							t.Fatal(err)
						}
					}
					fmt.Fprint(w, `ip:"192.0.2.1"`)
				case "/cgi-bin/rad_user_info":
					if online {
						fmt.Fprint(w, `callback({"error":"ok","user_name":"001"})`)
					} else {
						fmt.Fprint(w, `callback({"error":"not_online_error"})`)
					}
				case "/cgi-bin/get_challenge":
					if err := config.ClearCredentials(path); err != nil {
						t.Fatal(err)
					}
					fmt.Fprint(w, `callback({"error":"ok","challenge":"fixed"})`)
				default:
					submits++
				}
			})
			code := run(ctx, []string{"-c", path}, func(d time.Duration) Client { return srun.NewTransportClient(localTransport{handler}, d) }, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool { return false })
			if code != 0 || submits != 0 {
				t.Fatal(code, submits)
			}
		})
	}
}

func TestAbandonedStopAndActiveTakeover(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	if err := os.Mkdir(path+".stop", 0700); err != nil {
		t.Fatal(err)
	}
	guard, err := acquire(path + ".takeover.lock")
	if err != nil || guard == nil {
		t.Fatal(err)
	}
	if lock, _ := claimSession(t.Context(), path, false, false, false, io.Discard, io.Discard); lock != nil {
		lock.Close()
		t.Fatal("抢占接管锁")
	}
	guard.Close()
	lock, code := claimSession(t.Context(), path, false, false, false, io.Discard, io.Discard)
	if lock == nil || code != 0 || stopping(path) {
		t.Fatal(code)
	}
	defer lock.Close()
	if _, active := activeState(filepath.Clean(path)); active {
		t.Fatal("单次持锁不等于后台运行")
	}
}

func TestAutomaticLogoutRequiresAllSitesToFail(t *testing.T) {
	for _, tc := range []struct {
		name                         string
		successAt, requests, logouts int
	}{
		{"first site", 1, 1, 0},
		{"second site", 2, 2, 0},
		{"next round", 4, 4, 0},
		{"all failed", 0, 4, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := configFile(t, "login: {interval: 15m}\nnetwork: {attempts: 2, urls: [https://a.test, https://b.test]}")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				var requests, logouts int
				p := networkProbe{client: &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
					requests++
					code := 503
					if requests == tc.successAt {
						code = 204
					}
					return &http.Response{StatusCode: code, Body: http.NoBody, Request: r}, nil
				})}}
				c := recoveryClient{fake: fake{status: func(context.Context) (srun.State, error) { return srun.Online, nil }}, logout: func() (srun.Result, error) {
					logouts++
					return "", errors.New("未确认注销")
				}}
				run(ctx, []string{"-c", path}, func(time.Duration) Client { return c }, io.Discard, io.Discard, nil, p.check)
				if requests != tc.requests || logouts != tc.logouts {
					t.Fatal(requests, logouts)
				}
			})
		})
	}
}

func TestRunningStateDuringRetry(t *testing.T) {
	path := configFile(t, "login: {interval: 15m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		time.AfterFunc(time.Second, func() {
			defer cancel()
			var out bytes.Buffer
			code := run(ctx, []string{"-s", "-c", path}, demoFactory, &out, &out, nil, func(context.Context, config.Config) bool { return true })
			for _, want := range []string{"故障退避", "连续失败", "20 秒", "08:00:20", "门户超时"} {
				if code != 0 || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "fake") {
					t.Errorf("%d %q %s", code, want, out.String())
				}
			}
		})
		execute(ctx, fake{login: func(context.Context) (srun.Result, error) { return "", errors.New("门户超时") }}, "-c", path)
		if _, active := activeState(path); active {
			t.Fatal("退出后仍有监测状态")
		}
	})
}

func TestMaintenanceReservesIdleConfig(t *testing.T) {
	path := configFile(t, "")
	i := installation{path: path}
	lock, err := i.stop(t.Context(), io.Discard)
	if err != nil || lock == nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if !busy(path) {
		t.Fatal("维护期间配置未锁定")
	}
	if second, err := i.stop(t.Context(), io.Discard); err == nil || second != nil {
		t.Fatal("并发维护未被阻止")
	}
}

func TestMissingConfigKeepsCanonicalPath(t *testing.T) {
	dir := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, alias); err != nil {
		t.Skipf("无法创建目录符号链接: %v", err)
	}
	path := filepath.Join(alias, "config.yaml")
	writeFixture(t, path, "")
	want := canonicalPath(path)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := canonicalPath(path); got != want {
		t.Fatalf("配置删除后路径变为 %q，期望 %q", got, want)
	}
}

func TestUnclassifiedRejectionRechecksBeforeLogin(t *testing.T) {
	path := configFile(t, "login: {interval: 15m}")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		var events []string
		submits := 0
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/srun_portal_success":
				fmt.Fprint(w, `ip:"192.0.2.1"`)
			case "/cgi-bin/rad_user_info":
				events = append(events, "status "+time.Since(start).String())
				fmt.Fprint(w, `callback({"error":"not_online_error"})`)
			case "/cgi-bin/get_challenge":
				fmt.Fprint(w, `callback({"error":"ok","challenge":"fixed"})`)
			case "/cgi-bin/srun_portal":
				events = append(events, "login "+time.Since(start).String())
				submits++
				switch submits {
				case 1:
					fmt.Fprint(w, `callback({"res":"fail","error_msg":"拒绝 fake"})`)
				case 2:
					fmt.Fprint(w, `callback({"res":"fail","error":"E1234"})`)
				default:
					fmt.Fprint(w, `callback({"res":"ok"})`)
				}
			default:
				t.Fatal(r.URL.Path)
			}
		})
		code := run(ctx, []string{"-c", path}, func(d time.Duration) Client {
			return srun.NewTransportClient(localTransport{handler}, d)
		}, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool { return true })
		want := []string{"status 0s", "login 0s", "status 20s", "login 20s", "status 1m0s", "login 1m0s"}
		if code != 130 || !slices.Equal(events, want) {
			t.Fatal(code, events)
		}
	})
}

func TestLoginWhenPortalStatusUnavailable(t *testing.T) {
	path := configFile(t, "login: {interval: 15m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		ips, checks, probes, submits := 0, 0, 0, 0
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/srun_portal_success":
				ips++
				if ips <= 2 {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				fmt.Fprint(w, `ip:"192.0.2.1"`)
			case "/cgi-bin/rad_user_info":
				checks++
				w.WriteHeader(http.StatusServiceUnavailable)
			case "/cgi-bin/get_challenge":
				fmt.Fprint(w, `callback({"error":"ok","challenge":"fixed"})`)
			case "/cgi-bin/srun_portal":
				if r.URL.Query().Get("action") != "login" || r.URL.Query().Get("ip") != "192.0.2.1" {
					t.Fatal("应使用重新取得的 IP 登录，不能注销")
				}
				submits++
				fmt.Fprint(w, `callback({"res":"ok"})`)
			default:
				t.Fatal(r.URL.Path)
			}
		})
		code := run(ctx, []string{"-c", path}, func(d time.Duration) Client {
			return srun.NewTransportClient(localTransport{handler}, d)
		}, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool {
			probes++
			return false
		})
		if code != 130 || ips != 4 || checks != 1 || probes != 2 || submits != 1 {
			t.Fatal(code, ips, checks, probes, submits)
		}
	})
}
