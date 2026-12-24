package config

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoad(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	path := filepath.Join(home, ".szu_net", "config.yaml")
	u, p := "001", "secret"
	o := Overrides{Username: &u, Password: &p}
	c, err := Load("", o)
	if err != nil || c.Timeout != 10*time.Second || c.Interval != 0 || c.Level != "info" || c.RetryTimeout != 0 || c.MaxDays != 7 {
		t.Fatal(c, err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(path, "username: 001\npassword: secret\nlogin: {interval: 30m, retry_timeout: 5m, timeout: 2s}\nlog: {level: warn, max_days: 14}")
	interval := "1h"
	c, err = Load("", Overrides{Interval: &interval})
	if err != nil || c.Username != "001" || c.Password != p || c.Interval != time.Hour || c.RetryTimeout != 5*time.Minute || c.MaxDays != 14 || c.Timeout != 2*time.Second || c.Level != "warn" {
		t.Fatal(c, err)
	}
	zero := "0m"
	c, err = Load("", Overrides{Interval: &zero})
	if err != nil || c.Interval != 0 || c.RetryTimeout != 5*time.Minute || c.Timeout != 2*time.Second {
		t.Fatal(c, err)
	}
	if c, err = Load("", Overrides{}); err != nil || c.Interval != 30*time.Minute {
		t.Fatal(c, err)
	}
	timeout, disabled := "7s", "0"
	c, err = Load("", Overrides{Timeout: &timeout, RetryTimeout: &disabled})
	if err != nil || c.Timeout != 7*time.Second || c.RetryTimeout != 0 {
		t.Fatal(c, err)
	}
	other := filepath.Join(t.TempDir(), "custom")
	if _, err = Load(other, o); err == nil || !strings.Contains(err.Error(), other) {
		t.Fatal(err)
	}
	write(other, "username: other\npassword: other\nlogin: {interval: bad}")
	c, err = Load(other, Overrides{Interval: &interval, Password: &p})
	if err != nil || c.Username != "other" || c.Password != p || c.Interval != time.Hour || c.RetryTimeout != 0 || c.MaxDays != 7 {
		t.Fatal(c, err)
	}
	empty := ""
	if _, err = Load("", Overrides{Password: &empty}); err == nil {
		t.Fatal("empty override")
	}
	for _, body := range []string{
		"password: [secret",
		"password: secret\npassword: secret",
		"login: {unknown: secret}",
		"log: {level: trace}",
		"login: {timeout: 0s}",
		"login: {retry: 3}",
		"login: {retry_timeout: -1s}",
		"login: {retry_timeout: bogus}",
		"log: {max_days: 0}",
		"log: {max_days: 1.2}",
		"login: {retry: 1.2}",
		"login: {interval: null}",
		"login: {interval: -1m}",
		"login: {interval: 0m}",
		"---\n{}\n---\n{}",
		"password: [secret]",
	} {
		write(other, body)
		if _, err := Load(other, o); err == nil || !strings.Contains(err.Error(), other) || strings.Contains(err.Error(), "secret") {
			t.Errorf("%q: %v", body, err)
		}
	}
}

func TestConfigDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Setenv("USERPROFILE", "")
	} else {
		t.Setenv("HOME", "")
		t.Setenv("XDG_CONFIG_HOME", "")
	}
	if _, err := Load("", Overrides{}); err == nil || !strings.Contains(err.Error(), "-c") {
		t.Fatal(err)
	}
	if cfg, err := Load("../../config.example.yaml", Overrides{}); err != nil || cfg.Interval != 5*time.Minute || cfg.RetryTimeout != 5*time.Minute || cfg.MaxDays != 7 {
		t.Fatal(cfg, err)
	}
}

func TestConcurrentInitialSave(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	dir := filepath.Join(home, ".szu_net")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	u, p := "00123", " Test: #引号\"\n第二行 "
	var cfg [2]Config
	for i := range cfg {
		c, err := Load("", Overrides{Username: &u, Password: &p})
		if err != nil {
			t.Fatal(err)
		}
		cfg[i] = c
	}
	saved := make(chan bool, 2)
	for i := range cfg {
		go func() {
			ok, err := cfg[i].SaveInitial()
			if err != nil {
				t.Error(err)
			}
			saved <- ok
		}()
	}
	if first, second := <-saved, <-saved; first == second {
		t.Fatal("应有且只有一次写入")
	}
	c, err := Load("", Overrides{})
	if err != nil || c.Username != u || c.Password != p {
		t.Fatal("特殊字符未正确还原", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatal("临时文件未清理", err)
	}
}
