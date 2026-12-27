package store_test

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// TestPostgresReportRuns covers P62 persistence: generated report runs with
// xlsx bytes + summary JSONB, list ordering, limit and tenant isolation.
func TestPostgresReportRuns(t *testing.T) {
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
	other := store.WithTenant(ctx, "tenant_p62_other")
	from := now.Add(-7 * 24 * time.Hour)
	xlsxBytes := []byte{'P', 'K', 3, 4, 0, 1, 2, 3, 4, 5}

	first := model.ReportRun{
		ID: "rpt_pg_" + suffix + "_a", ReportType: "weekly", Title: "周报",
		PeriodFrom: from, PeriodTo: now, GeneratedAt: now, TriggeredBy: "manual", Actor: "admin",
		Format: "generic", WebhookURL: "http://127.0.0.1:9/hook", Status: "sent", HTTPStatus: 200,
		Filename: "dtp-weekly-report-" + suffix + ".xlsx", SizeBytes: len(xlsxBytes), Xlsx: xlsxBytes,
		Summary: map[string]any{"events_total": 6.0, "critical": 1.0, "closed_rate": 0.5},
	}
	if err := pg.CreateReportRun(ctx, first); err != nil {
		t.Fatalf("create report run: %v", err)
	}
	second := model.ReportRun{
		ID: "rpt_pg_" + suffix + "_b", ReportType: "monthly", Title: "月报",
		PeriodFrom: now.Add(-30 * 24 * time.Hour), PeriodTo: now, GeneratedAt: now.Add(time.Second),
		TriggeredBy: "schedule", Actor: "system", Format: "feishu", Status: "skipped",
		Error: "no webhook", Filename: "dtp-monthly-report-" + suffix + ".xlsx", SizeBytes: 0,
		Summary: map[string]any{"events_total": 0.0},
	}
	if err := pg.CreateReportRun(ctx, second); err != nil {
		t.Fatalf("create second report run: %v", err)
	}
	got, found, err := pg.GetReportRun(ctx, first.ID)
	if err != nil || !found {
		t.Fatalf("get report run: found=%v err=%v", found, err)
	}
	if got.ReportType != "weekly" || got.Title != "周报" || got.Status != "sent" || got.HTTPStatus != 200 ||
		got.TriggeredBy != "manual" || got.Actor != "admin" || got.Format != "generic" ||
		got.WebhookURL != first.WebhookURL || got.Filename != first.Filename || got.SizeBytes != len(xlsxBytes) ||
		!bytes.Equal(got.Xlsx, xlsxBytes) || !got.HasFile {
		t.Fatalf("report run round-trip wrong: %+v", got)
	}
	if got.Summary["events_total"] != 6.0 || got.Summary["critical"] != 1.0 || got.Summary["closed_rate"] != 0.5 {
		t.Fatalf("summary round-trip wrong: %+v", got.Summary)
	}
	if !got.PeriodFrom.Equal(from) || !got.PeriodTo.Equal(now) {
		t.Fatalf("period timestamps wrong: %v ~ %v", got.PeriodFrom, got.PeriodTo)
	}
	// Second run has no xlsx → has_file false, empty bytes, error preserved.
	secondGot, found, err := pg.GetReportRun(ctx, second.ID)
	if err != nil || !found {
		t.Fatalf("get second run: found=%v err=%v", found, err)
	}
	if secondGot.HasFile || len(secondGot.Xlsx) != 0 || secondGot.Status != "skipped" || secondGot.Error != "no webhook" {
		t.Fatalf("second report run wrong: %+v", secondGot)
	}

	list, err := pg.ListReportRuns(ctx, 50)
	if err != nil {
		t.Fatalf("list report runs: %v", err)
	}
	foundFirst, foundSecond := false, false
	for _, item := range list {
		if item.ID == first.ID {
			foundFirst = true
			if len(item.Xlsx) != 0 {
				t.Fatalf("list must not include xlsx bytes: %d", len(item.Xlsx))
			}
			if !item.HasFile || item.SizeBytes != len(xlsxBytes) {
				t.Fatalf("list file metadata wrong: %+v", item)
			}
		}
		if item.ID == second.ID {
			foundSecond = true
			if item.HasFile {
				t.Fatalf("second run should not have a file: %+v", item)
			}
		}
	}
	if !foundFirst || !foundSecond {
		t.Fatalf("runs missing from list: first=%v second=%v", foundFirst, foundSecond)
	}
	// Ordering: newest generated_at first (second was generated one second later).
	secondIndex, firstIndex := -1, -1
	for i, item := range list {
		if item.ID == second.ID {
			secondIndex = i
		}
		if item.ID == first.ID {
			firstIndex = i
		}
	}
	if secondIndex < 0 || firstIndex < 0 || secondIndex > firstIndex {
		t.Fatalf("list should be newest first: second=%d first=%d", secondIndex, firstIndex)
	}
	// Limit is respected.
	if limited, err := pg.ListReportRuns(ctx, 1); err != nil || len(limited) != 1 {
		t.Fatalf("limit=1: len=%d err=%v", len(limited), err)
	}
	// Tenant isolation.
	if _, otherFound, _ := pg.GetReportRun(other, first.ID); otherFound {
		t.Fatal("report run leaked to another tenant")
	}
	if otherRuns, _ := pg.ListReportRuns(other, 50); len(otherRuns) != 0 {
		t.Fatalf("report runs leaked to another tenant: %+v", otherRuns)
	}
	if _, found, _ := pg.GetReportRun(ctx, "rpt_pg_missing_"+suffix); found {
		t.Fatal("missing report run should not be found")
	}
	// Sanity: id contains the run suffix (keeps the test repeatable).
	if !strings.Contains(first.ID, suffix) {
		t.Fatalf("unexpected run id: %s", first.ID)
	}
}
