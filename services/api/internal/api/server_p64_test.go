package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/api"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

func xlsxRawPart(t *testing.T, data []byte, name string) string {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("open xlsx: %v", err)
	}
	for _, file := range zr.File {
		if file.Name != name {
			continue
		}
		rc, openErr := file.Open()
		if openErr != nil {
			t.Fatalf("open %s: %v", name, openErr)
		}
		defer rc.Close()
		content, _ := io.ReadAll(rc)
		return string(content)
	}
	t.Fatalf("xlsx part %s not found", name)
	return ""
}

func TestAuditRetention(t *testing.T) {
	ts, memory, server := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	ctx := store.WithTenant(context.Background(), "default")
	now := time.Now().UTC()
	for _, entry := range []model.AuditEntry{
		{ID: "aud_p64_old200", At: now.Add(-200 * 24 * time.Hour), Actor: "admin", Action: "p64.legacy.old", Resource: "test"},
		{ID: "aud_p64_old100", At: now.Add(-100 * 24 * time.Hour), Actor: "admin", Action: "p64.legacy.mid", Resource: "test"},
		{ID: "aud_p64_recent", At: now.Add(-2 * 24 * time.Hour), Actor: "admin", Action: "p64.legacy.recent", Resource: "test"},
		{ID: "aud_p64_old40", At: now.Add(-40 * 24 * time.Hour), Actor: "admin", Action: "p64.legacy.old40", Resource: "test"},
	} {
		if err := memory.AddAudit(ctx, entry); err != nil {
			t.Fatalf("seed audit %s: %v", entry.ID, err)
		}
	}

	// Permission gates.
	if status, _ := authorized(t, http.MethodGet, ts.URL+"/api/admin/audit/retention", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer retention GET should be 403, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/admin/audit/retention/run", viewer, map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("viewer retention run should be 403, got %d", status)
	}

	// Defaults: 180 days, 6h interval. No run yet.
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/admin/audit/retention", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("retention GET: %d %s", status, body)
	}
	var retention struct {
		Item map[string]any `json:"item"`
	}
	_ = json.Unmarshal(body, &retention)
	if retention.Item["retention_days"].(float64) != 180 || retention.Item["interval_seconds"].(float64) != 21600 {
		t.Fatalf("retention defaults wrong: %+v", retention.Item)
	}
	if _, hasLast := retention.Item["last_run_at"]; hasLast {
		t.Fatalf("fresh server should not have last_run_at: %+v", retention.Item)
	}

	// Run the job: only the 200d entry is older than the default 180-day window.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/admin/audit/retention/run", admin, map[string]any{})
	if status != http.StatusOK {
		t.Fatalf("retention run: %d %s", status, body)
	}
	var runResp struct {
		Item   map[string]any `json:"item"`
		Result struct {
			Purged  int64 `json:"purged"`
			Tenants int   `json:"tenants"`
		} `json:"result"`
	}
	_ = json.Unmarshal(body, &runResp)
	if runResp.Result.Purged != 1 || runResp.Result.Tenants < 1 || runResp.Item["last_purged"].(float64) != 1 || runResp.Item["last_run_at"] == nil {
		t.Fatalf("retention run result wrong: %s", body)
	}
	auditList := func(action string) []map[string]any {
		status, apiBody := authorized(t, http.MethodGet, ts.URL+"/api/audit?action="+url.QueryEscape(action)+"&limit=20", admin, nil)
		if status != http.StatusOK {
			t.Fatalf("audit list %s: %d %s", action, status, apiBody)
		}
		var parsed struct {
			Items []map[string]any `json:"items"`
		}
		_ = json.Unmarshal(apiBody, &parsed)
		return parsed.Items
	}
	if len(auditList("p64.legacy.old")) != 0 {
		t.Fatal("audit entries older than 180 days should be purged")
	}
	if len(auditList("p64.legacy.mid")) != 1 || len(auditList("p64.legacy.recent")) != 1 || len(auditList("p64.legacy.old40")) != 1 {
		t.Fatal("audit entries within the 180-day window must be kept")
	}
	if len(auditList("audit.retention")) == 0 || len(auditList("audit.retention.run")) == 0 {
		t.Fatal("retention run should write audit.retention and audit.retention.run entries")
	}

	// Custom retention of 30 days via setter: 40d entry gets purged but 2d stays.
	server.SetAuditRetention(30, time.Hour)
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/admin/audit/retention", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"retention_days":30`) || !strings.Contains(string(body), `"interval_seconds":3600`) {
		t.Fatalf("configured retention not reflected: %d %s", status, body)
	}
	if _, err := server.RunAuditRetention(context.Background(), time.Now().UTC()); err != nil {
		t.Fatalf("direct retention run: %v", err)
	}
	if len(auditList("p64.legacy.old40")) != 0 || len(auditList("p64.legacy.mid")) != 0 || len(auditList("p64.legacy.recent")) != 1 {
		t.Fatal("30-day retention should purge the 40d and 100d entries but keep the 2d entry")
	}

	// Background ticker: 1-day retention + short interval purges a new old entry.
	server.SetAuditRetention(1, 30*time.Millisecond)
	if err := memory.AddAudit(ctx, model.AuditEntry{ID: "aud_p64_ticker", At: now.Add(-5 * 24 * time.Hour), Actor: "admin", Action: "p64.legacy.ticker", Resource: "test"}); err != nil {
		t.Fatalf("seed ticker audit: %v", err)
	}
	tickerCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server.StartAuditRetention(tickerCtx)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if len(auditList("p64.legacy.ticker")) == 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if len(auditList("p64.legacy.ticker")) != 0 {
		t.Fatal("background retention ticker did not purge the old entry")
	}
}

