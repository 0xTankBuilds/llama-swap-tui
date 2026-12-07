// Package tui provides the Bubbletea-based terminal UI.
package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"llama-swap-tui/api"

	"github.com/charmbracelet/bubbles/help"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	"github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// ---------------------------------------------------------------------------
// Tab types
// ---------------------------------------------------------------------------

type tab int

const (
	tabStatus tab = iota
	tabActivity
	tabModels
	tabHardware
	tabLogs
	tabProfiles
	tabCount
)

func (t tab) String() string {
	switch t {
	case tabStatus:
		return "Status"
	case tabActivity:
		return "Activity"
	case tabModels:
		return "Models"
	case tabHardware:
		return "Hardware"
	case tabLogs:
		return "Logs"
	case tabProfiles:
		return "Profiles"
	default:
		return "Unknown"
	}
}

// ---------------------------------------------------------------------------
// Connection state
// ---------------------------------------------------------------------------

type connState int

const (
	connDisconnected connState = iota
	connConnecting
	connConnected
)

func (s connState) String() string {
	// Plain label only: renderStatusBar already prepends its own
	// (colored) dot, so embedding one here rendered "● ● disconnected".
	switch s {
	case connDisconnected:
		return "disconnected"
	case connConnecting:
		return "connecting"
	case connConnected:
		return "connected"
	default:
		return "?"
	}
}

// ---------------------------------------------------------------------------
// Messages
// ---------------------------------------------------------------------------

// SSEMsg is a message from the SSE event stream.
type SSEMsg struct {
	Type string
	Data string
}

// SSEErrMsg is a connection error from the SSE stream. It is a struct,
// not an interface type: a type-switch case for an interface type
// matches any error value, so the old `type SSEErrMsg error` also caught
// bare errors returned by the REST poll Cmds (see FetchErrMsg).
type SSEErrMsg struct {
	err error
}

func (e SSEErrMsg) Error() string { return e.err.Error() }

// FetchErrMsg is a REST poll failure (fetchActivity, fetchPerformance,
// ...). Polls retry every second and the last good data stays on screen,
// so a poll failure is never a connection error: it must not touch conn
// and must not set errMsg (which would blank the Activity/Models tabs).
type FetchErrMsg struct {
	err error
}

func (e FetchErrMsg) Error() string { return e.err.Error() }

// PerfCursorRejectedMsg signals that /api/performance rejected the current
// ?after= cursor with HTTP 400 — in practice the server generation changed
// under a live session (llama-swap upgraded pre-v279 → v279+, which rejects
// RFC3339 cursors). The handler forgets the cursor and the detected format
// so the next full poll re-detects; like FetchErrMsg it never touches conn.
type PerfCursorRejectedMsg struct {
	gen uint64 // perfGen at request time; stale rejections are discarded
	seq uint64 // fetch sequence at request time; replies older than the applied one are discarded
}

// ShutdownMsg triggers graceful shutdown.
type ShutdownMsg struct{}

// Fetched messages carry API data into the update loop. Cmd goroutines only
// perform the HTTP fetch and return the data here; they never write Model
// state directly, so the update loop and View() never race.

// VersionFetchedMsg carries the fetched server version.
type VersionFetchedMsg struct {
	info api.VersionInfo
}

type ActivityFetchedMsg struct {
	stats *api.ActivityStats
}

type ActivityPageFetchedMsg struct {
	page api.ActivityPage
}

// CaptureFetchedMsg carries a fetched capture (or its error) into the
// update loop. The Cmd goroutine never touches Model state; Update
// applies the result only if the detail is still open for that row.
type CaptureFetchedMsg struct {
	entryID    int
	captureID  string
	generation int
	capture    *api.ReqRespCapture
	err        error
}

type HardwareFetchedMsg struct {
	hw api.HardwareSnapshot
}

type PerfFetchedMsg struct {
	resp api.PerformanceResponse
	gen  uint64 // perfGen at request time; stale replies are discarded
	seq  uint64 // fetch sequence at request time; replies older than the applied one are discarded
}

type ModelsFetchedMsg struct {
	models []api.Model
}

type ModelActivityFetchedMsg struct {
	name  string
	page  api.ActivityPage
	stats *api.ActivityStats
}

type ProfilesFetchedMsg struct {
	state api.ProfileState
}

// ModelActionMsg reports the outcome of a model action (load / unload /
// cancel-inflight). The goroutine never touches Model state; Update applies
// the status and bookkeeping.
type ModelActionMsg struct {
	action string // "load", "unload", or "cancel"
	target string // model name (or request ID for "cancel")
	err    error
}

// ProfileSwitchMsg reports the outcome of an active-profile switch.
type ProfileSwitchMsg struct {
	name  string
	state *api.ProfileState
	err   error
}

// LogLineMsg is a line from the log stream.
type LogLineMsg string

// ---------------------------------------------------------------------------
// Model
// ---------------------------------------------------------------------------

