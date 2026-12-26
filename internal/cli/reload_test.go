package cli

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

func TestRecoverEditedConfig(t *testing.T) {
	for _, tc := range []struct{ name, edit string }{
		{"empty", ""}, {"invalid", "username: '001'\npassword: sensitive\nlogin: {interval: 2m}"}, {"partial", "username: '001'\n"}, {"missing", "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := configFile(t, "login: {interval: 5m}")
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 16*time.Minute)
				defer cancel()
				var times, timeouts []time.Duration
				start := time.Now()
				client := fake{status: func(context.Context) (srun.State, error) {
					times = append(times, time.Since(start))
					var err error
					switch len(times) {
					case 1:
						if tc.edit == "missing" {
							err = os.Remove(path)
						} else {
							err = os.WriteFile(path, []byte(tc.edit), 0600)
						}
					case 2:
						tmp := path + ".tmp"
						if err = os.WriteFile(tmp, []byte("username: '001'\npassword: updated\nlogin: {interval: 10m, timeout: 4s}"), 0600); err == nil {
							err = os.Rename(tmp, path)
						}
					case 3:
						cancel()
					}
					if err != nil {
						t.Fatal(err)
					}
					return srun.Online, nil
				}}
				code := run(ctx, []string{"-c", path}, func(d time.Duration) Client { timeouts = append(timeouts, d); return client }, io.Discard, io.Discard, nil, func(context.Context, config.Config) bool { return true })
				if code != 130 || !slices.Equal(times, []time.Duration{0, 5 * time.Minute, 15 * time.Minute}) || !slices.Equal(timeouts, []time.Duration{10 * time.Second, 4 * time.Second}) {
					t.Fatal(code, times, timeouts)
				}
				data := readLogs(t)
				if strings.Contains(data, "sensitive") || strings.Contains(data, "updated") || !strings.Contains(data, "10 秒调整为 4 秒") || !strings.Contains(data, "密码已变更") || !strings.Contains(data, "[配置] 新配置已生效") || strings.Count(data, "配置加载失败") != 1 {
					t.Fatal(data)
				}
			})
		})
	}
}

func TestEditSchedule(t *testing.T) {
	path := configFile(t, "login: {interval: 15m}")
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
		defer cancel()
		start := time.Now()
		var checks []time.Duration
		client := fake{status: func(context.Context) (srun.State, error) {
			checks = append(checks, time.Since(start))
			if len(checks) > 1 {
				cancel()
				return srun.Online, nil
			}
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			time.AfterFunc(50*time.Millisecond, func() {
				if err := os.WriteFile(path, []byte("username: '001'\npassword: fake\nlogin: {interval: 5m}"), 0600); err != nil {
					t.Error(err)
				}
			})
			return srun.Online, nil
		}}
		code, _, _ := execute(ctx, client, "-c", path)
		if code != 130 || !slices.Equal(checks, []time.Duration{0, 5 * time.Minute}) {
			t.Fatal(code, checks)
		}
	})
}

func TestVersionWithoutConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	var out bytes.Buffer
	if code := Run(t.Context(), []string{"--version"}, nil, &out, io.Discard); code != 0 || !strings.Contains(out.String(), runtime.GOOS+"/"+runtime.GOARCH) {
		t.Fatal(code, out.String())
	}
	if code := Run(t.Context(), []string{"--version", "-t", "5m"}, nil, &out, io.Discard); code != 2 {
		t.Fatal(code)
	}
	if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

func TestLogUTC8Midnight(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}\nlog: {level: debug, max_days: 1}")
	synctest.Test(t, func(t *testing.T) {
		midnight := time.Date(2026, 12, 25, 16, 0, 0, 0, time.UTC)
		time.Sleep(time.Until(midnight.Add(-time.Second)))
		dir := filepath.Join(filepath.Dir(path), ".szu_net", "logs")
		f := fake{login: func(context.Context) (srun.Result, error) {
			data, err := os.ReadFile(filepath.Join(dir, "2026-12-25.log"))
			if err != nil || !bytes.Contains(data, []byte("2026-12-25 23:59:59 [INFO] [系统]")) {
				t.Fatal(err, string(data))
			}
			time.Sleep(time.Second)
			return srun.LoggedIn, nil
		}}
		if code, _, _ := execute(t.Context(), f, "-c", path, "-t", "0", "-u", "001"); code != 0 {
			t.Fatal(code)
		}
		data, err := os.ReadFile(filepath.Join(dir, "2026-12-26.log"))
		if err != nil || !bytes.Contains(data, []byte("2026-12-26 00:00:00 [INFO] [认证]")) {
			t.Fatal(err, string(data))
		}
		if _, err = os.Stat(filepath.Join(dir, "2026-12-25.log")); !os.IsNotExist(err) {
			t.Fatal(err)
		}
	})
}

func TestUninstallPreview(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	t.Setenv("PATH", filepath.Dir(path))
	if runtime.GOOS == "windows" {
		t.Skip("no scheduled task access")
	}
	var out bytes.Buffer
	if code := Run(t.Context(), []string{"--uninstall", "-c", path}, nil, &out, &out); code != 0 || !strings.Contains(out.String(), path) || !strings.Contains(out.String(), "--yes") {
		t.Fatal(code, out.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if data := readLogs(t); data != "" {
		t.Fatal("预览不应写入日志", data)
	}
	for _, args := range [][]string{{"--yes"}, {"--upgrade", "-u", "test"}, {"--uninstall", "--upgrade"}, {"--purge-config"}, {"--upgrade", "--purge-logs"}, {"--check-update", "-t", "5m"}} {
		if code := Run(t.Context(), args, nil, io.Discard, io.Discard); code != 2 {
			t.Fatal(args, code)
		}
	}
}
