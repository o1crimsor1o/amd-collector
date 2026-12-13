package amdgpu

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/bits"
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

// The AMDGPU_INFO ioctl, from include/uapi/drm/amdgpu_drm.h. This is the
// interface libdrm_amdgpu, Mesa and amdgpu_top use for device information.
// All numbers and offsets below were checked with gcc against that header.
const (
	// DRM_IOW(DRM_COMMAND_BASE + DRM_AMDGPU_INFO, struct drm_amdgpu_info)
	ioctlAMDGPUInfo = 0x40206445
	infoRequestSize = 32 // sizeof(struct drm_amdgpu_info)

	InfoHWIPInfo            = 0x02
	InfoHWIPCount           = 0x03
	InfoNumBytesMoved       = 0x0f
	InfoDevInfo             = 0x16
	InfoNumEvictions        = 0x18
	InfoMemory              = 0x19
	InfoVBIOS               = 0x1b
	InfoNumVRAMCPUPageFault = 0x1e
	InfoVRAMLostCounter     = 0x1f
	InfoRASEnabledFeatures  = 0x20

	infoVBIOSInfo = 0x3 // AMDGPU_INFO_VBIOS subquery

	// Result sizes for the current header. The kernel copies
	// min(return_size, its own struct size), and the buffers start zeroed,
	// so older kernels just leave the newer fields at 0.
	sizeDeviceInfo = 440
	sizeHWIPInfo   = 40
	sizeVBIOSInfo  = 200
	sizeMemoryInfo = 96
)

// InfoQuerier runs AMDGPU_INFO queries against one GPU. The collector
// depends on this interface so tests can substitute recorded answers.
type InfoQuerier interface {
	Query(query uint32, out []byte, args ...uint32) error
	Close() error
}

// RenderNode is an open /dev/dri/renderD* file.
type RenderNode struct{ f *os.File }

// OpenRenderNode opens a render node for AMDGPU_INFO queries. Opening it
// creates a short-lived DRM client and wakes a runtime-suspended GPU, so the
// collector only does this for active GPUs. Render nodes are usually mode
// 0666, or 0660 with group "render".
func OpenRenderNode(path string) (InfoQuerier, error) {
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return &RenderNode{f: f}, nil
}

// Close closes the render node.
func (r *RenderNode) Close() error { return r.f.Close() }

// encodeInfoRequest lays out struct drm_amdgpu_info:
//
//	u64 return_pointer; u32 return_size; u32 query; union { u32 args[4]; }
func encodeInfoRequest(req []byte, outPtr uint64, outSize, query uint32, args ...uint32) {
	ne := binary.NativeEndian
	ne.PutUint64(req[0:], outPtr)
	ne.PutUint32(req[8:], outSize)
	ne.PutUint32(req[12:], query)
	for i, a := range args {
		ne.PutUint32(req[16+4*i:], a)
	}
}

// Query runs one AMDGPU_INFO query, writing the kernel's answer into out.
// Up to four union arguments follow query (for example HW IP type and instance).
func (r *RenderNode) Query(query uint32, out []byte, args ...uint32) error {
	if len(out) == 0 || len(args) > 4 {
		return fmt.Errorf("amdgpu info: bad query arguments")
	}
	req := make([]byte, infoRequestSize)

	// The request holds out's address as a plain integer, which the garbage
	// collector cannot see. Pinning both buffers keeps them on the heap at a
	// fixed address until the syscall returns. Without this, a stack-allocated
	// buffer could move during a stack growth before the kernel writes to it.
	var pin runtime.Pinner
	pin.Pin(&out[0])
	pin.Pin(&req[0])
	defer pin.Unpin()

	encodeInfoRequest(req, uint64(uintptr(unsafe.Pointer(&out[0]))), uint32(len(out)), query, args...)

	sc, err := r.f.SyscallConn()
	if err != nil {
		return err
	}
	var errno syscall.Errno
	ctrlErr := sc.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_IOCTL, fd, ioctlAMDGPUInfo, uintptr(unsafe.Pointer(&req[0])))
	})
	if ctrlErr != nil {
		return ctrlErr
	}
	if errno != 0 {
		return errno
	}
	return nil
}

// QueryU32 and QueryU64 run queries that return a single integer.
func QueryU32(q InfoQuerier, query uint32) (uint32, error) {
	b := make([]byte, 4)
	if err := q.Query(query, b); err != nil {
		return 0, err
	}
	return binary.NativeEndian.Uint32(b), nil
}

