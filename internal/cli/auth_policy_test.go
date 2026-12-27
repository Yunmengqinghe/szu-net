package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

func TestPortalRetryPolicy(t *testing.T) {
	for _, tc := range []struct {
		name, fields string
		retry        int
	}{
		{"password", `"ecode":"E2553","error_msg":"fake"`, 0},
		{"account", `"error_msg":"E6506: fake"`, 0},
		{"missing", `"error":"user_not_found"`, 0},
		{"symbolic", `"error_msg":"password_error"`, 0},
		{"username", `"ecode":"E6501"`, 0},
		{"noAccount", `"ecode":"E2531"`, 0},
		{"noUser", `"ecode":"E7001"`, 0},
		{"ldapError", `"error":"E2901","error_msg":"password_error"`, 20},
		{"text", `"error_msg":"账号或密码错误"`, 20},
		{"ldap", `"ecode":"E2901","error_msg":"password_error"`, 20},
		{"timeout", `"ecode":"E6523","error_msg":"fake"`, 20},
		{"policy", `"ploy_msg":"E2533: fake","ecode":"E2553"`, 300},
		{"short", `"ecode":"E2532"`, 20},
		{"speed", `"error":"speed_limit_error"`, 600},
		{"locked", `"error":"account_locked","error_msg":"fake"`, 300},
		{"sync", `"ecode":"E6509"`, 120},
		{"student", `"error_msg":"AuthenticationFailErrCode=16"`, 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := configFile(t, "login: {interval: 5m}")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Duration(tc.retry+25)*time.Second)
				defer cancel()
				start := time.Now()
				var times []int
				checks := 0
				h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/srun_portal_success":
						fmt.Fprint(w, `ip:"192.0.2.1"`)
					case "/cgi-bin/rad_user_info":
						checks++
						if tc.name == "speed" && checks == 2 {
							fmt.Fprint(w, `callback({"error":"ok","user_name":"001"})`)
							return
						}
						fmt.Fprint(w, `callback({"error":"not_online_error"})`)
					case "/cgi-bin/get_challenge":
						fmt.Fprint(w, `callback({"error":"ok","challenge":"fixed"})`)
					case "/cgi-bin/srun_portal":
						if r.URL.Query().Get("action") != "login" {
							t.Fatal("限频期间不应注销")
						}
						times = append(times, int(time.Since(start)/time.Second))
						if len(times) == 1 {
							fmt.Fprintf(w, `callback({"res":"fail",%s})`, tc.fields)
						} else {
							fmt.Fprint(w, `callback({"res":"ok"})`)
						}
					default:
						t.Fatal(r.URL.Path)
					}
				})
				var diag bytes.Buffer
				code := run(ctx, []string{"-c", path}, func(d time.Duration) Client { return srun.NewTransportClient(localTransport{h}, d) }, io.Discard, &diag, nil, func(context.Context, config.Config) bool { return false })
				if tc.retry == 0 {
					if code != 1 || !slices.Equal(times, []int{0}) || busy(path) || diag.Len() == 0 {
						t.Fatal(code, times, diag.String())
					}
				} else if code != 130 || !slices.Equal(times, []int{0, tc.retry}) {
					t.Fatal(code, times, diag.String())
				}
				if tc.name == "speed" && checks != 3 {
					t.Fatal(checks)
				}
				if strings.Contains(diag.String()+readLogs(t), "fake") {
					t.Fatal("泄露门户回显")
				}
			})
		})
	}
}

func TestPortalSessionConflict(t *testing.T) {
	for _, tc := range []struct {
		name, user string
		reachable  bool
		checks     int
	}{
		{"matching", "001", true, 2},
		{"other", "002", true, 3},
		{"unreachable", "001", false, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := configFile(t, "login: {interval: 5m}")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 21*time.Second)
				defer cancel()
				checks := 0
				h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/srun_portal_success":
						fmt.Fprint(w, `ip:"192.0.2.1"`)
					case "/cgi-bin/rad_user_info":
						checks++
						switch checks {
						case 1:
							fmt.Fprint(w, `callback({"error":"not_online_error"})`)
						case 2:
							fmt.Fprintf(w, `callback({"error":"ok","user_name":"%s"})`, tc.user)
						default:
							cancel()
						}
					case "/cgi-bin/get_challenge":
						fmt.Fprint(w, `callback({"error":"ok","challenge":"fixed"})`)
					case "/cgi-bin/srun_portal":
						fmt.Fprint(w, `callback({"res":"fail","ecode":"E2620"})`)
					}
				})
				code := run(ctx, []string{"-c", path}, func(d time.Duration) Client { return srun.NewTransportClient(localTransport{h}, d) }, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool { return tc.reachable })
				if code != 130 || checks != tc.checks {
					t.Fatal(code, checks)
				}
			})
		})
	}
}

