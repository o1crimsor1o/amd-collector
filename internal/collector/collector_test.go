package collector

import (
	"bytes"
	"encoding/binary"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"

	"github.com/o1crimsor1o/amd-collector/internal/amdgpu"
)

// buildFakeSysfs creates a sysfs tree with one active RX 9070 XT-like card
// (card1), one runtime-suspended amdgpu card (card2), an Intel iGPU (card0),
// a connector (card1-DP-1) and a render node, which must be ignored.
//
// Set FAKE_SYSFS_DIR=/some/dir to also write the tree there, e.g. to run the
// binary by hand with --path.sysfs=/some/dir.
func buildFakeSysfs(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if d := os.Getenv("FAKE_SYSFS_DIR"); d != "" {
		root = d
	}

	write := func(path, content string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, path string) {
		t.Helper()
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		os.Remove(full)
		if err := os.Symlink(target, full); err != nil {
			t.Fatal(err)
		}
	}

	card := func(name, pci, driver string) string {
		devPath := "devices/pci0000:00/0000:00:01.1/" + pci
		link("../../../"+devPath, "class/drm/"+name+"/device")
		link("../../../bus/pci/drivers/"+driver, devPath+"/driver")
		return devPath
	}

	card("card0", "0000:00:02.0", "i915")
	write("class/drm/card1-DP-1/status", "connected\n")
	write("class/drm/renderD128/dev", "226:128\n")

	d := card("card1", "0000:03:00.0", "amdgpu")
	for f, v := range map[string]string{
		"vendor": "0x1002", "device": "0x7550", "revision": "0xc0",
		"subsystem_vendor": "0x1da2", "subsystem_device": "0xe490",
		"vbios_version": "113-D7550100-100", "unique_id": "abcd1234",
		"power/runtime_status":              "active",
		"power_dpm_force_performance_level": "auto",
		"gpu_busy_percent":                  "97",
		"mem_busy_percent":                  "41",
		"mem_info_vram_total":               "17163091968",
		"mem_info_vram_used":                "4294967296",
		"mem_info_vis_vram_total":           "17163091968",
		"mem_info_vis_vram_used":            "4000000000",
		"mem_info_gtt_total":                "33554432000",
		"mem_info_gtt_used":                 "123456789",
		"current_link_speed":                "16.0 GT/s PCIe",
		"current_link_width":                "16",
		"max_link_speed":                    "32.0 GT/s PCIe",
		"max_link_width":                    "16",
		"pp_dpm_sclk":                       "0: 500Mhz\n1: 2970Mhz *\n2: 3100Mhz\n",
		"pp_dpm_mclk":                       "0: 96Mhz\n1: 456Mhz\n2: 1258Mhz *\n",
		"hwmon/hwmon4/name":                 "amdgpu",
		"hwmon/hwmon4/temp1_input":          "52000",
		"hwmon/hwmon4/temp1_label":          "edge",
		"hwmon/hwmon4/temp2_input":          "71000",
		"hwmon/hwmon4/temp2_label":          "junction",
		"hwmon/hwmon4/temp2_crit":           "110000",
		"hwmon/hwmon4/temp3_input":          "64000",
		"hwmon/hwmon4/temp3_label":          "mem",
		"hwmon/hwmon4/power1_input":         "302000000",
		"hwmon/hwmon4/power1_label":         "PPT",
		"hwmon/hwmon4/power1_cap":           "304000000",
		"hwmon/hwmon4/power1_cap_max":       "334000000",
		"hwmon/hwmon4/power1_cap_default":   "304000000",
		"hwmon/hwmon4/fan1_input":           "1450",
		"hwmon/hwmon4/fan1_max":             "3300",
		"hwmon/hwmon4/pwm1":                 "90",
		"hwmon/hwmon4/freq1_input":          "2970000000",
		"hwmon/hwmon4/freq1_label":          "sclk",
		"hwmon/hwmon4/freq2_input":          "1258000000",
		"hwmon/hwmon4/freq2_label":          "mclk",
		"hwmon/hwmon4/in0_input":            "1050",
		"hwmon/hwmon4/in0_label":            "vddgfx",
		"fw_version/smc_fw_version":         "0x00685000",
		"fw_version/mec_fw_version":         "0x0000001b",
		"pcie_replay_count":                 "3",
		"pp_power_profile_mode": " 0 BOOTUP_DEFAULT :\n                    0(       GFXCLK)       0       5\n" +
			" 1 3D_FULL_SCREEN*:\n                    0(       GFXCLK)       1       5\n 5 COMPUTE :\n",
		"ras/umc_err_count":    "ue: 0\nce: 2",
		"product_name":         "AMD Radeon RX 9070 XT",
		"mem_info_vram_vendor": "samsung",
		"drm/renderD128/dev":   "226:128",
	} {
		write(filepath.Join(d, f), v+"\n")
	}
	blob, err := os.ReadFile("../amdgpu/testdata/gpu_metrics_v1_3.bin")
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(d, "gpu_metrics"), string(blob))

	d2 := card("card2", "0000:0a:00.0", "amdgpu")
	write(filepath.Join(d2, "vendor"), "0x1002\n")
	write(filepath.Join(d2, "power/runtime_status"), "suspended\n")
	write(filepath.Join(d2, "gpu_busy_percent"), "0\n") // must NOT be read
	write(filepath.Join(d2, "drm/renderD129/dev"), "226:129\n")

	// KFD: one compute process on card1 (bus 03 -> location_id 0x300 = 768).
	write("class/kfd/kfd/topology/nodes/1/gpu_id", "45678\n")
	write("class/kfd/kfd/topology/nodes/1/properties", "location_id 768\ndomain 0\n")
	write("class/kfd/kfd/proc/4242/vram_45678", "2147483648\n")
	write("class/kfd/kfd/proc/4242/sdma_45678", "1500000\n")
	write("class/kfd/kfd/proc/4242/stats_45678/evicted_ms", "250\n")
	write("class/kfd/kfd/proc/4242/stats_45678/cu_occupancy", "48\n")
	write("proc/4242/comm", "python3\n")

	return root
}

