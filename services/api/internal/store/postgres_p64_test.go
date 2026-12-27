package store_test

import (
	"context"
	"os"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// TestPostgresComplianceRetentionAndTrace covers P64 persistence: audit-log
// retention purge (tenant-scoped) and screen-trace records.
func TestPostgresComplianceRetentionAndTrace(t *testing.T) {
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
	other := store.WithTenant(ctx, "tenant_p64_other")

	// Seed three audit entries: 200d old (purgeable at 180d), 100d old and recent.
	oldID := "aud_pg_p64_old_" + suffix
	midID := "aud_pg_p64_mid_" + suffix
	newID := "aud_pg_p64_new_" + suffix
	for _, entry := range []model.AuditEntry{
		{ID: oldID, At: now.Add(-200 * 24 * time.Hour), Actor: "admin", Action: "p64.pg.legacy", Resource: "pgtest"},
		{ID: midID, At: now.Add(-100 * 24 * time.Hour), Actor: "admin", Action: "p64.pg.legacy", Resource: "pgtest"},
		{ID: newID, At: now.Add(-1 * 24 * time.Hour), Actor: "admin", Action: "p64.pg.legacy", Resource: "pgtest"},
	} {
		if err := pg.AddAudit(ctx, entry); err != nil {
			t.Fatalf("seed audit: %v", err)
		}
	}
	// Another tenant's old entry must not be removed by the default tenant purge.
	otherOldID := "aud_pg_p64_other_" + suffix
	if err := pg.AddAudit(other, model.AuditEntry{ID: otherOldID, At: now.Add(-300 * 24 * time.Hour), Actor: "admin", Action: "p64.pg.other", Resource: "pgtest"}); err != nil {
		t.Fatalf("seed other audit: %v", err)
	}
	purged, err := pg.PurgeAuditBefore(ctx, now.Add(-180*24*time.Hour))
	if err != nil {
		t.Fatalf("purge audit: %v", err)
	}
	if purged < 1 {
		t.Fatalf("expected at least the 200d entry to be purged, got %d", purged)
	}
	entries, err := pg.ListAudit(ctx, model.AuditFilter{Limit: 200, Action: "p64.pg.legacy"})
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	hasOld, hasMid, hasNew := false, false, false
	for _, entry := range entries {
		switch entry.ID {
		case oldID:
			hasOld = true
		case midID:
			hasMid = true
		case newID:
			hasNew = true
		}
	}
	if hasOld {
		t.Fatal("200d audit entry should be purged")
	}
	if !hasMid || !hasNew {
		t.Fatalf("audit entries inside the retention window were removed: mid=%v new=%v", hasMid, hasNew)
	}
	otherEntries, _ := pg.ListAudit(other, model.AuditFilter{Limit: 20, Action: "p64.pg.other"})
	if len(otherEntries) != 1 || otherEntries[0].ID != otherOldID {
		t.Fatalf("tenant purge must not remove another tenant's audit entries: %+v", otherEntries)
	}
	// Purging another tenant with the default context removes its old entry only.
	otherPurged, err := pg.PurgeAuditBefore(other, now.Add(-180*24*time.Hour))
	if err != nil || otherPurged != 1 {
		t.Fatalf("purge other tenant: purged=%d err=%v", otherPurged, err)
	}

	// Screen traces: create, get by code, tenant isolation.
	trace := model.ScreenTrace{Code: "trc_pg_" + suffix, Actor: "operator", Path: "/wall", Note: "测试截图", UserAgent: "p64-test", CreatedAt: now}
	if err := pg.CreateScreenTrace(ctx, trace); err != nil {
		t.Fatalf("create screen trace: %v", err)
	}
	got, found, err := pg.GetScreenTrace(ctx, trace.Code)
	if err != nil || !found {
		t.Fatalf("get screen trace: found=%v err=%v", found, err)
	}
	if got.Actor != "operator" || got.Path != "/wall" || got.Note != "测试截图" || got.UserAgent != "p64-test" || got.TenantID != model.DefaultTenantID || !got.CreatedAt.Equal(now) {
		t.Fatalf("screen trace round-trip wrong: %+v", got)
	}
	if _, otherFound, _ := pg.GetScreenTrace(other, trace.Code); otherFound {
		t.Fatal("screen trace leaked to another tenant")
	}
	if _, found, _ := pg.GetScreenTrace(ctx, "trc_pg_missing_"+suffix); found {
		t.Fatal("missing screen trace should not be found")
	}
	if err := pg.CreateScreenTrace(other, model.ScreenTrace{Code: "trc_pg_other_" + suffix, Actor: "viewer", Path: "/", CreatedAt: now}); err != nil {
		t.Fatalf("create other trace: %v", err)
	}
	if _, found, _ := pg.GetScreenTrace(ctx, "trc_pg_other_"+suffix); found {
		t.Fatal("other tenant's screen trace must not be visible")
	}
}
