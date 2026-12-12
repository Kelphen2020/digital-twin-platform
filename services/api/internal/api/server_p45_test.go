package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"digital-twin-platform/api/internal/api"
	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/metrics"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/rules"
	"digital-twin-platform/api/internal/store"
)

// newP45Server builds an API whose overview cache TTL is configurable.
func newP45Server(t *testing.T, ttl time.Duration) (*httptest.Server, *metrics.Metrics) {
	t.Helper()
	memory := store.NewMemory(2000)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	authService := auth.NewWithRepo("on", "test-secret", memory)
	if err := authService.EnsureSeed(context.Background()); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	meters := metrics.New()
	server := api.New(memory, rules.New(5*time.Second), realtime.NewHub(), meters, "test", authService, "")
	server.SetOverviewCacheTTL(ttl)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	return ts, meters
}

// overviewResult fetches /overview and returns the generation timestamp plus the
// cache metrics so the caller can assert hit/miss behaviour.
func overviewResult(t *testing.T, ts *httptest.Server, token, query string) (string, *metricsSnapshot) {
	t.Helper()
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/tenants/default/overview"+query, token, nil)
	if status != http.StatusOK {
		t.Fatalf("overview %q: %d %s", query, status, body)
	}
	var payload struct {
		GeneratedAt string `json:"generated_at"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return payload.GeneratedAt, nil
}

type metricsSnapshot struct{ hits, calls int64 }

func TestOverviewCacheServesRepeatedRequests(t *testing.T) {
	ts, meters := newP45Server(t, 2*time.Second)
	admin := login(t, ts, "admin", "Admin@123456")
	ingestEvent(t, ts, "CAM-001", "intrusion")

	first, _ := overviewResult(t, ts, admin, "?window=24h")
	second, _ := overviewResult(t, ts, admin, "?window=24h")
	if first == "" || first != second {
		t.Fatalf("second request should be served from cache: %q vs %q", first, second)
	}
	hits, calls := meters.OverviewCacheStats()
	if hits < 1 || calls < 2 {
		t.Fatalf("cache metrics: hits=%d calls=%d", hits, calls)
	}

	// A different window is a different cache entry, so it recomputes.
	other, _ := overviewResult(t, ts, admin, "?window=1h")
	if other == "" {
		t.Fatal("1h window should return a payload")
	}

	// refresh=1 bypasses the cache and produces a fresh timestamp.
	time.Sleep(1100 * time.Millisecond) // ensure the clock advanced visibly
	refreshed, _ := overviewResult(t, ts, admin, "?window=24h&refresh=1")
	if refreshed == first {
		t.Fatalf("refresh=1 must bypass the cache, got identical generated_at %q", refreshed)
	}
}

func TestOverviewCacheExpiresAfterTTL(t *testing.T) {
	ts, _ := newP45Server(t, 300*time.Millisecond)
	admin := login(t, ts, "admin", "Admin@123456")

	first, _ := overviewResult(t, ts, admin, "?window=24h")
	time.Sleep(450 * time.Millisecond)
	afterExpiry, _ := overviewResult(t, ts, admin, "?window=24h")
	if first == afterExpiry {
		t.Fatalf("cache should have expired: %q", first)
	}
}

func TestOverviewCacheDisabled(t *testing.T) {
	ts, meters := newP45Server(t, 0)
	admin := login(t, ts, "admin", "Admin@123456")

	first, _ := overviewResult(t, ts, admin, "?window=24h")
	time.Sleep(1100 * time.Millisecond)
	second, _ := overviewResult(t, ts, admin, "?window=24h")
	if first == second {
		t.Fatalf("disabled cache must not dedupe requests: %q", first)
	}
	if hits, _ := meters.OverviewCacheStats(); hits != 0 {
		t.Fatalf("disabled cache should not record hits, got %d", hits)
	}
}
