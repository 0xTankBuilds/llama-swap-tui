package tui

import (
	"fmt"
	"strings"
	"time"

	"llama-swap-tui/api"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// ---------------------------------------------------------------------------
// Card chrome
// ---------------------------------------------------------------------------

// cardHeader renders a colored left-bar + bold title for a dashboard card.
func (m *Model) cardHeader(title, color string) string {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Render("┃") +
		lipgloss.NewStyle().Bold(true).Render(" "+title) + "\n" +
		m.divider() + "\n"
}

// divider renders a section divider spanning a bounded slice of the viewport.
// The width is capped so four stacked cards don't each draw a full-width rule.
func (m *Model) divider() string {
	w := m.vp.Width - 4
	if w > 40 {
		w = 40
	}
	if w < 20 {
		w = 20
	}
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(colorBorder)).
		Render(strings.Repeat("─", w))
}

// modelRate formats a tokens-per-second value; returns "-" for zero.
func modelRate(v float64) string {
	if v <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.0f", v)
}

// ---------------------------------------------------------------------------
// Dashboard
// ---------------------------------------------------------------------------

func (m *Model) renderDashboard() string {
	var b strings.Builder

	b.WriteString(m.renderInflightCard())
	b.WriteString("\n")
	b.WriteString(m.renderLoadedModelsCard())
	b.WriteString("\n")
	b.WriteString(m.renderGPUCard())
	b.WriteString("\n")
	b.WriteString(m.renderActivityCard())

	return b.String()
}

// ---------------------------------------------------------------------------
// In-flight card
// ---------------------------------------------------------------------------

func (m *Model) renderInflightCard() string {
	var b strings.Builder

	b.WriteString(m.cardHeader("In-flight", colorAccent))

	if len(m.inflight) == 0 {
		b.WriteString(lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorTextTertiary)).
			Render("  No requests in progress.") + "\n")
		return b.String()
	}

	// Summary line
	longest := int64(0)
	totalElapsed := int64(0)
	for _, r := range m.inflight {
		totalElapsed += r.ElapsedMs
		if r.ElapsedMs > longest {
			longest = r.ElapsedMs
		}
	}
	avgElapsed := totalElapsed / int64(len(m.inflight))

	b.WriteString("  " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(colorTextPrimary)).Bold(true).Render(fmt.Sprintf("%d active", len(m.inflight))) +
		"  │  Longest: " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(colorTextPrimary)).Render(humanDuration(longest)) +
		"  │  Avg: " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(colorTextSecondary)).Render(humanDuration(avgElapsed)) + "\n")

	// Request rows (cap at 4 visible)
	maxRows := 4
	if len(m.inflight) < maxRows {
		maxRows = len(m.inflight)
	}
	for i := 0; i < maxRows; i++ {
		r := m.inflight[i]
		b.WriteString(m.renderInflightRow(r))
	}
	if len(m.inflight) > maxRows {
		b.WriteString("  " + lipgloss.NewStyle().Foreground(lipgloss.Color(colorTextTertiary)).
			Render(fmt.Sprintf("... %d more (see Models tab)", len(m.inflight)-maxRows)) + "\n")
	}

	return b.String()
}

func (m *Model) renderInflightRow(r api.InflightRequestEntry) string {
	// Elapsed bar (max 12 chars)
	barW := 12
	elapsed := r.ElapsedMs
	scaled := elapsed
	if scaled > 30000 {
		scaled = 30000
	}
	bars := int(float64(barW) * float64(scaled) / 30000.0)
	if bars < 1 {
		bars = 1
	}
	if bars > barW {
		bars = barW
	}

	// Color by duration
	color := colorStatusReady
	if elapsed > 10000 {
		color = colorStatusError
	} else if elapsed > 5000 {
		color = colorStatusWarning
	}

	elapsedStr := humanDuration(elapsed)
	const elapsedW = 5

	// Model name fills the remaining width (capped so wide terminals don't
	// sprawl; kept readable on narrow ones).
	modelW := m.vp.Width - (2 + 1 + barW + 1 + elapsedW + 1 + 2)
	if modelW > 44 {
		modelW = 44
	}
	if modelW < 10 {
		modelW = 10
	}

	return "  [" +
		lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Render(strings.Repeat("█", bars)) +
		strings.Repeat(" ", barW-bars) +
		" " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Render(padPlain(elapsedStr, elapsedW)) +
		"]  " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(colorAccent)).
			Render(padPlain(truncate(r.Model, modelW), modelW)) +
		"\n"
}

