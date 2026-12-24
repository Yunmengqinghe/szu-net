package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type Client interface {
	Logout(context.Context, string) (srun.Result, error)
	Login(context.Context, string, string, string) (srun.Result, error)
	Status(context.Context) (srun.Session, error)
}

func Run(ctx context.Context, args []string, newClient func(time.Duration) Client, stdout, stderr io.Writer) int {
	o, err := parse(args)
	if errors.Is(err, flag.ErrHelp) {
		usage(stdout)
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, err)
		usage(stderr)
		return 2
	}
	files := prepareLogs(stderr)
	cfg, err := config.Load(o.path, o.overrides)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if o.logout {
		cfg.Interval = 0
		cfg.RetryTimeout = 0
	}
	var level slog.Level
	if err := level.UnmarshalText([]byte(cfg.Level)); err != nil {
		fmt.Fprintln(stderr, "无效的 log.level")
		return 2
	}
	files.maxDays = cfg.MaxDays
	results := slog.New(slog.NewTextHandler(files, nil))
	log := slog.New(slog.NewTextHandler(io.MultiWriter(stderr, files), &slog.HandlerOptions{Level: level}))
	log.Debug("请求设置", "timeout", cfg.Timeout, "retry_timeout", cfg.RetryTimeout)
	log.Info("启动", "logout", o.logout, "interval", cfg.Interval)
	m := monitor{cfg: cfg, client: newClient(cfg.Timeout), log: log}
	for ctx.Err() == nil {
		var result srun.Result
		if o.logout {
			result, err = m.client.Logout(ctx, cfg.Username)
		} else {
			result, err = m.round(ctx)
		}
		if ctx.Err() != nil {
			var failure *srun.Failure
			if errors.As(err, &failure) && failure.Submitted {
				results.Warn("本地任务已停止，" + failure.Error())
				fmt.Fprintln(stderr, "本地任务已停止，"+failure.Error())
				return 130
			}
			break
		}
		if err != nil {
			results.Error(err.Error())
			fmt.Fprintln(stderr, err)
			var failure *srun.Failure
			if cfg.Interval == 0 || !errors.As(err, &failure) || !failure.Temporary {
				return 1
			}
		} else if result != "" {
			if result == srun.LoggedIn {
				if saved, saveErr := cfg.SaveInitial(); saveErr != nil {
					const msg = "无法保存账号密码，请检查 ~/.szu_net 目录权限和文件系统"
					fmt.Fprintln(stderr, msg)
					results.Warn(msg)
				} else if saved {
					log.Info("账号密码已明文保存到 ~/.szu_net/config.yaml")
				}
			}
			results.Info(string(result))
			fmt.Fprintln(stdout, result)
		}
		if cfg.Interval == 0 {
			return 0
		}
		if !wait(ctx, cfg.Interval) {
			break
		}
	}
	results.Info("本地任务已停止")
	fmt.Fprintln(stderr, "本地任务已停止")
	return 130
}
