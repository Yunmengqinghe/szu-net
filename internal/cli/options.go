package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"szu-net/internal/config"
)

type options struct {
	path      string
	logout    bool
	overrides config.Overrides
}

func parse(args []string) (options, error) {
	var o options
	fs := flag.NewFlagSet("szu-net", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	// 两个别名写入同一个字段，未传入时保留 nil，重复指定时以最后一次为准。
	bind := func(short, long string, dst **string) {
		set := func(s string) error { *dst = &s; return nil }
		fs.Func(short, "", set)
		fs.Func(long, "", set)
	}
	bind("u", "username", &o.overrides.Username)
	bind("p", "password", &o.overrides.Password)
	bind("t", "interval", &o.overrides.Interval)
	bind("T", "timeout", &o.overrides.Timeout)
	bind("r", "retry-timeout", &o.overrides.RetryTimeout)
	var path *string
	bind("c", "config", &path)
	fs.BoolVar(&o.logout, "l", false, "")
	fs.BoolVar(&o.logout, "logout", false, "")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if fs.NArg() != 0 {
		return o, errors.New("不接受位置参数，请使用 -h 查看选项")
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
  默认直接登录一次。设置间隔后定时查询，仅确认离线时登录。
  默认配置不存在且未指定 -c 时，首次登录成功后自动明文保存账号密码。
  -u, --username 账号        临时指定账号
  -p, --password 密码        临时指定密码，建议使用私有配置文件
  -c, --config 文件          默认 ~/.szu_net/config.yaml
  -t, --interval 时长        定时检查间隔，例如 30m，0m 表示本次直接登录一次
  -T, --timeout 时长         每次请求超时，默认 10s
  -r, --retry-timeout 时长   每轮最大重试时长，默认 0，禁用重试
  -l, --logout               注销当前登录，先停止定时检查
  -h, --help                 查看帮助
示例：
  szu-net -u USER_ID -p PASSWORD
  szu-net --interval=5m -T 10s -r 5m
  szu-net --logout -c ./config.yaml`)
}
