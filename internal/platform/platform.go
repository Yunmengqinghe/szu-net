// Package platform centralizes defaults that depend on the host OS.
package platform

import (
	"os"
	"runtime"
	"runtime/debug"
)

func IsOpenWrt() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	_, err := os.Stat("/etc/openwrt_release")
	return err == nil
}

// 在启动时应用一次。用户提供的 Go 环境变量优先。
func TuneRuntime() {
	if !IsOpenWrt() {
		return
	}
	if os.Getenv("GOMEMLIMIT") == "" {
		debug.SetMemoryLimit(16 << 20)
	}
	if os.Getenv("GOGC") == "" {
		debug.SetGCPercent(50)
	}
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(1)
	}
}

func DefaultLogDays() int {
	if IsOpenWrt() {
		return 3
	}
	return 7
}
