package assets

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func samplePath(name string) string {
	return filepath.Join("..", "..", "..", "..", "docs", "examples", "assets", name)
}

func readSample(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(samplePath(name))
	if err != nil {
		t.Fatalf("read sample %s: %v", name, err)
	}
	return data
}

// decodeGLTF parses the generated glTF and returns the document plus the raw
// embedded buffer (base64 decoded).
func decodeGLTF(t *testing.T, gltf []byte) (map[string]any, []byte) {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(gltf, &doc); err != nil {
		t.Fatalf("gltf is not valid JSON: %v", err)
	}
	asset, _ := doc["asset"].(map[string]any)
	if asset["version"] != "2.0" {
		t.Fatalf("asset.version = %v want 2.0", asset["version"])
	}
	buffers, _ := doc["buffers"].([]any)
	if len(buffers) != 1 {
		t.Fatalf("expected 1 embedded buffer, got %d", len(buffers))
	}
	buf, _ := buffers[0].(map[string]any)
	uri, _ := buf["uri"].(string)
	if !strings.HasPrefix(uri, "data:application/octet-stream;base64,") {
		t.Fatalf("buffer should be a base64 data URI, got %.40s", uri)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "data:application/octet-stream;base64,"))
	if err != nil {
		t.Fatalf("decode buffer: %v", err)
	}
	if int(buf["byteLength"].(float64)) != len(raw) {
		t.Fatalf("buffer byteLength=%v but decoded %d bytes", buf["byteLength"], len(raw))
	}
	for key, value := range doc {
		if key == "" {
			t.Fatal("empty key")
		}
		_ = value
	}
	return doc, raw
}

func assertGLTFStructure(t *testing.T, doc map[string]any, raw []byte, expectObjects int) {
	t.Helper()
	accessors, _ := doc["accessors"].([]any)
	views, _ := doc["bufferViews"].([]any)
	meshes, _ := doc["meshes"].([]any)
	nodes, _ := doc["nodes"].([]any)
	scenes, _ := doc["scenes"].([]any)
	if len(meshes) != expectObjects || len(nodes) != expectObjects {
		t.Fatalf("meshes=%d nodes=%d want %d", len(meshes), len(nodes), expectObjects)
	}
	if len(scenes) != 1 || len(accessors) != expectObjects*3 || len(views) != expectObjects*3 {
		t.Fatalf("scenes/accessors/views wrong: scenes=%d accessors=%d views=%d", len(scenes), len(accessors), len(views))
	}
	scene := scenes[0].(map[string]any)
	sceneNodes, _ := scene["nodes"].([]any)
	if len(sceneNodes) != expectObjects {
		t.Fatalf("scene nodes=%d want %d", len(sceneNodes), expectObjects)
	}
	// Every bufferView must fit in the buffer; every accessor must fit its view.
	for i, rawView := range views {
		view := rawView.(map[string]any)
		offset := int(view["byteOffset"].(float64))
		length := int(view["byteLength"].(float64))
		if offset < 0 || length <= 0 || offset+length > len(raw) {
			t.Fatalf("bufferView %d out of range: offset=%d length=%d buffer=%d", i, offset, length, len(raw))
		}
		if offset%4 != 0 {
			t.Fatalf("bufferView %d offset %d not 4-byte aligned", i, offset)
		}
	}
	totalTriangles := 0
	for m, rawMesh := range meshes {
		mesh := rawMesh.(map[string]any)
		prims := mesh["primitives"].([]any)
		prim := prims[0].(map[string]any)
		attrs := prim["attributes"].(map[string]any)
		posIdx := int(attrs["POSITION"].(float64))
		normIdx := int(attrs["NORMAL"].(float64))
		idxIdx := int(prim["indices"].(float64))
		pos := accessors[posIdx].(map[string]any)
		nrm := accessors[normIdx].(map[string]any)
		idx := accessors[idxIdx].(map[string]any)
		if pos["type"] != "VEC3" || nrm["type"] != "VEC3" || idx["type"] != "SCALAR" || pos["componentType"].(float64) != 5126 {
			t.Fatalf("mesh %d accessors wrong: %+v %+v %+v", m, pos, nrm, idx)
		}
		if len(pos["min"].([]any)) != 3 || len(pos["max"].([]any)) != 3 {
			t.Fatalf("POSITION accessor %d must have min/max", posIdx)
		}
		posCount := int(pos["count"].(float64))
		idxCount := int(idx["count"].(float64))
		if posCount == 0 || idxCount == 0 || idxCount%3 != 0 {
			t.Fatalf("mesh %d counts wrong: pos=%d idx=%d", m, posCount, idxCount)
		}
		if int(nrm["count"].(float64)) != posCount {
			t.Fatalf("mesh %d normal count != position count", m)
		}
		totalTriangles += idxCount / 3
		// Validate index values and vertex data via the buffer views.
		posView := views[int(pos["bufferView"].(float64))].(map[string]any)
		idxView := views[int(idx["bufferView"].(float64))].(map[string]any)
		posOff, idxOff := int(posView["byteOffset"].(float64)), int(idxView["byteOffset"].(float64))
		idxComp := int(idx["componentType"].(float64))
		for i := 0; i < idxCount; i++ {
			var value int
			if idxComp == 5123 {
				value = int(binary.LittleEndian.Uint16(raw[idxOff+i*2:]))
			} else {
				value = int(binary.LittleEndian.Uint32(raw[idxOff+i*4:]))
			}
			if value < 0 || value >= posCount {
				t.Fatalf("mesh %d index %d out of range (%d)", m, i, value)
			}
		}
		for i := 0; i < posCount*3; i++ {
			value := math.Float32frombits(binary.LittleEndian.Uint32(raw[posOff+i*4:]))
			if math.IsNaN(float64(value)) || math.IsInf(float64(value), 0) {
				t.Fatalf("mesh %d has non-finite position value", m)
			}
		}
	}
	_ = totalTriangles
	// Materials must be present (double-sided, PBR).
	materials, _ := doc["materials"].([]any)
	if len(materials) != 1 {
		t.Fatalf("expected 1 material, got %d", len(materials))
	}
}

