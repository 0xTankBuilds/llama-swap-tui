package api_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"llama-swap-tui/api"
)

func newCaptureTestServer(t *testing.T) (*httptest.Server, *api.Client) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/api/captures/26112716-a7Kq", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":1,"req_path":"/v1/chat/completions",` +
			`"req_headers":{"Content-Type":"application/json"},` +
			`"req_body":"eyJtZXNzYWdlcyI6W3sicm9sZSI6InVzZXIiLCJjb250ZW50IjoiaGkifV19",` +
			`"resp_headers":{"Content-Type":"application/json"},` +
			`"resp_body":"e30="}`))
	})
	mux.HandleFunc("/api/captures/", func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "capture not found", http.StatusNotFound)
	})
	mux.HandleFunc("/api/metrics/activity", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"id":1,"timestamp":"2026-11-27T16:00:00Z","model":"smoke-gemma",` +
			`"req_path":"/v1/chat/completions","resp_status_code":200,"has_capture":true,` +
			`"capture_id":"26112716-a7Kq"}],"page":1,"limit":10,"total":1,"total_pages":1}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, api.NewClient(srv.URL, http.Header{})
}

func TestGetCaptureSuccess(t *testing.T) {
	_, client := newCaptureTestServer(t)
	cap, err := client.GetCapture(context.Background(), "26112716-a7Kq")
	if err != nil {
		t.Fatalf("GetCapture: %v", err)
	}
	if cap.ReqPath != "/v1/chat/completions" {
		t.Errorf("ReqPath = %q, want %q", cap.ReqPath, "/v1/chat/completions")
	}
	if cap.ReqBody == "" || cap.RespBody == "" {
		t.Errorf("bodies empty: req %q resp %q", cap.ReqBody, cap.RespBody)
	}
}

func TestGetCaptureNotFoundIsHTTPError(t *testing.T) {
	_, client := newCaptureTestServer(t)
	_, err := client.GetCapture(context.Background(), "26112716-zzzz")
	if err == nil {
		t.Fatal("GetCapture: want error, got nil")
	}
	var httpErr *api.HTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("error = %T (%v), want *api.HTTPError", err, err)
	}
	if httpErr.StatusCode != http.StatusNotFound {
		t.Errorf("StatusCode = %d, want %d", httpErr.StatusCode, http.StatusNotFound)
	}
	if httpErr.Path != "/api/captures/26112716-zzzz" {
		t.Errorf("Path = %q, want %q", httpErr.Path, "/api/captures/26112716-zzzz")
	}
}

func TestGetActivityDecodesCaptureID(t *testing.T) {
	_, client := newCaptureTestServer(t)
	page, err := client.GetActivity(context.Background(), api.ActivityQueryParams{Limit: 10, Order: "desc"})
	if err != nil {
		t.Fatalf("GetActivity: %v", err)
	}
	if len(page.Data) != 1 {
		t.Fatalf("len(Data) = %d, want 1", len(page.Data))
	}
	entry := page.Data[0]
	if !entry.HasCapture {
		t.Error("HasCapture = false, want true")
	}
	if entry.CaptureID != "26112716-a7Kq" {
		t.Errorf("CaptureID = %q, want %q", entry.CaptureID, "26112716-a7Kq")
	}
}

// TestSSEClientReconnectsAfterTransportError proves the read-loop fix: a
// mid-stream connection reset is a persistent, non-EOF read error. The old
// code retried Read on the dead body forever — no reconnect, no signal, a
// hot-spinning goroutine. The client must now close the body and dial again.
func TestSSEClientReconnectsAfterTransportError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()

	var conns atomic.Int32
	accepted := make(chan struct{}, 4)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			n := conns.Add(1)
			accepted <- struct{}{}
			go func(conn net.Conn, n int32) {
				defer func() { _ = conn.Close() }()
				if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n"); err != nil {
					return
				}
				if _, err := io.WriteString(conn, "data: {\"type\":\"uiConfig\",\"data\":\"{}\"}\n\n"); err != nil {
					return
				}
				if n == 1 {
					// Let the client receive the event, then reset the
					// connection (unread-then-RST) instead of a clean EOF.
					time.Sleep(200 * time.Millisecond)
					if tc, ok := conn.(*net.TCPConn); ok {
						_ = tc.SetLinger(0)
					}
					return // deferred Close sends RST with linger 0
				}
				// Second connection: hold it open (healthy stream).
				time.Sleep(2 * time.Second)
			}(conn, n)
		}
	}()

	cli := api.NewSSEClient("http://"+ln.Addr().String()+"/api/events", nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cli.Start(ctx)
	defer cli.Close()

	// First connection is expected always; the bug is the missing second.
	select {
	case <-accepted:
	case <-time.After(3 * time.Second):
		t.Fatal("client never connected")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if conns.Load() >= 2 {
			return // reconnected after the reset: fixed
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no reconnect after mid-stream connection reset (read loop spun on the dead body)")
}
