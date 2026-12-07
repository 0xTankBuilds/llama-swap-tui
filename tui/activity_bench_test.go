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

func BenchmarkRenderActivityViewLargeCapture(b *testing.B) {
	m := &Model{}
	m.vp.Width = 126
	m.vp.Height = 22
	m.tab = tabActivity
	m.activityPage.Data = []api.ActivityLogEntry{{ID: 1, Model: "smoke-gemma"}}
	m.detail = benchLargeCaptureDetail()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = m.renderActivityView()
	}
}
