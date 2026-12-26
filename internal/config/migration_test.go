package config

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestMigrationSteps(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, body := range []string{
		"interval: 10m\nlog_level: warn\n",
		"config_version: 1\ninterval: 10m\nlog_level: warn\n",
		"config_version: 2\nlogin: {interval: 10m, retry_timeout: 30s}\nlog: {level: warn}\n",
	} {
		original := []byte(body + "username: 001\npassword: \" # : 00\\n尾 \"\n")
		if err := os.WriteFile(path, original, 0600); err != nil {
			t.Fatal(err)
		}
		data, err := Check(path)
		if err != nil || !bytes.Contains(data, []byte("config_version: 3")) || bytes.Contains(data, []byte("retry_timeout")) || bytes.Contains(data, []byte("network:")) {
			t.Fatal("迁移字段错误", err)
		}
		if raw, _ := os.ReadFile(path); !bytes.Equal(raw, original) {
			t.Fatal("预检修改了配置")
		}
		if err = Install(path, data); err != nil {
			t.Fatal(err)
		}
		if again, e := Check(path); e != nil || again != nil {
			t.Fatal("重复迁移", e)
		}
		c, e := Load(path, Overrides{})
		if e != nil || c.Username != "001" || c.Password != " # : 00\n尾 " || c.Interval != 10*time.Minute || c.Level != "warn" || c.Attempts != 1 {
			t.Fatal("迁移后的生效配置错误", e)
		}
	}
}

func TestUnsafeMigrationCannotBeSaved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, body := range []string{"config_version: 99", "config_version: 0", "config_version: 2\nconfig_version: 3", "login: {retry_timeout: [5m]}", "log_level: warn\nlog: {level: info}"} {
		original := []byte("username: user\npassword: 'private'\n" + body)
		if err := os.WriteFile(path, original, 0600); err != nil {
			t.Fatal(err)
		}
		level := "debug"
		if _, err := LoadAndSave(path, Overrides{Level: &level}); err == nil {
			t.Error("应拒绝不安全的迁移", body)
		}
		if data, _ := os.ReadFile(path); !bytes.Equal(data, original) {
			t.Fatal("改写了原文件")
		}
	}
}