func QueryU64(q InfoQuerier, query uint32) (uint64, error) {
	b := make([]byte, 8)
	if err := q.Query(query, b); err != nil {
		return 0, err
	}
	return binary.NativeEndian.Uint64(b), nil
}

// DeviceInfo is the subset of struct drm_amdgpu_info_device worth exporting.
type DeviceInfo struct {
	DeviceID, ChipRev, ExternalRev, PCIRev uint32
	Family                                 uint32
	ShaderEngines, ShaderArraysPerEngine   uint32
	MaxEngineClockKHz, MaxMemoryClockKHz   uint64
	MinEngineClockKHz, MinMemoryClockKHz   uint64
	ActiveCUs, CUsPerShaderArray           uint32
	RBPipes, TCCBlocks                     uint32
	PCIeGen, PCIeLanes                     uint32 // max supported by GPU and platform together
	VRAMType, VRAMBitWidth                 uint32
	WavefrontSize                          uint32
	L0CacheKiB, L1CacheKiB, L2CacheKiB     uint32
	InfinityCacheBytes                     uint64
}

// QueryDeviceInfo runs AMDGPU_INFO_DEV_INFO.
func QueryDeviceInfo(q InfoQuerier) (*DeviceInfo, error) {
	b := make([]byte, sizeDeviceInfo)
	if err := q.Query(InfoDevInfo, b); err != nil {
		return nil, err
	}
	return decodeDeviceInfo(b), nil
}

func decodeDeviceInfo(b []byte) *DeviceInfo {
	ne := binary.NativeEndian
	u32 := func(off int) uint32 { return ne.Uint32(b[off:]) }
	u64 := func(off int) uint64 { return ne.Uint64(b[off:]) }
	return &DeviceInfo{
		DeviceID: u32(0), ChipRev: u32(4), ExternalRev: u32(8), PCIRev: u32(12),
		Family:        u32(16),
		ShaderEngines: u32(20), ShaderArraysPerEngine: u32(24),
		MaxEngineClockKHz: u64(32), MaxMemoryClockKHz: u64(40),
		ActiveCUs: u32(48),
		RBPipes:   u32(124), PCIeGen: u32(132),
		VRAMType: u32(176), VRAMBitWidth: u32(180),
		WavefrontSize: u32(240), CUsPerShaderArray: u32(248), TCCBlocks: u32(252),
		PCIeLanes:         u32(268),
		MinEngineClockKHz: u64(368), MinMemoryClockKHz: u64(376),
		L0CacheKiB: u32(384), L1CacheKiB: u32(400), L2CacheKiB: u32(404),
		InfinityCacheBytes: u64(408),
	}
}

// HWIP is one hardware IP block type (AMDGPU_HW_IP_*).
type HWIP struct {
	Type uint32
	Name string
}

// HWIPs lists the IP types in AMDGPU_HW_IP_* order.
var HWIPs = []HWIP{
	{0, "gfx"}, {1, "compute"}, {2, "dma"}, {3, "uvd"}, {4, "vce"},
	{5, "uvd_enc"}, {6, "vcn_dec"}, {7, "vcn_enc"}, {8, "vcn_jpeg"}, {9, "vpe"},
}

// HWIPInfo is struct drm_amdgpu_info_hw_ip.
type HWIPInfo struct {
	Major, Minor   uint32
	Rings          int    // popcount of available_rings
	DiscoveryMajor uint32 // from ip_discovery_version, e.g. GC 12.0.1;
	DiscoveryMinor uint32 // all zero on pre-Vega GPUs
	DiscoveryRev   uint32
}

// Version returns "major.minor.rev" from IP discovery when available,
// otherwise the driver's IP block "major.minor".
func (h HWIPInfo) Version() string {
	if h.DiscoveryMajor != 0 {
		return fmt.Sprintf("%d.%d.%d", h.DiscoveryMajor, h.DiscoveryMinor, h.DiscoveryRev)
	}
	return fmt.Sprintf("%d.%d", h.Major, h.Minor)
}

// QueryHWIP returns how many instances of an IP type exist and, if any,
// the info for instance 0.
func QueryHWIP(q InfoQuerier, ipType uint32) (count uint32, info *HWIPInfo, err error) {
	cb := make([]byte, 4)
	if err := q.Query(InfoHWIPCount, cb, ipType); err != nil {
		return 0, nil, err
	}
	count = binary.NativeEndian.Uint32(cb)
	if count == 0 {
		return 0, nil, nil
	}
	b := make([]byte, sizeHWIPInfo)
	if err := q.Query(InfoHWIPInfo, b, ipType, 0); err != nil {
		return count, nil, err
	}
	return count, decodeHWIPInfo(b), nil
}

