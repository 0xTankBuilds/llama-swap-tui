package tui

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"llama-swap-tui/api"
)

// TestPerformanceCursorIsEscaped guards the bug that made every poll after the
// first fail with "HTTP 400": the cursor was concatenated into the query string
// unescaped, so the "+" of a "+01:00" UTC offset decoded to a space and the
// server could no longer parse it.
func TestPerformanceCursorIsEscaped(t *testing.T) {
	stamp := "2026-11-11T07:24:03.409735855+01:00"
	var seen []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/performance", func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.URL.Query().Get("after"))
		if a := r.URL.Query().Get("after"); a != "" {
			if _, err := time.Parse(time.RFC3339, a); err != nil {
				http.Error(w, "invalid 'after' timestamp, use RFC3339 format", http.StatusBadRequest)
				return
			}
		}
		_, _ = fmt.Fprintf(w, `{"enabled":true,"sys_stats":[{"timestamp":%q,"mem_total_mb":100}],`+
			`"gpu_stats":[{"timestamp":%q,"id":0,"name":"T"}]}`, stamp, stamp)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m := NewModel(api.NewClient(srv.URL, http.Header{}), "test")

	for poll := 1; poll <= 3; poll++ {
		msg := m.fetchPerformance()()
		if err, ok := msg.(error); ok {
			t.Fatalf("poll %d failed: %v", poll, err)
		}
		next, _ := m.Update(msg)
		m = next.(*Model)
	}

	if len(seen) != 3 {
		t.Fatalf("server saw %d requests, want 3", len(seen))
	}
	if seen[0] != "" {
		t.Errorf("first poll sent after=%q, want empty", seen[0])
	}
	want, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil {
		t.Fatalf("bad fixture stamp %q: %v", stamp, err)
	}
	for _, a := range seen[1:] {
		got, err := time.Parse(time.RFC3339Nano, a)
		if err != nil {
			t.Errorf("cursor %q rejected by server: %v", a, err)
			continue
		}
		// The cursor must be the newest entry's exact instant: a fixed but
		// valid past timestamp would parse fine yet resend the whole buffer.
		if !got.Equal(want) {
			t.Errorf("cursor = %v, want the newest stamp %v", got, want)
		}
	}
	if m.perfCursor == nil {
		t.Fatal("perfCursor not set")
	}
}

// TestPerformanceCursorTracksInstantAcrossOffsets checks that the cursor is
// compared as an instant, never as raw text. A "+01:00" stamp and a "Z" stamp
// for the same moment sort differently lexicographically; a string compare would
// stall or rewind the cursor and either re-fetch everything or drop entries.
func TestPerformanceCursorTracksInstantAcrossOffsets(t *testing.T) {
	// 08:00+01:00 is the same instant as 07:00Z; lexicographically "07:05Z"
	// sorts before "08:00+01:00", so a string compare would not advance.
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	m.applyPerformance(api.PerformanceResponse{
		SysStats: []api.SysStat{{Timestamp: "2026-11-11T08:00:00+01:00"}},
	})
	if m.perfCursor == nil {
		t.Fatal("perfCursor not set")
	}
	first := *m.perfCursor

	m.applyPerformance(api.PerformanceResponse{
		SysStats: []api.SysStat{{Timestamp: "2026-11-11T07:05:00Z"}},
	})
	if !m.perfCursor.After(first) {
		t.Fatalf("cursor %v did not advance past %v for a later instant", *m.perfCursor, first)
	}

	// A stale or unparseable entry must never rewind the cursor, otherwise
	// every later poll re-fetches the entire ring buffer.
	current := *m.perfCursor
	m.applyPerformance(api.PerformanceResponse{
		SysStats: []api.SysStat{{Timestamp: "not-a-time"}},
	})
	if got := *m.perfCursor; !got.Equal(current) {
		t.Fatalf("cursor = %v after unparseable stamp, want %v", got, current)
	}
}

// TestPerformanceStaleEntryDoesNotRewindCursor guards the merge that seeded its
// comparison from the zero time: one stale entry — the server's ring buffer can
// hold an old GPU sample beside fresh system stats — dragged the cursor back to
// 1970, so every later poll refetched the whole buffer. An unparseable stamp and
// a poll that returns nothing new (server still buffering, window already
// consumed) must leave the cursor where it is for the same reason.
func TestPerformanceStaleEntryDoesNotRewindCursor(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	m.applyPerformance(api.PerformanceResponse{
		SysStats: []api.SysStat{{Timestamp: "2026-11-11T08:00:00+01:00"}},
		GpuStats: []api.GpuStat{{Timestamp: "1970-01-01T00:00:05Z", ID: 0}},
	})
	if m.perfCursor == nil {
		t.Fatal("perfCursor not set")
	}
	want := time.Date(2026, 11, 11, 8, 0, 0, 0, time.FixedZone("CET", 3600))
	check := func(step string) {
		if got := *m.perfCursor; !got.Equal(want) {
			t.Fatalf("cursor = %v after %s, want newest sys stamp %v", got, step, want)
		}
	}
	check("stale GPU entry")

	m.applyPerformance(api.PerformanceResponse{
		SysStats: []api.SysStat{{Timestamp: "not-a-time"}},
	})
	check("unparseable stamp")

	m.applyPerformance(api.PerformanceResponse{})
	check("empty response")
}

