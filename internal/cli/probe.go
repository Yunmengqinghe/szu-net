package cli

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"strings"
	"time"

	"szu-net/internal/config"
)

// 使用独立的 HTTPS 客户端，避免把门户参数带到检测网站。
var probeClient = &http.Client{
	Transport: &http.Transport{DisableKeepAlives: true, MaxResponseHeaderBytes: 65536},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		host := req.URL.Hostname()
		origin := via[0].URL.Hostname()
		if len(via) < 5 && req.URL.Scheme == "https" && (strings.EqualFold(host, origin) || origin == "cn.bing.com" && host == "www.bing.com" || host == "www."+origin || origin == "www."+host) {
			return nil
		}
		return http.ErrUseLastResponse
	},
}

func reachable(ctx context.Context, c config.Config) bool {
	return checkNetwork(ctx, probeClient, c)
}

func checkNetwork(ctx context.Context, client *http.Client, c config.Config) bool {
	for i := 0; i < c.Attempts; i++ {
		if i > 0 && !wait(ctx, 5*time.Second) {
			return false
		}
		if probeRound(ctx, client, c) {
			return true
		}
		if ctx.Err() != nil {
			return false
		}
	}
	return false
}

func probeRound(parent context.Context, client *http.Client, c config.Config) bool {
	deadline := time.Now().Add(c.ProbeTimeout)
	for i, addr := range c.URLs {
		// 慢站点不能耗尽整轮预算。前面节省的时间留给后续站点。
		budget := time.Until(deadline) / time.Duration(len(c.URLs)-i)
		if parent.Err() != nil || budget <= 0 {
			return false
		}
		if probeSite(parent, client, addr, budget) {
			return true
		}
	}
	return false
}

func probeSite(parent context.Context, client *http.Client, addr string, budget time.Duration) bool {
	ctx, cancel := context.WithTimeout(parent, budget)
	defer cancel()
	// Transport 默认可能让拨号在请求取消后继续。检测不复用连接，
	// 直接把本站的期限和取消信号传给 TCP 拨号与 TLS 握手。
	if transport, ok := client.Transport.(*http.Transport); ok {
		tr := transport.Clone()
		dialer := tls.Dialer{Config: tr.TLSClientConfig}
		tr.DialTLSContext = func(_ context.Context, network, addr string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, addr)
		}
		local := *client
		local.Transport = tr
		client = &local
	}

	for _, method := range []string{http.MethodHead, http.MethodGet} {
		req, err := http.NewRequestWithContext(ctx, method, addr, nil)
		if err != nil {
			return false
		}
		res, err := client.Do(req)
		if err != nil {
			return false
		}
		res.Body.Close()
		if method == http.MethodHead && (res.StatusCode == http.StatusMethodNotAllowed || res.StatusCode == http.StatusNotImplemented) {
			continue
		}
		return res.StatusCode >= 200 && res.StatusCode < 300
	}
	return false
}
