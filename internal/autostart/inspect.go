package autostart

import (
	"context"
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

type State struct {
	Installed, Enabled, Running bool
}

type target struct{ system, exe, home, path, file, body string }

// Linux 替换运行中的文件后，/proc/self/exe 会指向旧映像。
var exe, executableErr = os.Executable()

func resolve(path string) (target, error) {
	err := executableErr
	if err != nil {
		return target{}, err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return target{}, err
	}
	if path == "" {
		path = filepath.Join(home, ".szu_net", "config.yaml")
	} else {
		path, err = filepath.Abs(path)
		if err != nil {
			return target{}, err
		}
	}
	if strings.ContainsAny(exe+home+path, "\r\n") {
		return target{}, errors.New("自启动路径不能包含换行")
	}
	system := runtime.GOOS
	if platform.IsOpenWrt() {
		system = "openwrt"
	}

	file, body := definition(system, home, exe, path)
	if file == "" && system != "windows" {
		return target{}, errors.New("当前系统不支持自启动")
	}
	return target{system, exe, home, path, file, body}, nil
}

// 只接受本程序为同一程序和配置生成的定义，包括已发布的旧格式。
func (t target) owned() (bool, error) {
	info, err := os.Lstat(t.file)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("服务路径不是普通文件")
	}
	old, err := os.ReadFile(t.file)
	if err != nil {
		return false, err
	}
	body := t.body
	if t.system == "openwrt" && !strings.Contains(string(old), "procd_open_instance main") {
		body = strings.Replace(body, "procd_open_instance main", "procd_open_instance", 1)
	}
	flag, legacy := " --internal-service -c ", " -c "
	if t.system == "darwin" {
		flag, legacy = "<string>--internal-service</string>", ""
	}
	if string(old) == body || string(old) == strings.Replace(body, flag, legacy, 1) || string(old) == strings.Replace(body, "--internal-service", "--foreground", 1) {
		return true, nil
	}
	return false, errors.New("同名自启动项的程序、配置路径或定义不匹配，请核对 -c 和安装路径")
}

func (t target) windows(ctx context.Context, action string, out io.Writer) error {
	script, ok := windowsScripts[action]
	if !ok {
		return errors.New("无效操作")
	}
	cmd := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", windowsPrelude+script)
	cmd.Env = append(os.Environ(), "SZU_EXE="+t.exe, "SZU_CONFIG="+t.path)
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("计划任务操作失败，请核对程序、配置路径和任务归属: %w", err)
	}
	return nil
}

func Inspect(ctx context.Context, path string) (State, error) {
	t, err := resolve(path)
	if err != nil {
		return State{}, err
	}
	if t.system == "windows" {
		var out strings.Builder
		if err = t.windows(ctx, "status", &out); err != nil {
			return State{}, err
		}
		switch strings.TrimSpace(out.String()) {
		case "Absent":
			return State{}, nil
		case "Disabled":
			return State{Installed: true}, nil
		case "Ready", "Running", "Queued":
			return State{Installed: true, Enabled: true, Running: strings.TrimSpace(out.String()) != "Ready"}, nil
		default:
			return State{}, errors.New("计划任务状态未知")
		}
	}
	found, err := t.owned()
	if err != nil || !found {
		return State{}, err
	}
	state := State{Installed: true}
	switch t.system {
	case "linux":
		data, err := exec.CommandContext(ctx, "systemctl", "--user", "show", unit, "-p", "UnitFileState", "-p", "ActiveState").Output()
		if err != nil {
			return State{}, err
		}
		for _, line := range strings.Split(string(data), "\n") {
			switch line {
			case "UnitFileState=enabled", "UnitFileState=enabled-runtime":
				state.Enabled = true
			case "ActiveState=active", "ActiveState=activating":
				state.Running = true
			}
		}
	case "darwin":
		state.Enabled = true
		data, _ := exec.CommandContext(ctx, "launchctl", "print", domain()+"/"+label).Output()
		state.Running = strings.Contains(string(data), "state = running")
	case "openwrt":
		state.Enabled = exec.CommandContext(ctx, t.file, "enabled").Run() == nil
		state.Running = openWrtRunning(ctx, t.file)
	}
	return state, ctx.Err()
}
