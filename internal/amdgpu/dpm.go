package amdgpu

import (
	"fmt"
	"strconv"
	"strings"
)

// DPMLevel is one line of a pp_dpm_<clock> file, e.g. "1: 2450Mhz *".
type DPMLevel struct {
	Index  int // -1 for the deep-sleep "S:" line some ASICs print
	MHz    uint64
	Active bool // the line ends with "*"
}

// ParseDPM parses the contents of pp_dpm_sclk, pp_dpm_mclk, pp_dpm_fclk or
// pp_dpm_socclk. (pp_dpm_pcie uses a different format and is not handled.)
func ParseDPM(text string) ([]DPMLevel, error) {
	var levels []DPMLevel
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		idxStr, rest, ok := strings.Cut(line, ":")
		if !ok {
			return nil, fmt.Errorf("dpm: malformed line %q", line)
		}
		fields := strings.Fields(rest)
		if len(fields) == 0 {
			return nil, fmt.Errorf("dpm: no frequency in %q", line)
		}

		lvl := DPMLevel{Index: -1}
		if idxStr = strings.TrimSpace(idxStr); idxStr != "S" {
			n, err := strconv.Atoi(idxStr)
			if err != nil {
				return nil, fmt.Errorf("dpm: bad level %q: %w", idxStr, err)
			}
			lvl.Index = n
		}

		mhzStr, ok := strings.CutSuffix(strings.ToLower(fields[0]), "mhz")
		if !ok {
			return nil, fmt.Errorf("dpm: unexpected unit in %q", line)
		}
		mhz, err := strconv.ParseUint(mhzStr, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("dpm: bad frequency in %q: %w", line, err)
		}
		lvl.MHz = mhz
		lvl.Active = fields[len(fields)-1] == "*"
		levels = append(levels, lvl)
	}
	return levels, nil
}

// MaxDPMClock returns the highest frequency the DPM table itself lists, in
// MHz, ignoring the deep-sleep line. It returns false if there are no levels.
//
// Only the first and last levels are compared. For clocks without discrete
// levels the kernel prints minimum, current and maximum, and the current clock
// can boost past the listed maximum ("0: 500Mhz", "1: 3243Mhz *",
// "2: 2520Mhz" on Navi 48), so an inner line may be a live reading. Tables are
// monotonic, so the true maximum is always at one end.
func MaxDPMClock(levels []DPMLevel) (uint64, bool) {
	first, last := -1, -1
	for i, l := range levels {
		if l.Index < 0 {
			continue
		}
		if first < 0 {
			first = i
		}
		last = i
	}
	if first < 0 {
		return 0, false
	}
	return max(levels[first].MHz, levels[last].MHz), true
}