// Model is the main Bubbletea model.
type Model struct {
	client        *api.Client
	sse           *api.SSEClient
	logStream     <-chan string
	program       *tea.Program
	tab           tab
	conn          connState
	version       api.VersionInfo
	activeProfile string
	hardware      api.HardwareSnapshot
	models        []api.Model
	activityPage  api.ActivityPage
	activityStats *api.ActivityStats
	selected      int
	pageNum       int
	totalPages    int
	// activitySelected is the row selection on the Activity tab. The
	// Models tab uses m.selected for its own list, so the two tabs
	// keep separate indices.
	activitySelected int
	// detail is the expanded capture panel for the selected activity
	// row (issue #26); nil when closed.
	detail *activityDetail
	// activityDetailTop is the viewport line where the capture panel
	// starts; renderActivityView refreshes it on every frame.
	activityDetailTop int
	// detailScrollToTop asks View to scroll the capture panel's first
	// line to the top once the content including it has been set. The
	// panel renders below the table, often past the bottom of the
	// viewport, so opening it must move the reader there.
	detailScrollToTop bool
	// activityScrollToSelection asks View to return to the table once
	// the panel's content is gone: reading leaves the shared viewport
	// scrolled far past it, and the Activity tab has no scroll-up key
	// of its own.
	activityScrollToSelection bool
	// captureGen counts capture fetches started, so each open of a row
	// gets a distinct generation (see activityDetail.generation).
	captureGen int

	// Models
	inflight           []api.InflightRequestEntry
	loading            map[string]bool
	statusMsg          string
	statusTime         time.Time
	selectedModel      string // name of selected model
	modelActivity      api.ActivityPage
	modelActivityStats *api.ActivityStats

	// Live performance (SSE perfsys / perfgpu + /api/performance polling)
	sysStat    *api.SysStat
	gpuStats   map[int]*api.GpuStat // latest per-GPU stats, keyed by GPU ID
	perfCursor *time.Time           // last-seen perf timestamp (?after= cursor: unix millis on v279+ series servers, RFC3339Nano on legacy)

	// perfGpuSources maps a GPU index to the monitor that last reported each
	// metric (gpu.util, gpu.temp, ...), so pausing one monitor clears only
	// its fields while a running monitor's fields for the same GPU survive.
	// perfGpuPaused is true while any GPU monitor is paused.
	perfGpuSources map[int]map[string]string
	perfGpuPaused  bool

	perfSeriesMode bool   // server answers /api/performance in the v279+ series shape
	perfDisabled   bool   // server reports performance monitoring is disabled
	perfGen        uint64 // bumped whenever the perf baseline resets (disabled reply, cursor rejection); replies from older generations are stale (polls overlap: 1s tick, 10s timeout, no in-flight guard) and must not resurrect cleared state
	perfFetchSeq   uint64 // increments for every /api/performance request issued
	perfAppliedSeq uint64 // newest fetch sequence applied; a late older reply must not undo a newer one

	// Log source filter
	logFilter logSourceFilter

	// Profiles
	profiles []api.Profile

	// Auto-refresh
	lastActivityRefresh time.Time
	autoRefreshStarted  bool

	// App version
	appVersion string

	// Horizontal scroll
	hScrollOffset int

	// Activity row scroll offset (Models tab, right pane)
	activityScroll int

	// Window size (for viewport recompute on tab switch)
	winW int
	winH int

	// Viewport for scrollable content
	vp viewport.Model

	// Log buffer
	logLines []string
	logMax   int // max lines to keep

	// Help
	help     help.Model
	helpShow bool

	// Error display
	errMsg string

	// Model load input prompt
	loadModelInput textinput.Model
	loadModelMode  bool // true when input prompt is active

	// Done channel for SSE goroutine
	done chan struct{}
}

// NewModel creates a new TUI model.
func NewModel(client *api.Client, version string) *Model {
	m := &Model{
		client:     client,
		tab:        tabStatus,
		conn:       connDisconnected,
		logMax:     500,
		help:       help.New(),
		done:       make(chan struct{}),
		appVersion: version,
	}
	m.vp = viewport.New(80, 24)
	m.winW, m.winH = 80, 24
	m.loading = make(map[string]bool)
	m.loadModelInput = textinput.New()
	m.loadModelInput.Placeholder = "model name"
	m.loadModelInput.Prompt = "> "
	m.loadModelInput.PlaceholderStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(colorTextTertiary))
	m.loadModelInput.Focus()
	return m
}

// SetProgram sets the program reference used to send messages from goroutines.
func (m *Model) SetProgram(p *tea.Program) {
	m.program = p
}

// Init implements tea.Model.
func (m *Model) Init() tea.Cmd {
	m.startSSE()
	// Fetch initial data so content is visible as soon as the TUI opens.
	return tea.Batch(
		m.fetchVersion(),
		m.fetchModels(),
		m.fetchActivity(),
		m.fetchActivityPage(),
		m.fetchProfiles(),
		m.fetchHardware(),
		m.fetchPerformance(),
	)
}

