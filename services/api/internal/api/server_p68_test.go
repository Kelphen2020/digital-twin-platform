package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"strings"
	"testing"
)

func p68Sample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile("../../../../docs/examples/assets/" + name)
	if err != nil {
		t.Fatalf("read sample %s: %v", name, err)
	}
	return data
}

func p68Multipart(t *testing.T, url, token string, fields map[string]string, filename string, data []byte) (int, []byte) {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatalf("write field: %v", err)
		}
	}
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatalf("write file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	req, _ := http.NewRequest(http.MethodPost, url+"/api/scene/assets", &buf)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("multipart upload: %v", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, body
}

func TestSceneAssetPipelineAPI(t *testing.T) {
	ts, _, _ := newP63Server(t)
	admin := login(t, ts, "admin", "Admin@123456")
	viewer := login(t, ts, "viewer", "Viewer@123")

	// Baseline scene config: static site model only.
	status, body := authorized(t, http.MethodGet, ts.URL+"/api/scene/config", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "site-overview") || !strings.Contains(string(body), `"applied_count":0`) || !strings.Contains(string(body), "conventions") {
		t.Fatalf("baseline scene config: %d %.400s", status, body)
	}
	if status, _ := doRawJSON(t, http.MethodGet, ts.URL+"/api/scene/config", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated scene config should be 401, got %d", status)
	}

	// 1) GeoJSON multipart upload, applied immediately.
	geo := p68Sample(t, "sample_buildings.geojson")
	status, body = p68Multipart(t, ts.URL, admin, map[string]string{"name": "园区楼宇", "kind": "building", "apply": "true", "default_height": "12"}, "sample_buildings.geojson", geo)
	if status != http.StatusCreated {
		t.Fatalf("geojson import: %d %s", status, body)
	}
	var created struct {
		Item struct {
			ID              string             `json:"id"`
			Name            string             `json:"name"`
			Kind            string             `json:"kind"`
			SourceFormat    string             `json:"source_format"`
			Filename        string             `json:"filename"`
			SizeBytes       int                `json:"size_bytes"`
			GltfSizeBytes   int                `json:"gltf_size_bytes"`
			ObjectCount     int                `json:"object_count"`
			VertexCount     int                `json:"vertex_count"`
			TriangleCount   int                `json:"triangle_count"`
			Bounds          map[string]float64 `json:"bounds"`
			LODHints        map[string]any     `json:"lod_hints"`
			InstancingHints map[string]any     `json:"instancing_hints"`
			Applied         bool               `json:"applied"`
			Transform       struct {
				Scale float64 `json:"scale"`
			} `json:"transform"`
			CreatedBy string `json:"created_by"`
		} `json:"item"`
		GltfURL string `json:"gltf_url"`
	}
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode geojson import: %v", err)
	}
	asset := created.Item
	if !strings.HasPrefix(asset.ID, "ast_") || asset.Name != "园区楼宇" || asset.Kind != "building" || asset.SourceFormat != "geojson" ||
		asset.Filename != "sample_buildings.geojson" || asset.SizeBytes != len(geo) || asset.GltfSizeBytes <= 0 ||
		asset.ObjectCount != 3 || asset.TriangleCount != 36 || asset.VertexCount == 0 || asset.Bounds["min_x"] != -130 ||
		asset.Bounds["max_z"] != 18 || !asset.Applied || asset.Transform.Scale != 1 || asset.CreatedBy != "admin" {
		t.Fatalf("geojson asset wrong: %+v", asset)
	}
	if asset.LODHints["strategy"] != "distance" || len(asset.LODHints["levels"].([]any)) != 3 {
		t.Fatalf("LOD hints wrong: %+v", asset.LODHints)
	}
	if asset.InstancingHints["recommended"] != true {
		t.Fatalf("instancing hint should be recommended: %+v", asset.InstancingHints)
	}
	if !strings.Contains(created.GltfURL, "/api/scene/assets/"+asset.ID+"/model.gltf") || !strings.Contains(created.GltfURL, "tenant=default") {
		t.Fatalf("gltf_url wrong: %s", created.GltfURL)
	}

	// List (viewer can read; metadata only).
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/scene/assets", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), asset.ID) || !strings.Contains(string(body), `"total":1`) || strings.Contains(string(body), `"gltf":`) {
		t.Fatalf("asset list wrong: %d %.400s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/scene/assets/"+asset.ID, viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), "gltf_url") || !strings.Contains(string(body), "lod_hints") {
		t.Fatalf("asset get: %d %.300s", status, body)
	}
	if status, _ := authorized(t, http.MethodGet, ts.URL+"/api/scene/assets/ast_missing", viewer, nil); status != http.StatusNotFound {
		t.Fatalf("missing asset should be 404, got %d", status)
	}

	// The model.gltf endpoint is public (GLTFLoader cannot send Authorization),
	// tenant comes from ?tenant=. Validate the glTF JSON + embedded buffer.
	resp, err := http.Get(ts.URL + created.GltfURL)
	if err != nil {
		t.Fatalf("public gltf fetch: %v", err)
	}
	gltfBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "model/gltf+json") {
		t.Fatalf("gltf fetch: %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if len(gltfBody) != asset.GltfSizeBytes {
		t.Fatalf("gltf size = %d want %d", len(gltfBody), asset.GltfSizeBytes)
	}
	var gltfDoc struct {
		Asset struct {
			Version string `json:"version"`
		} `json:"asset"`
		Nodes []struct {
			Name string `json:"name"`
		} `json:"nodes"`
		Buffers []struct {
			URI        string `json:"uri"`
			ByteLength int    `json:"byteLength"`
		} `json:"buffers"`
	}
	if err := json.Unmarshal(gltfBody, &gltfDoc); err != nil {
		t.Fatalf("gltf is not valid JSON: %v", err)
	}
	if gltfDoc.Asset.Version != "2.0" || len(gltfDoc.Nodes) != 3 || len(gltfDoc.Buffers) != 1 ||
		!strings.HasPrefix(gltfDoc.Buffers[0].URI, "data:application/octet-stream;base64,") || gltfDoc.Buffers[0].ByteLength == 0 {
		t.Fatalf("gltf document invalid: %+v", gltfDoc)
	}
	if resp, err := http.Get(ts.URL + "/api/scene/assets/ast_missing/model.gltf"); err != nil || resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing model.gltf should be 404, got %v err=%v", resp, err)
	}

	// Applied asset appears in /api/site & /api/scene/config.
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/site", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), asset.ID) || !strings.Contains(string(body), "site-overview") || !strings.Contains(string(body), "model.gltf") {
		t.Fatalf("/api/site should include the applied asset: %d %.400s", status, body)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/scene/config", viewer, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"applied_count":1`) || !strings.Contains(string(body), `"hints"`) {
		t.Fatalf("scene config after apply: %d %.300s", status, body)
	}

	// 2) OBJ JSON upload (not applied), then apply with transform, unapply.
	obj := p68Sample(t, "sample_prop.obj")
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/scene/assets", admin, map[string]any{
		"name": "仓库模型", "kind": "prop", "format": "obj", "content": string(obj), "apply": false,
	})
	if status != http.StatusCreated {
		t.Fatalf("obj import: %d %s", status, body)
	}
	var objResp struct {
		Item struct {
			ID            string `json:"id"`
			SourceFormat  string `json:"source_format"`
			ObjectCount   int    `json:"object_count"`
			TriangleCount int    `json:"triangle_count"`
			Applied       bool   `json:"applied"`
		} `json:"item"`
	}
	_ = json.Unmarshal(body, &objResp)
	objID := objResp.Item.ID
	if objResp.Item.SourceFormat != "obj" || objResp.Item.ObjectCount != 1 || objResp.Item.TriangleCount != 12 || objResp.Item.Applied {
		t.Fatalf("obj asset wrong: %+v", objResp.Item)
	}
	// /api/site does not include an unapplied asset.
	_, body = authorized(t, http.MethodGet, ts.URL+"/api/site", viewer, nil)
	if strings.Contains(string(body), objID) {
		t.Fatal("unapplied asset should not be in /api/site")
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/scene/assets/"+objID+"/apply", admin, map[string]any{
		"applied": true, "transform": map[string]any{"x": 5, "y": 0, "z": -2, "rotation_y": 90, "scale": 2},
	})
	if status != http.StatusOK || !strings.Contains(string(body), `"applied":true`) || !strings.Contains(string(body), `"rotation_y":90`) || !strings.Contains(string(body), `"scale":2`) {
		t.Fatalf("apply asset: %d %.300s", status, body)
	}
	_, body = authorized(t, http.MethodGet, ts.URL+"/api/site", viewer, nil)
	if !strings.Contains(string(body), objID) {
		t.Fatal("applied obj asset should be in /api/site")
	}
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/scene/assets/"+objID+"/apply", admin, map[string]any{"applied": false})
	if status != http.StatusOK || !strings.Contains(string(body), `"applied":false`) {
		t.Fatalf("unapply asset: %d %.300s", status, body)
	}
	_, body = authorized(t, http.MethodGet, ts.URL+"/api/site", viewer, nil)
	if strings.Contains(string(body), objID) {
		t.Fatal("unapplied asset should be removed from /api/site")
	}
	// Invalid transform scale.
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/scene/assets/"+objID+"/apply", admin, map[string]any{"applied": true, "transform": map[string]any{"scale": -1}}); status != http.StatusBadRequest {
		t.Fatalf("negative scale should be 400, got %d", status)
	}

	// 3) DXF (simplified CAD) JSON upload with layer heights.
	dxf := p68Sample(t, "sample_floorplan.dxf")
	status, body = authorized(t, http.MethodPost, ts.URL+"/api/scene/assets", admin, map[string]any{
		"name": "厂房轮廓", "kind": "floor", "format": "cad", "content": string(dxf),
		"layer_heights": map[string]float64{"BUILDING": 22, "SHED": 6},
	})
	if status != http.StatusCreated {
		t.Fatalf("cad import: %d %s", status, body)
	}
	var cadResp struct {
		Item struct {
			ID           string             `json:"id"`
			SourceFormat string             `json:"source_format"`
			ObjectCount  int                `json:"object_count"`
			Bounds       map[string]float64 `json:"bounds"`
			Applied      bool               `json:"applied"`
			Metadata     map[string]any     `json:"metadata"`
		} `json:"item"`
	}
	_ = json.Unmarshal(body, &cadResp)
	if cadResp.Item.SourceFormat != "cad" || cadResp.Item.ObjectCount != 2 || cadResp.Item.Bounds["max_z"] != 22 || cadResp.Item.Applied {
		t.Fatalf("cad asset wrong: %+v", cadResp.Item)
	}

	// 4) Validation / permissions.
	if status, _ := p68Multipart(t, ts.URL, viewer, map[string]string{"name": "x"}, "x.geojson", geo); status != http.StatusForbidden {
		t.Fatalf("viewer import should be 403, got %d", status)
	}
	if status, _ := p68Multipart(t, ts.URL, admin, map[string]string{"format": "stl"}, "x.stl", []byte("solid x")); status != http.StatusBadRequest {
		t.Fatalf("unsupported format should be 400, got %d", status)
	}
	if status, _ := p68Multipart(t, ts.URL, admin, map[string]string{"kind": "alien"}, "x.geojson", geo); status != http.StatusBadRequest {
		t.Fatalf("bad kind should be 400, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/scene/assets", admin, map[string]any{"name": "empty", "format": "geojson"}); status != http.StatusBadRequest {
		t.Fatalf("empty import should be 400, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/scene/assets", admin, map[string]any{"name": "bad", "format": "geojson", "content": "not-json"}); status != http.StatusBadRequest {
		t.Fatalf("invalid payload should be 400, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/scene/assets", admin, map[string]any{"name": "big", "format": "geojson", "content": string(geo), "default_height": 999}); status != http.StatusBadRequest {
		t.Fatalf("too-large default_height should be 400, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/scene/assets/ast_missing/apply", admin, map[string]any{"applied": true}); status != http.StatusNotFound {
		t.Fatalf("apply missing asset should be 404, got %d", status)
	}
	if status, _ := authorized(t, http.MethodDelete, ts.URL+"/api/scene/assets/ast_missing", admin, nil); status != http.StatusNotFound {
		t.Fatalf("delete missing asset should be 404, got %d", status)
	}
	if status, _ := authorized(t, http.MethodPost, ts.URL+"/api/scene/assets", viewer, map[string]any{"name": "x", "format": "geojson", "content": string(geo)}); status != http.StatusForbidden {
		t.Fatalf("viewer JSON import should be 403, got %d", status)
	}

	// 5) Delete: asset removed, model 404, /api/site no longer lists it.
	if status, _ := authorized(t, http.MethodDelete, ts.URL+"/api/scene/assets/"+objID, admin, nil); status != http.StatusOK {
		t.Fatalf("delete obj asset: %d", status)
	}
	status, body = authorized(t, http.MethodGet, ts.URL+"/api/scene/assets", viewer, nil)
	if status != http.StatusOK || strings.Contains(string(body), objID) {
		t.Fatalf("deleted asset still listed: %d %.300s", status, body)
	}
	// Default asset (geo) remains applied: /api/site still has two models.
	_, body = authorized(t, http.MethodGet, ts.URL+"/api/site", viewer, nil)
	if !strings.Contains(string(body), asset.ID) || !strings.Contains(string(body), "site-overview") {
		t.Fatal("default site model or applied geojson asset missing from /api/site")
	}

	// 6) Audit trail.
	for _, action := range []string{"scene.asset.import", "scene.asset.apply", "scene.asset.unapply", "scene.asset.delete"} {
		status, resp := authorized(t, http.MethodGet, ts.URL+"/api/audit?action="+action+"&limit=20", admin, nil)
		if status != http.StatusOK || !strings.Contains(string(resp), action) {
			t.Fatalf("audit %s missing: %d %.200s", action, status, resp)
		}
	}
}