func TestGeoJSONImportLocalMetres(t *testing.T) {
	data := readSample(t, "sample_buildings.geojson")
	res, err := Import("geojson", data, Options{OriginLat: 30.2741, OriginLng: 120.1551, DefaultHeight: 12})
	if err != nil {
		t.Fatalf("import geojson: %v", err)
	}
	if res.Format != "geojson" || res.ObjectCount != 3 {
		t.Fatalf("format/objects wrong: %+v", res)
	}
	if res.TriangleCount == 0 || res.VertexCount == 0 || len(res.GLTF) == 0 {
		t.Fatalf("empty geometry: %+v", res)
	}
	if res.Bounds["min_x"] != -130 || res.Bounds["max_x"] != -82 || res.Bounds["min_y"] != -100 || res.Bounds["max_y"] != -20 {
		t.Fatalf("bounds wrong: %+v", res.Bounds)
	}
	if res.Bounds["min_z"] != 0 || res.Bounds["max_z"] != 18 {
		t.Fatalf("height bounds wrong: %+v", res.Bounds)
	}
	doc, raw := decodeGLTF(t, res.GLTF)
	assertGLTFStructure(t, doc, raw, 3)
	// Instancing: two identical building prisms should be recommended as a group.
	if res.InstancingHints["recommended"] != true {
		t.Fatalf("instancing hint should be recommended for two identical buildings: %+v", res.InstancingHints)
	}
	groups, _ := res.InstancingHints["groups"].([]any)
	if len(groups) != 1 {
		t.Fatalf("expected 1 instancing group, got %d: %+v", len(groups), res.InstancingHints)
	}
	if groups[0].(map[string]any)["count"].(int) != 2 {
		t.Fatalf("instancing group count wrong: %+v", groups[0])
	}
	levels, _ := res.LODHints["levels"].([]any)
	if len(levels) != 3 || res.LODHints["strategy"] != "distance" {
		t.Fatalf("LOD hints wrong: %+v", res.LODHints)
	}
	if res.Metadata["coordinate_mode"] != "local" || res.Metadata["imported_features"].(int) != 3 {
		t.Fatalf("metadata wrong: %+v", res.Metadata)
	}
	// heights from properties: A/B=18, C=10 → max_z 18 captured above.
}

func TestGeoJSONWGS84Conversion(t *testing.T) {
	data := readSample(t, "sample_wgs84.geojson")
	res, err := Import("geojson", data, Options{OriginLat: 30.2741, OriginLng: 120.1551})
	if err != nil {
		t.Fatalf("import wgs84: %v", err)
	}
	if res.Metadata["coordinate_mode"] != "wgs84" {
		t.Fatalf("coordinate mode should auto-detect wgs84: %+v", res.Metadata)
	}
	if res.ObjectCount != 1 || res.Bounds["max_x"] <= 0 || res.Bounds["min_y"] < 0 {
		t.Fatalf("wgs84 conversion should produce local ENU bounds: %+v", res.Bounds)
	}
	// ~0.0002° lng at lat 30° ≈ 19 m; ~0.0002° lat ≈ 22 m.
	if res.Bounds["max_x"] < 15 || res.Bounds["max_x"] > 25 || res.Bounds["max_y"] < 18 || res.Bounds["max_y"] > 26 {
		t.Fatalf("wgs84 ENU conversion out of expected range: %+v", res.Bounds)
	}
	if res.Metadata["coordinate_mode"] == "local" {
		t.Fatal("should not treat near-origin coords as local metres")
	}
}

