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

// TestPostgresSceneAssets covers P68 persistence: imported glTF bytes, JSONB
// bounds/hints/metadata, applied transform updates, ordering and tenant isolation.
func TestPostgresSceneAssets(t *testing.T) {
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
	other := store.WithTenant(ctx, "tenant_p68_other")
	gltfA := []byte(`{"asset":{"version":"2.0","generator":"test-A"},"nodes":[]}`)
	gltfB := []byte(`{"asset":{"version":"2.0","generator":"test-B"}}`)

	first := model.SceneAsset{
		ID: "ast_pg_" + suffix + "_a", Name: "园区楼宇", Kind: "building", SourceFormat: "geojson",
		Filename: "buildings.geojson", SizeBytes: 1234, Gltf: gltfA, GltfSizeBytes: len(gltfA),
		ObjectCount: 3, VertexCount: 84, TriangleCount: 36,
		Bounds:          map[string]float64{"min_x": -130, "max_x": -82, "min_y": -100, "max_y": -20, "min_z": 0, "max_z": 18},
		LODHints:        map[string]any{"strategy": "distance", "levels": []any{map[string]any{"level": 0, "max_distance_m": 150}}},
		InstancingHints: map[string]any{"recommended": true, "groups": []any{map[string]any{"count": 2}}},
		Metadata:        map[string]any{"coordinate_mode": "local", "features": 3},
		Applied:         true, Transform: model.SiteModelXform{X: 1.5, Y: 0, Z: -2, RotationY: 45, Scale: 1.5},
		CreatedBy: "admin", CreatedAt: now, UpdatedAt: now,
	}
	second := model.SceneAsset{
		ID: "ast_pg_" + suffix + "_b", Name: "仓库模型", Kind: "prop", SourceFormat: "obj",
		Filename: "warehouse.obj", SizeBytes: 512, Gltf: gltfB, GltfSizeBytes: len(gltfB),
		ObjectCount: 1, VertexCount: 36, TriangleCount: 12,
		Bounds:   map[string]float64{"min_x": 15, "max_x": 35, "min_y": 15, "max_y": 35, "min_z": 0, "max_z": 12},
		LODHints: map[string]any{"strategy": "distance"}, InstancingHints: map[string]any{"recommended": false},
		Metadata: map[string]any{"faces": 6}, Applied: false, Transform: model.SiteModelXform{Scale: 1},
		CreatedBy: "admin", CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second),
	}
	if err := pg.CreateSceneAsset(ctx, first); err != nil {
		t.Fatalf("create first asset: %v", err)
	}
	if err := pg.CreateSceneAsset(ctx, second); err != nil {
		t.Fatalf("create second asset: %v", err)
	}
	got, found, err := pg.GetSceneAsset(ctx, first.ID)
	if err != nil || !found {
		t.Fatalf("get scene asset: found=%v err=%v", found, err)
	}
	if got.Name != first.Name || got.Kind != "building" || got.SourceFormat != "geojson" || got.Filename != first.Filename ||
		got.SizeBytes != first.SizeBytes || got.GltfSizeBytes != len(gltfA) || !bytes.Equal(got.Gltf, gltfA) ||
		got.ObjectCount != 3 || got.VertexCount != 84 || got.TriangleCount != 36 ||
		got.Bounds["min_x"] != -130 || got.Bounds["max_z"] != 18 || !got.Applied ||
		got.Transform.X != 1.5 || got.Transform.RotationY != 45 || got.Transform.Scale != 1.5 ||
		got.CreatedBy != "admin" || got.TenantID != model.DefaultTenantID || !got.CreatedAt.Equal(now) {
		t.Fatalf("scene asset round-trip wrong: %+v", got)
	}
	if got.LODHints["strategy"] != "distance" || got.InstancingHints["recommended"] != true || got.Metadata["coordinate_mode"] != "local" {
		t.Fatalf("jsonb hints/metadata round-trip wrong: %+v %+v %+v", got.LODHints, got.InstancingHints, got.Metadata)
	}

	// List: metadata only, newest first.
	items, err := pg.ListSceneAssets(ctx)
	if err != nil {
		t.Fatalf("list assets: %v", err)
	}
	firstIndex, secondIndex := -1, -1
	for i, item := range items {
		if item.ID == first.ID {
			firstIndex = i
			if len(item.Gltf) != 0 {
				t.Fatalf("list must not include gltf bytes: %d", len(item.Gltf))
			}
			if !item.Applied || item.GltfSizeBytes != len(gltfA) || item.ObjectCount != 3 {
				t.Fatalf("list metadata wrong: %+v", item)
			}
		}
		if item.ID == second.ID {
			secondIndex = i
		}
	}
	if firstIndex < 0 || secondIndex < 0 || secondIndex > firstIndex {
		t.Fatalf("assets list should be newest first and contain both: first=%d second=%d", firstIndex, secondIndex)
	}

	// Update applied/transform/name — glTF bytes are retained.
	update := got
	update.Name = "园区楼宇（已应用）"
	update.Applied = false
	update.Transform = model.SiteModelXform{X: 3, Y: 1, Z: 0, RotationY: 0, Scale: 2}
	update.UpdatedAt = now.Add(2 * time.Minute)
	updated, err := pg.UpdateSceneAsset(ctx, update)
	if err != nil || !updated {
		t.Fatalf("update scene asset: updated=%v err=%v", updated, err)
	}
	after, _, _ := pg.GetSceneAsset(ctx, first.ID)
	if after.Name != update.Name || after.Applied || after.Transform.Scale != 2 || after.Transform.X != 3 ||
		!bytes.Equal(after.Gltf, gltfA) || after.GltfSizeBytes != len(gltfA) || !after.CreatedAt.Equal(now) || after.CreatedBy != "admin" {
		t.Fatalf("scene asset update wrong: %+v", after)
	}

	// Tenant isolation.
	if _, otherFound, _ := pg.GetSceneAsset(other, first.ID); otherFound {
		t.Fatal("scene asset leaked to another tenant")
	}
	if otherList, _ := pg.ListSceneAssets(other); len(otherList) != 0 {
		t.Fatalf("scene assets leaked to another tenant: %+v", otherList)
	}
	if updated, _ := pg.UpdateSceneAsset(other, update); updated {
		t.Fatal("other tenant must not update scene asset")
	}
	if deleted, _ := pg.DeleteSceneAsset(other, first.ID); deleted {
		t.Fatal("other tenant must not delete scene asset")
	}
	// Delete.
	if deleted, err := pg.DeleteSceneAsset(ctx, first.ID); err != nil || !deleted {
		t.Fatalf("delete scene asset: deleted=%v err=%v", deleted, err)
	}
	if _, found, _ := pg.GetSceneAsset(ctx, first.ID); found {
		t.Fatal("scene asset still found after delete")
	}
	if deleted, _ := pg.DeleteSceneAsset(ctx, first.ID); deleted {
		t.Fatal("second delete should be false")
	}
	if _, found, _ := pg.GetSceneAsset(ctx, "ast_pg_missing_"+suffix); found {
		t.Fatal("missing asset should not be found")
	}
}
