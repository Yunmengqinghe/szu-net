package cli

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"szu-net/internal/srun"
)

func writeFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestUninstallKeepsUnrelatedFiles(t *testing.T) {
	for _, o := range []options{{}, {purgeConfig: true}, {purgeLogs: true}, {purgeConfig: true, purgeLogs: true}} {
		home := t.TempDir()
		i := installation{exe: filepath.Join(home, "szu-net"), base: filepath.Join(home, ".szu_net"), path: filepath.Join(home, "test.yaml")}
		writeFixture(t, i.exe, "test")
		writeFixture(t, i.path, "username: '001'\npassword: fake\n")
		logs := filepath.Join(i.base, "logs")
		old := filepath.Join(logs, "2026-01-01.log")
		note := filepath.Join(logs, "notes.log")
		invalid := filepath.Join(logs, "2026-21-01.log")
		for _, p := range []string{old, note, invalid} {
			writeFixture(t, p, "keep")
		}
		if err := i.uninstall(t.Context(), o, nil, filepath.Join(home, "stage"), io.Discard, io.Discard); err != nil {
			t.Fatal(err)
		}
		for p, deleted := range map[string]bool{i.exe: true, i.path: o.purgeConfig, old: o.purgeLogs, note: false, invalid: false} {
			if _, err := os.Stat(p); os.IsNotExist(err) != deleted {
				t.Fatal(p, err)
			}
		}
	}
}

func TestUninstallRequiresConfirmedLogout(t *testing.T) {
	home := t.TempDir()
	i := installation{exe: filepath.Join(home, "szu-net"), base: home, path: filepath.Join(home, "test.yaml")}
	writeFixture(t, i.exe, "test")
	writeFixture(t, i.path, "username: '001'\npassword: fake\n")
	client := recoveryClient{logout: func() (srun.Result, error) { return "", os.ErrPermission }}
	err := i.uninstall(t.Context(), options{logout: true, purgeConfig: true}, func(time.Duration) Client { return client }, filepath.Join(home, "stage"), io.Discard, io.Discard)
	if err == nil {
		t.Fatal("logout failure ignored")
	}
	for _, p := range []string{i.exe, i.path} {
		if _, err := os.Stat(p); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMaintenanceRejectsOtherActiveConfig(t *testing.T) {
	path := configFile(t, "login: {interval: 5m}")
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	lock, err := acquire(path + ".lock")
	if err != nil || lock == nil {
		t.Fatal(err)
	}
	defer lock.Close()
	remove, err := registerMonitor(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	base := filepath.Join(filepath.Dir(path), ".szu_net")
	if _, err := checkMonitors(base, exe, path+"-other", false); err == nil {
		t.Fatal("other config should prevent maintenance")
	}
	if active, err := checkMonitors(base, exe, path, false); err != nil || !active {
		t.Fatal(active, err)
	}
}

func TestPurgeLogsKeepsSelectedConfig(t *testing.T) {
	base := t.TempDir()
	i := installation{exe: filepath.Join(base, "szu-net"), base: base, path: filepath.Join(base, "logs", "2026-01-01.log")}
	writeFixture(t, i.exe, "test")
	writeFixture(t, i.path, "username: '001'\npassword: fake\n")
	if err := i.uninstall(t.Context(), options{purgeLogs: true}, nil, filepath.Join(base, "stage"), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(i.path); err != nil {
		t.Fatal(err)
	}
}