// TestFetchPerformanceLive polls the local llama-swap instance and verifies
// that the live GPU/system stats get seeded and render. A live server with no
// model loaded pauses its GPU monitors, so the GPU sections legitimately have
// no readings then: assert the paused notice and return from the GPU-only
// checks rather than failing a developer's idle backend or skipping the
// cursor-bearing second poll.
func TestFetchPerformanceLive(t *testing.T) {
	client := api.NewClient("http://localhost:8080", http.Header{})
	m := NewModel(client, "test")

	assertLivePerf := func(step string) {
		if m.perfDisabled {
			t.Skipf("%s: live llama-swap has performance monitoring disabled", step)
		}
		if m.sysStat == nil {
			t.Fatalf("%s: sysStat not seeded", step)
		}
		if len(m.gpuStats) == 0 {
			if !m.perfGpuPaused {
				t.Fatalf("%s: gpuStats not seeded and no idle pause reported", step)
			}
			m.winW, m.winH = 100, 30
			m.recalcVP(1)
			if view := m.renderHardwareBody(); !strings.Contains(view, "paused until a model is loaded") {
				t.Errorf("%s: idle-paused hardware view does not explain the missing GPU stats", step)
			}
			return
		}
		m.winW, m.winH = 100, 30
		m.recalcVP(1)
		view := m.renderHardwareBody()
		for _, want := range []string{"GPU 0", "GPU Util", "VRAM", "Live GPU Performance"} {
			if !strings.Contains(view, want) {
				t.Errorf("%s: hardware view missing %q", step, want)
			}
		}
	}

	// Run the Cmd; fetched data arrives as a message.
	msg := m.fetchPerformance()()
	if msg != nil {
		if err, ok := msg.(error); ok {
			t.Skipf("llama-swap not reachable: %v", err)
		}
	}
	next, _ := m.Update(msg)
	m = next.(*Model)
	assertLivePerf("first poll")

	// A second poll with the cursor set should succeed and keep stats fresh.
	msg = m.fetchPerformance()()
	if msg != nil {
		if err, ok := msg.(error); ok {
			t.Fatalf("second fetchPerformance: %v", err)
		}
	}
	next, _ = m.Update(msg)
	m = next.(*Model)
	assertLivePerf("second poll")
}

// seriesPayload is a minimal v279+ /api/performance response: devices +
// series arrays with unix-millisecond timestamps, no legacy snapshot fields.
const seriesPayload = `{"enabled":true,"now":1796461509764,
 "devices":[{"id":"system","kind":"system","index":0,"name":"system"},
            {"id":"pci:0000:01:00.0","kind":"gpu","index":0,"name":"RTX 3080"}],
 "series":[{"device":"pci:0000:01:00.0","metric":"gpu.util","unit":"percent","source":"nvidia-smi","t":[1796461504764,1796461509764],"v":[10,89]},
           {"device":"pci:0000:01:00.0","metric":"gpu.mem.total","unit":"bytes","source":"nvidia-smi","t":[1796461509764],"v":[21474836480]},
           {"device":"pci:0000:01:00.0","metric":"gpu.mem.used","unit":"bytes","source":"nvidia-smi","t":[1796461509764],"v":[19159580672]},
           {"device":"system","metric":"load.1m","unit":"","source":"sysmon","t":[1796461509764],"v":[0.97]}]}`

