package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"llama-swap-tui/api"
)

// TestGetPerformanceAny503MeansDisabled covers the disabled-detection edge:
// llama-swap answers 503 only when performance monitoring is disabled, but
// the body is unreliable — older builds send {"enabled":false}, proxies send
// empty bodies or unrelated JSON. Status decides, never the body: every 503
// must read as disabled (Enabled=false, no error) so the UI shows the
// disabled notice instead of an endless "Waiting for data".
func TestGetPerformanceAny503MeansDisabled(t *testing.T) {
	bodies := []struct {
		name string
		body string
	}{
		{"enabled false", `{"enabled":false}`},
		{"empty object (proxy)", `{}`},
		{"empty body", ``},
		{"non-JSON body", `<html>Bad Gateway</html>`},
		{"contradictory enabled:true", `{"enabled":true}`},
	}
	for _, tc := range bodies {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			resp, err := api.NewClient(srv.URL, http.Header{}).GetPerformance(context.Background(), "")
			if err != nil {
				t.Fatalf("503 %s surfaced as fetch failure: %v", tc.name, err)
			}
			if !resp.IsDisabled() {
				t.Errorf("503 %s not reported as disabled (Enabled=%v)", tc.name, resp.Enabled)
			}
		})
	}
}

// A genuine failure (not 503) must still surface as an error: GetPerformance
// only forgives the disabled signal, not real HTTP trouble.
func TestGetPerformanceOtherErrorsStillFail(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	if _, err := api.NewClient(srv.URL, http.Header{}).GetPerformance(context.Background(), ""); err == nil {
		t.Fatal("HTTP 500 did not surface as an error")
	}
}

// TestMutationPathsAreEscaped guards against a model id or request id
// containing "/" forging a different API path: the client must percent-escape
// interpolated path segments so the raw request path keeps the name as ONE
// segment (%2F instead of a real slash).
func TestMutationPathsAreEscaped(t *testing.T) {
	var rawPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPaths = append(rawPaths, r.URL.EscapedPath())
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := api.NewClient(srv.URL, http.Header{})
	if err := c.UnloadModel(context.Background(), "../../admin"); err != nil {
		t.Fatalf("unload: %v", err)
	}
	if err := c.CancelInflightRequest(context.Background(), "12/34"); err != nil {
		t.Fatalf("cancel: %v", err)
	}

	want := []string{
		"/api/models/unload/..%2F..%2Fadmin",
		"/api/inflight/12%2F34/cancel",
	}
	if len(rawPaths) != 2 || rawPaths[0] != want[0] || rawPaths[1] != want[1] {
		t.Errorf("raw paths = %v, want %v", rawPaths, want)
	}
}

// TestMutationPathsRoundTrip checks the common case: ordinary model names and
// ids (no special characters) pass through unchanged, so escaping cannot
// break real requests.
func TestMutationPathsRoundTrip(t *testing.T) {
	var rawPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawPaths = append(rawPaths, r.URL.EscapedPath())
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := api.NewClient(srv.URL, http.Header{})
	if err := c.UnloadModel(context.Background(), "GLM-4.7-Flash_Q5_K_S"); err != nil {
		t.Fatal(err)
	}
	if err := c.CancelInflightRequest(context.Background(), "42"); err != nil {
		t.Fatal(err)
	}
	want := []string{"/api/models/unload/GLM-4.7-Flash_Q5_K_S", "/api/inflight/42/cancel"}
	if len(rawPaths) != 2 || rawPaths[0] != want[0] || rawPaths[1] != want[1] {
		t.Errorf("raw paths = %v, want %v", rawPaths, want)
	}
}