func decodeHWIPInfo(b []byte) *HWIPInfo {
	ne := binary.NativeEndian
	disc := ne.Uint32(b[28:]) // IP_VERSION_MAJ_MIN_REV: major<<16 | minor<<8 | rev
	return &HWIPInfo{
		Major: ne.Uint32(b[0:]), Minor: ne.Uint32(b[4:]),
		Rings:          bits.OnesCount32(ne.Uint32(b[24:])),
		DiscoveryMajor: disc >> 16 & 0xff, DiscoveryMinor: disc >> 8 & 0xff, DiscoveryRev: disc & 0xff,
	}
}

// VBIOSInfo is struct drm_amdgpu_info_vbios.
type VBIOSInfo struct {
	Name, PartNumber, Version, Date string
}

// QueryVBIOS runs AMDGPU_INFO_VBIOS / AMDGPU_INFO_VBIOS_INFO.
func QueryVBIOS(q InfoQuerier) (*VBIOSInfo, error) {
	b := make([]byte, sizeVBIOSInfo)
	if err := q.Query(InfoVBIOS, b, infoVBIOSInfo, 0); err != nil {
		return nil, err
	}
	return decodeVBIOS(b), nil
}

func decodeVBIOS(b []byte) *VBIOSInfo {
	return &VBIOSInfo{
		Name: cString(b[0:64]), PartNumber: cString(b[64:128]),
		Version: cString(b[136:168]), Date: cString(b[168:200]),
	}
}

// cString returns a NUL-terminated, space-padded C char array as a string.
func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		b = b[:i]
	}
	return string(bytes.TrimSpace(b))
}

// Heap is struct drm_amdgpu_heap_info.
type Heap struct {
	Total, Usable, Used, MaxAllocation uint64
}

// MemoryInfo is struct drm_amdgpu_memory_info.
type MemoryInfo struct {
	VRAM, VisibleVRAM, GTT Heap
}

// QueryMemory runs AMDGPU_INFO_MEMORY.
func QueryMemory(q InfoQuerier) (*MemoryInfo, error) {
	b := make([]byte, sizeMemoryInfo)
	if err := q.Query(InfoMemory, b); err != nil {
		return nil, err
	}
	return decodeMemory(b), nil
}

func decodeMemory(b []byte) *MemoryInfo {
	ne := binary.NativeEndian
	heap := func(off int) Heap {
		return Heap{
			Total: ne.Uint64(b[off:]), Usable: ne.Uint64(b[off+8:]),
			Used: ne.Uint64(b[off+16:]), MaxAllocation: ne.Uint64(b[off+24:]),
		}
	}
	return &MemoryInfo{VRAM: heap(0), VisibleVRAM: heap(32), GTT: heap(64)}
}

// VRAMTypeName maps AMDGPU_VRAM_TYPE_*.
func VRAMTypeName(t uint32) string {
	names := []string{"unknown", "gddr1", "ddr2", "gddr3", "gddr4", "gddr5", "hbm",
		"ddr3", "ddr4", "gddr6", "ddr5", "lpddr4", "lpddr5", "hbm3e", "hbm4"}
	if int(t) < len(names) {
		return names[t]
	}
	return fmt.Sprintf("type%d", t)
}

// FamilyName maps AMDGPU_FAMILY_*.
func FamilyName(f uint32) string {
	switch f {
	case 110:
		return "si"
	case 120:
		return "ci"
	case 125:
		return "kv"
	case 130:
		return "vi"
	case 135:
		return "cz"
	case 141:
		return "ai"
	case 142:
		return "rv"
	case 143:
		return "nv"
	case 144:
		return "vgh"
	case 145:
		return "gc_11_0_0"
	case 146:
		return "yc"
	case 148:
		return "gc_11_0_1"
	case 149:
		return "gc_10_3_6"
	case 150:
		return "gc_11_5_0"
	case 151:
		return "gc_10_3_7"
	case 152:
		return "gc_12_0_0"
	case 154:
		return "gc_11_5_4"
	}
	return fmt.Sprintf("family%d", f)
}

// RASBlocks lists the bits of AMDGPU_INFO_RAS_ENABLED_FEATURES.
var RASBlocks = []string{"umc", "sdma", "gfx", "mmhub", "athub", "pcie", "hdp", "xgmi", "df", "smn", "sem", "mp0"}
