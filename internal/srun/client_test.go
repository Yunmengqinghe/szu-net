package srun

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const ipBody = `ip : "192.0.2.1"`
const challengeBody = `callback({"error":"ok","challenge":"fixed"})`
const successBody = `callback({"res":"ok"})`

func portal(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return NewTestClient(srv.URL, time.Second)
}

func NewTestClient(base string, timeout time.Duration) *Client {
	c := New(timeout)
	c.base = base
	return c
}

func TestLogin(t *testing.T) {
	var calls atomic.Int32
	c := portal(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch calls.Add(1) {
		case 1:
			if r.URL.RequestURI() != "/srun_portal_success?ac_id=12&theme=proyx" {
				t.Error(r.URL)
			}
			fmt.Fprint(w, ipBody)
		case 2:
			if r.URL.RequestURI() != "/cgi-bin/get_challenge?callback=callback&ip=192.0.2.1&username=001" {
				t.Error(r.URL)
			}
			fmt.Fprint(w, challengeBody)
		case 3:
			// 虚构凭据和固定 challenge，由旧版 utils 生成。
			want := map[string]string{
				"callback": "callback", "ip": "192.0.2.1", "username": "001", "action": "login", "ac_id": "12", "n": "200", "type": "1",
				"password": "{MD5}aef6124256d8daf70b89930360cbf9ca",
				"info":     "{SRBX1}iRqWwQwouIWCwyHnCxWLDEzXHN49BT4jkObcJFRqIqXB0DBBifFw4jW7n68XRWs97o7NUc4s9bYcV/+YW18Z/NXGZTn0hwy9JdZNNOkw1LYhIVZavsOWWNkQlTS=",
				"chksum":   "176a9dba548c3b6403603f2b71ca9ec61e71f5fc",
			}
			if r.URL.Path != "/cgi-bin/srun_portal" || len(q) != len(want) {
				t.Error(r.URL)
			}
			for k, v := range want {
				if q.Get(k) != v {
					t.Error(k)
				}
			}
			fmt.Fprint(w, successBody)
		default:
			t.Error("多次提交")
		}
	})
	if got, err := c.Login(context.Background(), "001", "fake", ""); err != nil || got != LoggedIn || calls.Load() != 3 {
		t.Fatal(got, err)
	}
}

// 门户会在 challenge、状态和提交响应里返回数字字段（如 "ecode":0），不能当作 JSONP 格式异常。
func TestNumericPortalFields(t *testing.T) {
	c := portal(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/srun_portal_success":
			fmt.Fprint(w, ipBody)
		case "/cgi-bin/get_challenge":
			fmt.Fprint(w, `callback({"challenge":"fixed","client_ip":"192.0.2.1","ecode":0,"error":"ok","error_msg":"","expire":"60","res":"ok","srun_ver":"SRunCGIAuthIntfSvr V1.18","st":1798353161})`)
		case "/cgi-bin/srun_portal":
			fmt.Fprint(w, `callback({"ecode":0,"error":"ok","error_msg":"","res":"ok"})`)
		case "/cgi-bin/rad_user_info":
			fmt.Fprint(w, `callback({"ecode":0,"error":"ok","error_msg":"","res":"ok","user_name":"001","sum_bytes":1024})`)
		default:
			t.Error(r.URL)
		}
	})
	if got, err := c.Login(context.Background(), "001", "fake", ""); err != nil || got != LoggedIn {
		t.Fatal(got, err)
	}
	if s, err := c.Status(context.Background()); err != nil || s.State != Online || s.Username != "001" || s.Bytes != "1024" {
		t.Fatal(s, err)
	}
}

// E0000、字符串 "0" 与数字 0 都表示门户没有报错。
func TestZeroErrorCodes(t *testing.T) {
	for _, challenge := range []string{
		`callback({"challenge":"fixed","ecode":"E0000","error":"ok","ploy_msg":"E0000: ok"})`,
		`callback({"challenge":"fixed","ecode":0,"error":"ok"})`,
		`callback({"challenge":"fixed","ecode":"0","error":"ok"})`,
	} {
		c := portal(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/srun_portal_success":
				fmt.Fprint(w, ipBody)
			case "/cgi-bin/get_challenge":
				fmt.Fprint(w, challenge)
			case "/cgi-bin/srun_portal":
				fmt.Fprint(w, `callback({"res":"ok","ecode":0,"ploy_msg":"E0000"})`)
			default:
				t.Error(r.URL.Path)
			}
		})
		if got, err := c.Login(context.Background(), "001", "fake", ""); err != nil || got != LoggedIn {
			t.Fatal(challenge, got, err)
		}
	}
}

