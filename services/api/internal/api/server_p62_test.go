package api_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"strings"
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

func newP62Server(t *testing.T) (*httptest.Server, *store.Memory, *api.Server) {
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

// ---- tiny xlsx reader (inline strings only, as produced by internal/xlsx) ----

type parsedXLSX struct {
	Names []string
	Rows  map[string][][]string
}

func colIndexFromRef(ref string) int {
	n := 0
	for _, ch := range ref {
		if ch >= 'A' && ch <= 'Z' {
			n = n*26 + int(ch-'A'+1)
		} else {
			break
		}
	}
	return n - 1
}

func parseXLSX(t *testing.T, data []byte) parsedXLSX {
	t.Helper()
	if len(data) < 4 || string(data[:2]) != "PK" {
		t.Fatalf("not a zip/xlsx payload (%d bytes)", len(data))
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("open xlsx zip: %v", err)
	}
	files := map[string][]byte{}
	for _, file := range zr.File {
		rc, openErr := file.Open()
		if openErr != nil {
			t.Fatalf("open %s: %v", file.Name, openErr)
		}
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(rc)
		_ = rc.Close()
		files[file.Name] = buf.Bytes()
	}
	var wb struct {
		Sheets []struct {
			Name string `xml:"name,attr"`
		} `xml:"sheets>sheet"`
	}
	if err := xml.Unmarshal(files["xl/workbook.xml"], &wb); err != nil {
		t.Fatalf("parse workbook.xml: %v", err)
	}
	out := parsedXLSX{Rows: map[string][][]string{}}
	for i, sheet := range wb.Sheets {
		out.Names = append(out.Names, sheet.Name)
		raw := files["xl/worksheets/sheet"+itoa(i+1)+".xml"]
		if raw == nil {
			t.Fatalf("missing worksheet %d", i+1)
		}
		var ws struct {
			Rows []struct {
				Cells []struct {
					Ref  string `xml:"r,attr"`
					Type string `xml:"t,attr"`
					V    string `xml:"v"`
					IS   struct {
						T string `xml:"t"`
					} `xml:"is"`
				} `xml:"c"`
			} `xml:"sheetData>row"`
		}
		if err := xml.Unmarshal(raw, &ws); err != nil {
			t.Fatalf("parse sheet %s: %v", sheet.Name, err)
		}
		grid := make([][]string, 0, len(ws.Rows))
		for _, row := range ws.Rows {
			cells := map[int]string{}
			maxCol := -1
			for _, cell := range row.Cells {
				value := cell.V
				if cell.Type == "inlineStr" {
					value = cell.IS.T
				}
				col := colIndexFromRef(cell.Ref)
				cells[col] = value
				if col > maxCol {
					maxCol = col
				}
			}
			line := make([]string, maxCol+1)
			for col, value := range cells {
				line[col] = value
			}
			grid = append(grid, line)
		}
		out.Rows[sheet.Name] = grid
	}
	return out
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	out := ""
	for v > 0 {
		out = string(rune('0'+v%10)) + out
		v /= 10
	}
	return out
}

func findRow(grid [][]string, col int, value string) []string {
	for _, row := range grid {
		if col < len(row) && row[col] == value {
			return row
		}
	}
	return nil
}

func p62Seed(t *testing.T, memory *store.Memory) {
	t.Helper()
	ctx := store.WithTenant(context.Background(), "default")
	now := time.Now().UTC().Truncate(time.Second)
	base := now.Add(-3 * time.Hour)
	closedAt := base.Add(12 * time.Minute)
	mk := func(id, cam, typ, sev string, conf float64, at time.Time, status string, attrs map[string]any) model.Event {
		camera, err := memory.GetCamera(ctx, cam)
		if err != nil {
			t.Fatalf("camera %s: %v", cam, err)
		}
		event := model.Event{ID: id, CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
			Type: typ, Severity: sev, Confidence: conf, OccurredAt: at, Status: status, Attributes: attrs}
		if status == "closed" {
			closed := at.Add(time.Duration(12) * time.Minute)
			event.ClosedAt = &closed
		}
		return event
	}
	events := []model.Event{
		mk("evt_r_person", "cam_001", "person", "info", 0.9, base, "new", map[string]any{"color": "red"}),
		mk("evt_r_vehicle", "cam_001", "vehicle", "info", 0.8, base.Add(5*time.Minute), "acked", nil),
		mk("evt_r_intrusion", "cam_002", "intrusion", "warn", 0.85, base.Add(10*time.Minute), "closed", nil),
		mk("evt_r_smoke", "cam_006", "smoke", "critical", 0.95, base.Add(15*time.Minute), "closed", map[string]any{"zone": "east"}),
		mk("evt_r_nohelmet", "cam_003", "no_helmet", "warn", 0.7, base.Add(20*time.Minute), "new", nil),
		mk("evt_r_person2", "cam_005", "person", "info", 0.6, base.Add(25*time.Minute), "closed", nil),
	}
	// Escalate the smoke event to exercise the safety penalty.
	escalated := base.Add(20 * time.Minute)
	events[3].EscalatedAt = &escalated
	// An event outside the 24h window must not be exported.
	outside := mk("evt_r_old", "cam_001", "person", "info", 0.9, now.Add(-10*24*time.Hour), "new", nil)
	_ = closedAt
	if err := memory.CreateEvents(ctx, append(events, outside)); err != nil {
		t.Fatalf("seed events: %v", err)
	}
	// Maintenance: cam_001 overdue + warranty expired.
	if err := memory.UpsertCameraMaintenance(ctx, model.CameraMaintenance{
		CameraID: "cam_001", CameraType: "ptz", WarrantyUntil: ptrTime(now.Add(-3 * 24 * time.Hour)),
		LastMaintenanceAt: ptrTime(now.Add(-60 * 24 * time.Hour)), MaintenanceIntervalDays: 30,
	}); err != nil {
		t.Fatalf("seed maintenance: %v", err)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func p62Range() string {
	now := time.Now().UTC()
	return "&from=" + now.Add(-24*time.Hour).Format(time.RFC3339) + "&to=" + now.Add(time.Minute).Format(time.RFC3339)
}

func TestReportExportTypesAndContent(t *testing.T) {
	ts, memory, _ := newP62Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	operator := login(t, ts, "operator", "Operator@123")
	p62Seed(t, memory)

	// Catalog is readable by everyone.
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/reports/catalog", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"default_days":7`) || strings.Count(string(body), `"type":`) < 7 {
		t.Fatalf("catalog: %d %s", status, body)
	}
	if status, _ = doRawJSON(t, http.MethodGet, ts.URL+"/api/reports/catalog", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated catalog should be 401, got %d", status)
	}

	export := func(token, reportType string) (int, []byte, http.Header) {
		req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/reports/xlsx?type="+reportType+p62Range(), nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("export %s: %v", reportType, err)
		}
		defer resp.Body.Close()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return resp.StatusCode, buf.Bytes(), resp.Header
	}

	// ---- events ----
	status, data, header := export(admin, "events")
	if status != http.StatusOK {
		t.Fatalf("events export: %d", status)
	}
	if ct := header.Get("Content-Type"); ct != "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet" {
		t.Fatalf("content type: %s", ct)
	}
	if cd := header.Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, ".xlsx") {
		t.Fatalf("content disposition: %s", cd)
	}
	wb := parseXLSX(t, data)
	if strings.Join(wb.Names, ",") != "说明,事件明细,事件汇总" {
		t.Fatalf("events sheet names: %v", wb.Names)
	}
	detail := wb.Rows["事件明细"]
	if len(detail) != 7 { // header + 6 events in window
		t.Fatalf("event detail rows: %d", len(detail))
	}
	headerRow := detail[0]
	if headerRow[0] != "事件ID" || headerRow[4] != "事件类型" || headerRow[11] != "属性" {
		t.Fatalf("event header wrong: %v", headerRow)
	}
	// Sorted occurred asc: first row is evt_r_person (with attributes), last evt_r_person2.
	if detail[1][0] != "evt_r_person" || detail[1][11] != "color=red" || detail[6][0] != "evt_r_person2" {
		t.Fatalf("event order/attrs wrong: first=%v last=%v", detail[1], detail[6])
	}
	intrusion := findRow(detail, 0, "evt_r_intrusion")
	if intrusion == nil || intrusion[7] != "closed" || intrusion[9] == "" {
		t.Fatalf("intrusion row wrong: %v", intrusion)
	}
	// Outside-window event must be excluded.
	if findRow(detail, 0, "evt_r_old") != nil {
		t.Fatal("old event leaked into report")
	}
	summary := wb.Rows["事件汇总"]
	if findRow(summary, 0, "合计") == nil {
		t.Fatalf("summary total row missing: %v", summary)
	}
	personTotal := findRow(summary, 1, "person")
	if personTotal == nil || personTotal[2] != "2" {
		t.Fatalf("summary person count wrong: %v", personTotal)
	}
	// 说明 sheet has 事件总数 = 6.
	notes := wb.Rows["说明"]
	totalRow := findRow(notes, 0, "事件总数")
	if totalRow == nil || totalRow[1] != "6" {
		t.Fatalf("notes total wrong: %v", totalRow)
	}

	// ---- people / vehicles ----
	_, pdata, _ := export(admin, "people")
	pwb := parseXLSX(t, pdata)
	if strings.Join(pwb.Names, ",") != "说明,人流汇总,人流日趋势,人流分时" {
		t.Fatalf("people sheet names: %v", pwb.Names)
	}
	if row := findRow(pwb.Rows["人流汇总"], 0, "合计"); row == nil || row[3] != "2" {
		t.Fatalf("people total wrong: %v", row)
	}
	if row := findRow(pwb.Rows["人流汇总"], 0, "CAM-001"); row == nil || row[3] != "1" {
		t.Fatalf("people cam_001 wrong: %v", row)
	}
	if len(pwb.Rows["人流分时"]) != 25 { // header + 24 hours
		t.Fatalf("people hourly rows: %d", len(pwb.Rows["人流分时"]))
	}
	// header + 1-2 local days: the seeded events are 3h..2h35m ago, so when the
	// test runs shortly after local midnight the range spans two calendar days.
	if daily := len(pwb.Rows["人流日趋势"]); daily < 2 || daily > 3 {
		t.Fatalf("people daily rows: %d", daily)
	}
	_, vdata, _ := export(admin, "vehicles")
	vwb := parseXLSX(t, vdata)
	if row := findRow(vwb.Rows["车辆汇总"], 0, "合计"); row == nil || row[3] != "1" {
		t.Fatalf("vehicle total wrong: %v", row)
	}

	// ---- violations ----
	_, viodata, _ := export(admin, "violations")
	viowb := parseXLSX(t, viodata)
	if strings.Join(viowb.Names, ",") != "说明,违规汇总,违规明细" {
		t.Fatalf("violations sheet names: %v", viowb.Names)
	}
	if len(viowb.Rows["违规明细"]) != 4 { // header + intrusion + smoke + no_helmet
		t.Fatalf("violation detail rows: %d", len(viowb.Rows["违规明细"]))
	}
	if row := findRow(viowb.Rows["违规汇总"], 1, "全部"); row == nil || row[2] != "3" || row[3] != "2" {
		t.Fatalf("violation total wrong: %v", row)
	}

	// ---- safety ----
	_, sdata, _ := export(admin, "safety")
	swb := parseXLSX(t, sdata)
	if strings.Join(swb.Names, ",") != "说明,安全考核,区域安全考核" {
		t.Fatalf("safety sheet names: %v", swb.Names)
	}
	safety := swb.Rows["安全考核"]
	if len(safety) != 7 { // header + 6 cameras
		t.Fatalf("safety rows: %d", len(safety))
	}
	scoreOf := func(cameraID string) string {
		row := findRow(safety, 1, cameraID)
		if row == nil {
			t.Fatalf("camera %s missing from safety sheet", cameraID)
		}
		return row[4]
	}
	// cam_001: 2 info events (one closed, one acked) → 100 - 1 - 20 = 79
	// cam_002: 1 warn closed → 100 - 2 = 98
	// cam_003: 1 warn new → 100 - 2 - 20 = 78
	// cam_004: no events → 100
	// cam_005: 1 info closed → 100 - 0.5 = 99.5
	// cam_006: 1 critical closed + escalated → 100 - 6 - 1 = 93
	wantScores := map[string]string{"cam_001": "79", "cam_002": "98", "cam_003": "78", "cam_004": "100", "cam_005": "99.5", "cam_006": "93"}
	for camera, want := range wantScores {
		if got := scoreOf(camera); got != want {
			t.Fatalf("safety score %s = %s want %s", camera, got, want)
		}
	}
	if safety[1][1] != "cam_004" || safety[1][0] != "1" {
		t.Fatalf("safety rank order should be by score desc: %v", safety[1])
	}
	// Area sheet: area_building_a has cam_002 (98) + cam_003 (78) → 2 events(1 warn closed,1 warn new).
	areaRows := swb.Rows["区域安全考核"]
	if row := findRow(areaRows, 1, "1号楼"); row == nil || row[3] != "2" {
		t.Fatalf("area safety row wrong: %v", row)
	}

	// ---- devices ----
	// Prepare data: quality black check on cam_003 (failed + auto ticket), maintenance seeded cam_001.
	status, qbody := p61UploadQuality(t, ts, admin, "cam_003", "sample_black")
	if status != http.StatusOK {
		t.Fatalf("seed quality: %d %+v", status, qbody)
	}
	_, ddata, _ := export(admin, "devices")
	dwb := parseXLSX(t, ddata)
	if strings.Join(dwb.Names, ",") != "说明,设备考核" {
		t.Fatalf("devices sheet names: %v", dwb.Names)
	}
	devices := dwb.Rows["设备考核"]
	if len(devices) != 7 {
		t.Fatalf("device rows: %d", len(devices))
	}
	devScore := func(code string) string {
		row := findRow(devices, 1, code)
		if row == nil {
			t.Fatalf("camera %s missing from device sheet", code)
		}
		return row[6]
	}
	// cam_003: online + failed latest(-20) + one open ticket(-3) = 77
	if got := devScore("CAM-003"); got != "77" {
		t.Fatalf("CAM-003 device score = %s want 77", got)
	}
	// cam_004: degraded(-10) + no quality check(-5) = 85
	if got := devScore("CAM-004"); got != "85" {
		t.Fatalf("CAM-004 device score = %s want 85", got)
	}
	// cam_001: online + no check(-5) + maintenance overdue(-10) + warranty expired(-5) = 80
	if got := devScore("CAM-001"); got != "80" {
		t.Fatalf("CAM-001 device score = %s want 80", got)
	}
	// Healthy cameras without checks: 95.
	if got := devScore("CAM-002"); got != "95" {
		t.Fatalf("CAM-002 device score = %s want 95", got)
	}

	// ---- all ----
	_, adata, _ := export(admin, "all")
	awb := parseXLSX(t, adata)
	if len(awb.Names) != 14 || awb.Names[0] != "说明" || awb.Names[13] != "设备考核" {
		t.Fatalf("all sheet names wrong (%d): %v", len(awb.Names), awb.Names)
	}
	if len(awb.Rows["事件明细"]) != 7 || len(awb.Rows["设备考核"]) != 7 {
		t.Fatalf("all workbook content incomplete")
	}

	// ---- operator scoping: cam_001, cam_005, cam_006 only ----
	_, odata, _ := export(operator, "events")
	owb := parseXLSX(t, odata)
	operatorEvents := owb.Rows["事件明细"]
	// cam_001: person + vehicle; cam_005: person2; cam_006: smoke → 4 events
	if len(operatorEvents) != 5 {
		t.Fatalf("operator event rows = %d want 5 (header+4)", len(operatorEvents))
	}
	for _, row := range operatorEvents[1:] {
		if row[2] != "CAM-001" && row[2] != "CAM-005" && row[2] != "CAM-006" {
			t.Fatalf("operator report leaked camera: %v", row)
		}
	}
	_, odev, _ := export(operator, "devices")
	odwb := parseXLSX(t, odev)
	if len(odwb.Rows["设备考核"]) != 4 { // header + 3 cameras
		t.Fatalf("operator device rows = %d want 4", len(odwb.Rows["设备考核"]))
	}
	// Viewer sees all 6 events.
	_, wdata, _ := export(viewer, "events")
	if len(parseXLSX(t, wdata).Rows["事件明细"]) != 7 {
		t.Fatalf("viewer events rows should be 7")
	}

	// ---- invalid queries ----
	bad := []string{
		"type=ufo", "from=bad", "to=bad",
		"from=2026-12-28T00:00:00Z&to=2026-12-27T00:00:00Z",
		"from=2024-01-01T00:00:00Z&to=2026-12-28T00:00:00Z",
	}
	for _, query := range bad {
		if status, resp := authorized(t, http.MethodGet, ts.URL+"/api/reports/xlsx?"+query, admin, nil); status != http.StatusBadRequest {
			t.Fatalf("bad report query %q should be 400, got %d: %s", query, status, resp)
		}
	}
	if status, _ = doRawJSON(t, http.MethodGet, ts.URL+"/api/reports/xlsx?type=events", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated export should be 401, got %d", status)
	}
	// Audit.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=report.export&limit=50", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "report.export") || !strings.Contains(string(body), `"devices"`) {
		t.Fatalf("report.export audit missing: %d %.400s", status, body)
	}
}

