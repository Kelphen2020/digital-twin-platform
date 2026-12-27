package api_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"digital-twin-platform/api/internal/api"
	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/metrics"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/rules"
	"digital-twin-platform/api/internal/store"
)

func newP63Server(t *testing.T) (*httptest.Server, *store.Memory, *api.Server) {
	t.Helper()
	memory := store.NewMemory(5000)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	authService := auth.NewWithRepo("on", "test-secret", memory)
	if err := authService.EnsureSeed(context.Background()); err != nil {
		t.Fatalf("seed users: %v", err)
	}
	server := api.New(memory, rules.New(5*time.Second), realtime.NewHub(), metrics.New(), "test", authService, "")
	server.SetExportStore(t.TempDir(), 2, 0, 0)
	ts := httptest.NewServer(server.Handler())
	t.Cleanup(func() {
		ts.Close()
		server.WaitForExports()
	})
	return ts, memory, server
}

// ---- webhook sink that records headers + raw body --------------------------

type p63Request struct {
	Path   string
	Header http.Header
	Body   []byte
	Parsed map[string]any
}

type p63Sink struct {
	mu            sync.Mutex
	requests      []p63Request
	hits          int
	failRemaining int
	server        *httptest.Server
}

func newP63Sink(t *testing.T, failFirst int) *p63Sink {
	t.Helper()
	sink := &p63Sink{failRemaining: failFirst}
	sink.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		sink.mu.Lock()
		sink.hits++
		fail := sink.failRemaining > 0
		if fail {
			sink.failRemaining--
		}
		if !fail {
			var parsed map[string]any
			_ = json.Unmarshal(body, &parsed)
			sink.requests = append(sink.requests, p63Request{Path: r.URL.Path, Header: r.Header.Clone(), Body: body, Parsed: parsed})
		}
		sink.mu.Unlock()
		if fail {
			http.Error(w, "sink-temporary-failure", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(sink.server.Close)
	return sink
}

func (s *p63Sink) snapshot() ([]p63Request, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]p63Request, len(s.requests))
	copy(out, s.requests)
	return out, s.hits
}

// ---- OAuth helpers ---------------------------------------------------------

type p63Client struct {
	ID           string
	ClientID     string
	ClientSecret string
	Scopes       []string
}

