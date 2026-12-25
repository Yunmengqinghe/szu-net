package cli

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/fsnotify/fsnotify"
)

// 监听父目录，既能发现原地编辑，也能发现临时文件替换。
type configWatch struct {
	verifyPeriodically bool
	events             <-chan fsnotify.Event
	failures           <-chan error
	close              func() error
}

func watchConfig(path string) *configWatch {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil
	}
	if err = w.Add(filepath.Dir(path)); err != nil {
		w.Close()
		return nil
	}
	if target, err := filepath.EvalSymlinks(path); err == nil && filepath.Dir(target) != filepath.Dir(path) {
		if err = w.Add(filepath.Dir(target)); err != nil {
			w.Close()
			return nil
		}
	}
	// Windows 上文件替换可能漏报，监听仍在运行时也定期核对文件。
	return &configWatch{verifyPeriodically: runtime.GOOS == "windows", events: w.Events, failures: w.Errors, close: w.Close}
}

func (w *configWatch) stop() {
	if w.close != nil {
		w.close()
	}
	*w = configWatch{}
}

func (w *configWatch) wait(ctx context.Context, path string, previous os.FileInfo, delay time.Duration) bool {
	if fileChanged(path, previous) {
		return true
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	if w == nil {
		w = &configWatch{}
	}
	var poll <-chan time.Time
	for {
		if (w.events == nil || w.verifyPeriodically) && poll == nil {
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			poll = ticker.C
		}
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return fileChanged(path, previous)
		case _, ok := <-w.events:
			if !ok {
				w.stop()
			}
		case <-w.failures:
			w.stop()
		case <-poll:
		}
		if fileChanged(path, previous) {
			return true
		}
	}
}
