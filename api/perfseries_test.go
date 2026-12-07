package api

import (
	"encoding/json"
	"testing"
	"time"
)

// v279RealishPayload mirrors the shape GET /api/performance returns on
// llama-swap v279+: devices + series with unix-millisecond timestamps.
const v279RealishPayload = `{"enabled":true,"now":1796461516536,
 "devices":[
   {"id":"system","kind":"system","index":0,"name":"system"},
   {"id":"cpu:0","kind":"cpu","index":0,"name":"core 0"},
   {"id":"cpu:1","kind":"cpu","index":1,"name":"core 1"},
   {"id":"net:eth0","kind":"net","index":1,"name":"eth0"},
   {"id":"pci:0000:01:00.0","kind":"gpu","index":0,"name":"NVIDIA GeForce RTX 2070 SUPER"},
   {"id":"pci:0000:02:00.0","kind":"gpu","index":1,"name":"NVIDIA GeForce RTX 3080"}],
 "series":[
   {"device":"system","metric":"load.1m","unit":"","source":"sysmon","t":[1796461504764,1796461509764],"v":[0.42,0.97]},
   {"device":"system","metric":"load.5m","unit":"","source":"sysmon","t":[1796461509764],"v":[0.88]},
   {"device":"system","metric":"load.15m","unit":"","source":"sysmon","t":[1796461509764],"v":[0.7]},
   {"device":"system","metric":"mem.total","unit":"bytes","source":"sysmon","t":[1796461509764],"v":[34359738368]},
   {"device":"system","metric":"mem.used","unit":"bytes","source":"sysmon","t":[1796461509764],"v":[17179869184]},
   {"device":"system","metric":"mem.free","unit":"bytes","source":"sysmon","t":[1796461509764],"v":[8589934592]},
   {"device":"system","metric":"swap.total","unit":"bytes","source":"sysmon","t":[1796461509764],"v":[8589934592]},
   {"device":"system","metric":"swap.used","unit":"bytes","source":"sysmon","t":[1796461509764],"v":[429496729]},
   {"device":"cpu:0","metric":"cpu.util","unit":"percent","source":"sysmon","t":[1796461509764],"v":[32.7]},
   {"device":"cpu:1","metric":"cpu.util","unit":"percent","source":"sysmon","t":[1796461509764],"v":[73.7]},
   {"device":"net:eth0","metric":"net.recv","unit":"bytes","source":"sysmon","t":[1796461509764],"v":[1645340]},
   {"device":"net:eth0","metric":"net.sent","unit":"bytes","source":"sysmon","t":[1796461509764],"v":[6878525]},
   {"device":"pci:0000:01:00.0","metric":"gpu.util","unit":"percent","source":"nvidia-smi","t":[1796461504764,1796461509764],"v":[0,89]},
   {"device":"pci:0000:01:00.0","metric":"gpu.temp","unit":"celsius","source":"nvidia-smi","t":[1796461509764],"v":[68]},
   {"device":"pci:0000:01:00.0","metric":"gpu.fan","unit":"percent","source":"nvidia-smi","t":[1796461509764],"v":[51]},
   {"device":"pci:0000:01:00.0","metric":"gpu.power","unit":"watts","source":"nvidia-smi","t":[1796461509764],"v":[310.88]},
   {"device":"pci:0000:01:00.0","metric":"gpu.mem.used","unit":"bytes","source":"nvidia-smi","t":[1796461509764],"v":[19159580672]},
   {"device":"pci:0000:01:00.0","metric":"gpu.mem.total","unit":"bytes","source":"nvidia-smi","t":[1796461509764],"v":[21474836480]},
   {"device":"pci:0000:02:00.0","metric":"gpu.util","unit":"percent","source":"nvidia-smi","t":[1796461509764],"v":[42.5]},
   {"device":"pci:0000:02:00.0","metric":"gpu.mem.used","unit":"bytes","source":"nvidia-smi","t":[1796461509764],"v":[10737418240]},
   {"device":"pci:0000:02:00.0","metric":"gpu.mem.total","unit":"bytes","source":"nvidia-smi","t":[1796461509764],"v":[21474836480]}]}`

