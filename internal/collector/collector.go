// Package collector turns amdgpu and AMD CPU sysfs/procfs state into
// Prometheus metrics.
package collector

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/o1crimsor1o/amd-collector/internal/amdgpu"
	"github.com/o1crimsor1o/amd-collector/internal/expo"
)

// Config selects paths and optional collectors.
type Config struct {
	Version       string
	SysfsPath     string // usually /sys
	ProcfsPath    string // usually /proc
	GPUMetrics    bool   // decode device/gpu_metrics
	DPM           bool   // parse pp_dpm_*
	Fdinfo        bool   // per-process usage from /proc/*/fdinfo
	WakeSuspended bool   // read sensors even if the GPU is runtime-suspended
	DevPath       string // usually /dev
	Ioctl         bool   // AMDGPU_INFO queries on the render node
	KFD           bool   // ROCm compute processes from /sys/class/kfd
	PowerProfile  bool   // parse pp_power_profile_mode
	ProcessLimit  int    // max processes per per-process collector; 0 = unlimited
	SerialNumber  bool   // include the board serial number in card_info
	CPU           bool   // AMD CPU temperatures and power settings
	CPUPower      bool   // RAPL package energy; needs CPU and read access to energy_uj

	// OpenDevice opens a render node. Nil means amdgpu.OpenRenderNode;
	// tests substitute recorded answers.
	OpenDevice func(path string) (amdgpu.InfoQuerier, error)
}

// Collector reads every amdgpu card on each call to Collect. Nothing about the
// GPU is cached between scrapes; the only state is which warnings were logged
// and the per-process engine totals. Collect is safe to call from several
// goroutines.
type Collector struct {
	cfg    Config
	log    *slog.Logger
	warned sync.Map // render node paths, or "rapl", already warned about

	fdinfoMu sync.Mutex   // held across scan and update, so scans are applied in order
	engines  engineTotals // guarded by fdinfoMu
}

// New returns a Collector.
func New(cfg Config, log *slog.Logger) *Collector {
	if cfg.OpenDevice == nil {
		cfg.OpenDevice = amdgpu.OpenRenderNode
	}
	if cfg.DevPath == "" {
		cfg.DevPath = "/dev"
	}
	return &Collector{cfg: cfg, log: log}
}

// Collect gathers one scrape's worth of metrics.
func (c *Collector) Collect() *expo.Set {
	start := time.Now()
	set := expo.NewSet()
	add := func(m metric, v float64, kv ...string) { set.Add(m.name, m.typ, m.help, v, kv...) }

	add(mBuildInfo, 1, "version", c.cfg.Version, "goversion", runtime.Version())

	cards, err := amdgpu.Discover(c.cfg.SysfsPath)
	if err != nil {
		c.log.Error("listing DRM cards", "err", err)
	}
	add(mDiscoveryOK, b2f(err == nil))
	add(mCards, float64(len(cards)))

	active := make(map[string]bool, len(cards)) // PCI address -> awake
	for _, card := range cards {
		active[card.PCIAddr] = c.collectCard(set, card)
	}
	if c.cfg.Fdinfo {
		c.collectFdinfo(set, cards)
	}
	if c.cfg.KFD {
		c.collectKFD(set, cards, active)
	}

	if c.cfg.CPU {
		c.collectCPU(set)
	}

	if set.Duplicates > 0 {
		c.log.Warn("dropped duplicate series", "count", set.Duplicates)
	}
	add(mScrapeDuration, time.Since(start).Seconds())
	return set
}

// scrape carries per-card state for one Collect call.
type scrape struct {
	set       *expo.Set
	card, pci string
	dev       string // sysfs device directory
	errs      int
	log       *slog.Logger
}

// emit adds a sample labelled with card and pci plus any extra label pairs.
func (s *scrape) emit(m metric, v float64, kv ...string) {
	labels := make([]string, 0, 4+len(kv))
	labels = append(labels, "card", s.card, "pci", s.pci)
	labels = append(labels, kv...)
	s.set.Add(m.name, m.typ, m.help, v, labels...)
}

