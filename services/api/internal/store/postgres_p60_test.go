package store_test

import (
	"bytes"
	"context"
	"os"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// TestPostgresSearch covers P60 persistence: event attributes + structured
// search, snapshot descriptors + bytes, and the extended track filters.
func TestPostgresSearch(t *testing.T) {
	url := os.Getenv("PG_TEST_URL")
	if url == "" {
		t.Skip("PG_TEST_URL not set; skipping PostgreSQL integration test")
	}
	ctx := context.Background()
	pg, err := store.NewPostgres(ctx, url)
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	defer pg.Close()
	now := time.Now().UTC()
	suffix := now.Format("150405.000000")
	other := store.WithTenant(ctx, "tenant_p60_other")
	runTag := "p60it-" + suffix
	base := time.Date(2020, 2, 2, 12, 0, 0, 0, time.UTC)
	events := []model.Event{
		{ID: "evt_pg60_a_" + suffix, CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口", Type: "person", Severity: "info", Confidence: 0.9, OccurredAt: base, Status: "new", Attributes: map[string]any{"run": runTag, "color": "red", "helmet": "no"}},
		{ID: "evt_pg60_b_" + suffix, CameraID: "cam_001", CameraCode: "CAM-001", CameraName: "东门入口", Type: "vehicle", Severity: "warn", Confidence: 0.7, OccurredAt: base.Add(time.Hour), Status: "new", Attributes: map[string]any{"run": runTag, "color": "blue", "plate": "京A12345"}},
		{ID: "evt_pg60_c_" + suffix, CameraID: "cam_002", CameraCode: "CAM-002", CameraName: "1号楼北侧", Type: "smoke", Severity: "critical", Confidence: 0.8, OccurredAt: base.Add(2 * time.Hour), Status: "new", Attributes: map[string]any{"run": runTag, "color": "red"}},
	}
	if err := pg.CreateEvents(ctx, events); err != nil {
		t.Fatalf("create events: %v", err)
	}
	got, err := pg.GetEvent(ctx, events[0].ID)
	if err != nil {
		t.Fatalf("get event: %v", err)
	}
	if got.Attributes["color"] != "red" || got.Attributes["run"] != runTag || got.Attributes["helmet"] != "no" {
		t.Fatalf("attributes did not round-trip: %+v", got.Attributes)
	}

	search := func(filter store.EventSearchFilter) ([]model.Event, int) {
		filter.Attrs = mergeAttrs(filter.Attrs, "run", runTag)
		items, total, searchErr := pg.SearchEvents(ctx, filter)
		if searchErr != nil {
			t.Fatalf("search events: %v", searchErr)
		}
		return items, total
	}
	// All three (isolated by the unique run attribute).
	items, total := search(store.EventSearchFilter{})
	if total != 3 || len(items) != 3 {
		t.Fatalf("run-tag search: total=%d items=%d", total, len(items))
	}
	if items[0].ID != events[2].ID || items[2].ID != events[0].ID {
		t.Fatalf("default order should be occurred_at desc: %+v", items)
	}
	if items[0].Attributes["color"] != "red" {
		t.Fatalf("search result missing attributes: %+v", items[0].Attributes)
	}
	// Type / severity / attribute / text / confidence / time filters.
	if items, total = search(store.EventSearchFilter{Type: "vehicle"}); total != 1 || items[0].ID != events[1].ID {
		t.Fatalf("type filter: total=%d %+v", total, items)
	}
	if items, total = search(store.EventSearchFilter{Severity: "warn"}); total != 1 || items[0].ID != events[1].ID {
		t.Fatalf("severity filter: total=%d", total)
	}
	if items, total = search(store.EventSearchFilter{Attrs: map[string]string{"color": "red"}}); total != 2 {
		t.Fatalf("attr filter: total=%d %+v", total, items)
	}
	if items, total = search(store.EventSearchFilter{Query: "京A12345"}); total != 1 || items[0].ID != events[1].ID {
		t.Fatalf("query filter: total=%d %+v", total, items)
	}
	if items, total = search(store.EventSearchFilter{Query: "helmet"}); total != 1 || items[0].ID != events[0].ID {
		t.Fatalf("attribute text query: total=%d", total)
	}
	minConf := 0.85
	if items, total = search(store.EventSearchFilter{MinConfidence: &minConf}); total != 1 || items[0].ID != events[0].ID {
		t.Fatalf("min confidence: total=%d %+v", total, items)
	}
	maxConf := 0.7
	if items, total = search(store.EventSearchFilter{MaxConfidence: &maxConf}); total != 1 || items[0].ID != events[1].ID {
		t.Fatalf("max confidence: total=%d", total)
	}
	from, to := base.Add(30*time.Minute), base.Add(90*time.Minute)
	if items, total = search(store.EventSearchFilter{From: &from, To: &to}); total != 1 || items[0].ID != events[1].ID {
		t.Fatalf("time range: total=%d %+v", total, items)
	}
	if items, total = search(store.EventSearchFilter{Sort: "confidence_desc"}); total != 3 || items[0].ID != events[0].ID {
		t.Fatalf("confidence sort: total=%d %+v", total, items)
	}
	if items, total = search(store.EventSearchFilter{Sort: "occurred_asc"}); total != 3 || items[0].ID != events[0].ID {
		t.Fatalf("occurred asc: total=%d", total)
	}
	// Camera filter goes through CameraIDs (visibility/area resolved in API).
	if items, total = search(store.EventSearchFilter{CameraIDs: []string{"cam_002"}}); total != 1 || items[0].ID != events[2].ID {
		t.Fatalf("camera ids filter: total=%d", total)
	}
	// Pagination.
	if items, total = search(store.EventSearchFilter{Limit: 2, Offset: 1}); total != 3 || len(items) != 2 || items[0].ID != events[1].ID {
		t.Fatalf("pagination: total=%d len=%d %+v", total, len(items), items)
	}
	// Tenant isolation.
	if _, otherTotal, err := pg.SearchEvents(other, store.EventSearchFilter{Attrs: map[string]string{"run": runTag}}); err != nil || otherTotal != 0 {
		t.Fatalf("other tenant should see nothing: total=%d err=%v", otherTotal, err)
	}

	// ---- snapshots ----
	snap := model.EventSnapshot{
		EventID: events[0].ID, CameraID: "cam_001", ContentType: "image/png", Width: 64, Height: 48,
		SizeBytes: 4, DHash: "0123456789abcdef", Histogram: make([]float64, 64), Image: []byte{1, 2, 3, 4},
	}
	snap.Histogram[0] = 0.5
	snap.Histogram[63] = 0.25
	if err := pg.UpsertEventSnapshot(ctx, snap); err != nil {
		t.Fatalf("upsert snapshot: %v", err)
	}
	loaded, found, err := pg.GetEventSnapshot(ctx, events[0].ID)
	if err != nil || !found {
		t.Fatalf("get snapshot: found=%v err=%v", found, err)
	}
	if !bytes.Equal(loaded.Image, snap.Image) || loaded.Width != 64 || loaded.DHash != snap.DHash ||
		len(loaded.Histogram) != 64 || loaded.Histogram[0] != 0.5 || loaded.Histogram[63] != 0.25 || loaded.ContentType != "image/png" {
		t.Fatalf("snapshot round-trip wrong: %+v", loaded)
	}
	// Upsert replaces image + metadata.
	snap.SizeBytes = 2
	snap.Image = []byte{9, 8}
	snap.DHash = "fedcba9876543210"
	if err := pg.UpsertEventSnapshot(ctx, snap); err != nil {
		t.Fatalf("upsert snapshot again: %v", err)
	}
	loaded, _, _ = pg.GetEventSnapshot(ctx, events[0].ID)
	if !bytes.Equal(loaded.Image, []byte{9, 8}) || loaded.DHash != "fedcba9876543210" || loaded.SizeBytes != 2 {
		t.Fatalf("snapshot upsert did not replace: %+v", loaded)
	}
	// List returns metadata without image bytes and is tenant-scoped.
	list, err := pg.ListEventSnapshots(ctx)
	if err != nil {
		t.Fatalf("list snapshots: %v", err)
	}
	foundInList := false
	for _, item := range list {
		if item.EventID == events[0].ID {
			foundInList = true
			if item.Image != nil {
				t.Fatalf("list snapshots must not include image bytes: %d", len(item.Image))
			}
		}
	}
	if !foundInList {
		t.Fatalf("snapshot missing from list: %+v", list)
	}
	if otherList, _ := pg.ListEventSnapshots(other); len(otherList) != 0 {
		t.Fatalf("snapshots leaked to another tenant: %+v", otherList)
	}
	if _, otherFound, _ := pg.GetEventSnapshot(other, events[0].ID); otherFound {
		t.Fatal("snapshot leaked to another tenant")
	}
	if _, found, _ := pg.GetEventSnapshot(ctx, "evt_pg60_missing_"+suffix); found {
		t.Fatal("missing snapshot should not be found")
	}

	// ---- extended track filters ----
	classTag := "p60it-" + suffix
	trackPoints := []model.TrackPoint{
		{TrackID: "pg60_t1_" + suffix, CameraID: "cam_001", Class: classTag, X: 0, Y: 0, Z: 0, TS: base},
		{TrackID: "pg60_t1_" + suffix, CameraID: "cam_001", Class: classTag, X: 1, Y: 0, Z: 0, TS: base.Add(5 * time.Second)},
		{TrackID: "pg60_t2_" + suffix, CameraID: "cam_001", Class: classTag, X: 3, Y: 1, Z: 0, TS: base.Add(2 * time.Second)},
	}
	if err := pg.CreateTrackPoints(ctx, trackPoints); err != nil {
		t.Fatalf("create track points: %v", err)
	}
	byTrack, err := pg.ListTrackPoints(ctx, model.TrackFilter{TrackID: "pg60_t1_" + suffix, Limit: 100})
	if err != nil || len(byTrack) != 2 {
		t.Fatalf("track_id filter: len=%d err=%v", len(byTrack), err)
	}
	byClass, err := pg.ListTrackPoints(ctx, model.TrackFilter{Class: classTag, CameraID: "cam_001", Limit: 100})
	if err != nil || len(byClass) != 3 {
		t.Fatalf("class filter: len=%d err=%v", len(byClass), err)
	}
	fromTrack := base.Add(4 * time.Second)
	if got, _ := pg.ListTrackPoints(ctx, model.TrackFilter{Class: classTag, From: &fromTrack, Limit: 100}); len(got) != 1 || got[0].TrackID != "pg60_t1_"+suffix {
		t.Fatalf("from filter: %+v", got)
	}
	toTrack := base.Add(3 * time.Second)
	if got, _ := pg.ListTrackPoints(ctx, model.TrackFilter{Class: classTag, To: &toTrack, Limit: 100}); len(got) != 2 {
		t.Fatalf("to filter: len=%d", len(got))
	}
	if got, _ := pg.ListTrackPoints(other, model.TrackFilter{TrackID: "pg60_t1_" + suffix}); len(got) != 0 {
		t.Fatalf("track points leaked to other tenant: %+v", got)
	}
}

func mergeAttrs(base map[string]string, key, value string) map[string]string {
	out := map[string]string{}
	for k, v := range base {
		out[k] = v
	}
	out[key] = value
	return out
}