// TestPerformanceSeriesCursorIsUnixMillis guards the v279 regression: the
// server switched /api/performance to the series shape and now rejects an
// RFC3339 ?after= with HTTP 400 ("invalid 'after', use unix milliseconds").
// Sending RFC3339 made every poll after the first fail silently (FetchErrMsg
// is discarded), so the GPU sections rendered blank forever.
func TestPerformanceSeriesCursorIsUnixMillis(t *testing.T) {
	var seen []string
	mux := http.NewServeMux()
	mux.HandleFunc("/api/performance", func(w http.ResponseWriter, r *http.Request) {
		after := r.URL.Query().Get("after")
		seen = append(seen, after)
		if after != "" {
			if _, err := time.Parse(time.RFC3339, after); err == nil {
				// A numeric cursor also parses fine as a number; only reject
				// anything that is not pure digits, like the real v279 server.
				http.Error(w, `{"error":{"message":"invalid 'after', use unix milliseconds"}}`, http.StatusBadRequest)
				return
			}
		}
		_, _ = fmt.Fprint(w, seriesPayload)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m := NewModel(api.NewClient(srv.URL, http.Header{}), "test")
	for poll := 1; poll <= 3; poll++ {
		msg := m.fetchPerformance()()
		fm, ok := msg.(PerfFetchedMsg)
		if !ok {
			t.Fatalf("poll %d did not fetch: %T", poll, msg)
		}
		next, _ := m.Update(fm)
		m = next.(*Model)
	}

	if len(seen) != 3 {
		t.Fatalf("server saw %d requests, want 3", len(seen))
	}
	if seen[0] != "" {
		t.Errorf("first poll sent after=%q, want empty", seen[0])
	}
	for _, a := range seen[1:] {
		if a == "" {
			t.Fatal("cursor not sent after series poll")
		}
		if strings.ContainsAny(a, "-T:+Z") {
			t.Errorf("series cursor %q is not unix millis — v279 rejects it with 400", a)
			continue
		}
		if a != "1796461509764" {
			t.Errorf("cursor = %q, want newest sample 1796461509764", a)
		}
	}
	if !m.perfSeriesMode {
		t.Error("perfSeriesMode not set after series response")
	}
	if len(m.gpuStats) != 1 || m.gpuStats[0] == nil || m.gpuStats[0].GpuUtilPct != 89 {
		t.Errorf("gpuStats not populated from series: %+v", m.gpuStats)
	}
	if m.sysStat == nil || m.sysStat.LoadAvg1 != 0.97 {
		t.Errorf("sysStat not populated from series: %+v", m.sysStat)
	}
}

// TestPerformanceSeriesStalePollKeepsStats guards the incremental-poll merge:
// a ?after= response with no fresh samples must not wipe known GPU stats.
func TestPerformanceSeriesStalePollKeepsStats(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	var resp api.PerformanceResponse
	if err := json.Unmarshal([]byte(seriesPayload), &resp); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	m.applyPerformance(resp)
	if len(m.gpuStats) != 1 {
		t.Fatalf("gpuStats not seeded: %+v", m.gpuStats)
	}

	// Next poll: same devices, no samples in the window.
	m.applyPerformance(api.PerformanceResponse{
		Devices: resp.Devices,
	})
	if m.gpuStats[0] == nil || m.gpuStats[0].GpuUtilPct != 89 {
		t.Errorf("stale poll clobbered GPU stats: %+v", m.gpuStats[0])
	}
	if got := m.perfCursor.UnixMilli(); got != 1796461509764 {
		t.Errorf("cursor rewound to %d, want 1796461509764", got)
	}
}

// TestPerformanceIdlePauseDropsFrozenGpuStats reproduces the post-restart
// freeze: llama-swap keeps system history but pauses GPU monitors while no
// model is loaded, so an incremental poll carries no GPU series at all. The
// cached pre-restart reading must not keep rendering as current usage until a
// model load resumes the monitor.
func TestPerformanceIdlePauseDropsFrozenGpuStats(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	var seeded api.PerformanceResponse
	if err := json.Unmarshal([]byte(seriesPayload), &seeded); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	m.applyPerformance(seeded)
	if len(m.gpuStats) != 1 {
		t.Fatalf("gpuStats not seeded: %+v", m.gpuStats)
	}

	// After the restart system monitoring is still running, but nvidia-smi
	// waits for a model, so the reply has no GPU series.
	m.applyPerformance(api.PerformanceResponse{
		Now:             seeded.Now + 60_000,
		Devices:         []api.PerfDevice{{ID: "system", Kind: "system", Index: 0, Name: "system"}},
		Series:          []api.PerfSeries{{Device: "system", Metric: "load.1m", Source: "sysmon", T: []int64{seeded.Now + 60_000}, V: []float64{0.1}}},
		WaitingForModel: []string{"nvidia-smi"},
	})

	if len(m.gpuStats) != 0 {
		t.Fatalf("stale GPU reading survived idle pause: %+v", m.gpuStats)
	}
	if !m.perfGpuPaused {
		t.Error("perfGpuPaused not set while a GPU monitor waits for a model")
	}
	m.winW, m.winH = 100, 40
	m.recalcVP(1)
	if view := m.renderHardwareBody(); !strings.Contains(view, "paused until a model is loaded") {
		t.Error("hardware view does not explain the paused GPU monitor")
	}
	if view := m.renderGPUCard(); !strings.Contains(view, "paused until a model is loaded") {
		t.Error("status GPU card does not explain the paused GPU monitor")
	}
}

// TestPerformanceIdlePauseEmptyHistory covers a server that restarted while
// idle: its ring buffer has no devices or series at all, so only now and
// waitingForModel identify the series generation. The cached pre-restart GPU
// reading must still be dropped, and the cursor must not move.
func TestPerformanceIdlePauseEmptyHistory(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	var seeded api.PerformanceResponse
	if err := json.Unmarshal([]byte(seriesPayload), &seeded); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	m.applyPerformance(seeded)

	m.applyPerformance(api.PerformanceResponse{
		Now:             seeded.Now + 60_000,
		WaitingForModel: []string{"nvidia-smi"},
	})

	if !m.perfSeriesMode {
		t.Error("empty-history series response did not keep the series generation")
	}
	if len(m.gpuStats) != 0 {
		t.Fatalf("stale GPU reading survived an empty-history restart: %+v", m.gpuStats)
	}
	if m.perfCursor == nil || m.perfCursor.UnixMilli() != 1796461509764 {
		t.Errorf("empty-history response moved the cursor to %v", m.perfCursor)
	}
}

// TestPerformanceIdlePauseDropsOnlyPausedGpu guards the source match: only
// the GPU whose own monitor waits for a model may be dropped, while a fresh
// reading from another running monitor is merged normally.
func TestPerformanceIdlePauseDropsOnlyPausedGpu(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	m.applyPerformance(api.PerformanceResponse{
		Now: 1796461509764,
		Devices: []api.PerfDevice{
			{ID: "pci:0000:01:00.0", Kind: "gpu", Index: 0, Name: "NVIDIA"},
			{ID: "pci:0000:02:00.0", Kind: "gpu", Index: 1, Name: "AMD"},
		},
		Series: []api.PerfSeries{
			{Device: "pci:0000:01:00.0", Metric: "gpu.util", Source: "nvidia-smi", T: []int64{1796461509764}, V: []float64{89}},
			{Device: "pci:0000:02:00.0", Metric: "gpu.util", Source: "rocm-smi", T: []int64{1796461509764}, V: []float64{55}},
		},
	})
	if len(m.gpuStats) != 2 {
		t.Fatalf("gpuStats not seeded: %+v", m.gpuStats)
	}

	// rocm-smi waits for a model; nvidia-smi keeps reporting GPU 0.
	m.applyPerformance(api.PerformanceResponse{
		Now: 1796461569764,
		Devices: []api.PerfDevice{
			{ID: "pci:0000:01:00.0", Kind: "gpu", Index: 0, Name: "NVIDIA"},
		},
		Series: []api.PerfSeries{
			{Device: "pci:0000:01:00.0", Metric: "gpu.util", Source: "nvidia-smi", T: []int64{1796461569764}, V: []float64{42}},
		},
		WaitingForModel: []string{"rocm-smi"},
	})

	if gs := m.gpuStats[0]; gs == nil || gs.GpuUtilPct != 42 {
		t.Errorf("running nvidia-smi reading was not merged: %+v", gs)
	}
	if gs := m.gpuStats[1]; gs != nil {
		t.Errorf("rocm-smi reading survived its idle pause: %+v", gs)
	}
}

// TestPerformanceIdlePauseKeepsRunningMonitorFieldsOnSameGpu mirrors the
// supported shared-GPU case: nvidia-smi pauses but lactd still reports the
// same card. Only nvidia-smi's fields may be cleared; lactd's fresh metrics
// must survive.
func TestPerformanceIdlePauseKeepsRunningMonitorFieldsOnSameGpu(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	const gpuID = "pci:0000:01:00.0"
	m.applyPerformance(api.PerformanceResponse{
		Now:     1796461509764,
		Devices: []api.PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "NVIDIA"}},
		Series: []api.PerfSeries{
			{Device: gpuID, Metric: "gpu.util", Source: "nvidia-smi", T: []int64{1796461509764}, V: []float64{89}},
			{Device: gpuID, Metric: "gpu.temp", Source: "nvidia-smi", T: []int64{1796461509764}, V: []float64{65}},
		},
	})

	// nvidia-smi pausing: lactd reports util, while nvidia-smi's last temp
	// sample is still in the window. util is fresh; temp is not.
	m.applyPerformance(api.PerformanceResponse{
		Now:     1796461569764,
		Devices: []api.PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "NVIDIA"}},
		Series: []api.PerfSeries{
			{Device: gpuID, Metric: "gpu.util", Source: "lactd", T: []int64{1796461569764}, V: []float64{42}},
			{Device: gpuID, Metric: "gpu.temp", Source: "nvidia-smi", T: []int64{1796461569764}, V: []float64{70}},
		},
		WaitingForModel: []string{"nvidia-smi"},
	})

	gs := m.gpuStats[0]
	if gs == nil {
		t.Fatal("running lactd metrics were dropped with the paused monitor")
	}
	if gs.GpuUtilPct != 42 {
		t.Errorf("lactd util = %v, want 42", gs.GpuUtilPct)
	}
	if gs.TempC != 0 {
		t.Errorf("paused nvidia-smi temp = %v, want cleared", gs.TempC)
	}
	if gpuMetricAvailable(gs, "gpu.temp") {
		t.Error("paused nvidia-smi temp still marked available")
	}
	m.winW, m.winH = 100, 40
	m.recalcVP(1)
	view := m.renderHardwareBody()
	if !strings.Contains(view, "Temp: -- (GPU)") {
		t.Error("hardware view rendered the cleared temperature as a value")
	}
	if !strings.Contains(view, "42.0%") {
		t.Error("hardware view dropped the running lactd utilization")
	}
}