// fail records an unexpected error. "Not supported on this GPU" is not one.
func (s *scrape) fail(what string, err error) {
	if err == nil || amdgpu.IsAbsent(err) {
		return
	}
	s.errs++
	s.log.Debug("read failed", "what", what, "err", err)
}

// uint reads a device attribute holding an unsigned integer.
func (s *scrape) uint(name string) (uint64, bool) {
	v, err := amdgpu.ReadUint(filepath.Join(s.dev, name))
	if err != nil {
		s.fail(name, err)
		return 0, false
	}
	return v, true
}

// str reads a device attribute as a string.
func (s *scrape) str(name string) (string, bool) {
	v, err := amdgpu.ReadString(filepath.Join(s.dev, name))
	if err != nil {
		s.fail(name, err)
		return "", false
	}
	return v, true
}

// collectCard reports one card and returns false if it was runtime-suspended
// and therefore only partly read.
func (c *Collector) collectCard(set *expo.Set, card amdgpu.Card) bool {
	s := &scrape{
		set: set, card: card.Name, pci: card.PCIAddr, dev: card.DevicePath,
		log: c.log.With("card", card.Name),
	}
	defer func() { s.emit(mScrapeErrors, float64(s.errs)) }()

	c.collectInfo(s)

	// Reading most amdgpu attributes takes a runtime-PM reference and wakes a
	// suspended dGPU (common for the idle GPU in a laptop or a second card).
	// Scraping every 15s would then keep it awake forever.
	status, _ := amdgpu.ReadString(filepath.Join(s.dev, "power", "runtime_status"))
	suspended := status == "suspended"
	s.emit(mRuntimeSuspended, b2f(suspended))
	if suspended && !c.cfg.WakeSuspended {
		return false
	}

	if lvl, ok := s.str("power_dpm_force_performance_level"); ok {
		s.emit(mPerfLevel, 1, "level", lvl)
	}
	c.collectBusy(s)
	c.collectMemory(s)
	c.collectPCIe(s)
	if card.HwmonPath != "" {
		c.collectHwmon(s, card.HwmonPath)
	}
	if c.cfg.DPM {
		c.collectDPM(s)
	}
	if c.cfg.GPUMetrics {
		c.collectGPUMetrics(s)
	}
	c.collectExtraSysfs(s)
	if c.cfg.Ioctl && card.RenderNode != "" {
		c.collectIoctl(s, filepath.Join(c.cfg.DevPath, "dri", card.RenderNode))
	}
	return true
}

func (c *Collector) collectInfo(s *scrape) {
	// These come from PCI config space or data the driver cached at probe
	// time, so reading them does not wake a suspended GPU. Missing ones
	// become empty labels.
	attr := func(name string) string {
		v, _ := amdgpu.ReadString(filepath.Join(s.dev, name))
		return v
	}
	// The serial number identifies the physical board; it is opt-in because
	// the metrics endpoint is unauthenticated. The label stays, empty, so
	// the series schema doesn't change with the flag.
	serial := ""
	if c.cfg.SerialNumber {
		serial = attr("serial_number")
	}
	s.emit(mCardInfo, 1,
		"vendor_id", attr("vendor"),
		"device_id", attr("device"),
		"revision", attr("revision"),
		"subsystem_vendor_id", attr("subsystem_vendor"),
		"subsystem_device_id", attr("subsystem_device"),
		"vbios_version", attr("vbios_version"),
		"unique_id", attr("unique_id"),
		"product_name", attr("product_name"),
		"product_number", attr("product_number"),
		"serial_number", serial,
		"vram_vendor", attr("mem_info_vram_vendor"),
	)
}

func (c *Collector) collectBusy(s *scrape) {
	if v, ok := s.uint("gpu_busy_percent"); ok {
		s.emit(mGPUBusy, float64(v)/100)
	}
	if v, ok := s.uint("mem_busy_percent"); ok {
		s.emit(mMemBusy, float64(v)/100)
	}
}

