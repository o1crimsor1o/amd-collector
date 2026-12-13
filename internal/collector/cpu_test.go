package collector

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeCPU adds a fake AMD CPU to a sysfs tree, without a RAPL zone.
func writeCPU(t *testing.T, root string) {
	t.Helper()
	writeFiles(t, root, map[string]string{
		"devices/system/cpu/modalias":                                   "cpu:type:x86,ven0002fam001Amod0044:feature:,0000",
		"devices/system/cpu/amd_pstate/status":                          "active",
		"devices/system/cpu/amd_pstate/prefcore":                        "enabled",
		"devices/system/cpu/cpu0/cpufreq/energy_performance_preference": "balance_performance",
		"devices/system/cpu/cpu0/cpufreq/amd_pstate_prefcore_ranking":   "196",
		"bus/platform/drivers/amd_x3d_vcache/AMDI0101:00/amd_x3d_mode":  "frequency",
	})
}

// writeFiles writes newline-terminated files under root.
func writeFiles(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for path, content := range files {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// Energy is opt-in: the counter must stay unexported until CPUPower is set.
func TestCollectCPU(t *testing.T) {
	root := t.TempDir()
	writeCPU(t, root)
	writeFiles(t, root, map[string]string{
		"class/powercap/intel-rapl:0/name":      "package-0",
		"class/powercap/intel-rapl:0/energy_uj": "1500000",
	})
	out := scrapeText(t, Config{SysfsPath: root, CPU: true})
	for _, w := range []string{
		`amdcpu_info{family="26",model="68"} 1`,
		`amdcpu_pstate_info{mode="active",preferred_core="enabled"} 1`,
		`amdcpu_energy_performance_preference{cpu="0",preference="balance_performance"} 1`,
		`amdcpu_preferred_core_ranking{cpu="0"} 196`,
		`amdcpu_vcache_mode{mode="frequency"} 1`,
		`amdcpu_scrape_errors 0`,
	} {
		if !strings.Contains(out, w+"\n") {
			t.Errorf("missing %s in:\n%s", w, out)
		}
	}
	if strings.Contains(out, "joules") || strings.Contains(out, "amdcpu_rapl") {
		t.Error("package energy must be off by default")
	}
	lintExposition(t, out)

	out = scrapeText(t, Config{SysfsPath: root, CPU: true, CPUPower: true})
	for _, w := range []string{`amdcpu_rapl_success 1`, `amdcpu_package_energy_joules_total{package="0"} 1.5`} {
		if !strings.Contains(out, w+"\n") {
			t.Errorf("missing %s in:\n%s", w, out)
		}
	}
	lintExposition(t, out)
}

// Nothing is reported when the collector is off or the CPU isn't AMD's.
func TestCollectCPUAbsent(t *testing.T) {
	root := t.TempDir()
	writeCPU(t, root)
	if out := scrapeText(t, Config{SysfsPath: root}); strings.Contains(out, "amdcpu_") {
		t.Error("CPU metrics reported with the collector off")
	}
	writeFiles(t, root, map[string]string{"devices/system/cpu/modalias": "cpu:type:x86,ven0000fam0006mod00B7:feature:"})
	if out := scrapeText(t, Config{SysfsPath: root, CPU: true, CPUPower: true}); strings.Contains(out, "amdcpu_") {
		t.Error("CPU metrics reported for an Intel CPU")
	}
}

// Unreadable energy sets rapl_success to 0 and is logged once, not per scrape.
func TestCollectCPUEnergyUnavailable(t *testing.T) {
	root := t.TempDir()
	writeCPU(t, root)
	var logged, out bytes.Buffer
	col := New(Config{SysfsPath: root, CPU: true, CPUPower: true}, slog.New(slog.NewTextHandler(&logged, nil)))
	col.Collect()
	if err := col.Collect().Write(&out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "amdcpu_rapl_success 0\n") || !strings.Contains(out.String(), "amdcpu_scrape_errors 0\n") {
		t.Errorf("want rapl_success 0 and no scrape error:\n%s", out.String())
	}
	if n := strings.Count(logged.String(), "cannot read CPU package energy"); n != 1 {
		t.Errorf("warned %d times over 2 scrapes, want once", n)
	}
}
