package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"
)

// 仅通过匿名管道传递启动参数，避免子进程命令行长期暴露密码。
type launch struct {
	Args  []string
	Color bool
}
type reply struct {
	Code     int
	Out, Err string
}
type startup struct {
	bytes.Buffer
	diag        bytes.Buffer
	color, sent bool
}

type startupErrors struct{ s *startup }

func (w startupErrors) Write(p []byte) (int, error) {
	if w.s.sent {
		return len(p), nil
	}
	return w.s.diag.Write(p)
}
func (s *startup) Write(p []byte) (int, error) {
	if s.sent {
		return len(p), nil
	}
	return s.Buffer.Write(p)
}
func (s *startup) WriteString(p string) (int, error) { return s.Write([]byte(p)) }
func (s *startup) finish(code int) {
	if s.sent {
		return
	}
	s.sent = true
	if json.NewEncoder(os.Stdout).Encode(reply{code, s.String(), s.diag.String()}) != nil {
		os.Exit(1)
	}
	os.Stdout.Close()
	s.Buffer = bytes.Buffer{}
	s.diag = bytes.Buffer{}
}
func Run(ctx context.Context, args []string, newClient func(time.Duration) Client, out, diag io.Writer) int {
	if len(args) == 2 && args[0] == "--internal-migrate" {
		return migrateCopy(args[1], diag)
	}
	if len(args) == 1 && args[0] == "--internal-monitor" {
		var req launch
		if json.NewDecoder(os.Stdin).Decode(&req) != nil {
			return 2
		}
		os.Stdin.Close()
		s := &startup{color: req.Color}
		code := run(ctx, req.Args, newClient, s, startupErrors{s}, watchConfig, (&networkProbe{client: probeClient}).check)
		s.finish(code)
		return code
	}
	// 兼容已安装的服务定义。由系统管理的进程必须直接运行，不能再派生后台进程。
	if len(args) >= 2 && (args[0] == "--internal-service" || args[0] == "--foreground") && args[1] == "-c" {
		return run(ctx, args[1:], newClient, out, diag, watchConfig, (&networkProbe{client: probeClient}).check)
	}
	return dispatch(ctx, args, newClient, out, diag, watchConfig, (&networkProbe{client: probeClient}).check, true)
}
func detach(ctx context.Context, args []string, out, diag io.Writer) int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(diag, err)
		return 1
	}
	return detachExecutable(ctx, exe, args, out, diag)
}
func detachExecutable(ctx context.Context, exe string, args []string, out, diag io.Writer) int {
	cmd := exec.Command(exe, "--internal-monitor")
	configureProcess(cmd)
	data, _ := json.Marshal(launch{args, colors(out)})
	cmd.Stdin = bytes.NewReader(data)
	pipe, err := cmd.StdoutPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		fmt.Fprintln(diag, "后台启动失败", err)
		return 1
	}
	done := make(chan reply, 1)
	go func() {
		var r reply
		if json.NewDecoder(pipe).Decode(&r) != nil {
			r = reply{Code: 1, Err: "后台进程启动失败\n"}
		}
		done <- r
		cmd.Wait()
	}()
	select {
	case <-ctx.Done():
		cmd.Process.Kill()
		return 130
	case r := <-done:
		fmt.Fprint(out, r.Out)
		fmt.Fprint(diag, r.Err)
		return r.Code
	}
}
