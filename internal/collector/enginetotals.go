package collector

import "github.com/o1crimsor1o/amd-collector/internal/amdgpu"

// engineTotals turns per-DRM-client engine times into per-process counters
// that never decrease. A plain sum over the open clients drops whenever one
// closes, which Prometheus reads as a counter reset and answers with a false
// spike in rate().
//
// Its size is bounded by the number of DRM clients open at the last scan. The
// zero value is ready to use. It is not safe for concurrent use.
type engineTotals struct {
	last   map[drmClient]map[string]uint64  // engine ns of each client at the last scan
	totals map[gpuProcess]map[string]uint64 // running engine ns of each process
}

// drmClient identifies one DRM client: IDs are unique per GPU.
type drmClient struct{ pdev, id string }

// gpuProcess identifies one process on one GPU. The start time tells apart two
// processes that had the same PID.
type gpuProcess struct {
	pid   int
	start uint64
	pdev  string
}

// update adds the time each client used since the last scan to its process's
// total and replaces Engine in clients with those totals. Processes and
// clients missing from this scan are forgotten.
func (e *engineTotals) update(clients []amdgpu.Client) {
	last := make(map[drmClient]map[string]uint64, len(clients))
	totals := make(map[gpuProcess]map[string]uint64, len(clients))
	for i := range clients {
		cl := &clients[i]
		proc := gpuProcess{cl.PID, cl.Start, cl.PDev}
		total := map[string]uint64{}
		for engine, ns := range e.totals[proc] {
			total[engine] = ns
		}
		for id, engines := range cl.ByClient {
			key := drmClient{cl.PDev, id}
			last[key] = engines
			// Looked up by client, not by process: a client handed to
			// another process must not bring its whole history along.
			prev := e.last[key]
			for engine, ns := range engines {
				delta := ns
				if ns >= prev[engine] {
					delta = ns - prev[engine]
				}
				total[engine] += delta
			}
		}
		totals[proc] = total
		cl.Engine = total
	}
	e.last, e.totals = last, totals
}
