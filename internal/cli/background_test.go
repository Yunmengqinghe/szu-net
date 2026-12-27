package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type demoClient struct {
	fake
	online bool
}

func (d *demoClient) Status(context.Context) (srun.Session, error) {
	s := srun.Session{State: srun.Offline, IP: "192.0.2.1"}
	if d.online {
		s.State = srun.Online
		s.Username = "001"
		s.Product = "校园网"
		s.Bytes = "1073741824"
		s.Seconds = "3661"
		s.Balance = "0"
	}
	return s, nil
}
func (d *demoClient) Login(context.Context, string, string, string) (srun.Result, error) {
	d.online = true
	return srun.LoggedIn, nil
}
func (d *demoClient) Logout(context.Context, string) (srun.Result, error) { return "注销成功", nil }
func demoFactory(time.Duration) Client                                    { return &demoClient{} }

func TestMain(m *testing.M) {
	if len(os.Args) > 1 && (os.Args[1] == "--check-config" || os.Args[1] == "--internal-migrate" || os.Args[1] == "--version") {
		version = "v2.0.0"
		os.Exit(Run(context.Background(), os.Args[1:], nil, os.Stdout, os.Stderr))
	}
	if len(os.Args) > 1 && (os.Args[1] == "--internal-monitor" || os.Args[1] == "--internal-service") {
		if image := os.Getenv("SZU_TEST_NEW_IMAGE"); image != "" {
			running, e := os.Stat(os.Args[0])
			newImage, err := os.Stat(image)
			if e == nil && err == nil && os.SameFile(running, newImage) {
				version = "v2.0.0"
				if os.Getenv("SZU_TEST_FAIL_START") != "" {
					os.Exit(1)
				}
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		factory := demoFactory
		if os.Getenv("SZU_TEST_LOGIN_RECORD") != "" {
			factory = credentialFactory
		}
		code := Run(ctx, os.Args[1:], factory, os.Stdout, os.Stderr)
		cancel()
		os.Exit(code)
	}
	os.Exit(m.Run())
}
func TestDetachedLifecycle(t *testing.T) {
	path := configFile(t, "")
	// 子进程使用绝对路径启动。隔离系统命令，避免每次显示面板都查询宿主的计划任务。
	t.Setenv("PATH", filepath.Dir(path))
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	call := func(want string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		code := Run(ctx, append([]string{"-c", path}, args...), demoFactory, &out, &out)
		if code != 0 || !strings.Contains(out.String(), want) || strings.Contains(out.String(), "\x1b") || strings.Contains(out.String(), "后台监测已启动，间隔") {
			t.Fatalf("期望 %q，退出码 %d，context=%v，输出 %q", want, code, ctx.Err(), out.String())
		}
	}
	call("1.07 GB")
	if busy(path) {
		t.Fatal("单次登录未退出")
	}
	call("运行中", "-t", "10m")
	if !busy(path) {
		t.Fatal("后台未运行")
	}
	call("已有进程")
	call("运行中", "-p", "changed")
	call("注销成功", "-l")
	if busy(path) {
		t.Fatal("注销后仍在监测")
	}
	call("运行中")
	call("已关闭定时监测", "-t", "default")
	for busy(path) && ctx.Err() == nil {
		time.Sleep(20 * time.Millisecond)
	}
	if busy(path) {
		t.Fatal("未停止监测")
	}
}
func TestStatusPanel(t *testing.T) {
	path := configFile(t, "")
	var out bytes.Buffer
	code := run(t.Context(), []string{"-s", "-c", path}, func(time.Duration) Client { return &demoClient{online: true} }, &out, &out, nil, func(context.Context, config.Config) bool { return true })
	for _, want := range []string{"已在线", "001", "192.0.2.1", "1.07 GB", "1小时1分1秒", "¥ 0.00", "校园网", "可用", "未运行", "未开启"} {
		if code != 0 || !strings.Contains(out.String(), want) {
			t.Fatal(code, out.String())
		}
	}
	w := &startup{color: true}
	panel(t.Context(), w, srun.Session{State: srun.Offline, Product: "\033[1m"}, config.Config{}, false, "", monitorState{})
	if !strings.Contains(w.String(), "\033[1;91m") || strings.Contains(w.String(), "产品名称") {
		t.Fatal(w.String())
	}
}

// 与门户 Utils.formatFlow 一致：按 1000 进位，保留两位小数。
func TestFlowText(t *testing.T) {
	for n, want := range map[float64]string{
		0:            "0 B",
		1073741824:   "1.07 GB",
		747731894048: "747.73 GB",
		500 << 20:    "524.29 MB",
		999:          "999.00 B",
		1000:         "1.00 KB",
		1e15:         "1000.00 TB",
	} {
		if got := flowText(n); got != want {
			t.Fatal(n, got, want)
		}
	}
}

func TestRunningPanel(t *testing.T) {
	configFile(t, "")
	for _, color := range []bool{false, true} {
		w := &startup{color: color}
		panel(t.Context(), w, srun.Session{State: srun.Online, Product: "\x1b[92munsafe"}, config.Config{Interval: 15 * time.Minute}, true, "可用", monitorState{})
		out := w.String()
		if strings.Count(out, "监测状态") != 1 || !strings.Contains(out, "运行中") || !strings.Contains(out, "15 分钟") || strings.Contains(out, "unsafe") || strings.Contains(out, "\x1b[92m运行中\x1b[0m") != color {
			t.Fatal(out)
		}
	}
}