// Update implements tea.Model.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.handleResize(msg)
		// Arm the auto-refresh timer exactly once, on the first window-size
		// event. Guarded by a dedicated flag (not lastActivityRefresh, which a
		// completed fetch would otherwise make non-zero and starve the timer).
		if !m.autoRefreshStarted {
			m.autoRefreshStarted = true
			return m, m.autoRefreshTick()
		}
		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)

	case tea.MouseMsg:
		// Forward mouse wheel to the shared viewport so content scrolls.
		updatedVP, cmd := m.vp.Update(msg)
		m.vp = updatedVP
		return m, cmd

	case time.Time:
		// Auto-refresh every 1s: activity on the activity tab, hardware on
		// the hardware tab, and GPU/system performance always (the SSE stream
		// does not push perfsys/perfgpu events, so /api/performance must be
		// polled to keep stats live).
		var cmds []tea.Cmd
		if m.tab == tabActivity {
			cmds = append(cmds, m.fetchActivity())
		}
		if m.tab == tabStatus {
			cmds = append(cmds, m.fetchActivityPage())
		}
		if m.tab == tabHardware {
			cmds = append(cmds, m.fetchHardware())
		}
		cmds = append(cmds, m.fetchPerformance())
		cmds = append(cmds, m.autoRefreshTick())
		return m, tea.Batch(cmds...)

	case ShutdownMsg:
		m.closeSSE()
		return m, tea.Quit

	case SSEErrMsg:
		m.conn = connDisconnected
		m.errMsg = msg.Error()
		return m, nil

	case FetchErrMsg:
		// REST poll failure: transient by design (the 1s tick retries)
		// and the SSE stream, not the polls, is the source of truth for
		// connectivity. Keep the last good data; touch neither conn nor
		// errMsg. fetchVersion and fetchModelActivity already swallow
		// poll errors the same way.
		return m, nil

	case PerfCursorRejectedMsg:
		// Stale rejection from a pre-reset request: the baseline it refers
		// to is already gone.
		if msg.gen != m.perfGen {
			return m, nil
		}
		// Polls overlap: an older request's rejection must not reset a
		// baseline that a newer reply already refreshed.
		if msg.seq <= m.perfAppliedSeq {
			return m, nil
		}
		m.perfAppliedSeq = msg.seq
		// Server changed generation mid-session: reset to the unknown
		// state and refetch immediately without a cursor — the response
		// shape re-detects legacy vs v279+ series in applyPerformance.
		m.perfCursor = nil
		m.perfSeriesMode = false
		m.perfGen++
		return m, m.fetchPerformance()

	case SSEMsg:
		return m.handleSSE(msg)

	case VersionFetchedMsg:
		m.version = msg.info
		return m, nil

	case ActivityFetchedMsg:
		m.lastActivityRefresh = time.Now()
		if msg.stats != nil {
			m.activityStats = msg.stats
		}
		return m, nil

	case ActivityPageFetchedMsg:
		m.activityPage = msg.page
		m.syncDetailWithPage()
		return m, nil

	case CaptureFetchedMsg:
		// Ignore stale fetches: the detail may have been closed, or the
		// user may have opened another row while this one was in flight.
		// The generation check also rejects results from an earlier
		// open of the same row, which shares entry and capture IDs.
		if m.detail == nil || msg.generation != m.detail.generation || msg.entryID != m.detail.entryID || msg.captureID != m.detail.captureID {
			return m, nil
		}
		m.detail.loading = false
		m.detail.invalidateRender()
		if msg.err != nil {
			var httpErr *api.HTTPError
			if errors.As(msg.err, &httpErr) && httpErr.StatusCode == http.StatusNotFound {
				// The capture was pruned between listing and fetching.
				m.detail.pruned = true
			} else {
				m.detail.err = msg.err.Error()
			}
			return m, nil
		}
		m.detail.prompts = parseCapture(*msg.capture)
		m.detailScrollToTop = true
		return m, nil

	case HardwareFetchedMsg:
		m.hardware = msg.hw
		return m, nil

	case PerfFetchedMsg:
		// Polls overlap (1s tick, 10s timeout, manual refresh), so a reply
		// can predate a baseline reset (disabled reply, cursor rejection)
		// yet arrive after it. Such stale replies must not resurrect the
		// cleared state: the flag, the cursor, or half-merged GPUs.
		if msg.gen != m.perfGen {
			return m, nil
		}
		// A request issued before a newer one can complete after it. Applying
		// that late reply would undo the newer state (e.g. a pre-model-load
		// paused reply evicting GPU readings a post-load reply just merged).
		if msg.seq <= m.perfAppliedSeq {
			return m, nil
		}
		m.perfAppliedSeq = msg.seq
		m.applyPerformance(msg.resp)
		return m, nil

	case ModelsFetchedMsg:
		m.models = msg.models
		m.clampSelected()
		m.selectedModel = ""
		m.activityScroll = 0
		m.modelActivity = api.ActivityPage{}
		m.modelActivityStats = nil
		return m, nil

	case ModelActivityFetchedMsg:
		m.modelActivity = msg.page
		if msg.stats != nil {
			m.modelActivityStats = msg.stats
		}
		// Activity page for the selected model was replaced — reset the
		// right-pane activity scroll offset.
		m.activityScroll = 0
		return m, nil

	case ProfilesFetchedMsg:
		m.activeProfile = msg.state.Active
		m.profiles = msg.state.Profiles
		return m, nil

	case ModelActionMsg:
		m.statusTime = time.Now()
		if msg.action == "load" {
			delete(m.loading, msg.target)
		}
		switch msg.action {
		case "load":
			if msg.err != nil {
				m.statusMsg = fmt.Sprintf("Failed to load %s: %v", msg.target, msg.err)
			} else {
				m.statusMsg = fmt.Sprintf("Loading %s initiated", msg.target)
			}
		case "unload":
			if msg.err != nil {
				m.statusMsg = fmt.Sprintf("Failed to unload %s: %v", msg.target, msg.err)
			} else {
				m.statusMsg = fmt.Sprintf("Unloaded %s", msg.target)
			}
		case "cancel":
			if msg.err != nil {
				m.statusMsg = fmt.Sprintf("Failed to cancel: %v", msg.err)
			} else {
				m.statusMsg = fmt.Sprintf("Cancelled request %s", msg.target)
			}
		}
		// The model set may have changed — reset the right-pane scroll.
		m.activityScroll = 0
		return m, nil

	case ProfileSwitchMsg:
		m.statusTime = time.Now()
		if msg.err != nil {
			m.statusMsg = fmt.Sprintf("Failed to switch profile: %v", msg.err)
			return m, nil
		}
		m.activeProfile = msg.state.Active
		m.statusMsg = fmt.Sprintf("Switched to %s", m.activeProfile)
		return m, nil

	case LogLineMsg:
		return m.handleLogLine(msg)

	default:
		return m, nil
	}
}

// View implements tea.Model.
func (m *Model) View() string {
	var b strings.Builder

	// Title bar
	b.WriteString(m.renderTitle())
	b.WriteString("\n")

	// Tab bar
	b.WriteString(m.renderTabs())

	// Help overlay
	if m.helpShow {
		b.WriteString(m.renderHelpOverlay())
		return b.String()
	}

	// Newline to separate tab bar from tab content
	b.WriteString("\n")

	// Tab header (sticky, always visible above viewport)
	header := m.renderTabHeader()
	if header != "" {
		// Ensure the header ends with a newline so it never merges with
		// the first content line (the models pane header is a single line
		// without a trailing newline).
		if !strings.HasSuffix(header, "\n") {
			header += "\n"
		}
		b.WriteString(header)
	}

	// Size the viewport for the current tab (sticky header height varies)
	headerH := strings.Count(header, "\n")
	m.recalcVP(headerH)

	// Tab content — scrollable body
	switch m.tab {
	case tabStatus:
		m.recalcVP(0)
		m.vp.SetContent(m.renderDashboard())
		b.WriteString(m.vp.View())
	case tabModels:
		// Models renders its own two-pane layout (left scrolls in the
		// viewport, right pane pinned), so it writes directly.
		b.WriteString(m.renderModelsView())
	case tabActivity:
		m.vp.SetContent(m.renderActivityView())
		m.applyActivityScroll()
		b.WriteString(m.vp.View())
	case tabHardware:
		m.vp.SetContent(m.renderHardwareBody())
		b.WriteString(m.vp.View())
	case tabLogs:
		m.vp.SetContent(m.renderLogsBody())
		b.WriteString(m.vp.View())
	case tabProfiles:
		m.vp.SetContent(m.renderProfilesBody())
		b.WriteString(m.vp.View())
	}
	b.WriteString("\n")

	// Error display
	if m.errMsg != "" {
		b.WriteString("\n")
		b.WriteString(lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorStatusError)).
			Render("Error: " + m.errMsg))
	}

	// Status bar
	b.WriteString(m.renderStatusBar())

	return b.String()
}

// ---------------------------------------------------------------------------
// SSE management
// ---------------------------------------------------------------------------

func (m *Model) startSSE() {
	m.conn = connConnecting
	m.sse = api.NewSSEClient(m.client.BaseURL, nil)
	m.sse.Start(context.Background())

	go m.sseReader()

	// Raw log stream from /logs/stream (replays buffered logs, then tails).
	if ch, err := m.client.StreamLogs(context.Background(), ""); err == nil {
		m.logStream = ch
		go func() {
			for line := range ch {
				if m.program != nil {
					m.program.Send(LogLineMsg(line))
				}
			}
		}()
	}
}

