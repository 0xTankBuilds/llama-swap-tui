package api

import (
	"sort"
	"time"
)

// bytesPerMB converts the v279+ byte-denominated memory metrics to the MB
// denominators the snapshot types (and the UI) use.
const bytesPerMB = 1024 * 1024

// GpuMetricNames lists the series metrics that MergeGpuStats maps into
// GpuStat fields. Ownership and presence are tracked per metric.
var GpuMetricNames = []string{
	"gpu.util",
	"gpu.temp",
	"gpu.mem.temp",
	"gpu.fan",
	"gpu.power",
	"gpu.mem.used",
	"gpu.mem.total",
}

// IsSeriesFormat reports whether the response uses the time-series shape
// instead of the legacy sys_stats/gpu_stats snapshot lists. Now and
// WaitingForModel are series-only fields, so they still identify the server
// generation when the history is empty — e.g. the first poll after llama-swap
// restarted with no model loaded.
func (r *PerformanceResponse) IsSeriesFormat() bool {
	return len(r.Devices) > 0 || len(r.Series) > 0 || r.Now > 0 || r.WaitingForModel != nil
}

// IsDisabled reports whether the server explicitly says performance
// monitoring is off (llama-swap config `performance.disabled: true`).
// Legacy servers omit the field, which reads as "not disabled".
func (r *PerformanceResponse) IsDisabled() bool {
	return r.Enabled != nil && !*r.Enabled
}

// LatestMillis returns the newest sample timestamp across all series, or 0
// when there is no data. Used as the unix-millis ?after= cursor for v279+.
// Series whose value array cannot pair with its timestamps are skipped: the
// cursor may only advance past samples the merge actually consumed, or the
// next incremental poll would silently drop them.
func (r *PerformanceResponse) LatestMillis() int64 {
	var maxT int64
	for i := range r.Series {
		s := &r.Series[i]
		if n := len(s.T); n > 0 && n == len(s.V) && s.T[n-1] > maxT {
			maxT = s.T[n-1]
		}
	}
	return maxT
}

// HasSample reports whether the series has a paired timestamp and value. A
// length mismatch is a malformed response; the merge rejects it rather than
// panicking.
func (s *PerfSeries) HasSample() bool {
	return len(s.T) > 0 && len(s.T) == len(s.V)
}

// latest returns the newest value and its timestamp for one device/metric
// pair. Series arrays are chronological, so the last element is newest; a
// length mismatch (malformed response) yields ok=false rather than a panic.
func (r *PerformanceResponse) latest(device, metric string) (float64, int64, bool) {
	for i := range r.Series {
		s := &r.Series[i]
		if s.Device != device || s.Metric != metric {
			continue
		}
		if !s.HasSample() {
			return 0, 0, false
		}
		n := len(s.T)
		return s.V[n-1], s.T[n-1], true
	}
	return 0, 0, false
}

// devicesByKind returns the devices of the given kind sorted by index.
func (r *PerformanceResponse) devicesByKind(kind string) []PerfDevice {
	var out []PerfDevice
	for _, d := range r.Devices {
		if d.Kind == kind {
			out = append(out, d)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Index < out[j].Index })
	return out
}

// MergeGpuStats folds the v279+ series data into a per-GPU cache keyed by GPU
// index, updating field by field: a metric with a fresh sample in the
// response replaces its cached value; a metric without one keeps the cached
// value. Incremental (?after=) polls carry each metric on its own sampling
// interval, so a poll may deliver only gpu.util — replacing the whole
// snapshot would zero temperature, fan, power, and memory. Presence (not
// non-zeroness) decides: 0 is a legitimate reading for an idle GPU. GPUs with
// no samples at all are skipped, so known-good stats are never overwritten
// with zeros.
func (r *PerformanceResponse) MergeGpuStats(cache map[int]*GpuStat) {
	for _, d := range r.devicesByKind("gpu") {
		gs := cache[d.Index]
		// A nil presence map on an existing row came from the legacy snapshot
		// path: every field was populated. Keep that meaning for metrics a
		// series reply does not sample, and leave the map nil on a sampleless
		// reply so a live upgrade does not hide valid legacy values.
		legacy := gs != nil && gs.Present == nil
		if gs == nil {
			gs = &GpuStat{ID: d.Index}
		}
		gs.Name = d.Name
		var lastT int64
		found := false
		set := func(metric string, fn func(float64)) {
			if v, t, ok := r.latest(d.ID, metric); ok {
				if gs.Present == nil {
					gs.Present = make(map[string]bool, len(GpuMetricNames))
					if legacy {
						for _, name := range GpuMetricNames {
							gs.Present[name] = true
						}
					}
				}
				fn(v)
				gs.Present[metric] = true
				found = true
				if t > lastT {
					lastT = t
				}
			}
		}
		set("gpu.util", func(v float64) { gs.GpuUtilPct = v })
		set("gpu.temp", func(v float64) { gs.TempC = int(v) })
		set("gpu.mem.temp", func(v float64) { gs.VramTempC = int(v) })
		set("gpu.fan", func(v float64) { gs.FanSpeedPct = v })
		set("gpu.power", func(v float64) { gs.PowerDrawW = v })
		set("gpu.mem.used", func(v float64) { gs.MemUsedMB = int(v / bytesPerMB) })
		set("gpu.mem.total", func(v float64) { gs.MemTotalMB = int(v / bytesPerMB) })
		if !found {
			continue
		}
		if gs.MemTotalMB > 0 {
			gs.MemUtilPct = float64(gs.MemUsedMB) / float64(gs.MemTotalMB) * 100
		}
		gs.Timestamp = time.UnixMilli(lastT).UTC().Format(time.RFC3339Nano)
		cache[d.Index] = gs
	}
}

