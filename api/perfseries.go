package api

import (
	"sort"
	"time"
)

// bytesPerMB converts the v279+ byte-denominated memory metrics to the MB
// denominators the snapshot types (and the UI) use.
const bytesPerMB = 1024 * 1024

// IsSeriesFormat reports whether the response uses the v279+ time-series
// shape instead of the legacy sys_stats/gpu_stats snapshot lists.
func (r *PerformanceResponse) IsSeriesFormat() bool {
	return len(r.Devices) > 0 || len(r.Series) > 0
}

// IsDisabled reports whether the server explicitly says performance
// monitoring is off (llama-swap config `performance.disabled: true`).
// Legacy servers omit the field, which reads as "not disabled".
func (r *PerformanceResponse) IsDisabled() bool {
	return r.Enabled != nil && !*r.Enabled
}

// LatestMillis returns the newest sample timestamp across all series, or 0
// when there is no data. Used as the unix-millis ?after= cursor for v279+.
func (r *PerformanceResponse) LatestMillis() int64 {
	var maxT int64
	for i := range r.Series {
		s := &r.Series[i]
		if n := len(s.T); n > 0 && s.T[n-1] > maxT {
			maxT = s.T[n-1]
		}
	}
	return maxT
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
		n := len(s.T)
		if n == 0 || n != len(s.V) {
			return 0, 0, false
		}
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

// GpuStatsFromSeries converts the v279+ series data into per-GPU snapshots.
// GPUs with no samples in the response are omitted, so an incremental poll
// (filtered by ?after=) never overwrites known-good stats with zeros.
func (r *PerformanceResponse) GpuStatsFromSeries() []GpuStat {
	gpus := r.devicesByKind("gpu")
	out := make([]GpuStat, 0, len(gpus))
	for _, d := range gpus {
		var (
			gs    GpuStat
			lastT int64
			found bool
		)
		seen := func(v int64) {
			if v > lastT {
				lastT = v
			}
			found = true
		}
		gs.ID = d.Index
		gs.Name = d.Name
		if v, t, ok := r.latest(d.ID, "gpu.util"); ok {
			gs.GpuUtilPct = v
			seen(t)
		}
		if v, t, ok := r.latest(d.ID, "gpu.temp"); ok {
			gs.TempC = int(v)
			seen(t)
		}
		if v, t, ok := r.latest(d.ID, "gpu.fan"); ok {
			gs.FanSpeedPct = v
			seen(t)
		}
		if v, t, ok := r.latest(d.ID, "gpu.power"); ok {
			gs.PowerDrawW = v
			seen(t)
		}
		used, usedT, haveUsed := r.latest(d.ID, "gpu.mem.used")
		total, totalT, haveTotal := r.latest(d.ID, "gpu.mem.total")
		if haveUsed {
			gs.MemUsedMB = int(used / bytesPerMB)
			seen(usedT)
		}
		if haveTotal {
			gs.MemTotalMB = int(total / bytesPerMB)
			seen(totalT)
		}
		if haveUsed && haveTotal && total > 0 {
			gs.MemUtilPct = used / total * 100
		}
		if !found {
			continue
		}
		gs.Timestamp = time.UnixMilli(lastT).UTC().Format(time.RFC3339Nano)
		out = append(out, gs)
	}
	return out
}

// SysStatFromSeries converts the v279+ series data into a system snapshot.
// Returns nil when the response carries no system metrics at all.
func (r *PerformanceResponse) SysStatFromSeries() *SysStat {
	var (
		sys   SysStat
		lastT int64
		found bool
	)
	seen := func(v int64) {
		if v > lastT {
			lastT = v
		}
		found = true
	}

	for _, d := range r.Devices {
		if d.Kind == "system" {
			if v, t, ok := r.latest(d.ID, "load.1m"); ok {
				sys.LoadAvg1 = v
				seen(t)
			}
			if v, t, ok := r.latest(d.ID, "load.5m"); ok {
				sys.LoadAvg5 = v
				seen(t)
			}
			if v, t, ok := r.latest(d.ID, "load.15m"); ok {
				sys.LoadAvg15 = v
				seen(t)
			}
			if v, t, ok := r.latest(d.ID, "mem.total"); ok {
				sys.MemTotalMB = int(v / bytesPerMB)
				seen(t)
			}
			if v, t, ok := r.latest(d.ID, "mem.used"); ok {
				sys.MemUsedMB = int(v / bytesPerMB)
				seen(t)
			}
			if v, t, ok := r.latest(d.ID, "mem.free"); ok {
				sys.MemFreeMB = int(v / bytesPerMB)
				seen(t)
			}
			if v, t, ok := r.latest(d.ID, "swap.total"); ok {
				sys.SwapTotalMB = int(v / bytesPerMB)
				seen(t)
			}
			if v, t, ok := r.latest(d.ID, "swap.used"); ok {
				sys.SwapUsedMB = int(v / bytesPerMB)
				seen(t)
			}
		}
	}

	// Per-core utilization: one cpu device each, ordered by core index.
	if cores := r.devicesByKind("cpu"); len(cores) > 0 {
		util := make([]float64, 0, len(cores))
		for _, c := range cores {
			if v, t, ok := r.latest(c.ID, "cpu.util"); ok {
				util = append(util, v)
				seen(t)
			}
		}
		if len(util) > 0 {
			sys.CPUUtilPerCore = util
		}
	}

	// Network I/O per interface.
	for _, d := range r.devicesByKind("net") {
		rx, rxT, haveRx := r.latest(d.ID, "net.recv")
		tx, txT, haveTx := r.latest(d.ID, "net.sent")
		if !haveRx && !haveTx {
			continue
		}
		if haveRx {
			seen(rxT)
		}
		if haveTx {
			seen(txT)
		}
		sys.NetIO = append(sys.NetIO, NetIOStat{
			Name:      d.Name,
			BytesRecv: int64(rx),
			BytesSent: int64(tx),
		})
	}

	if !found {
		return nil
	}
	sys.Timestamp = time.UnixMilli(lastT).UTC().Format(time.RFC3339Nano)
	return &sys
}
