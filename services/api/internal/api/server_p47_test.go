package api_test

import (
	"context"
	"encoding/json"
	"io"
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

// newP47Server builds an export-enabled API with one-shot download tokens on.
func newP47Server(t *testing.T, tokenTTL time.Duration) *httptest.Server {
	t.Helper()
	memory := store.NewMemory(2000)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	authService := auth.NewWithRepo("on", "test-secret", memory)
	if err := authService.EnsureSeed(context.Background()); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	server := api.New(memory, rules.New(5*time.Second), realtime.NewHub(), metrics.New(), "test", authService, "")
	server.SetExportStore(t.TempDir(), 2, 0, 0)
	server.SetDownloadTokenTTL(tokenTTL)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(server.WaitForExports)
	return ts
}

// TestOneShotDownloadToken covers the P47 flow: authenticated request gets a
// single-use link, the link works exactly once, and a forged token fails.
func TestOneShotDownloadToken(t *testing.T) {
	ts := newP47Server(t, 5*time.Minute)
	admin := login(t, ts, "admin", "Admin@123456")

	status, body := authorized(t, http.MethodPost, ts.URL+"/api/tenants/default/exports", admin, map[string]any{})
	if status != http.StatusAccepted {
		t.Fatalf("create job: %d %s", status, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &created)
	waitForJobDone(t, ts, admin, created.ID)

	// Authenticated request must hand back a one-shot Location.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/tenants/default/exports/"+created.ID+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("download request: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("expected 302, got %d", resp.StatusCode)
	}
	location := resp.Header.Get("Location")
	if location == "" {
		t.Fatal("missing Location header")
	}

	// First use of the one-shot link succeeds.
	first, err := client.Get(ts.URL + location)
	if err != nil {
		t.Fatalf("follow token link: %v", err)
	}
	content, _ := io.ReadAll(first.Body)
	_ = first.Body.Close()
	if first.StatusCode != http.StatusOK {
		t.Fatalf("token link should work once, got %d: %s", first.StatusCode, content)
	}

	// Second use must be rejected (token burnt).
	second, err := client.Get(ts.URL + location)
	if err != nil {
		t.Fatalf("second token use: %v", err)
	}
	secondBody, _ := io.ReadAll(second.Body)
	_ = second.Body.Close()
	if second.StatusCode != http.StatusForbidden {
		t.Fatalf("second use should be 403, got %d: %s", second.StatusCode, secondBody)
	}

	// A forged token is rejected.
	forged, err := client.Get(ts.URL + "/api/tenants/default/exports/" + created.ID + "/download/not-a-real-token")
	if err != nil {
		t.Fatalf("forged token: %v", err)
	}
	_ = forged.Body.Close()
	if forged.StatusCode != http.StatusForbidden {
		t.Fatalf("forged token should be 403, got %d", forged.StatusCode)
	}

	// The authenticated endpoint still works for a fresh link.
	again, err := client.Do(req)
	if err != nil {
		t.Fatalf("second authenticated request: %v", err)
	}
	_ = again.Body.Close()
	if again.StatusCode != http.StatusFound {
		t.Fatalf("authenticated endpoint should still issue links, got %d", again.StatusCode)
	}
}

// TestOneShotDownloadRejectsWrongTenant ensures a token only works for its tenant.
func TestOneShotDownloadRejectsWrongTenant(t *testing.T) {
	ts := newP47Server(t, 5*time.Minute)
	admin := login(t, ts, "admin", "Admin@123456")

	status, body := authorized(t, http.MethodPost, ts.URL+"/api/tenants/default/exports", admin, map[string]any{})
	if status != http.StatusAccepted {
		t.Fatalf("create job: %d %s", status, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &created)
	waitForJobDone(t, ts, admin, created.ID)

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/tenants/default/exports/"+created.ID+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("download: %v", err)
	}
	_ = resp.Body.Close()
	location := resp.Header.Get("Location")
	// Swap the tenant segment in the path.
	tampered := "/api/tenants/tnt_other/exports/" + created.ID + "/download/" + location[len("/api/tenants/default/exports/"+created.ID+"/download/"):]
	bad, err := client.Get(ts.URL + tampered)
	if err != nil {
		t.Fatalf("wrong tenant: %v", err)
	}
	_ = bad.Body.Close()
	if bad.StatusCode != http.StatusForbidden {
		t.Fatalf("token must not work for another tenant, got %d", bad.StatusCode)
	}
}

// waitForJobDone polls until the export job finishes.
func waitForJobDone(t *testing.T, ts *httptest.Server, token, jobID string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		status, body := authorized(t, http.MethodGet, ts.URL+"/api/tenants/default/exports/"+jobID, token, nil)
		if status == http.StatusOK && json.Valid(body) {
			var payload struct {
				Status string `json:"status"`
			}
			_ = json.Unmarshal(body, &payload)
			if payload.Status == "done" || payload.Status == "failed" {
				if payload.Status != "done" {
					t.Fatalf("export job failed: %s", body)
				}
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("export job did not finish")
}

// P48: each one-shot download leaves an audit trail attributing the issuer.
func TestOneShotDownloadAudits(t *testing.T) {
	ts := newP47Server(t, 5*time.Minute)
	admin := login(t, ts, "admin", "Admin@123456")

	status, body := authorized(t, http.MethodPost, ts.URL+"/api/tenants/default/exports", admin, map[string]any{})
	if status != http.StatusAccepted {
		t.Fatalf("create job: %d %s", status, body)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(body, &created)
	waitForJobDone(t, ts, admin, created.ID)

	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/tenants/default/exports/"+created.ID+"/download", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("issue link: %v", err)
	}
	_ = resp.Body.Close()
	location := resp.Header.Get("Location")

	// Successful download.
	okResp, err := client.Get(ts.URL + location)
	if err != nil {
		t.Fatalf("use link: %v", err)
	}
	_ = okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK {
		t.Fatalf("download failed: %d", okResp.StatusCode)
	}
	// Replay attempt → recorded as a failed download.
	replay, err := client.Get(ts.URL + location)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	_ = replay.Body.Close()

	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=tenant.export.download&limit=20", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("audit: %d %s", status, body)
	}
	var payload struct {
		Items []struct {
			Action   string         `json:"action"`
			Actor    string         `json:"actor"`
			Resource string         `json:"resource"`
			Detail   map[string]any `json:"detail"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("decode audit: %v", err)
	}
	var successes, failures int
	for _, entry := range payload.Items {
		if entry.Resource != created.ID {
			continue
		}
		if entry.Actor != "admin" {
			t.Fatalf("audit actor should be the issuer, got %q", entry.Actor)
		}
		if okValue, _ := entry.Detail["ok"].(bool); okValue {
			successes++
		} else {
			failures++
		}
	}
	if successes != 1 {
		t.Fatalf("expected 1 successful download entry, got %d (all=%+v)", successes, payload.Items)
	}
	if failures < 1 {
		t.Fatalf("expected at least 1 failed (replay) audit entry, got %d", failures)
	}
}