func TestOBJImport(t *testing.T) {
	data := readSample(t, "sample_prop.obj")
	res, err := Import("obj", data, Options{})
	if err != nil {
		t.Fatalf("import obj: %v", err)
	}
	if res.Format != "obj" || res.ObjectCount != 1 || res.TriangleCount != 12 {
		t.Fatalf("OBJ counts wrong: %+v", res)
	}
	if res.Bounds["min_x"] != 15 || res.Bounds["max_x"] != 35 || res.Bounds["min_z"] != 0 || res.Bounds["max_z"] != 12 || res.Bounds["min_y"] != 15 || res.Bounds["max_y"] != 35 {
		t.Fatalf("OBJ bounds (ENU) wrong: %+v", res.Bounds)
	}
	doc, raw := decodeGLTF(t, res.GLTF)
	assertGLTFStructure(t, doc, raw, 1)
	if res.InstancingHints["recommended"] != false {
		t.Fatalf("single OBJ group should not recommend instancing: %+v", res.InstancingHints)
	}
	// Negative/relative and quad faces + ignored vt/vn tokens are accepted.
	obj := "v 0 0 0\nv 1 0 0\nv 1 0 1\nv 0 0 1\nv 0 1 0\nv 1 1 0\nv 1 1 1\nv 0 1 1\nf 1/1/1 2/2/2 3/3/3 4/4/4\nf -8 -7 -6 -5\n"
	res2, err := Import("obj", []byte(obj), Options{})
	if err != nil || res2.TriangleCount != 4 {
		t.Fatalf("relative/quad OBJ parse failed: %+v err=%v", res2, err)
	}
}

func TestDXFImport(t *testing.T) {
	data := readSample(t, "sample_floorplan.dxf")
	res, err := Import("dxf", data, Options{DefaultHeight: 10, LayerHeights: map[string]float64{"BUILDING": 22, "SHED": 6}})
	if err != nil {
		t.Fatalf("import dxf: %v", err)
	}
	if res.Format != "cad" || res.ObjectCount != 2 {
		t.Fatalf("DXF counts wrong: %+v", res)
	}
	if res.Bounds["min_x"] != -150 || res.Bounds["max_x"] != -95 || res.Bounds["min_y"] != -90 || res.Bounds["max_y"] != -60 {
		t.Fatalf("DXF bounds wrong: %+v", res.Bounds)
	}
	if res.Bounds["max_z"] != 22 {
		t.Fatalf("DXF layer height max_z = %v want 22", res.Bounds["max_z"])
	}
	if res.Metadata["entities"].(int) != 2 || res.Metadata["imported"].(int) != 2 {
		t.Fatalf("DXF metadata wrong: %+v", res.Metadata)
	}
	doc, raw := decodeGLTF(t, res.GLTF)
	assertGLTFStructure(t, doc, raw, 2)

	// Open polylines are skipped; no closed loops → error.
	open := "0\nSECTION\n2\nENTITIES\n0\nLWPOLYLINE\n8\nX\n70\n0\n10\n0\n20\n0\n10\n5\n20\n0\n10\n5\n20\n5\n0\nENDSEC\n0\nEOF\n"
	if _, err := Import("dxf", []byte(open), Options{}); err == nil {
		t.Fatal("open-only DXF should fail")
	}
	// POLYLINE/VERTEX/SEQEND form is accepted.
	poly := "0\nSECTION\n2\nENTITIES\n0\nPOLYLINE\n8\nWALL\n70\n1\n0\nVERTEX\n10\n0\n20\n0\n0\nVERTEX\n10\n10\n20\n0\n0\nVERTEX\n10\n10\n20\n10\n0\nVERTEX\n10\n0\n20\n10\n0\nSEQEND\n0\nENDSEC\n0\nEOF\n"
	res3, err := Import("cad", []byte(poly), Options{DefaultHeight: 5})
	if err != nil || res3.ObjectCount != 1 || res3.TriangleCount != 12 {
		t.Fatalf("POLYLINE parse failed: %+v err=%v", res3, err)
	}
}

func TestImportErrorsAndLimits(t *testing.T) {
	if _, err := Import("stl", []byte("solid x"), Options{}); err == nil {
		t.Fatal("unsupported format should error")
	}
	if _, err := Import("geojson", []byte("not json"), Options{}); err == nil {
		t.Fatal("invalid geojson should error")
	}
	if _, err := Import("geojson", []byte(`{"type":"FeatureCollection","features":[]}`), Options{}); err == nil {
		t.Fatal("empty geojson should error")
	}
	if _, err := Import("geojson", []byte(`{"type":"FeatureCollection","features":[{"type":"Feature","properties":{},"geometry":{"type":"Point","coordinates":[1,2]}}]}`), Options{}); err == nil {
		t.Fatal("points-only geojson should error (no supported geometry)")
	}
	if _, err := Import("obj", []byte("v 0 0 0\n"), Options{}); err == nil {
		t.Fatal("OBJ without faces should error")
	}
	if _, err := Import("geojson", []byte(strings.Repeat("x", 100)), Options{}); err == nil {
		t.Fatal("invalid payload should error")
	}
	if _, err := Import("obj", make([]byte, 17<<20), Options{}); err == nil {
		t.Fatal("oversized payload should error")
	}
}