// ---------------------------------------------------------------------------
// Loaded Models card
// ---------------------------------------------------------------------------

func (m *Model) renderLoadedModelsCard() string {
	var b strings.Builder

	b.WriteString(m.cardHeader("Loaded Models", colorStatusReady))

	if len(m.models) == 0 {
		b.WriteString(lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorTextTertiary)).
			Render("  No models configured.") + "\n")
		return b.String()
	}

	loaded := 0
	stopping := 0
	stopped := 0
	loading := false
	for _, mod := range m.models {
		switch mod.State {
		case api.ModelReady:
			loaded++
		case api.ModelStarting:
			loading = true
		case api.ModelStopping:
			stopping++
		case api.ModelStopped:
			stopped++
		}
	}

	b.WriteString("  " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(colorStatusReady)).Render(fmt.Sprintf("%d loaded", loaded)) +
		"  │  " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(colorStatusStopping)).Render(fmt.Sprintf("%d stopping", stopping)) +
		"  │  " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(colorStatusStopped)).Render(fmt.Sprintf("%d stopped", stopped)))
	if loading {
		b.WriteString("  │  " + lipgloss.NewStyle().Foreground(lipgloss.Color(colorLoading)).Render("1 loading"))
	}
	b.WriteString("\n")

	// List loaded models
	var loadedNames []string
	for _, mod := range m.models {
		if mod.State == api.ModelReady {
			loadedNames = append(loadedNames, modelName(mod))
		}
	}
	if len(loadedNames) > 0 {
		b.WriteString("  " + lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorAccent)).
			Render(strings.Join(loadedNames, "  │  ")) + "\n")
	}

	// List stopping models
	var stoppingNames []string
	for _, mod := range m.models {
		if mod.State == api.ModelStopping {
			stoppingNames = append(stoppingNames, modelName(mod))
		}
	}
	if len(stoppingNames) > 0 {
		b.WriteString("  Stopping: " + lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorStatusStopping)).
			Render(strings.Join(stoppingNames, "  │  ")) + "\n")
	}

	// Loading indicator
	if loading {
		b.WriteString("  Loading: " + lipgloss.NewStyle().Foreground(lipgloss.Color(colorLoading)).Render("● loading...") + "\n")
	}

	return b.String()
}

// ---------------------------------------------------------------------------
// GPU card (simplified, color-coded bars)
// ---------------------------------------------------------------------------

func (m *Model) renderGPUCard() string {
	var b strings.Builder

	b.WriteString(m.cardHeader("GPU", colorInfo))

	if len(m.gpuStats) == 0 {
		msg := "  Waiting for GPU performance data..."
		switch {
		case m.perfDisabled:
			msg = "  Performance monitoring disabled in llama-swap"
		case m.perfGpuPaused:
			msg = "  GPU monitoring paused until a model is loaded"
		}
		b.WriteString(lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorTextTertiary)).
			Render(msg) + "\n")
		return b.String()
	}

	// Sort GPU IDs for consistent display
	ids := make([]int, 0, len(m.gpuStats))
	for id := range m.gpuStats {
		ids = append(ids, id)
	}
	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if ids[i] > ids[j] {
				ids[i], ids[j] = ids[j], ids[i]
			}
		}
	}

	barW := 20

	for _, id := range ids {
		b.WriteString(m.renderGpuRow(m.gpuStats[id], barW))
	}

	return b.String()
}

