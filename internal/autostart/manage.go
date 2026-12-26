// Package autostart registers the current executable without copying credentials.
package autostart

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
)

const label = "net.szu-net.monitor"

const unit = "szu-net.service"

func domain() string { return "gui/" + fmt.Sprint(os.Getuid()) }

func Manage(ctx context.Context, action, path string, out io.Writer) error {
	if action == "status" {
		state, err := Inspect(ctx, path)
		if err != nil {
			return err
		}
		if state.Enabled {
			fmt.Fprintln(out, "已启用自启动")
		} else {
			fmt.Fprintln(out, "未启用自启动")
		}
		if state.Installed {
			if state.Running {
				fmt.Fprintln(out, "服务运行中")
			} else {
				fmt.Fprintln(out, "服务未运行")
			}
		}
		return nil
	}
	t, err := resolve(path)
	if err != nil {
		return err
	}
	if t.system == "windows" {
		return t.windows(ctx, action, out)
	}
	found, err := t.owned()
	if err != nil {
		return err
	}
	if !found && action != "enable" {
		if action == "disable" {
			fmt.Fprintln(out, "未启用自启动")
			return nil
		}
		return errors.New("未安装自启动")
	}
	system, file, body, target := t.system, t.file, t.body, domain()
	run := func(name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Stdout = out
		cmd.Stderr = out
		return cmd.Run()
	}

	if action == "stop" || action == "start" {
		switch system {
		case "linux":
			return run("systemctl", "--user", action, unit)
		case "darwin":
			if action == "stop" {
				return run("launchctl", "kill", "SIGTERM", target+"/"+label)
			}
			return run("launchctl", "kickstart", target+"/"+label)
		default:
			return run(file, action)
		}
	}
	if action == "disable" {
		switch system {
		case "linux":
			err = run("systemctl", "--user", "disable", "--now", unit)
		case "darwin":
			if exec.CommandContext(ctx, "launchctl", "print", target+"/"+label).Run() == nil {
				err = run("launchctl", "bootout", target+"/"+label)
			}
		case "openwrt":
			if err = run(file, "disable"); err == nil && openWrtRunning(ctx, file) {
				err = run(file, "stop")
			}
		}
		if err != nil {
			return err
		}
		if err = os.Remove(file); err != nil {
			return err
		}
		if system == "linux" {
			return run("systemctl", "--user", "daemon-reload")
		}
		return nil
	}
	if action != "enable" {
		return errors.New("无效操作")
	}
	if err = os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		return err
	}
	mode := os.FileMode(0600)
	if system == "openwrt" {
		mode = 0755
	}
	if err = installFile(file, body, mode); err != nil {
		return err
	}
	switch system {
	case "linux":
		if err = run("systemctl", "--user", "daemon-reload"); err != nil {
			return err
		}
		if err = run("systemctl", "--user", "enable", unit); err != nil {
			return err
		}
		return run("systemctl", "--user", "restart", unit)
	case "darwin":
		if exec.CommandContext(ctx, "launchctl", "print", target+"/"+label).Run() == nil {
			if err = run("launchctl", "bootout", target+"/"+label); err != nil {
				return err
			}
		}
		return run("launchctl", "bootstrap", target, file)
	default:
		return enableOpenWrt(ctx, file, run)
	}
}

func enableOpenWrt(ctx context.Context, file string, run func(string, ...string) error) error {
	if err := run(file, "enable"); err != nil {
		return err
	}
	if openWrtRunning(ctx, file) {
		return run(file, "restart")
	}
	return run(file, "start")
}

// 服务脚本存在或已启用时，procd 中仍可能没有运行中的实例。
func openWrtRunning(ctx context.Context, file string) bool {
	return exec.CommandContext(ctx, file, "running").Run() == nil
}

func installFile(path, body string, mode os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".szu-net-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(body)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