func TestResponses(t *testing.T) {
	for _, tc := range []struct {
		step  int32
		body  string
		code  int
		want  string
		retry bool
	}{
		{1, `otherip:"192.0.2.1"`, 200, "IP", false},
		{1, `ip:"999.1.2.3"`, 200, "IP", false},
		{1, "", 503, "503", true},
		{2, "", 503, "503", true},
		{2, "", 403, "403", false},
		{2, "", 200, "challenge", false},
		{2, "other({})", 200, "challenge", false},
		{2, "callback(", 200, "challenge", false},
		{2, `callback({"error":"ok"})`, 200, "challenge", false},
		{3, `callback({"res":"ok","suc_msg":"ip_already_online_error"})`, 200, "已在线", false},
		{3, `callback({"res":"fail","error_msg":"password_error"})`, 200, "账号或密码错误", false},
		{3, `callback({"res":"fail","error_msg":"E2553: fake https://secret"})`, 200, "错误码 E2553", false},
		{3, `callback({"res":"fail","error":"E1234","error_msg":"fake"})`, 200, "错误码 E1234", false},
		{3, `callback({"res":"fail","error":"E1234","error_msg":"password_error"})`, 200, "账号或密码错误", false},
		{3, `callback({"res":"fail","error_msg":"E12345: fake"})`, 200, "门户拒绝认证，请", false},
		{3, `callback({"res":"fail","error_msg":"拒绝 fake https://secret"})`, 200, "拒绝", false},
		{3, `callback({"res":"fail","res":"ok"})`, 200, "未知", false},
		{3, `callback({"res":"fail","error":"account_locked"})`, 200, "锁定", false},
		{3, "callback({})", 200, "未知", false},
		{3, "", 503, "未知", false},
		{3, "", 302, "302", false},
	} {
		var n atomic.Int32
		c := portal(t, func(w http.ResponseWriter, r *http.Request) {
			i := n.Add(1)
			if i == tc.step {
				w.Header().Set("Location", "/again")
				w.WriteHeader(tc.code)
				fmt.Fprint(w, tc.body)
				return
			}
			if i == 1 {
				fmt.Fprint(w, ipBody)
			} else {
				fmt.Fprint(w, challengeBody)
			}
		})
		got, err := c.Login(context.Background(), "001", "fake", "")
		if n.Load() != tc.step {
			t.Fatal(tc, n.Load())
		}
		if tc.want == "已在线" {
			if got != AlreadyOnline || err != nil {
				t.Fatal(got, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), "fake") || strings.Contains(err.Error(), "secret") || Retryable(err) != tc.retry {
			t.Fatalf("%+v %v", tc, err)
		}
	}
}

func TestSubmitTimeoutAndCancel(t *testing.T) {
	for _, stop := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		var n atomic.Int32
		c := portal(t, func(w http.ResponseWriter, r *http.Request) {
			switch n.Add(1) {
			case 1:
				fmt.Fprint(w, ipBody)
			case 2:
				fmt.Fprint(w, challengeBody)
			case 3:
				w.(http.Flusher).Flush()
				if stop {
					cancel()
				}
				<-r.Context().Done()
			}
		})
		c.http.Timeout = 300 * time.Millisecond
		_, err := c.Login(ctx, "001", "fake", "")
		cancel()
		if n.Load() != 3 || err == nil || !strings.Contains(err.Error(), "未知") || Retryable(err) {
			t.Fatal(n.Load(), err)
		}
	}
}

func TestStatus(t *testing.T) {
	for body, want := range map[string]State{
		`callback({"error":"ok","error":"not_online_error"})`:      Unknown,
		`callback({"Error":"not_online_error"})`:                   Unknown,
		`callback({"error":"not_online_error","user_name":null})`:  Unknown,
		`callback({"error":"not_online_error","code":0})`:          Unknown,
		`callback({"error":"ok","user_name":"001"})`:               Online,
		`callback({"error":"not_online_error"})`:                   Offline,
		`callback({"error":"not_online_error","ecode":0})`:         Offline,
		`callback({"error":"not_online_error","ecode":"0"})`:       Offline,
		`callback({"error":"not_online_error","ecode":null})`:      Offline,
		`callback({"error":"ok"})`:                                 Unknown,
		`callback({"error":"not_online_error","user_name":"001"})`: Unknown,
		`callback({"error":"other"})`:                              Unknown,
		"":                                                         Unknown,
	} {
		c := portal(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/srun_portal_success":
				fmt.Fprint(w, ipBody)
			case "/cgi-bin/rad_user_info":
				if r.URL.RawQuery != "callback=callback&ip=192.0.2.1" {
					t.Error(r.URL)
				}
				fmt.Fprint(w, body)
			default:
				t.Error(r.URL)
			}
		})
		if got, err := c.Status(context.Background()); got.State != want || (err != nil) != (want == Unknown) {
			t.Fatal(body, got, err)
		}
	}
}

func TestReflectedErrorCode(t *testing.T) {
	c := portal(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/srun_portal_success":
			fmt.Fprint(w, ipBody)
		case "/cgi-bin/get_challenge":
			fmt.Fprint(w, challengeBody)
		default:
			fmt.Fprint(w, `callback({"res":"fail","error_msg":"E1234: secret"})`)
		}
	})
	for _, credentials := range [][2]string{{"E1234", "fake"}, {"001", "E1234: secret"}} {
		_, err := c.Login(t.Context(), credentials[0], credentials[1], "")
		if err == nil || strings.Contains(err.Error(), "E1234") || strings.Contains(err.Error(), "secret") {
			t.Fatal(err)
		}
	}
}

func TestReflectedAuthenticationFields(t *testing.T) {
	c := portal(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/srun_portal_success":
			fmt.Fprint(w, ipBody)
		case "/cgi-bin/get_challenge":
			fmt.Fprint(w, challengeBody)
		default:
			fmt.Fprintf(w, `callback({"res":"fail","error_msg":"%s"})`, r.URL.Query().Get("chksum"))
		}
	})
	_, err := c.Login(context.Background(), "001", "fake", "")
	if err == nil || strings.Contains(err.Error(), "176a9dba") {
		t.Fatal(err)
	}
}

func TestSubmitTransport(t *testing.T) {
	// 启用 HTTP/2 的模拟门户仍应只收到禁用自动重放的 HTTP/1 请求。
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 1 {
			t.Errorf("unexpected protocol %s", r.Proto)
		}
		fmt.Fprint(w, ipBody)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	c := NewTestClient(srv.URL, time.Second)
	c.http.Transport.(*http.Transport).TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	if _, err := c.ip(context.Background()); err != nil {
		t.Fatal(err)
	}
}
