package expo

import (
	"bytes"
	"strings"
	"testing"
	"unicode/utf8"
)

// Any label value, however hostile, must produce exactly one valid UTF-8
// sample line.
func FuzzLabelValue(f *testing.F) {
	f.Add("normal")
	f.Add("a\"b\\c\nd")
	f.Add("\xff\xfe")
	f.Fuzz(func(t *testing.T, v string) {
		s := NewSet()
		s.Add("m", Gauge, "h", 1, "l", v)
		var buf bytes.Buffer
		if err := s.Write(&buf); err != nil {
			t.Fatal(err)
		}
		out := buf.String()
		if !utf8.ValidString(out) {
			t.Fatalf("invalid UTF-8 for %q", v)
		}
		if n := strings.Count(out, "\n"); n != 3 {
			t.Fatalf("%d lines for %q:\n%s", n, v, out)
		}
	})
}
