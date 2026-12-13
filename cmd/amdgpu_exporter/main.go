// Command amdgpu_exporter exposes AMD GPU metrics to Prometheus by reading the
// amdgpu driver's sysfs, hwmon, ioctl, KFD and fdinfo interfaces directly.
package main

import (
	"compress/gzip"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/o1crimsor1o/amd-collector/internal/collector"
	"github.com/o1crimsor1o/amd-collector/internal/expo"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	var (
		listen   = flag.String("web.listen-address", ":9852", "Address to listen on.")
		path     = flag.String("web.telemetry-path", "/metrics", "Path under which to expose metrics.")
		tlsCert  = flag.String("web.tls-cert-file", "", "TLS certificate (PEM). Serve HTTPS when set together with --web.tls-key-file.")
		tlsKey   = flag.String("web.tls-key-file", "", "TLS private key (PEM).")
		maxReqs  = flag.Int("web.max-requests", 4, "Maximum scrapes waiting or running at once; more get HTTP 503.")
		sysfs    = flag.String("path.sysfs", "/sys", "sysfs mount point.")
		procfs   = flag.String("path.procfs", "/proc", "procfs mount point.")
		devfs    = flag.String("path.dev", "/dev", "devfs mount point (for /dev/dri/renderD*).")
		gpuMet   = flag.Bool("collector.gpu-metrics", true, "Decode the SMU gpu_metrics table.")
		dpm      = flag.Bool("collector.dpm", true, "Report DPM levels from pp_dpm_*.")
		fdinfo   = flag.Bool("collector.fdinfo", false, "Report per-process GPU usage from /proc/*/fdinfo. Needs root or CAP_SYS_PTRACE to see other users' processes.")
		wake     = flag.Bool("collector.wake-suspended", false, "Read sensors even when the GPU is runtime-suspended. This wakes it up.")
		ioctl    = flag.Bool("collector.ioctl", true, "Query the render node with the AMDGPU_INFO ioctl (hardware identity, VRAM-lost, evictions). Needs read/write access to /dev/dri/renderD*.")
		kfd      = flag.Bool("collector.kfd", true, "Report ROCm/HIP compute processes from /sys/class/kfd.")
		profile  = flag.Bool("collector.power-profile", true, "Report the active pp_power_profile_mode workload profile.")
		procLim  = flag.Int("collector.process-limit", 100, "Maximum processes reported per per-process collector (fdinfo, kfd), largest memory first; 0 means unlimited.")
		serial   = flag.Bool("collector.serial-number", false, "Include the board serial number in amdgpu_card_info.")
		logLevel = flag.String("log.level", "info", "Log level: debug, info, warn or error.")
		showVer  = flag.Bool("version", false, "Print version and exit.")
	)
	flag.Parse()

	if *showVer {
		fmt.Printf("amdgpu_exporter %s (%s)\n", version, runtime.Version())
		return
	}

	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(*logLevel)); err != nil {
		usageError("invalid --log.level: %v", err)
	}
	if (*tlsCert == "") != (*tlsKey == "") {
		usageError("--web.tls-cert-file and --web.tls-key-file must be given together")
	}
	if *maxReqs < 1 {
		usageError("--web.max-requests must be at least 1")
	}
	if *procLim < 0 {
		usageError("--collector.process-limit must not be negative")
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))

	col := collector.New(collector.Config{
		Version:       version,
		SysfsPath:     *sysfs,
		ProcfsPath:    *procfs,
		GPUMetrics:    *gpuMet,
		DPM:           *dpm,
		Fdinfo:        *fdinfo,
		WakeSuspended: *wake,
		DevPath:       *devfs,
		Ioctl:         *ioctl,
		KFD:           *kfd,
		PowerProfile:  *profile,
		ProcessLimit:  *procLim,
		SerialNumber:  *serial,
	}, log)

	mux := http.NewServeMux()
	mux.Handle(*path, metricsHandler(col.Collect, *maxReqs, log))
	if *path != "/" {
		mux.HandleFunc("/", landingPage(*path))
	}

	srv := &http.Server{
		Addr:              *listen,
		Handler:           securityHeaders(mux),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelDebug),
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12},
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() {
		useTLS := *tlsCert != ""
		log.Info("listening", "address", *listen, "path", *path, "tls", useTLS, "version", version)
		if useTLS {
			errc <- srv.ListenAndServeTLS(*tlsCert, *tlsKey)
		} else {
			errc <- srv.ListenAndServe()
		}
	}()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Error("server failed", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		log.Info("shutting down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Error("graceful shutdown failed", "err", err)
		}
	}
}

func usageError(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(2)
}

// metricsHandler runs one collection per request, one at a time. At most
// maxReqs requests may be waiting or running; the rest get 503 straight away,
// so a flood of connections can't pile up goroutines behind a slow scrape.
func metricsHandler(collect func() *expo.Set, maxReqs int, log *slog.Logger) http.Handler {
	var pending atomic.Int32
	sem := make(chan struct{}, 1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if pending.Add(1) > int32(maxReqs) {
			pending.Add(-1)
			http.Error(w, "too many concurrent scrapes", http.StatusServiceUnavailable)
			return
		}
		defer pending.Add(-1)

		select {
		case sem <- struct{}{}:
		case <-r.Context().Done():
			return // client gave up while waiting
		}
		// Released by defer, so a panic inside collect (recovered by
		// net/http) can't leave every later scrape blocked forever.
		set := func() *expo.Set {
			defer func() { <-sem }()
			return collect()
		}()

		w.Header().Set("Content-Type", expo.ContentType)
		var out io.Writer = w
		if acceptsGzip(r.Header.Get("Accept-Encoding")) {
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Add("Vary", "Accept-Encoding")
			gz := gzip.NewWriter(w)
			defer gz.Close()
			out = gz
		}
		if err := set.Write(out); err != nil {
			// Usually the client went away mid-response.
			log.Debug("writing response", "err", err)
		}
	})
}

// securityHeaders sets headers that stop browsers from sniffing the text
// response as HTML or framing the landing page.
func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'none'")
		next.ServeHTTP(w, r)
	})
}

// acceptsGzip reports whether an Accept-Encoding header allows gzip.
func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if strings.TrimSpace(name) != "gzip" {
			continue
		}
		q := strings.ReplaceAll(params, " ", "")
		return q != "q=0" && q != "q=0.0" && q != "q=0.00" && q != "q=0.000"
	}
	return false
}

func landingPage(metricsPath string) http.HandlerFunc {
	body := `<!doctype html><title>amdgpu_exporter</title>
<h1>amdgpu_exporter</h1><p><a href="` + html.EscapeString(metricsPath) + `">Metrics</a></p>`
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, body)
	}
}
