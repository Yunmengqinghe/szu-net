package srun_test

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"time"

	"szu-net/internal/cli"
	"szu-net/internal/srun"
)

// 从 CLI 到 HTTP 的完整链路，只有门户由本地服务器替代。
func TestPortalFlow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, mode := range []string{"timeout", "watch", "cancel", "switch", "online", "unknown"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
			defer cancel()
			var ips, checks, challenges, submits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/srun_portal_success":
					if ips.Add(1) == 2 && mode == "switch" {
						fmt.Fprint(w, `ip:"192.0.2.2"`)
						return
					}
					fmt.Fprint(w, `ip:"192.0.2.1"`)
				case "/cgi-bin/rad_user_info":
					if mode == "online" {
						checks.Add(1)
						fmt.Fprint(w, `callback({"error":"ok","user_name":"001","sum_bytes":1073741824,"sum_seconds":"3661","user_balance":0,"products_name":"校园网"})`)
						return
					}
					if mode == "unknown" {
						checks.Add(1)
						w.WriteHeader(503)
						return
					}
					if mode == "timeout" || mode == "cancel" {
						fmt.Fprint(w, `callback({"error":"not_online_error"})`)
						return
					}
					if mode == "switch" {
						if checks.Add(1) == 1 {
							fmt.Fprint(w, `callback({"error":"not_online_error"})`)
						} else {
							cancel()
						}
						return
					}
					checks.Add(1)
					fmt.Fprint(w, `callback({"error":"not_online_error"})`)
				case "/cgi-bin/get_challenge":
					challenges.Add(1)
					fmt.Fprint(w, `callback({"error":"ok","challenge":"fixed"})`)
				case "/cgi-bin/srun_portal":
					submits.Add(1)
					if mode == "watch" && checks.Load() != 1 {
						t.Error("未确认离线就登录")
					}
					if mode == "timeout" || mode == "cancel" {
						w.(http.Flusher).Flush()
						if mode == "cancel" {
							cancel()
						}
						<-r.Context().Done()
						return
					}
					fmt.Fprint(w, `callback({"res":"ok"})`)
					if mode == "watch" {
						time.AfterFunc(200*time.Millisecond, cancel)
					}
				default:
					t.Error(r.URL.Path)
				}
			}))
			defer srv.Close()
			file := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(file, []byte("username: '001'\npassword: fake\nlogin: {timeout: 500ms, retry_timeout: 5m}\nlog: {level: debug}"), 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"-c", file}
			if mode == "watch" || mode == "switch" {
				args = []string{"--internal-service", "-c", file, "--interval", "5m"}
			}
			var out, diag bytes.Buffer
			code := cli.Run(ctx, args, func(d time.Duration) cli.Client { return srun.NewTestClient(srv.URL, d) }, &out, &diag)
			if mode == "online" && (!strings.Contains(out.String(), "1.00 GB") || !strings.Contains(out.String(), "1小时1分1秒") || !strings.Contains(out.String(), "¥ 0.00") || !strings.Contains(out.String(), "校园网")) {
				t.Fatal(out.String())
			}
			if mode == "online" || mode == "unknown" {
				if checks.Load() != 1 || ips.Load() != 2 || challenges.Load() != 1 || submits.Load() != 1 || code != 0 || !strings.Contains(out.String(), "登录成功") {
					t.Fatal(mode, code, checks.Load(), ips.Load(), challenges.Load(), submits.Load())
				}
				return
			}
			if mode == "switch" {
				if code != 130 || submits.Load() != 0 || challenges.Load() != 0 || checks.Load() != 2 {
					t.Fatal(code, submits.Load(), challenges.Load(), checks.Load())
				}
				return
			}
			if submits.Load() != 1 || strings.Contains(diag.String(), "fake") || strings.Contains(diag.String(), "chksum") || strings.Contains(diag.String(), srv.URL) {
				t.Fatal(submits.Load(), diag.String())
			}
			switch mode {
			case "watch":
				if code != 130 || checks.Load() != 2 || ips.Load() != 3 || !strings.Contains(out.String(), "登录成功") {
					t.Fatal(code, checks.Load(), ips.Load(), out.String())
				}
			case "timeout", "cancel":
				if mode == "timeout" && code != 1 || mode == "cancel" && code != 130 || !strings.Contains(diag.String(), "结果未知") {
					t.Fatal(code, diag.String())
				}
			}
		})
	}
}