func (c *Collector) collectMemory(s *scrape) {
	for _, pool := range []string{"vram", "vis_vram", "gtt"} {
		if v, ok := s.uint("mem_info_" + pool + "_total"); ok {
			s.emit(mMemTotal, float64(v), "pool", pool)
		}
		if v, ok := s.uint("mem_info_" + pool + "_used"); ok {
			s.emit(mMemUsed, float64(v), "pool", pool)
		}
	}
}

// parseLinkSpeed turns "16.0 GT/s PCIe" into 16.0. "Unknown" is not an error.
func parseLinkSpeed(v string) (float64, bool) {
	f := strings.Fields(v)
	if len(f) == 0 {
		return 0, false
	}
	gts, err := strconv.ParseFloat(f[0], 64)
	return gts, err == nil
}

func (c *Collector) collectPCIe(s *scrape) {
	// Navi dGPUs sit behind an on-package PCIe switch, so these describe the
	// GPU function's link to that switch and may not match the slot. The SMU
	// values (amdgpu_smu_pcie_link_*) show the real slot link.
	if v, ok := s.str("current_link_speed"); ok {
		if gts, ok := parseLinkSpeed(v); ok {
			s.emit(mPCIeSpeed, gts)
		}
	}
	if v, ok := s.uint("current_link_width"); ok {
		s.emit(mPCIeWidth, float64(v))
	}
	if v, ok := s.str("max_link_speed"); ok {
		if gts, ok := parseLinkSpeed(v); ok {
			s.emit(mPCIeMaxSpeed, gts)
		}
	}
	if v, ok := s.uint("max_link_width"); ok {
		s.emit(mPCIeMaxWidth, float64(v))
	}
}

func (c *Collector) collectHwmon(s *scrape, dir string) {
	// read wraps ReadSensors and emits one sample per channel, labelled with
	// the channel's label under labelName, scaled into base units.
	read := func(kind, attr string, m metric, labelName string, scale float64) int {
		sensors, err := amdgpu.ReadSensors(dir, kind, attr)
		s.fail("hwmon "+kind+"*_"+attr, err)
		for _, sn := range sensors {
			s.emit(m, scaled(float64(sn.Value), scale), labelName, sn.Label)
		}
		return len(sensors)
	}

	read("temp", "input", mTemp, "sensor", 1e-3) // milli-°C
	read("temp", "crit", mTempCrit, "sensor", 1e-3)
	read("temp", "emergency", mTempEmerg, "sensor", 1e-3)

	// RDNA3+ dropped power1_average in favour of power1_input; older ASICs
	// only have power1_average. Prefer _input and fall back.
	if read("power", "input", mPower, "sensor", 1e-6) == 0 { // µW
		read("power", "average", mPower, "sensor", 1e-6)
	}
	read("power", "cap", mPowerCap, "sensor", 1e-6)
	read("power", "cap_max", mPowerCapMax, "sensor", 1e-6)
	read("power", "cap_default", mPowerCapDef, "sensor", 1e-6)

	read("fan", "input", mFanRPM, "fan", 1)
	read("fan", "max", mFanMaxRPM, "fan", 1)
	// pwmN has no _attr suffix, so ReadSensors can't match it.
	if v, err := amdgpu.ReadInt(filepath.Join(dir, "pwm1")); err == nil {
		s.emit(mFanPWM, float64(v)/255, "fan", "fan1")
	} else {
		s.fail("hwmon pwm1", err)
	}

	read("freq", "input", mClock, "clock", 1)   // already Hz
	read("in", "input", mVoltage, "rail", 1e-3) // mV
}

func (c *Collector) collectDPM(s *scrape) {
	for _, clk := range []string{"sclk", "mclk", "fclk", "socclk"} {
		text, ok := s.str("pp_dpm_" + clk)
		if !ok {
			continue
		}
		levels, err := amdgpu.ParseDPM(text)
		if err != nil {
			s.fail("pp_dpm_"+clk, err)
			continue
		}
		count := 0
		for _, l := range levels {
			if l.Index >= 0 {
				count++
			}
			if l.Active {
				s.emit(mDPMLevel, float64(l.Index), "clock", clk)
				s.emit(mDPMClock, float64(l.MHz)*1e6, "clock", clk)
			}
		}
		if maxMHz, ok := amdgpu.MaxDPMClock(levels); ok {
			s.emit(mDPMLevelCount, float64(count), "clock", clk)
			s.emit(mDPMMaxClock, float64(maxMHz)*1e6, "clock", clk)
		}
	}
}

