package gb28181

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func fakeGateway(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/index/api/getMediaList" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("secret") != "s3cret" {
			http.Error(w, "bad secret", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server
}

func TestListStreams(t *testing.T) {
	body := `{"code":0,"data":[
		{"app":"rtp","stream":"34020000001320000001_34020000001320000001","schema":"rtsp","url":"/rtsp/rtp/34020000001320000001_34020000001320000001","readerCount":2},
		{"app":"rtp","stream":"34020000001320000001_34020000001320000001","schema":"hls","url":"/hls/rtp/x.m3u8","readerCount":2},
		{"app":"rtp","stream":"34020000001320000001_34020000001320000002","schema":"flv","readerCount":0},
		{"app":"live","stream":"camera-a","schema":"hls","readerCount":1},
		{"app":"","stream":"missing-app","schema":"rtsp"},
		{"app":"live","stream":"","schema":"rtsp"}
	]}`
	server := fakeGateway(t, http.StatusOK, body)
	adapter := New(Config{MediaAPI: server.URL + "/", Secret: "s3cret", RTSPBase: "rtsp://127.0.0.1:554/", Timeout: time.Second})

	streams, err := adapter.ListStreams(context.Background())
	if err != nil {
		t.Fatalf("list streams: %v", err)
	}
	if len(streams) != 3 {
		t.Fatalf("expected 3 deduplicated streams, got %d: %+v", len(streams), streams)
	}
	// Sorted by app then stream: live/camera-a, rtp/...01, rtp/...02
	if streams[0].App != "live" || streams[0].Stream != "camera-a" {
		t.Fatalf("sort order wrong: %+v", streams)
	}
	first := streams[1]
	if first.RTSPURL != "rtsp://127.0.0.1:554/rtp/34020000001320000001_34020000001320000001" {
		t.Fatalf("rtsp url wrong: %q", first.RTSPURL)
	}
	if first.Schema != "rtsp" {
		t.Fatalf("rtsp schema should win: %+v", first)
	}
	if first.DeviceID != "34020000001320000001" || first.ChannelID != "34020000001320000001" {
		t.Fatalf("ids not parsed: %+v", first)
	}
	if streams[2].RTSPURL == "" || streams[2].DeviceID != "34020000001320000001" {
		t.Fatalf("flv-only stream should still get an rtsp url: %+v", streams[2])
	}

	// StreamFor finds an existing stream and rejects unknown ones.
	found, err := adapter.StreamFor(context.Background(), "live", "camera-a")
	if err != nil || found.Stream != "camera-a" {
		t.Fatalf("StreamFor: %+v err=%v", found, err)
	}
	if _, err := adapter.StreamFor(context.Background(), "live", "nope"); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}
}

func TestListStreamsErrors(t *testing.T) {
	// Not configured.
	adapter := New(Config{})
	if adapter.Available() {
		t.Fatal("empty config should be unavailable")
	}
	if _, err := adapter.ListStreams(context.Background()); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("expected not-configured error, got %v", err)
	}

	// Wrong secret → 401 → HTTP error.
	server := fakeGateway(t, http.StatusOK, `{"code":0,"data":[]}`)
	bad := New(Config{MediaAPI: server.URL, Secret: "wrong"})
	if _, err := bad.ListStreams(context.Background()); err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("expected HTTP 401, got %v", err)
	}

	// Application error code → message surfaced.
	codeErr := fakeGateway(t, http.StatusOK, `{"code":-100,"msg":"secret error"}`)
	adapter2 := New(Config{MediaAPI: codeErr.URL, Secret: "s3cret"})
	if _, err := adapter2.ListStreams(context.Background()); err == nil || !strings.Contains(err.Error(), "secret error") {
		t.Fatalf("expected gateway error message, got %v", err)
	}

	// Invalid JSON.
	badJSON := fakeGateway(t, http.StatusOK, `not-json`)
	adapter3 := New(Config{MediaAPI: badJSON.URL, Secret: "s3cret"})
	if _, err := adapter3.ListStreams(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid JSON") {
		t.Fatalf("expected invalid JSON error, got %v", err)
	}

	// Unreachable gateway.
	adapter4 := New(Config{MediaAPI: "http://127.0.0.1:1", Timeout: 500 * time.Millisecond})
	if _, err := adapter4.ListStreams(context.Background()); err == nil {
		t.Fatal("unreachable gateway should error")
	}
}

func TestStreamWithoutRTSPBase(t *testing.T) {
	server := fakeGateway(t, http.StatusOK, `{"code":0,"data":[{"app":"rtp","stream":"abc","schema":"rtsp"}]}`)
	adapter := New(Config{MediaAPI: server.URL, Secret: "s3cret"})
	streams, err := adapter.ListStreams(context.Background())
	if err != nil || len(streams) != 1 || streams[0].RTSPURL != "" {
		t.Fatalf("streams without base: %+v err=%v", streams, err)
	}
	if _, err := adapter.StreamFor(context.Background(), "rtp", "abc"); err == nil || !strings.Contains(err.Error(), "RTSP_BASE") {
		t.Fatalf("expected rtsp base error, got %v", err)
	}
}

func TestParseIDs(t *testing.T) {
	cases := []struct {
		in              string
		device, channel string
	}{
		{"34020000001320000001_34020000001320000001", "34020000001320000001", "34020000001320000001"},
		{"34020000001320000001_34020000001320000002_extra", "34020000001320000001", "34020000001320000002"},
		{"34020000001320000001", "34020000001320000001", "34020000001320000001"},
		{"camera-a", "", ""},
		{"", "", ""},
	}
	for _, c := range cases {
		device, channel := parseIDs(c.in)
		if device != c.device || channel != c.channel {
			t.Fatalf("parseIDs(%q) = %q,%q want %q,%q", c.in, device, channel, c.device, c.channel)
		}
	}
}

func TestFreshAdapterReadsConfig(t *testing.T) {
	adapter := New(Config{MediaAPI: "http://gw:8080/", RTSPBase: "rtsp://gw:554/"})
	if adapter.MediaAPI() != "http://gw:8080" {
		t.Fatalf("trailing slash not trimmed: %q", adapter.MediaAPI())
	}
	if !adapter.Available() {
		t.Fatal("adapter should be available")
	}
}
