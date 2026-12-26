package cli

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/fsnotify/fsnotify"

	"szu-net/internal/config"
)

func TestProbeFixedOrder(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := config.Config{URLs: []string{"https://a.test", "https://b.test"}, Attempts: 1, ProbeTimeout: 2 * time.Second}
		var calls []string
		start := time.Now()
		p := networkProbe{client: &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
			calls = append(calls, r.URL.Host)
			if r.URL.Host == "a.test" || len(calls) > 4 {
				<-r.Context().Done()
				return nil, r.Context().Err()
			}
			return &http.Response{StatusCode: 204, Body: http.NoBody, Request: r}, nil
		})}}
		if !p.check(t.Context(), c) || time.Since(start) != 2*time.Second || !p.check(t.Context(), c) || time.Since(start) != 4*time.Second {
			t.Fatal(calls, time.Since(start))
		}
		if p.check(t.Context(), c) || time.Since(start) != 8*time.Second || !slices.Equal(calls, []string{"a.test", "b.test", "a.test", "b.test", "a.test", "b.test"}) {
			t.Fatal(calls, time.Since(start))
		}
	})
}
func TestConfigWatchReplacement(t *testing.T) {
	path := configFile(t, "")
	w := watchConfig(path)
	if w == nil {
		t.Skip("filesystem events unavailable")
	}
	defer w.stop()
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan bool, 1)
	go func() { done <- w.wait(ctx, func() bool { return fileChanged(path, before) }, time.Hour) }()
	time.Sleep(30 * time.Millisecond)
	interval := "5m"
	_, err = config.LoadAndSave(path, config.Overrides{Interval: &interval})
	if err != nil {
		cancel()
	}
	if !<-done || err != nil {
		t.Fatal("missed replacement", err)
	}
}

func TestDailyLogLimit(t *testing.T) {
	dir := t.TempDir()
	var diag bytes.Buffer
	l := dailyLog{dir: dir, stderr: &diag, maxDays: 7}
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(dir, time.Now().In(logZone).Format(time.DateOnly)+".log")
		if err := os.WriteFile(path, []byte("a"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(path, dailyLogLimit-2); err != nil {
			t.Fatal(err)
		}
		for range 3 {
			l.Write([]byte("ok"))
		}
		if info, err := os.Stat(path); err != nil || info.Size() != dailyLogLimit || strings.Count(diag.String(), "2 MiB") != 1 {
			t.Fatal(err, diag.String())
		}
		time.Sleep(24 * time.Hour)
		l.Write([]byte("next"))
		data, err := os.ReadFile(filepath.Join(dir, time.Now().In(logZone).Format(time.DateOnly)+".log"))
		if err != nil || string(data) != "next" {
			t.Fatal(err, string(data))
		}
	})
}

func TestDynamicProbeList(t *testing.T) {
	path := configFile(t, "")
	for _, n := range []int{1, 2, 20, 4} {
		var urls []string
		for i := range n {
			urls = append(urls, fmt.Sprintf("https://site%d.test", i))
		}
		raw := strings.Join(urls, ",")
		options, err := parse([]string{"--network-urls", raw})
		if err != nil {
			t.Fatal(err)
		}
		if _, err = config.LoadAndSave(path, options.overrides); err != nil {
			t.Fatal(err)
		}
		cfg, err := config.Load(path, config.Overrides{})
		if err != nil || cfg.Attempts != 1 || !slices.Equal(cfg.URLs, urls) {
			t.Fatal("unexpected configuration", n, err)
		}

		var visited []string
		client := &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {

			visited = append(visited, r.URL.String())
			return &http.Response{StatusCode: 503, Body: http.NoBody, Request: r}, nil
		})}
		ok := (&networkProbe{client: client}).check(t.Context(), cfg)

		if ok || !slices.Equal(visited, urls) {
			t.Fatal("expected exactly one pass", visited)
		}
	}
}

func TestProbeFallbackAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := config.Config{URLs: []string{"https://a.test", "https://b.test"}, Attempts: 2, ProbeTimeout: 2 * time.Second}
		var calls []string
		start := time.Now()
		p := networkProbe{client: &http.Client{Transport: probeTransport(func(r *http.Request) (*http.Response, error) {
			calls = append(calls, r.Method+" "+r.URL.Host)
			code := 503
			if len(calls) == 3 {
				code = 405
			}
			if r.Method == "GET" {
				code = 204
			}
			return &http.Response{StatusCode: code, Body: http.NoBody, Request: r}, nil
		})}}
		want := []string{"HEAD a.test", "HEAD b.test", "HEAD a.test", "GET a.test"}
		if !p.check(t.Context(), c) || time.Since(start) != 5*time.Second || !slices.Equal(calls, want) {
			t.Fatal(calls, time.Since(start))
		}
	})
}

func TestWatchMissedReplacement(t *testing.T) {
	path := configFile(t, "")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		w := configWatch{events: make(chan fsnotify.Event), verifyPeriodically: true}
		start := time.Now()
		done := make(chan bool, 1)
		go func() { done <- w.wait(t.Context(), func() bool { return fileChanged(path, before) }, time.Hour) }()
		synctest.Wait()
		interval := "5m"
		if _, err := config.LoadAndSave(path, config.Overrides{Interval: &interval}); err != nil {
			t.Fatal(err)
		}
		if !<-done || time.Since(start) != 2*time.Second {
			t.Fatal("漏报后未及时发现配置替换", time.Since(start))
		}
	})
}
