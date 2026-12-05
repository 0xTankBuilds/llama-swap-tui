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
}

func TestGpuStatsFromSeries(t *testing.T) {
	resp := decodeV279(t)
	gpus := resp.GpuStatsFromSeries()
	if len(gpus) != 2 {
		t.Fatalf("got %d GPU stats, want 2", len(gpus))
	}

	g0 := gpus[0]
	if g0.ID != 0 || g0.Name != "NVIDIA GeForce RTX 2070 SUPER" {
		t.Errorf("GPU0 identity = %d/%q", g0.ID, g0.Name)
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
	if want := 19159580672.0 / 21474836480.0 * 100; g0.MemUtilPct < want-0.01 || g0.MemUtilPct > want+0.01 {
		t.Errorf("GPU0 mem util = %v, want ~%v", g0.MemUtilPct, want)
	}
	if ts, err := time.Parse(time.RFC3339Nano, g0.Timestamp); err != nil || !ts.Equal(time.UnixMilli(1796461509764).UTC()) {
		t.Errorf("GPU0 timestamp = %q, want newest sample instant", g0.Timestamp)
	}

	g1 := gpus[1]
	if g1.ID != 1 || g1.GpuUtilPct != 42.5 || g1.MemUsedMB != 10240 {
		t.Errorf("GPU1 = %+v, want id 1, util 42.5, used 10240 MB", g1)
	}
}

func TestSysStatFromSeries(t *testing.T) {
	resp := decodeV279(t)
	sys := resp.SysStatFromSeries()
	if sys == nil {
		t.Fatal("SysStatFromSeries returned nil")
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
func TestGpuStatsFromSeriesSkipsDevicesWithoutSamples(t *testing.T) {
	resp := PerformanceResponse{
		Devices: []PerfDevice{
			{ID: "pci:0000:01:00.0", Kind: "gpu", Index: 0, Name: "A"},
			{ID: "pci:0000:02:00.0", Kind: "gpu", Index: 1, Name: "B"},
		},
		Series: []PerfSeries{
			{Device: "pci:0000:01:00.0", Metric: "gpu.util", T: []int64{100}, V: []float64{5}},
		},
	}
	gpus := resp.GpuStatsFromSeries()
	if len(gpus) != 1 || gpus[0].ID != 0 {
		t.Fatalf("got %+v, want only the GPU that has samples", gpus)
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
