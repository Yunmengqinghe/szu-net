package cli

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"runtime/metrics"
	"strings"
	"testing"
	"time"

	"szu-net/internal/config"
	"szu-net/internal/srun"
)

type sample struct {
	heap            uint64
	routines, files int
}

func snapshot(t *testing.T, stage string) sample {
	t.Helper()
	time.Sleep(100 * time.Millisecond)
	return measure(t, stage, true)
}

func measure(t *testing.T, stage string, forceGC bool) sample {
	t.Helper()
	if forceGC {
		runtime.GC()
	}
	measurements := []metrics.Sample{{Name: "/gc/heap/live:bytes"}}
	metrics.Read(measurements)
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	f, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	rss := ""
	for _, line := range strings.Split(string(status), "\n") {
		if strings.HasPrefix(line, "VmRSS:") {
			rss = line
		}
	}
	s := sample{measurements[0].Value.Uint64(), runtime.NumGoroutine(), len(f)}
	if !forceGC {
		t.Logf("cycles=%d allocated=%dKiB heapInUse=%dKiB runtime=%dKiB idle=%dKiB stacks=%dKiB profiles=%dKiB other=%dKiB", stats.NumGC, stats.HeapAlloc/1024, stats.HeapInuse/1024, (stats.Sys-stats.HeapReleased)/1024, (stats.HeapIdle-stats.HeapReleased)/1024, stats.StackInuse/1024, stats.BuckHashSys/1024, stats.OtherSys/1024)
	}
	t.Logf("%s heap=%d KiB goroutines=%d fd=%d %s", stage, s.heap/1024, s.routines, s.files, rss)
	return s
}

func TestStalledProbeCleanup(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(io.Discard, c); c.Close() }()
		}
	}()
	addr := "https://" + listener.Addr().String()
	cfg := config.Config{URLs: []string{addr, addr, addr}, ProbeTimeout: 25 * time.Millisecond}
	before := snapshot(t, "before")
	for range 12 {
		if (&networkProbe{client: probeClient}).round(ctx, cfg) {
			t.Fatal("unexpected TLS success")
		}
	}
	after := snapshot(t, "after")
	if after.routines > before.routines+4 || after.files > before.files+4 {
		t.Fatal("TLS connections still live after probe timeout")
	}
}

// Opt in to real-time idle and accelerated loopback measurements.
func TestResourceSoak(t *testing.T) {
	mode := os.Getenv("SZU_SOAK")
	if mode == "" {
		t.Skip("set SZU_SOAK=idle or SZU_SOAK=tls")
	}
	path := configFile(t, "login: {interval: 10m}")
	if mode == "idle" {
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		f := fake{status: func(context.Context) (srun.State, error) { return srun.Online, nil }}
		snapshot(t, "start")
		code := run(ctx, []string{"-c", path}, func(time.Duration) Client { return f }, io.Discard, io.Discard, watchConfig, func(context.Context, config.Config) bool { return true })
		if code != 130 {
			t.Fatal(code)
		}
		snapshot(t, "end")
		return
	}
	if mode != "tls" {
		t.Fatal(mode)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow":
			<-r.Context().Done()
		case "/fail":
			w.WriteHeader(503)
		default:
			w.WriteHeader(204)
		}
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	tr := probeClient.Transport.(*http.Transport).Clone()
	tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	client := &http.Client{Transport: tr, CheckRedirect: probeClient.CheckRedirect}
	cfg := config.Config{URLs: []string{srv.URL, srv.URL + "/slow", srv.URL + "/fail"}, ProbeTimeout: time.Second}
	logFile := prepareLogs(io.Discard)
	logFile.maxDays = 7
	var base sample
	for i := 1; i <= 5000; i++ {
		if !(&networkProbe{client: client}).round(t.Context(), cfg) {
			t.Fatal("probe failed", i)
		}
		if _, err := logFile.Write([]byte("probe ok\n")); err != nil {
			t.Fatal(err)
		}
		if i%1000 == 0 {
			s := snapshot(t, fmt.Sprint(i))
			if i == 1000 {
				base = s
			}
			if s.heap > base.heap+2<<20 || s.files > base.files+8 || s.routines > base.routines+8 {
				t.Fatal("resource growth")
			}
		}
	}
}
