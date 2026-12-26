package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

// 子进程校验实际收到的凭据，登录次数写回文件供父进程检查。
type credentialClient struct{ demoClient }

func credentialFactory(time.Duration) Client { return &credentialClient{} }

func (c *credentialClient) Login(ctx context.Context, username, password, offlineIP string) (srun.Result, error) {
	f, err := os.OpenFile(os.Getenv("SZU_TEST_LOGIN_RECORD"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	_, err = f.WriteString("login\n")
	if err = errors.Join(err, f.Close()); err != nil {
		return "", err
	}
	if username != "001" || password != os.Getenv("SZU_TEST_PASSWORD") || offlineIP != "" {
		return "", errors.New("登录参数未原样传入")
	}
	if os.Getenv("SZU_TEST_REJECT_LOGIN") == "1" {
		return "", errors.New("模拟门户拒绝认证")
	}
	return c.demoClient.Login(ctx, username, password, offlineIP)
}

func TestInitialLoginCredentials(t *testing.T) {
	for _, interval := range []string{"0", "15m"} {
		for _, tc := range []struct {
			name, password string
			reject         bool
		}{
			{"plain", "fake", false},
			{"trailing-period", "fake.", false},
			{"special-characters", "fake $'\"中文", false},
			{"rejected", "fake.", true},
		} {
			t.Run(interval+"/"+tc.name, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("USERPROFILE", home)
				t.Setenv("PATH", home) // 面板无需查询宿主的自启动服务。
				record := filepath.Join(home, "login-record")
				t.Setenv("SZU_TEST_LOGIN_RECORD", record)
				t.Setenv("SZU_TEST_PASSWORD", tc.password)
				reject := "0"
				if tc.reject {
					reject = "1"
				}
				t.Setenv("SZU_TEST_REJECT_LOGIN", reject)
				path := filepath.Join(home, ".szu_net", "config.yaml")
				t.Cleanup(func() {
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					defer cancel()
					if busy(path) {
						var out bytes.Buffer
						if code := Run(ctx, []string{"-t", "0"}, credentialFactory, &out, &out); code != 0 {
							t.Errorf("停止监测失败：%d %s", code, &out)
						}
						for busy(path) && ctx.Err() == nil {
							time.Sleep(20 * time.Millisecond)
						}
						if busy(path) {
							t.Error("监测未停止")
						}
					}
				})
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				var out, diag bytes.Buffer
				code := Run(ctx, []string{"-u", "001", "-p", tc.password, "-t", interval}, credentialFactory, &out, &diag)
				cfg, err := config.LoadStatus("")
				if err != nil {
					t.Fatal(err)
				}
				if tc.reject {
					if code != 1 || !strings.Contains(diag.String(), "模拟门户拒绝认证") || cfg.Username != "" || cfg.Password != "" || cfg.Interval != 0 || busy(path) {
						t.Fatalf("拒绝后配置或进程状态错误：code=%d out=%s diag=%s", code, &out, &diag)
					}
				} else {
					wantInterval := time.Duration(0)
					if interval == "15m" {
						wantInterval = 15 * time.Minute
					}
					if code != 0 || !strings.Contains(out.String(), "登录成功") || cfg.Username != "001" || cfg.Password != tc.password || cfg.Interval != wantInterval || busy(path) != (interval == "15m") {
						t.Fatalf("首次登录或保存失败：code=%d out=%s diag=%s", code, &out, &diag)
					}
				}
				calls, err := os.ReadFile(record)
				if err != nil || string(calls) != "login\n" {
					t.Fatal("首次启动必须只提交一次认证", err)
				}
				if strings.Contains(out.String()+diag.String()+readLogs(t), tc.password) {
					t.Fatal("输出或日志包含密码")
				}
			})
		}
	}
}
