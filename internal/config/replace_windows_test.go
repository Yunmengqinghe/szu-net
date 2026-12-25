package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsConfigReplacement(t *testing.T) {
	for _, release := range []bool{true, false} {
		path := filepath.Join(t.TempDir(), "config.yaml")
		if err := os.WriteFile(path, []byte("old"), 0600); err != nil {
			t.Fatal(err)
		}
		name, err := windows.UTF16PtrFromString(path)
		if err != nil {
			t.Fatal(err)
		}
		h, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if release {
			time.AfterFunc(100*time.Millisecond, func() { windows.CloseHandle(h) })
		}
		saved, err := writeConfig(path, []byte("new"), true)
		if !release {
			windows.CloseHandle(h)
		}
		if saved != release || (err == nil) != release {
			t.Fatalf("release=%t saved=%t err=%v", release, saved, err)
		}
		data, err := os.ReadFile(path)
		want := "old"
		if release {
			want = "new"
		}
		if err != nil || string(data) != want {
			t.Fatalf("expected %q, got %q: %v", want, data, err)
		}
		files, err := os.ReadDir(filepath.Dir(path))
		if err != nil || len(files) != 1 {
			t.Fatal("temporary file left behind", files, err)
		}
	}
}