func (m *Model) renderGpuRow(gs *api.GpuStat, barW int) string {
	var b strings.Builder

	// GPU name + temp
	tempColor := colorTextPrimary
	tempStr := "--"
	if gpuMetricAvailable(gs, "gpu.temp") {
		tempStr = fmt.Sprintf("%d°C", gs.TempC)
		if gs.TempC > 85 {
			tempColor = colorStatusError
		} else if gs.TempC > 70 {
			tempColor = colorStatusStarting
		}
	} else {
		tempColor = colorTextTertiary
	}

	b.WriteString("  " +
		lipgloss.NewStyle().Bold(true).Render(fmt.Sprintf("GPU %d:", gs.ID)) +
		" " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(colorAccent)).Render(gs.Name) +
		"   " +
		lipgloss.NewStyle().Foreground(lipgloss.Color(tempColor)).Render(tempStr) + "\n")

	// VRAM bar (color-coded)
	if gpuMetricAvailable(gs, "gpu.mem.used") && gpuMetricAvailable(gs, "gpu.mem.total") {
		memPct := 0.0
		if gs.MemTotalMB > 0 {
			memPct = float64(gs.MemUsedMB) / float64(gs.MemTotalMB) * 100
		}
		memBars := barCount(memPct, barW)
		memColor := colorStatusReady
		if memPct > 90 {
			memColor = colorStatusError
		} else if memPct > 70 {
			memColor = colorStatusStarting
		}
		b.WriteString(fmt.Sprintf("    VRAM: [%s%s] %d/%d MB (%.0f%%)\n",
			lipgloss.NewStyle().Foreground(lipgloss.Color(memColor)).Render(strings.Repeat("█", memBars)),
			strings.Repeat(" ", barW-memBars),
			gs.MemUsedMB, gs.MemTotalMB, memPct))
	} else {
		b.WriteString("    VRAM: --\n")
	}

	powerStr := ""
	if gpuMetricAvailable(gs, "gpu.power") {
		if limit, ok := m.gpuPowerLimit(gs.ID); ok {
			powerStr = fmt.Sprintf("%.0fW (%.0f%%)", gs.PowerDrawW, gs.PowerDrawW/float64(limit)*100)
		} else {
			powerStr = fmt.Sprintf("%.0fW", gs.PowerDrawW)
		}
	}

	// GPU util bar (color-coded)
	if gpuMetricAvailable(gs, "gpu.util") {
		gutilBars := barCount(gs.GpuUtilPct, barW)
		gutilColor := colorStatusReady
		if gs.GpuUtilPct > 80 {
			gutilColor = colorStatusError
		} else if gs.GpuUtilPct > 50 {
			gutilColor = colorStatusStarting
		}
		b.WriteString(fmt.Sprintf("    GPU:  [%s%s] %s  %s\n",
			lipgloss.NewStyle().Foreground(lipgloss.Color(gutilColor)).Render(strings.Repeat("█", gutilBars)),
			strings.Repeat(" ", barW-gutilBars),
			fmt.Sprintf("%.0f%%", gs.GpuUtilPct),
			lipgloss.NewStyle().Foreground(lipgloss.Color(colorTextSecondary)).Render(powerStr)))
	} else {
		b.WriteString(fmt.Sprintf("    GPU:  --  %s\n",
			lipgloss.NewStyle().Foreground(lipgloss.Color(colorTextSecondary)).Render(powerStr)))
	}

	return b.String()
}

// ---------------------------------------------------------------------------
// Activity card (last 10 requests)
// ---------------------------------------------------------------------------

const (
	actTimeW   = 8 // "15:43:59"
	actStatusW = 6 // "✓200" symbol + code
	actRateW   = 6 // "Prompt" / "Decode"
	actDurW    = 6 // "1m6s"
)

// statusSymbol returns a color-coded emoji prefix for an HTTP status code.
func statusSymbol(code int) string {
	if code >= 500 {
		return "\u2717" // ✗
	}
	if code >= 400 {
		return "\u26a0\ufe0f" // ⚠️
	}
	return "\u2713" // ✓
}

// activityModelW computes the dynamic model-name column width so rows stretch
// toward the full viewport width, but never sprawl past a cap on wide
// terminals and stay readable on narrow ones.
func (m *Model) activityModelW() int {
	w := m.vp.Width - (2 + actTimeW + 2 + actStatusW + 2 + actRateW + 2 + actRateW + 2 + actDurW)
	if w > 44 {
		w = 44
	}
	if w < 12 {
		w = 12
	}
	return w
}

// padPlain right-pads a plain (non-styled) string to width w so that
// lipgloss styling applied afterwards does not break fmt column alignment.
// Padding uses display width, not byte length, so multi-byte status symbols
// (✓ ⚠ ✗) stay aligned with ASCII columns.
func padPlain(s string, w int) string {
	wid := ansi.StringWidth(s)
	if wid >= w {
		return s
	}
	return s + strings.Repeat(" ", w-wid)
}