func decodeV279(t *testing.T) *PerformanceResponse {
	t.Helper()
	var resp PerformanceResponse
	if err := json.Unmarshal([]byte(v279RealishPayload), &resp); err != nil {
		t.Fatalf("decode fixture: %v", err)
	}
	if !resp.IsSeriesFormat() {
		t.Fatal("fixture not detected as series format")
	}
	return &resp
}

func TestPerformanceResponseDetectsSeriesFormat(t *testing.T) {
	legacy := PerformanceResponse{
		SysStats: []SysStat{{Timestamp: "2026-11-11T08:00:00Z"}},
		GpuStats: []GpuStat{{ID: 0}},
	}
	if legacy.IsSeriesFormat() {
		t.Error("legacy snapshot response misdetected as series")
	}
	empty := PerformanceResponse{}
	if empty.IsSeriesFormat() {
		t.Error("empty response misdetected as series")
	}
	// A series server whose history is empty still carries now/waitingForModel;
	// the TUI needs the generation to process a paused GPU monitor.
	emptyHistory := PerformanceResponse{Now: 1796461509764, WaitingForModel: []string{}}
	if !emptyHistory.IsSeriesFormat() {
		t.Error("empty series response (now/waitingForModel only) not detected")
	}
}

func mergeGpus(t *testing.T, resp *PerformanceResponse) map[int]*GpuStat {
	t.Helper()
	cache := map[int]*GpuStat{}
	resp.MergeGpuStats(cache)
	return cache
}

func TestMergeGpuStats(t *testing.T) {
	resp := decodeV279(t)
	gpus := mergeGpus(t, resp)
	if len(gpus) != 2 {
		t.Fatalf("got %d GPU stats, want 2", len(gpus))
	}

	g0 := gpus[0]
	if g0 == nil || g0.ID != 0 || g0.Name != "NVIDIA GeForce RTX 2070 SUPER" {
		t.Fatalf("GPU0 identity = %+v", g0)
	}
	if g0.GpuUtilPct != 89 {
		t.Errorf("GPU0 util = %v, want newest sample 89", g0.GpuUtilPct)
	}
	if g0.TempC != 68 {
		t.Errorf("GPU0 temp = %d, want 68", g0.TempC)
	}
	if g0.FanSpeedPct != 51 {
		t.Errorf("GPU0 fan = %v, want 51", g0.FanSpeedPct)
	}
	if g0.PowerDrawW != 310.88 {
		t.Errorf("GPU0 power = %v, want 310.88", g0.PowerDrawW)
	}
	// 19159580672 / 1MiB = 18272 MB; 21474836480 / 1MiB = 20480 MB
	if g0.MemUsedMB != 18272 || g0.MemTotalMB != 20480 {
		t.Errorf("GPU0 vram = %d/%d MB, want 18272/20480", g0.MemUsedMB, g0.MemTotalMB)
	}
	if want := 18272.0 / 20480.0 * 100; g0.MemUtilPct < want-0.5 || g0.MemUtilPct > want+0.5 {
		t.Errorf("GPU0 mem util = %v, want ~%v", g0.MemUtilPct, want)
	}
	if ts, err := time.Parse(time.RFC3339Nano, g0.Timestamp); err != nil || !ts.Equal(time.UnixMilli(1796461509764).UTC()) {
		t.Errorf("GPU0 timestamp = %q, want newest sample instant", g0.Timestamp)
	}
	for _, metric := range []string{"gpu.util", "gpu.temp", "gpu.fan", "gpu.power", "gpu.mem.used", "gpu.mem.total"} {
		if !g0.Present[metric] {
			t.Errorf("GPU0 %s not marked present", metric)
		}
	}

	g1 := gpus[1]
	if g1 == nil || g1.ID != 1 || g1.GpuUtilPct != 42.5 || g1.MemUsedMB != 10240 {
		t.Errorf("GPU1 = %+v, want id 1, util 42.5, used 10240 MB", g1)
	}
}