func (m *Model) sseReader() {
	eventsCh := m.sse.Events()
	errsCh := m.sse.Errors()
	for {
		select {
		case <-m.done:
			return
		case event, ok := <-eventsCh:
			if !ok {
				return
			}
			if m.program != nil {
				m.program.Send(SSEMsg{Type: event.Type, Data: event.Data})
			}
		case err, ok := <-errsCh:
			if !ok {
				return
			}
			if m.program != nil {
				m.program.Send(SSEErrMsg{err: err})
			}
		}
	}
}

func (m *Model) closeSSE() {
	if m.sse != nil {
		close(m.done)
		m.sse.Close()
	}
}

// ---------------------------------------------------------------------------
// REST fetchers
// ---------------------------------------------------------------------------

func (m *Model) fetchVersion() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		v, err := m.client.GetVersion(ctx)
		if err != nil {
			return nil
		}
		return VersionFetchedMsg{info: *v}
	}
}

func (m *Model) fetchActivity() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := m.client.GetActivity(ctx, api.ActivityQueryParams{
			Limit: 50,
			Order: "desc",
		})
		if err != nil {
			return FetchErrMsg{err: fmt.Errorf("fetch activity: %w", err)}
		}
		ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel2()
		stats, _ := m.client.GetActivityStats(ctx2, "")
		return ActivityFetchedMsg{stats: stats}
	}
}

func (m *Model) fetchActivityPage() tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		result, err := m.client.GetActivity(ctx, api.ActivityQueryParams{
			Limit: 10,
			Order: "desc",
		})
		if err != nil {
			return FetchErrMsg{err: fmt.Errorf("fetch activity page: %w", err)}
		}
		return ActivityPageFetchedMsg{page: *result}
	}
}

// fetchCapture fetches a request/response capture for the detail panel.
// The entry and capture ID are captured on the UI goroutine so the Cmd
// closure reads no shared state. generation is the open that requested
// the fetch, so Update can ignore results from an earlier open.
func (m *Model) fetchCapture(entry api.ActivityLogEntry, generation int) tea.Cmd {
	entryID, captureID := entry.ID, entry.CaptureID
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		cap, err := m.client.GetCapture(ctx, captureID)
		return CaptureFetchedMsg{entryID: entryID, captureID: captureID, generation: generation, capture: cap, err: err}
	}
}

func (m *Model) fetchHardware() tea.Cmd {
	return func() tea.Msg {
		hw, err := m.client.GetHardware(context.Background())
		if err != nil {
			return FetchErrMsg{err: fmt.Errorf("fetch hardware: %w", err)}
		}
		return HardwareFetchedMsg{hw: *hw}
	}
}

// fetchPerformance polls /api/performance, which the server appends one entry
// per device every 5s into a fixed-size ring buffer. It seeds the latest
// system stats and per-GPU stats so the live sections render without relying
// on SSE perf events.
func (m *Model) fetchPerformance() tea.Cmd {
	// Capture the cursor on the UI goroutine so the Cmd closure reads no
	// shared state. v279+ series servers want the cursor as unix millis and
	// reject RFC3339 with HTTP 400; legacy snapshot servers want RFC3339Nano
	// (sub-second ordering preserved within a poll). A zero cursor sends no
	// after= at all — servers reject the epoch forms.
	cursor := ""
	if m.perfCursor != nil && !m.perfCursor.IsZero() {
		if m.perfSeriesMode {
			cursor = strconv.FormatInt(m.perfCursor.UnixMilli(), 10)
		} else {
			cursor = m.perfCursor.Format(time.RFC3339Nano)
		}
	}
	gen := m.perfGen
	m.perfFetchSeq++
	seq := m.perfFetchSeq
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		resp, err := m.client.GetPerformance(ctx, cursor)
		if err != nil {
			// A cursor rejection means the server generation changed under
			// us (v279+ answers RFC3339 with 400 — e.g. llama-swap was
			// upgraded mid-session). Ask the UI goroutine to forget the
			// cursor and re-detect on a full fetch; a normal failure just
			// rides the discarded FetchErrMsg path.
			var he *api.HTTPError
			if cursor != "" && errors.As(err, &he) && he.StatusCode == http.StatusBadRequest {
				return PerfCursorRejectedMsg{gen: gen, seq: seq}
			}
			return FetchErrMsg{err: fmt.Errorf("fetch performance: %w", err)}
		}
		return PerfFetchedMsg{resp: *resp, gen: gen, seq: seq}
	}
}

// applyPerformance merges new performance entries into the latest-stats
// state. Runs in Update (UI goroutine).
func (m *Model) applyPerformance(resp api.PerformanceResponse) {
	// Recomputed from every response, never sticky: GetPerformance forces
	// Enabled=false on any 503, but a recovered legacy server answers 200
	// WITHOUT the enabled field — keeping the flag set there would let the
	// merge guards discard fresh snapshots forever. IsDisabled() treats an
	// absent field as not disabled, which is exactly the recovery signal.
	m.perfDisabled = resp.IsDisabled()
	if m.perfDisabled {
		// Stale readings must not masquerade as current data: drop them
		// so the Hardware/Status views fall through to the disabled
		// notice. The cursor is reset too — the readings it acknowledged
		// are gone, so the first successful reply after re-enabling must
		// be a full fetch that rebuilds every device and field from the
		// ring buffer; an incremental cursor would leave fields that do
		// not re-report blank forever. Everything below (merge, cursor
		// advance, legacy snapshot handling) is skipped for disabled
		// replies, so their bodies — even ones carrying stale snapshots —
		// cannot touch the model.
		m.sysStat = nil
		m.gpuStats = nil
		m.perfGpuSources = nil
		m.perfGpuPaused = false
		m.perfCursor = nil
		m.perfGen++
		return
	}
	if resp.IsSeriesFormat() {
		m.perfSeriesMode = true
		resp.MergeSysStat(&m.sysStat)
		if m.gpuStats == nil {
			m.gpuStats = make(map[int]*api.GpuStat)
		}
		resp.MergeGpuStats(m.gpuStats)
		m.applyGpuPause(&resp)
		if m.perfCursor == nil {
			m.perfCursor = &time.Time{}
		}
		// Advance to the newest merged sample, never retreat (same rule
		// as the legacy path: rewinding refetches the whole ring buffer).
		if ms := resp.LatestMillis(); ms > 0 {
			next := time.UnixMilli(ms).UTC()
			if next.After(*m.perfCursor) {
				m.perfCursor = &next
			}
		}
		return
	}
	m.applyGpuPause(&resp)
	var lastSys, lastGpu time.Time
	// (Disabled replies returned above: their bodies can never reseed,
	// legacy or series.)
	if n := len(resp.SysStats); n > 0 {
		m.sysStat = &resp.SysStats[n-1]
		lastSys = parsePerfTime(resp.SysStats[n-1].Timestamp)
	}
	if len(resp.GpuStats) > 0 {
		if m.gpuStats == nil {
			m.gpuStats = make(map[int]*api.GpuStat)
		}
		for i := range resp.GpuStats {
			gs := resp.GpuStats[i]
			m.gpuStats[gs.ID] = &gs
			if ts := parsePerfTime(gs.Timestamp); ts.After(lastGpu) {
				lastGpu = ts
			}
		}
	}
	if m.perfCursor == nil {
		m.perfCursor = &time.Time{}
	}
	// Advance to the newest entry seen and never retreat. Stamps carry the
	// server's UTC offset, so compare instants, never raw strings: a lexical
	// mix of "+01:00" and "Z" forms orders wrong. Rewinding on a stale or
	// unparseable entry would make every later poll refetch the whole buffer.
	next := *m.perfCursor
	for _, ts := range []time.Time{lastSys, lastGpu} {
		if ts.After(next) {
			next = ts
		}
	}
	m.perfCursor = &next
}

