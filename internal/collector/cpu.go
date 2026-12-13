package collector

import (
	"errors"
	"io/fs"
	"strconv"

	"github.com/o1crimsor1o/amd-collector/internal/amdcpu"
	"github.com/o1crimsor1o/amd-collector/internal/amdgpu"
	"github.com/o1crimsor1o/amd-collector/internal/expo"
)

// collectCPU reports AMD CPU temperatures and power settings, and package
// energy if Config.CPUPower is set. It adds nothing on other vendors' CPUs.
func (c *Collector) collectCPU(set *expo.Set) {
	id, ok := amdcpu.Identify(c.cfg.SysfsPath)
	if !ok {
		return
	}
	add := func(m metric, v float64, kv ...string) { set.Add(m.name, m.typ, m.help, v, kv...) }
	errs := 0
	fail := func(what string, err error) {
		if err == nil || amdgpu.IsAbsent(err) {
			return
		}
		errs++
		c.log.Debug("read failed", "what", what, "err", err)
	}
	defer func() { add(mCPUScrapeErrors, float64(errs)) }()

	add(mCPUInfo, 1,
		"family", strconv.FormatUint(id.Family, 10),
		"model", strconv.FormatUint(id.Model, 10))

	temps, err := amdcpu.ReadTemperatures(c.cfg.SysfsPath)
	fail("k10temp", err)
	for _, t := range temps {
		add(mCPUTemp, scaled(float64(t.MilliCelsius), 1e-3), "pci", t.PCIAddr, "sensor", t.Sensor)
	}

	if ps, err := amdcpu.ReadPState(c.cfg.SysfsPath); err == nil {
		add(mCPUPState, 1, "mode", ps.Mode, "preferred_core", ps.PreferredCore)
	} else {
		fail("amd_pstate", err)
	}
	cores, err := amdcpu.ReadCorePolicies(c.cfg.SysfsPath)
	fail("cpufreq", err)
	for _, p := range cores {
		cpu := strconv.Itoa(p.CPU)
		if p.Preference != "" {
			add(mCPUPreference, 1, "cpu", cpu, "preference", p.Preference)
		}
		if p.HasRanking {
			add(mCPURanking, float64(p.Ranking), "cpu", cpu)
		}
	}

	if mode, err := amdcpu.ReadVCacheMode(c.cfg.SysfsPath); err == nil {
		add(mCPUVCache, 1, "mode", mode)
	} else {
		fail("amd_x3d_mode", err)
	}

	if c.cfg.CPUPower {
		c.collectCPUEnergy(set)
	}
}

// collectCPUEnergy reports RAPL package energy. Failure shows up in
// amdcpu_rapl_success rather than as a scrape error, because the usual cause
// is the kernel's root-only default and not a fault.
func (c *Collector) collectCPUEnergy(set *expo.Set) {
	add := func(m metric, v float64, kv ...string) { set.Add(m.name, m.typ, m.help, v, kv...) }
	energy, err := amdcpu.ReadPackageEnergy(c.cfg.SysfsPath)
	add(mCPURAPLOK, b2f(err == nil))
	for _, e := range energy {
		add(mCPUEnergy, scaled(float64(e.Microjoule), 1e-6), "package", e.Package)
	}
	if err == nil {
		return
	}
	// Like the render node: a permission problem won't fix itself, so log once.
	if _, seen := c.warned.LoadOrStore("rapl", true); !seen {
		args := []any{"err", err}
		if errors.Is(err, fs.ErrPermission) {
			args = append(args, "hint", "energy_uj is readable only by root; see CPU power in the README")
		}
		c.log.Warn("cannot read CPU package energy", args...)
	}
}
