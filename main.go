package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"
	"time"

	"szu-net/internal/cli"
	"szu-net/internal/platform"
	"szu-net/internal/srun"
)

func main() {
	platform.TuneRuntime()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.Run(ctx, os.Args[1:], func(timeout time.Duration) cli.Client { return srun.New(timeout) }, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