func TestWatermarkMaskingAndScreenTrace(t *testing.T) {
	ts, memory, server := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	operator := login(t, ts, "operator", "Operator@123")
	now := time.Now().UTC().Truncate(time.Second)
	ctx := store.WithTenant(context.Background(), "default")
	if err := memory.CreateEvents(ctx, []model.Event{{
		ID: "evt_w1", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口",
		Type: "vehicle", Severity: "info", Confidence: 0.9, OccurredAt: now.Add(-30 * time.Minute), Status: "new",
		Attributes: map[string]any{"plate": "京A12345", "phone": "13800000001", "color": "red"},
	}}); err != nil {
		t.Fatalf("seed event: %v", err)
	}

	// ---- watermark settings ----
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/settings/watermark", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"enabled":true`) || !strings.Contains(string(body), "{trace}") {
		t.Fatalf("watermark GET defaults: %d %s", status, body)
	}
	if status, _ := authorized(t, http.MethodPut, ts.URL+"/api/settings/watermark", viewer, map[string]any{"enabled": true, "text": "x"}); status != http.StatusForbidden {
		t.Fatalf("viewer watermark PUT should be 403, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPut, ts.URL+"/api/settings/watermark", admin, map[string]any{"enabled": true, "text": ""}); status != http.StatusBadRequest {
		t.Fatalf("empty enabled watermark should be 400, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPut, ts.URL+"/api/settings/watermark", admin, map[string]any{"enabled": true, "text": strings.Repeat("长", 201)}); status != http.StatusBadRequest {
		t.Fatalf("too-long watermark should be 400, got %d", status)
	}
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/settings/watermark", admin, map[string]any{"enabled": true, "text": "{tenant}/{user}/{time}/{trace}"})
	if status != http.StatusOK || !strings.Contains(string(body), "{trace}") {
		t.Fatalf("watermark PUT: %d %s", status, body)
	}

	// ---- masking: defaults + role application ----
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/settings/masking", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"enabled":true`) || !strings.Contains(string(body), "plate") || !strings.Contains(string(body), "oauth") {
		t.Fatalf("masking GET defaults: %d %s", status, body)
	}
	getEvent := func(token string) map[string]any {
		status, apiBody := authorized(t, http.MethodGet, ts.URL+"/api/events/evt_w1", token, nil)
		if status != http.StatusOK {
			t.Fatalf("get event: %d %s", status, apiBody)
		}
		var parsed struct {
			Event struct {
				Attributes map[string]any `json:"attributes"`
			} `json:"event"`
		}
		_ = json.Unmarshal(apiBody, &parsed)
		return parsed.Event.Attributes
	}
	viewerAttrs := getEvent(viewer)
	if viewerAttrs["plate"] != "京A***45" || viewerAttrs["phone"] != "13*******01" || viewerAttrs["color"] != "red" {
		t.Fatalf("viewer masking wrong: %+v", viewerAttrs)
	}
	if opAttrs := getEvent(operator); opAttrs["plate"] != "京A***45" {
		t.Fatalf("operator masking wrong: %+v", opAttrs)
	}
	if adminAttrs := getEvent(admin); adminAttrs["plate"] != "京A12345" || adminAttrs["phone"] != "13800000001" {
		t.Fatalf("admin should see unmasked attributes: %+v", adminAttrs)
	}
	// Event list + search are masked for viewers too.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/events?limit=10", viewer, nil)
	if status != http.StatusOK || strings.Contains(string(body), "京A12345") || !strings.Contains(string(body), "京A***45") {
		t.Fatalf("viewer event list not masked: %d %.400s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/search/events?q=%E4%BA%ACA&limit=10", viewer, nil)
	if status != http.StatusOK || strings.Contains(string(body), "京A12345") || !strings.Contains(string(body), "京A***45") {
		t.Fatalf("viewer search not masked: %d %.400s", status, body)
	}
	// OAuth tokens use the "oauth" pseudo-role and are masked by default.
	client := p63CreateClient(t, ts, admin, "P64 脱敏验证", []string{"events:read"})
	oauthToken := p63IssueToken(t, ts, client, "events:read")
	status, body = p63Open(t, ts, oauthToken, http.MethodGet, "/api/open/v1/events?q=%E4%BA%ACA", nil)
	if status != http.StatusOK || strings.Contains(string(body), "京A12345") || !strings.Contains(string(body), "京A***45") {
		t.Fatalf("oauth events not masked: %d %.400s", status, body)
	}
	status, body = p63Open(t, ts, oauthToken, http.MethodGet, "/api/open/v1/events/evt_w1", nil)
	if status != http.StatusOK || strings.Contains(string(body), "13800000001") || !strings.Contains(string(body), "13*******01") {
		t.Fatalf("oauth event detail not masked: %d %.400s", status, body)
	}

	// Configure masking: only viewers, fields plate+color, keep 1/1.
	if status, _ := authorized(t, http.MethodPut, ts.URL+"/api/settings/masking", viewer, map[string]any{"enabled": true}); status != http.StatusForbidden {
		t.Fatalf("viewer masking PUT should be 403, got %d", status)
	}
	for i, bad := range []map[string]any{
		{"enabled": true, "fields": []string{}, "roles": []string{"viewer"}},
		{"enabled": true, "fields": []string{"Bad Field"}, "roles": []string{"viewer"}},
		{"enabled": true, "fields": []string{"plate"}, "roles": []string{"admin"}},
		{"enabled": true, "fields": []string{"plate"}, "roles": []string{"viewer"}, "keep_prefix": 9},
		{"enabled": true, "fields": []string{"plate"}, "roles": []string{"viewer"}, "keep_suffix": -1},
	} {
		if status, resp := authorized(t, http.MethodPut, ts.URL+"/api/settings/masking", admin, bad); status != http.StatusBadRequest {
			t.Fatalf("bad masking config %d should be 400, got %d: %s", i, status, resp)
		}
	}
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/settings/masking", admin, map[string]any{
		"enabled": true, "fields": []string{"PLATE", "color"}, "roles": []string{"viewer"}, "keep_prefix": 1, "keep_suffix": 1,
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"plate"`) {
		t.Fatalf("masking PUT: %d %s", status, body)
	}
	viewerAttrs = getEvent(viewer)
	if viewerAttrs["plate"] != "京*****5" || viewerAttrs["color"] != "r*d" || viewerAttrs["phone"] != "13800000001" {
		t.Fatalf("custom viewer masking wrong: %+v", viewerAttrs)
	}
	if opAttrs := getEvent(operator); opAttrs["plate"] != "京A12345" {
		t.Fatalf("operator should be unmasked when not in roles: %+v", opAttrs)
	}
	// Restore defaults for report/export checks.
	if status, _ := authorized(t, http.MethodPut, ts.URL+"/api/settings/masking", admin, map[string]any{
		"enabled": true, "fields": []string{"plate", "phone", "id_card"}, "roles": []string{"viewer", "operator", "oauth"}, "keep_prefix": 2, "keep_suffix": 2,
	}); status != http.StatusOK {
		t.Fatalf("restore masking: %d", status)
	}

	// ---- screen trace ----
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/watermark/traces", viewer, map[string]any{"path": "/wall", "note": "视频截图"})
	if status != http.StatusCreated {
		t.Fatalf("create screen trace: %d %s", status, body)
	}
	var traceResp struct {
		Item struct {
			Code  string `json:"code"`
			Actor string `json:"actor"`
			Path  string `json:"path"`
			Note  string `json:"note"`
		} `json:"item"`
		Watermark string `json:"watermark"`
	}
	_ = json.Unmarshal(body, &traceResp)
	code := traceResp.Item.Code
	if !strings.HasPrefix(code, "trc_") || traceResp.Item.Actor != "viewer" || traceResp.Item.Path != "/wall" || traceResp.Item.Note != "视频截图" {
		t.Fatalf("screen trace wrong: %+v", traceResp.Item)
	}
	if !strings.Contains(traceResp.Watermark, "default/viewer/") || !strings.Contains(traceResp.Watermark, code) {
		t.Fatalf("trace watermark text wrong: %q", traceResp.Watermark)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/watermark/traces/"+code, viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), code) {
		t.Fatalf("get screen trace: %d %s", status, body)
	}
	if status, _ := authorized(t, http.MethodGet, ts.URL+"/api/watermark/traces/trc_missing", viewer, nil); status != http.StatusNotFound {
		t.Fatalf("missing trace should be 404, got %d", status)
	}
	if status, _ := doRawJSON(t, http.MethodPost, ts.URL+"/api/watermark/traces", "", map[string]any{}); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated trace should be 401, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=screen.trace&limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), code) {
		t.Fatalf("screen.trace audit missing: %d %.300s", status, body)
	}

	// ---- xlsx export watermark + masking ----
	from := now.Add(-2 * time.Hour).Format(time.RFC3339)
	to := now.Add(5 * time.Minute).Format(time.RFC3339)
	exportReport := func(token string) (http.Header, []byte) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/reports/xlsx?type=events&from="+url.QueryEscape(from)+"&to="+url.QueryEscape(to), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("export report: %v", err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("export report status %d: %s", resp.StatusCode, data)
		}
		return resp.Header, data
	}
	header, data := exportReport(viewer)
	traceCode := header.Get("X-DTP-Trace")
	if !strings.HasPrefix(traceCode, "trc_") || header.Get("X-DTP-Watermark") == "" {
		t.Fatalf("report export watermark headers missing: trace=%q wm=%q", traceCode, header.Get("X-DTP-Watermark"))
	}
	wmText, _ := url.QueryUnescape(header.Get("X-DTP-Watermark"))
	if !strings.Contains(wmText, "default/viewer/") || !strings.Contains(wmText, traceCode) {
		t.Fatalf("report watermark header text wrong: %q", wmText)
	}
	sheet1 := xlsxRawPart(t, data, "xl/worksheets/sheet1.xml")
	if !strings.Contains(sheet1, "<headerFooter><oddFooter>&amp;C") || !strings.Contains(sheet1, traceCode) {
		t.Fatalf("report sheet footer watermark missing: %.300s", sheet1)
	}
	wb := parseXLSX(t, data)
	if wb.Rows["说明"] == nil {
		t.Fatalf("report missing notes sheet")
	}
	foundWatermarkRow := false
	for _, row := range wb.Rows["说明"] {
		if len(row) >= 2 && row[0] == "导出水印" && strings.Contains(row[1], traceCode) {
			foundWatermarkRow = true
		}
	}
	if !foundWatermarkRow {
		t.Fatalf("notes sheet missing 导出水印 row")
	}
	// viewer export is masked; admin export is not.
	if !strings.Contains(xlsxRawPart(t, data, "xl/worksheets/sheet2.xml"), "京A***45") {
		t.Fatal("viewer report export should contain masked plate")
	}
	_, adminData := exportReport(admin)
	if !strings.Contains(xlsxRawPart(t, adminData, "xl/worksheets/sheet2.xml"), "京A12345") {
		t.Fatal("admin report export should contain the original plate")
	}
	// Screen trace records were created for the exports; audit carries trace.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/watermark/traces/"+traceCode, nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	resp, _ := http.DefaultClient.Do(req)
	traceBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(traceBody), "report:events") {
		t.Fatalf("export screen trace not recorded: %d %s", resp.StatusCode, traceBody)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=report.export&limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), traceCode) {
		t.Fatalf("report.export audit should include watermark_trace: %d %.400s", status, body)
	}

	// ---- CSV export watermark headers (header row unchanged) ----
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/stats/events.csv", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("events csv: %v", err)
	}
	csvData, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("X-DTP-Trace"), "trc_") || resp.Header.Get("X-DTP-Watermark") == "" {
		t.Fatalf("events.csv watermark headers missing: %d %v", resp.StatusCode, resp.Header)
	}
	if !strings.HasPrefix(string(csvData), "id,camera_code,camera_name,type,severity") {
		t.Fatalf("events.csv header row changed: %.120s", csvData)
	}
	req, _ = http.NewRequest(http.MethodGet, ts.URL+"/api/audit/export", nil)
	req.Header.Set("Authorization", "Bearer "+admin)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("audit csv: %v", err)
	}
	auditCSV, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("X-DTP-Trace"), "trc_") {
		t.Fatalf("audit.csv watermark headers missing: %d %v", resp.StatusCode, resp.Header)
	}
	if !strings.HasPrefix(string(auditCSV), "id,at,actor,action,resource,detail") {
		t.Fatalf("audit.csv header row changed: %.120s", auditCSV)
	}

	// ---- compliance overview ----
	if status, _ := authorized(t, http.MethodGet, ts.URL+"/api/compliance/overview", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer compliance overview should be 403, got %d", status)
	}
	server.SetAlertWebhookToken("p64-secret-token")
	server.SetLogPolicy(api.LogPolicy{File: "data/logs/api.log", Format: "json", Level: "info", MaxMB: 20, MaxBackups: 5, Console: true})
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/compliance/overview", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("compliance overview: %d %s", status, body)
	}
	for _, want := range []string{`"token_configured":true`, `"/api/alerts/alertmanager"`, `"audit_retention"`, `"watermark"`, `"masking"`, `"max_mb":20`, `"format":"json"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("compliance overview missing %s: %.600s", want, body)
		}
	}
	// Audit entries for settings changes.
	for _, action := range []string{"settings.watermark.put", "settings.masking.put"} {
		if status, resp := authorized(t, http.MethodGet, ts.URL+"/api/audit?action="+action+"&limit=5", admin, nil); status != http.StatusOK || !strings.Contains(string(resp), action) {
			t.Fatalf("audit %s missing: %d %.200s", action, status, resp)
		}
	}
}

