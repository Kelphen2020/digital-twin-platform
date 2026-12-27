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

// TestPostgresWallRecordingAdapters exercises the PostgreSQL implementations of
// P54 (video wall presets), P55 (recording segments) and P56 (ONVIF/GB28181
// metadata). Skipped unless PG_TEST_URL is set.
func TestPostgresWallRecordingAdapters(t *testing.T) {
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
	other := store.WithTenant(ctx, "tenant_it_other")

	// ---- P54: video wall presets ----
	preset := model.VideoWallPreset{
		ID: "wall_it_" + suffix, Name: "it 巡逻", Layout: 9, DwellSeconds: 20,
		CameraIDs: []string{"cam_001", "cam_002"}, AutoRotate: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := pg.CreateVideoWallPreset(ctx, preset); err != nil {
		t.Fatalf("create preset: %v", err)
	}
	got, found, err := pg.GetVideoWallPreset(ctx, preset.ID)
	if err != nil || !found || got.Layout != 9 || len(got.CameraIDs) != 2 || !got.AutoRotate {
		t.Fatalf("get preset: %+v found=%v err=%v", got, found, err)
	}
	list, err := pg.ListVideoWallPresets(ctx)
	if err != nil || !containsPreset(list, preset.ID) {
		t.Fatalf("list presets: %v %+v", err, list)
	}
	if otherList, _ := pg.ListVideoWallPresets(other); containsPreset(otherList, preset.ID) {
		t.Fatal("preset leaked into another tenant")
	}
	if _, otherFound, _ := pg.GetVideoWallPreset(other, preset.ID); otherFound {
		t.Fatal("other tenant get must not see the preset")
	}
	preset.Layout = 4
	preset.Name = "it 巡逻改"
	preset.UpdatedAt = now.Add(time.Minute)
	if updated, err := pg.UpdateVideoWallPreset(ctx, preset); err != nil || !updated {
		t.Fatalf("update preset: %v %v", updated, err)
	}
	if got, _, _ := pg.GetVideoWallPreset(ctx, preset.ID); got.Layout != 4 || got.Name != "it 巡逻改" {
		t.Fatalf("update not persisted: %+v", got)
	}
	if deleted, err := pg.DeleteVideoWallPreset(ctx, preset.ID); err != nil || !deleted {
		t.Fatalf("delete preset: %v %v", deleted, err)
	}
	if _, found, _ := pg.GetVideoWallPreset(ctx, preset.ID); found {
		t.Fatal("preset still found after delete")
	}

	// ---- P55: recording segments ----
	seg := model.RecordingSegment{
		ID: "rec_it_" + suffix, CameraID: "cam_001", CameraCode: "CAM-001",
		FileName:  "cam_001/it_" + suffix + ".mp4",
		StartedAt: now.Add(-2 * time.Minute), EndedAt: now.Add(-1 * time.Minute),
		DurationSeconds: 60, SizeBytes: 12345, CreatedAt: now,
	}
	added, err := pg.AddRecordingSegment(ctx, seg)
	if err != nil || !added {
		t.Fatalf("add recording: %v %v", added, err)
	}
	if again, err := pg.AddRecordingSegment(ctx, seg); err != nil || again {
		t.Fatalf("duplicate recording must be ignored: %v %v", again, err)
	}
	if segs, err := pg.ListRecordingSegments(ctx, store.RecordingFilter{CameraID: "cam_001", Limit: 100}); err != nil || !containsRecording(segs, seg.ID) {
		t.Fatalf("list recordings: %v %+v", err, segs)
	}
	// Window that excludes the segment.
	if segs, _ := pg.ListRecordingSegments(ctx, store.RecordingFilter{CameraID: "cam_001", From: now, To: now.Add(time.Hour)}); containsRecording(segs, seg.ID) {
		t.Fatal("segment should be outside the from/to window")
	}
	if otherSegs, _ := pg.ListRecordingSegments(other, store.RecordingFilter{CameraID: "cam_001"}); containsRecording(otherSegs, seg.ID) {
		t.Fatal("recording leaked into another tenant")
	}
	removed, err := pg.DeleteRecordingSegmentsBefore(ctx, now)
	if err != nil || !containsRecording(removed, seg.ID) {
		t.Fatalf("delete recordings before: %v (removed=%d)", err, len(removed))
	}
	if segs, _ := pg.ListRecordingSegments(ctx, store.RecordingFilter{CameraID: "cam_001", Limit: 100}); containsRecording(segs, seg.ID) {
		t.Fatal("recording still listed after purge")
	}

	// ---- P56: ONVIF / GB28181 metadata ----
	onvifDevice := model.OnvifDevice{
		CameraID: "cam_001", Endpoint: "http://10.0.0.9/onvif/device_service",
		Manufacturer: "Acme", Model: "CAM-X1", FirmwareVersion: "1.2.3", SerialNumber: "SN-1",
		HardwareID: "HW-1", ProfileToken: "main", ProfileName: "Main", StreamURI: "rtsp://u:***@10.0.0.9/live",
		UpdatedAt: now,
	}
	if err := pg.SaveOnvifDevice(ctx, onvifDevice); err != nil {
		t.Fatalf("save onvif: %v", err)
	}
	// Upsert on the same camera keeps one row and applies the new values.
	onvifDevice.Model = "CAM-X2"
	onvifDevice.UpdatedAt = now.Add(time.Minute)
	if err := pg.SaveOnvifDevice(ctx, onvifDevice); err != nil {
		t.Fatalf("upsert onvif: %v", err)
	}
	gotOnvif, found, err := pg.GetOnvifDevice(ctx, "cam_001")
	if err != nil || !found || gotOnvif.Model != "CAM-X2" || gotOnvif.ProfileToken != "main" || gotOnvif.SerialNumber != "SN-1" {
		t.Fatalf("get onvif: %+v found=%v err=%v", gotOnvif, found, err)
	}
	if _, otherFound, _ := pg.GetOnvifDevice(other, "cam_001"); otherFound {
		t.Fatal("onvif metadata leaked into another tenant")
	}
	if deleted, err := pg.DeleteOnvifDevice(ctx, "cam_001"); err != nil || !deleted {
		t.Fatalf("delete onvif: %v %v", deleted, err)
	}
	if _, found, _ := pg.GetOnvifDevice(ctx, "cam_001"); found {
		t.Fatal("onvif metadata still found after delete")
	}

	gb := model.GB28181Device{
		ID: "gb_it_" + suffix, CameraID: "cam_002", CameraCode: "CAM-002",
		DeviceID: "34020000001320000001", ChannelID: "34020000001320000001",
		App: "rtp", Stream: "34020000001320000001_34020000001320000001",
		SourceURI: "rtsp://127.0.0.1:554/rtp/x", CreatedAt: now, UpdatedAt: now,
	}
	if err := pg.SaveGB28181Device(ctx, gb); err != nil {
		t.Fatalf("save gb28181: %v", err)
	}
	// Upsert on (tenant, camera, app, stream) keeps the original id.
	gb2 := gb
	gb2.ID = "gb_it_dup_" + suffix
	gb2.CreatedAt = now.Add(time.Minute)
	gb2.UpdatedAt = now.Add(time.Minute)
	gb2.SourceURI = "rtsp://127.0.0.1:554/rtp/y"
	if err := pg.SaveGB28181Device(ctx, gb2); err != nil {
		t.Fatalf("upsert gb28181: %v", err)
	}
	listGB, err := pg.ListGB28181Devices(ctx)
	if err != nil {
		t.Fatalf("list gb28181: %v", err)
	}
	count := 0
	for _, d := range listGB {
		if d.CameraID == "cam_002" && d.App == "rtp" {
			count++
			if d.ID != gb.ID || d.SourceURI != "rtsp://127.0.0.1:554/rtp/y" || d.DeviceID != gb.DeviceID {
				t.Fatalf("gb28181 upsert wrong: %+v", d)
			}
		}
	}
	if count != 1 {
		t.Fatalf("expected a single gb28181 binding for the tuple, got %d", count)
	}
	if otherGB, _ := pg.ListGB28181Devices(other); len(otherGB) != 0 {
		t.Fatalf("gb28181 bindings leaked into another tenant: %+v", otherGB)
	}
	if deleted, err := pg.DeleteGB28181Device(ctx, gb.ID); err != nil || !deleted {
		t.Fatalf("delete gb28181: %v %v", deleted, err)
	}
	if deleted, _ := pg.DeleteGB28181Device(other, gb.ID); deleted {
		t.Fatal("other tenant must not delete the binding")
	}

	// Helpers ensure strings don't cause false positives in our ID checks.
	_ = strings.TrimSpace
	_ = suffix
}

func containsPreset(list []model.VideoWallPreset, id string) bool {
	for _, item := range list {
		if item.ID == id {
			return true
		}
	}
	return false
}

func containsRecording(list []model.RecordingSegment, id string) bool {
	for _, item := range list {
		if item.ID == id {
			return true
		}
	}
	return false
}
