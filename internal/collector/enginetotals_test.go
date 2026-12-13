package collector

import (
	"testing"

	"github.com/o1crimsor1o/amd-collector/internal/amdgpu"
)

// gfxClient builds a process with the given gfx time per DRM client.
func gfxClient(pid int, start uint64, gfx map[string]uint64) amdgpu.Client {
	c := amdgpu.Client{PID: pid, Start: start, PDev: "gpu", ByClient: map[string]map[string]uint64{}}
	for id, ns := range gfx {
		c.ByClient[id] = map[string]uint64{"gfx": ns}
	}
	return c
}

// Engine time must keep counting up when a process closes one of its DRM
// clients, and must start over for a new process that reuses the PID.
func TestEngineTotalsMonotonic(t *testing.T) {
	var e engineTotals
	for i, step := range []struct {
		client amdgpu.Client
		want   uint64
	}{
		{gfxClient(1, 10, map[string]uint64{"a": 100, "b": 5}), 105},
		{gfxClient(1, 10, map[string]uint64{"a": 110, "b": 5}), 115},
		{gfxClient(1, 10, map[string]uint64{"a": 120}), 125}, // b closed
		{gfxClient(1, 10, map[string]uint64{"a": 120, "c": 7}), 132},
		{gfxClient(1, 99, map[string]uint64{"d": 3}), 3}, // PID reused
	} {
		cs := []amdgpu.Client{step.client}
		e.update(cs)
		if got := cs[0].Engine["gfx"]; got != step.want {
			t.Errorf("step %d: gfx = %d, want %d", i, got, step.want)
		}
	}
	if len(e.last) != 1 || len(e.totals) != 1 {
		t.Errorf("closed clients are still tracked: %+v", e)
	}
}

// A DRM client that moves to another process brings only its new usage.
func TestEngineTotalsTransferredClient(t *testing.T) {
	var e engineTotals
	e.update([]amdgpu.Client{
		gfxClient(1, 1, map[string]uint64{"shared": 1000}),
		gfxClient(2, 2, map[string]uint64{"own": 10}),
	})
	cs := []amdgpu.Client{gfxClient(2, 2, map[string]uint64{"own": 10, "shared": 1001})}
	e.update(cs)
	if got := cs[0].Engine["gfx"]; got != 11 {
		t.Errorf("gfx = %d, want 11", got)
	}
}