// applyGpuPause drops the metrics whose monitor llama-swap paused while no
// model is loaded (the default unless performance.disableIdlePause is set).
// A paused monitor appends no samples, so an incremental ?after= poll carries
// no series for it and MergeGpuStats deliberately keeps the last value for
// every field without a fresh sample. Without this, a llama-swap restart with
// no model loaded left the tabs showing the pre-restart usage as current until
// a model load resumed the monitor.
//
// Ownership is tracked per metric, not per device: llama-swap can merge
// several monitors into one GPU (e.g. nvidia-smi paused while lactd keeps
// reporting the same card), so pausing one monitor must clear only its own
// fields and leave the running monitor's readings intact. WaitingForModel is
// the server's explicit list of paused monitors; a metric's source is the
// monitor named on its series.
func (m *Model) applyGpuPause(resp *api.PerformanceResponse) {
	m.perfGpuPaused = false
	if m.perfGpuSources == nil {
		m.perfGpuSources = make(map[int]map[string]string)
	}
	gpuIndex := make(map[string]int, len(resp.Devices))
	for _, d := range resp.Devices {
		if d.Kind == "gpu" {
			gpuIndex[d.ID] = d.Index
		}
	}
	waiting := make(map[string]bool, len(resp.WaitingForModel))
	for _, name := range resp.WaitingForModel {
		waiting[name] = true
	}
	// sysmon reads no GPUs; any other paused monitor can own GPU series.
	for name := range waiting {
		if name != "sysmon" {
			m.perfGpuPaused = true
			break
		}
	}

	// Record ownership for every metric this reply carries, including paused
	// monitors: their tail samples still identify the fields that must go.
	for _, s := range resp.Series {
		idx, ok := gpuIndex[s.Device]
		if !ok || !isGpuMetric(s.Metric) {
			continue
		}
		owners := m.perfGpuSources[idx]
		if owners == nil {
			owners = make(map[string]string)
			m.perfGpuSources[idx] = owners
		}
		owners[s.Metric] = s.Source
	}
	if len(waiting) == 0 {
		return
	}

	for idx, gs := range m.gpuStats {
		owners := m.perfGpuSources[idx]
		active := false
		for _, metric := range gpuMetricNames {
			src, owned := owners[metric]
			if owned && !waiting[src] {
				active = true
				continue
			}
			// A metric owned by a paused monitor, or one with no owner
			// while any GPU monitor is paused, cannot be shown as current.
			// Clear it individually: the other fields may still belong to
			// a running monitor on the same GPU.
			if owned || m.perfGpuPaused {
				clearGpuMetric(gs, metric)
				delete(owners, metric)
			}
		}
		if !active {
			delete(m.gpuStats, idx)
			delete(m.perfGpuSources, idx)
			continue
		}
		// Memory remained from a running monitor (or was cleared by a paused
		// one): refresh the derived percentage from what is still known.
		gs.MemUtilPct = 0
		if gs.MemTotalMB > 0 {
			gs.MemUtilPct = float64(gs.MemUsedMB) / float64(gs.MemTotalMB) * 100
		}
	}
	// Drop ownership for GPUs no longer cached.
	for idx := range m.perfGpuSources {
		if m.gpuStats[idx] == nil {
			delete(m.perfGpuSources, idx)
		}
	}
}

// gpuMetricNames lists the GpuStat fields that series metrics populate. It is
// the unit of idle-pause ownership and of the renderers' availability checks.
var gpuMetricNames = []string{
	"gpu.util",
	"gpu.temp",
	"gpu.mem.temp",
	"gpu.fan",
	"gpu.power",
	"gpu.mem.used",
	"gpu.mem.total",
}

// isGpuMetric reports whether a series metric maps to a GpuStat field that
// MergeGpuStats maintains. Ownership of other gpu.* metrics (e.g. the power
// limit) is irrelevant here because no cached field depends on it.
func isGpuMetric(metric string) bool {
	switch metric {
	case "gpu.util", "gpu.temp", "gpu.mem.temp", "gpu.fan", "gpu.power", "gpu.mem.used", "gpu.mem.total":
		return true
	}
	return false
}

// clearGpuMetric zeroes the GpuStat field owned by a paused monitor and marks
// it absent, so the views render it as unavailable rather than a real zero.
func clearGpuMetric(gs *api.GpuStat, metric string) {
	if gs.Present == nil {
		gs.Present = make(map[string]bool)
	}
	gs.Present[metric] = false
	switch metric {
	case "gpu.util":
		gs.GpuUtilPct = 0
	case "gpu.temp":
		gs.TempC = 0
	case "gpu.mem.temp":
		gs.VramTempC = 0
	case "gpu.fan":
		gs.FanSpeedPct = 0
	case "gpu.power":
		gs.PowerDrawW = 0
	case "gpu.mem.used":
		gs.MemUsedMB = 0
	case "gpu.mem.total":
		gs.MemTotalMB = 0
	}
}