// MergeSysStat folds the v279+ system/cpu/net series into *dst, updating
// field by field like MergeGpuStats: metrics absent from an incremental
// response keep their cached values. *dst is allocated on first data.
func (r *PerformanceResponse) MergeSysStat(dst **SysStat) {
	sys := *dst
	fresh := sys == nil
	if fresh {
		sys = &SysStat{}
	}
	var lastT int64
	found := false
	seen := func(t int64) {
		found = true
		if t > lastT {
			lastT = t
		}
	}
	set := func(device, metric string, fn func(float64)) {
		if v, t, ok := r.latest(device, metric); ok {
			fn(v)
			seen(t)
		}
	}

	for _, d := range r.Devices {
		if d.Kind != "system" {
			continue
		}
		set(d.ID, "load.1m", func(v float64) { sys.LoadAvg1 = v })
		set(d.ID, "load.5m", func(v float64) { sys.LoadAvg5 = v })
		set(d.ID, "load.15m", func(v float64) { sys.LoadAvg15 = v })
		set(d.ID, "mem.total", func(v float64) { sys.MemTotalMB = int(v / bytesPerMB) })
		set(d.ID, "mem.used", func(v float64) { sys.MemUsedMB = int(v / bytesPerMB) })
		set(d.ID, "mem.free", func(v float64) { sys.MemFreeMB = int(v / bytesPerMB) })
		set(d.ID, "swap.total", func(v float64) { sys.SwapTotalMB = int(v / bytesPerMB) })
		set(d.ID, "swap.used", func(v float64) { sys.SwapUsedMB = int(v / bytesPerMB) })
	}

	// Per-core utilization: one cpu device each, addressed by core index so a
	// partial refresh updates only the cores that reported.
	for _, c := range r.devicesByKind("cpu") {
		if v, t, ok := r.latest(c.ID, "cpu.util"); ok {
			for len(sys.CPUUtilPerCore) <= c.Index {
				sys.CPUUtilPerCore = append(sys.CPUUtilPerCore, 0)
			}
			sys.CPUUtilPerCore[c.Index] = v
			seen(t)
		}
	}

	// Network I/O per interface, merged by interface name.
	for _, d := range r.devicesByKind("net") {
		rx, rxT, haveRx := r.latest(d.ID, "net.recv")
		tx, txT, haveTx := r.latest(d.ID, "net.sent")
		if !haveRx && !haveTx {
			continue
		}
		idx := -1
		for i := range sys.NetIO {
			if sys.NetIO[i].Name == d.Name {
				idx = i
				break
			}
		}
		if idx < 0 {
			sys.NetIO = append(sys.NetIO, NetIOStat{Name: d.Name})
			idx = len(sys.NetIO) - 1
		}
		if haveRx {
			sys.NetIO[idx].BytesRecv = int64(rx)
			seen(rxT)
		}
		if haveTx {
			sys.NetIO[idx].BytesSent = int64(tx)
			seen(txT)
		}
	}

	if !found {
		// A poll with no system metrics keeps the cached snapshot untouched;
		// an empty fresh model stays nil.
		if !fresh {
			*dst = sys
		}
		return
	}
	sys.Timestamp = time.UnixMilli(lastT).UTC().Format(time.RFC3339Nano)
	*dst = sys
}
