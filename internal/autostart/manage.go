// Package autostart registers the current executable without copying credentials.
package autostart

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"szu-net/internal/platform"
)

const label = "net.szu-net.monitor"

func Manage(ctx context.Context, action, path string, out io.Writer) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if path != "" {
		path, err = filepath.Abs(path)
		if err != nil {
			return err
		}
	}
	if strings.ContainsAny(exe+home+path, "\r\n") {
		return errors.New("自启动路径不能包含换行")
	}
	system := runtime.GOOS
	if platform.IsOpenWrt() {
		system = "openwrt"
	}
	run := func(name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Env = append(os.Environ(), "SZU_EXE="+exe, "SZU_CONFIG="+path)
		cmd.Stdout = out
		cmd.Stderr = out
		return cmd.Run()
	}
	if system == "windows" {
		script, ok := windowsScripts[action]
		if !ok {
			return errors.New("无效操作")
		}
		return run("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", windowsPrelude+script)
	}
	file, body := definition(system, home, exe, path)
	if file == "" {
		return errors.New("当前系统不支持自启动")
	}
	target := "gui/" + fmt.Sprint(os.Getuid())
	const unit = "szu-net.service"
	if info, e := os.Lstat(file); e == nil && !info.Mode().IsRegular() {
		return errors.New("服务路径不是普通文件")
	} else if e != nil && !os.IsNotExist(e) {
		return e
	}
	if action == "status" {
		if _, err := os.Stat(file); os.IsNotExist(err) {
			fmt.Fprintln(out, "未启用自启动")
			return nil
		} else if err != nil {
			return err
		}
		switch system {
		case "linux":
			return run("systemctl", "--user", "show", unit, "-p", "UnitFileState", "-p", "ActiveState")
		case "darwin":
			fmt.Fprintln(out, "已安装登录项", file)
			return nil
		default:
			if err := run(file, "enabled"); err != nil {
				fmt.Fprintln(out, "未启用自启动")
				return nil
			}
			fmt.Fprintln(out, "已启用自启动")
			return nil
		}
	}
	if old, err := os.ReadFile(file); err == nil {
		if !strings.Contains(string(old), "Managed by szu-net") {
			return errors.New("已有同名服务，拒绝覆盖")
		}
	} else if !os.IsNotExist(err) {
		return err
	} else if action == "disable" {
		fmt.Fprintln(out, "未启用自启动")
		return nil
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

func definition(system, home, exe, path string) (string, string) {
	switch system {
	case "linux":
		quote := func(s string) string {
			return "\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"", "%", "%%", "$", "$$").Replace(s) + "\""
		}
		return filepath.Join(home, ".config/systemd/user/szu-net.service"), fmt.Sprintf(`# Managed by szu-net
[Unit]
Description=SZU network monitor
[Service]
ExecStart=%s --internal-service -c %s
Restart=on-abnormal
RestartSec=30
[Install]
WantedBy=default.target
`, quote(exe), quote(path))
	case "darwin":
		escape := func(s string) string { var b strings.Builder; xml.EscapeText(&b, []byte(s)); return b.String() }
		return filepath.Join(home, "Library/LaunchAgents/"+label+".plist"), fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!-- Managed by szu-net -->
<plist version="1.0"><dict>
<key>Label</key><string>%s</string>
<key>ProgramArguments</key><array><string>%s</string><string>--internal-service</string><string>-c</string><string>%s</string></array>
<key>RunAtLoad</key><true/>
<key>KeepAlive</key><dict><key>Crashed</key><true/></dict>
<key>ThrottleInterval</key><integer>30</integer>
</dict></plist>
`, label, escape(exe), escape(path))
	case "openwrt":
		quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
		return "/etc/init.d/szu-net", fmt.Sprintf(`#!/bin/sh /etc/rc.common
# Managed by szu-net
START=99
USE_PROCD=1
start_service() {
 procd_open_instance main
 procd_set_param env HOME=%s
 procd_set_param command %s --internal-service -c %s
 procd_close_instance
}
`, quote(home), quote(exe), quote(path))
	}
	return "", ""
}

const windowsPrelude = `$ErrorActionPreference='Stop'; $user=[Security.Principal.WindowsIdentity]::GetCurrent(); $name='szu-net-'+$user.User.Value; $task=Get-ScheduledTask -TaskName $name -ErrorAction SilentlyContinue; `

var windowsScripts = map[string]string{
	"status":  `if ($task) { $task.State } else { 'Disabled' }`,
	"disable": `if ($task) { Stop-ScheduledTask -TaskName $name; Unregister-ScheduledTask -TaskName $name -Confirm:$false }`,
	"enable":  `$a=New-ScheduledTaskAction -Execute $env:SZU_EXE -Argument ('--internal-service -c "'+$env:SZU_CONFIG+'"'); $t=New-ScheduledTaskTrigger -AtLogOn -User $user.Name; $s=New-ScheduledTaskSettingsSet -ExecutionTimeLimit ([TimeSpan]::Zero) -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries; $p=New-ScheduledTaskPrincipal -UserId $user.Name -LogonType Interactive; if ($task) { Stop-ScheduledTask -TaskName $name }; Register-ScheduledTask -TaskName $name -Action $a -Trigger $t -Settings $s -Principal $p -Force | Out-Null; Start-ScheduledTask -TaskName $name`,
}