func (m *Model) renderActivityCard() string {
	var b strings.Builder

	b.WriteString(m.cardHeader("Recent Activity (last 10)", colorAccent))

	if len(m.activityPage.Data) == 0 {
		b.WriteString(lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorTextTertiary)).
			Render("  No recent activity.") + "\n")
		return b.String()
	}

	mw := m.activityModelW()
	label := func(s string) string {
		return lipgloss.NewStyle().Foreground(lipgloss.Color(colorTextSecondary)).Render(s)
	}

	// Column headers
	b.WriteString("  " +
		label(padPlain("Time", actTimeW)) + "  " +
		label(padPlain("Model", mw)) + "  " +
		label(padPlain("Status", actStatusW)) + "  " +
		label(padPlain("Prompt", actRateW)) + "  " +
		label(padPlain("Decode", actRateW)) + "  " +
		label(padPlain("Dur", actDurW)) +
		"\n")

	// Separator
	b.WriteString("  " +
		strings.Repeat("─", actTimeW) + "  " +
		strings.Repeat("─", mw) + "  " +
		strings.Repeat("─", actStatusW) + "  " +
		strings.Repeat("─", actRateW) + "  " +
		strings.Repeat("─", actRateW) + "  " +
		strings.Repeat("─", actDurW) +
		"\n")

	// Rows (up to 10)
	maxRows := 10
	if len(m.activityPage.Data) < maxRows {
		maxRows = len(m.activityPage.Data)
	}
	for i := 0; i < maxRows; i++ {
		entry := m.activityPage.Data[i]
		b.WriteString(m.renderDashboardActivityRow(entry, mw))
	}

	// Footer
	b.WriteString(lipgloss.NewStyle().
		Foreground(lipgloss.Color(colorTextTertiary)).
		Render(fmt.Sprintf("  Updated: %s ago", humanDuration(time.Since(m.lastActivityRefresh).Milliseconds()))) + "\n")

	return b.String()
}

func (m *Model) renderDashboardActivityRow(entry api.ActivityLogEntry, mw int) string {
	// Time (system local timezone)
	t := entry.Timestamp.Local()
	timeStr := fmt.Sprintf("%02d:%02d:%02d", t.Hour(), t.Minute(), t.Second())

	// Model (full name, truncated to column width, padded before styling)
	model := lipgloss.NewStyle().
		Foreground(lipgloss.Color(colorAccent)).
		Render(padPlain(truncate(entry.Model, mw), mw))

	// Status code (color-coded)
	statusColor := colorStatusReady
	if entry.RespStatusCode >= 500 {
		statusColor = colorStatusError
	} else if entry.RespStatusCode >= 400 {
		statusColor = colorStatusWarning
	}
	status := lipgloss.NewStyle().Foreground(lipgloss.Color(statusColor)).
		Render(padPlain(fmt.Sprintf("%s%d", statusSymbol(entry.RespStatusCode), entry.RespStatusCode), actStatusW))

	// Throughput rates (prompt/s, decode/s)
	ps := lipgloss.NewStyle().Foreground(lipgloss.Color(colorInfo)).
		Render(padPlain(modelRate(entry.Tokens.PromptPerSecond), actRateW))
	ds := lipgloss.NewStyle().Foreground(lipgloss.Color(colorInfo)).
		Render(padPlain(modelRate(entry.Tokens.TokensPerSecond), actRateW))

	// Duration (color-coded by slowness)
	durMs := int64(entry.DurationMs)
	durColor := colorTextPrimary
	if durMs > 10000 {
		durColor = colorStatusError
	} else if durMs > 5000 {
		durColor = colorStatusStarting
	}
	dur := lipgloss.NewStyle().Foreground(lipgloss.Color(durColor)).
		Render(padPlain(humanDuration(durMs), actDurW))

	return fmt.Sprintf("  %s  %s  %s  %s  %s  %s\n",
		timeStr, model, status, ps, ds, dur)
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func humanDuration(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	s := ms / 1000
	if s < 60 {
		return fmt.Sprintf("%ds", s)
	}
	m := s / 60
	s = s % 60
	return fmt.Sprintf("%dm%ds", m, s)
}
