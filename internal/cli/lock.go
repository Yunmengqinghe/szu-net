package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

func canonicalPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	// 配置被删除后，仍要解析父目录中的符号链接和 Windows 短路径。
	if dir, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		return filepath.Join(dir, filepath.Base(path))
	}
	return path
}

func claimSession(ctx context.Context, path string, exclusive, single, stopOnly bool, stdout, stderr io.Writer) (*os.File, int) {
	lock, e := acquire(path + ".lock")
	if e != nil {
		fmt.Fprintln(stderr, "无法锁定配置", e)
		return nil, 2
	}
	if lock == nil {
		_, missing := os.Stat(path)
		if exclusive || (single && (!stopOnly || os.IsNotExist(missing))) {
			lock, e = stopAndLock(ctx, path)
			if e != nil {
				fmt.Fprintln(stderr, e)
				return nil, 1
			}
		} else {
			if stopOnly {
				fmt.Fprintln(stdout, "已关闭定时监测，已有进程将自动退出")
			} else {
				fmt.Fprintln(stdout, "已有进程运行，监测进程将自动读取配置")
			}
			return nil, 0
		}
	}
	if stopOnly {
		lock.Close()
		fmt.Fprintln(stdout, "已关闭定时监测，保留当前连接")
		return nil, 0
	}
	if stopping(path) && !clearAbandonedStop(path) {
		lock.Close()
		fmt.Fprintln(stderr, "监测正在停止，请稍后再试")
		return nil, 1
	}
	return lock, 0
}

// 只有同时持有配置锁和接管锁，才能清除异常退出留下的空通知目录。
func clearAbandonedStop(path string) bool {
	guard, err := acquire(path + ".takeover.lock")
	if err != nil || guard == nil {
		return false
	}
	defer guard.Close()
	err = os.Remove(path + ".stop")
	return err == nil || os.IsNotExist(err)
}

// 取得配置锁后才撤销停止通知，防止退出与接管之间启动第二个实例。
func stopAndLock(ctx context.Context, path string) (lock *os.File, err error) {
	guard, err := acquire(path + ".takeover.lock")
	if err != nil {
		return nil, err
	}
	if guard == nil {
		return nil, fmt.Errorf("已有进程正在接管监测")
	}
	defer guard.Close()
	marker := path + ".stop"
	if err = os.Mkdir(marker, 0700); err != nil && !stopping(path) {
		return nil, err
	}
	defer func() {
		if e := os.Remove(marker); e != nil {
			if lock != nil {
				lock.Close()
				lock = nil
			}
			err = e
		}
	}()
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) && wait(ctx, 100*time.Millisecond) {
		if lock, err = acquire(path + ".lock"); err != nil || lock != nil {
			return lock, err
		}
	}
	return nil, fmt.Errorf("未能停止监测")
}

func stopping(path string) bool {
	info, err := os.Stat(path + ".stop")
	return err == nil && info.IsDir()
}

func busy(path string) bool {
	path = canonicalPath(path)
	if _, e := os.Stat(path + ".lock"); os.IsNotExist(e) {
		return false
	}
	f, e := acquire(path + ".lock")
	if f != nil {
		f.Close()
	}
	return e == nil && f == nil
}