// A partial incremental poll — fresh gpu.util but no temperature, fan,
// power, or memory samples — must update only the fields that reported and
// keep every cached field. Presence, not non-zeroness, decides: 0 is a
// legitimate reading for an idle GPU.
func TestMergeGpuStatsPartialSampleKeepsCachedFields(t *testing.T) {
	resp := decodeV279(t)
	cache := mergeGpus(t, resp)
	before := *cache[0]

	partial := PerformanceResponse{
		Devices: resp.Devices,
		Series: []PerfSeries{
			{Device: "pci:0000:01:00.0", Metric: "gpu.util", Unit: "percent",
				T: []int64{1796461514764}, V: []float64{0}},
		},
	}
	partial.MergeGpuStats(cache)

	g0 := cache[0]
	if g0.GpuUtilPct != 0 {
		t.Errorf("GPU0 util = %v, want the fresh 0 reading to replace the cached one", g0.GpuUtilPct)
	}
	if g0.TempC != before.TempC || g0.FanSpeedPct != before.FanSpeedPct ||
		g0.PowerDrawW != before.PowerDrawW ||
		g0.MemUsedMB != before.MemUsedMB || g0.MemTotalMB != before.MemTotalMB {
		t.Errorf("partial poll clobbered cached fields: before=%+v after=%+v", before, *g0)
	}
	if ts, err := time.Parse(time.RFC3339Nano, g0.Timestamp); err != nil || !ts.Equal(time.UnixMilli(1796461514764).UTC()) {
		t.Errorf("GPU0 timestamp = %q, want advanced to the fresh sample", g0.Timestamp)
	}
	if !g0.Present["gpu.util"] || !g0.Present["gpu.temp"] {
		t.Errorf("presence lost after partial poll: %+v", g0.Present)
	}
}

// TestMergeGpuStatsKeepsLegacyPresenceUntilSampled covers a live upgrade: a
// legacy snapshot row has every field populated (Present nil). A sampleless
// series reply must leave it that way, and a partial reply must not hide the
// legacy fields it did not sample.
func TestMergeGpuStatsKeepsLegacyPresenceUntilSampled(t *testing.T) {
	const gpuID = "pci:0000:01:00.0"
	cache := map[int]*GpuStat{
		0: {ID: 0, Name: "legacy", TempC: 65, GpuUtilPct: 10},
	}

	// The device is listed, but only an unmapped metric is sampled.
	sampleless := PerformanceResponse{
		Devices: []PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "legacy"}},
		Series:  []PerfSeries{{Device: gpuID, Metric: "gpu.power.limit", T: []int64{1000}, V: []float64{350}}},
	}
	sampleless.MergeGpuStats(cache)
	if gs := cache[0]; gs.Present != nil || gs.TempC != 65 {
		t.Errorf("sampleless reply changed legacy presence/value: %+v", gs)
	}

	// A partial reply samples util only; the legacy temperature is still
	// populated and must remain present.
	partial := PerformanceResponse{
		Devices: []PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "legacy"}},
		Series:  []PerfSeries{{Device: gpuID, Metric: "gpu.util", T: []int64{2000}, V: []float64{42}}},
	}
	partial.MergeGpuStats(cache)
	gs := cache[0]
	if !gs.Present["gpu.util"] || !gs.Present["gpu.temp"] {
		t.Errorf("partial reply lost legacy presence: %+v", gs.Present)
	}
	if gs.TempC != 65 || gs.GpuUtilPct != 42 {
		t.Errorf("partial reply values = temp %d util %v, want 65/42", gs.TempC, gs.GpuUtilPct)
	}
}