// TestPerformanceIdlePauseClearsUnownedFields covers a server upgrade in
// place: a legacy snapshot seeded GPU 0 before a series reply arrived while
// nvidia-smi was idle-paused. The owned lactd utilization must survive, but
// fields with no series ownership must not keep their legacy values.
func TestPerformanceIdlePauseClearsUnownedFields(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	m.applyPerformance(api.PerformanceResponse{
		GpuStats: []api.GpuStat{{
			ID:          0,
			Name:        "legacy",
			TempC:       65,
			GpuUtilPct:  10,
			MemUsedMB:   1000,
			MemTotalMB:  2000,
			FanSpeedPct: 30,
			PowerDrawW:  50,
		}},
	})
	if m.gpuStats[0] == nil || m.gpuStats[0].TempC != 65 {
		t.Fatal("setup: legacy GPU not seeded")
	}

	const gpuID = "pci:0000:01:00.0"
	m.applyPerformance(api.PerformanceResponse{
		Now:             1796461569764,
		Devices:         []api.PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "NVIDIA"}},
		Series:          []api.PerfSeries{{Device: gpuID, Metric: "gpu.util", Source: "lactd", T: []int64{1796461569764}, V: []float64{42}}},
		WaitingForModel: []string{"nvidia-smi"},
	})

	gs := m.gpuStats[0]
	if gs == nil {
		t.Fatal("running lactd util was dropped with the unowned legacy fields")
	}
	if gs.GpuUtilPct != 42 {
		t.Errorf("lactd util = %v, want 42", gs.GpuUtilPct)
	}
	for _, metric := range []string{"gpu.temp", "gpu.mem.used", "gpu.mem.total", "gpu.fan", "gpu.power"} {
		if gpuMetricAvailable(gs, metric) {
			t.Errorf("unowned %s still marked available", metric)
		}
	}
	m.winW, m.winH = 100, 40
	m.recalcVP(1)
	view := m.renderHardwareBody()
	if strings.Contains(view, "65°C") || strings.Contains(view, "1000/2000 MB") {
		t.Error("hardware view still shows stale unowned legacy fields")
	}
	if !strings.Contains(view, "42.0%") {
		t.Error("hardware view dropped the running lactd utilization")
	}
}

// TestPerformanceIdlePauseDropsGpuWhenLastOwnerPauses guards owner removal:
// after nvidia-smi's field is cleared, lactd pausing must not let the stale
// ownership keep an empty GPU row on screen.
func TestPerformanceIdlePauseDropsGpuWhenLastOwnerPauses(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	const gpuID = "pci:0000:01:00.0"
	m.applyPerformance(api.PerformanceResponse{
		Now:     1796461509764,
		Devices: []api.PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "NVIDIA"}},
		Series: []api.PerfSeries{
			{Device: gpuID, Metric: "gpu.util", Source: "lactd", T: []int64{1796461509764}, V: []float64{42}},
			{Device: gpuID, Metric: "gpu.temp", Source: "nvidia-smi", T: []int64{1796461509764}, V: []float64{65}},
		},
	})

	// nvidia-smi pauses first: its temp is cleared and must lose ownership.
	m.applyPerformance(api.PerformanceResponse{
		Now:             1796461569764,
		Devices:         []api.PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "NVIDIA"}},
		WaitingForModel: []string{"nvidia-smi"},
	})
	if gs := m.gpuStats[0]; gs == nil || gs.GpuUtilPct != 42 {
		t.Fatalf("setup: lactd util lost after nvidia-smi pause: %+v", gs)
	}

	// Then lactd pauses too; no owner remains, so the empty row must go.
	m.applyPerformance(api.PerformanceResponse{
		Now:             1796461629764,
		WaitingForModel: []string{"lactd"},
	})
	if gs := m.gpuStats[0]; gs != nil {
		t.Errorf("GPU row survived after its last owner paused: %+v", gs)
	}
	m.winW, m.winH = 100, 40
	m.recalcVP(1)
	if view := m.renderGPUCard(); !strings.Contains(view, "paused until a model is loaded") {
		t.Error("status GPU card did not show the paused notice")
	}
}