// fakeDevice answers AMDGPU_INFO queries from the C-generated fixtures.
type fakeDevice struct{ t *testing.T }

func (f fakeDevice) fixture(name string) []byte {
	b, err := os.ReadFile(filepath.Join("..", "amdgpu", "testdata", name))
	if err != nil {
		f.t.Fatal(err)
	}
	return b
}

func (f fakeDevice) Query(query uint32, out []byte, args ...uint32) error {
	put := func(b []byte) error { copy(out, b); return nil }
	ne := binary.NativeEndian
	switch query {
	case amdgpu.InfoDevInfo:
		return put(f.fixture("dev_info.bin"))
	case amdgpu.InfoHWIPCount:
		n := uint32(0)
		if args[0] == 0 || args[0] == 1 || args[0] == 7 { // gfx, compute, vcn_enc
			n = 1
		}
		ne.PutUint32(out, n)
		return nil
	case amdgpu.InfoHWIPInfo:
		return put(f.fixture("hw_ip_gfx.bin"))
	case amdgpu.InfoVBIOS:
		return put(f.fixture("vbios.bin"))
	case amdgpu.InfoMemory:
		return put(f.fixture("memory.bin"))
	case amdgpu.InfoVRAMLostCounter:
		ne.PutUint32(out, 2)
		return nil
	case amdgpu.InfoNumEvictions:
		ne.PutUint64(out, 17)
		return nil
	case amdgpu.InfoNumBytesMoved:
		ne.PutUint64(out, 1<<30)
		return nil
	case amdgpu.InfoNumVRAMCPUPageFault:
		ne.PutUint64(out, 5)
		return nil
	case amdgpu.InfoRASEnabledFeatures:
		ne.PutUint64(out, 0) // consumer card: no RAS
		return nil
	}
	return syscall.EINVAL
}

func (fakeDevice) Close() error { return nil }