// gpu.mem.temp is a distinct VRAM temperature metric the renderers use for
// the second temperature field; it must populate VramTempC and presence.
func TestMergeGpuStatsVramTemp(t *testing.T) {
	resp := PerformanceResponse{
		Devices: []PerfDevice{{ID: "pci:0000:01:00.0", Kind: "gpu", Index: 0, Name: "GPU"}},
		Series:  []PerfSeries{{Device: "pci:0000:01:00.0", Metric: "gpu.mem.temp", T: []int64{1000}, V: []float64{72}}},
	}
	cache := mergeGpus(t, &resp)
	if gs := cache[0]; gs == nil || gs.VramTempC != 72 || !gs.Present["gpu.mem.temp"] {
		t.Errorf("VRAM temp = %+v, want 72 and present", gs)
	}
}

func TestMergeSysStat(t *testing.T) {
	resp := decodeV279(t)
	var sys *SysStat
	resp.MergeSysStat(&sys)
	if sys == nil {
		t.Fatal("MergeSysStat left the target nil")
	}
	if sys.LoadAvg1 != 0.97 {
		t.Errorf("load1 = %v, want newest 0.97", sys.LoadAvg1)
	}
	if sys.LoadAvg5 != 0.88 || sys.LoadAvg15 != 0.7 {
		t.Errorf("load5/15 = %v/%v, want 0.88/0.7", sys.LoadAvg5, sys.LoadAvg15)
	}
	if sys.MemTotalMB != 32768 || sys.MemUsedMB != 16384 || sys.MemFreeMB != 8192 {
		t.Errorf("mem = %d/%d/%d MB, want 32768/16384/8192", sys.MemTotalMB, sys.MemUsedMB, sys.MemFreeMB)
	}
	if sys.SwapTotalMB != 8192 || sys.SwapUsedMB != 409 {
		t.Errorf("swap = %d/%d MB, want 8192/409", sys.SwapTotalMB, sys.SwapUsedMB)
	}
	if len(sys.CPUUtilPerCore) != 2 || sys.CPUUtilPerCore[0] != 32.7 || sys.CPUUtilPerCore[1] != 73.7 {
		t.Errorf("per-core util = %v, want [32.7 73.7] in core order", sys.CPUUtilPerCore)
	}
	if len(sys.NetIO) != 1 || sys.NetIO[0].Name != "eth0" ||
		sys.NetIO[0].BytesRecv != 1645340 || sys.NetIO[0].BytesSent != 6878525 {
		t.Errorf("net = %+v, want eth0 rx 1645340 tx 6878525", sys.NetIO)
	}
}

// A partial system poll (only load.1m reported) must keep every other cached
// system field.
func TestMergeSysStatPartialSampleKeepsCachedFields(t *testing.T) {
	resp := decodeV279(t)
	var sys *SysStat
	resp.MergeSysStat(&sys)
	before := *sys

	partial := PerformanceResponse{
		Devices: resp.Devices,
		Series: []PerfSeries{
			{Device: "system", Metric: "load.1m", T: []int64{1796461514764}, V: []float64{1.5}},
			{Device: "cpu:1", Metric: "cpu.util", T: []int64{1796461514764}, V: []float64{10}},
		},
	}
	partial.MergeSysStat(&sys)

	if sys.LoadAvg1 != 1.5 {
		t.Errorf("load1 = %v, want the fresh 1.5", sys.LoadAvg1)
	}
	if sys.LoadAvg5 != before.LoadAvg5 || sys.LoadAvg15 != before.LoadAvg15 ||
		sys.MemTotalMB != before.MemTotalMB || sys.MemUsedMB != before.MemUsedMB ||
		sys.SwapTotalMB != before.SwapTotalMB {
		t.Errorf("partial poll clobbered cached system fields: before=%+v after=%+v", before, *sys)
	}
	if len(sys.CPUUtilPerCore) != 2 || sys.CPUUtilPerCore[0] != 32.7 || sys.CPUUtilPerCore[1] != 10 {
		t.Errorf("per-core util = %v, want only core 1 updated: [32.7 10]", sys.CPUUtilPerCore)
	}
	if len(sys.NetIO) != 1 || sys.NetIO[0].BytesRecv != before.NetIO[0].BytesRecv {
		t.Errorf("net = %+v, want cached interface kept", sys.NetIO)
	}
}