func (c *Collector) collectGPUMetrics(s *scrape) {
	raw, err := os.ReadFile(filepath.Join(s.dev, "gpu_metrics"))
	if err != nil {
		s.fail("gpu_metrics", err)
		return
	}
	m, err := amdgpu.DecodeGPUMetrics(raw)
	if m != nil {
		s.emit(mSMUInfo, 1,
			"format_revision", strconv.Itoa(int(m.FormatRevision)),
			"content_revision", strconv.Itoa(int(m.ContentRevision)))
	}
	if errors.Is(err, amdgpu.ErrUnsupportedMetrics) {
		return // known table, just not one we decode; not an error
	}
	if err != nil {
		s.fail("gpu_metrics", err)
		return
	}

	// Fields the firmware doesn't fill hold all-ones; skip those.
	u16 := func(mt metric, v uint16, scale float64, kv ...string) {
		if v != amdgpu.NA16 {
			s.emit(mt, scaled(float64(v), scale), kv...)
		}
	}

	u16(mSMUTemp, m.TemperatureEdge, 1, "sensor", "edge")
	u16(mSMUTemp, m.TemperatureHotspot, 1, "sensor", "hotspot")
	u16(mSMUTemp, m.TemperatureMem, 1, "sensor", "mem")
	u16(mSMUTemp, m.TemperatureVRGfx, 1, "sensor", "vr_gfx")
	u16(mSMUTemp, m.TemperatureVRSoc, 1, "sensor", "vr_soc")
	u16(mSMUTemp, m.TemperatureVRMem, 1, "sensor", "vr_mem")

	u16(mSMUActivity, m.AverageGfxActivity, 0.01, "block", "gfx")
	u16(mSMUActivity, m.AverageUMCActivity, 0.01, "block", "umc")
	u16(mSMUActivity, m.AverageMMActivity, 0.01, "block", "mm")

	u16(mSMUPower, m.AverageSocketPower, 1)
	if m.EnergyAccumulator != amdgpu.NA64 {
		s.emit(mSMUEnergy, float64(m.EnergyAccumulator))
	}

	for i, name := range amdgpu.ClockNames {
		u16(mSMUClock, m.AverageClockMHz[i], 1e6, "clock", name, "kind", "average")
		u16(mSMUClock, m.CurrentClockMHz[i], 1e6, "clock", name, "kind", "current")
	}

	u16(mSMUFan, m.FanRPM, 1)
	u16(mSMUPCIeWidth, m.PCIeLinkWidth, 1)
	u16(mSMUPCIeSpeed, m.PCIeLinkSpeed, 0.1)

	if m.ThrottleStatus != amdgpu.NA32 {
		s.emit(mSMUThrottleRaw, float64(m.ThrottleStatus))
	}

	if m.HasV13 {
		u16(mSMUVoltage, m.VoltageGfxMV, 1e-3, "rail", "gfx")
		u16(mSMUVoltage, m.VoltageSocMV, 1e-3, "rail", "soc")
		u16(mSMUVoltage, m.VoltageMemMV, 1e-3, "rail", "mem")
		if m.IndepThrottleStatus != amdgpu.NA64 {
			for _, r := range amdgpu.ThrottleReasons {
				active := m.IndepThrottleStatus&(1<<r.Bit) != 0
				s.emit(mSMUThrottle, b2f(active), "reason", r.Name)
			}
		}
	}
}

// scanFdinfo scans fdinfo and replaces each client's Engine with a running
// total that doesn't drop when the process closes a DRM client.
func (c *Collector) scanFdinfo() ([]amdgpu.Client, error) {
	c.fdinfoMu.Lock()
	defer c.fdinfoMu.Unlock()
	clients, err := amdgpu.ScanFdinfo(c.cfg.ProcfsPath)
	if err != nil {
		return nil, err
	}
	c.engines.update(clients)
	return clients, nil
}

