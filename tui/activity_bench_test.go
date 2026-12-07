package tui

import (
	"strings"
	"testing"

	"llama-swap-tui/api"
)

// benchLargeCaptureDetail is a capture roughly the size the TUI sees in
// practice (~1.4 MB decoded): the panel wraps to thousands of lines, so
// every uncached render costs real time. The render cache in activityDetail
// exists because of this.
func benchLargeCaptureDetail() *activityDetail {
	return &activityDetail{
		entryID: 1, model: "smoke-gemma", time: "12:00:00",
		prompts: captureDetail{
			input:  "system: " + strings.Repeat("word filler text ", 17400),
			output: strings.Repeat("reply filler text ", 8700),
		},
	}
}

func benchLargeCaptureModel() *Model {
	m := &Model{}
	m.vp.Width = 126
	m.vp.Height = 22
	m.tab = tabActivity
	m.activityPage.Data = []api.ActivityLogEntry{{ID: 1, Model: "smoke-gemma"}}
	m.detail = benchLargeCaptureDetail()
	return m
}

// Warm: the cached panel is reused, like every frame after the first while
// the user scrolls through one capture.
func BenchmarkRenderActivityViewLargeCaptureWarm(b *testing.B) {
	m := benchLargeCaptureModel()
	m.renderActivityView() // prime the cache
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.renderActivityView()
	}
}

// Cold: the panel is wrapped and clipped every iteration, like opening a
// capture or resizing the terminal.
func BenchmarkRenderActivityViewLargeCaptureCold(b *testing.B) {
	m := benchLargeCaptureModel()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.detail.invalidateRender()
		_ = m.renderActivityView()
	}
}

// Full frame through View, including the viewport's per-line width
// measurement in SetContent.
func BenchmarkViewActivityLargeCaptureWarm(b *testing.B) {
	m := benchLargeCaptureModel()
	m.client = api.NewClient("http://bench.invalid", nil)
	m.winW, m.winH = 128, 32
	m.View() // prime the cache
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.View()
	}
}
