package store_test

import (
	"context"
	"os"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// TestPostgresPlaybooks covers the P59 playbook + run store paths on PostgreSQL:
// JSONB DAG round-trip, update/delete, run history filters and tenant isolation.
func TestPostgresPlaybooks(t *testing.T) {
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
	other := store.WithTenant(ctx, "tenant_pb_other")

	pb := model.Playbook{
		ID: "pb_it_" + suffix, Name: "PG 联动预案", Description: "it", Enabled: true,
		Trigger: model.PlaybookTrigger{EventTypes: []string{"person"}, Severities: []string{"info"}, MinConfidence: 0.6},
		Nodes: []model.PlaybookNode{
			{ID: "n1", Type: "notify", Name: "通知", Config: map[string]any{"url": "http://127.0.0.1:9/hook", "format": "feishu"}, Retries: 1, TimeoutSeconds: 5},
			{ID: "n2", Type: "order", Name: "派单", Config: map[string]any{"priority": "high", "assignee": "值班组"}, ContinueOnError: true},
		},
		Edges:     []model.PlaybookEdge{{From: "n1", To: "n2"}},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := pg.CreatePlaybook(ctx, pb); err != nil {
		t.Fatalf("create playbook: %v", err)
	}
	got, found, err := pg.GetPlaybook(ctx, pb.ID)
	if err != nil || !found {
		t.Fatalf("get playbook: found=%v err=%v", found, err)
	}
	if got.Name != pb.Name || !got.Enabled || len(got.Nodes) != 2 || len(got.Edges) != 1 || got.Edges[0].To != "n2" {
		t.Fatalf("playbook round-trip wrong: %+v", got)
	}
	if len(got.Trigger.EventTypes) != 1 || got.Trigger.EventTypes[0] != "person" || got.Trigger.MinConfidence != 0.6 {
		t.Fatalf("trigger round-trip wrong: %+v", got.Trigger)
	}
	if got.Nodes[0].Config["format"] != "feishu" || got.Nodes[0].Retries != 1 || got.Nodes[0].TimeoutSeconds != 5 || !got.Nodes[1].ContinueOnError {
		t.Fatalf("node fields round-trip wrong: %+v", got.Nodes)
	}
	// Tenant isolation.
	if _, otherFound, _ := pg.GetPlaybook(other, pb.ID); otherFound {
		t.Fatal("playbook leaked to another tenant")
	}
	if list, _ := pg.ListPlaybooks(other); len(list) != 0 {
		t.Fatalf("other tenant list should be empty: %+v", list)
	}
	// List contains ours.
	list, err := pg.ListPlaybooks(ctx)
	if err != nil {
		t.Fatalf("list playbooks: %v", err)
	}
	foundInList := false
	for _, item := range list {
		if item.ID == pb.ID {
			foundInList = true
		}
	}
	if !foundInList {
		t.Fatalf("created playbook missing from list: %+v", list)
	}
	// Update: rename + disable + shrink DAG.
	got.Name = "PG 联动预案 v2"
	got.Enabled = false
	got.Nodes = got.Nodes[:1]
	got.Edges = []model.PlaybookEdge{}
	got.UpdatedAt = now.Add(time.Minute)
	if updated, err := pg.UpdatePlaybook(ctx, got); err != nil || !updated {
		t.Fatalf("update playbook: %v %v", updated, err)
	}
	reloaded, _, _ := pg.GetPlaybook(ctx, pb.ID)
	if reloaded.Name != "PG 联动预案 v2" || reloaded.Enabled || len(reloaded.Nodes) != 1 || len(reloaded.Edges) != 0 {
		t.Fatalf("update not persisted: %+v", reloaded)
	}
	if updated, _ := pg.UpdatePlaybook(other, got); updated {
		t.Fatal("other tenant must not update the playbook")
	}

	// Runs: create, get, list filters.
	run := model.PlaybookRun{
		ID: "pbrun_it_" + suffix, PlaybookID: pb.ID, PlaybookName: "PG 联动预案 v2",
		EventID: "evt_pb_" + suffix, EventType: "person", Severity: "info", CameraID: "cam_001", CameraCode: "CAM-001",
		Status: "partial",
		Nodes: []model.PlaybookNodeRun{
			{NodeID: "n1", Type: "notify", Status: "success", Attempts: 1, DurationMS: 12, Output: "notify sent (HTTP 200)"},
			{NodeID: "n2", Type: "webhook", Status: "skipped", Attempts: 0, Error: "upstream node n1 failed"},
		},
		StartedAt: now, FinishedAt: now.Add(time.Second), CreatedAt: now.Add(time.Second),
	}
	if err := pg.CreatePlaybookRun(ctx, run); err != nil {
		t.Fatalf("create run: %v", err)
	}
	gotRun, foundRun, err := pg.GetPlaybookRun(ctx, run.ID)
	if err != nil || !foundRun || gotRun.Status != "partial" || len(gotRun.Nodes) != 2 || gotRun.Nodes[1].Status != "skipped" {
		t.Fatalf("get run round-trip wrong: %+v found=%v err=%v", gotRun, foundRun, err)
	}
	runs, err := pg.ListPlaybookRuns(ctx, store.PlaybookRunFilter{EventID: run.EventID, Limit: 10})
	if err != nil || len(runs) != 1 || runs[0].ID != run.ID {
		t.Fatalf("list runs by event: %+v err=%v", runs, err)
	}
	if runs, _ := pg.ListPlaybookRuns(ctx, store.PlaybookRunFilter{PlaybookID: pb.ID, Limit: 10}); len(runs) == 0 || runs[0].ID != run.ID {
		t.Fatalf("list runs by playbook missing: %+v", runs)
	}
	if runs, _ := pg.ListPlaybookRuns(other, store.PlaybookRunFilter{EventID: run.EventID, Limit: 10}); len(runs) != 0 {
		t.Fatalf("runs leaked to another tenant: %+v", runs)
	}
	if _, otherFound, _ := pg.GetPlaybookRun(other, run.ID); otherFound {
		t.Fatal("run leaked to another tenant")
	}

	// Delete playbook; run history is kept.
	if deleted, err := pg.DeletePlaybook(ctx, pb.ID); err != nil || !deleted {
		t.Fatalf("delete playbook: %v %v", deleted, err)
	}
	if _, found, _ := pg.GetPlaybook(ctx, pb.ID); found {
		t.Fatal("playbook still found after delete")
	}
	if _, foundRun, _ := pg.GetPlaybookRun(ctx, run.ID); !foundRun {
		t.Fatal("run history should survive playbook deletion")
	}
	if deleted, _ := pg.DeletePlaybook(other, pb.ID); deleted {
		t.Fatal("other tenant must not delete")
	}
}