func TestLogout(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	const online = `callback({"error":"ok","user_name":"001","domain":"example"})`
	const offline = `callback({"error":"not_online_error"})`
	for _, tc := range []struct {
		name    string
		code    int
		submits int32
		want    string
	}{
		{"offline", 0, 0, "已离线"}, {"unknown", 1, 0, "状态"}, {"other", 1, 0, "账号"}, {"switch", 1, 0, "IP"},
		{"success", 0, 1, "注销成功"}, {"reject", 1, 1, "拒绝"}, {"malformed", 1, 1, "注销结果未知"},
		{"timeout", 1, 1, "注销结果未知"}, {"cancel", 130, 1, "注销结果未知"}, {"unconfirmed", 1, 1, "注销结果未知"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 7*time.Second)
			defer cancel()
			var submits, ips, checks atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/srun_portal_success":
					if ips.Add(1) > 1 && tc.name == "switch" {
						fmt.Fprint(w, `ip:"192.0.2.2"`)
						return
					}
					fmt.Fprint(w, `ip:"192.0.2.1"`)
				case "/cgi-bin/rad_user_info":
					n := checks.Add(1)
					switch {
					case tc.name == "offline" || n > 1 && tc.name != "unconfirmed":
						fmt.Fprint(w, offline)
					case tc.name == "unknown":
						fmt.Fprint(w, "callback({})")
					case tc.name == "other":
						fmt.Fprint(w, `callback({"error":"ok","user_name":"different"})`)
					default:
						fmt.Fprint(w, online)
					}
				case "/cgi-bin/srun_portal":
					if submits.Add(1) > 1 || checks.Load() != 1 || r.Method != "GET" || r.URL.RawQuery != "ac_id=12&action=logout&callback=callback&ip=192.0.2.1&username=001%40example" {
						t.Error("注销次数、顺序或参数错误")
					}
					switch tc.name {
					case "reject":
						fmt.Fprint(w, `callback({"error":"denied"})`)
					case "malformed":
						fmt.Fprint(w, "callback(")
					case "timeout", "cancel":
						w.(http.Flusher).Flush()
						if tc.name == "cancel" {
							cancel()
						}
						<-r.Context().Done()
					default:
						fmt.Fprint(w, `callback({"error":"ok"})`)
					}
				default:
					t.Error("意外请求", r.URL.Path)
				}
			}))
			defer srv.Close()
			file := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(file, []byte("username: 001\npassword: fake\nlogin: {timeout: 500ms, retry_timeout: 5m, interval: 5m}"), 0600); err != nil {
				t.Fatal(err)
			}
			var out, diag bytes.Buffer
			code := cli.Run(ctx, []string{"--config", file, "--logout"}, func(d time.Duration) cli.Client { return srun.NewTestClient(srv.URL, d) }, &out, &diag)
			msg := diag.String()
			if code == 0 {
				msg = out.String()
			}
			if code != tc.code || submits.Load() != tc.submits || !strings.Contains(msg, tc.want) || strings.Contains(diag.String(), "fake") {
				t.Fatal(code, submits.Load(), msg)
			}
		})
	}
}

// 使用内存 HTTP 传输，仍由真实客户端生成请求和解析响应。
type localTransport struct{ http.Handler }

func (tr localTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	tr.ServeHTTP(w, req)
	return w.Result(), nil
}

func TestChallengeRetry(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("username: '001'\npassword: fake\nlogin: {interval: 10m}"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var ips, checks, challenges, submits int
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/srun_portal_success":
			ips++
			fmt.Fprint(w, `ip:"192.0.2.1"`)
		case "/cgi-bin/rad_user_info":
			checks++
			fmt.Fprint(w, `callback({"error":"not_online_error"})`)
		case "/cgi-bin/get_challenge":
			challenges++
			if ips != checks+challenges {
				t.Error("重试前未重新获取 IP")
			}
			if challenges <= 2 {
				// 通过配置重载唤醒下一轮。退避时长由虚拟时钟测试覆盖。
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
				if err != nil {
					t.Fatal(err)
				}
				fmt.Fprintln(f, "\n# reload")
				f.Close()
				w.WriteHeader(503)
				return
			}
			fmt.Fprint(w, `callback({"error":"ok","challenge":"fixed"})`)
		case "/cgi-bin/srun_portal":
			submits++
			cancel()
			fmt.Fprint(w, `callback({"res":"ok"})`)
		default:
			t.Error(r.URL.Path)
		}
	})
	var out, diag bytes.Buffer

	code := cli.Run(ctx, []string{"--internal-service", "-c", path}, func(d time.Duration) cli.Client {
		return srun.NewTransportClient(localTransport{handler}, d)
	}, &out, &diag)
	if code != 130 || ips != 6 || checks != 3 || challenges != 3 || submits != 1 {
		t.Fatal(code, ips, challenges, submits, diag.String())
	}
}
