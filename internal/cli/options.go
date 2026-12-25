package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"szu-net/internal/config"
)

type options struct {
	path, autostart string
	logout, clear   bool
	overrides       config.Overrides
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
	bind("r", "retry-timeout", &o.overrides.RetryTimeout)
	bind("", "log-level", &o.overrides.Level)
	bind("", "log-max-days", &o.overrides.MaxDays)
	bind("", "network-urls", &o.overrides.URLs)
	bind("", "network-timeout", &o.overrides.ProbeTimeout)
	bind("", "network-attempts", &o.overrides.Attempts)
	var autostart *string
	bind("", "autostart", &autostart)
	var path *string
	bind("c", "config", &path)
	fs.BoolVar(&o.clear, "clear-credentials", false, "")
	fs.BoolVar(&o.logout, "l", false, "")
	fs.BoolVar(&o.logout, "logout", false, "")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() != 0 {
		return o, errors.New("不接受位置参数，请使用 -h 查看选项")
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
  默认每 10 分钟检查网络，离线时登录，在线但外网持续不可达时注销重连。
  默认配置不存在且未指定 -c 时，首次登录成功后自动明文保存账号密码。
  -u, --username 账号        保存或更新账号
  -p, --password 密码        保存或更新密码（明文）
  --clear-credentials        清除已保存的账号密码并退出
  -c, --config 文件          默认 ~/.szu_net/config.yaml
  -t, --interval 时长        检查间隔，默认 10m，最短 30s，0 保存为单次登录
  -T, --timeout 时长         保存请求超时，0 恢复默认 10s
  -r, --retry-timeout 时长   最大退避间隔，正值至少 1s，0 自动计算，上限为检查间隔的 90%
  --network-urls 地址列表    一个或多个 HTTPS 地址，用逗号分隔，default 恢复默认
  --network-timeout 时长     每轮外网检测总超时，0 恢复 5s
  --network-attempts 次数    连续失败轮数 1 到 10，0 恢复 1 轮
  --autostart 操作           enable 开启、disable 关闭、status 查询自启动
  --log-level 等级           debug、info、warn、error，default 恢复 info
  --log-max-days 天数        日志保留天数，0 恢复默认（OpenWrt 3 天，其他 7 天）
  -l, --logout               注销当前登录，不写配置，先停止定时检查
  -h, --help                 查看帮助
示例：
  szu-net -u USER_ID -p PASSWORD
  szu-net --interval=5m -T 10s -r 5m
  szu-net --logout -c ./config.yaml`)
}
