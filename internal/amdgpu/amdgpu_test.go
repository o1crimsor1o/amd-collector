package amdgpu

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// testdata/gpu_metrics_v1_3.bin was written by a C program that fills the
// kernel's own struct gpu_metrics_v1_3 (copied from kgd_pp_interface.h), so
// this test checks the Go offsets against the real C layout.
func TestDecodeGPUMetricsV13(t *testing.T) {
	raw, err := os.ReadFile("testdata/gpu_metrics_v1_3.bin")
	if err != nil {
		t.Fatal(err)
	}
	m, err := DecodeGPUMetrics(raw)
	if err != nil {
		t.Fatal(err)
	}

	checks := []struct {
		name      string
		got, want uint64
	}{
		{"size", uint64(m.StructureSize), 120},
		{"edge", uint64(m.TemperatureEdge), 52},
		{"hotspot", uint64(m.TemperatureHotspot), 71},
		{"mem", uint64(m.TemperatureMem), 64},
		{"vrmem", uint64(m.TemperatureVRMem), 48},
		{"gfx activity", uint64(m.AverageGfxActivity), 97},
		{"umc activity", uint64(m.AverageUMCActivity), 41},
		{"mm activity", uint64(m.AverageMMActivity), 3},
		{"power", uint64(m.AverageSocketPower), 302},
		{"energy (unset)", m.EnergyAccumulator, NA64},
		{"sys clock", m.SystemClockCounter, 123456789012},
		{"avg gfxclk", uint64(m.AverageClockMHz[0]), 2970},
		{"avg uclk", uint64(m.AverageClockMHz[2]), 1258},
		{"cur socclk", uint64(m.CurrentClockMHz[1]), 1200},
		{"cur dclk1", uint64(m.CurrentClockMHz[6]), 29},
		{"throttle", uint64(m.ThrottleStatus), 1},
		{"fan", uint64(m.FanRPM), 1450},
		{"pcie width", uint64(m.PCIeLinkWidth), 16},
		{"pcie speed", uint64(m.PCIeLinkSpeed), 160},
		{"gfx acc (unset)", uint64(m.GfxActivityAcc), NA32},
		{"vgfx", uint64(m.VoltageGfxMV), 1050},
		{"vsoc", uint64(m.VoltageSocMV), 800},
		{"vmem", uint64(m.VoltageMemMV), 1350},
		{"indep throttle", m.IndepThrottleStatus, 1<<0 | 1<<36},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
	if !m.HasV13 || !m.HasFirmwareTimestamp {
		t.Errorf("HasV13=%v HasFirmwareTimestamp=%v, want both true", m.HasV13, m.HasFirmwareTimestamp)
	}
}

func TestDecodeGPUMetricsV11Truncated(t *testing.T) {
	raw, err := os.ReadFile("testdata/gpu_metrics_v1_3.bin")
	if err != nil {
		t.Fatal(err)
	}
	b := append([]byte(nil), raw[:96]...)
	b[0], b[1], b[3] = 96, 0, 1 // structure_size=96 (little endian), content_revision=1
	m, err := DecodeGPUMetrics(b)
	if err != nil {
		t.Fatal(err)
	}
	if m.HasV13 || m.HasFirmwareTimestamp {
		t.Error("v1.1 table must not report v1.2/v1.3 fields")
	}
	if m.FanRPM != 1450 {
		t.Errorf("fan = %d", m.FanRPM)
	}
}

func TestDecodeGPUMetricsRejects(t *testing.T) {
	for _, tc := range []struct {
		name string
		b    []byte
	}{
		{"apu v2.1", []byte{120, 0, 2, 1}},
		{"mi300 v1.4", []byte{120, 0, 1, 4}},
		{"v1.0", []byte{120, 0, 1, 0}},
	} {
		if _, err := DecodeGPUMetrics(tc.b); !errors.Is(err, ErrUnsupportedMetrics) {
			t.Errorf("%s: err = %v, want ErrUnsupportedMetrics", tc.name, err)
		}
	}
	if _, err := DecodeGPUMetrics([]byte{1, 0}); err == nil {
		t.Error("short read: want error")
	}
	// Header says v1.3 but the read is cut short.
	if _, err := DecodeGPUMetrics(append([]byte{120, 0, 1, 3}, make([]byte, 40)...)); err == nil {
		t.Error("truncated v1.3: want error")
	}
}

func TestParseDPM(t *testing.T) {
	got, err := ParseDPM("S: 19Mhz\n0: 500Mhz\n1: 1200Mhz *\n2: 2970Mhz\n")
	if err != nil {
		t.Fatal(err)
	}
	want := []DPMLevel{{-1, 19, false}, {0, 500, false}, {1, 1200, true}, {2, 2970, false}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if _, err := ParseDPM("0: 2.5GT/s, x16 *"); err == nil {
		t.Error("pp_dpm_pcie format: want error")
	}
}

// The maximum must come from the table's ends: an inner line can be the live
// clock, boosted past the listed maximum (seen on an RX 9070 XT).
func TestMaxDPMClock(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		want       uint64
		ok         bool
	}{
		{"boosting past the maximum", "0: 500Mhz\n1: 3243Mhz *\n2: 2520Mhz\n", 2520, true},
		{"top level active", "0: 96Mhz\n1: 456Mhz\n2: 1258Mhz *\n", 1258, true},
		{"descending table", "0: 2400Mhz *\n1: 1200Mhz\n2: 800Mhz\n", 2400, true},
		{"single level", "0: 1200Mhz *\n", 1200, true},
		{"deep sleep only", "S: 19Mhz *\n", 0, false},
		{"empty", "", 0, false},
	} {
		levels, err := ParseDPM(tc.text)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if got, ok := MaxDPMClock(levels); got != tc.want || ok != tc.ok {
			t.Errorf("%s: got %d, %v; want %d, %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]uint64{"42": 42, "3 KiB": 3 << 10, "2 MiB": 2 << 20, "1 GiB": 1 << 30} {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := parseSize("3 TB"); err == nil {
		t.Error("want error for unknown unit")
	}
	if _, err := parseSize("18446744073709551615 GiB"); err == nil {
		t.Error("want error on overflow, not a wrapped value")
	}
}

func TestScanFdinfo(t *testing.T) {
	proc := t.TempDir()
	fdinfo := "pos:\t0\nflags:\t02100002\ndrm-driver:\tamdgpu\ndrm-client-id:\t%s\n" +
		"drm-pdev:\t0000:03:00.0\ndrm-memory-vram:\t1024 KiB\ndrm-total-gtt:\t2 MiB\n" +
		"drm-engine-gfx:\t%s ns\ndrm-engine-capacity-gfx:\t2\n"
	mkProc(t, proc, "100", "game", map[string]string{
		"5": "/dev/dri/renderD128", // client 7
		"6": "/dev/dri/renderD128", // dup of client 7, must not double count
		"7": "/dev/dri/card1",      // client 8
		"8": "/home/x/file",        // not a GPU fd
	}, map[string]string{
		"5": fmt.Sprintf(fdinfo, "7", "1000"),
		"6": fmt.Sprintf(fdinfo, "7", "1000"),
		"7": fmt.Sprintf(fdinfo, "8", "500"),
	})

	clients, err := ScanFdinfo(proc)
	if err != nil {
		t.Fatal(err)
	}
	if len(clients) != 1 {
		t.Fatalf("got %d clients, want 1: %+v", len(clients), clients)
	}
	c := clients[0]
	if c.PID != 100 || c.Comm != "game" || c.PDev != "0000:03:00.0" {
		t.Errorf("identity: %+v", c)
	}
	if c.Engine["gfx"] != 1500 {
		t.Errorf("gfx ns = %d, want 1500", c.Engine["gfx"])
	}
	if _, ok := c.Engine["capacity-gfx"]; ok {
		t.Error("capacity must not be parsed as an engine")
	}
	if got := c.Memory[MemKey{"memory", "vram"}]; got != 2*1024*1024 {
		t.Errorf("vram = %d", got)
	}
	if got := c.Memory[MemKey{"total", "gtt"}]; got != 4<<20 {
		t.Errorf("gtt total = %d", got)
	}
}

// With only CAP_SYS_PTRACE, another user's fd directory is unreadable but its
// fdinfo isn't; the process must still be found, and non-DRM fds ignored.
func TestScanFdinfoWithoutFdAccess(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores file modes")
	}
	proc := t.TempDir()
	mkProc(t, proc, "100", "game", map[string]string{
		"5": "/dev/dri/renderD128",
		"8": "/home/x/file",
	}, map[string]string{
		"5": "drm-driver:\tamdgpu\ndrm-client-id:\t7\ndrm-pdev:\t0000:03:00.0\ndrm-engine-gfx:\t1000 ns\n",
		"8": "pos:\t0\nflags:\t02100002\n",
	})
	fd := filepath.Join(proc, "100", "fd")
	must(t, os.Chmod(fd, 0))
	t.Cleanup(func() { must(t, os.Chmod(fd, 0o755)) })

	clients, err := ScanFdinfo(proc)
	if err != nil {
		t.Fatal(err)
	}
	if len(clients) != 1 || clients[0].Comm != "game" || clients[0].Engine["gfx"] != 1000 {
		t.Errorf("got %+v, want one client \"game\" with 1000 ns", clients)
	}
}

func mkProc(t *testing.T, proc, pid, comm string, fds, infos map[string]string) {
	t.Helper()
	dir := filepath.Join(proc, pid)
	must(t, os.MkdirAll(filepath.Join(dir, "fd"), 0o755))
	must(t, os.MkdirAll(filepath.Join(dir, "fdinfo"), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "comm"), []byte(comm+"\n"), 0o644))
	for fd, target := range fds {
		must(t, os.Symlink(target, filepath.Join(dir, "fd", fd)))
	}
	for fd, info := range infos {
		must(t, os.WriteFile(filepath.Join(dir, "fdinfo", fd), []byte(info), 0o644))
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