// collectFdinfo reports per-process engine time and memory from fdinfo.
func (c *Collector) collectFdinfo(set *expo.Set, cards []amdgpu.Card) {
	clients, err := c.scanFdinfo()
	if err != nil {
		c.log.Error("scanning fdinfo", "err", err)
		return
	}
	byPCI := make(map[string]amdgpu.Card, len(cards))
	for _, card := range cards {
		byPCI[card.PCIAddr] = card
	}
	// Any local user can open many DRM clients; keep the biggest.
	sort.SliceStable(clients, func(i, j int) bool { return clientMemory(clients[i]) > clientMemory(clients[j]) })
	clients = clients[:c.limitProcesses(set, "fdinfo", len(clients))]
	for _, cl := range clients {
		card, ok := byPCI[cl.PDev]
		if !ok {
			continue // a GPU we didn't discover, e.g. one that just went away
		}
		s := &scrape{set: set, card: card.Name, pci: card.PCIAddr, log: c.log}
		pid := strconv.Itoa(cl.PID)
		for engine, ns := range cl.Engine {
			s.emit(mProcEngine, float64(ns)/1e9, "pid", pid, "comm", cl.Comm, "engine", engine)
		}
		used := map[string]bool{"vram": true, "gtt": true}
		for k, bytes := range cl.Memory {
			used[k.Region] = used[k.Region] || bytes != 0
		}
		for k, bytes := range cl.Memory {
			// Recent kernels list gds, gws, oa, doorbell and more for every
			// process, nearly always all zero; skip those.
			if !used[k.Region] {
				continue
			}
			s.emit(mProcMemory, float64(bytes), "pid", pid, "comm", cl.Comm, "region", k.Region, "kind", k.Kind)
		}
	}
}

func (c *Collector) collectExtraSysfs(s *scrape) {
	fws, err := amdgpu.ReadFirmware(s.dev)
	s.fail("fw_version", err)
	for _, fw := range fws {
		s.emit(mFirmware, 1, "firmware", fw.Name, "version", fw.Version)
	}

	// Reads a PCIe controller register, so it sits after the suspend check.
	if v, ok := s.uint("pcie_replay_count"); ok {
		s.emit(mPCIeReplays, float64(v))
	}

	if c.cfg.PowerProfile {
		// On SMU 13/14 this transfers one SMU table per profile, so it is
		// the most expensive read here; --collector.power-profile=false skips it.
		if text, ok := s.str("pp_power_profile_mode"); ok {
			profiles, err := amdgpu.ParsePowerProfiles(text)
			s.fail("pp_power_profile_mode", err)
			for _, p := range profiles {
				s.emit(mPowerProfile, b2f(p.Active), "profile", strings.ToLower(p.Name))
			}
		}
	}

	ras, err := amdgpu.ReadRAS(s.dev)
	s.fail("ras", err)
	for _, r := range ras {
		s.emit(mRASErrors, float64(r.Count), "block", r.Block, "type", r.Type)
	}
}

