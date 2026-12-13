package amdgpu

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Sensor is one hwmon channel reading, e.g. temp2_input labelled "junction".
type Sensor struct {
	Channel int    // N in tempN_input
	Label   string // lower-cased tempN_label, or "tempN" if there is no label
	Value   int64  // raw hwmon units: milli-°C, µW, mV, Hz or RPM
}

var hwmonFileRe = regexp.MustCompile(`^([a-z]+)([0-9]+)_([a-z_]+)$`)

// ReadSensors returns every <kind>N_<attr> value in an hwmon directory,
// sorted by channel. Missing or unsupported channels are skipped silently;
// the first unexpected error is returned alongside whatever was read.
func ReadSensors(dir, kind, attr string) ([]Sensor, error) {
	matches, err := filepath.Glob(filepath.Join(dir, kind+"[0-9]*_"+attr))
	if err != nil {
		return nil, err
	}

	var (
		out      []Sensor
		firstErr error
		seen     = map[string]bool{}
	)
	for _, path := range matches {
		// The glob's * could also match "1_foo" in "power1_foo_cap"; the
		// regexp makes sure the name is exactly <kind><N>_<attr>.
		sub := hwmonFileRe.FindStringSubmatch(filepath.Base(path))
		if sub == nil || sub[1] != kind || sub[3] != attr {
			continue
		}
		ch, _ := strconv.Atoi(sub[2])

		v, err := ReadInt(path)
		if err != nil {
			if !IsAbsent(err) && firstErr == nil {
				firstErr = err
			}
			continue
		}

		label, err := ReadString(filepath.Join(dir, fmt.Sprintf("%s%d_label", kind, ch)))
		if err != nil || label == "" {
			label = fmt.Sprintf("%s%d", kind, ch)
		}
		label = strings.ToLower(label)
		// Two channels with the same label would produce a duplicate series.
		if seen[label] {
			label = fmt.Sprintf("%s_%d", label, ch)
		}
		seen[label] = true

		out = append(out, Sensor{Channel: ch, Label: label, Value: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Channel < out[j].Channel })
	return out, firstErr
}
