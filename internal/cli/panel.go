package cli

import (
	"bytes"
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
func autoLabel(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var b bytes.Buffer
	if autostart.Manage(ctx, "status", "", &b) != nil {
		return "未知"
	}
	s := b.String()
	for _, word := range []string{"已启用", "已安装", "UnitFileState=enabled", "Ready", "Running", "Queued"} {
		if strings.Contains(s, word) {
			return "已开启"
		}
	}
	return "未开启"
}
func panel(ctx context.Context, w io.Writer, s srun.Session, c config.Config, running bool, network string) {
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
		row("已用流量", fmt.Sprintf("%.2f GB", n/(1<<30)))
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
	if c.Interval > 0 {
		interval := c.Interval.String()
		if c.Interval%time.Minute == 0 {
			interval = fmt.Sprintf("%d 分钟", c.Interval/time.Minute)
		}
		row("检查间隔", interval)
	}
	row("开机自启", autoLabel(ctx))
	line()
}
