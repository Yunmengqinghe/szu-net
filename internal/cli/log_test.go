package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

func readLogs(t *testing.T) string {
	t.Helper()
	base, err := config.UserDir()
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob(filepath.Join(base, "logs", "*.log"))
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		logs.Write(data)
	}
	return logs.String()
}

func TestManualAuthLog(t *testing.T) {
	path := configFile(t, "")
	for _, args := range [][]string{{"-c", path}, {"-c", path, "-l"}} {
		if code := run(t.Context(), args, demoFactory, io.Discard, io.Discard, nil, nil); code != 0 {
			t.Fatal(code)
		}
	}
	data := readLogs(t)
	if !strings.Contains(data, "[INFO] [认证] 登录成功") || !strings.Contains(data, "[认证] 已退出当前账号") || strings.Contains(data, "[重连]") {
		t.Fatal(data)
	}
}

func TestMonitorLogTransitions(t *testing.T) {
	for _, level := range []string{"info", "debug"} {
		path := configFile(t, "login: {interval: 5m}\nlog: {level: "+level+"}")
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 11*time.Minute)
			defer cancel()
			f := fake{status: func(context.Context) (srun.State, error) { return srun.Online, nil }}
			if code, _, _ := execute(ctx, f, "-c", path); code != 130 {
				t.Fatal(code)
			}
			data := readLogs(t)
			wantDebug := 0
			if level == "debug" {
				wantDebug = 2
			}
			if strings.Count(data, "[INFO] [监测]") != 1 || strings.Count(data, "[DEBUG] [监测]") != wantDebug || strings.Contains(data, "恢复") {
				t.Fatal(data)
			}
		})
	}
}

func TestLogSavedChangesAndClear(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	if code, _, diag := execute(t.Context(), fake{}, "-c", path, "-t", "0", "--network-urls", "https://example.org/?key=secret"); code != 0 {
		t.Fatal(code, diag)
	}
	if code, _, diag := execute(t.Context(), fake{}, "-c", path, "--clear-credentials"); code != 0 {
		t.Fatal(code, diag)
	}
	data := readLogs(t)
	if !strings.Contains(data, "[配置] 已保存") || !strings.Contains(data, "5 分钟") || !strings.Contains(data, "关闭") || !strings.Contains(data, "检测地址") || !strings.Contains(data, "[配置] 已清除") || strings.Contains(data, "secret") || strings.Contains(data, "fake") {
		t.Fatal(data)
	}
}

func TestMaintenanceLog(t *testing.T) {
	path := configFile(t, "login: {interval: 1m}")
	if code, _, _ := execute(t.Context(), fake{}, "-c", path, "--autostart", "enable"); code != 2 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if code, _, _ := execute(ctx, fake{}, "--check-update"); code != 1 {
		t.Fatal(code)
	}
	data := readLogs(t)
	if strings.Contains(data, "https://") || !strings.Contains(data, "[ERROR] [自启动]") || !strings.Contains(data, "[ERROR] [升级]") {
		t.Fatal(data)
	}
}

func TestLogFieldsStayOnOneLine(t *testing.T) {
	configFile(t, "")
	log := prepareLogs(io.Discard).logger("监测").With("轮次", 2)
	log.Warn("异常\n伪造消息")
	data := readLogs(t)
	if strings.Count(data, "\n") != 1 || !strings.Contains(data, `异常\n伪造消息 轮次=2`) {
		t.Fatal(data)
	}
}

func TestFirstRunRespectsLogLevel(t *testing.T) {
	configFile(t, "")
	if code := run(t.Context(), []string{"-u", "001", "-p", "fake", "--log-level", "error"}, demoFactory, io.Discard, io.Discard, nil, nil); code != 0 {
		t.Fatal(code)
	}
	if data := readLogs(t); data != "" {
		t.Fatal(data)
	}
}

func TestAlreadyOfflineDuringReconnect(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		client := recoveryClient{fake: fake{status: func(context.Context) (srun.State, error) { return srun.Online, nil }, login: func(context.Context) (srun.Result, error) { return srun.LoggedIn, nil }}, logout: func() (srun.Result, error) { return "已离线", nil }}
		if code := run(ctx, []string{"-c", path}, func(time.Duration) Client { return client }, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool { return false }); code != 130 {
			t.Fatal(code)
		}
		data := readLogs(t)
		if strings.Contains(data, "已退出当前账号") || !strings.Contains(data, "[重连] 已离线") || strings.Contains(data, "已恢复") {
			t.Fatal(data)
		}
	})
}