func TestLatestMillis(t *testing.T) {
	resp := decodeV279(t)
	if got := resp.LatestMillis(); got != 1796461509764 {
		t.Errorf("LatestMillis = %d, want 1796461509764", got)
	}
	empty := PerformanceResponse{}
	if got := empty.LatestMillis(); got != 0 {
		t.Errorf("LatestMillis on empty = %d, want 0", got)
	}
}

// An incremental (?after=) response can legitimately carry the full device
// list but no samples for a GPU that had none in the window. Such GPUs must
// be omitted so the merge keeps the last known stats instead of zeroing them.
func TestMergeGpuStatsSkipsDevicesWithoutSamples(t *testing.T) {
	resp := PerformanceResponse{
		Devices: []PerfDevice{
			{ID: "pci:0000:01:00.0", Kind: "gpu", Index: 0, Name: "A"},
			{ID: "pci:0000:02:00.0", Kind: "gpu", Index: 1, Name: "B"},
		},
		Series: []PerfSeries{
			{Device: "pci:0000:01:00.0", Metric: "gpu.util", T: []int64{100}, V: []float64{5}},
		},
	}
	cache := map[int]*GpuStat{}
	resp.MergeGpuStats(cache)
	if len(cache) != 1 || cache[0] == nil || cache[0].ID != 0 {
		t.Fatalf("got %+v, want only the GPU that has samples", cache)
	}

	// A later poll without samples for the cached GPU must not add or zero it.
	sampleless := PerformanceResponse{Devices: resp.Devices}
	sampleless.MergeGpuStats(cache)
	if len(cache) != 1 || cache[0].GpuUtilPct != 5 {
		t.Fatalf("sampleless poll changed the cache: %+v", cache)
	}
}

func TestIsDisabled(t *testing.T) {
	off := false
	on := true
	offResp := PerformanceResponse{Enabled: &off}
	onResp := PerformanceResponse{Enabled: &on}
	nilResp := PerformanceResponse{}
	if !offResp.IsDisabled() {
		t.Error("enabled:false not reported as disabled")
	}
	if onResp.IsDisabled() {
		t.Error("enabled:true reported as disabled")
	}
	if nilResp.IsDisabled() {
		t.Error("missing enabled field (legacy server) reported as disabled")
	}
}

// Malformed series (t/v length mismatch or empty arrays) must be ignored, not
// merged: latest() yields ok=false so no cached field is touched.
func TestMergeIgnoresMalformedSeriesArrays(t *testing.T) {
	resp := PerformanceResponse{
		Devices: []PerfDevice{
			{ID: "pci:0000:01:00.0", Kind: "gpu", Index: 0, Name: "A"},
			{ID: "system", Kind: "system", Index: 0, Name: "system"},
		},
		Series: []PerfSeries{
			{Device: "pci:0000:01:00.0", Metric: "gpu.util", T: []int64{100, 200}, V: []float64{5}}, // short v
			{Device: "pci:0000:01:00.0", Metric: "gpu.temp", T: []int64{}, V: []float64{}},          // empty
			{Device: "system", Metric: "load.1m", T: []int64{100}, V: []float64{7, 8}},              // short t
		},
	}
	cache := map[int]*GpuStat{}
	resp.MergeGpuStats(cache)
	if len(cache) != 0 {
		t.Errorf("malformed series created GPU entries: %+v", cache)
	}
	var sys *SysStat
	resp.MergeSysStat(&sys)
	if sys != nil {
		t.Errorf("malformed series created a system snapshot: %+v", *sys)
	}
	if got := resp.LatestMillis(); got != 0 {
		t.Errorf("LatestMillis = %d, malformed series should not advance the cursor", got)
	}
}
