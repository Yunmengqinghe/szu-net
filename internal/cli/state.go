package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"szu-net/internal/config"
)

// 只发布已脱敏的运行信息。临时目录在 OpenWrt 上通常位于内存中。
type monitorState struct {
	Suspended                         bool
	Service                           bool
	Version, Executable, Phase, Issue string
	Next, Success                     time.Time
	Interval, Delay                   time.Duration
	Failures                          int
}

type stateWriter struct {
	dir  string
	lock *os.File
}

func newStateWriter() (*stateWriter, error) {
	dir, err := os.MkdirTemp("", "szu-net-")
	if err != nil {
		return nil, err
	}
	lock, err := acquire(filepath.Join(dir, "live.lock"))
	if err != nil || lock == nil {
		os.Remove(dir)
		return nil, errors.New("无法锁定监测状态")
	}
	return &stateWriter{dir, lock}, nil
}

func (w *stateWriter) close() {
	w.lock.Close()
	os.Remove(filepath.Join(w.dir, "live.lock"))
	os.Remove(filepath.Join(w.dir, "state.json"))
	os.Remove(w.dir)
}

func (m *session) publish(next time.Time) {
	if m.state == nil {
		return
	}
	phase := "正常等待"
	issue := m.lastIssue
	switch {
	case m.paused:
		phase = "配置不完整，暂停认证"
	case m.rejected != "":
		phase, issue = "认证被拒，等待更新凭据", m.rejected
	case m.delay > 0:
		phase = "故障退避"
	case m.failures > 0:
		phase = "等待下一检测周期"
	}
	s := monitorState{Suspended: m.suspended(), Version: version, Phase: phase, Issue: issue, Next: next, Success: m.lastSuccess,
		Interval: m.cfg.Interval, Delay: m.delay, Failures: m.failures}
	if err := m.state.write(s); err != nil && !m.stateFailed {
		m.settings.Warn("无法更新监测状态", "原因", err)
		m.stateFailed = true
	}
}

func (w *stateWriter) write(s monitorState) error {
	f, err := os.CreateTemp(w.dir, "state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = errors.Join(json.NewEncoder(f).Encode(s), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(w.dir, "state.json"))
}

// 独立的存活锁避免把短暂使用配置的单次登录或残留快照当成监测进程。
func activeState(path string) (monitorState, bool) {
	base, err := config.UserDir()
	if err != nil {
		return monitorState{}, false
	}
	path, err = filepath.Abs(canonicalPath(path))
	if err != nil || !busy(path) {
		return monitorState{}, false
	}
	dir := filepath.Join(base, "monitors")
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		var r registration
		if err != nil || json.Unmarshal(data, &r) != nil || r.Config != path || !r.live() {
			continue
		}
		s := monitorState{Phase: "正在检查"}
		if r.Runtime != "" {
			data, err = os.ReadFile(filepath.Join(r.Runtime, "state.json"))
			if err == nil {
				_ = json.Unmarshal(data, &s)
			}
		}
		s.Executable = r.Executable
		s.Service = r.Service
		return s, true
	}
	return monitorState{}, false
}
