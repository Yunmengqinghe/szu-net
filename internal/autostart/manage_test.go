package autostart

import (
	"bytes"
	"encoding/xml"
	"os"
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
	if err := os.WriteFile(stub, []byte("#!/bin/sh\necho \"$@\"\n"), 0700); err != nil {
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
	for _, want := range []string{"--user enable szu-net.service", "--user restart szu-net.service", "--user show", "--user disable --now", "未启用自启动"} {
		if !strings.Contains(out.String(), want) {
			t.Fatal(want, out.String())
		}
	}
}
