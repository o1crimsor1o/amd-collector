package amdgpu

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrUnsupportedMetrics means gpu_metrics uses a layout this decoder does not know.
var ErrUnsupportedMetrics = errors.New("unsupported gpu_metrics revision")

// Values the kernel leaves in fields the SMU firmware did not fill in:
// smu_cmn_init_soft_gpu_metrics() memsets the whole table to 0xFF first.
const (
	NA16 = 0xFFFF
	NA32 = 0xFFFFFFFF
	NA64 = ^uint64(0)
)

// ClockNames gives the clock domain for each index of
// GPUMetricsV1.AverageClockMHz and CurrentClockMHz.
var ClockNames = [7]string{"gfx", "soc", "uclk", "vclk0", "dclk0", "vclk1", "dclk1"}

// GPUMetricsV1 is struct gpu_metrics_v1_1 .. v1_3 from the kernel's
// drivers/gpu/drm/amd/include/kgd_pp_interface.h. These are the discrete-GPU
// layouts: RDNA2/RDNA3 (SMU 11/13) and RDNA4 (SMU 14.0.2/14.0.3) all emit v1.3.
// v1.4+ (MI300) and v2.x/v3.x (APUs) use different layouts and are rejected.
type GPUMetricsV1 struct {
	StructureSize   uint16
	FormatRevision  uint8
	ContentRevision uint8

	TemperatureEdge    uint16 // °C
	TemperatureHotspot uint16 // °C
	TemperatureMem     uint16 // °C
	TemperatureVRGfx   uint16 // °C
	TemperatureVRSoc   uint16 // °C
	TemperatureVRMem   uint16 // °C

	AverageGfxActivity uint16 // percent
	AverageUMCActivity uint16 // percent, memory controller
	AverageMMActivity  uint16 // percent, VCN/UVD media engines

	AverageSocketPower uint16 // W
	EnergyAccumulator  uint64 // ASIC-specific units, free-running counter

	SystemClockCounter uint64 // ns, driver timestamp

	AverageClockMHz [7]uint16 // indexed like ClockNames
	CurrentClockMHz [7]uint16 // indexed like ClockNames

	ThrottleStatus uint32 // ASIC-specific bitmask

	FanRPM uint16

	PCIeLinkWidth uint16 // lanes
	PCIeLinkSpeed uint16 // 0.1 GT/s

	GfxActivityAcc uint32
	MemActivityAcc uint32

	// v1.2+
	HasFirmwareTimestamp bool
	FirmwareTimestamp    uint64 // 10 ns units

	// v1.3+
	HasV13              bool
	VoltageSocMV        uint16
	VoltageGfxMV        uint16
	VoltageMemMV        uint16
	IndepThrottleStatus uint64 // ASIC-independent SMU_THROTTLER_* bits
}

// C struct sizes, including tail padding. Offsets used below were checked
// against offsetof() on the kernel header with gcc (x86_64).
const (
	sizeV1_1 = 96
	sizeV1_2 = 104
	sizeV1_3 = 120
)

// DecodeGPUMetrics decodes the binary contents of device/gpu_metrics.
func DecodeGPUMetrics(b []byte) (*GPUMetricsV1, error) {
	if len(b) < 4 {
		return nil, fmt.Errorf("gpu_metrics: short read (%d bytes)", len(b))
	}
	// The kernel writes the table in CPU byte order and we read it on the
	// same machine, so native order is correct on any architecture.
	ne := binary.NativeEndian

	m := &GPUMetricsV1{
		StructureSize:   ne.Uint16(b[0:]),
		FormatRevision:  b[2],
		ContentRevision: b[3],
	}
	if m.FormatRevision != 1 || m.ContentRevision < 1 || m.ContentRevision > 3 {
		return m, fmt.Errorf("%w v%d.%d", ErrUnsupportedMetrics, m.FormatRevision, m.ContentRevision)
	}

	// Trust the smaller of what the header claims and what we actually read.
	size := min(int(m.StructureSize), len(b))
	if size < sizeV1_1 {
		return m, fmt.Errorf("gpu_metrics v1.%d: %d bytes, need at least %d",
			m.ContentRevision, size, sizeV1_1)
	}

	u16 := func(off int) uint16 { return ne.Uint16(b[off:]) }
	u32 := func(off int) uint32 { return ne.Uint32(b[off:]) }
	u64 := func(off int) uint64 { return ne.Uint64(b[off:]) }

	m.TemperatureEdge = u16(4)
	m.TemperatureHotspot = u16(6)
	m.TemperatureMem = u16(8)
	m.TemperatureVRGfx = u16(10)
	m.TemperatureVRSoc = u16(12)
	m.TemperatureVRMem = u16(14)

	m.AverageGfxActivity = u16(16)
	m.AverageUMCActivity = u16(18)
	m.AverageMMActivity = u16(20)

	m.AverageSocketPower = u16(22)
	m.EnergyAccumulator = u64(24) // 8-byte aligned, no padding before it
	m.SystemClockCounter = u64(32)

	for i := range ClockNames {
		m.AverageClockMHz[i] = u16(40 + 2*i) // 40..52
		m.CurrentClockMHz[i] = u16(54 + 2*i) // 54..66
	}

	m.ThrottleStatus = u32(68)
	m.FanRPM = u16(72)
	m.PCIeLinkWidth = u16(74)
	m.PCIeLinkSpeed = u16(76)
	// 78: padding
	m.GfxActivityAcc = u32(80)
	m.MemActivityAcc = u32(84)
	// 88..95: temperature_hbm[4], HBM parts only; not decoded

	if m.ContentRevision >= 2 && size >= sizeV1_2 {
		m.HasFirmwareTimestamp = true
		m.FirmwareTimestamp = u64(96)
	}
	if m.ContentRevision >= 3 && size >= sizeV1_3 {
		m.HasV13 = true
		m.VoltageSocMV = u16(104)
		m.VoltageGfxMV = u16(106)
		m.VoltageMemMV = u16(108)
		// 110: padding1
		m.IndepThrottleStatus = u64(112)
	}
	return m, nil
}

// ThrottleReason is one ASIC-independent throttler bit (SMU_THROTTLER_*_BIT
// in drivers/gpu/drm/amd/pm/swsmu/inc/amdgpu_smu.h).
type ThrottleReason struct {
	Bit  uint
	Name string
}

// ThrottleReasons lists every bit of GPUMetricsV1.IndepThrottleStatus.
var ThrottleReasons = []ThrottleReason{
	{0, "ppt0"}, {1, "ppt1"}, {2, "ppt2"}, {3, "ppt3"},
	{4, "spl"}, {5, "fppt"}, {6, "sppt"}, {7, "sppt_apu"},
	{16, "tdc_gfx"}, {17, "tdc_soc"}, {18, "tdc_mem"}, {19, "tdc_vdd"},
	{20, "tdc_cvip"}, {21, "edc_cpu"}, {22, "edc_gfx"}, {23, "apcc"},
	{32, "temp_gpu"}, {33, "temp_core"}, {34, "temp_mem"}, {35, "temp_edge"},
	{36, "temp_hotspot"}, {37, "temp_soc"}, {38, "temp_vr_gfx"}, {39, "temp_vr_soc"},
	{40, "temp_vr_mem0"}, {41, "temp_vr_mem1"}, {42, "temp_liquid0"}, {43, "temp_liquid1"},
	{44, "vrhot0"}, {45, "vrhot1"}, {46, "prochot_cpu"}, {47, "prochot_gfx"},
	{56, "ppm"}, {57, "fit"},
}
