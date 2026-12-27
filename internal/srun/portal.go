package srun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const acID = "12"
const callback = "callback"
const submit = "提交认证"
const logout = "提交注销"

type Client struct {
	base string
	http *http.Client
}

func New(timeout time.Duration) *Client {
	// 登录使用 GET。禁止重定向及复用旧连接时的自动重放。
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxResponseHeaderBytes = 64 << 10
	transport.DisableKeepAlives = true
	transport.Protocols = new(http.Protocols)
	transport.Protocols.SetHTTP1(true)
	return NewTransportClient(transport, timeout)
}

func NewTransportClient(transport http.RoundTripper, timeout time.Duration) *Client {
	return &Client{base: "https://net.szu.edu.cn", http: &http.Client{
		Timeout: timeout, Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

type Failure struct {
	Step, Reason         string
	Temporary, Submitted bool
}

func (f *Failure) Error() string {
	msg := f.Step + "失败：" + f.Reason
	if f.Step == logout {
		msg += "，注销结果未知"
	} else if f.Submitted {
		msg += "，认证结果未知"
	}
	return msg
}

type guardKey struct{}

var ErrSubmissionStopped = errors.New("配置或监测状态已变化，未提交请求")

// WithSubmissionGuard 在门户预查完成后、实际发送认证或注销前复核。
func WithSubmissionGuard(ctx context.Context, changed func() bool) context.Context {
	return context.WithValue(ctx, guardKey{}, changed)
}

func Retryable(err error) bool {
	var f *Failure
	return errors.As(err, &f) && f.Temporary && !f.Submitted
}

func (c *Client) get(ctx context.Context, step, path string, q url.Values) ([]byte, error) {
	fail := func(reason string, temp bool) ([]byte, error) {
		return nil, &Failure{step, reason, temp, step == submit || step == logout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path+"?"+q.Encode(), nil)
	if err != nil {
		return fail("请求地址无效", false)
	}
	// net/http 的错误可能附带完整 URL，不能直接返回给日志。
	networkFailure := func(err error) ([]byte, error) {
		if ctx.Err() != nil {
			return fail("任务已取消", false)
		}
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			return fail("请求超时", true)
		}
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return fail("响应截断", false)
		}
		var op *net.OpError
		return fail("网络请求失败", errors.As(err, &op) || errors.Is(err, io.EOF))
	}
	if step == submit || step == logout {
		if changed, _ := ctx.Value(guardKey{}).(func() bool); changed != nil && changed() {
			return nil, ErrSubmissionStopped
		}
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return networkFailure(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Sprintf("HTTP %d", resp.StatusCode), resp.StatusCode/100 == 5)
	}
	const limit = 2 << 20
	if resp.ContentLength > limit {
		return fail("响应过大", false)
	}
	// 已知长度时一次分配，保留 ReadFrom 检查 EOF 所需的空间。
	// 即使长度未知或不准确，实际读取仍受相同上限约束。
	var data bytes.Buffer
	if resp.ContentLength > 0 {
		data.Grow(int(resp.ContentLength) + bytes.MinRead)
	}
	if _, err := data.ReadFrom(io.LimitReader(resp.Body, limit+1)); err != nil {
		return networkFailure(err)
	}
	if data.Len() > limit {
		return fail("响应过大", false)
	}
	return bytes.TrimSpace(data.Bytes()), nil
}

var ipPattern = regexp.MustCompile(`\bip\s*:\s*"([^"]+)"`)

func (c *Client) ip(ctx context.Context) (string, error) {
	body, err := c.get(ctx, "获取 IP", "/srun_portal_success", url.Values{"ac_id": {acID}, "theme": {"proyx"}})
	if err != nil {
		return "", err
	}
	m := ipPattern.FindSubmatch(body)
	if len(m) == 2 && len(m[1]) <= 45 {
		// Session 会跨周期保存，只复制 IP，避免持有整个门户页面。
		addr := string(m[1])
		if ip, err := netip.ParseAddr(addr); err == nil && ip.Zone() == "" && !ip.IsUnspecified() {
			return addr, nil
		}
	}
	return "", &Failure{Step: "获取 IP", Reason: "门户未返回有效 IP"}
}

func (c *Client) jsonp(ctx context.Context, step, path string, q url.Values) (map[string]string, error) {
	body, err := c.get(ctx, step, path, q)
	if err != nil {
		return nil, err
	}
	payload, left := bytes.CutPrefix(body, []byte(callback+"("))
	payload, right := bytes.CutSuffix(payload, []byte(")"))
	malformed := &Failure{Step: step, Reason: "JSONP 格式异常", Submitted: step == submit || step == logout}
	if !left || !right || !json.Valid(payload) {
		return nil, malformed
	}
	// 常规结构体解码会忽略字段大小写并覆盖重复键，可能误判离线。
	dec := json.NewDecoder(bytes.NewReader(payload))
	if first, _ := dec.Token(); first != json.Delim('{') {
		return nil, malformed
	}
	fields := make(map[string]string)
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, malformed
		}
		name := key.(string)
		switch strings.ToLower(name) {
		case "error", "ecode", "ploy_msg", "user_name", "domain", "challenge", "res", "error_msg", "suc_msg":
			// 门户的 ecode 等字段会返回数字（如 "ecode":0），按文本统一处理。
			value, ok := decodeText(dec, name == "ecode" || name == "ploy_msg")
			_, duplicate := fields[name]
			if !ok || duplicate || name != strings.ToLower(name) {
				return nil, malformed
			}
			fields[name] = value
		case "sum_bytes", "sum_seconds", "user_balance", "products_name":
			var v any
			dec.UseNumber()
			if dec.Decode(&v) != nil {
				return nil, malformed
			}
			switch x := v.(type) {
			case string:
				fields[name] = x
			case json.Number:
				fields[name] = x.String()
			}
		case "code":
			// Portal.js 将 code 和 error 视为互斥的响应格式。
			return nil, malformed
		default:
			var ignored json.RawMessage
			if dec.Decode(&ignored) != nil {
				return nil, malformed
			}
		}
	}
	return fields, nil
}

// decodeText 只接受字符串和数字，null 仅在 allowNull 时视为空。
func decodeText(dec *json.Decoder, allowNull bool) (string, bool) {
	var v any
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return "", false
	}
	switch x := v.(type) {
	case string:
		return x, true
	case json.Number:
		return x.String(), true
	case nil:
		return "", allowNull
	}
	return "", false
}
