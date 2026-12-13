package expo

import (
	"bytes"
	"math"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWrite(t *testing.T) {
	s := NewSet()
	s.Add("b_metric", Gauge, "Second.\nline", 1.5, "k", `a"b\c`+"\n")
	s.Add("a_total", Counter, "First.", 3)
	s.Add("b_metric", Gauge, "ignored help", math.Inf(1), "k", "x")
	s.Add("b_metric", Gauge, "", 9, "k", "x") // duplicate label set
	s.Add("c", Gauge, "NaN.", math.NaN())

	var buf bytes.Buffer
	if err := s.Write(&buf); err != nil {
		t.Fatal(err)
	}
	want := `# HELP a_total First.
# TYPE a_total counter
a_total 3
# HELP b_metric Second.\nline
# TYPE b_metric gauge
b_metric{k="a\"b\\c\n"} 1.5
b_metric{k="x"} +Inf
# HELP c NaN.
# TYPE c gauge
c NaN
`
	if got := buf.String(); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if s.Duplicates != 1 {
		t.Errorf("Duplicates = %d, want 1", s.Duplicates)
	}
}

func TestAddOddLabelsPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("want panic")
		}
	}()
	NewSet().Add("x", Gauge, "", 1, "lonely")
}

// A local user controls their process name, which becomes a label value.
// Hostile names must not break the exposition format or the scrape.
func TestHostileLabelValues(t *testing.T) {
	s := NewSet()
	s.Add("m", Gauge, "", 1, "comm", "a\"b\\c\nd")
	s.Add("m", Gauge, "", 2, "comm", "\xff\xfebad")
	s.Add("m", Gauge, "", 3, "comm", "x\"} 1\nevil_metric 1\n#")
	var buf bytes.Buffer
	if err := s.Write(&buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !utf8.ValidString(out) {
		t.Error("output is not valid UTF-8")
	}
	for _, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		if !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, "m{") {
			t.Errorf("injected line: %q", line)
		}
	}
}
