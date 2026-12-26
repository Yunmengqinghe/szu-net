package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"szu-net/internal/config"
)

// 升级器只识别检查结果，配置格式和转换规则由下载的新版决定。
const (
	checkOK        = "配置检查通过"
	checkMigration = "配置检查通过，需要迁移"
)

func migrateCopy(path string, diag io.Writer) int {
	data, err := config.Check(path)
	if err == nil && data != nil {
		err = config.Install(path, data)
	}
	if err != nil {
		fmt.Fprintln(diag, err)
		return 2
	}
	return 0
}

func checkNewConfig(ctx context.Context, exe, path string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, exe, "--check-config", "-c", path).Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 2 && len(exit.Stderr) > 0 {
			return false, fmt.Errorf("新版配置检查失败: %s", bytes.TrimSpace(exit.Stderr))
		}
		return false, fmt.Errorf("新版配置检查失败: %w", err)
	}
	switch strings.TrimSpace(string(data)) {
	case checkOK:
		return false, nil
	case checkMigration:
		return true, nil
	default:
		return false, errors.New("无法识别新版配置检查结果")
	}
}

type configPlan struct {
	target             string
	info               os.FileInfo
	original, migrated []byte
	dir, backup        string
	installed          bool
}

func (p *configPlan) unchanged(path string) error {
	if canonicalPath(path) == p.target {
		if p.info == nil {
			if _, err := os.Lstat(path); os.IsNotExist(err) {
				return nil
			}
		} else if !fileChanged(path, p.info) {
			if now, err := os.ReadFile(path); err == nil && bytes.Equal(now, p.original) {
				return nil
			}
		}
	}
	return errors.New("预检后配置已变化，保留用户编辑，请重新升级")
}

func (i installation) prepareConfig(ctx context.Context, stage string) (*configPlan, error) {
	p := &configPlan{target: canonicalPath(i.path)}
	info, err := os.Stat(i.path)
	if os.IsNotExist(err) && !i.background && !i.service.Running {
		if _, e := os.Lstat(i.path); os.IsNotExist(e) {
			return p, nil
		}
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("配置不是普通文件")
	}
	p.info = info
	p.original, err = os.ReadFile(i.path)
	if err != nil {
		return nil, err
	}
	needed, err := checkNewConfig(ctx, stage, i.path)
	if err != nil {
		return nil, err
	}
	if i.service.Running || i.background {
		cfg, err := config.Load(i.path, config.Overrides{})
		if err != nil || cfg.Interval == 0 {
			return nil, errors.New("当前配置无法恢复监测，请先修正配置")
		}
	}
	if needed {
		p.dir, err = os.MkdirTemp(filepath.Dir(p.target), ".szu-net-config-*")
		if err != nil {
			return nil, err
		}
		defer func() {
			if err != nil {
				os.RemoveAll(p.dir)
			}
		}()
		p.backup = filepath.Join(p.dir, "original.yaml")
		copyPath := filepath.Join(p.dir, "new.yaml")
		if err = os.WriteFile(copyPath, p.original, 0600); err != nil {
			return nil, err
		}
		migrateCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if err = exec.CommandContext(migrateCtx, stage, "--internal-migrate", copyPath).Run(); err != nil {
			return nil, fmt.Errorf("新版配置迁移失败: %w", err)
		}
		if needed, err = checkNewConfig(ctx, stage, copyPath); err != nil {
			return nil, err
		}
		if needed {
			err = errors.New("新版配置未完成迁移")
			return nil, err
		}
		p.migrated, err = os.ReadFile(copyPath)
		if err != nil {
			return nil, err
		}
		if err = os.WriteFile(p.backup, p.original, 0600); err != nil {
			return nil, err
		}
	}
	if err = p.unchanged(i.path); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *configPlan) apply(ctx context.Context, i installation) error {
	if err := p.unchanged(i.path); err != nil {
		return err
	}
	if p.info == nil {
		return nil
	}
	if p.migrated != nil {
		if err := config.Install(p.target, p.migrated); err != nil {
			return err
		}
		p.installed = true
	}
	needed, err := checkNewConfig(ctx, i.exe, i.path)
	if err != nil {
		return err
	}
	if needed {
		return errors.New("替换后配置版本不匹配")
	}
	return nil
}

func (p *configPlan) cleanup(diag io.Writer) {
	if p.dir != "" {
		if err := os.RemoveAll(p.dir); err != nil {
			fmt.Fprintln(diag, "请手动清理配置备份", p.dir, err)
		}
	}
}

func (p *configPlan) restore(path string) error {
	data, err := os.ReadFile(p.target)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if canonicalPath(path) != p.target || err == nil && !bytes.Equal(data, p.migrated) {
		return errors.New("新版启动期间配置被修改，保留用户编辑")
	}
	return config.Install(p.target, p.original)
}
