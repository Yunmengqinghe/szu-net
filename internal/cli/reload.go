package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"szu-net/internal/config"
)

// 保留原检查起点。保存、修复配置或只改注释都不会跳过网络退避。
func (m *session) awaitNext(ctx context.Context, end time.Time, next time.Duration) bool {
	for ctx.Err() == nil && m.watcher.wait(ctx, m.changedOnDisk, time.Until(end.Add(next))) {
		if stopping(m.lockPath) {
			return false
		}
		updated, err := stableConfig(ctx, m.cfg.Path, m.lockPath, &m.observed)
		if ctx.Err() != nil {
			break
		}
		if stopping(m.lockPath) {
			return false
		}
		if errors.Is(err, config.ErrMissingCredentials) {
			m.settings.Info("凭据已清空，停止监测")
			return false
		}
		if err == nil && updated.Interval == 0 {
			m.settings.Info("检查间隔已设为 0，停止监测")
			return false
		}
		// 即使校验失败也要记住已观察的文件，防止同一个错误立即唤醒下一轮。
		wasPaused := m.paused
		if err != nil {
			m.paused = m.paused || errors.Is(err, config.ErrIncomplete) || errors.Is(err, os.ErrNotExist)
			if m.paused {
				m.publish(end.Add(next))
				m.settings.Error("配置加载失败，暂停自动登录和退出账号", "原因", err)
			} else {
				m.settings.Error("配置加载失败，保留原设置", "原因", err)
			}
			continue
		}
		m.paused = false
		if m.rejected != "" && (updated.Username != m.cfg.Username || updated.Password != m.cfg.Password) {
			m.rejected = ""
			m.resetFailures()
			next = 0
			m.settings.Info("凭据已更新，重新检查门户状态")
		}
		if wasPaused && !m.suspended() {
			m.settings.Info("配置已修复，恢复自动认证")
		}
		changed := changedFields(m.cfg, updated)
		if changed == "" {
			if wasPaused {
				m.publish(end.Add(next))
			}
			continue
		}
		if m.cfg.Timeout != updated.Timeout {
			m.client = m.newClient(updated.Timeout)
		}
		if next > 0 && m.delay == 0 && updated.Interval != m.cfg.Interval {
			next = updated.Interval
			if !m.cycleStart.IsZero() {
				next = max(0, m.cycleStart.Add(updated.Interval).Sub(end))
			}
		}
		m.files.configure(updated)
		m.cfg = updated
		m.publish(end.Add(next))
		m.settings.Info("新配置已生效，" + changed)
	}
	return true
}

func stableConfig(ctx context.Context, path, lockPath string, info *os.FileInfo) (config.Config, error) {
	// 原地写入常产生多次事件。文件缺失、未写完或疑似停止时再确认。
	for {
		before, _ := os.Stat(path)
		if !wait(ctx, 100*time.Millisecond) || stopping(lockPath) {
			return config.Config{}, ctx.Err()
		}
		if fileChanged(path, before) {
			continue
		}
		cfg, err := config.Reload(path)
		if err != nil || cfg.Interval == 0 {
			for range 3 {
				if !wait(ctx, 200*time.Millisecond) || stopping(lockPath) {
					return config.Config{}, ctx.Err()
				}
				if fileChanged(path, before) {
					break
				}
				cfg, err = config.Reload(path)
				if err == nil && cfg.Interval > 0 {
					break
				}
			}
		}
		if fileChanged(path, before) {
			continue
		}
		*info = before
		return cfg, err
	}
}

func durationText(d time.Duration) string {
	switch {
	case d == 0:
		return "关闭"
	case d%time.Minute == 0:
		return fmt.Sprintf("%d 分钟", d/time.Minute)
	case d%time.Second == 0:
		return fmt.Sprintf("%d 秒", d/time.Second)
	default:
		return d.String()
	}
}

// 仅对已校验的非敏感字段展示差异。检测地址的路径和查询参数也可能包含令牌。
func changedFields(a, b config.Config) string {
	var changes []string
	if a.Username != b.Username {
		changes = append(changes, "账号已变更")
	}
	if a.Password != b.Password {
		changes = append(changes, "密码已变更")
	}
	if !slices.Equal(a.URLs, b.URLs) {
		changes = append(changes, "检测地址已变更")
	}
	add := func(key string, before, after string) {
		if before != after {
			changes = append(changes, fmt.Sprintf("%s由 %s调整为 %s", key, before, after))
		}
	}
	add("检查间隔", durationText(a.Interval), durationText(b.Interval))
	add("门户超时", durationText(a.Timeout), durationText(b.Timeout))
	add("外网检测超时", durationText(a.ProbeTimeout), durationText(b.ProbeTimeout))
	add("检测轮数", fmt.Sprintf("%d 次", a.Attempts), fmt.Sprintf("%d 次", b.Attempts))
	add("日志级别", a.Level, b.Level)
	add("日志保留天数", fmt.Sprintf("%d 天", a.MaxDays), fmt.Sprintf("%d 天", b.MaxDays))
	return strings.Join(changes, "，")
}

func savedMessage(before, after config.Config, previousErr error) string {
	if previousErr == nil {
		if changes := changedFields(before, after); changes != "" {
			return "已保存配置，" + changes
		}
	}
	return "已保存配置"
}