func scrapeText(t *testing.T, cfg Config) string {
	t.Helper()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	set := New(cfg, log).Collect()
	if set.Duplicates != 0 {
		t.Errorf("%d duplicate series", set.Duplicates)
	}
	var buf bytes.Buffer
	if err := set.Write(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.String()
}

func TestCollect(t *testing.T) {
	root := buildFakeSysfs(t)
	var opened []string
	out := scrapeText(t, Config{
		Version: "test", SysfsPath: root, ProcfsPath: filepath.Join(root, "proc"), DevPath: "/fakedev",
		GPUMetrics: true, DPM: true, Ioctl: true, KFD: true, PowerProfile: true,
		OpenDevice: func(path string) (amdgpu.InfoQuerier, error) {
			opened = append(opened, path)
			return fakeDevice{t}, nil
		},
	})
	if len(opened) != 1 || opened[0] != "/fakedev/dri/renderD128" {
		t.Errorf("opened %v; want only card1's render node (card2 is suspended)", opened)
	}

	const c1 = `card="card1",pci="0000:03:00.0"`
	want := []string{
		`amdgpu_cards 2`,
		`amdgpu_discovery_success 1`,
		`amdgpu_card_info{` + c1 + `,vendor_id="0x1002",device_id="0x7550",revision="0xc0",subsystem_vendor_id="0x1da2",subsystem_device_id="0xe490",vbios_version="113-D7550100-100",unique_id="abcd1234",product_name="AMD Radeon RX 9070 XT",product_number="",serial_number="",vram_vendor="samsung"} 1`,
		`amdgpu_runtime_suspended{` + c1 + `} 0`,
		`amdgpu_performance_level{` + c1 + `,level="auto"} 1`,
		`amdgpu_gpu_busy_ratio{` + c1 + `} 0.97`,
		`amdgpu_memory_busy_ratio{` + c1 + `} 0.41`,
		`amdgpu_memory_total_bytes{` + c1 + `,pool="vram"} 1.7163091968e+10`,
		`amdgpu_memory_used_bytes{` + c1 + `,pool="gtt"} 1.23456789e+08`,
		`amdgpu_pcie_link_speed_gts{` + c1 + `} 16`,
		`amdgpu_pcie_link_max_speed_gts{` + c1 + `} 32`,
		`amdgpu_temperature_celsius{` + c1 + `,sensor="junction"} 71`,
		`amdgpu_temperature_critical_celsius{` + c1 + `,sensor="junction"} 110`,
		`amdgpu_power_watts{` + c1 + `,sensor="ppt"} 302`,
		`amdgpu_power_cap_max_watts{` + c1 + `,sensor="ppt"} 334`,
		`amdgpu_fan_speed_rpm{` + c1 + `,fan="fan1"} 1450`,
		`amdgpu_clock_hz{` + c1 + `,clock="sclk"} 2.97e+09`,
		`amdgpu_voltage_volts{` + c1 + `,rail="vddgfx"} 1.05`,
		`amdgpu_dpm_current_level{` + c1 + `,clock="sclk"} 1`,
		`amdgpu_dpm_current_clock_hz{` + c1 + `,clock="mclk"} 1.258e+09`,
		`amdgpu_dpm_max_clock_hz{` + c1 + `,clock="sclk"} 3.1e+09`,
		`amdgpu_dpm_levels{` + c1 + `,clock="sclk"} 3`,
		`amdgpu_smu_metrics_info{` + c1 + `,format_revision="1",content_revision="3"} 1`,
		`amdgpu_smu_temperature_celsius{` + c1 + `,sensor="hotspot"} 71`,
		`amdgpu_smu_activity_ratio{` + c1 + `,block="gfx"} 0.97`,
		`amdgpu_smu_activity_ratio{` + c1 + `,block="umc"} 0.41`,
		`amdgpu_smu_socket_power_watts{` + c1 + `} 302`,
		`amdgpu_smu_clock_hz{` + c1 + `,clock="gfx",kind="current"} 2.97e+09`,
		`amdgpu_smu_pcie_link_speed_gts{` + c1 + `} 16`,
		`amdgpu_smu_voltage_volts{` + c1 + `,rail="mem"} 1.35`,
		`amdgpu_smu_throttle_active{` + c1 + `,reason="ppt0"} 1`,
		`amdgpu_smu_throttle_active{` + c1 + `,reason="temp_hotspot"} 1`,
		`amdgpu_smu_throttle_active{` + c1 + `,reason="temp_edge"} 0`,
		`amdgpu_scrape_errors{` + c1 + `} 0`,
		// extra sysfs
		`amdgpu_firmware_info{` + c1 + `,firmware="smc",version="0x00685000"} 1`,
		`amdgpu_pcie_replays_total{` + c1 + `} 3`,
		`amdgpu_power_profile_active{` + c1 + `,profile="3d_full_screen"} 1`,
		`amdgpu_power_profile_active{` + c1 + `,profile="compute"} 0`,
		`amdgpu_ras_errors_total{` + c1 + `,block="umc",type="ce"} 2`,
		// AMDGPU_INFO ioctl
		`amdgpu_ioctl_success{` + c1 + `} 1`,
		`amdgpu_device_info{` + c1 + `,family="gc_12_0_0",gfx_version="12.0.1",vram_type="gddr6",chip_rev="1",external_rev="0x51"} 1`,
		`amdgpu_compute_units{` + c1 + `} 64`,
		`amdgpu_vram_bus_width_bits{` + c1 + `} 256`,
		`amdgpu_device_max_clock_hz{` + c1 + `,clock="sclk"} 2.97e+09`,
		`amdgpu_cache_bytes{` + c1 + `,level="l2"} 8.388608e+06`,
		`amdgpu_cache_bytes{` + c1 + `,level="infinity"} 6.7108864e+07`,
		`amdgpu_pcie_supported_generation{` + c1 + `} 5`,
		`amdgpu_ip_info{` + c1 + `,ip="gfx",version="12.0.1"} 1`,
		`amdgpu_ip_instances{` + c1 + `,ip="vcn_enc"} 1`,
		`amdgpu_vbios_info{` + c1 + `,name="NAVI48 XTX D7550100 16GB",part_number="113-D7550100-100",version="023.008.000.068.000001",date="2025/01/08 11:32"} 1`,
		`amdgpu_memory_max_allocation_bytes{` + c1 + `,pool="vram"} 1.2821987328e+10`,
		`amdgpu_vram_lost_total{` + c1 + `} 2`,
		`amdgpu_buffer_evictions_total{` + c1 + `} 17`,
		`amdgpu_buffer_moved_bytes_total{` + c1 + `} 1.073741824e+09`,
		`amdgpu_vram_cpu_page_faults_total{` + c1 + `} 5`,
		// KFD
		`amdgpu_kfd_process_vram_bytes{` + c1 + `,pid="4242",comm="python3"} 2.147483648e+09`,
		`amdgpu_kfd_process_sdma_seconds_total{` + c1 + `,pid="4242",comm="python3"} 1.5`,
		`amdgpu_kfd_process_evicted_seconds_total{` + c1 + `,pid="4242",comm="python3"} 0.25`,
		`amdgpu_kfd_process_cu_occupancy{` + c1 + `,pid="4242",comm="python3"} 48`,
		`amdgpu_runtime_suspended{card="card2",pci="0000:0a:00.0"} 1`,
	}
	for _, w := range want {
		if !strings.Contains(out, w+"\n") {
			t.Errorf("missing line:\n  %s", w)
		}
	}

	for _, bad := range []string{
		`card="card0"`,                         // i915
		`card1-DP-1`,                           // connector
		`renderD128`,                           // render node
		`amdgpu_smu_energy`,                    // energy accumulator left as 0xFF..FF
		`amdgpu_gpu_busy_ratio{card="card2"`,   // suspended card must not be woken
		`amdgpu_ip_info{` + c1 + `,ip="dma"`,   // count 0 -> not reported
		`amdgpu_ras_feature_enabled`,           // mask 0 -> no series
		`amdgpu_kfd_process_page_faults_total`, // no counters_ dir in the fake tree
	} {
		if strings.Contains(out, bad) {
			t.Errorf("output must not contain %q", bad)
		}
	}
	if t.Failed() {
		t.Log(out)
	}
	lintExposition(t, out)
}

func TestCollectWakeSuspended(t *testing.T) {
	root := buildFakeSysfs(t)
	out := scrapeText(t, Config{SysfsPath: root, WakeSuspended: true})
	if !strings.Contains(out, `amdgpu_gpu_busy_ratio{card="card2",pci="0000:0a:00.0"} 0`+"\n") {
		t.Error("with WakeSuspended the suspended card should be read")
	}
}

func TestCollectIoctlOpenFails(t *testing.T) {
	root := buildFakeSysfs(t)
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	col := New(Config{SysfsPath: root, Ioctl: true,
		OpenDevice: func(string) (amdgpu.InfoQuerier, error) { return nil, syscall.EACCES },
	}, log)
	for i := 0; i < 3; i++ {
		col.Collect()
	}
	var out bytes.Buffer
	col.Collect().Write(&out)
	if !strings.Contains(out.String(), `amdgpu_ioctl_success{card="card1",pci="0000:03:00.0"} 0`) {
		t.Error("want ioctl_success 0")
	}
	if strings.Contains(out.String(), `amdgpu_scrape_errors{card="card1",pci="0000:03:00.0"} 1`) {
		t.Error("an unopenable render node is reported by ioctl_success, not as a scrape error")
	}
	if n := strings.Count(buf.String(), "cannot open render node"); n != 1 {
		t.Errorf("warned %d times over 4 scrapes, want once", n)
	}
}

// lostDevice opens but refuses every query, like a GPU that fell off the bus.
type lostDevice struct{}

// Query always fails with ENODEV.
func (lostDevice) Query(uint32, []byte, ...uint32) error { return syscall.ENODEV }

// Close does nothing.
func (lostDevice) Close() error { return nil }

// ioctl_success must be 0 when the node opens but queries fail: ENODEV isn't
// counted as a scrape error, so nothing else would show it.
func TestCollectIoctlQueriesFail(t *testing.T) {
	out := scrapeText(t, Config{SysfsPath: buildFakeSysfs(t), Ioctl: true,
		OpenDevice: func(string) (amdgpu.InfoQuerier, error) { return lostDevice{}, nil }})
	if !strings.Contains(out, `amdgpu_ioctl_success{card="card1",pci="0000:03:00.0"} 0`+"\n") {
		t.Error("want ioctl_success 0")
	}
}

// Across scrapes, closing a DRM client must not lower the engine counter, and
// memory regions that are all zero are left out except vram and gtt.
func TestCollectFdinfo(t *testing.T) {
	root := buildFakeSysfs(t)
	proc := filepath.Join(root, "proc")
	dir := filepath.Join(proc, "77")
	for _, d := range []string{"fd", "fdinfo"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("comm", "game\n")
	write("stat", "77 (a) b) S"+strings.Repeat(" 1", 18)+" 5000 1\n")
	for fd, ns := range map[string]string{"3": "4000000000", "4": "1000000000"} {
		if err := os.Symlink("/dev/dri/renderD128", filepath.Join(dir, "fd", fd)); err != nil {
			t.Fatal(err)
		}
		write("fdinfo/"+fd, "drm-driver:\tamdgpu\ndrm-client-id:\t"+fd+"\ndrm-pdev:\t0000:03:00.0\n"+
			"drm-engine-gfx:\t"+ns+" ns\ndrm-total-vram:\t0\ndrm-total-gds:\t0\ndrm-total-cpu:\t4 KiB\n")
	}

	col := New(Config{SysfsPath: root, ProcfsPath: proc, Fdinfo: true}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	scrape := func() string {
		t.Helper()
		var buf bytes.Buffer
		if err := col.Collect().Write(&buf); err != nil {
			t.Fatal(err)
		}
		return buf.String()
	}
	const id = `card="card1",pci="0000:03:00.0",pid="77",comm="game"`
	engine := `amdgpu_process_engine_seconds_total{` + id + `,engine="gfx"} 5` + "\n"
	out := scrape()
	for _, w := range []string{engine, id + `,region="vram",kind="total"} 0`, id + `,region="cpu",kind="total"} 8192`} {
		if !strings.Contains(out, w) {
			t.Errorf("missing %s in:\n%s", w, out)
		}
	}
	if strings.Contains(out, `region="gds"`) {
		t.Error("all-zero gds region should be omitted")
	}
	if err := os.Remove(filepath.Join(dir, "fd", "4")); err != nil {
		t.Fatal(err)
	}
	if out := scrape(); !strings.Contains(out, engine) {
		t.Errorf("engine counter changed after a client closed:\n%s", out)
	}
}

func TestProcessLimitAndSerial(t *testing.T) {
	root := buildFakeSysfs(t)
	add := func(pid, vram string) {
		dir := filepath.Join(root, "class/kfd/kfd/proc", pid)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "vram_45678"), []byte(vram+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	add("5001", "1000") // smallest, must be the one dropped
	add("5002", "9999999999")
	dev := filepath.Join(root, "devices/pci0000:00/0000:00:01.1/0000:03:00.0")
	if err := os.WriteFile(filepath.Join(dev, "serial_number"), []byte("SN-12345\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := Config{SysfsPath: root, ProcfsPath: filepath.Join(root, "proc"), KFD: true, ProcessLimit: 2}
	out := scrapeText(t, cfg)
	if !strings.Contains(out, `amdgpu_process_series_dropped{collector="kfd"} 1`+"\n") {
		t.Error("want one dropped kfd process")
	}
	if strings.Contains(out, `pid="5001"`) || !strings.Contains(out, `pid="5002"`) || !strings.Contains(out, `pid="4242"`) {
		t.Errorf("limit must keep the largest processes:\n%s", out)
	}
	if strings.Contains(out, "SN-12345") {
		t.Error("serial number must be off by default")
	}
	lintExposition(t, out)

	cfg.SerialNumber, cfg.ProcessLimit = true, 0
	out = scrapeText(t, cfg)
	if !strings.Contains(out, `serial_number="SN-12345"`) || !strings.Contains(out, `amdgpu_process_series_dropped{collector="kfd"} 0`) {
		t.Error("serial flag or unlimited process limit not honoured")
	}
}

func TestCollectNoCards(t *testing.T) {
	out := scrapeText(t, Config{SysfsPath: t.TempDir()})
	if !strings.Contains(out, "amdgpu_discovery_success 0\n") || !strings.Contains(out, "amdgpu_cards 0\n") {
		t.Errorf("unexpected output:\n%s", out)
	}
	lintExposition(t, out)
}

var (
	metricNameRe = regexp.MustCompile(`^[a-zA-Z_:][a-zA-Z0-9_:]*$`)
	sampleRe     = regexp.MustCompile(`^([a-zA-Z_:][a-zA-Z0-9_:]*)(\{[^}]*\})? (\S+)$`)
)

// lintExposition checks the text format and the naming rules Prometheus'
// promlint enforces that matter here: counters end in _total, units are base
// units, every sample belongs to the family declared just above it.
func lintExposition(t *testing.T, out string) {
	t.Helper()
	var family, typ string
	for i, line := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
		switch {
		case strings.HasPrefix(line, "# HELP "):
			family = strings.Fields(line)[2]
			if !metricNameRe.MatchString(family) {
				t.Errorf("line %d: bad metric name %q", i+1, family)
			}
		case strings.HasPrefix(line, "# TYPE "):
			f := strings.Fields(line)
			if f[2] != family {
				t.Errorf("line %d: TYPE for %q follows HELP for %q", i+1, f[2], family)
			}
			typ = f[3]
			if typ == "counter" && !strings.HasSuffix(family, "_total") {
				t.Errorf("counter %q should end in _total", family)
			}
			if typ != "counter" && strings.HasSuffix(family, "_total") {
				t.Errorf("non-counter %q should not end in _total", family)
			}
			for _, u := range []string{"_celsius_milli", "_milliwatts", "_mhz", "_percent", "_millivolts"} {
				if strings.Contains(family, u) {
					t.Errorf("%q: use base units", family)
				}
			}
		default:
			m := sampleRe.FindStringSubmatch(line)
			if m == nil {
				t.Errorf("line %d: malformed sample %q", i+1, line)
				continue
			}
			if m[1] != family {
				t.Errorf("line %d: sample %q under family %q", i+1, m[1], family)
			}
		}
	}
}