// 状态查询、注销及其确认查询都可能先于登录收到限频信息。
func TestRateLimitBeforeLogin(t *testing.T) {
	for _, stage := range []string{"status", "logout", "confirm", "onlineConflict", "challenge", "shorterLimit"} {
		t.Run(stage, func(t *testing.T) {
			path := configFile(t, "login: {interval: 5m}")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 625*time.Second)
				defer cancel()
				start := time.Now()
				var limited time.Time
				var attempts []int
				limit := func(w http.ResponseWriter) {
					limited = time.Now()
					fmt.Fprint(w, `callback({"error":"speed_limit_error","res":"fail"})`)
				}
				checks := 0
				h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/srun_portal_success":
						fmt.Fprint(w, `ip:"192.0.2.1"`)
					case "/cgi-bin/rad_user_info":
						checks++
						switch {
						case stage == "shorterLimit" && checks == 2:
							fmt.Fprint(w, `callback({"error":"fail","ecode":"E2532"})`)
						case (stage == "status" || stage == "shorterLimit") && checks == 1, stage == "confirm" && checks == 3, stage == "onlineConflict" && checks == 2:
							limit(w)
						case (stage == "logout" || stage == "confirm") && checks <= 2:
							fmt.Fprint(w, `callback({"error":"ok","user_name":"001"})`)
						default:
							fmt.Fprint(w, `callback({"error":"not_online_error"})`)
						}
					case "/cgi-bin/get_challenge":
						if stage == "challenge" && limited.IsZero() {
							limit(w)
							return
						}
						fmt.Fprint(w, `callback({"error":"ok","challenge":"fixed"})`)
					case "/cgi-bin/srun_portal":
						if r.URL.Query().Get("action") == "logout" {
							if stage == "logout" {
								limit(w)
								return
							}
							fmt.Fprint(w, `callback({"error":"ok"})`)
							return
						}
						if limited.IsZero() && stage == "onlineConflict" {
							fmt.Fprint(w, `callback({"res":"fail","ecode":"E2620"})`)
							return
						}
						attempts = append(attempts, int(time.Since(start)/time.Second))
						fmt.Fprint(w, `callback({"res":"ok"})`)
					default:
						t.Fatal(r.URL.Path)
					}
				})
				code := run(ctx, []string{"-c", path}, func(d time.Duration) Client { return srun.NewTransportClient(localTransport{h}, d) }, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool { return false })
				want := 600
				if stage == "confirm" {
					want = 601
				}
				if code != 130 || limited.IsZero() || !slices.Equal(attempts, []int{want}) {
					t.Fatalf("退出码 %d，限频始于 %s，登录时刻 %v，期望 [%d]", code, limited.Sub(start), attempts, want)
				}
			})
		})
	}
}

// 响应包含明确拒绝码时，不能因 res=ok 覆盖已验证的旧密码。
func TestConflictingLoginDoesNotSaveCredentials(t *testing.T) {
	for _, fields := range []string{
		`"ecode":"E2553"`,
		`"ploy_msg":"E2533: private"`,
		`"error_msg":"password_error"`,
	} {
		path := configFile(t, "login: {interval: 0}")
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/srun_portal_success":
				fmt.Fprint(w, `ip:"192.0.2.1"`)
			case "/cgi-bin/get_challenge":
				fmt.Fprint(w, `callback({"error":"ok","challenge":"fixed"})`)
			case "/cgi-bin/srun_portal":
				fmt.Fprintf(w, `callback({"res":"ok","error":"ok",%s})`, fields)
			case "/cgi-bin/rad_user_info":
				fmt.Fprint(w, `callback({"error":"not_online_error"})`)
			}
		})
		var diag bytes.Buffer
		code := run(t.Context(), []string{"-c", path, "-p", "private"}, func(d time.Duration) Client { return srun.NewTransportClient(localTransport{h}, d) }, io.Discard, &diag, nil, nil)
		cfg, err := config.LoadStatus(path)
		if code != 1 || err != nil || cfg.Password != "fake" || strings.Contains(diag.String(), "private") {
			t.Errorf("%s: code=%d, 旧密码保留=%t, err=%v", fields, code, cfg.Password == "fake", err)
		}
	}
}
