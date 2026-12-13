// Package amdcpu reads AMD CPU state from sysfs: k10temp temperatures, amd_pstate
// settings, the 3D V-Cache mode and the RAPL package energy counter.
//
// It is the CPU counterpart of package amdgpu and reuses that package's sysfs
// and hwmon readers. Everything comes from sysfs because the packaged systemd
// unit hides /proc/cpuinfo (ProcSubset=pid). All functions take the sysfs mount
// point, so tests can point them at a fake tree, and none keep state.
package amdcpu

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/o1crimsor1o/amd-collector/internal/amdgpu"
)

// modaliasRe matches the start of an AMD CPU's modalias. Vendor 0002 is
// X86_VENDOR_AMD; family and model are upper-case hex.
var modaliasRe = regexp.MustCompile(`^cpu:type:x86,ven0002fam([0-9A-F]+)mod([0-9A-F]+):`)

// Identity is the CPUID family and model, as /proc/cpuinfo would print them.
type Identity struct {
	Family uint64 // e.g. 26 for Zen 5
	Model  uint64 // e.g. 68 for Granite Ridge
}

// Identify returns the CPU's identity. It returns false if the CPU isn't an
// x86 AMD CPU or the kernel doesn't say.
func Identify(sysfs string) (Identity, bool) {
	s, err := amdgpu.ReadString(filepath.Join(sysfs, "devices", "system", "cpu", "modalias"))
	if err != nil {
		return Identity{}, false
	}
	m := modaliasRe.FindStringSubmatch(s)
	if m == nil {
		return Identity{}, false
	}
	family, err1 := strconv.ParseUint(m[1], 16, 32)
	model, err2 := strconv.ParseUint(m[2], 16, 32)
	if err1 != nil || err2 != nil {
		return Identity{}, false
	}
	return Identity{Family: family, Model: model}, true
}

// Temperature is one k10temp channel.
type Temperature struct {
	PCIAddr      string // the CPU's data fabric function, one per socket or die
	Sensor       string // "tctl", "tdie" or "tccdN"
	MilliCelsius int64
}

