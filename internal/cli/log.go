package cli

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/metrics"
	"strings"
	"time"

	"szu-net/internal/config"
)

const dailyLogLimit = 2 << 20

var errLogFull = errors.New("当日日志已达到 2 MiB 上限")

// 每条记录按本地日期追加，终端输出不依赖文件是否可写。
type dailyLog struct {
	dir, day, fullDay string
	maxDays           int
	stderr            io.Writer
}

func prepareLogs(stderr io.Writer) *dailyLog {
	l := &dailyLog{stderr: stderr}
	base, err := config.UserDir()
	if err == nil {
		dir := filepath.Join(base, "logs")
		for _, path := range []string{base, dir} {
			if err = os.MkdirAll(path, 0700); err != nil {
				break
			}
			info, e := os.Lstat(path)
			if e != nil || !info.IsDir() {
				err = errors.New("日志目录不可用或为符号链接")
				break
			}
		}
		if err == nil {
			l.dir = dir
			return l
		}
	}
	fmt.Fprintln(stderr, "无法启用文件日志，仅输出到终端：", err)
	return l
}

// 即使健康检查静默，也在跨日后清理旧日志。
func (l *dailyLog) rotate(now time.Time) {
	if l.dir == "" {
		return
	}
	day := now.Format(time.DateOnly)
	if day == l.day {
		return
	}
	l.day = day
	if err := l.prune(now); err != nil {
		fmt.Fprintln(l.stderr, "清理过期日志失败：", err)
	}
}

func (l *dailyLog) Write(p []byte) (int, error) {
	if l.dir == "" {
		return len(p), nil
	}
	l.rotate(time.Now())
	day := l.day
	if day == l.fullDay {
		return len(p), nil
	}
	path := filepath.Join(l.dir, day+".log")
	if err := appendLog(path, p); err != nil {
		if errors.Is(err, errLogFull) {
			l.fullDay = day
			fmt.Fprintln(l.stderr, err)
			return len(p), nil
		}
		fmt.Fprintln(l.stderr, "日志写入失败，仅输出到终端：", err)
		l.dir = ""
	}
	return len(p), nil
}

func appendLog(path string, p []byte) error {
	info, err := os.Lstat(path)
	if err == nil && info.Mode().IsRegular() && info.Size()+int64(len(p)) > dailyLogLimit {
		return errLogFull
	}
	if err == nil && !info.Mode().IsRegular() {
		return errors.New("日志路径不是普通文件")
	}
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(p)
	return errors.Join(err, file.Close())
}

func (l *dailyLog) prune(now time.Time) error {
	// 按自然日计数，今天也占一天。仅处理合法日期命名的普通文件。
	if l.maxDays <= 0 || l.maxDays > 366*now.Year() {
		return nil
	}
	cutoff := now.AddDate(0, 0, 1-l.maxDays)
	if cutoff.Year() < 1 {
		return nil
	}
	dir, err := os.Open(l.dir)
	if err != nil {
		return err
	}
	defer dir.Close()
	oldest := cutoff.Format(time.DateOnly)
	for {
		entries, err := dir.ReadDir(64)
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		for _, e := range entries {
			date, ok := strings.CutSuffix(e.Name(), ".log")
			if !ok || !e.Type().IsRegular() || date >= oldest {
				continue
			}
			if _, err := time.Parse(time.DateOnly, date); err != nil {
				continue
			}
			if err := os.Remove(filepath.Join(l.dir, e.Name())); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
}

// 只在调试模式按小时采样，不启动额外协程或强制垃圾回收。
func logResources(log *slog.Logger) {
	values := []metrics.Sample{
		{Name: "/gc/heap/live:bytes"},
		{Name: "/gc/cycles/total:gc-cycles"},
		{Name: "/sched/goroutines:goroutines"},
		{Name: "/memory/classes/total:bytes"},
		{Name: "/memory/classes/heap/released:bytes"},
	}
	metrics.Read(values)
	log.Debug("后台资源", "heap_live_KiB", values[0].Value.Uint64()/1024, "gc_cycles", values[1].Value.Uint64(), "goroutines", values[2].Value.Uint64(), "go_memory_KiB", (values[3].Value.Uint64()-values[4].Value.Uint64())/1024)
}
