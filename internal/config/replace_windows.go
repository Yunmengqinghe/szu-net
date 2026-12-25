package config

import (
	"errors"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// Windows 上目标文件被未共享删除权限的句柄短暂占用时，重命名可能失败。
// 始终保留旧文件，最多重试约 1 秒。
func replaceConfig(src, dst string) error {
	for attempt := 0; ; attempt++ {
		err := os.Rename(src, dst)
		if attempt >= 8 || (!errors.Is(err, windows.ERROR_ACCESS_DENIED) && !errors.Is(err, windows.ERROR_SHARING_VIOLATION)) {
			return err
		}
		time.Sleep(min(10*time.Millisecond<<attempt, 200*time.Millisecond))
	}
}
