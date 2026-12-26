package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/metrics"
	"strings"
	"sync"
	"time"

	"szu-net/internal/config"
)

const dailyLogLimit = 2 << 20

var errLogFull = errors.New("当日日志已达到 2 MiB 上限")

var logZone = time.FixedZone("UTC+8", 8*60*60)

// 格式化和选文件共用记录时间，避免午夜前生成的记录落到次日。
type recordHandler struct {
	slog.Handler
	files    *dailyLog
	buf      *bytes.Buffer
	category string
	hasAttrs bool
}

func (h recordHandler) Handle(ctx context.Context, r slog.Record) error {
	h.files.mu.Lock()
	defer h.files.mu.Unlock()
	r.Time = r.Time.In(logZone)
	h.buf.Reset()
	fmt.Fprintf(h.buf, "%s [%s] [%s] %s", r.Time.Format(time.DateTime), r.Level, h.category, singleLine.Replace(r.Message))
	if h.hasAttrs || r.NumAttrs() > 0 {
		h.buf.WriteByte(' ')
	}
	if err := h.Handler.Handle(ctx, r); err != nil {
		return err
	}
	_, err := h.files.writeAt(r.Time, h.buf.Bytes())
	return err
}

func (h recordHandler) WithAttrs(a []slog.Attr) slog.Handler {
	h.hasAttrs = h.hasAttrs || len(a) > 0
	h.Handler = h.Handler.WithAttrs(a)
	return h
}

func (h recordHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

var singleLine = strings.NewReplacer("\n", "\\n", "\r", "\\r", "\x1b", "\\x1b")

func (l *dailyLog) logger(category string) *slog.Logger {
	buf := new(bytes.Buffer)
	// 标准处理器负责附加字段的转义和换行，时间、等级和正文已在上面写入。
	attrs := slog.NewTextHandler(buf, &slog.HandlerOptions{Level: &l.level, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
		switch a.Key {
		case slog.TimeKey, slog.LevelKey, slog.MessageKey:
			return slog.Attr{}
		}
		return a
	}})
	return slog.New(recordHandler{Handler: attrs, files: l, buf: buf, category: category})
}

func (l *dailyLog) configure(c config.Config) {
	var level slog.Level
	_ = level.UnmarshalText([]byte(c.Level)) // 已由配置模块校验。
	l.level.Set(level)
	if l.maxDays != c.MaxDays {
		l.maxDays = c.MaxDays
		l.day = ""
	}
}

type dailyLog struct {
	mu                sync.Mutex
	level             slog.LevelVar
	dir, day, fullDay string
	maxDays           int
	stderr            io.Writer
}

// 管理命令也遵循日志等级。读取失败不能阻止修复配置或卸载。
func commandLogs(path string, stderr io.Writer) *dailyLog {
	files := prepareLogs(stderr)
	if c, err := config.LoadStatus(path); err == nil {
		files.configure(c)
	}
	return files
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
	now = now.In(logZone)
	day := now.Format(time.DateOnly)
	if day == l.day {
		return
	}
	l.day = day
	if err := l.prune(now); err != nil {
		fmt.Fprintln(l.stderr, "清理过期日志失败：", err)
	}
}

func (l *dailyLog) Write(p []byte) (int, error) { return l.writeAt(time.Now(), p) }
func (l *dailyLog) writeAt(now time.Time, p []byte) (int, error) {
	if l.dir == "" {
		return len(p), nil
	}
	l.rotate(now)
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

// 仅删除日志模块可生成的日期文件。
func removeLogs(base, configPath string) error {
	dir := filepath.Join(base, "logs")
	for _, path := range []string{base, dir} {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return errors.New("日志路径不是目录")
		}
	}
	protected, _ := os.Stat(configPath)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		date, ok := strings.CutSuffix(e.Name(), ".log")
		if _, err := time.Parse(time.DateOnly, date); !ok || err != nil || !e.Type().IsRegular() {
			continue
		}
		if protected != nil {
			info, err := e.Info()
			if err != nil {
				return err
			}
			if os.SameFile(protected, info) {
				continue
			}
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
			return err
		}
	}
	return nil
}
