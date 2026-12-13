// Package amdgpu reads AMD GPU state from the amdgpu kernel driver's sysfs,
// hwmon and procfs interfaces. It never runs external programs and needs no cgo.
package amdgpu

import (
	"errors"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// IsAbsent reports whether err means "this attribute is not available on this
// GPU or kernel right now" rather than a real failure:
//   - EINVAL, EOPNOTSUPP, ENODATA: exists in sysfs but not implemented for this ASIC.
//   - ENODEV: the GPU went away mid-scrape.
//   - EBUSY: the GPU is resetting or suspending (amdgpu_pm_dev_state_check).
//   - EPERM: newer kernels refuse, instead of waking, a runtime-suspended GPU
//     (amdgpu_pm_get_access_if_active). Every attribute read here is
//     world-readable, so EPERM never means a real permission problem.
func IsAbsent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) ||
		errors.Is(err, syscall.EINVAL) ||
		errors.Is(err, syscall.EOPNOTSUPP) ||
		errors.Is(err, syscall.ENODATA) ||
		errors.Is(err, syscall.ENODEV) ||
		errors.Is(err, syscall.EBUSY) ||
		errors.Is(err, syscall.EPERM)
}

// ReadString returns the whitespace-trimmed contents of a sysfs file.
func ReadString(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(b)), nil
}

// ReadUint parses a sysfs file holding one unsigned decimal integer.
func ReadUint(path string) (uint64, error) {
	s, err := ReadString(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseUint(s, 10, 64)
}

// ReadInt parses a sysfs file holding one signed decimal integer
// (hwmon temperatures can be negative).
func ReadInt(path string) (int64, error) {
	s, err := ReadString(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(s, 10, 64)
}
