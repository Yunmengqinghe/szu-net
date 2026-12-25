package srun

import (
	"fmt"
	"net/http"
	"os"
	"runtime"
	"testing"
	"time"
)

// 加速执行实际的 IP 获取和状态查询，只连接进程内的模拟门户。
func TestPortalSoak(t *testing.T) {
	if os.Getenv("SZU_SOAK") != "portal" {
		t.Skip("set SZU_SOAK=portal")
	}
	c := portal(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/srun_portal_success":
			fmt.Fprint(w, ipBody)
		case "/cgi-bin/rad_user_info":
			fmt.Fprint(w, `callback({"error":"ok","user_name":"001"})`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	})
	var baseHeap uint64
	var baseG, baseFD int
	for i := 1; i <= 5000; i++ {
		session, err := c.Status(t.Context())
		if err != nil || session.State != Online {
			t.Fatal(i, err)
		}
		if i%1000 != 0 {
			continue
		}
		time.Sleep(100 * time.Millisecond)
		runtime.GC()
		var ms runtime.MemStats
		runtime.ReadMemStats(&ms)
		fds, err := os.ReadDir("/proc/self/fd")
		if err != nil {
			t.Fatal(err)
		}
		g := runtime.NumGoroutine()
		t.Logf("%d heap=%d KiB goroutines=%d fd=%d", i, ms.HeapAlloc/1024, g, len(fds))
		if i == 1000 {
			baseHeap, baseG, baseFD = ms.HeapAlloc, g, len(fds)
		}
		if ms.HeapAlloc > baseHeap+2<<20 || g > baseG+8 || len(fds) > baseFD+8 {
			t.Fatal("resource growth")
		}
	}
}
