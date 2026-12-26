package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"szu-net/internal/config"
)

func TestCheckConfigReadOnly(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	var out bytes.Buffer
	check := func(want int, args ...string) {
		t.Helper()
		out.Reset()
		code := Run(t.Context(), append([]string{"--check-config"}, args...), nil, &out, &out)
		if code != want || strings.Contains(out.String(), "private") {
			t.Fatalf("code=%d output=%q", code, out.String())
		}
	}
	check(0)
	if files, _ := os.ReadDir(home); len(files) != 0 {
		t.Fatal(files)
	}
	path := filepath.Join(home, "custom.yaml")
	check(2, "-c", path)
	for _, extra := range []string{"", "config_version: 3", "config_version: 4", "config_version: 1.5", "interval: 5m\nlogin: {interval: 10m}", "log_level: private", "login: {timeout: [private]}"} {
		body := "username: private\npassword: private\n" + extra
		writeFixture(t, path, body)
		want := 2
		if extra == "" || extra == "config_version: 3" {
			want = 0
		}
		check(want, "-c", path)
		if data, _ := os.ReadFile(path); string(data) != body {
			t.Fatal("只读检查修改了文件")
		}
	}
	check(2, "-c", path, "-u", "private")
	check(2, "--upgrade")
}

func TestUpgradeConfig(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"idle", "background", "service"} {
		for _, scenario := range []string{"success", "current", "invalid", "edit", "failure", "recovery-failure", "missing"} {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				dir := t.TempDir()
				i := installation{exe: filepath.Join(dir, "installed.exe"), path: filepath.Join(dir, "custom config.yaml"), background: mode == "background"}
				i.service.Running = mode == "service"
				stage := filepath.Join(dir, "stage.exe")
				if err := os.Link(exe, stage); err != nil {
					data, e := os.ReadFile(exe)
					if e != nil {
						t.Fatal(e)
					}
					if e = os.WriteFile(stage, data, 0700); e != nil {
						t.Fatal(e)
					}
				}
				writeFixture(t, i.exe, "old")
				body := "username: 001\npassword: ' private # '\ninterval: 15m\nlog_level: warn\nlog_max_days: 14\nlogin: {retry_timeout: 5m, timeout: 7s}\nnetwork: {attempts: 3}\n"
				switch scenario {
				case "current":
					body = "config_version: 3\nusername: 001\npassword: ' private # '\nlogin: {interval: 15m}\n# keep\n"
				case "invalid":
					body += "config_version: 99\n"
				}
				if scenario != "missing" {
					writeFixture(t, i.path, body)
				}
				before, _ := os.Stat(i.path)
				plan, err := i.prepareConfig(t.Context(), stage)
				if scenario == "invalid" || scenario == "missing" && mode != "idle" {
					if err == nil || strings.Contains(err.Error(), "private") {
						t.Fatal(err)
					}
					if data, _ := os.ReadFile(i.exe); string(data) != "old" {
						t.Fatal("预检失败替换了程序")
					}
					if before != nil {
						if data, _ := os.ReadFile(i.path); string(data) != body {
							t.Fatal("预检失败修改了配置")
						}
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if plan.backup != "" {
					info, e := os.Stat(plan.backup)
					if e != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
						t.Fatal(info, e)
					}
				}
				stop := func(ctx context.Context, out io.Writer) (*os.File, error) {
					if scenario == "edit" {
						body += "# edited\n"
						writeFixture(t, i.path, body)
					}
					return acquire(i.path + ".lock")
				}
				var calls []string
				resume := func(ctx context.Context, want string, out, diag io.Writer) error {
					if busy(i.path) {
						t.Fatal("恢复时锁未释放")
					}
					calls = append(calls, want)
					if want == version {
						if data, _ := os.ReadFile(i.path); string(data) != body {
							t.Fatal("旧任务恢复前未复原配置")
						}
						if data, _ := os.ReadFile(i.exe); string(data) != "old" {
							t.Fatal("旧任务恢复前未复原程序")
						}
						if scenario == "recovery-failure" {
							return errors.New("old failed")
						}
						return nil
					}
					if scenario != "missing" && scenario != "current" {
						c, e := config.Load(i.path, config.Overrides{})
						if e != nil || c.Username != "001" || c.Password != " private # " || c.Interval != 15*time.Minute || c.Timeout != 7*time.Second || c.Level != "warn" || c.MaxDays != 14 || c.Attempts != 3 {
							t.Fatal("迁移后配置不一致", e)
						}
						data, _ := os.ReadFile(i.path)
						if !bytes.Contains(data, []byte("config_version: 3")) || bytes.Contains(data, []byte("retry_timeout")) {
							t.Fatal("未完成迁移")
						}
					}
					if scenario == "failure" || scenario == "recovery-failure" {
						return errors.New("new failed")
					}
					return nil
				}
				err = i.commitUpgrade(t.Context(), stage, "v2.0.0", io.Discard, io.Discard, plan, stop, resume)
				want := "v2.0.0"
				switch scenario {
				case "edit":
					want = version
				case "failure", "recovery-failure":
					want += "," + version
				case "current":
					now, e := os.Stat(i.path)
					if e != nil || !os.SameFile(before, now) {
						t.Fatal("重写了当前版本配置")
					}
				case "missing":
					if _, e := os.Stat(i.path); !os.IsNotExist(e) {
						t.Fatal("创建了配置")
					}
				}
				if strings.Join(calls, ",") != want || (err != nil) != (want != "v2.0.0") {
					t.Fatal(calls, err)
				}
				if scenario == "recovery-failure" {
					if data, _ := os.ReadFile(plan.backup); string(data) != body || !strings.Contains(err.Error(), plan.backup) {
						t.Fatal("未保留备份", err)
					}
				} else if plan.dir != "" {
					if _, e := os.Stat(plan.dir); !os.IsNotExist(e) {
						t.Fatal("遗留配置副本")
					}
				}
			})
		}
	}
}
