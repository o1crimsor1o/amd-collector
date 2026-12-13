package amdgpu

import (
	"os"
	"testing"
)

// The parsers below read data from the kernel (gpu_metrics, sysfs text) or
// from files other users' processes influence (fdinfo). None may panic on
// any input. Run longer with: go test -fuzz=FuzzName ./internal/amdgpu

func FuzzDecodeGPUMetrics(f *testing.F) {
	if b, err := os.ReadFile("testdata/gpu_metrics_v1_3.bin"); err == nil {
		f.Add(b)
	}
	f.Add([]byte{120, 0, 1, 3})
	f.Add([]byte{255, 255, 1, 2})
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := DecodeGPUMetrics(b)
		if err == nil && (m == nil || int(m.StructureSize) < sizeV1_1) {
			t.Fatalf("accepted an impossible table: %+v", m)
		}
	})
}

func FuzzParseDPM(f *testing.F) {
	f.Add("S: 19Mhz\n0: 500Mhz\n1: 2970Mhz *\n")
	f.Add("0: 2.5GT/s, x16 *")
	f.Fuzz(func(t *testing.T, s string) { ParseDPM(s) })
}

func FuzzParseFdinfo(f *testing.F) {
	f.Add([]byte("drm-driver:\tamdgpu\ndrm-pdev:\t0000:03:00.0\ndrm-client-id:\t7\ndrm-engine-gfx:\t1000 ns\ndrm-memory-vram:\t1024 KiB\n"))
	f.Add([]byte("drm-total-:\t\ndrm--:\nkey without colon\n"))
	f.Fuzz(func(t *testing.T, b []byte) { parseFdinfoText(b) })
}

func FuzzParsePowerProfiles(f *testing.F) {
	f.Add(" 0 BOOTUP_DEFAULT :\n 1 3D_FULL_SCREEN*:\n")
	f.Fuzz(func(t *testing.T, s string) { ParsePowerProfiles(s) })
}

func FuzzParseSize(f *testing.F) {
	f.Add("1024 KiB")
	f.Add("18446744073709551615 GiB")
	f.Fuzz(func(t *testing.T, s string) { parseSize(s) })
}
