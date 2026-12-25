package cli

import (
	"encoding/binary"
	"errors"
	"os"
	"time"
)

// 在同一配置的独占锁内保留四个时间戳，避免重启或连续调用单次命令绕过限频。
const windowHeader = "szu-net-v1\n"
const windowSize = len(windowHeader) + 4*8

func (m *monitor) loadWindow(f *os.File) error {
	m.window = f
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		return nil
	}
	var buf [windowSize]byte
	if _, err = f.ReadAt(buf[:], 0); err != nil || info.Size() != int64(windowSize) || string(buf[:len(windowHeader)]) != windowHeader {
		return errors.New("无法识别限频锁文件，请检查 " + f.Name())
	}
	now := time.Now()
	for i := range m.starts {
		n := int64(binary.LittleEndian.Uint64(buf[len(windowHeader)+8*i:]))
		if n > 0 {
			m.starts[i] = time.Unix(0, min(n, now.UnixNano()))
		}
	}
	return nil
}

func (m *monitor) saveWindow() error {
	var buf [windowSize]byte
	copy(buf[:], windowHeader)
	for i, t := range m.starts {
		if !t.IsZero() {
			binary.LittleEndian.PutUint64(buf[len(windowHeader)+8*i:], uint64(t.UnixNano()))
		}
	}
	_, err := m.window.WriteAt(buf[:], 0)
	return err
}