// parsePerfTime turns a server timestamp into an instant, tolerating absent or
// malformed stamps (zero time, which never advances the cursor).
func parsePerfTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

func (m *Model) fetchModels() tea.Cmd {
	return func() tea.Msg {
		models, err := m.client.GetModels(context.Background())
		if err != nil {
			return FetchErrMsg{err: fmt.Errorf("fetch models: %w", err)}
		}
		return ModelsFetchedMsg{models: models}
	}
}

// clampSelected ensures m.selected is within valid bounds for the current models list.
func (m *Model) clampSelected() {
	if len(m.models) == 0 {
		m.selected = 0
	} else if m.selected >= len(m.models) {
		m.selected = len(m.models) - 1
	}
}

func (m *Model) fetchModelActivity(modelName string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		page, err := m.client.GetActivity(ctx, api.ActivityQueryParams{
			Models: []string{modelName},
			Limit:  30,
			Order:  "desc",
		})
		if err != nil {
			return ModelActivityFetchedMsg{name: modelName}
		}
		ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel2()
		stats, _ := m.client.GetActivityStats(ctx2, modelName)
		return ModelActivityFetchedMsg{name: modelName, page: *page, stats: stats}
	}
}

func (m *Model) fetchProfiles() tea.Cmd {
	return func() tea.Msg {
		state, err := m.client.GetProfiles(context.Background())
		if err != nil {
			return FetchErrMsg{err: fmt.Errorf("fetch profiles: %w", err)}
		}
		return ProfilesFetchedMsg{state: *state}
	}
}

// ---------------------------------------------------------------------------
// SSE event handling
// ---------------------------------------------------------------------------

func (m *Model) handleSSE(msg SSEMsg) (tea.Model, tea.Cmd) {
	// Any event arriving on the stream proves the connection is live
	// again, so drop a stale disconnect error here. errMsg is only ever
	// set by SSEErrMsg and was never cleared, which left the red
	// "Error: ..." line at the bottom (and blanked the Activity and
	// Models tabs, which render errMsg instead of content) after a
	// reconnect until the next disconnect overwrote it.
	m.errMsg = ""

	// The server may wrap events in a "message" envelope:
	//   event:message
	//   data:{"type":"modelStatus","data":...}
	// Unwrap the envelope so the inner type is handled below.
	if msg.Type == "message" {
		var envelope struct {
			Type string `json:"type"`
			Data any    `json:"data"`
		}
		if err := json.Unmarshal([]byte(msg.Data), &envelope); err == nil {
			msg.Type = envelope.Type
			if envelope.Data != nil {
				switch v := envelope.Data.(type) {
				case string:
					// The data may be a JSON-encoded string (double-encoded).
					// Unwrap it so the inner handler can parse the real payload.
					var inner any
					if err := json.Unmarshal([]byte(v), &inner); err == nil {
						b, _ := json.Marshal(inner)
						msg.Data = string(b)
					} else {
						msg.Data = v
					}
				case map[string]any:
					b, _ := json.Marshal(v)
					msg.Data = string(b)
				case []any:
					b, _ := json.Marshal(v)
					msg.Data = string(b)
				default:
					b, _ := json.Marshal(v)
					msg.Data = string(b)
				}
			}
		}
	}

	switch msg.Type {
	case "modelStatus":
		m.conn = connConnected
		var models []api.Model
		if err := json.Unmarshal([]byte(msg.Data), &models); err == nil {
			m.models = models
			m.clampSelected()
		}

	case "logData":
		m.conn = connConnected
		var logData api.LogDataEnvelope
		if err := json.Unmarshal([]byte(msg.Data), &logData); err == nil {
			m.logLines = append(m.logLines, logData.Data)
			if len(m.logLines) > m.logMax {
				m.logLines = m.logLines[len(m.logLines)-m.logMax:]
			}
		}

	case "activity":
		m.conn = connConnected
		// New activity row — trigger refresh
		return m, m.fetchActivity()

	case "inflight":
		m.conn = connConnected
		var stats api.InFlightStats
		if err := json.Unmarshal([]byte(msg.Data), &stats); err != nil {
			break
		}
		switch stats.Operation {
		case "snapshot":
			m.inflight = stats.Requests
		case "upsert":
			if stats.Request != nil {
				found := false
				for i, r := range m.inflight {
					if r.ID == stats.Request.ID {
						m.inflight[i] = *stats.Request
						found = true
						break
					}
				}
				if !found {
					m.inflight = append(m.inflight, *stats.Request)
				}
			}
		case "remove":
			for i, r := range m.inflight {
				if r.ID == stats.ID {
					m.inflight = append(m.inflight[:i], m.inflight[i+1:]...)
					break
				}
			}
		}

	case "uiConfig":
		m.conn = connConnected
		// TODO: update UI config

	case "profileChanged":
		m.conn = connConnected
		// TODO: parse and update active profile

	case "perfsys":
		m.conn = connConnected
		// Late SSE events must not resurrect readings that a disabled
		// /api/performance response just cleared; the poll merge paths
		// apply the same guard.
		if !m.perfDisabled {
			var sysStat api.SysStat
			if err := json.Unmarshal([]byte(msg.Data), &sysStat); err == nil {
				m.sysStat = &sysStat
			}
		}

	case "perfgpu":
		m.conn = connConnected
		if !m.perfDisabled {
			var gpuStat api.GpuStat
			if err := json.Unmarshal([]byte(msg.Data), &gpuStat); err == nil {
				if m.gpuStats == nil {
					m.gpuStats = make(map[int]*api.GpuStat)
				}
				m.gpuStats[gpuStat.ID] = &gpuStat
			}
		}
	}
	return m, nil
}

