package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"szu-net/internal/config"
)

// 每条记录按本地日期追加，终端输出不依赖文件是否可写。
type dailyLog struct {
	dir, day string
	maxDays  int
	stderr   io.Writer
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

func (l *dailyLog) Write(p []byte) (int, error) {
	if l.dir == "" {
		return len(p), nil
	}
	now := time.Now()
	day := now.Format(time.DateOnly)
	if l.day != day {
		l.day = day
		if err := l.prune(now); err != nil {
			fmt.Fprintln(l.stderr, "清理过期日志失败：", err)
		}
	}
	path := filepath.Join(l.dir, day+".log")
	if err := appendLog(path, p); err != nil {
		fmt.Fprintln(l.stderr, "日志写入失败，仅输出到终端：", err)
		l.dir = ""
	}
	return len(p), nil
}

func appendLog(path string, p []byte) error {
	info, err := os.Lstat(path)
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
	entries, err := os.ReadDir(l.dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		date, ok := strings.CutSuffix(e.Name(), ".log")
		if !ok || !e.Type().IsRegular() || date >= cutoff.Format(time.DateOnly) {
			continue
		}
		if _, err := time.Parse(time.DateOnly, date); err != nil {
			continue
		}
		if err := os.Remove(filepath.Join(l.dir, e.Name())); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	return nil
}
