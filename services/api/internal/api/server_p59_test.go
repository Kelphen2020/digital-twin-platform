package api_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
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

func newP59Server(t *testing.T) (*httptest.Server, *store.Memory) {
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
	return ts, memory
}

func seedP59Event(t *testing.T, memory *store.Memory, id, cameraID, eventType, severity string, confidence float64, at time.Time) {
	t.Helper()
	ctx := store.WithTenant(context.Background(), "default")
	camera, err := memory.GetCamera(ctx, cameraID)
	if err != nil {
		t.Fatalf("get camera: %v", err)
	}
	if err := memory.CreateEvents(ctx, []model.Event{{
		ID: id, CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
		Type: eventType, Severity: severity, Confidence: confidence, OccurredAt: at, Status: "new",
	}}); err != nil {
		t.Fatalf("seed event: %v", err)
	}
}

type webhookSink struct {
	mu       sync.Mutex
	requests []sinkRequest
	server   *httptest.Server
	failN    int32 // fail the first N requests with 500
	hits     int32
}

type sinkRequest struct {
	Path string
	Body map[string]any
}

func newWebhookSink(t *testing.T) *webhookSink {
	t.Helper()
	sink := &webhookSink{}
	sink.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&sink.hits, 1)
		if atomic.LoadInt32(&sink.failN) > 0 {
			if atomic.AddInt32(&sink.failN, -1) >= 0 {
				http.Error(w, "flaky", http.StatusInternalServerError)
				return
			}
		}
		body, _ := io.ReadAll(r.Body)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		sink.mu.Lock()
		sink.requests = append(sink.requests, sinkRequest{Path: r.URL.Path, Body: parsed})
		sink.mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(sink.server.Close)
	return sink
}

func (s *webhookSink) snapshot() []sinkRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]sinkRequest, len(s.requests))
	copy(out, s.requests)
	return out
}

func playbookPayload(name, notifyURL string, extraNodes ...map[string]any) map[string]any {
	nodes := []map[string]any{
		{"id": "n1", "type": "notify", "config": map[string]any{"url": notifyURL}},
		{"id": "n2", "type": "order", "config": map[string]any{"priority": "high", "assignee": "安保A组", "title": "联动处置工单"}},
		{"id": "n3", "type": "replay", "config": map[string]any{"before_seconds": 10, "after_seconds": 20}},
		{"id": "n4", "type": "webhook", "config": map[string]any{"url": notifyURL + "/hook", "note": "联动广播"}},
	}
	nodes = append(nodes, extraNodes...)
	return map[string]any{
		"name": name, "description": "P59 测试预案", "enabled": true,
		"trigger": map[string]any{"event_types": []string{"person"}, "severities": []string{"info"}, "min_confidence": 0.5},
		"nodes":   nodes,
		"edges": []map[string]any{
			{"from": "n1", "to": "n2"}, {"from": "n2", "to": "n3"}, {"from": "n3", "to": "n4"},
		},
	}
}