// ---------------------------------------------------------------------------
// Key handling
// ---------------------------------------------------------------------------

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	// Help overlay takes priority
	if m.helpShow {
		if msg.String() == "?" || msg.String() == "esc" {
			m.helpShow = false
			return m, nil
		}
		return m, nil
	}

	// Model load input prompt takes priority when active
	if m.loadModelMode {
		switch msg.String() {
		case "enter":
			name := m.loadModelInput.Value()
			m.loadModelMode = false
			m.loadModelInput.Blur()
			if name == "" {
				return m, nil
			}
			m.statusMsg = fmt.Sprintf("Loading model %s...", name)
			m.statusTime = time.Now()
			return m, func() tea.Msg {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				err := m.client.LoadModel(ctx, name)
				return ModelActionMsg{action: "load", target: name, err: err}
			}
		case "esc", "ctrl+c":
			m.loadModelMode = false
			m.loadModelInput.Blur()
			return m, nil
		default:
			inputModel, cmd := m.loadModelInput.Update(msg)
			m.loadModelInput = inputModel
			return m, cmd
		}
	}

	// The expanded capture panel is a reading view: while it is open the
	// scrolling keys move the panel, not the row selection or the
	// activity pager (which would otherwise change page under the reader).
	// Esc (below) closes it and returns to the table.
	if m.tab == tabActivity && m.detail != nil && m.errMsg == "" {
		switch msg.String() {
		case "j", "down", "ctrl+j":
			m.scrollActivityDetail(1)
			return m, nil
		case "k", "up", "ctrl+k":
			m.scrollActivityDetail(-1)
			return m, nil
		case "pgdown", "ctrl+d":
			m.scrollActivityDetail(m.vp.Height)
			return m, nil
		case "pgup", "ctrl+u":
			m.scrollActivityDetail(-m.vp.Height)
			return m, nil
		case "home":
			m.vp.SetYOffset(m.activityDetailTop)
			return m, nil
		case "end":
			m.vp.GotoBottom()
			return m, nil
		}
	}

	// The tab may change below; the detail panel belongs to the
	// Activity tab, so leaving it closes the panel.
	prevTab := m.tab

	switch msg.String() {
	case "q", "ctrl+c":
		m.closeSSE()
		return m, tea.Quit

	case "?":
		m.helpShow = true
		return m, nil

	case "r":
		return m, m.refreshCurrentTab()

	case "1":
		m.tab = tabStatus
	case "2":
		m.tab = tabActivity
	case "3":
		m.tab = tabModels
	case "4":
		m.tab = tabHardware
	case "5":
		m.tab = tabLogs
	case "6":
		m.tab = tabProfiles
	case "tab", "n":
		m.tab = (m.tab + 1) % tabCount
	case "shift+tab", "h", "p":
		m.tab = (m.tab - 1 + tabCount) % tabCount
	case "l":
		switch m.tab {
		case tabModels:
			return m, m.loadSelectedModel()
		default:
			m.tab = (m.tab + 1) % tabCount
		}
	case "L":
		switch m.tab {
		case tabModels:
			m.loadModelMode = true
			m.loadModelInput.Reset()
			m.loadModelInput.Focus()
			return m, nil
		}

	// Tab-specific navigation
	case "pgdown", "ctrl+d":
		switch m.tab {
		case tabActivity:
			return m, m.activityNextPage()
		case tabModels:
			m.modelActivityScrollDown()
		case tabHardware:
			m.vp.PageDown()
		case tabLogs:
			m.vp.PageDown()
		}
	case "pgup", "ctrl+u":
		switch m.tab {
		case tabActivity:
			return m, m.activityPrevPage()
		case tabModels:
			m.modelActivityScrollUp()
		case tabHardware:
			m.vp.PageUp()
		case tabLogs:
			m.vp.PageUp()
		}
	case "u":
		switch m.tab {
		case tabModels:
			return m, m.unloadSelectedModel()
		}
	case "x":
		switch m.tab {
		case tabModels:
			return m, m.cancelSelectedRequest()
		}
	case "f":
		switch m.tab {
		case tabLogs:
			m.cycleLogFilter()
		}
	case "end":
		switch m.tab {
		case tabLogs:
			m.logScrollToBottom()
		}
	case "j", "down":
		switch m.tab {
		case tabActivity:
			m.activitySelectDown()
		case tabHardware:
			m.vp.ScrollDown(1)
		case tabLogs:
			m.logScrollDown()
		case tabModels:
			return m, m.modelScrollDown()
		case tabProfiles:
			m.profileScrollDown()
		}
	case "k", "up":
		switch m.tab {
		case tabActivity:
			m.activitySelectUp()
		case tabHardware:
			m.vp.ScrollUp(1)
		case tabLogs:
			m.logScrollUp()
		case tabModels:
			return m, m.modelScrollUp()
		case tabProfiles:
			m.profileScrollUp()
		}
	case "esc":
		if m.detail != nil {
			m.closeActivityDetail()
			return m, nil
		}
	case "enter":
		switch m.tab {
		case tabProfiles:
			return m, m.switchSelectedProfile()
		case tabActivity:
			return m, m.toggleActivityDetail()
		}
	case "right":
		if m.tab == tabActivity {
			m.hScrollOffset += 10
		}
		return m, nil
	case "left":
		if m.tab == tabActivity {
			m.hScrollOffset = max(0, m.hScrollOffset-10)
		}
		return m, nil
	}

	// Leaving the Activity tab closes the expanded capture panel.
	if m.tab != prevTab {
		m.closeActivityDetail()
	}

	return m, nil
}

// autoRefreshTick schedules the next auto-refresh tick. The callback MUST
// return the timestamp: tea.Tick sends the callback's result into the update
// loop, and Update relies on `case time.Time` to run the refresh and
// reschedule the next tick. Returning nil silently kills the chain after the
// first tick (the nil message falls into the default case and is dropped).
func (m *Model) autoRefreshTick() tea.Cmd {
	return tea.Tick(1*time.Second, func(t time.Time) tea.Msg { return t })
}

func (m *Model) refreshCurrentTab() tea.Cmd {
	switch m.tab {
	case tabStatus:
		return tea.Batch(m.fetchVersion(), m.fetchModels(), m.fetchActivityPage(), m.fetchHardware(), m.fetchPerformance())
	case tabActivity:
		return m.fetchActivity()
	case tabHardware:
		return tea.Batch(m.fetchHardware(), m.fetchPerformance())
	case tabModels:
		return m.fetchModels()
	case tabProfiles:
		return m.fetchProfiles()
	default:
		return nil
	}
}

// ---------------------------------------------------------------------------
// Resize
// ---------------------------------------------------------------------------

func (m *Model) handleResize(msg tea.WindowSizeMsg) {
	m.winW = msg.Width
	m.winH = msg.Height
}

// chromeLines is the fixed chrome around tab content: title (1) +
// tab bar (3) + status bar (2) + trailing line (1). The sticky header
// height varies per tab and is added separately.
const chromeLines = 7