// TestPerformanceIdlePauseRejectsMalformedOwner guards ownership updates: a
// malformed series is rejected by MergeGpuStats (latest's length check), so it
// must not become the owner of the cached value either. Otherwise a paused
// nvidia-smi temperature would be retained as if lactd reported it.
func TestPerformanceIdlePauseRejectsMalformedOwner(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	const gpuID = "pci:0000:01:00.0"
	m.applyPerformance(api.PerformanceResponse{
		Now:     1796461509764,
		Devices: []api.PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "NVIDIA"}},
		Series: []api.PerfSeries{
			{Device: gpuID, Metric: "gpu.util", Source: "nvidia-smi", T: []int64{1796461509764}, V: []float64{89}},
			{Device: gpuID, Metric: "gpu.temp", Source: "nvidia-smi", T: []int64{1796461509764}, V: []float64{65}},
		},
	})

	m.applyPerformance(api.PerformanceResponse{
		Now:     1796461569764,
		Devices: []api.PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "NVIDIA"}},
		Series: []api.PerfSeries{
			{Device: gpuID, Metric: "gpu.util", Source: "lactd", T: []int64{1796461569764}, V: []float64{42}},
			// Malformed: T has two entries, V one. latest rejects it.
			{Device: gpuID, Metric: "gpu.temp", Source: "lactd", T: []int64{1796461569764, 1796461569765}, V: []float64{70}},
		},
		WaitingForModel: []string{"nvidia-smi"},
	})

	gs := m.gpuStats[0]
	if gs == nil {
		t.Fatal("running lactd util was dropped")
	}
	if gs.GpuUtilPct != 42 {
		t.Errorf("lactd util = %v, want 42", gs.GpuUtilPct)
	}
	if gs.TempC != 0 || gpuMetricAvailable(gs, "gpu.temp") {
		t.Errorf("malformed sample stole ownership; stale temp survived: %+v", gs)
	}
}

// TestPerformanceStalePausedReplyDoesNotEvictFreshGpu guards overlapping
// polls: a paused reply issued before a running reply can arrive after it.
// The late reply must not delete the newer GPU reading (the cursor has moved
// past it, so it would not be refetched).
func TestPerformanceStalePausedReplyDoesNotEvictFreshGpu(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	var seeded api.PerformanceResponse
	if err := json.Unmarshal([]byte(seriesPayload), &seeded); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	m.applyPerformance(seeded)
	gen := m.perfGen
	const gpuID = "pci:0000:01:00.0"

	// The newer request ran after a model load and merged a fresh reading.
	running := api.PerformanceResponse{
		Now:     1796461569764,
		Devices: []api.PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "RTX 3080"}},
		Series: []api.PerfSeries{
			{Device: gpuID, Metric: "gpu.util", Source: "nvidia-smi", T: []int64{1796461569764}, V: []float64{42}},
		},
	}
	next, _ := m.Update(PerfFetchedMsg{resp: running, gen: gen, seq: 2})
	m = next.(*Model)
	if gs := m.gpuStats[0]; gs == nil || gs.GpuUtilPct != 42 {
		t.Fatalf("running reply not applied: %+v", gs)
	}

	// The older request was issued before the load and reports the pause late.
	paused := api.PerformanceResponse{
		Now:             1796461569764,
		WaitingForModel: []string{"nvidia-smi"},
	}
	next, _ = m.Update(PerfFetchedMsg{resp: paused, gen: gen, seq: 1})
	m = next.(*Model)
	if gs := m.gpuStats[0]; gs == nil || gs.GpuUtilPct != 42 {
		t.Errorf("stale paused reply evicted the newer GPU reading: %+v", gs)
	}

	// A reply from a newer request still applies normally.
	recovered := api.PerformanceResponse{
		Now:             1796461574764,
		Devices:         []api.PerfDevice{{ID: gpuID, Kind: "gpu", Index: 0, Name: "RTX 3080"}},
		Series:          []api.PerfSeries{{Device: gpuID, Metric: "gpu.util", Source: "nvidia-smi", T: []int64{1796461574764}, V: []float64{7}}},
		WaitingForModel: []string{},
	}
	next, _ = m.Update(PerfFetchedMsg{resp: recovered, gen: gen, seq: 3})
	m = next.(*Model)
	if gs := m.gpuStats[0]; gs == nil || gs.GpuUtilPct != 7 {
		t.Errorf("newer reply rejected after stale one: %+v", gs)
	}
}

