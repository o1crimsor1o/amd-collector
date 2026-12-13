package amdgpu

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Firmware is one entry of device/fw_version/.
type Firmware struct {
	Name    string // "smc", "mec", "sos", ... (file name without _fw_version)
	Version string // as printed by the driver, e.g. "0x00685000"
}

// ReadFirmware lists device/fw_version/*_fw_version. The driver caches these
// at load, so reading them does not touch the GPU.
func ReadFirmware(dev string) ([]Firmware, error) {
	files, err := filepath.Glob(filepath.Join(dev, "fw_version", "*_fw_version"))
	if err != nil {
		return nil, err
	}
	var out []Firmware
	var firstErr error
	for _, f := range files {
		v, err := ReadString(f)
		if err != nil {
			if !IsAbsent(err) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		name := strings.TrimSuffix(filepath.Base(f), "_fw_version")
		out = append(out, Firmware{Name: name, Version: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, firstErr
}

// PowerProfile is one workload profile from pp_power_profile_mode.
type PowerProfile struct {
	Index  int
	Name   string // BOOTUP_DEFAULT, 3D_FULL_SCREEN, POWER_SAVING, VIDEO, VR, COMPUTE, CUSTOM, WINDOW_3D
	Active bool
}

// Profile header lines look like " 1 3D_FULL_SCREEN*:" (SMU 11/13/14, "%2d
// %14s%s:") or "  1 3D_FULL_SCREEN*:   70 ..." (older powerplay). Per-clock
// coefficient lines start with "0(" and never match.
var profileRe = regexp.MustCompile(`^\s*(\d+)\s+([A-Z0-9_]+)\s*(\*)?\s*:`)

// ParsePowerProfiles parses pp_power_profile_mode.
func ParsePowerProfiles(text string) ([]PowerProfile, error) {
	var out []PowerProfile
	for _, line := range strings.Split(text, "\n") {
		m := profileRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		idx, _ := strconv.Atoi(m[1])
		out = append(out, PowerProfile{Index: idx, Name: m[2], Active: m[3] == "*"})
	}
	if len(out) == 0 && strings.TrimSpace(text) != "" {
		return nil, fmt.Errorf("pp_power_profile_mode: no profiles found")
	}
	return out, nil
}

// RASCount is one error counter from device/ras/<block>_err_count.
type RASCount struct {
	Block string // umc, gfx, sdma, mmhub, ...
	Type  string // ue (uncorrectable), ce (correctable), de (deferred)
	Count uint64
}

// ReadRAS reads every device/ras/*_err_count. The directory only exists on
// GPUs with RAS enabled, which in practice means Instinct and some Pro cards.
func ReadRAS(dev string) ([]RASCount, error) {
	files, err := filepath.Glob(filepath.Join(dev, "ras", "*_err_count"))
	if err != nil {
		return nil, err
	}
	var out []RASCount
	var firstErr error
	for _, f := range files {
		text, err := ReadString(f)
		if err != nil {
			if !IsAbsent(err) && firstErr == nil {
				firstErr = err
			}
			continue
		}
		block := strings.TrimSuffix(filepath.Base(f), "_err_count")
		// "ue: 0\nce: 0" or, on newer kernels, "ue: 0\nce: 0\nde: 0".
		for _, line := range strings.Split(text, "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 64)
			if err != nil {
				continue
			}
			out = append(out, RASCount{Block: block, Type: strings.TrimSpace(k), Count: n})
		}
	}
	return out, firstErr
}