// recalcVP sizes the scrollable viewport to the remaining room after the
// fixed chrome and the sticky header.
func (m *Model) recalcVP(headerH int) {
	m.vp.Width = m.winW
	contentH := m.winH - chromeLines - headerH
	// The red error line below the viewport adds a row while errMsg is
	// set; shrink the viewport by that row so the whole frame still fits
	// in winH instead of pushing the title row out of the pane.
	if m.errMsg != "" {
		contentH--
	}
	if contentH < 1 {
		contentH = 1
	}
	m.vp.Height = contentH
}

// ---------------------------------------------------------------------------
// Render helpers
// ---------------------------------------------------------------------------

func (m *Model) renderTitle() string {
	return m.renderConnDot() +
		lipgloss.NewStyle().
			Bold(true).
			Foreground(lipgloss.Color(colorAccent)).
			Render(" llama-swap-tui ") +
		lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorTextSecondary)).
			Render(fmt.Sprintf("[%s]", m.client.BaseURL))
}

// renderConnDot renders the server connection indicator shown at the top
// left of the header: a green dot when the llama-swap server is connected,
// amber otherwise (disconnected or still connecting).
func (m *Model) renderConnDot() string {
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(m.connDotColor())).
		Render("●")
}

// connDotColor returns the color token for the header connection
// indicator: green when connected, amber when not (matching the
// status bar convention for the same states).
func (m *Model) connDotColor() string {
	if m.conn == connConnected {
		return colorStatusReady
	}
	return colorStatusWarning
}

func (m *Model) renderTabs() string {
	// Box-drawing tab bar with active tab highlight
	var topLine, botLine strings.Builder
	topLine.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(colorBorder)).Render("╭" + strings.Repeat("─", tabWidth*int(tabCount)+int(tabCount)-1) + "╮"))

	var rows []string
	for i := 0; i < int(tabCount); i++ {
		label := tab(i).String()
		if i == int(m.tab) {
			rows = append(rows, lipgloss.NewStyle().
				Background(lipgloss.Color(colorHighlight)).
				Foreground(lipgloss.Color(colorAccent)).
				Bold(true).
				Width(tabWidth).
				Align(lipgloss.Center).
				Render(label))
		} else {
			rows = append(rows, lipgloss.NewStyle().
				Foreground(lipgloss.Color(colorTextSecondary)).
				Width(tabWidth).
				Align(lipgloss.Center).
				Render(label))
		}
	}

	midLine := lipgloss.NewStyle().
		Foreground(lipgloss.Color(colorBorder)).
		Render(tabBorderChar) +
		strings.Join(rows, lipgloss.NewStyle().Foreground(lipgloss.Color(colorBorder)).Render(tabBorderChar)) +
		lipgloss.NewStyle().Foreground(lipgloss.Color(colorBorder)).Render(tabBorderChar)

	botLine.WriteString(lipgloss.NewStyle().Foreground(lipgloss.Color(colorBorder)).Render("╰" + strings.Repeat("─", tabWidth*int(tabCount)+int(tabCount)-1) + "╯"))

	return topLine.String() + "\n" + midLine + "\n" + botLine.String()
}

func (m *Model) renderStatusBar() string {
	status := lipgloss.NewStyle().
		Foreground(lipgloss.Color(colorStatusReady)).
		Render("●")
	if m.conn != connConnected {
		status = lipgloss.NewStyle().
			Foreground(lipgloss.Color(colorStatusWarning)).
			Render("●")
	}

	parts := []string{
		status + " " + m.conn.String(),
	}
	if m.activeProfile != "" {
		parts = append(parts, "Profile: "+m.activeProfile)
	}
	if m.version.Version != "" && m.version.Version != "unknown" {
		parts = append(parts, "API:"+m.version.Version)
	}
	parts = append(parts, m.appVersion)
	parts = append(parts, "q", "r", "?")

	bar := lipgloss.NewStyle().
		Foreground(lipgloss.Color(colorTextSecondary)).
		Render(strings.Join(parts, "  |  "))

	// Status bar with top border for visual separation
	contentW := m.vp.Width - 2
	bar = lipgloss.NewStyle().Width(contentW).Render(bar)
	return lipgloss.NewStyle().
		Border(lipgloss.Border{Top: separatorChar, TopLeft: "╭", TopRight: "╮"}).
		BorderForeground(lipgloss.Color(colorBorder)).
		Render(bar)
}

func (m *Model) renderHelpOverlay() string {
	overlay := lipgloss.NewStyle().
		Width(65).
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(colorAccent)).
		Render(
			"Keyboard Shortcuts\n\n" +
				"  q / Ctrl+C       Quit\n" +
				"  ?                Toggle help\n" +
				"  r                Refresh current tab\n" +
				"  1-6              Switch tabs\n" +
				"  tab / shift+tab  Next / prev tab\n\n" +
				"  Activity (2):  j/k select row  enter=details  ←/→ h-scroll\n" +
				"                  details: j/k or ctrl+j/k scroll  home/end\n" +
				"                  pgup/pgdn page the open detail\n" +
				"  Models (3):    j/k navigate  l=load  L=name  u=unload  x=cancel\n" +
				"                  pgup/pgdown scroll activity rows\n" +
				"  Hardware (4):  j/k scroll  pgup/pgdown pages  r refresh\n" +
				"  Logs (5):      f cycle filter  end=scroll to bottom\n" +
				"  Profiles (6):  j/k navigate  enter=switch\n" +
				"  Status (1):    r refresh (mouse wheel scrolls)",
		)
	return lipgloss.NewStyle().
		Width(80).
		Height(20).
		Align(lipgloss.Center, lipgloss.Center).
		Render(overlay)
}

// ---------------------------------------------------------------------------
// Tab header helpers
// ---------------------------------------------------------------------------

func (m *Model) renderTabHeader() string {
	switch m.tab {
	case tabStatus:
		return ""
	case tabActivity:
		return m.renderActivityHeader()
	case tabModels:
		return m.renderModelsHeader()
	case tabHardware:
		return m.renderHardwareHeader()
	case tabLogs:
		return m.renderLogsHeader()
	case tabProfiles:
		return m.renderProfilesHeader()
	}
	return ""
}

// ---------------------------------------------------------------------------
// Tab view stubs
// ---------------------------------------------------------------------------

func (m *Model) handleLogLine(line LogLineMsg) (tea.Model, tea.Cmd) {
	m.logLines = append(m.logLines, string(line))
	if len(m.logLines) > m.logMax {
		m.logLines = m.logLines[len(m.logLines)-m.logMax:]
	}
	// Auto-scroll to bottom
	if m.tab == tabLogs {
		m.vp.GotoBottom()
	}
	return m, nil
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-1] + "…"
}