// ReadTemperatures returns every k10temp channel. The first unexpected error
// is returned alongside whatever was read.
func ReadTemperatures(sysfs string) ([]Temperature, error) {
	dirs, err := filepath.Glob(filepath.Join(sysfs, "class", "hwmon", "hwmon*"))
	if err != nil {
		return nil, err
	}
	var (
		out      []Temperature
		firstErr error
	)
	for _, dir := range dirs {
		if name, err := amdgpu.ReadString(filepath.Join(dir, "name")); err != nil || name != "k10temp" {
			continue
		}
		dev, err := filepath.EvalSymlinks(filepath.Join(dir, "device"))
		if err != nil {
			if !amdgpu.IsAbsent(err) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		sensors, err := amdgpu.ReadSensors(dir, "temp", "input")
		if err != nil && firstErr == nil {
			firstErr = err
		}
		for _, s := range sensors {
			out = append(out, Temperature{PCIAddr: filepath.Base(dev), Sensor: s.Label, MilliCelsius: s.Value})
		}
	}
	return out, firstErr
}

// PState is the global state of the amd_pstate driver.
type PState struct {
	Mode          string // "active", "passive", "guided" or "disable"
	PreferredCore string // "enabled", "disabled", or "" on kernels before 6.9
}

// ReadPState returns the amd_pstate driver state. The error satisfies
// amdgpu.IsAbsent if the kernel doesn't have the driver.
func ReadPState(sysfs string) (PState, error) {
	dir := filepath.Join(sysfs, "devices", "system", "cpu", "amd_pstate")
	mode, err := amdgpu.ReadString(filepath.Join(dir, "status"))
	if err != nil {
		return PState{}, err
	}
	prefcore, err := amdgpu.ReadString(filepath.Join(dir, "prefcore"))
	if err != nil && !amdgpu.IsAbsent(err) {
		return PState{}, err
	}
	return PState{Mode: mode, PreferredCore: prefcore}, nil
}

// CorePolicy holds one logical CPU's amd_pstate attributes.
type CorePolicy struct {
	CPU        int
	Preference string // energy_performance_preference; "" outside active mode
	Ranking    uint64 // preferred-core ranking, higher is favoured; valid if HasRanking
	HasRanking bool
}

// ReadCorePolicies returns the amd_pstate attributes of every logical CPU that
// has any, sorted by CPU number. The first unexpected error is returned
// alongside whatever was read.
func ReadCorePolicies(sysfs string) ([]CorePolicy, error) {
	dirs, err := filepath.Glob(filepath.Join(sysfs, "devices", "system", "cpu", "cpu[0-9]*", "cpufreq"))
	if err != nil {
		return nil, err
	}
	var (
		out      []CorePolicy
		firstErr error
	)
	note := func(err error) {
		if err != nil && !amdgpu.IsAbsent(err) && firstErr == nil {
			firstErr = err
		}
	}
	for _, dir := range dirs {
		cpu, err := strconv.Atoi(strings.TrimPrefix(filepath.Base(filepath.Dir(dir)), "cpu"))
		if err != nil {
			continue
		}
		p := CorePolicy{CPU: cpu}
		p.Preference, err = amdgpu.ReadString(filepath.Join(dir, "energy_performance_preference"))
		note(err)
		p.Ranking, err = amdgpu.ReadUint(filepath.Join(dir, "amd_pstate_prefcore_ranking"))
		note(err)
		p.HasRanking = err == nil
		if p.Preference != "" || p.HasRanking {
			out = append(out, p)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CPU < out[j].CPU })
	return out, firstErr
}

// ReadVCacheMode returns the 3D V-Cache preference, "frequency" or "cache".
// The error satisfies fs.ErrNotExist if the CPU or firmware has no such switch.
func ReadVCacheMode(sysfs string) (string, error) {
	// The ACPI device is AMDI0101:00; matching any instance avoids relying on that.
	paths, err := filepath.Glob(filepath.Join(sysfs, "bus", "platform", "drivers", "amd_x3d_vcache", "*", "amd_x3d_mode"))
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", fs.ErrNotExist
	}
	return amdgpu.ReadString(paths[0])
}

// PackageEnergy is one socket's cumulative energy use.
type PackageEnergy struct {
	Package    string // the N in RAPL's "package-N"
	Microjoule uint64 // wraps to 0 at max_energy_range_uj, about 65.5 kJ
}

// ReadPackageEnergy returns the RAPL energy counter of every CPU package. The
// powercap driver is called intel-rapl on AMD too.
//
// The "core" subzone is deliberately left out: AMD counts core energy per
// core, and powercap reads only one core's counter, so its value looks like a
// total for all cores but isn't.
//
// # Errors
//
// Returns fs.ErrNotExist if there are no package zones, and an error
// satisfying fs.ErrPermission if the counter is readable only by root, the
// kernel's default since the PLATYPUS attack (CVE-2020-12912).
func ReadPackageEnergy(sysfs string) ([]PackageEnergy, error) {
	zones, err := filepath.Glob(filepath.Join(sysfs, "class", "powercap", "intel-rapl:*"))
	if err != nil {
		return nil, err
	}
	var (
		out  []PackageEnergy
		errs []error
	)
	for _, zone := range zones {
		name, err := amdgpu.ReadString(filepath.Join(zone, "name"))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		pkg, ok := strings.CutPrefix(name, "package-")
		if !ok {
			continue
		}
		uj, err := amdgpu.ReadUint(filepath.Join(zone, "energy_uj"))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		out = append(out, PackageEnergy{Package: pkg, Microjoule: uj})
	}
	if len(out) == 0 && len(errs) == 0 {
		return nil, fmt.Errorf("no RAPL package zone in %s/class/powercap: %w", sysfs, fs.ErrNotExist)
	}
	return out, errors.Join(errs...)
}
