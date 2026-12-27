package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"szu-net/internal/config"
)

type options struct {
	checkConfig, checkUpdate, upgrade, uninstall, yes, purgeConfig, purgeLogs bool
	path, autostart                                                           string
	logout, clear, status, version                                            bool
	overrides                                                                 config.Overrides
}

func parse(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("szu-net", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	// 两个别名写入同一个字段，未传入时保留 nil，重复指定时以最后一次为准。
	bind := func(short, long string, dst **string) {
		set := func(s string) error { *dst = &s; return nil }
		if short != "" {
			fs.Func(short, "", set)
		}
		fs.Func(long, "", set)
	}
	bind("u", "username", &o.overrides.Username)
	bind("p", "password", &o.overrides.Password)
	bind("t", "interval", &o.overrides.Interval)
	bind("T", "timeout", &o.overrides.Timeout)
	bind("", "log-level", &o.overrides.Level)
	bind("", "log-max-days", &o.overrides.MaxDays)
	bind("", "network-urls", &o.overrides.URLs)
	bind("", "network-timeout", &o.overrides.ProbeTimeout)
	bind("", "network-attempts", &o.overrides.Attempts)
	var autostart *string
	bind("", "autostart", &autostart)
	var path *string
	bind("c", "config", &path)
	fs.BoolVar(&o.checkConfig, "check-config", false, "")
	fs.BoolVar(&o.checkUpdate, "check-update", false, "")
	fs.BoolVar(&o.upgrade, "upgrade", false, "")
	fs.BoolVar(&o.uninstall, "uninstall", false, "")
	fs.BoolVar(&o.yes, "yes", false, "")
	fs.BoolVar(&o.purgeConfig, "purge-config", false, "")
	fs.BoolVar(&o.purgeLogs, "purge-logs", false, "")
	fs.BoolVar(&o.version, "version", false, "")
	fs.BoolVar(&o.status, "s", false, "")
	fs.BoolVar(&o.status, "status", false, "")
	fs.BoolVar(&o.clear, "clear-credentials", false, "")
	fs.BoolVar(&o.logout, "l", false, "")
	fs.BoolVar(&o.logout, "logout", false, "")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() != 0 {
		return o, errors.New("不接受位置参数，请使用 -h 查看选项")
	}
	if o.checkConfig && (o.checkUpdate || o.version || o.status || o.clear || o.logout || o.upgrade || o.uninstall || autostart != nil || o.overrides != (config.Overrides{})) {
		return o, errors.New("--check-config 只能单独使用或搭配 -c")
	}
	if o.version && fs.NFlag() != 1 {
		return o, errors.New("--version 只能单独使用")
	}
	if o.checkUpdate && fs.NFlag() != 1 {
		return o, errors.New("--check-update 只能单独使用")
	}
	if o.upgrade || o.uninstall {
		if o.upgrade && o.uninstall || o.status || o.clear || autostart != nil || o.overrides != (config.Overrides{}) || o.upgrade && o.logout {
			return o, errors.New("维护操作与其他命令冲突")
		}
	} else if o.yes {
		return o, errors.New("--yes 仅用于升级或卸载")
	}
	if (o.purgeConfig || o.purgeLogs) && !o.uninstall {
		return o, errors.New("删除配置或日志仅用于卸载")
	}
	if o.status && (o.clear || o.logout || autostart != nil || o.overrides != (config.Overrides{})) {
		return o, errors.New("-s 只能单独使用或搭配 -c")
	}
	if autostart != nil {
		o.autostart = *autostart
		switch o.autostart {
		case "enable", "disable", "status":
		default:
			return o, errors.New("--autostart 需要 enable、disable 或 status")
		}
		if o.clear || o.logout || o.overrides != (config.Overrides{}) {
			return o, errors.New("--autostart 只能单独使用或搭配 -c")
		}
	}
	if o.clear && (o.logout || o.overrides != (config.Overrides{})) {
		return o, errors.New("--clear-credentials 只能与 -c 一起使用或单独使用")
	}
	if path != nil {
		if *path == "" {
			return o, errors.New("-c 需要配置文件路径")
		}
		o.path = *path
	}
	return o, nil
}

func usage(w io.Writer) {
	fmt.Fprintln(w, `用法：szu-net [选项]
  默认登录一次后退出。设置 -t 后后台检查网络，离线时登录，在线但外网持续不可达时注销重连。
  首次运行生成默认配置，首次登录成功后明文保存账号密码。
  监测、网络和日志选项均可用 default 恢复默认值。
  -u, --username 账号        保存或更新账号
  -p, --password 密码        保存或更新密码（明文）
  --clear-credentials        清除已保存的账号密码并退出
  -c, --config 文件          默认 ~/.szu_net/config.yaml
  -t, --interval 时长        后台检查间隔，最短 5m，default 停止监测
  -T, --timeout 时长         门户请求超时
  --network-urls 地址列表    一个或多个 HTTPS 地址，用逗号分隔
  --network-timeout 时长     单个网站的检测超时（默认 3s）
  --network-attempts 次数    连续失败轮数 1 到 10
  --autostart 操作           enable 开启（未设间隔时用 15m）、disable 关闭、status 查询自启动
  --log-level 等级           debug、info、warn、error
  --log-max-days 天数        日志保留天数
  -l, --logout               停止监测并注销当前登录，保留配置
  -s, --status               查看校园网、外网和监测状态
  --check-config             只读校验配置，可搭配 -c
  --check-update             查询适用的发行包
  --upgrade                  预览升级，加 --yes 确认下载、校验并原地替换
  --uninstall                预览卸载，加 --yes 确认停止监测、删除自启动和程序
                             可选 --logout、--purge-config、--purge-logs
  --version                  查看版本及构建平台
  -h, --help                 查看帮助
示例：
  szu-net -u USER_ID -p PASSWORD
  szu-net -t 5m
  szu-net -t default
  szu-net --logout -c ./config.yaml`)
}
