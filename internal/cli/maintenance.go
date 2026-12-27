package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"szu-net/internal/autostart"
	"szu-net/internal/config"
	"szu-net/internal/platform"
	"szu-net/internal/update"
)

type installation struct {
	base, exe, path string
	service         autostart.State
	background      bool
}

func maintain(ctx context.Context, o options, newClient func(time.Duration) Client, out, diag io.Writer) (resultErr error) {
	// 预览不写盘。清理日志时不创建目录，也不在清理后重新生成日志。
	log := slog.New(slog.DiscardHandler)
	if o.checkUpdate || o.yes && !o.purgeLogs {
		files := commandLogs(o.path, diag)
		files.maxDays = 0 // 维护时保留全部历史日志。
		category := "升级"
		if o.uninstall {
			category = "卸载"
		}
		log = files.logger(category)
		defer func() {
			if resultErr != nil {
				// 下载重定向后的 URL 可能带签名。
				var request *url.Error
				if errors.As(resultErr, &request) {
					log.Error("请求发行资源失败", "原因", request.Err)
				} else {
					log.Error("操作失败", "原因", resultErr)
				}
			}
		}()
	}
	var release update.Release
	client := update.Client()
	if !o.uninstall {
		system := runtime.GOOS
		if platform.IsOpenWrt() {
			system = "openwrt"
		} else if system == "darwin" {
			system = "macos"
		}
		var err error
		log.Info("检查更新", "当前版本", version)
		release, err = update.Check(ctx, client, system+"-"+runtime.GOARCH, version)
		if err != nil {
			return err
		}
		log.Info("已获取最新稳定版", "版本", release.Version)
		fmt.Fprintln(out, "当前版本："+version)
		fmt.Fprintln(out, "最新稳定版："+release.Version)
		fmt.Fprintln(out, "发行包："+release.Asset)
		if version == "dev" {
			if o.upgrade {
				return errors.New("开发构建无法自动比较版本，请手动安装发行版")
			}
			return nil
		}
		if !release.Newer {
			log.Info("无需升级")
			fmt.Fprintln(out, "无需升级")
			return nil
		}
		if o.checkUpdate {
			return nil
		}
	}
	base, err := config.UserDir()
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	path := o.path
	if path == "" {
		path = filepath.Join(base, "config.yaml")
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	inst := installation{base: base, exe: exe, path: path}
	fmt.Fprintf(out, "程序：%s\n配置：%s\n", exe, path)
	if err = inst.inspect(ctx, o.purgeLogs); err != nil {
		return err
	}
	state := "未运行"
	if inst.service.Running {
		state = "系统服务运行中"
	} else if inst.background {
		state = "普通后台运行中"
	}
	fmt.Fprintln(out, "监测："+state)
	auto := "未启用"
	if inst.service.Enabled {
		auto = "已启用"
	}
	fmt.Fprintln(out, "自启动："+auto)
	if o.uninstall {
		fmt.Fprintln(out, "卸载将停止监测、移除匹配的自启动项和程序")
		if o.logout {
			fmt.Fprintln(out, "退出当前登录")
		} else {
			fmt.Fprintln(out, "保留当前连接")
		}
		if o.purgeConfig {
			fmt.Fprintln(out, "删除所选配置")
		} else {
			fmt.Fprintln(out, "保留所选配置")
		}
		if o.purgeLogs {
			fmt.Fprintln(out, "删除共享日期日志", filepath.Join(base, "logs"))
		} else {
			fmt.Fprintln(out, "保留日志")
		}
	} else {
		fmt.Fprintln(out, "升级将检查配置并按需迁移，保留有效设置、日志和自启动设置")
	}
	if !o.yes {
		fmt.Fprintln(out, "仅预览。核对路径后加 --yes 执行")
		return nil
	}
	if err = os.MkdirAll(base, 0700); err != nil {
		return err
	}
	if info, e := os.Lstat(base); e != nil || !info.IsDir() {
		return errors.New("用户配置目录无效")
	}
	guard, err := acquire(filepath.Join(base, "maintenance.lock"))
	if err != nil {
		return err
	}
	if guard == nil {
		return errors.New("其他维护操作正在运行")
	}
	defer guard.Close()
	original, err := os.Lstat(exe)
	if err != nil || !original.Mode().IsRegular() {
		return errors.New("程序路径无效")
	}
	dir, err := os.MkdirTemp(filepath.Dir(exe), ".szu-net-")
	if err != nil {
		return err
	}
	defer os.Remove(dir)
	stage := filepath.Join(dir, filepath.Base(exe))
	if o.upgrade {
		defer os.Remove(stage)
		log.Info("正在下载更新", "版本", release.Version)
		if err = release.Download(ctx, client, stage); err != nil {
			return err
		}
		log.Info("发行包校验通过")
		if err = os.Chmod(stage, original.Mode().Perm()&0755); err != nil {
			return err
		}
		if err = verifyVersion(ctx, stage, release.Version); err != nil {
			return err
		}
	}
	// 下载可能耗时，实际停机前再次核对。
	current, err := os.Lstat(exe)
	if err != nil || !os.SameFile(original, current) {
		return errors.New("程序已变化，请重新执行")
	}
	before := inst
	if err = inst.inspect(ctx, o.purgeLogs); err != nil {
		return err
	}
	if before != inst {
		return errors.New("运行状态已变化，请重新执行")
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if o.uninstall {
		log.Info("开始卸载", "退出账号", o.logout, "删除配置", o.purgeConfig)
		if err := inst.uninstall(ctx, o, newClient, stage, out, diag); err != nil {
			return err
		}
		log.Info("卸载完成")
		return nil
	}
	log.Info("新版程序验证通过，开始预检配置")
	if err := inst.upgrade(ctx, stage, release.Version, out, diag); err != nil {
		return err
	}
	log.Info("升级完成", "版本", release.Version)
	return nil
}

func (i *installation) inspect(ctx context.Context, purgeLogs bool) error {
	state, err := autostart.Inspect(ctx, i.path)
	if err != nil {
		return err
	}
	path := canonicalPath(i.path)
	active, err := checkMonitors(i.base, i.exe, path, purgeLogs)
	if err != nil {
		return err
	}
	if busy(path) && !active && !state.Running {
		return errors.New("配置正被使用，无法确认监测归属")
	}
	i.service = state
	i.background = active && !state.Running
	return nil
}

func verifyVersion(ctx context.Context, path, want string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	data, err := exec.CommandContext(ctx, path, "--version").Output()
	if err != nil {
		return fmt.Errorf("新版程序无法启动: %w", err)
	}
	if strings.TrimSpace(string(data)) != "szu-net "+want+" "+runtime.GOOS+"/"+runtime.GOARCH {
		return errors.New("新版程序的版本或平台不匹配")
	}
	return nil
}

func (i installation) stop(ctx context.Context, out io.Writer) (*os.File, error) {
	if i.service.Running {
		if err := autostart.Manage(ctx, "stop", i.path, out); err != nil {
			return nil, err
		}
	}
	path := canonicalPath(i.path)
	lock, err := acquire(path + ".lock")
	if !i.background && !i.service.Running && err == nil && lock == nil {
		return nil, errors.New("维护期间出现新任务")
	}
	if err != nil || lock != nil {
		return lock, err
	}
	return stopAndLock(ctx, path)
}

func (i installation) resume(ctx context.Context, want string, out, diag io.Writer) error {
	if i.service.Running {
		if err := autostart.Manage(ctx, "start", i.path, out); err != nil {
			return err
		}
	} else if i.background {
		if detachExecutable(ctx, i.exe, []string{"-c", i.path}, out, diag) != 0 {
			return errors.New("后台监测启动失败")
		}
	} else {
		return nil
	}

	// 首轮可能经过多次门户请求。仅持有配置锁不能证明新版已经开始监测。
	check, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	for {
		state, active := activeState(i.path)
		if active && state.Executable == i.exe && state.Version == want && state.Service == i.service.Running && !state.Next.IsZero() {
			if !i.service.Running {
				return nil
			}
			service, err := autostart.Inspect(check, i.path)
			if err == nil && service.Running {
				return nil
			}
		}
		if !wait(check, 250*time.Millisecond) {
			return errors.New("未确认目标版本已恢复监测")
		}
	}
}

func (i installation) upgrade(ctx context.Context, stage, want string, out, diag io.Writer) error {
	original, err := os.Lstat(i.exe)
	if err != nil {
		return err
	}
	plan, err := i.prepareConfig(ctx, stage)
	if err != nil {
		return err
	}
	// 新版检查可能耗时，不能用检查前的任务状态决定要停止哪些进程。
	current := i
	if err = current.inspect(ctx, false); err == nil {
		now, e := os.Lstat(i.exe)
		if e != nil || !os.SameFile(original, now) || current != i {
			err = errors.New("配置预检期间程序或运行状态已变化，请重新执行")
		}
	}
	if err != nil {
		plan.cleanup(diag)
		return err
	}
	return i.commitUpgrade(ctx, stage, want, out, diag, plan, i.stop, i.resume)
}

type stopTask func(context.Context, io.Writer) (*os.File, error)
type resumeTask func(context.Context, string, io.Writer, io.Writer) error

func (i installation) commitUpgrade(ctx context.Context, stage, want string, out, diag io.Writer, p *configPlan, stop stopTask, resume resumeTask) error {
	keepBackup := false
	defer func() {
		if !keepBackup {
			p.cleanup(diag)
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	lock, err := stop(ctx, out)
	if err != nil {
		return err
	}
	unlock := func() {
		if lock != nil {
			lock.Close()
			lock = nil
		}
	}
	defer unlock()
	var stopErr error
	if err = p.unchanged(i.path); err == nil {
		err = update.Replace(i.exe, stage, func() error {
			if e := verifyVersion(ctx, i.exe, want); e != nil {
				return e
			}
			if e := p.apply(ctx, i); e != nil {
				return e
			}
			unlock()
			e := resume(ctx, want, out, diag)
			if e != nil {
				// 首轮启动超时也可能已有新版进程持锁。先停止它，再恢复旧文件。
				recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
				defer cancel()
				lock, stopErr = stop(recovery, diag)
			}
			return e
		})
	}
	if err == nil {
		cleanupImage(stage+".old", diag)
		fmt.Fprintln(out, "已升级到", want)
		return nil
	}
	var restoreErr error
	if p.installed && stopErr == nil {
		restoreErr = p.restore(i.path)
	}
	unlock()
	if !errors.Is(err, update.ErrRestore) && stopErr == nil && restoreErr == nil {
		recovery, cancel := context.WithTimeout(context.WithoutCancel(ctx), 45*time.Second)
		defer cancel()
		restoreErr = resume(recovery, version, out, diag)
	}
	if errors.Is(err, update.ErrRestore) || stopErr != nil || restoreErr != nil {
		keepBackup = true
		paths := "程序路径 " + i.exe
		// Replace 成功回退后已将备份移回程序路径。若任务仍未恢复，额外保留旧映像。
		if !errors.Is(err, update.ErrRestore) {
			if linkErr := os.Link(i.exe, stage+".old"); linkErr == nil {
				paths += "，原程序备份 " + stage + ".old"
			} else {
				paths += "，原程序已就位，无法另存备份 " + linkErr.Error()
			}
		}
		if p.backup != "" {
			paths += "，原配置备份 " + p.backup
		}
		return errors.Join(err, stopErr, restoreErr, fmt.Errorf("升级回滚未完成，请手动恢复，%s", paths))
	}
	return fmt.Errorf("升级失败: %w", err)
}

func (i installation) uninstall(ctx context.Context, o options, newClient func(time.Duration) Client, stage string, out, diag io.Writer) error {
	info, err := os.Lstat(i.path)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if o.purgeConfig && info != nil {
		if !info.Mode().IsRegular() {
			return errors.New("拒绝删除非普通配置文件")
		}
		if _, err = config.LoadStatus(i.path); err != nil {
			return err
		}
	}
	var cfg config.Config
	if o.logout {
		cfg, err = config.Load(i.path, config.Overrides{})
		if err != nil {
			return err
		}
	}
	lock, err := i.stop(ctx, out)
	if err != nil {
		return err
	}
	if lock != nil {
		defer lock.Close()
	}
	if o.logout {
		result, err := newClient(cfg.Timeout).Logout(ctx, cfg.Username)
		if err != nil {
			return fmt.Errorf("退出登录失败，保留配置: %w", err)
		}
		fmt.Fprintln(out, result)
	}
	if i.service.Installed {
		if err = autostart.Manage(ctx, "disable", i.path, out); err != nil {
			return err
		}
		fmt.Fprintln(out, "已移除自启动")
	}
	if o.purgeLogs {
		if err = removeLogs(i.base, i.path); err != nil {
			return err
		}
		fmt.Fprintln(out, "已清理日期日志")
	}
	if o.purgeConfig && info != nil {
		if now, e := os.Lstat(i.path); e != nil || !os.SameFile(info, now) {
			return errors.New("配置已变化，保留文件")
		}
		if err = os.Remove(i.path); err != nil {
			return err
		}
		fmt.Fprintln(out, "已删除配置", i.path)
	}
	if err = os.Rename(i.exe, stage); err != nil {
		return fmt.Errorf("程序未移除: %w", err)
	}
	cleanupImage(stage, diag)
	fmt.Fprintln(out, "已卸载", i.exe)
	return nil
}

func cleanupImage(path string, diag io.Writer) {
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		fmt.Fprintln(diag, "旧程序仍被占用，退出后请手动删除", path, err)
	}
}
