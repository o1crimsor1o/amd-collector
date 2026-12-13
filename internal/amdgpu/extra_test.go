package amdgpu

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"
)

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// request_hw_ip.bin is a struct drm_amdgpu_info filled in C from the uapi header.
func TestEncodeInfoRequest(t *testing.T) {
	want := readFixture(t, "request_hw_ip.bin")
	got := make([]byte, infoRequestSize)
	encodeInfoRequest(got, 0x1122334455667788, sizeHWIPInfo, InfoHWIPInfo, 7, 0)
	if !bytes.Equal(got, want) {
		t.Errorf("request layout mismatch\n got % x\nwant % x", got, want)
	}
}

func TestDecodeDeviceInfo(t *testing.T) {
	b := readFixture(t, "dev_info.bin")
	if len(b) != sizeDeviceInfo {
		t.Fatalf("fixture is %d bytes, sizeDeviceInfo is %d: header changed?", len(b), sizeDeviceInfo)
	}
	got := decodeDeviceInfo(b)
	want := &DeviceInfo{
		DeviceID: 0x7550, ChipRev: 1, ExternalRev: 0x51, PCIRev: 0xc0, Family: 152,
		ShaderEngines: 4, ShaderArraysPerEngine: 2,
		MaxEngineClockKHz: 2970000, MaxMemoryClockKHz: 1258000,
		MinEngineClockKHz: 500000, MinMemoryClockKHz: 96000,
		ActiveCUs: 64, CUsPerShaderArray: 8, RBPipes: 16, TCCBlocks: 16,
		PCIeGen: 5, PCIeLanes: 16, VRAMType: 9, VRAMBitWidth: 256, WavefrontSize: 32,
		L0CacheKiB: 32, L1CacheKiB: 256, L2CacheKiB: 8192, InfinityCacheBytes: 64 << 20,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
	if FamilyName(got.Family) != "gc_12_0_0" || VRAMTypeName(got.VRAMType) != "gddr6" {
		t.Errorf("names: %s %s", FamilyName(got.Family), VRAMTypeName(got.VRAMType))
	}
}

func TestDecodeHWIPVBIOSMemory(t *testing.T) {
	ip := decodeHWIPInfo(readFixture(t, "hw_ip_gfx.bin"))
	if ip.Version() != "12.0.1" || ip.Rings != 1 || ip.Major != 12 {
		t.Errorf("hw ip: %+v version %s", ip, ip.Version())
	}
	if v := (HWIPInfo{Major: 8, Minor: 1}).Version(); v != "8.1" {
		t.Errorf("pre-discovery version = %s", v)
	}

	vb := decodeVBIOS(readFixture(t, "vbios.bin"))
	want := &VBIOSInfo{Name: "NAVI48 XTX D7550100 16GB", PartNumber: "113-D7550100-100",
		Version: "023.008.000.068.000001", Date: "2025/01/08 11:32"}
	if !reflect.DeepEqual(vb, want) {
		t.Errorf("vbios: %+v", vb)
	}

	mem := decodeMemory(readFixture(t, "memory.bin"))
	if mem.VRAM.Total != 17163091968 || mem.VRAM.MaxAllocation != 12821987328 ||
		mem.GTT.Usable != 33520877568 || mem.VisibleVRAM.Used != 4294967296 {
		t.Errorf("memory: %+v", mem)
	}
}

// The real ioctl path, minus a GPU: /dev/null rejects unknown ioctls with
// ENOTTY, which proves the request reaches the kernel and the error comes back.
func TestRenderNodeQuerySyscall(t *testing.T) {
	q, err := OpenRenderNode("/dev/null")
	if err != nil {
		t.Skip(err)
	}
	defer q.Close()
	err = q.Query(InfoDevInfo, make([]byte, sizeDeviceInfo))
	if !errors.Is(err, syscall.ENOTTY) {
		t.Errorf("err = %v, want ENOTTY", err)
	}
	if err := q.Query(InfoDevInfo, nil); err == nil {
		t.Error("empty buffer must be rejected before the syscall")
	}
}

func TestParsePowerProfiles(t *testing.T) {
	// SMU 14 format (smu_v14_0_2_get_power_profile_mode), abridged.
	smu14 := `PROFILE_INDEX(NAME) CLOCK_TYPE(NAME) FPS MinActiveFreqType MinActiveFreq BoosterFreqType BoosterFreq PD_Data_limit_c PD_Data_error_coeff PD_Data_error_rate_coeff
 0 BOOTUP_DEFAULT :
                    0(       GFXCLK)       0       5       1       0       4     800       1      12
                    1(         FCLK)       0       5       1       0       4     800       1      12
 1 3D_FULL_SCREEN*:
                    0(       GFXCLK)       1       5       1       0       4     800       1      12
 5 COMPUTE :
                    0(       GFXCLK)       0       5       1       0       4     800       1      12
`
	got, err := ParsePowerProfiles(smu14)
	if err != nil {
		t.Fatal(err)
	}
	want := []PowerProfile{{0, "BOOTUP_DEFAULT", false}, {1, "3D_FULL_SCREEN", true}, {5, "COMPUTE", false}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("smu14: %+v", got)
	}

	// Older powerplay/SMU 11 table with values on the same line.
	old := "NUM        MODE_NAME     BUSY_SET_POINT  FPS USE_RLC_BUSY MIN_ACTIVE_LEVEL\n" +
		"  0 BOOTUP_DEFAULT :             70      60          0              0\n" +
		"  1 3D_FULL_SCREEN*:             70      60          1              3\n"
	got, err = ParsePowerProfiles(old)
	if err != nil || len(got) != 2 || !got[1].Active || got[0].Active {
		t.Errorf("old format: %+v %v", got, err)
	}

	if _, err := ParsePowerProfiles("garbage\n"); err == nil {
		t.Error("want error when no profile lines are found")
	}
}

func TestReadFirmwareAndRAS(t *testing.T) {
	dev := t.TempDir()
	write := func(p, s string) {
		t.Helper()
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(dev, p)), 0o755))
		must(t, os.WriteFile(filepath.Join(dev, p), []byte(s), 0o644))
	}
	write("fw_version/smc_fw_version", "0x00685000\n")
	write("fw_version/mec_fw_version", "0x0000001b\n")
	write("ras/umc_err_count", "ue: 0\nce: 3\n")
	write("ras/gfx_err_count", "ue: 1\nce: 0\nde: 2\n")
	write("ras/features", "feature mask: 0x3\n")

	fws, err := ReadFirmware(dev)
	if err != nil || !reflect.DeepEqual(fws, []Firmware{{"mec", "0x0000001b"}, {"smc", "0x00685000"}}) {
		t.Errorf("firmware: %+v %v", fws, err)
	}

	ras, err := ReadRAS(dev)
	if err != nil {
		t.Fatal(err)
	}
	want := []RASCount{{"gfx", "ue", 1}, {"gfx", "ce", 0}, {"gfx", "de", 2}, {"umc", "ue", 0}, {"umc", "ce", 3}}
	if !reflect.DeepEqual(ras, want) {
		t.Errorf("ras: %+v", ras)
	}
}

