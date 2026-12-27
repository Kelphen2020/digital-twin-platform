package api_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func newP60Server(t *testing.T) (*httptest.Server, *store.Memory) {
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

func seedP60Event(t *testing.T, memory *store.Memory, id, cameraID, eventType, severity string, confidence float64, at time.Time, attrs map[string]any) {
	t.Helper()
	ctx := store.WithTenant(context.Background(), "default")
	camera, err := memory.GetCamera(ctx, cameraID)
	if err != nil {
		t.Fatalf("get camera %s: %v", cameraID, err)
	}
	payload := map[string]any{"class": eventType, "confidence": confidence}
	if err := memory.CreateEvents(ctx, []model.Event{{
		ID: id, CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
		Type: eventType, Severity: severity, Confidence: confidence, OccurredAt: at, Status: "new",
		Payload: payload, Attributes: attrs,
	}}); err != nil {
		t.Fatalf("seed event %s: %v", id, err)
	}
}

func searchIDs(t *testing.T, ts *httptest.Server, token, rawQuery string) ([]string, map[string]any) {
	t.Helper()
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/search/events?"+rawQuery, token, nil)
	if status != http.StatusOK {
		t.Fatalf("search %q: HTTP %d %s", rawQuery, status, body)
	}
	var resp struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Total  int            `json:"total"`
		Facets map[string]any `json:"facets"`
	}
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode search: %v", err)
	}
	ids := make([]string, 0, len(resp.Items))
	for _, item := range resp.Items {
		ids = append(ids, item.ID)
	}
	resp.Facets["_total"] = float64(resp.Total)
	return ids, resp.Facets
}

func sameIDSet(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	counts := map[string]int{}
	for _, id := range got {
		counts[id]++
	}
	for _, id := range want {
		counts[id]--
	}
	for _, n := range counts {
		if n != 0 {
			return false
		}
	}
	return true
}

