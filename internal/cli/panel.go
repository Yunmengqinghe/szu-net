package cli

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"szu-net/internal/autostart"
	"szu-net/internal/config"
	"szu-net/internal/srun"
)

func colors(w io.Writer) bool {
	if s, ok := w.(*startup); ok {
		return s.color
	}
	f, ok := w.(*os.File)
	_, disabled := os.LookupEnv("NO_COLOR")
	return ok && !disabled && os.Getenv("TERM") != "dumb" && terminal(f)
}
func autoLabel(ctx context.Context, path string) string {
	// Windows 下查询计划任务需要启动 PowerShell，2 秒可能不够。
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	state, err := autostart.Inspect(ctx, path)
	if err != nil {
		return "未知"
	}
	switch {
	case !state.Enabled:
		return "未开启"
	case state.Running:
		return "已开启（服务运行中）"
	default:
		return "已开启（服务未运行）"
	}
}
func panel(ctx context.Context, w io.Writer, s srun.Session, c config.Config, running bool, network string, snapshot monitorState) {
	color := colors(w)
	paint := func(code, str string) string {
		if color {
			return "\033[" + code + "m" + str + "\033[0m"
		}
		return str
	}
	line := func() { fmt.Fprintln(w, paint("97", strings.Repeat("-", 36))) }
	row := func(label, value string) {
		if value == "" || len(value) > 160 || strings.IndexFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
			return
		}
		if label == "IP 地址 " {
			value = paint("95", value)
		} else if label == "监测状态" && running {
			value = paint("92", value)
		}
		fmt.Fprintf(w, "%s    : %s\n", paint("1", label), value)
	}
	title, style := "未知", "1;93"
	if s.State == srun.Online {
		title, style = "已在线", "1;92"
	} else if s.State == srun.Offline {
		title, style = "已离线", "1;91"
	}
	line()
	padding := strings.Repeat(" ", 18-len([]rune(title)))
	fmt.Fprintln(w, paint(style, padding+title+padding))
	line()
	row("用户账号", s.Username)
	row("IP 地址 ", s.IP)
	number := func(x string) (float64, bool) {
		n, e := strconv.ParseFloat(x, 64)
		return n, e == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
	}
	if n, ok := number(s.Bytes); ok && n >= 0 {
		row("已用流量", flowText(n))
	}
	if n, e := strconv.ParseUint(s.Seconds, 10, 64); e == nil {
		row("已用时长", fmt.Sprintf("%d小时%d分%d秒", n/3600, n/60%60, n%60))
	}
	if n, ok := number(s.Balance); ok {
		row("账户余额", fmt.Sprintf("¥ %.2f", n))
	}
	row("产品名称", s.Product)
	row("外网连接", network)
	line()
	state := "未运行"
	if running {
		state = "运行中"
	}
	row("监测状态", state)
	if running {
		s := snapshot
		if s.Interval > 0 {
			c.Interval = s.Interval
		}
		if !s.Next.IsZero() && !time.Now().Before(s.Next) && !s.Suspended {
			s.Phase = "正在检查"
		}
		row("运行阶段", s.Phase)
		if s.Failures > 0 {
			row("连续失败", strconv.Itoa(s.Failures)+" 次")
		}
		if s.Delay > 0 {
			row("本轮等待", durationText(s.Delay))
		}
		if s.Next.After(time.Now()) {
			row("下次检查", s.Next.In(logZone).Format(time.DateTime))
		}
		if !s.Success.IsZero() {
			row("最近成功", s.Success.In(logZone).Format(time.DateTime))
		}
		row("最近异常", s.Issue)
	}
	if c.Interval > 0 {
		row("检查间隔", durationText(c.Interval))
	}
	row("开机自启", autoLabel(ctx, c.Path))
	line()
}

// 与门户 Utils.formatFlow 一致：TrafficCarry 为 1000，按 1000 进位并保留两位小数。
func flowText(n float64) string {
	if n == 0 {
		return "0 B"
	}
	units := [...]string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for i < len(units)-1 && n >= math.Pow(1000, float64(i+1)) {
		i++
	}
	return fmt.Sprintf("%.2f %s", n/math.Pow(1000, float64(i)), units[i])
}
