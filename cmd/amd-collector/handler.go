package main

import (
	"bytes"
	"compress/gzip"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/o1crimsor1o/amd-collector/internal/expo"
)

// resultTTL is how long a finished collection answers later requests. It is
// shorter than any sensible scrape interval, so Prometheus still gets fresh
// values, but a client hammering the endpoint can't make the exporter read the
// GPU more than about once per resultTTL.
const resultTTL = time.Second

// collection is one run of the collect function, shared by every request that
// arrives while it runs or within resultTTL of its end.
type collection struct {
	done     chan struct{} // closed when the run has finished or panicked
	finished time.Time     // when the run ended; valid once done is closed
	plain    []byte        // rendered exposition; nil if the run failed
	gzipped  []byte        // plain, gzip-compressed
}

// metricsServer serves the metrics endpoint. At most one collection runs at a
// time. Create it with metricsHandler.
type metricsServer struct {
	collect func() *expo.Set
	maxReqs int           // most requests that may wait for a collection at once
	ttl     time.Duration // how long a finished collection is reused
	log     *slog.Logger

	mu      sync.Mutex  // guards current and waiting
	current *collection // running or most recent collection; nil before the first
	waiting int         // requests running or waiting for current
}

// metricsHandler returns the handler for the metrics endpoint. Requests share
// collections, so a flood of clients neither queues up hardware reads nor
// starves Prometheus. At most maxReqs requests wait at once; more get 503.
func metricsHandler(collect func() *expo.Set, maxReqs int, log *slog.Logger) http.Handler {
	return &metricsServer{collect: collect, maxReqs: maxReqs, ttl: resultTTL, log: log}
}

// ServeHTTP answers GET and HEAD with the current metrics.
func (m *metricsServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	c, leader, ok := m.join()
	if !ok {
		http.Error(w, "too many concurrent scrapes", http.StatusServiceUnavailable)
		return
	}
	if leader {
		m.run(c)
	} else {
		select {
		case <-c.done:
			m.leave()
		case <-r.Context().Done():
			m.leave()
			return // client gave up while waiting
		}
	}
	if c.plain == nil {
		http.Error(w, "collection failed", http.StatusInternalServerError)
		return
	}

	// The slot is already released: a client that reads slowly can't keep
	// others out.
	body := c.plain
	w.Header().Set("Content-Type", expo.ContentType)
	w.Header().Add("Vary", "Accept-Encoding")
	if acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		body = c.gzipped
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	if _, err := w.Write(body); err != nil {
		// Usually the client went away mid-response.
		m.log.Debug("writing response", "err", err)
	}
}

// join finds the collection that answers a new request: the running one, a
// recent one, or a new one that the caller must run (leader). It takes a
// waiting slot, released by run or leave; ok is false when none is free.
func (m *metricsServer) join() (c *collection, leader, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if c := m.current; c != nil {
		select {
		case <-c.done:
			if c.plain != nil && time.Since(c.finished) < m.ttl {
				m.waiting++
				return c, false, true
			}
		default: // still running
			if m.waiting >= m.maxReqs {
				return nil, false, false
			}
			m.waiting++
			return c, false, true
		}
	}
	m.current = &collection{done: make(chan struct{})}
	m.waiting++
	return m.current, true, true
}

// leave releases a slot taken by join.
func (m *metricsServer) leave() {
	m.mu.Lock()
	m.waiting--
	m.mu.Unlock()
}

// run performs the collection c and wakes everyone waiting for it. If collect
// panics, the deferred cleanup still runs, so waiters get an error and the next
// request starts afresh; net/http then recovers the panic.
func (m *metricsServer) run(c *collection) {
	defer func() {
		c.finished = time.Now()
		close(c.done)
		m.leave()
	}()

	set := m.collect()
	var plain, zipped bytes.Buffer
	if err := set.Write(&plain); err != nil {
		m.log.Error("rendering metrics", "err", err)
		return
	}
	gz := gzip.NewWriter(&zipped)
	if _, err := gz.Write(plain.Bytes()); err != nil {
		m.log.Error("compressing metrics", "err", err)
		return
	}
	if err := gz.Close(); err != nil {
		m.log.Error("compressing metrics", "err", err)
		return
	}
	c.plain, c.gzipped = plain.Bytes(), zipped.Bytes()
}
