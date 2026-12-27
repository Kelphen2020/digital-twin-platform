package store_test

import (
	"context"
	"os"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// TestPostgresEventVLMReviews covers P67 persistence: stored VLM review rows
// (JSONB tags, raw response), newest-first listing, limit and tenant isolation.
func TestPostgresEventVLMReviews(t *testing.T) {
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
	other := store.WithTenant(ctx, "tenant_p67_other")
	eventID := "evt_pg_vlm_" + suffix

	first := model.EventVLMReview{
		ID: "vlm_pg_" + suffix + "_a", EventID: eventID, Provider: "mock", Model: "mock-heuristic-v1",
		Verdict: "confirm", Confidence: 0.88, Description: "mock 复核：烟雾事件", Reason: "mock 规则：等级为严重",
		Tags: []string{"mock", "smoke", "critical"}, SuggestedAction: "确认事件并按预案派单处置",
		UsedImage: false, LatencyMS: 1, RawResponse: "raw-a", Actor: "viewer", CreatedAt: now,
	}
	second := model.EventVLMReview{
		ID: "vlm_pg_" + suffix + "_b", EventID: eventID, Provider: "openai", Model: "vision-test",
		Verdict: "false_positive", Confidence: 0.91, Description: "画面为空场景", Reason: "未发现目标",
		Tags: []string{"empty_scene", "vlm"}, SuggestedAction: "人工复核后标记误报",
		UsedImage: true, LatencyMS: 230, RawResponse: "raw-b", Actor: "admin", CreatedAt: now.Add(time.Second),
	}
	if err := pg.CreateEventVLMReview(ctx, first); err != nil {
		t.Fatalf("create first review: %v", err)
	}
	if err := pg.CreateEventVLMReview(ctx, second); err != nil {
		t.Fatalf("create second review: %v", err)
	}
	// Another event for the same tenant and another tenant's review must not leak in.
	if err := pg.CreateEventVLMReview(ctx, model.EventVLMReview{ID: "vlm_pg_" + suffix + "_other_event", EventID: "evt_pg_other_" + suffix, Verdict: "uncertain", CreatedAt: now}); err != nil {
		t.Fatalf("create other-event review: %v", err)
	}
	if err := pg.CreateEventVLMReview(other, model.EventVLMReview{ID: "vlm_pg_" + suffix + "_other_tenant", EventID: eventID, Verdict: "confirm", CreatedAt: now}); err != nil {
		t.Fatalf("create other-tenant review: %v", err)
	}

	items, err := pg.ListEventVLMReviews(ctx, eventID, 10)
	if err != nil {
		t.Fatalf("list reviews: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 reviews for event, got %d: %+v", len(items), items)
	}
	if items[0].ID != second.ID || items[1].ID != first.ID {
		t.Fatalf("reviews should be newest first: got %s then %s", items[0].ID, items[1].ID)
	}
	got := items[0]
	if got.Provider != "openai" || got.Model != "vision-test" || got.Verdict != "false_positive" ||
		got.Confidence != 0.91 || got.Description != "画面为空场景" || got.Reason != "未发现目标" ||
		got.SuggestedAction != "人工复核后标记误报" || !got.UsedImage || got.LatencyMS != 230 ||
		got.RawResponse != "raw-b" || got.Actor != "admin" || len(got.Tags) != 2 || got.Tags[0] != "empty_scene" ||
		got.TenantID != model.DefaultTenantID || !got.CreatedAt.Equal(now.Add(time.Second)) {
		t.Fatalf("review round-trip wrong: %+v", got)
	}
	if items[1].UsedImage || items[1].Verdict != "confirm" || items[1].Provider != "mock" || len(items[1].Tags) != 3 {
		t.Fatalf("first review round-trip wrong: %+v", items[1])
	}
	// Limit respected.
	if limited, err := pg.ListEventVLMReviews(ctx, eventID, 1); err != nil || len(limited) != 1 || limited[0].ID != second.ID {
		t.Fatalf("limit=1 wrong: len=%d err=%v", len(limited), err)
	}
	// Tenant isolation.
	if leaked, _ := pg.ListEventVLMReviews(other, eventID, 10); len(leaked) != 1 {
		t.Fatalf("other tenant should only see its own review: %+v", leaked)
	}
	if leaked, _ := pg.ListEventVLMReviews(ctx, "evt_pg_missing_"+suffix, 10); len(leaked) != 0 {
		t.Fatalf("missing event should have no reviews: %+v", leaked)
	}
	if total, _ := pg.ListEventVLMReviews(other, eventID, 10); len(total) == 1 && total[0].ID != "vlm_pg_"+suffix+"_other_tenant" {
		t.Fatalf("other tenant saw wrong review: %+v", total)
	}
}