func p63CreateClient(t *testing.T, ts *httptest.Server, token, name string, scopes []string) p63Client {
	t.Helper()
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/oauth/clients", token, map[string]any{"name": name, "scopes": scopes})
	if status != http.StatusCreated {
		t.Fatalf("create oauth client: %d %s", status, body)
	}
	var resp struct {
		Item struct {
			ID       string `json:"id"`
			ClientID string `json:"client_id"`
		} `json:"item"`
		ClientSecret string `json:"client_secret"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode create client: %v", err)
	}
	if resp.ClientSecret == "" || resp.Item.ClientID == "" || resp.Item.ID == "" {
		t.Fatalf("create client response incomplete: %s", body)
	}
	return p63Client{ID: resp.Item.ID, ClientID: resp.Item.ClientID, ClientSecret: resp.ClientSecret, Scopes: scopes}
}

func p63TokenRequest(t *testing.T, ts *httptest.Server, form url.Values, basic bool, cid, secret string) (int, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, ts.URL+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("token request: %v", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basic {
		req.SetBasicAuth(cid, secret)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("token POST: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	return resp.StatusCode, parsed
}

func p63IssueToken(t *testing.T, ts *httptest.Server, client p63Client, scope string) string {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {client.ClientID}, "client_secret": {client.ClientSecret}}
	if scope != "" {
		form.Set("scope", scope)
	}
	status, parsed := p63TokenRequest(t, ts, form, false, "", "")
	if status != http.StatusOK {
		t.Fatalf("token request: %d %+v", status, parsed)
	}
	token, _ := parsed["access_token"].(string)
	if token == "" {
		t.Fatalf("no access_token in %+v", parsed)
	}
	return token
}

func p63Open(t *testing.T, ts *httptest.Server, token, method, path string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		encoded, _ := json.Marshal(body)
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequest(method, ts.URL+path, reader)
	if err != nil {
		t.Fatalf("open request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, data
}

func p63SeedEvents(t *testing.T, memory *store.Memory) {
	t.Helper()
	ctx := store.WithTenant(context.Background(), "default")
	now := time.Now().UTC().Truncate(time.Second)
	mk := func(id, cam, typ, sev string, conf float64, at time.Time, attrs map[string]any) model.Event {
		camera, err := memory.GetCamera(ctx, cam)
		if err != nil {
			t.Fatalf("camera %s: %v", cam, err)
		}
		return model.Event{ID: id, CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
			Type: typ, Severity: sev, Confidence: conf, OccurredAt: at, Status: "new", Attributes: attrs}
	}
	events := []model.Event{
		mk("evt_o_person", "cam_001", "person", "info", 0.9, now.Add(-3*time.Hour), map[string]any{"color": "red"}),
		mk("evt_o_vehicle", "cam_001", "vehicle", "info", 0.8, now.Add(-2*time.Hour), map[string]any{"plate": "京A12345"}),
		mk("evt_o_smoke", "cam_006", "smoke", "critical", 0.95, now.Add(-90*time.Minute), nil),
		mk("evt_o_intrusion", "cam_002", "intrusion", "warn", 0.85, now.Add(-60*time.Minute), nil),
	}
	if err := memory.CreateEvents(ctx, events); err != nil {
		t.Fatalf("seed events: %v", err)
	}
}

// ---- tests -----------------------------------------------------------------

func TestOAuthClientCredentialsAndOpenAPI(t *testing.T) {
	ts, memory, server := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	p63SeedEvents(t, memory)

	// Client management is admin-only.
	if status, _ := authorized(t, http.MethodGet, ts.URL+"/api/oauth/clients", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer client list should be 403, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/oauth/clients", viewer, map[string]any{"name": "x"}); status != http.StatusForbidden {
		t.Fatalf("viewer client create should be 403, got %d", status)
	}
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/oauth/clients", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"token_endpoint":"/oauth/token"`) || !strings.Contains(string(body), `"events:read"`) {
		t.Fatalf("client list metadata: %d %s", status, body)
	}

	// Create a client: secret shown once; list only has a hint.
	client := p63CreateClient(t, ts, admin, "EAM 集成客户端", []string{"events:read", "cameras:read", "stats:read", "ingest:write"})
	if !strings.HasPrefix(client.ClientID, "dtp_cli_") || !strings.HasPrefix(client.ClientSecret, "dtp_cs_") {
		t.Fatalf("client id/secret format wrong: %+v", client)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/oauth/clients", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), client.ClientID) || strings.Contains(string(body), client.ClientSecret) ||
		strings.Contains(string(body), "secret_hash") {
		t.Fatalf("client list leaked secret or missing client: %d %.500s", status, body)
	}
	if !strings.Contains(string(body), `"secret_prefix":"dtp_cs_`) {
		t.Fatalf("client list should expose secret_prefix: %s", body)
	}

	// Token endpoint errors.
	if status, parsed := p63TokenRequest(t, ts, url.Values{"grant_type": {"client_credentials"}, "client_id": {client.ClientID}, "client_secret": {"wrong"}}, false, "", ""); status != http.StatusUnauthorized || parsed["error"] != "invalid_client" {
		t.Fatalf("bad secret should be 401 invalid_client: %d %+v", status, parsed)
	}
	if status, parsed := p63TokenRequest(t, ts, url.Values{"grant_type": {"password"}, "client_id": {client.ClientID}, "client_secret": {client.ClientSecret}}, false, "", ""); status != http.StatusBadRequest || parsed["error"] != "unsupported_grant_type" {
		t.Fatalf("bad grant should be 400 unsupported_grant_type: %d %+v", status, parsed)
	}
	if status, parsed := p63TokenRequest(t, ts, url.Values{"grant_type": {"client_credentials"}}, false, "", ""); status != http.StatusUnauthorized || parsed["error"] != "invalid_client" {
		t.Fatalf("missing credentials should be 401: %d %+v", status, parsed)
	}

	// Valid token via form post.
	form := url.Values{"grant_type": {"client_credentials"}, "client_id": {client.ClientID}, "client_secret": {client.ClientSecret}}
	status, parsed := p63TokenRequest(t, ts, form, false, "", "")
	if status != http.StatusOK || parsed["token_type"] != "Bearer" || parsed["expires_in"].(float64) != 3600 {
		t.Fatalf("token response wrong: %d %+v", status, parsed)
	}
	token, _ := parsed["access_token"].(string)
	if !strings.HasPrefix(token, "dtp_oa_") || !strings.Contains(parsed["scope"].(string), "events:read") {
		t.Fatalf("token/scope wrong: %+v", parsed)
	}
	// Basic-auth variant also works.
	basicForm := url.Values{"grant_type": {"client_credentials"}}
	if status, parsed := p63TokenRequest(t, ts, basicForm, true, client.ClientID, client.ClientSecret); status != http.StatusOK || parsed["access_token"] == "" {
		t.Fatalf("basic auth token: %d %+v", status, parsed)
	}

	// Open API: no token / JWT token → 401; valid token → discovery.
	if status, _ := p63Open(t, ts, "", http.MethodGet, "/api/open/v1", nil); status != http.StatusUnauthorized {
		t.Fatalf("open API without token should be 401, got %d", status)
	}
	if status, _ := p63Open(t, ts, admin, http.MethodGet, "/api/open/v1", nil); status != http.StatusUnauthorized {
		t.Fatalf("JWT must not be accepted on the open API, got %d", status)
	}
	status, body = p63Open(t, ts, token, http.MethodGet, "/api/open/v1", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"service":"digital-twin-open-api"`) || !strings.Contains(string(body), "/api/open/v1/detections") {
		t.Fatalf("open API info: %d %s", status, body)
	}

	// Events list + filters.
	status, body = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/events?limit=2", nil)
	if status != http.StatusOK {
		t.Fatalf("open events: %d %s", status, body)
	}
	var list struct {
		Items []model.Event `json:"items"`
		Total int           `json:"total"`
		Limit int           `json:"limit"`
	}
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode open events: %v", err)
	}
	if list.Total != 4 || len(list.Items) != 2 || list.Limit != 2 {
		t.Fatalf("open events pagination wrong: total=%d len=%d", list.Total, len(list.Items))
	}
	status, body = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/events?type=person", nil)
	_ = json.Unmarshal(body, &list)
	if status != http.StatusOK || list.Total != 1 || list.Items[0].ID != "evt_o_person" {
		t.Fatalf("open events type filter: %d %s", status, body)
	}
	status, body = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/events?attr.color=red", nil)
	_ = json.Unmarshal(body, &list)
	if status != http.StatusOK || list.Total != 1 {
		t.Fatalf("open events attr filter: %d %s", status, body)
	}
	if status, _ = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/events?limit=0", nil); status != http.StatusBadRequest {
		t.Fatalf("open events limit=0 should be 400, got %d", status)
	}
	if status, _ = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/events?type=ufo", nil); status != http.StatusBadRequest {
		t.Fatalf("open events bad type should be 400, got %d", status)
	}
	// Single event + 404.
	status, body = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/events/evt_o_smoke", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"id":"evt_o_smoke"`) {
		t.Fatalf("open event detail: %d %s", status, body)
	}
	if status, _ = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/events/evt_missing", nil); status != http.StatusNotFound {
		t.Fatalf("open event missing should be 404, got %d", status)
	}

	// Cameras: sanitised (no source_url / credentials).
	status, body = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/cameras", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"code":"CAM-001"`) || strings.Contains(string(body), `"source_url"`) {
		t.Fatalf("open cameras wrong: %d %.400s", status, body)
	}

	// Stats summary.
	status, body = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/stats/summary?days=7", nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"summary"`) || !strings.Contains(string(body), `"events":4`) {
		t.Fatalf("open stats: %d %.500s", status, body)
	}
	if status, _ = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/stats/summary?days=0", nil); status != http.StatusBadRequest {
		t.Fatalf("open stats days=0 should be 400, got %d", status)
	}

	// Ingest via OAuth: creates an event with attributes + triggers normal rules.
	status, body = p63Open(t, ts, token, http.MethodPost, "/api/open/v1/detections", map[string]any{
		"camera_code": "CAM-002",
		"detections":  []map[string]any{{"class": "intrusion", "confidence": 0.9, "bbox": []float64{0.4, 0.3, 0.6, 0.8}, "attributes": map[string]any{"zone": "north"}}},
	})
	if status != http.StatusAccepted || !strings.Contains(string(body), `"accepted":1`) {
		t.Fatalf("open ingest: %d %s", status, body)
	}
	status, body = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/events?type=intrusion", nil)
	if status != http.StatusOK {
		t.Fatalf("open events after ingest: %d %s", status, body)
	}
	_ = json.Unmarshal(body, &list)
	if list.Total != 2 {
		t.Fatalf("open ingest did not create an event: %s", body)
	}

	// Scope enforcement: narrow client can only read events.
	narrow := p63CreateClient(t, ts, admin, "只读事件", []string{"events:read"})
	narrowToken := p63IssueToken(t, ts, narrow, "")
	if status, _ := p63Open(t, ts, narrowToken, http.MethodGet, "/api/open/v1/events", nil); status != http.StatusOK {
		t.Fatalf("narrow token events should be 200, got %d", status)
	}
	if status, body := p63Open(t, ts, narrowToken, http.MethodGet, "/api/open/v1/cameras", nil); status != http.StatusForbidden || !strings.Contains(string(body), "insufficient_scope") {
		t.Fatalf("narrow token cameras should be 403 insufficient_scope, got %d %s", status, body)
	}
	if status, _ := p63Open(t, ts, narrowToken, http.MethodGet, "/api/open/v1/stats/summary", nil); status != http.StatusForbidden {
		t.Fatalf("narrow token stats should be 403, got %d", status)
	}
	if status, _ := p63Open(t, ts, narrowToken, http.MethodPost, "/api/open/v1/detections", map[string]any{"camera_code": "CAM-001", "detections": []any{}}); status != http.StatusForbidden {
		t.Fatalf("narrow token ingest should be 403, got %d", status)
	}
	// Asking for a scope the client does not hold → invalid_scope.
	if status, parsed := p63TokenRequest(t, ts, url.Values{"grant_type": {"client_credentials"}, "client_id": {narrow.ClientID}, "client_secret": {narrow.ClientSecret}, "scope": {"cameras:read"}}, false, "", ""); status != http.StatusBadRequest || parsed["error"] != "invalid_scope" {
		t.Fatalf("scope escalation should be 400 invalid_scope: %d %+v", status, parsed)
	}
	// Requesting a subset narrows the token.
	subset := p63IssueToken(t, ts, narrow, "events:read")
	if status, _ := p63Open(t, ts, subset, http.MethodGet, "/api/open/v1/events", nil); status != http.StatusOK {
		t.Fatalf("subset token events should be 200, got %d", status)
	}

	// Expired token is rejected (short TTL).
	server.SetOAuthTokenTTL(40 * time.Millisecond)
	shortToken := p63IssueToken(t, ts, narrow, "")
	time.Sleep(90 * time.Millisecond)
	if status, body := p63Open(t, ts, shortToken, http.MethodGet, "/api/open/v1/events", nil); status != http.StatusUnauthorized || !strings.Contains(string(body), "invalid_token") {
		t.Fatalf("expired token should be 401 invalid_token, got %d %s", status, body)
	}
	server.SetOAuthTokenTTL(time.Hour)

	// Revoke all tokens.
	freshToken := p63IssueToken(t, ts, narrow, "")
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/oauth/clients/"+narrow.ID+"/revoke-tokens", admin, map[string]any{})
	if status != http.StatusOK || !strings.Contains(string(body), `"revoked":`) {
		t.Fatalf("revoke tokens: %d %s", status, body)
	}
	if status, _ := p63Open(t, ts, freshToken, http.MethodGet, "/api/open/v1/events", nil); status != http.StatusUnauthorized {
		t.Fatalf("revoked token should be 401, got %d", status)
	}

	// Rotate secret: old secret & old tokens stop working, new secret works.
	validToken := p63IssueToken(t, ts, client, "")
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/oauth/clients/"+client.ID+"/rotate-secret", admin, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("rotate secret: %d %s", status, body)
	}
	var rotated struct {
		ClientSecret string `json:"client_secret"`
	}
	_ = json.Unmarshal(body, &rotated)
	if rotated.ClientSecret == "" || rotated.ClientSecret == client.ClientSecret {
		t.Fatalf("rotated secret should differ: %s", body)
	}
	if status, parsed := p63TokenRequest(t, ts, url.Values{"grant_type": {"client_credentials"}, "client_id": {client.ClientID}, "client_secret": {client.ClientSecret}}, false, "", ""); status != http.StatusUnauthorized {
		t.Fatalf("old secret should fail after rotate, got %d %+v", status, parsed)
	}
	if status, _ := p63Open(t, ts, validToken, http.MethodGet, "/api/open/v1/events", nil); status != http.StatusUnauthorized {
		t.Fatalf("old token should be revoked after rotate, got %d", status)
	}
	client.ClientSecret = rotated.ClientSecret
	newToken := p63IssueToken(t, ts, client, "")
	if status, _ := p63Open(t, ts, newToken, http.MethodGet, "/api/open/v1/events", nil); status != http.StatusOK {
		t.Fatalf("new secret token should work, got %d", status)
	}

	// Disable client → token issuance & existing token rejected.
	status, body = authorized(t, http.MethodPatch, ts.URL+"/api/oauth/clients/"+client.ID, admin, map[string]any{"enabled": false, "name": "EAM 集成（停用）"})
	if status != http.StatusOK || !strings.Contains(string(body), `"enabled":false`) || !strings.Contains(string(body), "停用") {
		t.Fatalf("patch client: %d %s", status, body)
	}
	if status, parsed := p63TokenRequest(t, ts, url.Values{"grant_type": {"client_credentials"}, "client_id": {client.ClientID}, "client_secret": {client.ClientSecret}}, false, "", ""); status != http.StatusUnauthorized {
		t.Fatalf("disabled client token should be 401, got %d %+v", status, parsed)
	}
	if status, _ := p63Open(t, ts, newToken, http.MethodGet, "/api/open/v1/events", nil); status != http.StatusUnauthorized {
		t.Fatalf("token of disabled client should be 401, got %d", status)
	}
	// Re-enable, then delete.
	if status, _ = authorized(t, http.MethodPatch, ts.URL+"/api/oauth/clients/"+client.ID, admin, map[string]any{"enabled": true}); status != http.StatusOK {
		t.Fatalf("re-enable client: %d", status)
	}
	if status, _ = authorized(t, http.MethodDelete, ts.URL+"/api/oauth/clients/"+client.ID, admin, nil); status != http.StatusOK {
		t.Fatalf("delete client: %d", status)
	}
	if status, _ = authorized(t, http.MethodDelete, ts.URL+"/api/oauth/clients/"+client.ID, admin, nil); status != http.StatusNotFound {
		t.Fatalf("second delete should be 404, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPatch, ts.URL+"/api/oauth/clients/oauth_cli_missing", admin, map[string]any{"name": "x"}); status != http.StatusNotFound {
		t.Fatalf("patch missing client should be 404, got %d", status)
	}
	// Audit trail.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=oauth.client.create&limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), client.ClientID) {
		t.Fatalf("oauth.client.create audit missing: %d %.400s", status, body)
	}
}

