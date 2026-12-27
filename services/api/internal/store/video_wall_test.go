package store_test

import (
	"context"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// P54: video-wall presets are tenant-scoped.
func TestVideoWallPresetTenantIsolation(t *testing.T) {
	memory := store.NewMemory(100)
	ctxA := store.WithTenant(context.Background(), "tenant_a")
	ctxB := store.WithTenant(context.Background(), "tenant_b")

	now := time.Now().UTC()
	preset := model.VideoWallPreset{
		ID: "wall_1", Name: "A 的巡逻", Layout: 4, DwellSeconds: 10,
		CameraIDs: []string{"cam_001"}, AutoRotate: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := memory.CreateVideoWallPreset(ctxA, preset); err != nil {
		t.Fatalf("create: %v", err)
	}

	// Tenant A sees it; tenant B does not.
	listA, err := memory.ListVideoWallPresets(ctxA)
	if err != nil || len(listA) != 1 || listA[0].TenantID != "tenant_a" {
		t.Fatalf("tenant A list: %+v err=%v", listA, err)
	}
	listB, err := memory.ListVideoWallPresets(ctxB)
	if err != nil || len(listB) != 0 {
		t.Fatalf("tenant B must not see tenant A presets: %+v err=%v", listB, err)
	}
	if _, found, _ := memory.GetVideoWallPreset(ctxB, "wall_1"); found {
		t.Fatal("tenant B get must not find tenant A preset")
	}
	if updated, _ := memory.UpdateVideoWallPreset(ctxB, preset); updated {
		t.Fatal("tenant B must not update tenant A preset")
	}
	if deleted, _ := memory.DeleteVideoWallPreset(ctxB, "wall_1"); deleted {
		t.Fatal("tenant B must not delete tenant A preset")
	}

	// Tenant A can update, then delete.
	preset.Layout = 9
	preset.UpdatedAt = now.Add(time.Minute)
	if updated, _ := memory.UpdateVideoWallPreset(ctxA, preset); !updated {
		t.Fatal("tenant A update failed")
	}
	got, found, _ := memory.GetVideoWallPreset(ctxA, "wall_1")
	if !found || got.Layout != 9 {
		t.Fatalf("tenant A get after update: %+v found=%v", got, found)
	}
	if deleted, _ := memory.DeleteVideoWallPreset(ctxA, "wall_1"); !deleted {
		t.Fatal("tenant A delete failed")
	}
	if listA, _ = memory.ListVideoWallPresets(ctxA); len(listA) != 0 {
		t.Fatalf("preset still listed after delete: %+v", listA)
	}
}
