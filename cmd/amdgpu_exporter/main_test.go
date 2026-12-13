package main

import (
	"compress/gzip"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/o1crimsor1o/amd-collector/internal/expo"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func okSet() *expo.Set {
	s := expo.NewSet()
	s.Add("up_test", expo.Gauge, "test", 1)
	return s
}

func TestMethodNotAllowed(t *testing.T) {
	h := metricsHandler(okSet, 4, discard)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST: %d %q", rec.Code, rec.Header().Get("Allow"))
	}
}

// With maxReqs=2, one running and one waiting scrape fill the limit; a third
// must get 503 immediately rather than queue. The waiting one shares the
// running collection instead of starting its own.
func TestConcurrencyLimit(t *testing.T) {
	release := make(chan struct{})
	var started atomic.Int32
	slow := func() *expo.Set { started.Add(1); <-release; return okSet() }
	srv := httptest.NewServer(metricsHandler(slow, 2, discard))
	defer srv.Close()

	var wg sync.WaitGroup
	codes := make(chan int, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := http.Get(srv.URL)
			if err == nil {
				codes <- resp.StatusCode
				resp.Body.Close()
			}
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for started.Load() < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // let the second request start waiting

	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("third concurrent scrape: %d, want 503", resp.StatusCode)
	}

	close(release)
	wg.Wait()
	close(codes)
	for c := range codes {
		if c != http.StatusOK {
			t.Errorf("queued scrape: %d, want 200", c)
		}
	}
	if n := started.Load(); n != 1 {
		t.Errorf("%d collections for overlapping scrapes, want 1", n)
	}
}

// A panic inside a collection must not leave the scrape lock held.
func TestPanicReleasesLock(t *testing.T) {
	var calls atomic.Int32
	collect := func() *expo.Set {
		if calls.Add(1) == 1 {
			panic("boom")
		}
		return okSet()
	}
	srv := httptest.NewUnstartedServer(metricsHandler(collect, 4, discard))
	srv.Config.ErrorLog = slog.NewLogLogger(discard.Handler(), slog.LevelError)
	srv.Start()
	defer srv.Close()

	if resp, err := http.Get(srv.URL); err == nil {
		resp.Body.Close() // net/http recovers the panic and drops the connection
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("scrape after panic: %v (lock not released?)", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("scrape after panic: %d", resp.StatusCode)
	}
}

func TestGzipAndHeaders(t *testing.T) {
	mux := http.NewServeMux()
	mux.Handle("/metrics", metricsHandler(okSet, 4, discard))
	mux.HandleFunc("/", landingPage("/metrics"))
	h := securityHeaders(mux)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers: %v", rec.Header())
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(zr)
	if !strings.Contains(string(body), "up_test 1\n") {
		t.Errorf("body: %q", body)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("/nope: %d", rec.Code)
	}
}

func TestAcceptsGzip(t *testing.T) {
	for h, want := range map[string]bool{
		"": false, "gzip": true, "deflate, gzip": true, "gzip;q=0": false,
		"gzip; q=0.000": false, "gzip;q=0.5": true, "br": false,
	} {
		if got := acceptsGzip(h); got != want {
			t.Errorf("acceptsGzip(%q) = %v", h, got)
		}
	}
}

// Requests within the TTL reuse the last result, so a flood can't starve
// Prometheus or hammer the GPU; after the TTL a fresh collection runs.
func TestResultReuse(t *testing.T) {
	var calls atomic.Int32
	m := &metricsServer{
		collect: func() *expo.Set { calls.Add(1); return okSet() },
		maxReqs: 1, ttl: time.Hour, log: discard,
	}
	get := func() {
		t.Helper()
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "up_test 1\n") {
			t.Errorf("%d %q", rec.Code, rec.Body)
		}
	}
	var wg sync.WaitGroup
	get()
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); get() }()
	}
	wg.Wait()
	if n := calls.Load(); n != 1 {
		t.Errorf("%d collections within the TTL, want 1", n)
	}
	m.ttl = 0
	get()
	if n := calls.Load(); n != 2 {
		t.Errorf("%d collections after the TTL, want 2", n)
	}
	if m.waiting != 0 {
		t.Errorf("%d slots leaked", m.waiting)
	}
}

// Paths ServeMux would panic on, or treat as patterns, must be rejected.
func TestValidatePath(t *testing.T) {
	for p, ok := range map[string]bool{
		"/metrics": true, "/": true, "/a/b/": true,
		"": false, "metrics": false, "GET /metrics": false, "/{x}": false, "//m": false, "/a/../b": false,
	} {
		err := validatePath(p)
		if (err == nil) != ok {
			t.Errorf("validatePath(%q) = %v, want ok=%v", p, err, ok)
		}
		if err == nil {
			http.NewServeMux().Handle(p, http.NotFoundHandler()) // must not panic
		}
	}
}

// TestMain lets the test binary act as the exporter, for tests of main itself.
func TestMain(m *testing.M) {
	if os.Getenv("RUN_EXPORTER_MAIN") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

// A stray word must stop startup: flag parsing ends there, so the options
// after it (here the listen address) would be silently ignored.
func TestStrayArgumentRejected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0],
		"--web.listen-address=127.0.0.1:0", "--collector.fdinfo", "false", "--web.listen-address=127.0.0.1:0")
	cmd.Env = append(os.Environ(), "RUN_EXPORTER_MAIN=1")
	out, _ := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); code != 2 || !strings.Contains(string(out), `"false"`) {
		t.Errorf("exit %d, want 2; output: %s", code, out)
	}
}