func TestIntegrationAdaptersDelivery(t *testing.T) {
	ts, memory, _ := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	now := time.Now().UTC().Truncate(time.Second)
	ctx := store.WithTenant(context.Background(), "default")
	if err := memory.CreateEvents(ctx, []model.Event{
		{ID: "evt_i_smoke", CameraID: "cam_006", CameraCode: "CAM-006", CameraName: "主干道", Type: "smoke", Severity: "critical", Confidence: 0.95, OccurredAt: now.Add(-time.Hour), Status: "new"},
		{ID: "evt_i_vehicle", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口", Type: "vehicle", Severity: "info", Confidence: 0.8, OccurredAt: now.Add(-2 * time.Hour), Status: "new"},
	}); err != nil {
		t.Fatalf("seed events: %v", err)
	}
	sink := newP63Sink(t, 0)

	// Permissions + validation.
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters", viewer, map[string]any{"name": "x", "webhook_url": "http://x"}); status != http.StatusForbidden {
		t.Fatalf("viewer adapter create should be 403, got %d", status)
	}
	for i, bad := range []map[string]any{
		{"name": "", "webhook_url": sink.server.URL},
		{"name": "x", "webhook_url": ""},
		{"name": "x", "webhook_url": "ftp://bad"},
		{"name": "x", "kind": "alien", "webhook_url": sink.server.URL},
		{"name": "x", "webhook_url": sink.server.URL, "event_types": []string{"ufo"}},
		{"name": "x", "webhook_url": sink.server.URL, "severities": []string{"panic"}},
		{"name": "x", "webhook_url": sink.server.URL, "max_attempts": 6},
		{"name": "x", "webhook_url": sink.server.URL, "timeout_seconds": 31},
		{"name": "x", "webhook_url": sink.server.URL, "backoff_seconds": -1},
		{"name": "x", "webhook_url": sink.server.URL, "signature_header": "bad header"},
		{"name": "x", "webhook_url": sink.server.URL, "secret": "short"},
	} {
		if status, resp := authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters", admin, bad); status != http.StatusBadRequest {
			t.Fatalf("bad adapter %d should be 400, got %d: %s", i, status, resp)
		}
	}

	// Create fire adapter with HMAC secret generated.
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters", admin, map[string]any{
		"name": "消防联动", "kind": "fire", "description": "烟雾/入侵→消防主机",
		"webhook_url": sink.server.URL + "/fire", "event_types": []string{"smoke", "intrusion"},
		"severities": []string{"critical", "warn"}, "max_attempts": 2, "backoff_seconds": 0, "timeout_seconds": 3,
	})
	if status != http.StatusCreated {
		t.Fatalf("create fire adapter: %d %s", status, body)
	}
	var created struct {
		Item   model.IntegrationAdapter `json:"item"`
		Secret string                   `json:"secret"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode adapter: %v", err)
	}
	adapter := created.Item
	secret := created.Secret
	if adapter.ID == "" || adapter.Kind != "fire" || !strings.HasPrefix(secret, "dtp_is_") || adapter.SecretHint == "" ||
		adapter.MaxAttempts != 2 || adapter.TimeoutSeconds != 3 || adapter.SignatureHeader != "X-DTP-Signature" || !adapter.Enabled {
		t.Fatalf("created adapter wrong: %+v secret=%q", adapter, secret)
	}

	// List (viewer readable) hides the secret.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/integrations/adapters", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), adapter.ID) || strings.Contains(string(body), secret) ||
		!strings.Contains(string(body), `"kinds"`) {
		t.Fatalf("adapter list wrong: %d %.500s", status, body)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/integrations/adapters/"+adapter.ID, viewer, nil); status != http.StatusOK {
		t.Fatalf("get adapter: %d", status)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/integrations/adapters/int_missing", viewer, nil); status != http.StatusNotFound {
		t.Fatalf("missing adapter should be 404, got %d", status)
	}

	// PATCH: rename + disable, then re-enable.
	status, body = authorized(t, http.MethodPatch, ts.URL+"/api/integrations/adapters/"+adapter.ID, admin, map[string]any{"name": "消防联动（主）", "enabled": false})
	if status != http.StatusOK || !strings.Contains(string(body), "消防联动（主）") || !strings.Contains(string(body), `"enabled":false`) {
		t.Fatalf("patch adapter: %d %s", status, body)
	}
	if status, _ = authorized(t, http.MethodPatch, ts.URL+"/api/integrations/adapters/"+adapter.ID, admin, map[string]any{"enabled": true}); status != http.StatusOK {
		t.Fatalf("re-enable adapter: %d", status)
	}
	if status, _ = authorized(t, http.MethodPatch, ts.URL+"/api/integrations/adapters/"+adapter.ID, admin, map[string]any{"kind": "alien"}); status != http.StatusBadRequest {
		t.Fatalf("bad patch kind should be 400, got %d", status)
	}

	// Manual test delivery: signature + payload verified at the sink.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/"+adapter.ID+"/test", admin, map[string]any{"event_id": "evt_i_smoke"})
	if status != http.StatusOK {
		t.Fatalf("adapter test: %d %s", status, body)
	}
	var testResp struct {
		Delivery model.IntegrationDelivery `json:"delivery"`
	}
	_ = json.Unmarshal(body, &testResp)
	delivery := testResp.Delivery
	if delivery.Status != "success" || delivery.Attempts != 1 || delivery.HTTPStatus != 200 || delivery.EventID != "evt_i_smoke" || delivery.AdapterID != adapter.ID || delivery.TriggeredBy != "manual" || delivery.Error != "" {
		t.Fatalf("manual delivery wrong: %+v", delivery)
	}
	requests, hits := sink.snapshot()
	if hits != 1 || len(requests) != 1 || requests[0].Path != "/fire" {
		t.Fatalf("sink unexpected: hits=%d requests=%d", hits, len(requests))
	}
	req := requests[0]
	if req.Parsed["delivery_id"] != delivery.ID || req.Parsed["kind"] != "event" {
		t.Fatalf("payload envelope wrong: %+v", req.Parsed)
	}
	adapterPayload, _ := req.Parsed["adapter"].(map[string]any)
	if adapterPayload["id"] != adapter.ID || adapterPayload["kind"] != "fire" {
		t.Fatalf("payload adapter wrong: %+v", adapterPayload)
	}
	eventPayload, _ := req.Parsed["event"].(map[string]any)
	if eventPayload["id"] != "evt_i_smoke" || eventPayload["type"] != "smoke" {
		t.Fatalf("payload event wrong: %+v", eventPayload)
	}
	// Headers + HMAC signature: sha256=hex(HMAC(secret, timestamp + "." + raw body)).
	timestamp := req.Header.Get("X-DTP-Timestamp")
	if timestamp == "" || req.Header.Get("X-DTP-Event-ID") != "evt_i_smoke" || req.Header.Get("X-DTP-Adapter") != adapter.ID ||
		req.Header.Get("X-DTP-Delivery-ID") != delivery.ID {
		t.Fatalf("delivery headers wrong: %v", req.Header)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "."))
	_, _ = mac.Write(req.Body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if got := req.Header.Get("X-DTP-Signature"); got != expected {
		t.Fatalf("signature mismatch: got %q want %q", got, expected)
	}
	if delivery.RequestSHA256 == "" {
		t.Fatal("delivery should record request sha256")
	}

	// Retry: sink fails twice then succeeds; max_attempts=3 → success on 3rd.
	retrySink := newP63Sink(t, 2)
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters", admin, map[string]any{
		"name": "广播重试", "kind": "broadcast", "webhook_url": retrySink.server.URL + "/retry",
		"max_attempts": 3, "backoff_seconds": 0, "timeout_seconds": 2,
	})
	if status != http.StatusCreated {
		t.Fatalf("create retry adapter: %d %s", status, body)
	}
	var retryCreated struct {
		Item model.IntegrationAdapter `json:"item"`
	}
	_ = json.Unmarshal(body, &retryCreated)
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/"+retryCreated.Item.ID+"/test", admin, map[string]any{"event_id": "evt_i_vehicle"})
	if status != http.StatusOK {
		t.Fatalf("retry test: %d %s", status, body)
	}
	var retryResp struct {
		Delivery model.IntegrationDelivery `json:"delivery"`
	}
	_ = json.Unmarshal(body, &retryResp)
	if retryResp.Delivery.Status != "success" || retryResp.Delivery.Attempts != 3 || retryResp.Delivery.HTTPStatus != 200 {
		t.Fatalf("retry delivery should succeed on attempt 3: %+v", retryResp.Delivery)
	}
	if _, retryHits := retrySink.snapshot(); retryHits != 3 {
		t.Fatalf("retry sink should be hit 3 times, got %d", retryHits)
	}

	// Always failing endpoint: failed delivery with attempts & error recorded.
	var failHits int
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		failHits++
		http.Error(w, "sink-down", http.StatusInternalServerError)
	}))
	defer failing.Close()
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters", admin, map[string]any{
		"name": "永远失败", "kind": "mes", "webhook_url": failing.URL, "max_attempts": 2, "backoff_seconds": 0, "timeout_seconds": 2,
	})
	if status != http.StatusCreated {
		t.Fatalf("create failing adapter: %d %s", status, body)
	}
	var failingCreated struct {
		Item model.IntegrationAdapter `json:"item"`
	}
	_ = json.Unmarshal(body, &failingCreated)
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/"+failingCreated.Item.ID+"/test", admin, map[string]any{"event_id": "evt_i_smoke"})
	if status != http.StatusOK {
		t.Fatalf("failing adapter test: %d %s", status, body)
	}
	var failResp struct {
		Delivery model.IntegrationDelivery `json:"delivery"`
	}
	_ = json.Unmarshal(body, &failResp)
	if failResp.Delivery.Status != "failed" || failResp.Delivery.Attempts != 2 || failResp.Delivery.HTTPStatus != 500 ||
		!strings.Contains(failResp.Delivery.Error, "500") || failResp.Delivery.Error == "" {
		t.Fatalf("failing delivery wrong: %+v", failResp.Delivery)
	}
	if failHits != 2 {
		t.Fatalf("failing sink hits = %d want 2", failHits)
	}

	// Manual test with missing event / missing adapter / no events.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/"+adapter.ID+"/test", admin, map[string]any{"event_id": "evt_missing"}); status != http.StatusNotFound {
		t.Fatalf("test missing event should be 404, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/int_missing/test", admin, map[string]any{}); status != http.StatusNotFound {
		t.Fatalf("test missing adapter should be 404, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/"+adapter.ID+"/test", viewer, map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("viewer adapter test should be 403, got %d", status)
	}

	// Deliveries list + filters.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/integrations/deliveries", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), delivery.ID) {
		t.Fatalf("deliveries list: %d %.400s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/integrations/deliveries?adapter_id="+adapter.ID, viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), delivery.ID) || strings.Contains(string(body), retryResp.Delivery.ID) {
		t.Fatalf("deliveries adapter filter wrong: %d %.400s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/integrations/deliveries?event_id=evt_i_smoke", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), delivery.ID) || !strings.Contains(string(body), failResp.Delivery.ID) {
		t.Fatalf("deliveries event filter wrong: %d %.400s", status, body)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/integrations/deliveries?limit=0", viewer, nil); status != http.StatusBadRequest {
		t.Fatalf("deliveries limit=0 should be 400, got %d", status)
	}

	// Audit entries.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=integration.test&limit=20", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), adapter.ID) {
		t.Fatalf("integration.test audit missing: %d %.400s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=integration.deliver&limit=20", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), delivery.ID) {
		t.Fatalf("integration.deliver audit missing: %d %.400s", status, body)
	}

	// Rotate secret: new signature uses the new secret; old secret no longer verifies.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/"+adapter.ID+"/rotate-secret", admin, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("rotate integration secret: %d %s", status, body)
	}
	var rotated struct {
		Secret string `json:"secret"`
	}
	_ = json.Unmarshal(body, &rotated)
	if rotated.Secret == "" || rotated.Secret == secret {
		t.Fatalf("rotated secret should differ: %s", body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/"+adapter.ID+"/test", admin, map[string]any{"event_id": "evt_i_vehicle"})
	if status != http.StatusOK {
		t.Fatalf("test after rotate: %d %s", status, body)
	}
	requests, _ = sink.snapshot()
	if len(requests) < 2 {
		t.Fatalf("expected a second delivery after rotate, got %d", len(requests))
	}
	last := requests[len(requests)-1]
	timestamp = last.Header.Get("X-DTP-Timestamp")
	mac = hmac.New(sha256.New, []byte(rotated.Secret))
	_, _ = mac.Write([]byte(timestamp + "."))
	_, _ = mac.Write(last.Body)
	if last.Header.Get("X-DTP-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("signature after rotate does not use the new secret")
	}

	// Delete adapter; deliveries are kept.
	if status, _ = authorized(t, http.MethodDelete, ts.URL+"/api/integrations/adapters/"+adapter.ID, admin, nil); status != http.StatusOK {
		t.Fatalf("delete adapter: %d", status)
	}
	if status, _ = authorized(t, http.MethodDelete, ts.URL+"/api/integrations/adapters/"+adapter.ID, admin, nil); status != http.StatusNotFound {
		t.Fatalf("second delete should be 404, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/integrations/deliveries?adapter_id="+adapter.ID, admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), delivery.ID) {
		t.Fatalf("deliveries should survive adapter deletion: %d %.300s", status, body)
	}
}

func TestIntegrationAutoTrigger(t *testing.T) {
	ts, memory, _ := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	matchSink := newP63Sink(t, 0)
	disabledSink := newP63Sink(t, 0)
	otherSink := newP63Sink(t, 0)

	create := func(name string, url string, enabled bool, types []string) string {
		status, body := authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters", admin, map[string]any{
			"name": name, "kind": "generic", "webhook_url": url, "enabled": enabled,
			"event_types": types, "max_attempts": 1, "backoff_seconds": 0, "timeout_seconds": 2,
		})
		if status != http.StatusCreated {
			t.Fatalf("create adapter %s: %d %s", name, status, body)
		}
		var resp struct {
			Item model.IntegrationAdapter `json:"item"`
		}
		_ = json.Unmarshal(body, &resp)
		return resp.Item.ID
	}
	matchID := create("自动消防", matchSink.server.URL+"/auto", true, []string{"smoke"})
	create("停用适配器", disabledSink.server.URL+"/disabled", false, []string{"smoke"})
	create("仅车辆", otherSink.server.URL+"/vehicle", true, []string{"vehicle"})

	// Before any event exists, a manual test without event_id returns 400 no_events.
	if status, body := authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/"+matchID+"/test", admin, map[string]any{}); status != http.StatusBadRequest || !strings.Contains(string(body), "no_events") {
		t.Fatalf("manual test without events should be 400 no_events: %d %s", status, body)
	}

	// Ingest a smoke detection → auto delivery only to the matching adapter.
	status, body := doRawJSON(t, http.MethodPost, ts.URL+"/api/ingest/detections", "", map[string]any{
		"camera_code": "CAM-006",
		"detections":  []map[string]any{{"class": "smoke", "confidence": 0.94, "bbox": []float64{0.4, 0.3, 0.6, 0.8}}},
	})
	if status != http.StatusAccepted {
		t.Fatalf("ingest: %d %s", status, body)
	}
	var ingestResp struct {
		Events []model.Event `json:"events"`
	}
	_ = json.Unmarshal(body, &ingestResp)
	if len(ingestResp.Events) != 1 {
		t.Fatalf("expected 1 event from ingest: %s", body)
	}
	eventID := ingestResp.Events[0].ID

	// Poll deliveries for the new event (async delivery).
	var deliveries struct {
		Items []model.IntegrationDelivery `json:"items"`
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, body = authorized(t, http.MethodGet, ts.URL+"/api/integrations/deliveries?event_id="+eventID, admin, nil)
		if status == http.StatusOK {
			_ = json.Unmarshal(body, &deliveries)
			if len(deliveries.Items) > 0 {
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(deliveries.Items) != 1 {
		t.Fatalf("expected exactly 1 auto delivery, got %d: %+v", len(deliveries.Items), deliveries.Items)
	}
	autoDelivery := deliveries.Items[0]
	if autoDelivery.TriggeredBy != "auto" || autoDelivery.Status != "success" || autoDelivery.AdapterID != matchID || autoDelivery.Attempts != 1 {
		t.Fatalf("auto delivery wrong: %+v", autoDelivery)
	}
	requests, hits := matchSink.snapshot()
	if hits != 1 || len(requests) != 1 {
		t.Fatalf("match sink should get 1 request: hits=%d len=%d", hits, len(requests))
	}
	eventPayload, _ := requests[0].Parsed["event"].(map[string]any)
	if eventPayload["id"] != eventID || eventPayload["type"] != "smoke" {
		t.Fatalf("auto payload event wrong: %+v", eventPayload)
	}
	if _, disabledHits := disabledSink.snapshot(); disabledHits != 0 {
		t.Fatalf("disabled adapter should not be called, got %d", disabledHits)
	}
	if _, otherHits := otherSink.snapshot(); otherHits != 0 {
		t.Fatalf("non-matching adapter should not be called, got %d", otherHits)
	}

	// Adapter last-delivery state updated.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/integrations/adapters/"+matchID, admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"last_status":"success"`) || !strings.Contains(string(body), `"last_delivery_at"`) {
		t.Fatalf("adapter last status not updated: %d %.400s", status, body)
	}
	// Manual test without event_id uses the latest event (smoke) → succeeds.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/integrations/adapters/"+matchID+"/test", admin, map[string]any{})
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"success"`) {
		t.Fatalf("manual test latest event: %d %.400s", status, body)
	}
	_ = memory
}