func TestKFD(t *testing.T) {
	sys, proc := t.TempDir(), t.TempDir()
	write := func(root, p, s string) {
		t.Helper()
		must(t, os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755))
		must(t, os.WriteFile(filepath.Join(root, p), []byte(s), 0o644))
	}
	nodes := "class/kfd/kfd/topology/nodes/"
	write(sys, nodes+"0/gpu_id", "0\n") // CPU node
	write(sys, nodes+"0/properties", "cpu_cores_count 16\nlocation_id 0\n")
	write(sys, nodes+"1/gpu_id", "45678\n")
	// bus 0x03, device 0, function 0 -> location_id 0x300 = 768
	write(sys, nodes+"1/properties", "simd_count 128\nlocation_id 768\ndomain 0\ndrm_render_minor 128\n")

	// 2^32 + 45678: truncating to 32 bits would overwrite node 1's entry.
	write(sys, nodes+"2/gpu_id", "4295012974\n")
	write(sys, nodes+"2/properties", "location_id 2560\ndomain 0\n")

	p := "class/kfd/kfd/proc/4242/"
	write(sys, p+"pasid", "0\n")
	write(sys, p+"vram_45678", "2147483648\n")
	write(sys, p+"sdma_45678", "1500000\n")
	write(sys, p+"stats_45678/evicted_ms", "250\n")
	write(sys, p+"stats_45678/cu_occupancy", "48\n")
	write(sys, p+"counters_45678/faults", "10\n")
	write(sys, p+"counters_45678/page_in", "20\n")
	write(sys, p+"counters_45678/page_out", "30\n")
	write(proc, "4242/comm", "python3\n")

	topo, err := KFDTopology(sys)
	if err != nil || !reflect.DeepEqual(topo, map[uint32]string{45678: "0000:03:00.0"}) {
		t.Fatalf("topology: %v %v", topo, err)
	}

	got, err := ScanKFD(sys, proc, topo, func(string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	want := []KFDUsage{{
		PID: 4242, Comm: "python3", GPUID: 45678, PCIAddr: "0000:03:00.0",
		VRAMBytes: 2 << 30, HasSDMA: true, SDMAMicros: 1500000,
		HasEvicted: true, EvictedMs: 250, HasCUOccupancy: true, CUOccupancy: 48,
		HasCounters: true, Faults: 10, PageIn: 20, PageOut: 30,
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}

	// A suspended GPU must not have its hardware-backed attributes read.
	got, _ = ScanKFD(sys, proc, topo, func(string) bool { return false })
	if got[0].HasSDMA || got[0].HasCUOccupancy || !got[0].HasEvicted {
		t.Errorf("readHW=false still read hardware attributes: %+v", got[0])
	}
}
