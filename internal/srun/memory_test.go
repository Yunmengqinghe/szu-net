package srun

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// 固定响应，单独测量从 HTTP 响应读取页面、提取 IP 和解码状态的分配量。
type portalPage string

func (p portalPage) RoundTrip(r *http.Request) (*http.Response, error) {
	body := string(p)
	if r.URL.Path == "/cgi-bin/rad_user_info" {
		body = "  " + `callback({"error":"ok","user_name":"001"})` + "\r\n"
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}, nil
}

func BenchmarkPortalStatus(b *testing.B) {
	for _, size := range []int{16 << 10, 1 << 20} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			client := NewTransportClient(portalPage(ipBody+strings.Repeat(" ", size)), time.Second)
			b.ReportAllocs()
			for b.Loop() {
				s, err := client.Status(context.Background())
				if err != nil || s.IP != "192.0.2.1" || s.State != Online {
					b.Fatal(s, err)
				}
			}
		})
	}
}

type unknownLengthPage struct{ portalPage }

func (p unknownLengthPage) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := p.portalPage.RoundTrip(r)
	resp.ContentLength = -1
	return resp, err
}

func TestPortalPageSizeLimit(t *testing.T) {
	for _, size := range []int{2 << 20, 2<<20 + 1} {
		page := portalPage(ipBody + strings.Repeat(" ", size-len(ipBody)))
		for _, transport := range []http.RoundTripper{page, unknownLengthPage{page}} {
			c := NewTransportClient(transport, time.Second)
			s, err := c.Status(t.Context())
			if size == 2<<20 {
				if err != nil || s.IP != "192.0.2.1" || s.Username != "001" {
					t.Fatal(s, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "响应过大") {
				t.Fatal(err)
			}
		}
	}
}