func (c *Collector) collectIoctl(s *scrape, path string) {
	dev, err := c.cfg.OpenDevice(path)
	if err != nil {
		s.emit(mIoctlOK, 0)
		// A permission problem won't fix itself; say so once, not every scrape.
		if _, seen := c.warned.LoadOrStore(path, true); !seen {
			args := []any{"path", path, "err", err}
			if errors.Is(err, fs.ErrPermission) {
				args = append(args, "hint", "run with SupplementaryGroups=render, or add the user to the render group")
			}
			c.log.Warn("cannot open render node; AMDGPU_INFO metrics disabled for this card", args...)
		}
		return
	}
	defer dev.Close()

	// Every supported kernel answers DEV_INFO, so it shows whether queries
	// work at all. A lost or resetting GPU can still be opened.
	di, err := amdgpu.QueryDeviceInfo(dev)
	s.emit(mIoctlOK, b2f(err == nil))
	if err == nil {
		gfx := ""
		if _, ip, err := amdgpu.QueryHWIP(dev, 0); err == nil && ip != nil {
			gfx = ip.Version()
		}
		s.emit(mDeviceInfo, 1,
			"family", amdgpu.FamilyName(di.Family),
			"gfx_version", gfx,
			"vram_type", amdgpu.VRAMTypeName(di.VRAMType),
			"chip_rev", strconv.Itoa(int(di.ChipRev)),
			"external_rev", fmt.Sprintf("0x%x", di.ExternalRev))
		s.emit(mComputeUnits, float64(di.ActiveCUs))
		s.emit(mShaderEngines, float64(di.ShaderEngines))
		s.emit(mRBPipes, float64(di.RBPipes))
		s.emit(mWavefront, float64(di.WavefrontSize))
		s.emit(mVRAMBusWidth, float64(di.VRAMBitWidth))
		s.emit(mDevMaxClock, float64(di.MaxEngineClockKHz)*1e3, "clock", "sclk")
		s.emit(mDevMaxClock, float64(di.MaxMemoryClockKHz)*1e3, "clock", "mclk")
		if di.MinEngineClockKHz != 0 {
			s.emit(mDevMinClock, float64(di.MinEngineClockKHz)*1e3, "clock", "sclk")
			s.emit(mDevMinClock, float64(di.MinMemoryClockKHz)*1e3, "clock", "mclk")
		}
		// Cache fields are KiB (Mesa multiplies them by 1024); mall_size is bytes.
		for _, cs := range []struct {
			level string
			bytes uint64
		}{
			{"l0", uint64(di.L0CacheKiB) << 10},
			{"l1", uint64(di.L1CacheKiB) << 10},
			{"l2", uint64(di.L2CacheKiB) << 10},
			{"infinity", di.InfinityCacheBytes},
		} {
			if cs.bytes != 0 {
				s.emit(mCacheBytes, float64(cs.bytes), "level", cs.level)
			}
		}
		if di.PCIeGen != 0 {
			s.emit(mPCIeSupGen, float64(di.PCIeGen))
			s.emit(mPCIeSupLanes, float64(di.PCIeLanes))
		}
	} else {
		s.fail("AMDGPU_INFO_DEV_INFO", err)
	}

	for _, ip := range amdgpu.HWIPs {
		count, info, err := amdgpu.QueryHWIP(dev, ip.Type)
		if err != nil {
			s.fail("AMDGPU_INFO_HW_IP "+ip.Name, err)
			continue
		}
		if count == 0 || info == nil {
			continue
		}
		s.emit(mIPInfo, 1, "ip", ip.Name, "version", info.Version())
		s.emit(mIPInstances, float64(count), "ip", ip.Name)
		s.emit(mIPRings, float64(info.Rings), "ip", ip.Name)
	}

	if vb, err := amdgpu.QueryVBIOS(dev); err == nil {
		s.emit(mVBIOS, 1, "name", vb.Name, "part_number", vb.PartNumber, "version", vb.Version, "date", vb.Date)
	} else {
		s.fail("AMDGPU_INFO_VBIOS", err)
	}

	if mem, err := amdgpu.QueryMemory(dev); err == nil {
		for _, h := range []struct {
			pool string
			heap amdgpu.Heap
		}{{"vram", mem.VRAM}, {"vis_vram", mem.VisibleVRAM}, {"gtt", mem.GTT}} {
			s.emit(mMemUsable, float64(h.heap.Usable), "pool", h.pool)
			s.emit(mMemMaxAlloc, float64(h.heap.MaxAllocation), "pool", h.pool)
		}
	} else {
		s.fail("AMDGPU_INFO_MEMORY", err)
	}

	if v, err := amdgpu.QueryU32(dev, amdgpu.InfoVRAMLostCounter); err == nil {
		s.emit(mVRAMLost, float64(v))
	} else {
		s.fail("AMDGPU_INFO_VRAM_LOST_COUNTER", err)
	}
	for _, q := range []struct {
		m     metric
		query uint32
	}{
		{mEvictions, amdgpu.InfoNumEvictions},
		{mBytesMoved, amdgpu.InfoNumBytesMoved},
		{mCPUPageFaults, amdgpu.InfoNumVRAMCPUPageFault},
	} {
		if v, err := amdgpu.QueryU64(dev, q.query); err == nil {
			s.emit(q.m, float64(v))
		} else {
			s.fail(q.m.name, err)
		}
	}

	// Only meaningful where RAS exists; skip the 12 zero series otherwise.
	if mask, err := amdgpu.QueryU64(dev, amdgpu.InfoRASEnabledFeatures); err == nil && mask != 0 {
		for bit, block := range amdgpu.RASBlocks {
			s.emit(mRASFeature, b2f(mask&(1<<bit) != 0), "block", block)
		}
	}
}