func TestAlertmanagerWebhook(t *testing.T) {
	ts, _, server := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	sink := newP63Sink(t, 0)

	putNotify := func(payload map[string]any) {
		status, body := authorized(t, http.MethodPut, ts.URL+"/api/settings/notifications", admin, payload)
		if status != http.StatusOK {
			t.Fatalf("put notifications: %d %s", status, body)
		}
	}
	feishuNotify := map[string]any{
		"enabled": true, "webhook_url": sink.server.URL + "/notify", "format": "feishu",
		"min_severity": "warn", "timeout_seconds": 2, "max_attempts": 2, "backoff_seconds": 0, "silence_seconds": 0,
	}
	putNotify(feishuNotify)
	server.SetAlertWebhookToken("p64-alert-secret")
	postAlert := func(token string, payload any) (int, []byte) {
		encoded, _ := json.Marshal(payload)
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/alerts/alertmanager", bytes.NewReader(encoded))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("X-Alert-Token", token)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("post alertmanager: %v", err)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, data
	}
	now := time.Now().UTC().Truncate(time.Second)
	payload := map[string]any{
		"receiver": "dtp", "status": "firing", "externalURL": "http://alertmanager:9093",
		"alerts": []map[string]any{
			{"status": "firing", "fingerprint": "fp-p64-1", "labels": map[string]string{"alertname": "ApiDown", "severity": "critical", "instance": "api:8080", "job": "digital-twin-api"},
				"annotations": map[string]string{"summary": "数字孪生 API 不可用", "description": "Prometheus 连续 1 分钟无法抓取 API。"}, "startsAt": now.Add(-5 * time.Minute)},
			{"status": "resolved", "fingerprint": "fp-p64-2", "labels": map[string]string{"alertname": "HighLatency", "severity": "warning", "instance": "api:8080"},
				"annotations": map[string]string{"summary": "API 延迟偏高", "description": "P95 延迟恢复"}, "startsAt": now.Add(-20 * time.Minute), "endsAt": now},
		},
	}
	// Auth: no / bad token → 401; header / Bearer token accepted.
	if status, _ := postAlert("", payload); status != http.StatusUnauthorized {
		t.Fatalf("alert webhook without token should be 401, got %d", status)
	}
	if status, _ := postAlert("wrong-token", payload); status != http.StatusUnauthorized {
		t.Fatalf("alert webhook with wrong token should be 401, got %d", status)
	}
	status, body := postAlert("p64-alert-secret", payload)
	if status != http.StatusOK {
		t.Fatalf("alert webhook: %d %s", status, body)
	}
	var alertResp struct {
		Received  int `json:"received"`
		Firing    int `json:"firing"`
		Resolved  int `json:"resolved"`
		Delivered int `json:"delivered"`
		Failed    int `json:"failed"`
		Skipped   int `json:"skipped"`
		Results   []struct {
			Fingerprint string `json:"fingerprint"`
			OK          bool   `json:"ok"`
			HTTPStatus  int    `json:"http_status"`
			Attempts    int    `json:"attempts"`
		} `json:"results"`
	}
	_ = json.Unmarshal(body, &alertResp)
	if alertResp.Received != 2 || alertResp.Firing != 1 || alertResp.Resolved != 1 || alertResp.Delivered != 2 || alertResp.Failed != 0 || alertResp.Skipped != 0 || len(alertResp.Results) != 2 {
		t.Fatalf("alert webhook counts wrong: %s", body)
	}
	if alertResp.Results[0].Fingerprint != "fp-p64-1" || !alertResp.Results[0].OK || alertResp.Results[0].HTTPStatus != 200 {
		t.Fatalf("alert result wrong: %+v", alertResp.Results[0])
	}
	requests, _ := sink.snapshot()
	if len(requests) != 2 {
		t.Fatalf("expected 2 feishu notifications, got %d", len(requests))
	}
	for i, req := range requests {
		if req.Parsed["msg_type"] != "text" {
			t.Fatalf("feishu payload %d should be msg_type=text: %+v", i, req.Parsed)
		}
	}
	content0, _ := requests[0].Parsed["content"].(map[string]any)
	text0, _ := content0["text"].(string)
	for _, want := range []string{"【告警通知】 ApiDown（严重）", "状态：告警中", "实例：api:8080", "任务：digital-twin-api", "摘要：数字孪生 API 不可用", "描述：Prometheus 连续 1 分钟无法抓取 API。", "Alertmanager：http://alertmanager:9093"} {
		if !strings.Contains(text0, want) {
			t.Fatalf("feishu firing text missing %q:\n%s", want, text0)
		}
	}
	content1, _ := requests[1].Parsed["content"].(map[string]any)
	text1, _ := content1["text"].(string)
	for _, want := range []string{"【告警恢复】 HighLatency（警告）", "状态：已恢复", "恢复："} {
		if !strings.Contains(text1, want) {
			t.Fatalf("feishu resolved text missing %q:\n%s", want, text1)
		}
	}

	// Notification log entries recorded (kind=alert).
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/notifications?limit=10", admin, nil)
	if status != http.StatusOK || strings.Count(string(body), `"kind":"alert"`) != 2 || !strings.Contains(string(body), "fp-p64-1") || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("alert notification log wrong: %d %.600s", status, body)
	}
	// Audit of webhook reception.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=alert.webhook&limit=5", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"delivered":2`) || !strings.Contains(string(body), "dtp") {
		t.Fatalf("alert.webhook audit missing: %d %.400s", status, body)
	}

	// Generic JSON format + Bearer token variant.
	putNotify(map[string]any{
		"enabled": true, "webhook_url": sink.server.URL + "/notify", "format": "generic",
		"min_severity": "info", "timeout_seconds": 2, "max_attempts": 2, "backoff_seconds": 0, "silence_seconds": 0,
	})
	single := map[string]any{
		"receiver": "dtp-generic", "status": "firing",
		"alerts": []map[string]any{{"status": "firing", "fingerprint": "fp-p64-3", "labels": map[string]string{"alertname": "BusLagHigh", "severity": "warning", "instance": "api:8080"}, "annotations": map[string]string{"summary": "事件总线积压"}, "startsAt": now}},
	}
	encoded, _ := json.Marshal(single)
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/alerts/alertmanager", bytes.NewReader(encoded))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer p64-alert-secret")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("generic alert post: %v", err)
	}
	genericBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(genericBody), `"delivered":1`) {
		t.Fatalf("generic alert delivery: %d %s", resp.StatusCode, genericBody)
	}
	requests, _ = sink.snapshot()
	if len(requests) != 3 {
		t.Fatalf("expected 3 notifications, got %d", len(requests))
	}
	generic := requests[2].Parsed
	if generic["kind"] != "alert" || generic["source"] != "alertmanager" || generic["alertname"] != "BusLagHigh" || generic["status"] != "firing" || generic["fingerprint"] != "fp-p64-3" {
		t.Fatalf("generic alert payload wrong: %+v", generic)
	}
	if generic["text"] == nil || !strings.Contains(generic["text"].(string), "【告警通知】 BusLagHigh") {
		t.Fatalf("generic alert text missing: %+v", generic)
	}

	// Failing webhook: retries + failed count + error in log.
	failing := newP63Sink(t, 1000)
	putNotify(map[string]any{
		"enabled": true, "webhook_url": failing.server.URL + "/down", "format": "feishu",
		"min_severity": "warn", "timeout_seconds": 2, "max_attempts": 2, "backoff_seconds": 0, "silence_seconds": 0,
	})
	status, body = postAlert("p64-alert-secret", single)
	if status != http.StatusOK || !strings.Contains(string(body), `"delivered":0`) || !strings.Contains(string(body), `"failed":1`) || !strings.Contains(string(body), `"attempts":2`) {
		t.Fatalf("failing alert delivery wrong: %d %s", status, body)
	}
	if _, hits := failing.snapshot(); hits != 2 {
		t.Fatalf("failing alert sink hits = %d want 2", hits)
	}

	// Notifications disabled → skipped, no HTTP call.
	putNotify(map[string]any{
		"enabled": false, "webhook_url": "", "format": "feishu",
		"min_severity": "warn", "timeout_seconds": 2, "max_attempts": 2, "backoff_seconds": 0, "silence_seconds": 0,
	})
	before, _ := sink.snapshot()
	status, body = postAlert("p64-alert-secret", single)
	if status != http.StatusOK || !strings.Contains(string(body), `"skipped":1`) || !strings.Contains(string(body), `"delivered":0`) {
		t.Fatalf("skipped alert delivery wrong: %d %s", status, body)
	}
	after, _ := sink.snapshot()
	if len(after) != len(before) {
		t.Fatal("disabled notifications must not call the webhook")
	}

	// Invalid payloads.
	if status, _ := postAlert("p64-alert-secret", map[string]any{}); status != http.StatusBadRequest {
		t.Fatalf("empty alerts should be 400, got %d", status)
	}
	if status, _ := postAlert("p64-alert-secret", map[string]any{"alerts": []any{}}); status != http.StatusBadRequest {
		t.Fatalf("alerts=[] should be 400, got %d", status)
	}
	req, _ = http.NewRequest(http.MethodPost, ts.URL+"/api/alerts/alertmanager", strings.NewReader("{bad json"))
	req.Header.Set("X-Alert-Token", "p64-alert-secret")
	resp, _ = http.DefaultClient.Do(req)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed alert payload should be 400, got %d", resp.StatusCode)
	}
	_ = resp.Body.Close()
}

