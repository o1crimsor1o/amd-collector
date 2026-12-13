package amdcpu

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/o1crimsor1o/amd-collector/internal/amdgpu"
)

// writeTree creates files under a new temporary root and returns the root.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for path, content := range files {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// Only AMD's vendor ID is accepted; family and model are parsed as hex.
func TestIdentify(t *testing.T) {
	for _, tc := range []struct {
		modalias string
		want     Identity
		ok       bool
	}{
		{"cpu:type:x86,ven0002fam001Amod0044:feature:,0000,0001", Identity{26, 68}, true},
		{"cpu:type:x86,ven0000fam0006mod00B7:feature:,0000", Identity{}, false}, // Intel
		{"cpu:type:aarch64:feature:,0000", Identity{}, false},
		{"", Identity{}, false},
	} {
		root := writeTree(t, map[string]string{"devices/system/cpu/modalias": tc.modalias})
		if got, ok := Identify(root); got != tc.want || ok != tc.ok {
			t.Errorf("%q: got %+v, %v; want %+v, %v", tc.modalias, got, ok, tc.want, tc.ok)
		}
	}
	if _, ok := Identify(t.TempDir()); ok {
		t.Error("missing modalias: want false")
	}
}

// Other hwmon chips are ignored, and each reading names its PCI function.
func TestReadTemperatures(t *testing.T) {
	root := writeTree(t, map[string]string{
		"class/hwmon/hwmon0/name":                                  "nvme",
		"class/hwmon/hwmon0/temp1_input":                           "40000",
		"devices/pci0000:00/0000:00:18.3/hwmon/hwmon4/name":        "k10temp",
		"devices/pci0000:00/0000:00:18.3/hwmon/hwmon4/temp1_input": "57250",
		"devices/pci0000:00/0000:00:18.3/hwmon/hwmon4/temp1_label": "Tctl",
		"devices/pci0000:00/0000:00:18.3/hwmon/hwmon4/temp3_input": "46375",
		"devices/pci0000:00/0000:00:18.3/hwmon/hwmon4/temp3_label": "Tccd1",
	})
	dev := filepath.Join(root, "devices/pci0000:00/0000:00:18.3")
	for target, link := range map[string]string{
		filepath.Join(dev, "hwmon/hwmon4"): filepath.Join(root, "class/hwmon/hwmon4"),
		dev:                                filepath.Join(dev, "hwmon/hwmon4/device"),
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadTemperatures(root)
	want := []Temperature{{"0000:00:18.3", "tctl", 57250}, {"0000:00:18.3", "tccd1", 46375}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
}

// Kernels without preferred-core support, or without amd_pstate, aren't errors
// the collector should count.
func TestReadPState(t *testing.T) {
	got, err := ReadPState(writeTree(t, map[string]string{"devices/system/cpu/amd_pstate/status": "passive"}))
	if err != nil || got != (PState{Mode: "passive"}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := ReadPState(t.TempDir()); !amdgpu.IsAbsent(err) {
		t.Errorf("no driver: got %v, want an absent error", err)
	}
}

// CPUs sort numerically, and one with neither attribute is left out.
func TestReadCorePolicies(t *testing.T) {
	const cpu = "devices/system/cpu/"
	got, err := ReadCorePolicies(writeTree(t, map[string]string{
		cpu + "cpu10/cpufreq/energy_performance_preference": "power",
		cpu + "cpu2/cpufreq/energy_performance_preference":  "performance",
		cpu + "cpu2/cpufreq/amd_pstate_prefcore_ranking":    "196",
		cpu + "cpu3/cpufreq/scaling_driver":                 "acpi-cpufreq",
	}))
	want := []CorePolicy{{2, "performance", 196, true}, {10, "power", 0, false}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
}

// The mode is found whatever the ACPI instance is called.
func TestReadVCacheMode(t *testing.T) {
	got, err := ReadVCacheMode(writeTree(t, map[string]string{
		"bus/platform/drivers/amd_x3d_vcache/AMDI0101:00/amd_x3d_mode": "cache",
	}))
	if err != nil || got != "cache" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := ReadVCacheMode(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no switch: got %v, want ErrNotExist", err)
	}
}

// The core subzone covers a single core on AMD, so it must not be reported.
func TestReadPackageEnergy(t *testing.T) {
	files := map[string]string{
		"class/powercap/intel-rapl:0/name":        "package-0",
		"class/powercap/intel-rapl:0/energy_uj":   "1500000",
		"class/powercap/intel-rapl:0:0/name":      "core",
		"class/powercap/intel-rapl:0:0/energy_uj": "99",
	}
	root := writeTree(t, files)
	got, err := ReadPackageEnergy(root)
	if want := []PackageEnergy{{"0", 1500000}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
	if _, err := ReadPackageEnergy(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("no zones: got %v, want ErrNotExist", err)
	}
	if os.Geteuid() == 0 {
		return // root ignores file modes
	}
	if err := os.Chmod(filepath.Join(root, "class/powercap/intel-rapl:0/energy_uj"), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadPackageEnergy(root); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("unreadable counter: got %v, want ErrPermission", err)
	}
}