func TestPlaybookCRUDAndValidation(t *testing.T) {
	ts, _ := newP59Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	sink := newWebhookSink(t)

	status, body := authorized(t, http.MethodGet, ts.URL+"/api/playbooks", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"items":[]`) {
		t.Fatalf("initial list: %d %s", status, body)
	}

	// Create (enabled omitted → defaults to true).
	payload := playbookPayload("人员联动", sink.server.URL)
	delete(payload, "enabled")
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/playbooks", admin, payload)
	if status != http.StatusCreated {
		t.Fatalf("create playbook: %d %s", status, body)
	}
	var created struct {
		Item struct {
			ID        string `json:"id"`
			Name      string `json:"name"`
			Enabled   bool   `json:"enabled"`
			CreatedAt string `json:"created_at"`
			Nodes     []struct {
				ID   string `json:"id"`
				Type string `json:"type"`
				Name string `json:"name"`
			} `json:"nodes"`
			Edges []struct {
				From string `json:"from"`
				To   string `json:"to"`
			} `json:"edges"`
		} `json:"item"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode create: %v", err)
	}
	id := created.Item.ID
	if id == "" || !created.Item.Enabled || len(created.Item.Nodes) != 4 || len(created.Item.Edges) != 3 {
		t.Fatalf("unexpected created playbook: %+v", created.Item)
	}
	if created.Item.Nodes[0].Name != "notify" {
		t.Fatalf("node name should default to type: %+v", created.Item.Nodes[0])
	}

	// Viewer can read but not mutate.
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/playbooks/"+id, viewer, nil); status != http.StatusOK {
		t.Fatalf("viewer get should be 200, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/playbooks", viewer, payload); status != http.StatusForbidden {
		t.Fatalf("viewer create should be 403, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPatch, ts.URL+"/api/playbooks/"+id, viewer, payload); status != http.StatusForbidden {
		t.Fatalf("viewer patch should be 403, got %d", status)
	}
	if status, _ = authorized(t, http.MethodDelete, ts.URL+"/api/playbooks/"+id, viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer delete should be 403, got %d", status)
	}

	// PATCH: rename without enabled → enabled stays true; set enabled false; then patch name only keeps false.
	status, body = authorized(t, http.MethodPatch, ts.URL+"/api/playbooks/"+id, admin, map[string]any{
		"name": "人员联动 v2", "trigger": payload["trigger"], "nodes": payload["nodes"], "edges": payload["edges"],
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"enabled":true`) || !strings.Contains(string(body), "人员联动 v2") {
		t.Fatalf("patch name: %d %s", status, body)
	}
	if !strings.Contains(string(body), "P59 测试预案") {
		t.Fatalf("omitted description must be preserved: %s", body)
	}
	status, body = authorized(t, http.MethodPatch, ts.URL+"/api/playbooks/"+id, admin, map[string]any{
		"name": "人员联动 v3", "enabled": false, "trigger": payload["trigger"], "nodes": payload["nodes"], "edges": payload["edges"],
	})
	if status != http.StatusOK || strings.Contains(string(body), `"enabled":true`) {
		t.Fatalf("patch disable: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPatch, ts.URL+"/api/playbooks/"+id, admin, map[string]any{
		"name": "人员联动 v4", "trigger": payload["trigger"], "nodes": payload["nodes"], "edges": payload["edges"],
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"enabled":false`) {
		t.Fatalf("omitted enabled must keep false: %d %s", status, body)
	}

	// List contains one item.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/playbooks", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), id) {
		t.Fatalf("list after create: %d %s", status, body)
	}

	// Validation errors.
	badCases := []map[string]any{
		{"name": "", "nodes": payload["nodes"]},
		{"name": "x", "nodes": []any{}},
		{"name": "x", "nodes": []map[string]any{{"id": "a", "type": "notify"}, {"id": "a", "type": "order"}}},
		{"name": "x", "nodes": []map[string]any{{"id": "a", "type": "laser"}}},
		{"name": "x", "nodes": []map[string]any{{"id": "a", "type": "notify"}, {"id": "b", "type": "order"}},
			"edges": []map[string]any{{"from": "a", "to": "b"}, {"from": "b", "to": "a"}}},
		{"name": "x", "nodes": []map[string]any{{"id": "a", "type": "notify"}}, "edges": []map[string]any{{"from": "a", "to": "nope"}}},
		{"name": "x", "nodes": []map[string]any{{"id": "a", "type": "notify"}}, "trigger": map[string]any{"event_types": []string{"ufo"}}},
		{"name": "x", "nodes": []map[string]any{{"id": "a", "type": "notify"}}, "trigger": map[string]any{"severities": []string{"panic"}}},
	}
	for i, bad := range badCases {
		if status, resp := authorized(t, http.MethodPost, ts.URL+"/api/playbooks", admin, bad); status != http.StatusBadRequest {
			t.Fatalf("bad case %d should be 400, got %d: %s", i, status, resp)
		}
	}

	// Unknown id.
	if status, _ = authorized(t, http.MethodPatch, ts.URL+"/api/playbooks/pb_missing", admin, payload); status != http.StatusNotFound {
		t.Fatalf("patch missing should be 404, got %d", status)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/playbooks/pb_missing", admin, nil); status != http.StatusNotFound {
		t.Fatalf("get missing should be 404, got %d", status)
	}

	// Delete.
	status, body = authorized(t, http.MethodDelete, ts.URL+"/api/playbooks/"+id, admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("delete: %d %s", status, body)
	}
	if status, _ = authorized(t, http.MethodDelete, ts.URL+"/api/playbooks/"+id, admin, nil); status != http.StatusNotFound {
		t.Fatalf("second delete should be 404, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/playbooks", admin, nil)
	if status != http.StatusOK || strings.Contains(string(body), id) {
		t.Fatalf("deleted playbook still listed: %s", body)
	}
}

func TestPlaybookRunActions(t *testing.T) {
	ts, memory := newP59Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	sink := newWebhookSink(t)
	eventAt := time.Now().UTC().Add(-time.Hour)
	seedP59Event(t, memory, "evt_pb_1", "cam_001", "person", "info", 0.9, eventAt)

	status, body := authorized(t, http.MethodPost, ts.URL+"/api/playbooks", admin, playbookPayload("人员联动", sink.server.URL))
	if status != http.StatusCreated {
		t.Fatalf("create: %d %s", status, body)
	}
	var created struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	_ = json.Unmarshal(body, &created)
	pbID := created.Item.ID

	// Viewer cannot run.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/playbooks/"+pbID+"/run", viewer, map[string]any{"event_id": "evt_pb_1"}); status != http.StatusForbidden {
		t.Fatalf("viewer run should be 403, got %d", status)
	}
	// Missing event id → 400; missing event → 404; missing playbook → 404.
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/playbooks/"+pbID+"/run", admin, map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("missing event_id should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/playbooks/"+pbID+"/run", admin, map[string]any{"event_id": "evt_missing"}); status != http.StatusNotFound {
		t.Fatalf("missing event should be 404, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/playbooks/pb_missing/run", admin, map[string]any{"event_id": "evt_pb_1"}); status != http.StatusNotFound {
		t.Fatalf("missing playbook should be 404, got %d", status)
	}

	// Run the chain: notify → order → replay → webhook.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/playbooks/"+pbID+"/run", admin, map[string]any{"event_id": "evt_pb_1"})
	if status != http.StatusOK {
		t.Fatalf("run: %d %s", status, body)
	}
	var runResp struct {
		Run struct {
			ID           string `json:"id"`
			PlaybookID   string `json:"playbook_id"`
			PlaybookName string `json:"playbook_name"`
			EventID      string `json:"event_id"`
			Status       string `json:"status"`
			Nodes        []struct {
				NodeID     string `json:"node_id"`
				Type       string `json:"type"`
				Status     string `json:"status"`
				Attempts   int    `json:"attempts"`
				Output     string `json:"output"`
				DurationMS int64  `json:"duration_ms"`
			} `json:"nodes"`
		} `json:"run"`
	}
	if err := json.Unmarshal(body, &runResp); err != nil {
		t.Fatalf("decode run: %v", err)
	}
	run := runResp.Run
	if run.Status != "success" || run.EventID != "evt_pb_1" || run.PlaybookName != "人员联动" || run.PlaybookID != pbID {
		t.Fatalf("run summary wrong: %+v", run)
	}
	if len(run.Nodes) != 4 {
		t.Fatalf("expected 4 node runs, got %d", len(run.Nodes))
	}
	wantTypes := []string{"notify", "order", "replay", "webhook"}
	for i, node := range run.Nodes {
		if node.Type != wantTypes[i] || node.Status != "success" || node.Attempts != 1 || node.Output == "" {
			t.Fatalf("node %d wrong: %+v", i, node)
		}
	}
	if !strings.Contains(run.Nodes[0].Output, "notify sent") || !strings.Contains(run.Nodes[1].Output, "order created:") ||
		!strings.Contains(run.Nodes[2].Output, "replay window") || !strings.Contains(run.Nodes[3].Output, "webhook delivered") {
		t.Fatalf("unexpected outputs: %+v", run.Nodes)
	}

	// Webhook sink got a notify + a webhook, both carrying the event.
	requests := sink.snapshot()
	if len(requests) != 2 {
		t.Fatalf("expected 2 webhook deliveries, got %d: %+v", len(requests), requests)
	}
	for _, req := range requests {
		if req.Body["kind"] != "playbook" || req.Body["playbook"] != "人员联动" {
			t.Fatalf("webhook payload wrong: %+v", req.Body)
		}
		ev, _ := req.Body["event"].(map[string]any)
		if ev["id"] != "evt_pb_1" {
			t.Fatalf("webhook event id missing: %+v", req.Body)
		}
	}

	// An order was created exactly once with the configured fields.
	ctx := store.WithTenant(context.Background(), "default")
	orders, err := memory.ListOrders(ctx, model.OrderFilter{EventID: "evt_pb_1", Limit: 10})
	if err != nil || len(orders) != 1 {
		t.Fatalf("expected 1 order, got %+v err=%v", orders, err)
	}
	order := orders[0]
	if order.Priority != "high" || order.Assignee != "安保A组" || order.Title != "联动处置工单" || order.Status != "open" {
		t.Fatalf("order fields wrong: %+v", order)
	}

	// Second run: order already exists → no duplicate; webhook deliveries grow.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/playbooks/"+pbID+"/run", admin, map[string]any{"event_id": "evt_pb_1"})
	if status != http.StatusOK || !strings.Contains(string(body), "order already open") {
		t.Fatalf("second run should reuse the open order: %d %s", status, body)
	}
	orders, _ = memory.ListOrders(ctx, model.OrderFilter{EventID: "evt_pb_1", Limit: 10})
	if len(orders) != 1 {
		t.Fatalf("second run must not duplicate the order: %+v", orders)
	}
	if got := len(sink.snapshot()); got != 4 {
		t.Fatalf("second run should deliver 2 more webhooks, total=%d", got)
	}

	// Runs are listed/filterable and readable by viewers.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/playbooks/runs?event_id=evt_pb_1", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"total":2`) {
		t.Fatalf("list runs: %d %.300s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/playbooks/runs?playbook_id="+pbID+"&limit=1", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"total":1`) {
		t.Fatalf("filter runs: %d %.300s", status, body)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/playbooks/runs?limit=0", viewer, nil); status != http.StatusBadRequest {
		t.Fatalf("limit=0 should be 400, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/playbooks/runs/"+run.ID, viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), run.ID) {
		t.Fatalf("get run: %d %s", status, body)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/playbooks/runs/pbrun_missing", viewer, nil); status != http.StatusNotFound {
		t.Fatalf("missing run should be 404, got %d", status)
	}
	// Audit trail.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=playbook.run&limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), run.ID) {
		t.Fatalf("playbook.run audit missing: %d %s", status, body)
	}
}

func TestPlaybookRetriesAndFailureSemantics(t *testing.T) {
	ts, memory := newP59Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	sink := newWebhookSink(t)
	eventAt := time.Now().UTC().Add(-30 * time.Minute)
	seedP59Event(t, memory, "evt_pb_retry", "cam_001", "person", "info", 0.9, eventAt)

	// Flaky webhook: fail first 2 requests, succeed on the 3rd with retries=2.
	atomic.StoreInt32(&sink.failN, 2)
	retryPlaybook := map[string]any{
		"name": "重试预案",
		"nodes": []map[string]any{
			{"id": "w", "type": "webhook", "retries": 2, "config": map[string]any{"url": sink.server.URL + "/flaky"}},
		},
	}
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/playbooks", admin, retryPlaybook)
	if status != http.StatusCreated {
		t.Fatalf("create retry playbook: %d %s", status, body)
	}
	var retryPB struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	_ = json.Unmarshal(body, &retryPB)
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/playbooks/"+retryPB.Item.ID+"/run", admin, map[string]any{"event_id": "evt_pb_retry"})
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"success"`) || !strings.Contains(string(body), `"attempts":3`) {
		t.Fatalf("retry should succeed after 3 attempts: %d %s", status, body)
	}
	if got := atomic.LoadInt32(&sink.hits); got != 3 {
		t.Fatalf("expected 3 attempts against the sink, got %d", got)
	}

	// Always-failing node without continue_on_error → downstream skipped, run failed.
	failPlaybook := map[string]any{
		"name": "失败预案",
		"nodes": []map[string]any{
			{"id": "bad", "type": "webhook", "retries": 1, "config": map[string]any{"url": sink.server.URL + "/always-fail"}},
			{"id": "after", "type": "replay", "config": map[string]any{"before_seconds": 5, "after_seconds": 5}},
		},
		"edges": []map[string]any{{"from": "bad", "to": "after"}},
	}
	// Make the sink always fail for this path via a dedicated failing server.
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusServiceUnavailable)
	}))
	defer failing.Close()
	failPlaybook["nodes"].([]map[string]any)[0]["config"] = map[string]any{"url": failing.URL}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/playbooks", admin, failPlaybook)
	if status != http.StatusCreated {
		t.Fatalf("create fail playbook: %d %s", status, body)
	}
	var failPB struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	_ = json.Unmarshal(body, &failPB)
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/playbooks/"+failPB.Item.ID+"/run", admin, map[string]any{"event_id": "evt_pb_retry"})
	if status != http.StatusOK {
		t.Fatalf("run fail playbook: %d %s", status, body)
	}
	var failRun struct {
		Run struct {
			Status string `json:"status"`
			Nodes  []struct {
				NodeID   string `json:"node_id"`
				Status   string `json:"status"`
				Attempts int    `json:"attempts"`
				Error    string `json:"error"`
			} `json:"nodes"`
		} `json:"run"`
	}
	_ = json.Unmarshal(body, &failRun)
	if failRun.Run.Status != "failed" || failRun.Run.Nodes[0].Status != "failed" || failRun.Run.Nodes[0].Attempts != 2 ||
		failRun.Run.Nodes[1].Status != "skipped" || !strings.Contains(failRun.Run.Nodes[1].Error, "upstream") ||
		!strings.Contains(failRun.Run.Nodes[0].Error, "503") {
		t.Fatalf("failure semantics wrong: %+v", failRun.Run)
	}

	// continue_on_error=true → downstream still runs; run is partial.
	continuePlaybook := map[string]any{
		"name": "容错预案",
		"nodes": []map[string]any{
			{"id": "bad", "type": "webhook", "continue_on_error": true, "config": map[string]any{"url": failing.URL}},
			{"id": "after", "type": "order", "config": map[string]any{"assignee": "容错组"}},
		},
		"edges": []map[string]any{{"from": "bad", "to": "after"}},
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/playbooks", admin, continuePlaybook)
	if status != http.StatusCreated {
		t.Fatalf("create continue playbook: %d %s", status, body)
	}
	var contPB struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	_ = json.Unmarshal(body, &contPB)
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/playbooks/"+contPB.Item.ID+"/run", admin, map[string]any{"event_id": "evt_pb_retry"})
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"partial"`) || !strings.Contains(string(body), `"status":"success"`) {
		t.Fatalf("continue_on_error run should be partial with a successful downstream node: %d %s", status, body)
	}
}

func TestPlaybookAutoTriggerOnIngest(t *testing.T) {
	ts, _ := newP59Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	sink := newWebhookSink(t)

	// Matching playbook: person + info events trigger a notify.
	payload := map[string]any{
		"name": "人员自动联动", "enabled": true,
		"trigger": map[string]any{"event_types": []string{"person"}, "severities": []string{"info"}, "min_confidence": 0.5},
		"nodes":   []map[string]any{{"id": "notify1", "type": "notify", "config": map[string]any{"url": sink.server.URL + "/auto", "format": "feishu"}}},
	}
	status, body := authorized(t, http.MethodPost, ts.URL+"/api/playbooks", admin, payload)
	if status != http.StatusCreated {
		t.Fatalf("create auto playbook: %d %s", status, body)
	}
	// Non-matching playbook (vehicle) must not run for a person event.
	nonMatching := map[string]any{
		"name": "车辆自动联动", "enabled": true,
		"trigger": map[string]any{"event_types": []string{"vehicle"}},
		"nodes":   []map[string]any{{"id": "w", "type": "webhook", "config": map[string]any{"url": sink.server.URL + "/vehicle"}}},
	}
	if status, body := authorized(t, http.MethodPost, ts.URL+"/api/playbooks", admin, nonMatching); status != http.StatusCreated {
		t.Fatalf("create non-matching playbook: %d %s", status, body)
	}

	// Ingest a person detection → event → playbook runs asynchronously.
	ingestBody := map[string]any{"camera_code": "CAM-001", "detections": []map[string]any{{"class": "person", "confidence": 0.91, "bbox": []float64{0.4, 0.3, 0.55, 0.8}}}}
	status, body = doRawJSON(t, http.MethodPost, ts.URL+"/api/ingest/detections", "", ingestBody)
	if status != http.StatusAccepted {
		t.Fatalf("ingest: %d %s", status, body)
	}
	var ingestResp struct {
		Events []model.Event `json:"events"`
	}
	if err := json.Unmarshal(body, &ingestResp); err != nil || len(ingestResp.Events) == 0 {
		t.Fatalf("ingest returned no events: %s", body)
	}
	eventID := ingestResp.Events[0].ID

	deadline := time.Now().Add(4 * time.Second)
	var runs []map[string]any
	for time.Now().Before(deadline) {
		status, listBody := authorized(t, http.MethodGet, ts.URL+"/api/playbooks/runs?event_id="+eventID, admin, nil)
		if status == http.StatusOK {
			var parsed struct {
				Items []map[string]any `json:"items"`
			}
			_ = json.Unmarshal(listBody, &parsed)
			if len(parsed.Items) > 0 {
				runs = parsed.Items
				break
			}
		}
		time.Sleep(40 * time.Millisecond)
	}
	if len(runs) != 1 {
		t.Fatalf("expected exactly 1 auto-triggered run for the person event, got %d: %+v", len(runs), runs)
	}
	if runs[0]["playbook_name"] != "人员自动联动" || runs[0]["status"] != "success" {
		t.Fatalf("unexpected auto run: %+v", runs[0])
	}
	// The matching playbook's notify node delivered a Feishu-shaped payload.
	requests := sink.snapshot()
	if len(requests) != 2 { // /auto (notify) + /hook? no extra nodes → exactly 1 notify request
		// Note: notify with format feishu posts to the given url; non-matching
		// playbook must not fire, so only /auto should be hit.
		if len(requests) != 1 {
			t.Fatalf("expected 1 auto webhook delivery, got %d: %+v", len(requests), requests)
		}
	}
	if requests[0].Path != "/auto" || requests[0].Body["msg_type"] != "text" {
		t.Fatalf("feishu notify payload wrong: %+v", requests[0])
	}

	// Auto-run audit entry exists with auto=true.
	status, auditBody := authorized(t, http.MethodGet, ts.URL+"/api/audit?action=playbook.run&limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(auditBody), `"auto":true`) || !strings.Contains(string(auditBody), eventID) {
		t.Fatalf("auto playbook.run audit missing: %d %.500s", status, auditBody)
	}
}

// doRawJSON posts JSON without an Authorization header (for machine endpoints).
func doRawJSON(t *testing.T, method, url, token string, payload any) (int, []byte) {
	t.Helper()
	encoded, _ := json.Marshal(payload)
	req, err := http.NewRequest(method, url, strings.NewReader(string(encoded)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("request %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}
