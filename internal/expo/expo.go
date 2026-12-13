// Package expo writes the Prometheus text exposition format (version 0.0.4)
// using only the standard library.
package expo

import (
	"bufio"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
)

// Metric types understood by Prometheus.
const (
	Gauge   = "gauge"
	Counter = "counter"
)

// ContentType is the HTTP Content-Type of the text exposition format.
const ContentType = "text/plain; version=0.0.4; charset=utf-8"

type sample struct {
	labels string // pre-rendered `{k="v",...}`, or "" for no labels
	value  float64
}

type family struct {
	typ, help string
	samples   []sample
	seen      map[string]struct{}
}

// Set holds the metric families gathered during one scrape.
// Create it with NewSet. A Set is not safe for concurrent use.
type Set struct {
	fams map[string]*family

	// Duplicates counts samples dropped because their name and label set
	// had already been added. Prometheus rejects duplicates, so they are
	// dropped here instead of breaking the whole scrape.
	Duplicates int
}

// NewSet returns an empty Set.
func NewSet() *Set { return &Set{fams: make(map[string]*family)} }

// Add records one sample. labels are alternating name, value pairs.
// The first Add for a metric name fixes its type and help text.
func (s *Set) Add(name, typ, help string, value float64, labels ...string) {
	if len(labels)%2 != 0 {
		panic("expo: odd number of label arguments for " + name)
	}
	f, ok := s.fams[name]
	if !ok {
		f = &family{typ: typ, help: help, seen: make(map[string]struct{})}
		s.fams[name] = f
	}
	ls := renderLabels(labels)
	if _, dup := f.seen[ls]; dup {
		s.Duplicates++
		return
	}
	f.seen[ls] = struct{}{}
	f.samples = append(f.samples, sample{labels: ls, value: value})
}

var (
	labelEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	helpEscaper  = strings.NewReplacer(`\`, `\\`, "\n", `\n`)
)

func renderLabels(kv []string) string {
	if len(kv) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i := 0; i < len(kv); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(kv[i])
		b.WriteString(`="`)
		// Values can come from other users' processes (comm). Prometheus
		// rejects the whole scrape on invalid UTF-8, so sanitise first.
		b.WriteString(labelEscaper.Replace(strings.ToValidUTF8(kv[i+1], "\uFFFD")))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

// Write writes every family, sorted by name, in text exposition format.
func (s *Set) Write(w io.Writer) error {
	names := make([]string, 0, len(s.fams))
	for n := range s.fams {
		names = append(names, n)
	}
	sort.Strings(names)

	bw := bufio.NewWriter(w)
	for _, n := range names {
		f := s.fams[n]
		bw.WriteString("# HELP " + n + " " + helpEscaper.Replace(f.help) + "\n")
		bw.WriteString("# TYPE " + n + " " + f.typ + "\n")
		for _, smp := range f.samples {
			bw.WriteString(n)
			bw.WriteString(smp.labels)
			bw.WriteByte(' ')
			bw.WriteString(formatValue(smp.value))
			bw.WriteByte('\n')
		}
	}
	// bufio.Writer errors are sticky, so Flush reports any earlier failure.
	return bw.Flush()
}

func formatValue(v float64) string {
	switch {
	case math.IsNaN(v):
		return "NaN"
	case math.IsInf(v, +1):
		return "+Inf"
	case math.IsInf(v, -1):
		return "-Inf"
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}
