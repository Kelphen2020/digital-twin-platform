package store_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// TestPostgresGovernance covers P58 store paths on real PostgreSQL: rule fields,
// event review/false-positive states, feedback records and verdict statistics.
func TestPostgresGovernance(t *testing.T) {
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
	// Use a fixed historical window for the event/feedback part so repeated runs
	// against the same database do not accumulate rows into the assertion window.
	base := time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)

	// ---- P58 camera rule fields ----
	cam, err := pg.GetCamera(ctx, "cam_006")
	if err != nil {
		t.Fatalf("get camera: %v", err)
	}
	rules := model.DefaultCameraRules("cam_006")
	rules.ConfidenceThreshold = 0.65
	rules.ConfirmFrames = 3
	rules.ConfirmWindowSeconds = 15
	rules.MinTrackSeconds = 2.5
	rules.MinBoxArea = 0.01
	rules.MaxBoxArea = 0.5
	rules.TimeThresholds = []model.CameraTimeThreshold{{Start: "22:00", End: "06:00", Threshold: 0.85}, {Start: "12:00", End: "13:00", Threshold: 0.7}}
	rules.CameraID = cam.ID
	saved, err := pg.SetCameraRules(ctx, rules)
	if err != nil {
		t.Fatalf("set rules: %v", err)
	}
	if saved.ConfirmFrames != 3 || saved.ConfirmWindowSeconds != 15 || saved.MinTrackSeconds != 2.5 ||
		saved.MinBoxArea != 0.01 || saved.MaxBoxArea != 0.5 || len(saved.TimeThresholds) != 2 ||
		saved.TimeThresholds[0].Start != "22:00" || saved.TimeThresholds[1].Threshold != 0.7 {
		t.Fatalf("P58 rule fields did not round-trip: %+v", saved)
	}
	got, err := pg.GetCameraRules(ctx, cam.ID)
	if err != nil {
		t.Fatalf("get rules: %v", err)
	}
	if got.ConfirmFrames != 3 || len(got.TimeThresholds) != 2 || got.TimeThresholds[0].End != "06:00" || got.ConfidenceThreshold != 0.65 {
		t.Fatalf("get rules mismatch: %+v", got)
	}
	got.ConfidenceThreshold = 0.7
	got.TimeThresholds = []model.CameraTimeThreshold{}
	if saved, err = pg.SetCameraRules(ctx, got); err != nil {
		t.Fatalf("update rules: %v", err)
	}
	if saved.ConfidenceThreshold != 0.7 || len(saved.TimeThresholds) != 0 {
		t.Fatalf("rules update failed: %+v", saved)
	}

	// ---- event states + feedback + stats ----
	// A per-run event type keeps repeated runs against the same database from
	// accumulating into the same stats group.
	eventType := "other_it_" + suffix
	events := []model.Event{
		{ID: "evt_pg_p58_a_" + suffix, CameraID: cam.ID, CameraCode: cam.Code, CameraName: cam.Name, Type: eventType, Severity: "info", Confidence: 0.8, OccurredAt: base, Status: "new"},
		{ID: "evt_pg_p58_b_" + suffix, CameraID: cam.ID, CameraCode: cam.Code, CameraName: cam.Name, Type: eventType, Severity: "info", Confidence: 0.8, OccurredAt: base.Add(time.Second), Status: "new"},
		{ID: "evt_pg_p58_c_" + suffix, CameraID: cam.ID, CameraCode: cam.Code, CameraName: cam.Name, Type: eventType, Severity: "info", Confidence: 0.8, OccurredAt: base.Add(2 * time.Second), Status: "new"},
	}
	if err := pg.CreateEvents(ctx, events); err != nil {
		t.Fatalf("create events: %v", err)
	}
	// review → false_positive via store transitions.
	reviewed, err := pg.ReviewEvent(ctx, events[0].ID)
	if err != nil || reviewed.Status != "review" {
		t.Fatalf("review event: %+v err=%v", reviewed, err)
	}
	fp, err := pg.MarkEventFalsePositive(ctx, events[0].ID)
	if err != nil || fp.Status != "false_positive" || fp.ClosedAt == nil {
		t.Fatalf("mark false positive: %+v err=%v", fp, err)
	}
	if _, err := pg.MarkEventFalsePositive(ctx, events[1].ID); err != nil {
		t.Fatalf("mark second false positive: %v", err)
	}
	confirmed, err := pg.ReviewEvent(ctx, events[2].ID)
	if err != nil || confirmed.Status != "review" {
		t.Fatalf("review third: %+v err=%v", confirmed, err)
	}
	// A nonexistent event must surface ErrNotFound (GetEvent after UPDATE).
	if _, err := pg.MarkEventFalsePositive(ctx, "evt_pg_missing_"+suffix); err == nil {
		t.Fatal("marking a missing event should error")
	}

	feedback := []model.EventFeedback{
		{ID: "fb_pg_1_" + suffix, EventID: events[0].ID, CameraID: cam.ID, CameraCode: cam.Code, EventType: eventType, Severity: "info", Verdict: "false_positive", Actor: "admin", Note: "tree shadow", CreatedAt: base},
		{ID: "fb_pg_2_" + suffix, EventID: events[1].ID, CameraID: cam.ID, CameraCode: cam.Code, EventType: eventType, Severity: "info", Verdict: "false_positive", Actor: "admin", CreatedAt: base.Add(time.Second)},
		{ID: "fb_pg_3_" + suffix, EventID: events[2].ID, CameraID: cam.ID, CameraCode: cam.Code, EventType: eventType, Severity: "info", Verdict: "confirmed", Actor: "admin", CreatedAt: base.Add(2 * time.Second)},
	}
	for _, item := range feedback {
		if err := pg.AddEventFeedback(ctx, item); err != nil {
			t.Fatalf("add feedback: %v", err)
		}
	}
	list, err := pg.ListEventFeedback(ctx, store.FeedbackFilter{CameraID: cam.ID, Verdict: "false_positive", Limit: 10})
	if err != nil {
		t.Fatalf("list feedback: %v", err)
	}
	mine := make([]model.EventFeedback, 0, 2)
	for _, item := range list {
		if strings.Contains(item.ID, suffix) {
			mine = append(mine, item)
		}
	}
	if len(mine) != 2 || mine[0].ID != feedback[1].ID || mine[0].Note != "" || mine[1].ID != feedback[0].ID {
		t.Fatalf("feedback list wrong: %+v", mine)
	}
	// The latest verdict per event wins: add a later "confirmed" for event 0 and
	// verify stats reflect 1 false positive / 2 confirmed for this camera+type.
	if err := pg.AddEventFeedback(ctx, model.EventFeedback{
		ID: "fb_pg_4_" + suffix, EventID: events[0].ID, CameraID: cam.ID, CameraCode: cam.Code,
		EventType: eventType, Severity: "info", Verdict: "confirmed", Actor: "admin", CreatedAt: base.Add(3 * time.Second),
	}); err != nil {
		t.Fatalf("add later feedback: %v", err)
	}
	stats, err := pg.EventVerdictStats(ctx, base.Add(-time.Minute), base.Add(time.Hour))
	if err != nil {
		t.Fatalf("verdict stats: %v", err)
	}
	var found *model.VerdictStat
	for i := range stats {
		if stats[i].CameraID == cam.ID && stats[i].EventType == eventType {
			found = &stats[i]
		}
	}
	if found == nil {
		t.Fatalf("no stats row for cam_006/eventType: %+v", stats)
	}
	if found.Events != 3 || found.FalsePositives != 1 || found.Confirmed != 2 || found.FalsePositiveRate < 0.33 || found.FalsePositiveRate > 0.34 {
		t.Fatalf("verdict stats wrong: %+v", *found)
	}
	// Window excludes the events → no row for this camera/type.
	empty, err := pg.EventVerdictStats(ctx, base.Add(2*time.Hour), base.Add(3*time.Hour))
	if err != nil {
		t.Fatalf("empty window stats: %v", err)
	}
	for _, item := range empty {
		if item.CameraID == cam.ID && item.EventType == eventType {
			t.Fatalf("events outside window leaked into stats: %+v", item)
		}
	}
}
