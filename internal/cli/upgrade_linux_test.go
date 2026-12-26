package cli

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"szu-net/internal/autostart"
	"szu-net/internal/platform"
)

// 仅模拟 systemctl 和门户，实际子进程、状态登记、配置锁和映像替换走生产路径。
func TestUpgradeRunningTask(t *testing.T) {
	if platform.IsOpenWrt() {
		t.Skip("systemd")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"background", "service"} {
		for _, scenario := range []string{"success", "rollback"} {
			t.Run(mode+"/"+scenario, func(t *testing.T) {
				path := configFile(t, "login: {interval: 5m, retry_timeout: 1m}\n")
				home := filepath.Dir(path)
				original, _ := os.ReadFile(path)
				t.Setenv("PATH", home)
				ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
				defer cancel()
				i := installation{exe: filepath.Join(home, "installed"), path: path, base: filepath.Join(home, ".szu_net"), background: mode == "background"}
				stage := filepath.Join(home, "stage")
				if err := os.WriteFile(i.exe, image, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(stage, image, 0700); err != nil {
					t.Fatal(err)
				}
				ref := filepath.Join(home, "new-image")
				if err := os.Link(stage, ref); err != nil {
					t.Fatal(err)
				}
				t.Setenv("SZU_TEST_NEW_IMAGE", ref)
				if scenario == "rollback" {
					t.Setenv("SZU_TEST_FAIL_START", "1")
				}
				if !i.background {
					stub := `#!/bin/sh
case "$2" in
 start)
  [ -n "$SZU_TEST_FAIL_START" ] && [ "$HOME/installed" -ef "$SZU_TEST_NEW_IMAGE" ] && exit 1
  "$HOME/installed" --internal-service -c "$HOME/config.yaml" </dev/null >/dev/null 2>&1 &
  ;;
 show) echo UnitFileState=enabled; echo ActiveState=active ;;
esac
exit 0
`
					if err := os.WriteFile(filepath.Join(home, "systemctl"), []byte(stub), 0700); err != nil {
						t.Fatal(err)
					}
					if err := autostart.Manage(ctx, "enable", path, io.Discard); err != nil {
						t.Fatal(err)
					}
					i.service = autostart.State{Installed: true, Enabled: true, Running: true}
				}
				defer func() {
					cleanup, done := context.WithTimeout(context.Background(), 5*time.Second)
					defer done()
					lock, err := i.stop(cleanup, io.Discard)
					if err != nil {
						t.Error(err)
					} else {
						lock.Close()
					}
				}()
				if err := i.resume(ctx, version, io.Discard, io.Discard); err != nil {
					t.Fatal(err)
				}
				err := i.upgrade(ctx, stage, "v2.0.0", io.Discard, io.Discard)
				want := "v2.0.0"
				if scenario == "rollback" {
					want = version
					if data, e := os.ReadFile(path); err == nil || e != nil || string(data) != string(original) {
						t.Fatal("未恢复原配置", err, e)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				state, ok := activeState(path)
				if !ok || state.Version != want || state.Service != i.service.Running || state.Executable != i.exe {
					t.Fatal("任务状态错误", state, err)
				}
			})
		}
	}
}
