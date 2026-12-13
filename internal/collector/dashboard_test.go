package collector

import (
	"encoding/json"
	"os"
	"regexp"
	"testing"
)

// The Grafana dashboard may only query metrics the exporter defines, so that
// renaming a metric can't silently leave an empty panel.
func TestDashboardMetricsExist(t *testing.T) {
	src, err := os.ReadFile("metrics.go")
	if err != nil {
		t.Fatal(err)
	}
	defined := map[string]bool{}
	for _, m := range regexp.MustCompile(`= (cpu)?(?:gauge|Gauge|counter|Counter)Def\("([a-z0-9_]+)"`).FindAllSubmatch(src, -1) {
		prefix := "amdgpu_"
		if len(m[1]) > 0 {
			prefix = "amdcpu_"
		}
		defined[prefix+string(m[2])] = true
	}

	raw, err := os.ReadFile("../../grafana/amd-collector.json")
	if err != nil {
		t.Fatal(err)
	}
	if !json.Valid(raw) {
		t.Fatal("dashboard is not valid JSON")
	}
	used := regexp.MustCompile(`\bamd[gc]pu_[a-z0-9_]+`).FindAllString(string(raw), -1)
	if len(used) == 0 || len(defined) == 0 {
		t.Fatalf("found %d metrics in the dashboard and %d definitions", len(used), len(defined))
	}
	for _, name := range used {
		// The description names the exporter binary itself.
		if name != "amdgpu_exporter" && !defined[name] {
			t.Errorf("dashboard uses %s, which the exporter doesn't define", name)
		}
	}
}