func (c *Collector) collectKFD(set *expo.Set, cards []amdgpu.Card, active map[string]bool) {
	topo, err := amdgpu.KFDTopology(c.cfg.SysfsPath)
	if err != nil || len(topo) == 0 {
		return // amdkfd not loaded, or no GPU nodes
	}
	usage, err := amdgpu.ScanKFD(c.cfg.SysfsPath, c.cfg.ProcfsPath, topo,
		func(pci string) bool { return active[pci] })
	if err != nil {
		if !amdgpu.IsAbsent(err) {
			c.log.Debug("scanning kfd processes", "err", err)
		}
		return
	}
	byPCI := make(map[string]amdgpu.Card, len(cards))
	for _, card := range cards {
		byPCI[card.PCIAddr] = card
	}
	sort.SliceStable(usage, func(i, j int) bool { return usage[i].VRAMBytes > usage[j].VRAMBytes })
	usage = usage[:c.limitProcesses(set, "kfd", len(usage))]
	for _, u := range usage {
		card, ok := byPCI[u.PCIAddr]
		if !ok {
			continue
		}
		s := &scrape{set: set, card: card.Name, pci: card.PCIAddr, log: c.log}
		kv := []string{"pid", strconv.Itoa(u.PID), "comm", u.Comm}
		s.emit(mKFDVRAM, float64(u.VRAMBytes), kv...)
		if u.HasSDMA {
			s.emit(mKFDSDMA, float64(u.SDMAMicros)/1e6, kv...)
		}
		if u.HasEvicted {
			s.emit(mKFDEvicted, float64(u.EvictedMs)/1e3, kv...)
		}
		if u.HasCUOccupancy {
			s.emit(mKFDCU, float64(u.CUOccupancy), kv...)
		}
		if u.HasCounters {
			s.emit(mKFDFaults, float64(u.Faults), kv...)
			s.emit(mKFDPagesIn, float64(u.PageIn), kv...)
			s.emit(mKFDPagesOut, float64(u.PageOut), kv...)
		}
	}
}

// limitProcesses caps how many processes a per-process collector reports,
// so a local user can't blow up Prometheus' series count by spawning GPU
// clients. It records how many were dropped and returns the count to keep.
func (c *Collector) limitProcesses(set *expo.Set, collector string, n int) int {
	dropped := 0
	if lim := c.cfg.ProcessLimit; lim > 0 && n > lim {
		dropped, n = n-lim, lim
	}
	set.Add(mProcDropped.name, mProcDropped.typ, mProcDropped.help, float64(dropped), "collector", collector)
	return n
}

// clientMemory ranks fdinfo clients: resident memory in every region.
func clientMemory(cl amdgpu.Client) uint64 {
	var n uint64
	for k, v := range cl.Memory {
		if k.Kind == "memory" || k.Kind == "resident" {
			n += v
		}
	}
	return n
}

// scaled converts a raw reading to base units. Scaling down divides by an
// exact integer, because 41*0.01 is 0.41000000000000003 but 41/100 is 0.41.
func scaled(v, scale float64) float64 {
	if scale < 1 {
		return v / math.Round(1/scale)
	}
	return v * scale
}

func b2f(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
