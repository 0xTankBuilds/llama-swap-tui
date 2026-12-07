# llama-swap-tui

A terminal UI (TUI) for [llama-swap](https://github.com/mostlygeek/llama-swap) — monitor model swaps, request activity, hardware stats, in-flight requests, GPU metrics, and more from your terminal.

![llama-swap-tui](https://img.shields.io/badge/go-1.24+-blue)
![llama-swap-tui](https://img.shields.io/badge/license-MIT-green)

## Features

- **Status Dashboard (Tab 1)** — 4-card real-time overview: In-flight requests (with elapsed bars), Loaded Models (state breakdown), GPU (VRAM/util/power bars), and Recent Activity (last 10 requests, auto-refreshing every 1s)
- **Activity Tab** — Paginated request log with status codes, token metrics, and throughput stats; horizontal scrolling with adaptive columns that keep prefill/decode (P/s, D/s) visible on narrow terminals
- **Models Tab** — List all configured models with color-coded states (ready/starting/stopped/shutdown); load models by selection or by name, unload models, and cancel in-flight requests
- **Hardware Tab** — CPU model, core count, memory, accelerators/GPUs, per-core CPU utilization bars, memory/swap usage bars, and live multi-GPU performance (temperature, VRAM, fan speed, power draw)
- **Logs Tab** — Live streaming logs with source filtering (All / Proxy / Upstream)
- **Profiles Tab** — View and switch between named model pinning profiles
- **Real-time Updates** — SSE-powered live updates for model status, activity, in-flight requests, and logs; live hardware/GPU performance polled every 5s from `/api/performance`; Status dashboard auto-refreshes every 1s
- **Keyboard-driven** — Full keyboard navigation with tab-specific shortcuts

## Screenshots

### Status Dashboard
Real-time overview of in-flight requests, loaded models, GPU metrics, and recent activity.

> _Screenshot not yet captured._

![Status Dashboard](docs/screenshots/status.png)

### Activity Tab
Shows paginated request logs with color-coded HTTP status codes, token metrics, and throughput statistics.

![Activity Tab](docs/screenshots/activity.png)

### Models Tab
Lists all models with their current state, supports loading/unloading models and cancelling in-flight requests.

![Models Tab](docs/screenshots/models.png)

### Hardware Tab
Displays system information, CPU per-core utilization, memory/swap usage, GPU details, and live GPU performance metrics.

![Hardware Tab](docs/screenshots/hardware.png)

### Logs Tab
Live streaming logs with source filtering and auto-scroll.

![Logs Tab](docs/screenshots/logs.png)

## Installation

### Prerequisites

- [Go 1.24.2](https://go.dev/dl/) or later
- A running [llama-swap](https://github.com/mostlygeek/llama-swap) instance

### Download a release

Tagged releases ship prebuilt binaries for Linux, macOS and Windows (amd64 and arm64) on the [Releases page](https://github.com/0xTankBuilds/llama-swap-tui/releases). Download the archive for your platform, unpack it, and run `./llama-swap-tui`.

### Build from source

```bash
git clone <repository-url>
cd llama-swap-tui
go build -o llama-swap-tui .
```

### Run

```bash
# Connect to llama-swap on default localhost:8080
./llama-swap-tui

# Connect to a custom host
./llama-swap-tui --host http://localhost:8080

# Or use the LLAMA_SWAP_URL environment variable
export LLAMA_SWAP_URL=http://your-llama-swap-host:8080
./llama-swap-tui
```

## Usage

### Keyboard Shortcuts

| Key | Action |
|---|---|
| `q` / `Ctrl+C` | Quit the TUI |
| `r` | Refresh the current tab |
| `?` | Toggle the help overlay |
| `1` | Switch to Status tab |
| `2` | Switch to Activity tab |
| `3` | Switch to Models tab |
| `4` | Switch to Hardware tab |
| `5` | Switch to Logs tab |
| `6` | Switch to Profiles tab |
| `Tab` / `Shift+Tab` | Next / Previous tab |

### Tab-specific shortcuts

#### Status (Tab 1)
| Key | Action |
|---|---|
| `j` / `Down` | Scroll down |
| `k` / `Up` | Scroll up |

#### Activity (Tab 2)
| Key | Action |
|---|---|
| `j` / `Down` | Select next row (scroll down while a detail is open) |
| `k` / `Up` | Select previous row (scroll up while a detail is open) |
| `Ctrl+J` / `Ctrl+K` | Scroll the open detail one line |
| `Home` / `End` | Jump to the start / end of the open detail |
| `PageDown` / `Ctrl+D` | Next page (page down through the open detail) |
| `PageUp` / `Ctrl+U` | Previous page (page up through the open detail) |
| `Enter` | Open / close the capture detail for the selected row |
| `Esc` | Close the capture detail |
| `←` / `→` | Horizontal scroll |

#### Models (Tab 3)
| Key | Action |
|---|---|
| `j` / `Down` | Select next model |
| `k` / `Up` | Select previous model |
| `l` | Load selected model |
| `L` | Load model by name (prompt) |
| `u` | Unload selected model |
| `x` | Cancel selected in-flight request |

#### Hardware (Tab 4)
| Key | Action |
|---|---|
| `j` / `Down` | Scroll down |
| `k` / `Up` | Scroll up |
| `PageDown` / `Ctrl+D` | Page down |
| `PageUp` / `Ctrl+U` | Page up |
| `r` | Refresh hardware + performance |

#### Logs (Tab 5)
| Key | Action |
|---|---|
| `f` | Cycle source filter (All → Proxy → Upstream → All) |
| `End` | Scroll to bottom of logs |

#### Profiles (Tab 6)
| Key | Action |
|---|---|
| `j` / `Down` | Select next profile |
| `k` / `Up` | Select previous profile |
| `Enter` | Switch to selected profile |

## Architecture

```
llama-swap-tui/
├── main.go              # Entry point, CLI flags, signal handling
├── api/
│   ├── types.go         # Go type definitions for llama-swap API
│   └── client.go        # SSE client + REST client
├── tui/
│   ├── app.go           # Main Bubbletea model, view, key handling
│   ├── status.go        # Status Dashboard tab rendering
│   ├── activity.go      # Activity tab rendering
│   ├── models.go        # Models tab rendering
│   ├── hardware.go      # Hardware tab rendering
│   ├── logs.go          # Logs tab rendering
│   ├── profiles.go      # Profiles tab rendering
│   ├── style.go         # Lipgloss styling definitions
│   ├── hscroll_test.go  # Horizontal scroll unit tests
│   ├── header_conn_test.go  # Connection dot / error routing tests
│   ├── models_layout_test.go  # Models layout unit tests
│   ├── performance_test.go  # Perf cursor unit tests + live integration test
│   └── tick_test.go     # Tick message unit tests
├── docs/screenshots/    # Screenshot images for README
├── .tmp/web/            # Transient web state (ignored)
└── llama-swap-tui       # Built binary (ignored)
```

### API Layer

The `api` package provides two communication channels to llama-swap:

- **SSE (Server-Sent Events)** — Real-time stream at `/api/events` with 8 event types: `modelStatus`, `logData`, `activity`, `inflight`, `uiConfig`, `profileChanged`, `perfsys`, `perfgpu`
- **REST API** — HTTP GET/POST/PUT for fetching and mutating state (models, profiles, activity, hardware, etc.)

### TUI Layer

Built with [Bubbletea](https://github.com/charmbracelet/bubbletea) using the MVU (Model-View-Update) pattern:

- **Model** — Holds all application state (models, activity, hardware, logs, profiles, in-flight requests, GPU metrics)
- **View** — Renders the current tab content with lipgloss styling
- **Update** — Processes keyboard input, SSE events, HTTP responses, and auto-refresh ticks as messages

## Dependencies

| Package | Purpose |
|---|---|
| `github.com/charmbracelet/bubbletea` | Terminal UI framework (MVU pattern) |
| `github.com/charmbracelet/bubbles` | TUI components (viewport, help, key bindings) |
| `github.com/charmbracelet/lipgloss` | Terminal styling and layout |
| `github.com/charmbracelet/x/ansi` | ANSI-aware text width computation (horizontal scrolling) |

## License

MIT
