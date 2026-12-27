package store_test

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/quality"
	"digital-twin-platform/api/internal/store"
)

// TestPostgresDeviceOps covers P61 persistence: maintenance profiles, quality
// checks (JSONB issues/metrics + sample bytes) and device tickets, plus tenant
// isolation and filters.
func TestPostgresDeviceOps(t *testing.T) {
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
	other := store.WithTenant(ctx, "tenant_p61_other")
	base := time.Date(2021, 3, 3, 8, 0, 0, 0, time.UTC)

	// ---- maintenance ----
	warranty := base.AddDate(1, 0, 0)
	lastMaint := base.Add(-40 * 24 * time.Hour)
	maint := model.CameraMaintenance{
		CameraID: "cam_006", CameraType: "ptz", Vendor: "Vendor-61", Model: "Model-61", Serial: "SN-" + suffix,
		InstallDate: &base, WarrantyUntil: &warranty, LastMaintenanceAt: &lastMaint,
		MaintenanceIntervalDays: 30, Contact: "张工", Note: "p61 pg test",
	}
	if err := pg.UpsertCameraMaintenance(ctx, maint); err != nil {
		t.Fatalf("upsert maintenance: %v", err)
	}
	gotMaint, found, err := pg.GetCameraMaintenance(ctx, "cam_006")
	if err != nil || !found {
		t.Fatalf("get maintenance: found=%v err=%v", found, err)
	}
	if gotMaint.CameraType != "ptz" || gotMaint.Vendor != "Vendor-61" || gotMaint.Serial != "SN-"+suffix ||
		gotMaint.MaintenanceIntervalDays != 30 || gotMaint.Contact != "张工" || gotMaint.WarrantyUntil == nil ||
		!gotMaint.WarrantyUntil.Equal(warranty) || gotMaint.LastMaintenanceAt == nil || !gotMaint.LastMaintenanceAt.Equal(lastMaint) {
		t.Fatalf("maintenance round-trip wrong: %+v", gotMaint)
	}
	// Update (upsert) changes fields, preserves row count.
	maint.CameraType = "dome"
	maint.MaintenanceIntervalDays = 90
	maint.WarrantyUntil = nil
	if err := pg.UpsertCameraMaintenance(ctx, maint); err != nil {
		t.Fatalf("update maintenance: %v", err)
	}
	gotMaint, _, _ = pg.GetCameraMaintenance(ctx, "cam_006")
	if gotMaint.CameraType != "dome" || gotMaint.MaintenanceIntervalDays != 90 || gotMaint.WarrantyUntil != nil {
		t.Fatalf("maintenance upsert did not update: %+v", gotMaint)
	}
	listMaint, err := pg.ListCameraMaintenance(ctx)
	if err != nil {
		t.Fatalf("list maintenance: %v", err)
	}
	foundMaint := false
	for _, item := range listMaint {
		if item.CameraID == "cam_006" && item.Vendor == "Vendor-61" {
			foundMaint = true
		}
	}
	if !foundMaint {
		t.Fatalf("maintenance missing from list: %+v", listMaint)
	}
	if _, otherFound, _ := pg.GetCameraMaintenance(other, "cam_006"); otherFound {
		t.Fatal("maintenance leaked to another tenant")
	}
	if otherList, _ := pg.ListCameraMaintenance(other); len(otherList) != 0 {
		t.Fatalf("maintenance leaked in other tenant list: %+v", otherList)
	}

	// ---- quality checks ----
	check := model.QualityCheck{
		ID: "qc_pg_" + suffix, CameraID: "cam_006", CameraCode: "CAM-006", Status: "failed", Score: 40,
		Source: "upload", Sample: []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3}, SampleContentType: "image/jpeg",
		Issues:    []quality.Issue{{Code: "occlusion", Severity: "failed", Message: "画面几乎无细节"}},
		Metrics:   quality.Metrics{Width: 640, Height: 360, Brightness: 128, Contrast: 0, Sharpness: 0, UniformRatio: 1},
		CreatedAt: base,
	}
	if err := pg.CreateQualityCheck(ctx, check); err != nil {
		t.Fatalf("create quality check: %v", err)
	}
	gotCheck, foundCheck, err := pg.GetQualityCheck(ctx, check.ID)
	if err != nil || !foundCheck {
		t.Fatalf("get quality check: found=%v err=%v", foundCheck, err)
	}
	if !bytes.Equal(gotCheck.Sample, check.Sample) || gotCheck.SampleContentType != "image/jpeg" || !gotCheck.HasSample ||
		gotCheck.Status != "failed" || gotCheck.Score != 40 || len(gotCheck.Issues) != 1 || gotCheck.Issues[0].Code != "occlusion" ||
		gotCheck.Metrics.Brightness != 128 || gotCheck.Metrics.UniformRatio != 1 {
		t.Fatalf("quality check round-trip wrong: %+v", gotCheck)
	}
	checks, err := pg.ListQualityChecks(ctx, store.QualityCheckFilter{CameraID: "cam_006", Limit: 50})
	if err != nil {
		t.Fatalf("list quality checks: %v", err)
	}
	foundCheckList := false
	for _, item := range checks {
		if item.ID != check.ID {
			continue
		}
		foundCheckList = true
		if len(item.Sample) != 0 {
			t.Fatalf("list quality checks must not include sample bytes: %d", len(item.Sample))
		}
		if !item.HasSample || item.Metrics.Width != 640 {
			t.Fatalf("list quality check metadata wrong: %+v", item)
		}
	}
	if !foundCheckList {
		t.Fatalf("quality check missing from list: %+v", checks)
	}
	if len(checks) > 50 {
		t.Fatalf("quality list limit not applied: %d", len(checks))
	}
	if _, otherFound, _ := pg.GetQualityCheck(other, check.ID); otherFound {
		t.Fatal("quality check leaked to another tenant")
	}
	if otherChecks, _ := pg.ListQualityChecks(other, store.QualityCheckFilter{CameraID: "cam_006"}); len(otherChecks) != 0 {
		t.Fatalf("quality checks leaked to other tenant: %+v", otherChecks)
	}

	// ---- device tickets ----
	ticket := model.DeviceTicket{
		ID: "dt_pg_" + suffix, CameraID: "cam_006", CameraCode: "CAM-006", Category: "quality", Severity: "critical",
		Title: "PG 质量工单", Description: "p61 ticket", Status: "open", Assignee: "运维组", SourceRef: check.ID,
		CreatedBy: "admin", CreatedAt: base, UpdatedAt: base,
	}
	if err := pg.CreateDeviceTicket(ctx, ticket); err != nil {
		t.Fatalf("create device ticket: %v", err)
	}
	gotTicket, foundTicket, err := pg.GetDeviceTicket(ctx, ticket.ID)
	if err != nil || !foundTicket || gotTicket.Title != ticket.Title || gotTicket.Status != "open" || gotTicket.SourceRef != check.ID || gotTicket.CreatedBy != "admin" {
		t.Fatalf("ticket round-trip wrong: %+v found=%v err=%v", gotTicket, foundTicket, err)
	}
	// Filter: camera + status + CameraIDs.
	byCam, _ := pg.ListDeviceTickets(ctx, store.DeviceTicketFilter{CameraID: "cam_006", Status: "open", Limit: 200})
	foundTicketList := false
	for _, item := range byCam {
		if item.ID == ticket.ID {
			foundTicketList = true
		}
	}
	if !foundTicketList {
		t.Fatalf("ticket missing from filtered list: %+v", byCam)
	}
	byIDs, _ := pg.ListDeviceTickets(ctx, store.DeviceTicketFilter{CameraIDs: []string{"cam_004", "cam_006"}, Limit: 200})
	foundByIDs := false
	for _, item := range byIDs {
		if item.ID == ticket.ID {
			foundByIDs = true
		}
		if item.CameraID == "cam_001" {
			t.Fatalf("CameraIDs filter leaked cam_001: %+v", item)
		}
	}
	if !foundByIDs {
		t.Fatalf("ticket missing from CameraIDs list: %+v", byIDs)
	}
	if openOnly, _ := pg.ListDeviceTickets(ctx, store.DeviceTicketFilter{Status: "resolved", CameraID: "cam_006"}); len(openOnly) != 0 {
		t.Fatalf("status filter should exclude open tickets: %+v", openOnly)
	}
	// Update: resolve sets closed_at; reopen clears it.
	resolved := now
	ticket.Status = "resolved"
	ticket.Assignee = "李工"
	ticket.ClosedAt = &resolved
	ticket.UpdatedAt = now
	if updated, err := pg.UpdateDeviceTicket(ctx, ticket); err != nil || !updated {
		t.Fatalf("update ticket: updated=%v err=%v", updated, err)
	}
	gotTicket, _, _ = pg.GetDeviceTicket(ctx, ticket.ID)
	if gotTicket.Status != "resolved" || gotTicket.Assignee != "李工" || gotTicket.ClosedAt == nil {
		t.Fatalf("ticket update wrong: %+v", gotTicket)
	}
	ticket.Status = "open"
	ticket.ClosedAt = nil
	ticket.UpdatedAt = now.Add(time.Minute)
	if _, err := pg.UpdateDeviceTicket(ctx, ticket); err != nil {
		t.Fatalf("reopen ticket: %v", err)
	}
	gotTicket, _, _ = pg.GetDeviceTicket(ctx, ticket.ID)
	if gotTicket.Status != "open" || gotTicket.ClosedAt != nil {
		t.Fatalf("ticket reopen should clear closed_at: %+v", gotTicket)
	}
	if updated, _ := pg.UpdateDeviceTicket(other, ticket); updated {
		t.Fatal("other tenant must not update ticket")
	}
	if _, otherFound, _ := pg.GetDeviceTicket(other, ticket.ID); otherFound {
		t.Fatal("ticket leaked to another tenant")
	}
	if otherTickets, _ := pg.ListDeviceTickets(other, store.DeviceTicketFilter{CameraIDs: []string{"cam_006"}}); len(otherTickets) != 0 {
		t.Fatalf("tickets leaked to other tenant: %+v", otherTickets)
	}
	if _, found, _ := pg.GetDeviceTicket(ctx, "dt_pg_missing_"+suffix); found {
		t.Fatal("missing ticket should not be found")
	}
	// Sanity: ticket IDs are unique and the suffix is queryable.
	if !strings.Contains(gotTicket.ID, suffix) {
		t.Fatalf("unexpected ticket id: %s", gotTicket.ID)
	}
}
