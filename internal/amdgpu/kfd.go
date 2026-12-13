package amdgpu

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// KFD is the kernel side of ROCm/HIP/OpenCL compute. It publishes per-process
// statistics under /sys/class/kfd/kfd/proc/<pid>/, mode 0444, so no ROCm
// library and no extra privileges are needed to read them.

// KFDUsage is one compute process's use of one GPU.
type KFDUsage struct {
	PID     int
	Comm    string
	GPUID   uint32
	PCIAddr string

	VRAMBytes uint64 // vram_<gpuid>

	HasSDMA    bool
	SDMAMicros uint64 // sdma_<gpuid>: cumulative SDMA (copy engine) busy time, µs

	HasEvicted bool
	EvictedMs  uint64 // stats_<gpuid>/evicted_ms: total time the process's queues were evicted

	HasCUOccupancy bool
	CUOccupancy    uint64 // stats_<gpuid>/cu_occupancy: CUs currently busy with this process's waves

	HasCounters             bool
	Faults, PageIn, PageOut uint64 // counters_<gpuid>/*: SVM page faults and migrations
}

// KFDTopology maps KFD gpu_id to PCI address using
// /sys/class/kfd/kfd/topology/nodes/*/{gpu_id,properties}. CPU nodes have
// gpu_id 0 and are skipped.
func KFDTopology(sysfs string) (map[uint32]string, error) {
	nodes, err := filepath.Glob(filepath.Join(sysfs, "class", "kfd", "kfd", "topology", "nodes", "*"))
	if err != nil {
		return nil, err
	}
	out := map[uint32]string{}
	for _, n := range nodes {
		idStr, err := ReadString(filepath.Join(n, "gpu_id"))
		if err != nil {
			continue
		}
		// gpu_id is a u32; a wider value must not be truncated onto another GPU's ID.
		id, err := strconv.ParseUint(idStr, 10, 32)
		if err != nil || id == 0 {
			continue
		}
		props, err := ReadString(filepath.Join(n, "properties"))
		if err != nil {
			continue
		}
		var loc, domain uint64
		var haveLoc bool
		for _, line := range strings.Split(props, "\n") {
			f := strings.Fields(line)
			if len(f) != 2 {
				continue
			}
			switch f[0] {
			case "location_id": // PCI_DEVID(bus, devfn) = bus<<8 | devfn
				loc, _ = strconv.ParseUint(f[1], 10, 32)
				haveLoc = true
			case "domain":
				domain, _ = strconv.ParseUint(f[1], 10, 32)
			}
		}
		if !haveLoc {
			continue
		}
		out[uint32(id)] = fmt.Sprintf("%04x:%02x:%02x.%x", domain, loc>>8, (loc>>3)&0x1f, loc&7)
	}
	return out, nil
}

// ScanKFD reads every KFD process. readHW decides, per PCI address, whether
// attributes that query the hardware (sdma_*, cu_occupancy) may be read;
// the collector passes false for runtime-suspended GPUs.
func ScanKFD(sysfs, procfs string, topo map[uint32]string, readHW func(pci string) bool) ([]KFDUsage, error) {
	base := filepath.Join(sysfs, "class", "kfd", "kfd", "proc")
	procs, err := os.ReadDir(base)
	if err != nil {
		return nil, err // ENOENT when amdkfd isn't loaded; callers treat as absent
	}
	var out []KFDUsage
	for _, p := range procs {
		pid, err := strconv.Atoi(p.Name())
		if err != nil {
			continue
		}
		dir := filepath.Join(base, p.Name())
		vrams, _ := filepath.Glob(filepath.Join(dir, "vram_*"))
		if len(vrams) == 0 {
			continue
		}
		comm, _ := ReadString(filepath.Join(procfs, p.Name(), "comm"))

		for _, vf := range vrams {
			idStr := strings.TrimPrefix(filepath.Base(vf), "vram_")
			id64, err := strconv.ParseUint(idStr, 10, 32)
			if err != nil {
				continue
			}
			u := KFDUsage{PID: pid, Comm: comm, GPUID: uint32(id64), PCIAddr: topo[uint32(id64)]}
			if u.VRAMBytes, err = ReadUint(vf); err != nil {
				continue // the process exited between readdir and read
			}

			if readHW(u.PCIAddr) {
				if v, err := ReadUint(filepath.Join(dir, "sdma_"+idStr)); err == nil {
					u.HasSDMA, u.SDMAMicros = true, v
				}
				if v, err := ReadUint(filepath.Join(dir, "stats_"+idStr, "cu_occupancy")); err == nil {
					u.HasCUOccupancy, u.CUOccupancy = true, v
				}
			}
			if v, err := ReadUint(filepath.Join(dir, "stats_"+idStr, "evicted_ms")); err == nil {
				u.HasEvicted, u.EvictedMs = true, v
			}
			cdir := filepath.Join(dir, "counters_"+idStr)
			f, e1 := ReadUint(filepath.Join(cdir, "faults"))
			pi, e2 := ReadUint(filepath.Join(cdir, "page_in"))
			po, e3 := ReadUint(filepath.Join(cdir, "page_out"))
			if e1 == nil && e2 == nil && e3 == nil {
				u.HasCounters, u.Faults, u.PageIn, u.PageOut = true, f, pi, po
			}
			out = append(out, u)
		}
	}
	return out, nil
}