func TestEventSearchFiltersAndIngestAttributes(t *testing.T) {
	ts, memory := newP60Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	operator := login(t, ts, "operator", "Operator@123")
	now := time.Now().UTC().Truncate(time.Second)
	base := now.Add(-3 * time.Hour)

	seedP60Event(t, memory, "evt_s_person", "cam_001", "person", "info", 0.92, base, map[string]any{"color": "red", "helmet": "no"})
	seedP60Event(t, memory, "evt_s_truck", "cam_001", "vehicle", "info", 0.71, base.Add(time.Hour), map[string]any{"color": "blue", "vehicle_type": "truck", "plate": "京A12345"})
	seedP60Event(t, memory, "evt_s_intrusion", "cam_002", "intrusion", "warn", 0.80, base.Add(2*time.Hour), map[string]any{"color": "red"})
	seedP60Event(t, memory, "evt_s_smoke", "cam_006", "smoke", "critical", 0.85, base.Add(150*time.Minute), nil)
	seedP60Event(t, memory, "evt_s_nohelmet", "cam_003", "no_helmet", "warn", 0.65, base.Add(174*time.Minute), map[string]any{"color": "green"})

	// The default enabled classes exclude "other"; enable it for cam_001 so the
	// attribute-carrying ingest below is accepted.
	status, body := authorized(t, http.MethodPut, ts.URL+"/api/cameras/cam_001/rules", admin, map[string]any{
		"confidence_threshold": 0.6, "dedupe_seconds": 5,
		"enabled_classes": []string{"person", "vehicle", "intrusion", "smoke", "no_helmet", "other"}, "roi": nil,
	})
	if status != http.StatusOK {
		t.Fatalf("enable other class: %d %s", status, body)
	}
	// Ingest a detection carrying attributes + track_id → event stores both.
	ingest := map[string]any{
		"camera_code": "CAM-001",
		"detections": []map[string]any{{
			"class": "other", "confidence": 0.6, "bbox": []float64{0.4, 0.3, 0.5, 0.6},
			"track_id": "trk_ingest_60", "attributes": map[string]any{"color": "yellow", "vehicle_type": "forklift", "plate": "京B00001"},
		}},
	}
	status, body = doRawJSON(t, http.MethodPost, ts.URL+"/api/ingest/detections", "", ingest)
	if status != http.StatusAccepted {
		t.Fatalf("ingest: %d %s", status, body)
	}
	var ingestResp struct {
		Events []model.Event `json:"events"`
	}
	if err := json.Unmarshal(body, &ingestResp); err != nil || len(ingestResp.Events) != 1 {
		t.Fatalf("ingest decode: %v %s", err, body)
	}
	ingestEvent := ingestResp.Events[0]
	if ingestEvent.Attributes["plate"] != "京B00001" || ingestEvent.Attributes["color"] != "yellow" {
		t.Fatalf("ingested attributes missing: %+v", ingestEvent.Attributes)
	}
	if ingestEvent.Payload["track_id"] != "trk_ingest_60" {
		t.Fatalf("ingested track_id missing from payload: %+v", ingestEvent.Payload)
	}
	ingestID := ingestEvent.ID

	// Exact ID/attribute/type filters.
	ids, facets := searchIDs(t, ts, admin, "type=person")
	if !sameIDSet(ids, "evt_s_person") || facets["_total"].(float64) != 1 {
		t.Fatalf("type=person: %v %v", ids, facets["_total"])
	}
	ids, _ = searchIDs(t, ts, admin, "attr.color=red")
	if !sameIDSet(ids, "evt_s_person", "evt_s_intrusion") {
		t.Fatalf("attr.color=red: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "attr.color=red&type=person")
	if !sameIDSet(ids, "evt_s_person") {
		t.Fatalf("attr.color=red&type=person: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "attr.plate="+url.QueryEscape("京A12345"))
	if !sameIDSet(ids, "evt_s_truck") {
		t.Fatalf("attr.plate: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "q="+url.QueryEscape("京A12345"))
	if !sameIDSet(ids, "evt_s_truck") {
		t.Fatalf("q plate: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "q="+url.QueryEscape("forklift"))
	if !sameIDSet(ids, ingestID) {
		t.Fatalf("q attribute text: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "camera_id=cam_001")
	if !sameIDSet(ids, "evt_s_person", "evt_s_truck", ingestID) {
		t.Fatalf("camera_id: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "area_id=area_building_a")
	if !sameIDSet(ids, "evt_s_intrusion", "evt_s_nohelmet") {
		t.Fatalf("area_id: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "severity=warn")
	if !sameIDSet(ids, "evt_s_intrusion", "evt_s_nohelmet") {
		t.Fatalf("severity=warn: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "type=other")
	if !sameIDSet(ids, ingestID) {
		t.Fatalf("type=other: %v", ids)
	}

	// Time window: base+1h .. base+2h50m → truck, intrusion, smoke.
	from := url.QueryEscape(base.Add(time.Hour).Format(time.RFC3339))
	to := url.QueryEscape(base.Add(170 * time.Minute).Format(time.RFC3339))
	ids, _ = searchIDs(t, ts, admin, "from="+from+"&to="+to)
	if !sameIDSet(ids, "evt_s_truck", "evt_s_intrusion", "evt_s_smoke") {
		t.Fatalf("time window: %v", ids)
	}
	// Confidence bounds.
	ids, _ = searchIDs(t, ts, admin, "min_confidence=0.8")
	if !sameIDSet(ids, "evt_s_person", "evt_s_intrusion", "evt_s_smoke") {
		t.Fatalf("min_confidence: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "max_confidence=0.71")
	if !sameIDSet(ids, "evt_s_truck", "evt_s_nohelmet", ingestID) {
		t.Fatalf("max_confidence: %v", ids)
	}

	// Sorting and pagination + facets on the full match set.
	ids, _ = searchIDs(t, ts, admin, "sort=confidence_desc")
	if len(ids) != 6 || ids[0] != "evt_s_person" || ids[5] != ingestID {
		t.Fatalf("confidence_desc: %v", ids)
	}
	ids, _ = searchIDs(t, ts, admin, "sort=occurred_asc")
	if len(ids) != 6 || ids[0] != "evt_s_person" || ids[5] != ingestID {
		t.Fatalf("occurred_asc: %v", ids)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/search/events?limit=2&offset=1", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("paginated: %d %s", status, body)
	}
	var paged struct {
		Items  []model.Event `json:"items"`
		Total  int           `json:"total"`
		Limit  int           `json:"limit"`
		Offset int           `json:"offset"`
		Facets struct {
			Types      map[string]int            `json:"types"`
			Severities map[string]int            `json:"severities"`
			Attributes map[string]map[string]int `json:"attributes"`
			Cameras    []struct {
				ID    string `json:"id"`
				Count int    `json:"count"`
			} `json:"cameras"`
		} `json:"facets"`
	}
	if err := json.Unmarshal(body, &paged); err != nil {
		t.Fatalf("decode paged: %v", err)
	}
	if len(paged.Items) != 2 || paged.Total != 6 || paged.Limit != 2 || paged.Offset != 1 {
		t.Fatalf("pagination wrong: items=%d total=%d", len(paged.Items), paged.Total)
	}
	if paged.Facets.Types["person"] != 1 || paged.Facets.Types["vehicle"] != 1 || paged.Facets.Severities["warn"] != 2 ||
		paged.Facets.Attributes["color"]["red"] != 2 || paged.Facets.Attributes["color"]["yellow"] != 1 {
		t.Fatalf("facets wrong: %+v", paged.Facets)
	}
	camCounts := map[string]int{}
	for _, cam := range paged.Facets.Cameras {
		camCounts[cam.ID] = cam.Count
	}
	if camCounts["cam_001"] != 3 || camCounts["cam_006"] != 1 {
		t.Fatalf("camera facets wrong: %+v", camCounts)
	}
	// Offset beyond the end → empty page, total still reported.
	ids, _ = searchIDs(t, ts, admin, "offset=99")
	if len(ids) != 0 {
		t.Fatalf("offset past end should be empty: %v", ids)
	}

	// Viewer sees everything; operator is restricted to area_gate + area_parking
	// (cam_001, cam_006, cam_005) and cannot query an out-of-scope camera.
	ids, _ = searchIDs(t, ts, viewer, "")
	if len(ids) != 6 {
		t.Fatalf("viewer should see all 6: %v", ids)
	}
	ids, _ = searchIDs(t, ts, operator, "")
	if !sameIDSet(ids, "evt_s_person", "evt_s_truck", "evt_s_smoke", ingestID) {
		t.Fatalf("operator visibility wrong: %v", ids)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/search/events?camera_id=cam_002", operator, nil); status != http.StatusForbidden {
		t.Fatalf("operator out-of-scope search should be 403, got %d", status)
	}

	// Invalid queries → 400.
	badQueries := []string{
		"type=ufo", "severity=panic", "sort=random", "from=not-a-date", "to=bad-date",
		"from=2026-12-28T00:00:00Z&to=2026-12-27T00:00:00Z", "min_confidence=2", "max_confidence=-0.1",
		"min_confidence=0.9&max_confidence=0.2", "attr.color=", "attr.=red", "limit=0", "limit=201", "offset=-1",
	}
	for _, query := range badQueries {
		if status, resp := authorized(t, http.MethodGet, ts.URL+"/api/search/events?"+query, admin, nil); status != http.StatusBadRequest {
			t.Fatalf("query %q should be 400, got %d: %s", query, status, resp)
		}
	}
	// Unauthenticated → 401.
	if status, _ = doRawJSON(t, http.MethodGet, ts.URL+"/api/search/events", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated search should be 401, got %d", status)
	}
}

func p60PNG(t *testing.T, img image.Image) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func p60Stripes(w, h int, primary color.RGBA) image.Image {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if (x/5+y/5)%2 == 0 {
				img.SetRGBA(x, y, primary)
			} else {
				img.SetRGBA(x, y, color.RGBA{240, 240, 240, 255})
			}
		}
	}
	return img
}

func uploadP60Snapshot(t *testing.T, ts *httptest.Server, token, eventID, imageBase64 string) (int, []byte) {
	t.Helper()
	return authorized(t, http.MethodPost, ts.URL+"/api/events/"+eventID+"/snapshot", token, map[string]any{"image_base64": imageBase64})
}

func TestSnapshotsSimilarityAndSearchFlag(t *testing.T) {
	ts, memory := newP60Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	operator := login(t, ts, "operator", "Operator@123")
	now := time.Now().UTC()
	base := now.Add(-2 * time.Hour)
	seedP60Event(t, memory, "evt_img_red_a", "cam_001", "person", "info", 0.9, base, map[string]any{"color": "red"})
	seedP60Event(t, memory, "evt_img_blue_b", "cam_001", "person", "info", 0.9, base.Add(time.Minute), map[string]any{"color": "blue"})
	seedP60Event(t, memory, "evt_img_red_c", "cam_002", "person", "info", 0.9, base.Add(2*time.Minute), map[string]any{"color": "red"})
	seedP60Event(t, memory, "evt_img_none_d", "cam_004", "smoke", "critical", 0.9, base.Add(3*time.Minute), nil)

	redA := p60PNG(t, p60Stripes(60, 40, color.RGBA{220, 30, 30, 255}))
	redC := p60PNG(t, p60Stripes(60, 40, color.RGBA{220, 30, 30, 255}))
	blueB := p60PNG(t, p60Stripes(60, 40, color.RGBA{30, 60, 220, 255}))

	// Viewer has no write permission; operator can upload for cam_001 but not cam_002.
	if status, _ := uploadP60Snapshot(t, ts, viewer, "evt_img_red_a", redA); status != http.StatusForbidden {
		t.Fatalf("viewer snapshot upload should be 403, got %d", status)
	}
	if status, _ := uploadP60Snapshot(t, ts, operator, "evt_img_red_c", redC); status != http.StatusForbidden {
		t.Fatalf("operator upload to cam_002 should be 403, got %d", status)
	}
	// Operator uploads cam_001 snapshot successfully.
	status, body := uploadP60Snapshot(t, ts, operator, "evt_img_red_a", redA)
	if status != http.StatusOK {
		t.Fatalf("operator upload: %d %s", status, body)
	}
	var uploaded struct {
		Snapshot struct {
			EventID     string `json:"event_id"`
			ContentType string `json:"content_type"`
			Width       int    `json:"width"`
			Height      int    `json:"height"`
			SizeBytes   int    `json:"size_bytes"`
			DHash       string `json:"dhash"`
		} `json:"snapshot"`
		URL string `json:"url"`
		Has bool   `json:"has_snapshot"`
	}
	if err := json.Unmarshal(body, &uploaded); err != nil {
		t.Fatalf("decode upload: %v", err)
	}
	if uploaded.Snapshot.ContentType != "image/png" || uploaded.Snapshot.Width != 60 || uploaded.Snapshot.Height != 40 ||
		uploaded.Snapshot.SizeBytes == 0 || len(uploaded.Snapshot.DHash) != 16 || !uploaded.Has {
		t.Fatalf("snapshot metadata wrong: %+v", uploaded)
	}
	// GET serves the exact bytes with the stored content type; viewer can read.
	status, imgBody := authorized(t, http.MethodGet, ts.URL+"/api/events/evt_img_red_a/snapshot", viewer, nil)
	if status != http.StatusOK || !bytes.HasPrefix(imgBody, []byte{0x89, 'P', 'N', 'G'}) {
		t.Fatalf("get snapshot: %d (%d bytes)", status, len(imgBody))
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_img_none_d/snapshot", admin, nil); status != http.StatusNotFound {
		t.Fatalf("missing snapshot should be 404, got %d", status)
	}
	if status, _ = doRawJSON(t, http.MethodGet, ts.URL+"/api/events/evt_img_red_a/snapshot", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated snapshot should be 401, got %d", status)
	}

	// Upload blue to b, red to c (admin), then search by event a's snapshot.
	if status, body := uploadP60Snapshot(t, ts, admin, "evt_img_blue_b", blueB); status != http.StatusOK {
		t.Fatalf("upload blue: %d %s", status, body)
	}
	if status, body := uploadP60Snapshot(t, ts, admin, "evt_img_red_c", redC); status != http.StatusOK {
		t.Fatalf("upload red c: %d %s", status, body)
	}

	searchSimilar := func(payload map[string]any) (int, map[string]any) {
		status, body := authorized(t, http.MethodPost, ts.URL+"/api/search/similar-events", admin, payload)
		var parsed map[string]any
		_ = json.Unmarshal(body, &parsed)
		return status, parsed
	}
	status, sim := searchSimilar(map[string]any{"event_id": "evt_img_red_a"})
	if status != http.StatusOK {
		t.Fatalf("similar by event: %d %+v", status, sim)
	}
	rawItems := sim["items"].([]any)
	if len(rawItems) != 2 {
		t.Fatalf("expected 2 similar items (red_c + blue_b), got %d: %+v", len(rawItems), rawItems)
	}
	first := rawItems[0].(map[string]any)
	second := rawItems[1].(map[string]any)
	firstEvent := first["event"].(map[string]any)
	secondEvent := second["event"].(map[string]any)
	if firstEvent["id"] != "evt_img_red_c" || first["score"].(float64) != 1 {
		t.Fatalf("identical red snapshot should rank first with score 1: %+v", first)
	}
	if secondEvent["id"] != "evt_img_blue_b" || second["score"].(float64) >= 0.9 {
		t.Fatalf("blue snapshot should score lower: %+v", second)
	}
	if first["hash_similarity"].(float64) < 0.99 || first["color_similarity"].(float64) < 0.99 {
		t.Fatalf("identical descriptor components should be ~1: %+v", first)
	}
	if first["snapshot_url"] != "/api/events/evt_img_red_c/snapshot" {
		t.Fatalf("snapshot_url wrong: %v", first["snapshot_url"])
	}
	// Source event is excluded, so total counts 2 candidates.
	if sim["total"].(float64) != 2 {
		t.Fatalf("similar total = %v", sim["total"])
	}

	// min_score filters out the blue candidate.
	status, sim = searchSimilar(map[string]any{"event_id": "evt_img_red_a", "min_score": 0.9})
	if status != http.StatusOK || len(sim["items"].([]any)) != 1 || sim["total"].(float64) != 1 {
		t.Fatalf("min_score filtering wrong: %d %+v", status, sim)
	}
	// Camera filter: only cam_002 → c.
	_, sim = searchSimilar(map[string]any{"event_id": "evt_img_red_a", "camera_id": "cam_002"})
	if len(sim["items"].([]any)) != 1 || sim["items"].([]any)[0].(map[string]any)["event"].(map[string]any)["id"] != "evt_img_red_c" {
		t.Fatalf("camera filter wrong: %+v", sim)
	}
	// Search by an uploaded query image: the two red snapshots top the list, blue last.
	status, sim = searchSimilar(map[string]any{"image_base64": redA, "limit": 10})
	if status != http.StatusOK {
		t.Fatalf("similar by image: %d %+v", status, sim)
	}
	items := sim["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("expected 3 image matches (a, b, c), got %d", len(items))
	}
	if items[0].(map[string]any)["event"].(map[string]any)["id"] == "evt_img_blue_b" ||
		items[2].(map[string]any)["event"].(map[string]any)["id"] != "evt_img_blue_b" {
		t.Fatalf("image query should rank red snapshots first and blue last: %+v", items)
	}
	if sim["query"].(map[string]any)["image"] != true {
		t.Fatalf("query echo missing: %+v", sim["query"])
	}

	// Search results carry has_snapshot flags.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/search/events?type=person", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"has_snapshot":true`) {
		t.Fatalf("search should report has_snapshot: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/search/events?type=smoke", admin, nil)
	if status != http.StatusOK || strings.Contains(string(body), `"has_snapshot":true`) {
		t.Fatalf("event without snapshot must not set has_snapshot: %d %s", status, body)
	}

	// Error paths.
	if status, _ := uploadP60Snapshot(t, ts, admin, "evt_img_none_d", "not-an-image"); status != http.StatusBadRequest {
		t.Fatalf("invalid image upload should be 400, got %d", status)
	}
	if status, _ := uploadP60Snapshot(t, ts, admin, "evt_missing", redA); status != http.StatusNotFound {
		t.Fatalf("snapshot upload for missing event should be 404, got %d", status)
	}
	badSimilar := []map[string]any{
		{},
		{"event_id": "evt_img_none_d"},
		{"event_id": "evt_missing"},
		{"image_base64": "!!!notbase64!!!"},
		{"image_base64": base64.StdEncoding.EncodeToString([]byte("not an image"))},
		{"event_id": "evt_img_red_a", "limit": 51},
		{"event_id": "evt_img_red_a", "min_score": 1.5},
	}
	wantStatus := []int{400, 400, 404, 400, 400, 400, 400}
	for i, payload := range badSimilar {
		if status, resp := authorized(t, http.MethodPost, ts.URL+"/api/search/similar-events", admin, payload); status != wantStatus[i] {
			t.Fatalf("bad similar case %d should be %d, got %d: %s", i, wantStatus[i], status, resp)
		}
	}
	// Viewer can search by image; the upload audit entry exists.
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/search/similar-events", viewer, map[string]any{"event_id": "evt_img_red_a"}); status != http.StatusOK {
		t.Fatalf("viewer similar search should be 200, got %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/audit?action=event.snapshot.upload&limit=10", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "evt_img_red_a") {
		t.Fatalf("snapshot upload audit missing: %d %s", status, body)
	}
}

func TestTrackSummaryAndCompanions(t *testing.T) {
	ts, memory := newP60Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")
	operator := login(t, ts, "operator", "Operator@123")
	ctx := store.WithTenant(context.Background(), "default")
	t0 := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)

	// Event whose payload references track t1.
	if err := memory.CreateEvents(ctx, []model.Event{{
		ID: "evt_track_subject", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口",
		Type: "person", Severity: "info", Confidence: 0.9, OccurredAt: t0, Status: "new",
		Payload: map[string]any{"class": "person", "track_id": "t1"},
	}}); err != nil {
		t.Fatalf("seed subject event: %v", err)
	}
	// Event with no track reference, but a track point 1s later (fallback match).
	if err := memory.CreateEvents(ctx, []model.Event{{
		ID: "evt_track_fallback", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口",
		Type: "vehicle", Severity: "info", Confidence: 0.8, OccurredAt: t0.Add(2 * time.Hour), Status: "new",
		Payload: map[string]any{"class": "vehicle"},
	}}); err != nil {
		t.Fatalf("seed fallback event: %v", err)
	}
	// Event with no track and no nearby points.
	if err := memory.CreateEvents(ctx, []model.Event{{
		ID: "evt_track_alone", CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口",
		Type: "smoke", Severity: "critical", Confidence: 0.9, OccurredAt: t0.Add(5 * time.Hour), Status: "new",
		Payload: map[string]any{"class": "smoke"},
	}}); err != nil {
		t.Fatalf("seed alone event: %v", err)
	}

	pt := func(track, class string, offset time.Duration, x, y, z float64) model.TrackPoint {
		return model.TrackPoint{TrackID: track, CameraID: "cam_001", Class: class, X: x, Y: y, Z: z, TS: t0.Add(offset)}
	}
	points := []model.TrackPoint{
		pt("t1", "person", -10*time.Second, 0, 0, 0),
		pt("t1", "person", 0, 1, 0, 0),
		pt("t1", "person", 10*time.Second, 2, 0, 0),
		pt("t2", "person", -5*time.Second, 3, 1, 0),
		pt("t2", "person", 8*time.Second, 4, 1, 0),
		pt("t3", "vehicle", 15*time.Second, 10, 5, 0),
		pt("t3", "vehicle", 25*time.Second, 11, 5, 0),
		pt("t4", "person", -2*time.Hour, 0, 0, 0),
		pt("t5", "vehicle", 2*time.Hour+time.Second, 0, 0, 0),
		// Another camera's track must not appear in cam_001 summaries/companions.
		{TrackID: "t6", CameraID: "cam_002", Class: "person", X: 0, Y: 0, Z: 0, TS: t0},
	}
	if err := memory.CreateTrackPoints(ctx, points); err != nil {
		t.Fatalf("seed track points: %v", err)
	}

	// --- companions for the subject event ---
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/events/evt_track_subject/companions?window_seconds=30", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("companions: %d %s", status, body)
	}
	var comp struct {
		TrackID string `json:"track_id"`
		Window  int    `json:"window_seconds"`
		Subject struct {
			TrackID string `json:"track_id"`
			Class   string `json:"class"`
			Points  int    `json:"points"`
		} `json:"subject"`
		Companions []struct {
			TrackID        string  `json:"track_id"`
			Class          string  `json:"class"`
			Points         int     `json:"points"`
			OverlapSeconds float64 `json:"overlap_seconds"`
			MinDistanceM   float64 `json:"min_distance_m"`
			MeanDistanceM  float64 `json:"mean_distance_m"`
		} `json:"companions"`
	}
	if err := json.Unmarshal(body, &comp); err != nil {
		t.Fatalf("decode companions: %v", err)
	}
	if comp.TrackID != "t1" || comp.Window != 30 || comp.Subject.Points != 3 || comp.Subject.Class != "person" {
		t.Fatalf("subject wrong: %+v", comp)
	}
	if len(comp.Companions) != 2 {
		t.Fatalf("expected 2 companions (t2, t3), got %+v", comp.Companions)
	}
	c0, c1 := comp.Companions[0], comp.Companions[1]
	if c0.TrackID != "t2" || c0.Class != "person" || c0.Points != 2 || c0.OverlapSeconds != 13 {
		t.Fatalf("first companion wrong: %+v", c0)
	}
	// t2 points (3,1,0) and (4,1,0): nearest t1 points (2,0,0) → √2≈1.41 and √5≈2.24, mean≈1.83.
	if c0.MinDistanceM < 1.4 || c0.MinDistanceM > 1.45 || c0.MeanDistanceM < 1.8 || c0.MeanDistanceM > 1.85 {
		t.Fatalf("t2 distance wrong: %+v", c0)
	}
	if c1.TrackID != "t3" || c1.Class != "vehicle" || c1.OverlapSeconds != 10 || c1.MinDistanceM <= 8 {
		t.Fatalf("second companion wrong: %+v", c1)
	}

	// Fallback: no track id in the event → nearest point within ±3s (t5).
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_track_fallback/companions", operator, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"track_id":"t5"`) {
		t.Fatalf("fallback companion lookup: %d %s", status, body)
	}
	// No track and nothing nearby → empty result with an explanatory message.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_track_alone/companions", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"track_id":""`) || !strings.Contains(string(body), "未关联轨迹") {
		t.Fatalf("no-track companions: %d %s", status, body)
	}
	// Bad window → 400; missing event → 404.
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_track_subject/companions?window_seconds=0", admin, nil); status != http.StatusBadRequest {
		t.Fatalf("window 0 should be 400, got %d", status)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_missing/companions", admin, nil); status != http.StatusNotFound {
		t.Fatalf("missing event companions should be 404, got %d", status)
	}
	// Operator is out of scope for cam_002 → 403 on its event.
	seedP60Event(t, memory, "evt_cam002", "cam_002", "person", "info", 0.9, t0, nil)
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/events/evt_cam002/companions", operator, nil); status != http.StatusForbidden {
		t.Fatalf("operator out-of-scope companions should be 403, got %d", status)
	}

	// --- trajectory summaries ---
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/tracks/summary?camera_id=cam_001", admin, nil)
	if status != http.StatusOK {
		t.Fatalf("track summary: %d %s", status, body)
	}
	var summaries struct {
		Items []model.TrackSummary `json:"items"`
		Total int                  `json:"total"`
	}
	if err := json.Unmarshal(body, &summaries); err != nil {
		t.Fatalf("decode summaries: %v", err)
	}
	if summaries.Total != 5 || len(summaries.Items) != 5 {
		t.Fatalf("expected 5 cam_001 tracks, got total=%d items=%d", summaries.Total, len(summaries.Items))
	}
	byTrack := map[string]model.TrackSummary{}
	for _, item := range summaries.Items {
		byTrack[item.TrackID] = item
	}
	t1 := byTrack["t1"]
	if t1.Points != 3 || t1.DurationSeconds != 20 || t1.DistanceM != 2 || t1.Class != "person" ||
		t1.StartX != 0 || t1.EndX != 2 || t1.CameraID != "cam_001" {
		t.Fatalf("t1 summary wrong: %+v", t1)
	}
	if _, ok := byTrack["t6"]; ok {
		t.Fatal("cam_002 track leaked into cam_001 summary")
	}
	if summaries.Items[0].TrackID != "t5" {
		t.Fatalf("summaries should be newest-first (t5 first): %+v", summaries.Items[0])
	}

	// Filters: class, track_id, time window, limit.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/tracks/summary?camera_id=cam_001&class=vehicle", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"total":2`) {
		t.Fatalf("class filter: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/tracks/summary?track_id=t1", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"track_id":"t1"`) || strings.Contains(string(body), `"track_id":"t2"`) {
		t.Fatalf("track_id filter: %d %s", status, body)
	}
	from := url.QueryEscape(t0.Add(-1 * time.Minute).Format(time.RFC3339))
	to := url.QueryEscape(t0.Add(30 * time.Second).Format(time.RFC3339))
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/tracks/summary?camera_id=cam_001&from="+from+"&to="+to, admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"total":3`) {
		t.Fatalf("time window summary: %d %s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/tracks/summary?camera_id=cam_001&limit=1", admin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"total":5`) {
		t.Fatalf("limit should not change total: %d %s", status, body)
	}
	// Viewer reads; operator restricted; invalid params.
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/tracks/summary", viewer, nil); status != http.StatusOK {
		t.Fatalf("viewer summary should be 200, got %d", status)
	}
	if status, _ = authorized(t, http.MethodGet, ts.URL+"/api/tracks/summary?camera_id=cam_002", operator, nil); status != http.StatusForbidden {
		t.Fatalf("operator cam_002 summary should be 403, got %d", status)
	}
	badSummary := []string{"class=ufo", "limit=0", "limit=501", "from=bad", "to=bad", "from=2026-12-28T00:00:00Z&to=2026-12-27T00:00:00Z"}
	for _, query := range badSummary {
		if status, resp := authorized(t, http.MethodGet, ts.URL+"/api/tracks/summary?"+query, admin, nil); status != http.StatusBadRequest {
			t.Fatalf("summary query %q should be 400, got %d: %s", query, status, resp)
		}
	}
}