func TestReportScheduleAndDelivery(t *testing.T) {
	ts, memory, _ := newP62Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	p62Seed(t, memory)
	sink := newWebhookSink(t)

	// Permission gates & default schedule.
	if status, _ := authorized(t, http.MethodGet, ts.URL+"/api/reports/schedule", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer schedule GET should be 403, got %d", status)
	}
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/reports/schedule", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"enabled":false`) || !strings.Contains(string(body), `"frequency":"weekly"`) {
		t.Fatalf("default schedule: %d %s", status, body)
	}

	// Validation errors.
	for i, bad := range []map[string]any{
		{"enabled": true, "frequency": "daily", "weekday": 1, "hour": 9, "minute": 0},
		{"enabled": true, "frequency": "weekly", "weekday": 0, "hour": 9, "minute": 0},
		{"enabled": true, "frequency": "weekly", "weekday": 8, "hour": 9, "minute": 0},
		{"enabled": true, "frequency": "monthly", "day_of_month": 0, "hour": 9, "minute": 0},
		{"enabled": true, "frequency": "monthly", "day_of_month": 31, "hour": 9, "minute": 0},
		{"enabled": true, "frequency": "weekly", "weekday": 1, "hour": 24, "minute": 0},
		{"enabled": true, "frequency": "weekly", "weekday": 1, "hour": 9, "minute": 60},
		{"enabled": true, "frequency": "weekly", "weekday": 1, "hour": 9, "minute": 0, "format": "pdf"},
		{"enabled": true, "frequency": "weekly", "weekday": 1, "hour": 9, "minute": 0, "webhook_url": "ftp://x"},
	} {
		if status, resp := authorized(t, http.MethodPut, ts.URL+"/api/reports/schedule", admin, bad); status != http.StatusBadRequest {
			t.Fatalf("bad schedule %d should be 400, got %d: %s", i, status, resp)
		}
	}
	if status, _ := authorized(t, http.MethodPut, ts.URL+"/api/reports/schedule", viewer, map[string]any{"enabled": false, "frequency": "weekly", "weekday": 1, "hour": 9, "minute": 0}); status != http.StatusForbidden {
		t.Fatalf("viewer schedule PUT should be 403, got %d", status)
	}

	// Save a valid weekly schedule pointing at the test webhook.
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/reports/schedule", admin, map[string]any{
		"enabled": true, "frequency": "weekly", "weekday": 1, "hour": 9, "minute": 0,
		"format": "generic", "webhook_url": sink.server.URL + "/report",
	})
	if status != http.StatusOK {
		t.Fatalf("put schedule: %d %s", status, body)
	}
	var saved struct {
		Item model.ReportSchedule `json:"item"`
	}
	_ = json.Unmarshal(body, &saved)
	if !saved.Item.Enabled || saved.Item.NextRunAt == nil || saved.Item.LastRunAt == nil {
		t.Fatalf("saved schedule missing next/last run: %+v", saved.Item)
	}
	if !saved.Item.NextRunAt.After(time.Now().UTC()) {
		t.Fatalf("next_run_at should be in the future: %v", saved.Item.NextRunAt)
	}
	// GET returns the same + next_run_at.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/reports/schedule", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"next_run_at"`) {
		t.Fatalf("get schedule: %d %s", status, body)
	}

	// Manual run (weekly): generates the "all" workbook and delivers it.
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/reports/schedule/run", admin, map[string]any{"frequency": "weekly"})
	if status != http.StatusOK {
		t.Fatalf("manual weekly run: %d %s", status, body)
	}
	var runResp struct {
		Run model.ReportRun `json:"run"`
	}
	if err := json.Unmarshal(body, &runResp); err != nil {
		t.Fatalf("decode run: %v", err)
	}
	weekly := runResp.Run
	if weekly.ID == "" || weekly.ReportType != "weekly" || weekly.Title != "周报" || weekly.Status != "sent" || weekly.HTTPStatus != 200 {
		t.Fatalf("weekly run wrong: %+v", weekly)
	}
	if weekly.SizeBytes <= 0 || weekly.Filename == "" || !strings.HasSuffix(weekly.Filename, ".xlsx") || !weekly.HasFile {
		t.Fatalf("weekly run file metadata wrong: %+v", weekly)
	}
	if span := weekly.PeriodTo.Sub(weekly.PeriodFrom); span < 7*24*time.Hour-2*time.Second || span > 7*24*time.Hour+2*time.Second {
		t.Fatalf("weekly period should be ~7 days, got %v", span)
	}
	if weekly.Summary["events_total"] != float64(6) || weekly.Summary["closed"] != float64(3) || weekly.Summary["critical"] != float64(1) {
		t.Fatalf("weekly summary wrong: %+v", weekly.Summary)
	}
	requests := sink.snapshot()
	if len(requests) != 1 {
		t.Fatalf("expected 1 webhook delivery, got %d", len(requests))
	}
	payload := requests[0].Body
	if payload["kind"] != "report" || payload["report_type"] != "weekly" || payload["filename"] != weekly.Filename {
		t.Fatalf("generic report payload wrong: %+v", payload)
	}
	if payload["download_url"] != "/api/reports/runs/"+weekly.ID+"/xlsx" {
		t.Fatalf("payload download_url wrong: %v", payload["download_url"])
	}
	rawB64, ok := payload["report_base64"].(string)
	if !ok || rawB64 == "" {
		t.Fatalf("payload missing report_base64")
	}
	decoded, err := base64.StdEncoding.DecodeString(rawB64)
	if err != nil || len(decoded) != weekly.SizeBytes {
		t.Fatalf("report_base64 wrong: err=%v len=%d want=%d", err, len(decoded), weekly.SizeBytes)
	}
	delivered := parseXLSX(t, decoded)
	if delivered.Names[0] != "说明" || len(delivered.Names) != 14 || len(delivered.Rows["安全考核"]) != 7 {
		t.Fatalf("delivered workbook content wrong: %v", delivered.Names)
	}

	// Runs list / detail / download (admin only).
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/reports/runs", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer runs should be 403, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/reports/runs?limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), weekly.ID) || strings.Contains(string(body), `"xlsx"`) {
		t.Fatalf("runs list wrong: %d %.400s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/reports/runs/"+weekly.ID, admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"has_file":true`) {
		t.Fatalf("run detail: %d %s", status, body)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/reports/runs/rpt_missing/xlsx", admin, nil); status != http.StatusNotFound {
		t.Fatalf("missing run xlsx should be 404, got %d", status)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/reports/runs/"+weekly.ID+"/xlsx", viewer, nil); status != http.StatusForbidden {
		t.Fatalf("viewer run download should be 403, got %d", status)
	}
	status, xlsxBytes := authorized(t, http.MethodGet, ts.URL+"/api/reports/runs/"+weekly.ID+"/xlsx", admin, nil)
	if status != http.StatusOK || len(xlsxBytes) != weekly.SizeBytes {
		t.Fatalf("run xlsx download: %d len=%d want=%d", status, len(xlsxBytes), weekly.SizeBytes)
	}
	if wb := parseXLSX(t, xlsxBytes); len(wb.Names) != 14 {
		t.Fatalf("downloaded xlsx invalid: %v", wb.Names)
	}

	// Monthly + feishu: message payload (no base64).
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/reports/schedule", admin, map[string]any{
		"enabled": true, "frequency": "monthly", "day_of_month": 1, "hour": 8, "minute": 30,
		"format": "feishu", "webhook_url": sink.server.URL + "/feishu",
	})
	if status != http.StatusOK {
		t.Fatalf("put feishu schedule: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/reports/schedule/run", admin, map[string]any{"frequency": "monthly"})
	if status != http.StatusOK {
		t.Fatalf("monthly run: %d %s", status, body)
	}
	var monthlyResp struct {
		Run model.ReportRun `json:"run"`
	}
	_ = json.Unmarshal(body, &monthlyResp)
	monthly := monthlyResp.Run
	if monthly.ReportType != "monthly" || monthly.Title != "月报" || monthly.Format != "feishu" || monthly.Status != "sent" {
		t.Fatalf("monthly run wrong: %+v", monthly)
	}
	if span := monthly.PeriodTo.Sub(monthly.PeriodFrom); span < 30*24*time.Hour-2*time.Second || span > 30*24*time.Hour+2*time.Second {
		t.Fatalf("monthly period should be ~30 days, got %v", span)
	}
	requests = sink.snapshot()
	if len(requests) != 2 {
		t.Fatalf("expected 2 deliveries, got %d", len(requests))
	}
	feishu := requests[1].Body
	if feishu["msg_type"] != "text" {
		t.Fatalf("feishu payload wrong: %+v", feishu)
	}
	content, _ := feishu["content"].(map[string]any)
	text, _ := content["text"].(string)
	if !strings.Contains(text, "[月报]") || !strings.Contains(text, "完整报表") || !strings.Contains(text, "/api/reports/runs/"+monthly.ID+"/xlsx") {
		t.Fatalf("feishu text wrong: %q", text)
	}

	// Custom from/to respected.
	from := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339)
	to := time.Now().UTC().Format(time.RFC3339)
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/reports/schedule/run", admin, map[string]any{"frequency": "weekly", "from": from, "to": to})
	if status != http.StatusOK || !strings.Contains(string(body), `"status":"sent"`) {
		t.Fatalf("custom window run: %d %.300s", status, body)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/reports/schedule/run", admin, map[string]any{"frequency": "weekly", "from": from}); status != http.StatusBadRequest {
		t.Fatalf("from without to should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/reports/schedule/run", admin, map[string]any{"frequency": "daily"}); status != http.StatusBadRequest {
		t.Fatalf("bad frequency should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodPost, ts.URL+"/api/reports/schedule/run", viewer, map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("viewer manual run should be 403, got %d", status)
	}

	// Failing webhook → run failed with details.
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "report sink down", http.StatusInternalServerError)
	}))
	defer failing.Close()
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/reports/schedule", admin, map[string]any{
		"enabled": true, "frequency": "weekly", "weekday": 1, "hour": 9, "minute": 0,
		"format": "generic", "webhook_url": failing.URL,
	})
	if status != http.StatusOK {
		t.Fatalf("put failing schedule: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/reports/schedule/run", admin, map[string]any{"frequency": "weekly"})
	if status != http.StatusOK {
		t.Fatalf("run with failing webhook: %d %s", status, body)
	}
	var failedResp struct {
		Run model.ReportRun `json:"run"`
	}
	_ = json.Unmarshal(body, &failedResp)
	if failedResp.Run.Status != "failed" || failedResp.Run.HTTPStatus != 500 || !strings.Contains(failedResp.Run.Error, "500") || !failedResp.Run.HasFile {
		t.Fatalf("failed delivery run wrong: %+v", failedResp.Run)
	}

	// No webhook configured anywhere → run is still generated & stored, status skipped.
	status, body = authorized(t, http.MethodPut, ts.URL+"/api/reports/schedule", admin, map[string]any{
		"enabled": false, "frequency": "weekly", "weekday": 1, "hour": 9, "minute": 0, "format": "generic", "webhook_url": "",
	})
	if status != http.StatusOK {
		t.Fatalf("put no-webhook schedule: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/reports/schedule/run", admin, map[string]any{"frequency": "weekly"})
	if status != http.StatusOK {
		t.Fatalf("skipped run: %d %s", status, body)
	}
	var skippedResp struct {
		Run model.ReportRun `json:"run"`
	}
	_ = json.Unmarshal(body, &skippedResp)
	if skippedResp.Run.Status != "skipped" || skippedResp.Run.Error == "" || !skippedResp.Run.HasFile {
		t.Fatalf("skipped delivery wrong: %+v", skippedResp.Run)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=report.run&limit=20", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), weekly.ID) {
		t.Fatalf("report.run audit missing: %d %.400s", status, body)
	}
}

func TestReportSchedulerDueRuns(t *testing.T) {
	ts, memory, server := newP62Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	p62Seed(t, memory)
	sink := newWebhookSink(t)

	// Enabled weekly schedule (Monday 09:00) pointing at the sink.
	status, body := authorized(t, http.MethodPut, ts.URL+"/api/reports/schedule", admin, map[string]any{
		"enabled": true, "frequency": "weekly", "weekday": 1, "hour": 9, "minute": 0,
		"format": "generic", "webhook_url": sink.server.URL + "/scheduled",
	})
	if status != http.StatusOK {
		t.Fatalf("put schedule: %d %s", status, body)
	}
	ctx := store.WithTenant(context.Background(), "default")

	// Not due yet (last_run_at = now → next run in the future).
	if runs := server.RunDueReportSchedules(context.Background(), time.Now().UTC()); runs != 0 {
		t.Fatalf("no report should be due right after enabling, got %d", runs)
	}

	// Backdate last_run_at by 14 days so the next Monday 09:00 occurrence is in
	// the past → the scheduler must run the report exactly once.
	raw, ok, err := memory.GetSetting(ctx, "report_schedule")
	if err != nil || !ok {
		t.Fatalf("load schedule setting: ok=%v err=%v", ok, err)
	}
	var schedule model.ReportSchedule
	if err := json.Unmarshal(raw, &schedule); err != nil {
		t.Fatalf("decode schedule: %v", err)
	}
	backdated := time.Now().UTC().Add(-14 * 24 * time.Hour)
	schedule.LastRunAt = &backdated
	updated, _ := json.Marshal(schedule)
	if err := memory.SetSetting(ctx, "report_schedule", updated); err != nil {
		t.Fatalf("backdate schedule: %v", err)
	}
	now := time.Now().UTC()
	if runs := server.RunDueReportSchedules(context.Background(), now); runs != 1 {
		t.Fatalf("expected exactly 1 due report run, got %d", runs)
	}
	// A second tick in the same period must not create another run.
	if runs := server.RunDueReportSchedules(context.Background(), now.Add(time.Minute)); runs != 0 {
		t.Fatalf("second tick should not rerun, got %d", runs)
	}
	// The generated run exists and was delivered, triggered_by=schedule.
	runs, err := memory.ListReportRuns(ctx, 10)
	if err != nil || len(runs) != 1 {
		t.Fatalf("scheduled runs: %v err=%v", runs, err)
	}
	run := runs[0]
	if run.TriggeredBy != "schedule" || run.Actor != "system" || run.Status != "sent" || run.ReportType != "weekly" || !run.HasFile {
		t.Fatalf("scheduled run wrong: %+v", run)
	}
	if len(sink.snapshot()) != 1 {
		t.Fatalf("scheduler should deliver once, got %d deliveries", len(sink.snapshot()))
	}
	// last_run_at is updated so next_run_at moves to the future.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/reports/schedule", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("get schedule after tick: %d", status)
	}
	var scheduleResp struct {
		Item model.ReportSchedule `json:"item"`
	}
	_ = json.Unmarshal(body, &scheduleResp)
	if scheduleResp.Item.LastRunAt == nil || scheduleResp.Item.LastRunAt.Before(now.Add(-time.Minute)) {
		t.Fatalf("last_run_at not updated: %+v", scheduleResp.Item.LastRunAt)
	}
	if scheduleResp.Item.NextRunAt == nil || !scheduleResp.Item.NextRunAt.After(now) {
		t.Fatalf("next_run_at should be in the future after tick: %+v", scheduleResp.Item.NextRunAt)
	}
	// Disabled schedule never runs.
	status, _ = authorized(t, http.MethodPut, ts.URL+"/api/reports/schedule", admin, map[string]any{
		"enabled": false, "frequency": "weekly", "weekday": 1, "hour": 9, "minute": 0,
	})
	if status != http.StatusOK {
		t.Fatalf("disable schedule: %d", status)
	}
	if runs := server.RunDueReportSchedules(context.Background(), now.Add(72*time.Hour)); runs != 0 {
		t.Fatalf("disabled schedule should not run, got %d", runs)
	}
}
