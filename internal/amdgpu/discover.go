package amdgpu

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
)

// Card is one DRM card bound to the amdgpu driver.
type Card struct {
	Name       string // "card1"
	Index      int    // 1
	DevicePath string // <sysfs>/class/drm/card1/device
	PCIAddr    string // "0000:03:00.0"
	HwmonPath  string // <DevicePath>/hwmon/hwmonN, or "" if the card has none
	RenderNode string // "renderD128", or "" if the card has none
}

// cardRe matches primary DRM nodes only. Connectors such as "card1-DP-1" and
// render nodes ("renderD128") also live in /sys/class/drm and must be skipped.
var cardRe = regexp.MustCompile(`^card([0-9]+)$`)

// Discover lists amdgpu cards under <sysfs>/class/drm, sorted by index.
// It runs on every scrape, so GPU resets, hotplug and driver rebinds are picked up.
func Discover(sysfs string) ([]Card, error) {
	base := filepath.Join(sysfs, "class", "drm")
	entries, err := os.ReadDir(base)
	if err != nil {
		return nil, err
	}

	var cards []Card
	for _, e := range entries {
		m := cardRe.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		dev := filepath.Join(base, e.Name(), "device")

		// device/driver is a symlink to .../drivers/<name>; only keep amdgpu.
		drv, err := os.Readlink(filepath.Join(dev, "driver"))
		if err != nil || filepath.Base(drv) != "amdgpu" {
			continue
		}

		idx, _ := strconv.Atoi(m[1])
		c := Card{Name: e.Name(), Index: idx, DevicePath: dev}

		// device is a symlink into /sys/devices/pci.../0000:03:00.0.
		if real, err := filepath.EvalSymlinks(dev); err == nil {
			c.PCIAddr = filepath.Base(real)
		}

		// amdgpu registers exactly one hwmon device per GPU.
		if hw, _ := filepath.Glob(filepath.Join(dev, "hwmon", "hwmon[0-9]*")); len(hw) > 0 {
			c.HwmonPath = hw[0]
		}
		// The render node for the same GPU is listed beside cardN.
		if rn, _ := filepath.Glob(filepath.Join(dev, "drm", "renderD[0-9]*")); len(rn) > 0 {
			c.RenderNode = filepath.Base(rn[0])
		}
		cards = append(cards, c)
	}
	sort.Slice(cards, func(i, j int) bool { return cards[i].Index < cards[j].Index })
	return cards, nil
}
