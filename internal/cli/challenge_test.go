package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"szu-net/internal/srun"
)

// 使用内存 HTTP 传输，仍由真实客户端生成请求和解析响应。
type localTransport struct{ http.Handler }

func (tr localTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	tr.ServeHTTP(w, req)
	return w.Result(), nil
}

func TestChallengeRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("USERPROFILE", home)
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("username: '001'\npassword: fake\nlogin: {interval: 10m}"), 0600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 65*time.Second)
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

		start := time.Now()
		code := run(ctx, []string{"-c", path}, func(d time.Duration) Client {
			return srun.NewTransportClient(localTransport{handler}, d)
		}, &out, &diag, nil, nil)
		if time.Since(start) != time.Minute || code != 130 || ips != 6 || checks != 3 || challenges != 3 || submits != 1 {
			t.Fatal(code, ips, challenges, submits, diag.String())
		}
	})
}