// TestPerformanceDisabledIsSurfaced covers the known gap where a server with
// performance.disabled: true answered 503 {"enabled": false}: the error was
// discarded and the UI showed a blank GPU card forever. Now the 503 body is
// decoded, the cached readings are dropped, and the sections say why instead
// of keeping stale numbers alive as if they were current.
func TestPerformanceDisabledIsSurfaced(t *testing.T) {
	var disable = false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/performance", func(w http.ResponseWriter, _ *http.Request) {
		if disable {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"enabled":false}`)
			return
		}
		_, _ = fmt.Fprint(w, seriesPayload)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m := NewModel(api.NewClient(srv.URL, http.Header{}), "test")

	// Seed live GPU readings while monitoring is on.
	msg := m.fetchPerformance()()
	fm, ok := msg.(PerfFetchedMsg)
	if !ok {
		t.Fatalf("enabled server produced %T, want PerfFetchedMsg", msg)
	}
	next, _ := m.Update(fm)
	m = next.(*Model)
	if len(m.gpuStats) == 0 {
		t.Fatal("gpuStats not seeded before disabling")
	}

	// The server then reports monitoring disabled.
	disable = true
	msg = m.fetchPerformance()()
	fm, ok = msg.(PerfFetchedMsg)
	if !ok {
		t.Fatalf("disabled server produced %T, want PerfFetchedMsg", msg)
	}
	next, _ = m.Update(fm)
	m = next.(*Model)

	if !m.perfDisabled {
		t.Fatal("perfDisabled not set from enabled:false")
	}
	if len(m.gpuStats) != 0 || m.sysStat != nil {
		t.Errorf("stale readings kept after disable: gpuStats=%v sysStat=%v", m.gpuStats, m.sysStat)
	}
	m.winW, m.winH = 100, 40
	m.recalcVP(1)
	if view := m.renderHardwareBody(); !strings.Contains(view, "disabled") {
		t.Error("hardware view does not mention disabled monitoring")
	}
	if view := m.renderGPUCard(); !strings.Contains(view, "disabled") {
		t.Error("status GPU card does not mention disabled monitoring")
	}
}

// TestPerfBarsClampAfterTotalOnlyPoll guards the render panic: a field-level
// merge lets a cached usage exceed a newly reported total (poll with
// mem.total/swap.total but no used samples), pushing pct above 100. The bar
// code then computed a negative padding count and strings.Repeat panicked.
func TestPerfBarsClampAfterTotalOnlyPoll(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	m.applyPerformance(api.PerformanceResponse{
		Devices: []api.PerfDevice{{ID: "system", Kind: "system", Index: 0, Name: "system"}},
		Series: []api.PerfSeries{
			{Device: "system", Metric: "mem.total", T: []int64{1000}, V: []float64{34359738368}}, // 32768 MB
			{Device: "system", Metric: "mem.used", T: []int64{1000}, V: []float64{17179869184}},  // 16384 MB
			{Device: "system", Metric: "swap.total", T: []int64{1000}, V: []float64{8589934592}}, // 8192 MB
			{Device: "system", Metric: "swap.used", T: []int64{1000}, V: []float64{4294967296}},  // 4096 MB
		},
	})

	// Next poll: totals shrink (memory reconfigured) but no used samples.
	m.applyPerformance(api.PerformanceResponse{
		Devices: []api.PerfDevice{{ID: "system", Kind: "system", Index: 0, Name: "system"}},
		Series: []api.PerfSeries{
			{Device: "system", Metric: "mem.total", T: []int64{2000}, V: []float64{4294967296}},  // 4096 MB < cached 16384
			{Device: "system", Metric: "swap.total", T: []int64{2000}, V: []float64{2147483648}}, // 2048 MB < cached 4096
		},
	})
	if m.sysStat == nil || m.sysStat.MemUsedMB <= m.sysStat.MemTotalMB {
		t.Fatalf("setup: expected usage above total, got %+v", m.sysStat)
	}

	m.winW, m.winH = 100, 40
	m.recalcVP(1)
	if view := m.renderHardwareBody(); !strings.Contains(view, "Used:") {
		t.Error("memory section missing after skew")
	}
	// Status GPU card path must not panic either once gpuStats skew.
	m.applyPerformance(api.PerformanceResponse{
		Devices: []api.PerfDevice{{ID: "pci:0000:01:00.0", Kind: "gpu", Index: 0, Name: "G"}},
		Series: []api.PerfSeries{
			{Device: "pci:0000:01:00.0", Metric: "gpu.mem.total", T: []int64{3000}, V: []float64{1073741824}}, // 1024 MB, below cached usage
			{Device: "pci:0000:01:00.0", Metric: "gpu.util", T: []int64{3000}, V: []float64{150}},             // over 100%
		},
	})
	if view := m.renderGPUCard(); !strings.Contains(view, "GPU") {
		t.Error("GPU card missing after skewed totals")
	}
}

// TestPerformanceDisabledLegacyBodyDoesNotReseed guards the disabled guard on
// the legacy merge: a 503 body can still carry gpu_stats/sys_stats (an older
// server serving stale snapshots while reporting monitoring off). The clear
// on disable must not be undone by the very response that disabled it.
func TestPerformanceDisabledLegacyBodyDoesNotReseed(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")

	// Enabled legacy server seeds stats (no enabled field = legacy).
	m.applyPerformance(api.PerformanceResponse{
		SysStats: []api.SysStat{{Timestamp: "2026-11-11T08:00:00Z", MemTotalMB: 100}},
		GpuStats: []api.GpuStat{{Timestamp: "2026-11-11T08:00:00Z", ID: 0, Name: "live"}},
	})
	if len(m.gpuStats) == 0 || m.sysStat == nil {
		t.Fatal("setup: legacy stats not seeded")
	}

	// A disabled response arrives with stale snapshot fields in the body.
	off := false
	m.applyPerformance(api.PerformanceResponse{
		Enabled:  &off,
		SysStats: []api.SysStat{{Timestamp: "2026-11-11T09:00:00Z", MemTotalMB: 999}},
		GpuStats: []api.GpuStat{{Timestamp: "2026-11-11T09:00:00Z", ID: 0, Name: "stale"}},
	})
	if !m.perfDisabled {
		t.Fatal("perfDisabled not set")
	}
	if len(m.gpuStats) != 0 || m.sysStat != nil {
		t.Errorf("disabled response reseeded legacy stats: gpuStats=%v sysStat=%v", m.gpuStats, m.sysStat)
	}

	// Recovery: the next successful legacy poll omits enabled entirely.
	// The flag must reset and fresh snapshots must flow again — a sticky
	// disabled state would blank the tabs until the TUI restarts.
	m.applyPerformance(api.PerformanceResponse{
		SysStats: []api.SysStat{{Timestamp: "2026-11-11T10:00:00Z", MemTotalMB: 64000}},
		GpuStats: []api.GpuStat{{Timestamp: "2026-11-11T10:00:00Z", ID: 0, Name: "recovered"}},
	})
	if m.perfDisabled {
		t.Fatal("perfDisabled stuck after a healthy legacy response")
	}
	if m.sysStat == nil || m.sysStat.MemTotalMB != 64000 || m.gpuStats[0] == nil || m.gpuStats[0].Name != "recovered" {
		t.Errorf("recovery did not reseed stats: sysStat=%v gpuStats=%v", m.sysStat, m.gpuStats)
	}
}

// TestPerformanceServerUpgradeRecovery: a session that seeded against a
// legacy server keeps an RFC3339 cursor; when llama-swap is upgraded to
// v279+ mid-session that cursor is rejected (400), previously forever —
// every poll failed and the series format was never discovered. The client
// must now reset the cursor, refetch without one, and re-detect.
func TestPerformanceServerUpgradeRecovery(t *testing.T) {
	var upgraded = false
	mux := http.NewServeMux()
	mux.HandleFunc("/api/performance", func(w http.ResponseWriter, r *http.Request) {
		after := r.URL.Query().Get("after")
		if !upgraded {
			// legacy generation: snapshot shape, RFC3339 cursor accepted
			_, _ = fmt.Fprint(w, `{"sys_stats":[{"timestamp":"2026-12-05T08:00:00Z","mem_total_mb":100}],`+
				`"gpu_stats":[{"timestamp":"2026-12-05T08:00:00Z","id":0,"name":"old","gpu_util_pct":1}]}`)
			return
		}
		// v279+ generation: series shape, rejects RFC3339 with 400.
		if after != "" {
			if _, err := strconv.ParseInt(after, 10, 64); err != nil {
				http.Error(w, `{"error":{"message":"invalid 'after', use unix milliseconds"}}`, http.StatusBadRequest)
				return
			}
		}
		_, _ = fmt.Fprint(w, seriesPayload)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	m := NewModel(api.NewClient(srv.URL, http.Header{}), "test")
	msg := m.fetchPerformance()()
	next, _ := m.Update(msg)
	m = next.(*Model)
	if m.perfSeriesMode || m.gpuStats[0].Name != "old" {
		t.Fatal("legacy seeding failed")
	}

	// Server upgraded under the live session.
	upgraded = true
	msg = m.fetchPerformance()() // sends RFC3339 cursor -> 400
	if _, ok := msg.(PerfCursorRejectedMsg); !ok {
		t.Fatalf("400 on cursor produced %T, want PerfCursorRejectedMsg", msg)
	}
	next, retry := m.Update(msg)
	m = next.(*Model)
	if m.perfCursor != nil {
		t.Error("cursor not cleared on rejection")
	}
	if retry == nil {
		t.Fatal("no immediate refetch scheduled after rejection")
	}
	msg = retry()
	next, _ = m.Update(msg)
	m = next.(*Model)

	if !m.perfSeriesMode {
		t.Fatal("series format not re-detected after recovery")
	}
	if m.gpuStats[0] == nil || m.gpuStats[0].Name != "RTX 3080" {
		t.Errorf("series stats not applied after recovery: %+v", m.gpuStats[0])
	}
	// The cursor must now advance as unix millis on subsequent polls.
	msg = m.fetchPerformance()()
	fm, ok := msg.(PerfFetchedMsg)
	if !ok {
		t.Fatalf("poll after recovery failed: %T", msg)
	}
	next, _ = m.Update(fm)
	m = next.(*Model)
	if got := m.perfCursor.UnixMilli(); got != 1796461509764 {
		t.Errorf("cursor = %d, want series millis", got)
	}
}

// A disabled reply (503 carrying fresh decodable series) must reset the
// cursor outright — and must neither merge nor advance past what it skipped: the readings the
// old cursor acknowledged were cleared, so the first reply after re-enabling
// has to be a full fetch that rebuilds every device and field from the ring
// buffer — an incremental cursor would leave non-re-reporting fields blank.
// The disabled body deliberately carries samples NEWER than the current
// cursor: without the reset the cursor would jump to them and the test fails.
func TestPerformanceDisabledResetsCursor(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	var resp api.PerformanceResponse
	if err := json.Unmarshal([]byte(seriesPayload), &resp); err != nil {
		t.Fatal(err)
	}
	m.applyPerformance(resp)
	before := *m.perfCursor

	off := false
	disabled := api.PerformanceResponse{
		Enabled: &off,
		Devices: resp.Devices,
		Series: []api.PerfSeries{
			{Device: "pci:0000:01:00.0", Metric: "gpu.util",
				T: []int64{before.UnixMilli() + 5000}, V: []float64{42}},
		},
	}
	m.applyPerformance(disabled)
	if m.perfCursor != nil {
		t.Errorf("cursor = %v after disable, want nil (recovery must be a full fetch)", *m.perfCursor)
	}
	// The disabled body carried gpu.util=42 — it must not have been merged.
	if len(m.gpuStats) != 0 || m.sysStat != nil {
		t.Errorf("disabled reply touched the model: gpuStats=%v sysStat=%v", m.gpuStats, m.sysStat)
	}

	// Recovery: the next successful reply seeds from a full fetch again.
	m.applyPerformance(resp)
	if m.perfCursor == nil || !m.perfCursor.Equal(before) {
		t.Errorf("cursor after recovery = %v, want reseeded to the full payload stamp", m.perfCursor)
	}
}

// While monitoring is disabled, late SSE perfsys/perfgpu events must not
// resurrect readings that applyPerformance cleared.
func TestPerformanceSSERespectsDisabled(t *testing.T) {
	m := NewModel(api.NewClient("http://unused", http.Header{}), "test")
	off := false
	m.applyPerformance(api.PerformanceResponse{Enabled: &off})
	if !m.perfDisabled {
		t.Fatal("setup: not disabled")
	}

	next, _ := m.Update(SSEMsg{Type: "perfgpu", Data: `{"id":0,"name":"late","timestamp":"2026-12-05T08:00:00Z","gpu_util_pct":50}`})
	m = next.(*Model)
	next, _ = m.Update(SSEMsg{Type: "perfsys", Data: `{"timestamp":"2026-12-05T08:00:00Z","mem_total_mb":1}`})
	m = next.(*Model)

	if len(m.gpuStats) != 0 || m.sysStat != nil {
		t.Errorf("SSE revived readings while disabled: gpuStats=%v sysStat=%v", m.gpuStats, m.sysStat)
	}

	// Re-enabled: SSE works again.
	on := true
	m.applyPerformance(api.PerformanceResponse{Enabled: &on})
	next, _ = m.Update(SSEMsg{Type: "perfgpu", Data: `{"id":0,"name":"live","timestamp":"2026-12-05T08:00:00Z","gpu_util_pct":50}`})
	m = next.(*Model)
	if m.gpuStats[0] == nil || m.gpuStats[0].Name != "live" {
		t.Error("SSE still blocked after re-enabling")
	}
}

// TestPerformanceStaleReplyCannotReviveState: polls overlap (1s tick, 10s
// timeout, manual refresh — no in-flight guard), so a request that started
// while monitoring was enabled can complete AFTER a disabled reply reset the
// baseline. Without generation stamping that stale enabled reply would clear
// perfDisabled, restore a cursor from its samples, and half-merge GPUs with
// zeroed memory fields. It must be discarded outright.
func TestPerformanceStaleReplyCannotReviveState(t *testing.T) {
	var resp api.PerformanceResponse
	if err := json.Unmarshal([]byte(seriesPayload), &resp); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, seriesPayload)
	}))
	defer srv.Close()
	m := NewModel(api.NewClient(srv.URL, http.Header{}), "test")

	// Request A starts while enabled (captures the current generation).
	msgA := m.fetchPerformance()()
	fmA, ok := msgA.(PerfFetchedMsg)
	if !ok {
		t.Fatalf("setup: %T", msgA)
	}

	// A disabled reply lands first and resets the baseline.
	off := false
	m.perfFetchSeq++
	next, _ := m.Update(PerfFetchedMsg{resp: api.PerformanceResponse{Enabled: &off}, gen: fmA.gen, seq: m.perfFetchSeq})
	m = next.(*Model)
	if !m.perfDisabled || m.perfCursor != nil {
		t.Fatal("setup: baseline not reset by disabled reply")
	}

	// A's (stale) enabled reply arrives afterwards.
	next, _ = m.Update(fmA)
	m = next.(*Model)
	if !m.perfDisabled {
		t.Error("stale enabled reply cleared perfDisabled")
	}
	if m.perfCursor != nil || len(m.gpuStats) != 0 || m.sysStat != nil {
		t.Errorf("stale reply resurrected state: cursor=%v gpuStats=%v sysStat=%v", m.perfCursor, m.gpuStats, m.sysStat)
	}

	// Fresh replies from the new generation still apply normally.
	msgB := m.fetchPerformance()()
	fmB, ok := msgB.(PerfFetchedMsg)
	if !ok {
		t.Fatalf("fresh poll: %T", msgB)
	}
	next, _ = m.Update(fmB)
	m = next.(*Model)
	if m.perfDisabled || len(m.gpuStats) == 0 || m.perfCursor == nil {
		t.Errorf("fresh reply rejected: disabled=%v gpuStats=%v cursor=%v", m.perfDisabled, m.gpuStats, m.perfCursor)
	}
}

// TestPerformanceStaleRejectionCannotResetBaseline is the mirror case: a 400
// rejection from a pre-reset request must not clobber a healthy baseline.
func TestPerformanceStaleRejectionCannotResetBaseline(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, seriesPayload)
	}))
	defer srv.Close()
	m := NewModel(api.NewClient(srv.URL, http.Header{}), "test")
	msgA := m.fetchPerformance()()
	fmA, ok := msgA.(PerfFetchedMsg)
	if !ok {
		t.Fatalf("setup: %T", msgA)
	}
	next, _ := m.Update(fmA) // seeds cursor + stats at gen fmA.gen
	m = next.(*Model)
	if m.perfCursor == nil {
		t.Fatal("setup: cursor not seeded")
	}

	// Baseline reset via a disabled reply (bumps the generation). The
	// rejection issued by the earlier request (stale gen) then arrives and
	// must not clobber the healthy post-reset state or schedule a refetch.
	off := false
	m.perfFetchSeq++
	next, _ = m.Update(PerfFetchedMsg{resp: api.PerformanceResponse{Enabled: &off}, gen: fmA.gen, seq: m.perfFetchSeq})
	m = next.(*Model)
	if m.perfCursor != nil {
		t.Fatal("setup: baseline not reset")
	}
	next, cmd := m.Update(PerfCursorRejectedMsg{gen: fmA.gen, seq: fmA.seq})
	m = next.(*Model)
	if cmd != nil {
		t.Error("stale rejection scheduled a refetch")
	}
	if !m.perfDisabled || !m.perfSeriesMode {
		t.Errorf("stale rejection altered state: disabled=%v seriesMode=%v", m.perfDisabled, m.perfSeriesMode)
	}
}
