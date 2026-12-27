package autostart

import (
	"bytes"
	"encoding/xml"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDefinitions(t *testing.T) {
	for _, system := range []string{"linux", "darwin", "openwrt"} {
		file, body := definition(system, "/home/test", "/path to/a&b", "/test/a'b$%.yaml")
		if file == "" || !strings.Contains(body, "Managed by szu-net") || !strings.Contains(body, "-c") {
			t.Fatal(system, body)
		}
		switch system {
		case "darwin":
			var doc struct {
				Args []string `xml:"dict>array>string"`
			}
			if err := xml.Unmarshal([]byte(body), &doc); err != nil || len(doc.Args) != 4 || doc.Args[3] != "/test/a'b$%.yaml" {
				t.Fatal(err, doc)
			}
		case "linux":
			if !strings.Contains(body, "$$%%") {
				t.Fatal(body)
			}
		case "openwrt":
			if !strings.Contains(body, "procd_open_instance main\n") {
				t.Fatal(body)
			}
			if !strings.Contains(body, "'\\''") {
				t.Fatal(body)
			}
		}
	}
	for _, action := range []string{"enable", "disable", "status"} {
		if windowsScripts[action] == "" {
			t.Fatal(action)
		}
	}
}

func TestLinuxLifecycle(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd")
	}
	if _, err := os.Stat("/etc/openwrt_release"); err == nil {
		t.Skip("OpenWrt")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	stub := filepath.Join(home, "systemctl")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho \"$@\"\necho UnitFileState=enabled\necho ActiveState=active\n"), 0700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	path := filepath.Join(home, "my config.yaml")
	for _, action := range []string{"enable", "status", "disable", "status"} {
		if err := Manage(t.Context(), action, path, &out); err != nil {
			t.Fatal(action, err)
		}
		if action == "enable" {
			file, _ := definition("linux", home, "", "")
			body, err := os.ReadFile(file)
			if err != nil || !strings.Contains(string(body), "\""+path+"\"") {
				t.Fatal(err, string(body))
			}
		}
	}
	for _, want := range []string{"--user enable szu-net.service", "--user restart szu-net.service", "--user disable --now"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, out.String())
		}
	}
	if strings.Contains(out.String(), "自启动") {
		t.Fatal("状态文案应由命令行输出", out.String())
	}
}

func TestOpenWrtEnable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires sh")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "szu-net")
	// 模拟 procd：首次启动没有实例，重复启用时已有实例。
	stub := `#!/bin/sh
echo "$1" >> "$0.calls"
case "$1" in
  enable) exit 0 ;;
  running) test -f "$0.active" ;;
  start) touch "$0.active" ;;
  restart) test -f "$0.active" ;;
  *) exit 2 ;;
esac
`
	if err := os.WriteFile(script, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(name string, args ...string) error { return exec.CommandContext(t.Context(), name, args...).Run() }
	for range 2 {
		if err := enableOpenWrt(t.Context(), script, run); err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(script + ".calls")
	if err != nil || string(data) != "enable\nrunning\nstart\nenable\nrunning\nrestart\n" {
		t.Fatal(string(data), err)
	}
}

func TestRefuseDifferentService(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd")
	}
	if _, err := os.Stat("/etc/openwrt_release"); err == nil {
		t.Skip("OpenWrt")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", home)
	if err := os.WriteFile(filepath.Join(home, "systemctl"), []byte("#!/bin/sh\necho called\n"), 0700); err != nil {
		t.Fatal(err)
	}
	a := filepath.Join(home, "a.yaml")
	var out bytes.Buffer
	if err := Manage(t.Context(), "enable", a, &out); err != nil {
		t.Fatal(err)
	}
	file, _ := definition("linux", home, "", "")
	before, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"status", "enable", "disable"} {
		out.Reset()
		if err := Manage(t.Context(), action, filepath.Join(home, "b.yaml"), &out); err == nil || strings.Contains(out.String(), "called") {
			t.Errorf("%s: %v %s", action, err, out.String())
		}
		after, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("service changed", err)
		}
	}
}
