package amdgpu

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// MemKey identifies one drm-<kind>-<region> memory statistic.
type MemKey struct {
	Kind   string // memory (legacy, = resident), total, shared, resident, purgeable, active
	Region string // vram, gtt, cpu
}

// Client is the DRM usage of one process on one GPU, summed over all of the
// process's DRM clients (open files with distinct drm-client-id values).
type Client struct {
	PID    int
	Comm   string
	PDev   string            // PCI address; matches Card.PCIAddr
	Engine map[string]uint64 // drm-engine-<name>: cumulative busy time in ns
	Memory map[MemKey]uint64 // bytes
}

var memKinds = []string{"memory", "total", "shared", "resident", "purgeable", "active"}

// ScanFdinfo walks <procfs>/*/fd, keeps file descriptors that point at
// /dev/dri/*, and parses their fdinfo using the keys documented in the
// kernel's Documentation/gpu/drm-usage-stats.rst.
//
// Without root or CAP_SYS_PTRACE only the caller's own processes are visible;
// the others fail with EACCES and are skipped.
func ScanFdinfo(procfs string) ([]Client, error) {
	entries, err := os.ReadDir(procfs)
	if err != nil {
		return nil, err
	}

	type key struct {
		pid  int
		pdev string
	}
	agg := map[key]*Client{}
	var order []key
	// One DRM client can be reachable through several fds (dup, fork,
	// SCM_RIGHTS). drm-client-id is unique per device, so count each once.
	seenClient := map[string]bool{}

	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue // not a process directory
		}
		pdir := filepath.Join(procfs, e.Name())
		fds, err := os.ReadDir(filepath.Join(pdir, "fd"))
		if err != nil {
			continue // EACCES, or the process has exited
		}

		var comm string
		for _, fd := range fds {
			// Check the fd target before reading fdinfo: most fds are not
			// GPU fds, and readlink is cheaper than open+read.
			target, err := os.Readlink(filepath.Join(pdir, "fd", fd.Name()))
			if err != nil || !strings.HasPrefix(target, "/dev/dri/") {
				continue
			}
			info, err := parseFdinfo(filepath.Join(pdir, "fdinfo", fd.Name()))
			if err != nil || info.driver != "amdgpu" || info.pdev == "" {
				continue
			}
			if info.clientID != "" {
				ck := info.pdev + "/" + info.clientID
				if seenClient[ck] {
					continue
				}
				seenClient[ck] = true
			}

			if comm == "" {
				comm, _ = ReadString(filepath.Join(pdir, "comm"))
			}
			k := key{pid, info.pdev}
			c := agg[k]
			if c == nil {
				c = &Client{
					PID: pid, Comm: comm, PDev: info.pdev,
					Engine: map[string]uint64{}, Memory: map[MemKey]uint64{},
				}
				agg[k] = c
				order = append(order, k)
			}
			for name, ns := range info.engine {
				c.Engine[name] += ns
			}
			for mk, n := range info.memory {
				c.Memory[mk] += n
			}
		}
	}

	out := make([]Client, 0, len(order))
	for _, k := range order {
		out = append(out, *agg[k])
	}
	return out, nil
}

type fdinfo struct {
	driver, pdev, clientID string
	engine                 map[string]uint64
	memory                 map[MemKey]uint64
}

func parseFdinfo(path string) (*fdinfo, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseFdinfoText(b), nil
}

// parseFdinfoText parses fdinfo contents. It never fails: unknown or
// malformed lines are skipped.
func parseFdinfoText(b []byte) *fdinfo {
	fi := &fdinfo{engine: map[string]uint64{}, memory: map[MemKey]uint64{}}
	for _, line := range strings.Split(string(b), "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)

		switch {
		case k == "drm-driver":
			fi.driver = v
		case k == "drm-pdev":
			fi.pdev = v
		case k == "drm-client-id":
			fi.clientID = v
		case strings.HasPrefix(k, "drm-engine-"):
			name := strings.TrimPrefix(k, "drm-engine-")
			if strings.HasPrefix(name, "capacity-") {
				continue // drm-engine-capacity-<name> is a count, not time
			}
			if ns, err := strconv.ParseUint(strings.TrimSuffix(v, " ns"), 10, 64); err == nil {
				fi.engine[name] = ns
			}
		default:
			rest, ok := strings.CutPrefix(k, "drm-")
			if !ok {
				continue
			}
			kind, region, ok := strings.Cut(rest, "-")
			if !ok || !slices.Contains(memKinds, kind) {
				continue
			}
			if n, err := parseSize(v); err == nil {
				fi.memory[MemKey{Kind: kind, Region: region}] = n
			}
		}
	}
	return fi
}

// parseSize parses "<n>", "<n> KiB", "<n> MiB" or "<n> GiB" into bytes.
func parseSize(s string) (uint64, error) {
	f := strings.Fields(s)
	if len(f) == 0 || len(f) > 2 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	n, err := strconv.ParseUint(f[0], 10, 64)
	if err != nil {
		return 0, err
	}
	if len(f) == 1 {
		return n, nil
	}
	var shift uint
	switch f[1] {
	case "KiB":
		shift = 10
	case "MiB":
		shift = 20
	case "GiB":
		shift = 30
	default:
		return 0, fmt.Errorf("bad size unit %q", f[1])
	}
	if n > math.MaxUint64>>shift {
		return 0, fmt.Errorf("size %q overflows", s)
	}
	return n << shift, nil
}