func TestRequestLogging(t *testing.T) {
	ts, _, server := newP63Server(t)
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	server.SetLogger(logger)
	t.Cleanup(func() { server.SetLogger(nil) })

	// Health request with a caller-supplied request id.
	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/health", nil)
	req.Header.Set("X-Request-ID", "req-p64-test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("health: %v", err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("X-Request-ID") != "req-p64-test" {
		t.Fatalf("X-Request-ID not echoed: %q", resp.Header.Get("X-Request-ID"))
	}
	findLog := func() []map[string]any {
		var out []map[string]any
		for _, line := range strings.Split(buf.String(), "\n") {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			var entry map[string]any
			if json.Unmarshal([]byte(line), &entry) == nil {
				out = append(out, entry)
			}
		}
		return out
	}
	entries := findLog()
	var health map[string]any
	for _, entry := range entries {
		if entry["msg"] == "http_request" && entry["path"] == "/api/health" {
			health = entry
		}
	}
	if health == nil {
		t.Fatalf("no http_request log for /api/health: %s", buf.String())
	}
	if health["method"] != "GET" || health["status"].(float64) != 200 || health["request_id"] != "req-p64-test" || health["tenant"] != "default" || health["levels"] != nil {
		t.Fatalf("health log fields wrong: %+v", health)
	}
	if health["duration_ms"] == nil || health["bytes"].(float64) <= 0 || health["level"] != "DEBUG" {
		t.Fatalf("health log metrics/level wrong: %+v", health)
	}

	// Authenticated request logs actor + generated request id.
	admin := login(t, ts, "admin", "Admin@123456")
	status, _ := authorized(t, http.MethodGet, ts.URL+"/api/events?limit=1", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("events request: %d", status)
	}
	var eventLog map[string]any
	for _, entry := range findLog() {
		if entry["msg"] == "http_request" && entry["path"] == "/api/events" {
			eventLog = entry
		}
	}
	if eventLog == nil || eventLog["user"] != "admin" || eventLog["tenant"] != "default" || eventLog["status"].(float64) != 200 || eventLog["level"] != "INFO" {
		t.Fatalf("authenticated request log wrong: %+v", eventLog)
	}
	if rid, _ := eventLog["request_id"].(string); !strings.HasPrefix(rid, "req_") {
		t.Fatalf("generated request id wrong: %v", eventLog["request_id"])
	}

	// OAuth open API request logs the client id as actor.
	client := p63CreateClient(t, ts, admin, "P64 日志验证", []string{"events:read"})
	token := p63IssueToken(t, ts, client, "events:read")
	status, _ = p63Open(t, ts, token, http.MethodGet, "/api/open/v1/events?limit=1", nil)
	if status != http.StatusOK {
		t.Fatalf("open events: %d", status)
	}
	var openLog map[string]any
	for _, entry := range findLog() {
		if entry["msg"] == "http_request" && entry["path"] == "/api/open/v1/events" {
			openLog = entry
		}
	}
	if openLog == nil || openLog["user"] != "oauth:"+client.ClientID {
		t.Fatalf("open API request log wrong: %+v", openLog)
	}
}
