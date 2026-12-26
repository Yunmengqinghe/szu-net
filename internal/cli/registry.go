package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"szu-net/internal/config"
)

// 进程退出后仍可能留下登记文件，必须再用配置锁确认。
type registration struct {
	Executable, Config, Runtime string
	Service                     bool
}

func (r registration) live() bool {
	return r.Runtime == "" || busy(filepath.Join(r.Runtime, "live"))
}

func registerMonitor(path, runtimeDir string) (func(), error) {
	base, err := config.UserDir()
	if err != nil {
		return nil, err
	}
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(base, "monitors")
	if err = os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	for _, parent := range []string{base, dir} {
		if info, e := os.Lstat(parent); e != nil || !info.IsDir() {
			return nil, errors.New("监测登记目录不可用")
		}
	}
	f, err := os.CreateTemp(dir, "task-")
	if err != nil {
		return nil, err
	}
	cleanup := func() { os.Remove(f.Name()) }
	r := registration{Executable: exe, Config: path, Runtime: runtimeDir, Service: len(os.Args) > 1 && (os.Args[1] == "--internal-service" || os.Args[1] == "--foreground")}
	if err = errors.Join(json.NewEncoder(f).Encode(r), f.Close()); err != nil {
		cleanup()
		return nil, err
	}
	return cleanup, nil
}

func checkMonitors(base, exe, path string, purgeLogs bool) (bool, error) {
	dir := filepath.Join(base, "monitors")
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	active := false
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return false, err
		}
		var r registration
		if json.Unmarshal(b, &r) != nil || !filepath.IsAbs(r.Config) {
			continue
		}
		if !busy(r.Config) || !r.live() {
			continue
		}
		if r.Config == path && r.Executable == exe {
			active = true
			continue
		}
		if r.Config == path || r.Executable == exe || purgeLogs {
			return false, errors.New("其他监测任务正在使用该程序、配置或日志，请先停止后再试")
		}
	}
	return active, nil
}
