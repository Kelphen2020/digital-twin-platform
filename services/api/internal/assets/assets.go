// Package assets implements the P68.0 3D asset pipeline: simplified GeoJSON,
// OBJ and CAD (DXF) imports are converted to glTF 2.0 (embedded buffer) plus
// LOD / instancing hints. Coordinates: glTF/three.js x=east, y=up, z=-north;
// ENU x=east, y=north, z=up (matching the rest of the platform).
package assets

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
)

// Options configures an import.
type Options struct {
	// OriginLat/OriginLng: site ENU origin in WGS84 (used to detect and convert
	// GeoJSON lon/lat coordinates; local-metre coordinates are left as-is).
	OriginLat, OriginLng float64
	DefaultHeight        float64
	BaseZ                float64
	DefaultKind          string
	LayerHeights         map[string]float64
	// CoordinateMode: auto (default) | wgs84 | local — GeoJSON only.
	CoordinateMode string
}

func (o Options) withDefaults() Options {
	if o.DefaultHeight <= 0 {
		o.DefaultHeight = 10
	}
	if o.DefaultKind == "" {
		o.DefaultKind = "building"
	}
	if o.CoordinateMode == "" {
		o.CoordinateMode = "auto"
	}
	return o
}

// Result is the output of Import.
type Result struct {
	Format          string             `json:"format"`
	ObjectCount     int                `json:"object_count"`
	VertexCount     int                `json:"vertex_count"`
	TriangleCount   int                `json:"triangle_count"`
	Bounds          map[string]float64 `json:"bounds"`
	LODHints        map[string]any     `json:"lod_hints"`
	InstancingHints map[string]any     `json:"instancing_hints"`
	Metadata        map[string]any     `json:"metadata"`
	GLTF            []byte             `json:"-"`
}

// vec3 is a point in glTF/three coordinates.
type vec3 [3]float64

func enuToGL(x, y, z float64) vec3     { return vec3{x, z, -y} }
func glToENU(p vec3) (x, y, z float64) { return p[0], -p[2], p[1] }

// meshPart is one named object/node with triangle-soup geometry.
type meshPart struct {
	name      string
	kind      string
	meta      map[string]any
	positions []vec3
	normals   []vec3
	indices   []uint32
}

func (p *meshPart) addTriangle(a, b, c vec3) {
	normal := cross(sub(b, a), sub(c, a))
	length := math.Sqrt(normal[0]*normal[0] + normal[1]*normal[1] + normal[2]*normal[2])
	if length < 1e-12 {
		return
	}
	normal = vec3{normal[0] / length, normal[1] / length, normal[2] / length}
	base := uint32(len(p.positions))
	p.positions = append(p.positions, a, b, c)
	p.normals = append(p.normals, normal, normal, normal)
	p.indices = append(p.indices, base, base+1, base+2)
}

// addQuad adds a planar quad (a→b→c→d) as two triangles sharing one normal.
func (p *meshPart) addQuad(a, b, c, d vec3) {
	normal := cross(sub(b, a), sub(c, a))
	length := math.Sqrt(normal[0]*normal[0] + normal[1]*normal[1] + normal[2]*normal[2])
	if length < 1e-12 {
		normal = cross(sub(c, a), sub(d, a))
		length = math.Sqrt(normal[0]*normal[0] + normal[1]*normal[1] + normal[2]*normal[2])
	}
	if length < 1e-12 {
		return
	}
	normal = vec3{normal[0] / length, normal[1] / length, normal[2] / length}
	base := uint32(len(p.positions))
	p.positions = append(p.positions, a, b, c, d)
	p.normals = append(p.normals, normal, normal, normal, normal)
	p.indices = append(p.indices, base, base+1, base+2, base, base+2, base+3)
}

func sub(a, b vec3) vec3 { return vec3{a[0] - b[0], a[1] - b[1], a[2] - b[2]} }
func cross(a, b vec3) vec3 {
	return vec3{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}

// prismPart extrudes a polygon given in ENU (x east, y north; no repeated last
// point) from z0 to z1 into a closed prism (walls + top + bottom caps).
func prismPart(name, kind string, meta map[string]any, polygon [][2]float64, z0, z1 float64) meshPart {
	part := meshPart{name: name, kind: kind, meta: meta}
	// Drop a duplicated closing vertex.
	if len(polygon) > 1 && polygon[0] == polygon[len(polygon)-1] {
		polygon = polygon[:len(polygon)-1]
	}
	if len(polygon) < 3 || z1 <= z0 {
		return part
	}
	// Ensure counter-clockwise orientation (positive signed area) in ENU.
	area := 0.0
	for i := range polygon {
		j := (i + 1) % len(polygon)
		area += polygon[i][0]*polygon[j][1] - polygon[j][0]*polygon[i][1]
	}
	if area < 0 {
		for i, j := 0, len(polygon)-1; i < j; i, j = i+1, j-1 {
			polygon[i], polygon[j] = polygon[j], polygon[i]
		}
	}
	// Walls: for each edge i→j, outward normal is (dy, -dx) in ENU.
	for i := range polygon {
		j := (i + 1) % len(polygon)
		ax, ay := polygon[i][0], polygon[i][1]
		bx, by := polygon[j][0], polygon[j][1]
		// Build the quad in glTF coords and orient it so the normal points outward.
		a0 := enuToGL(ax, ay, z0)
		b0 := enuToGL(bx, by, z0)
		b1 := enuToGL(bx, by, z1)
		a1 := enuToGL(ax, ay, z1)
		normal := cross(sub(b0, a0), sub(a1, a0))
		// Outward ENU normal (dy, -dx) in glTF = (dy, 0, dx); compare signs.
		outward := vec3{by - ay, 0, bx - ax}
		if normal[0]*outward[0]+normal[1]*outward[1]+normal[2]*outward[2] < 0 {
			a0, b0, b1, a1 = b0, a0, a1, b1
		}
		part.addQuad(a0, b0, b1, a1)
	}
	// Top cap (normal +y in glTF): fan around the first vertex.
	top := make([]vec3, len(polygon))
	bottom := make([]vec3, len(polygon))
	for i, p := range polygon {
		top[i] = enuToGL(p[0], p[1], z1)
		bottom[i] = enuToGL(p[0], p[1], z0)
	}
	for i := 1; i < len(polygon)-1; i++ {
		part.addTriangle(top[0], top[i], top[i+1])
		part.addTriangle(bottom[0], bottom[i+1], bottom[i])
	}
	return part
}

// boundsFromParts computes ENU bounds of all parts.
func boundsFromParts(parts []meshPart) map[string]float64 {
	minX, maxX := math.Inf(1), math.Inf(-1)
	minY, maxY := math.Inf(1), math.Inf(-1)
	minZ, maxZ := math.Inf(1), math.Inf(-1)
	for _, part := range parts {
		for _, p := range part.positions {
			x, y, z := glToENU(p)
			minX, maxX = math.Min(minX, x), math.Max(maxX, x)
			minY, maxY = math.Min(minY, y), math.Max(maxY, y)
			minZ, maxZ = math.Min(minZ, z), math.Max(maxZ, z)
		}
	}
	if math.IsInf(minX, 1) {
		return map[string]float64{"min_x": 0, "max_x": 0, "min_y": 0, "max_y": 0, "min_z": 0, "max_z": 0}
	}
	return map[string]float64{"min_x": minX, "max_x": maxX, "min_y": minY, "max_y": maxY, "min_z": minZ, "max_z": maxZ}
}

func countGeometry(parts []meshPart) (objects, vertices, triangles int) {
	for _, part := range parts {
		if len(part.indices) == 0 {
			continue
		}
		objects++
		vertices += len(part.positions)
		triangles += len(part.indices) / 3
	}
	return
}

// ---- glTF 2.0 builder ------------------------------------------------------

type gltfAccessor struct {
	BufferView    int       `json:"bufferView"`
	ComponentType int       `json:"componentType"`
	Count         int       `json:"count"`
	Type          string    `json:"type"`
	Min           []float64 `json:"min,omitempty"`
	Max           []float64 `json:"max,omitempty"`
}

type gltfBufferView struct {
	Buffer     int `json:"buffer"`
	ByteOffset int `json:"byteOffset"`
	ByteLength int `json:"byteLength"`
	Target     int `json:"target,omitempty"`
}

type gltfPrimitive struct {
	Attributes map[string]int `json:"attributes"`
	Indices    int            `json:"indices"`
	Material   int            `json:"material"`
	Mode       int            `json:"mode"`
}

type gltfMesh struct {
	Name       string          `json:"name"`
	Primitives []gltfPrimitive `json:"primitives"`
}

type gltfNode struct {
	Name   string         `json:"name"`
	Mesh   int            `json:"mesh"`
	Extras map[string]any `json:"extras,omitempty"`
}

// buildGLTF serialises parts as a single-buffer glTF 2.0 document with embedded
// base64 data URI (compatible with three.js GLTFLoader). Returns bytes + stats.
func buildGLTF(parts []meshPart) ([]byte, int64, error) {
	var buffer []byte
	views := make([]gltfBufferView, 0, len(parts)*3)
	accessors := make([]gltfAccessor, 0, len(parts)*3)
	meshes := make([]gltfMesh, 0, len(parts))
	nodes := make([]gltfNode, 0, len(parts))
	nodeIDs := make([]int, 0, len(parts))
	materials := []map[string]any{{
		"name": "imported-pbr",
		"pbrMetallicRoughness": map[string]any{
			"baseColorFactor": []float64{0.55, 0.66, 0.82, 1.0},
			"metallicFactor":  0.0, "roughnessFactor": 0.82,
		},
		"doubleSided": true,
	}}

	appendView := func(data []byte, target int) int {
		for len(buffer)%4 != 0 {
			buffer = append(buffer, 0)
		}
		offset := len(buffer)
		buffer = append(buffer, data...)
		views = append(views, gltfBufferView{Buffer: 0, ByteOffset: offset, ByteLength: len(data), Target: target})
		return len(views) - 1
	}

	for _, part := range parts {
		if len(part.indices) == 0 || len(part.positions) == 0 {
			continue
		}
		min := [3]float64{math.Inf(1), math.Inf(1), math.Inf(1)}
		max := [3]float64{math.Inf(-1), math.Inf(-1), math.Inf(-1)}
		posData := make([]byte, 0, len(part.positions)*12)
		nrmData := make([]byte, 0, len(part.normals)*12)
		for i, p := range part.positions {
			for axis := 0; axis < 3; axis++ {
				_ = binary.Write(&bytesBuffer{&posData}, binary.LittleEndian, float32(p[axis]))
			}
			for axis := 0; axis < 3; axis++ {
				min[axis] = math.Min(min[axis], p[axis])
				max[axis] = math.Max(max[axis], p[axis])
			}
			n := vec3{0, 1, 0}
			if i < len(part.normals) {
				n = part.normals[i]
			}
			for axis := 0; axis < 3; axis++ {
				_ = binary.Write(&bytesBuffer{&nrmData}, binary.LittleEndian, float32(n[axis]))
			}
		}
		posView := appendView(posData, 34962)
		nrmView := appendView(nrmData, 34962)
		posAccessor := len(accessors)
		accessors = append(accessors, gltfAccessor{BufferView: posView, ComponentType: 5126, Count: len(part.positions), Type: "VEC3",
			Min: []float64{min[0], min[1], min[2]}, Max: []float64{max[0], max[1], max[2]}})
		nrmAccessor := len(accessors)
		accessors = append(accessors, gltfAccessor{BufferView: nrmView, ComponentType: 5126, Count: len(part.normals), Type: "VEC3"})

		var idxData []byte
		componentType := 5123 // unsigned short
		if len(part.positions) > 65535 {
			componentType = 5125
			idxData = make([]byte, 0, len(part.indices)*4)
			for _, index := range part.indices {
				_ = binary.Write(&bytesBuffer{&idxData}, binary.LittleEndian, index)
			}
		} else {
			idxData = make([]byte, 0, len(part.indices)*2)
			for _, index := range part.indices {
				_ = binary.Write(&bytesBuffer{&idxData}, binary.LittleEndian, uint16(index))
			}
		}
		idxView := appendView(idxData, 34963)
		idxAccessor := len(accessors)
		accessors = append(accessors, gltfAccessor{BufferView: idxView, ComponentType: componentType, Count: len(part.indices), Type: "SCALAR"})

		meshIndex := len(meshes)
		meshes = append(meshes, gltfMesh{Name: part.name, Primitives: []gltfPrimitive{{
			Attributes: map[string]int{"POSITION": posAccessor, "NORMAL": nrmAccessor},
			Indices:    idxAccessor, Material: 0, Mode: 4,
		}}})
		extras := map[string]any{"kind": part.kind}
		for key, value := range part.meta {
			extras[key] = value
		}
		nodes = append(nodes, gltfNode{Name: part.name, Mesh: meshIndex, Extras: extras})
		nodeIDs = append(nodeIDs, len(nodes)-1)
	}
	if len(meshes) == 0 {
		return nil, 0, fmt.Errorf("no geometry to export")
	}
	for len(buffer)%4 != 0 {
		buffer = append(buffer, 0)
	}
	doc := map[string]any{
		"asset":       map[string]any{"version": "2.0", "generator": "digital-twin-platform/internal/assets (P68.0)"},
		"scene":       0,
		"scenes":      []map[string]any{{"name": "imported-asset", "nodes": nodeIDs}},
		"nodes":       nodes,
		"meshes":      meshes,
		"materials":   materials,
		"accessors":   accessors,
		"bufferViews": views,
		"buffers": []map[string]any{{
			"byteLength": len(buffer),
			"uri":        "data:application/octet-stream;base64," + base64.StdEncoding.EncodeToString(buffer),
		}},
	}
	encoded, err := json.Marshal(doc)
	if err != nil {
		return nil, 0, err
	}
	return encoded, int64(len(encoded)), nil
}

// bytesBuffer is a tiny io.Writer adapter around *[]byte for binary.Write.
type bytesBuffer struct{ data *[]byte }

func (b *bytesBuffer) Write(p []byte) (int, error) {
	*b.data = append(*b.data, p...)
	return len(p), nil
}

// ---- LOD / instancing hints ------------------------------------------------

// computeHints produces advisory LOD + instancing hints for the imported asset.
func computeHints(parts []meshPart, format string) (map[string]any, map[string]any) {
	objects, _, triangles := countGeometry(parts)
	nodeCount := objects
	lod := map[string]any{
		"strategy":      "distance",
		"source_format": format,
		"levels": []any{
			map[string]any{"level": 0, "max_distance_m": 150, "detail": "full", "nodes": nodeCount, "triangles": triangles},
			map[string]any{"level": 1, "max_distance_m": 450, "detail": "box_proxy", "nodes": nodeCount, "estimated_triangles": nodeCount * 12},
			map[string]any{"level": 2, "max_distance_m": 1200, "detail": "bounds_box", "nodes": 1, "estimated_triangles": 12},
		},
		"note": "LOD 提示为建议值：当前前端 GLTFLoader 仅加载完整模型；引擎可按距离切换 box_proxy/bounds_box 以降低移动端开销。",
	}

	bySignature := map[string][]string{}
	for _, part := range parts {
		if len(part.indices) == 0 {
			continue
		}
		sig := fmt.Sprintf("%s-%d-%d", part.kind, len(part.positions), len(part.indices)/3)
		if height, ok := part.meta["height"]; ok {
			sig = fmt.Sprintf("%s-h%v", sig, height)
		}
		bySignature[sig] = append(bySignature[sig], part.name)
	}
	keys := make([]string, 0, len(bySignature))
	for key := range bySignature {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	groups := make([]any, 0)
	for _, key := range keys {
		names := bySignature[key]
		if len(names) < 2 {
			continue
		}
		if len(names) > 8 {
			names = names[:8]
		}
		groups = append(groups, map[string]any{
			"signature": key, "count": len(bySignature[key]), "parts": names,
			"suggestion": "使用 InstancedMesh（共享几何体 + 实例矩阵），减少 draw call 与显存",
		})
	}
	instancing := map[string]any{
		"recommended": len(groups) > 0,
		"groups":      groups,
		"note":        "按几何签名（kind/顶点数/三角形数）归组的实例化建议；当前前端尚未自动切换 InstancedMesh。",
	}
	if len(groups) == 0 {
		instancing["note"] = "未发现重复几何签名；无需实例化。"
	}
	return lod, instancing
}

// Import parses format ("geojson" | "obj" | "cad"/"dxf") and builds glTF + hints.
func Import(format string, data []byte, options Options) (Result, error) {
	options = options.withDefaults()
	if len(data) == 0 {
		return Result{}, fmt.Errorf("empty asset payload")
	}
	if len(data) > 16<<20 {
		return Result{}, fmt.Errorf("asset is too large (max 16 MiB)")
	}
	normalized := strings.ToLower(strings.TrimSpace(format))
	var parts []meshPart
	var meta map[string]any
	var err error
	switch normalized {
	case "geojson", "json":
		normalized = "geojson"
		parts, meta, err = parseGeoJSON(data, options)
	case "obj":
		parts, meta, err = parseOBJ(data)
	case "cad", "dxf":
		normalized = "cad"
		parts, meta, err = parseDXF(data, options)
	default:
		return Result{}, fmt.Errorf("unsupported asset format %q (use geojson, obj or cad)", format)
	}
	if err != nil {
		return Result{}, err
	}
	if len(parts) == 0 {
		return Result{}, fmt.Errorf("no supported geometry found in %s payload", normalized)
	}
	objects, vertices, triangles := countGeometry(parts)
	if triangles == 0 {
		return Result{}, fmt.Errorf("no triangles were produced from the asset")
	}
	gltf, gltfSize, err := buildGLTF(parts)
	if err != nil {
		return Result{}, err
	}
	lod, instancing := computeHints(parts, normalized)
	if meta == nil {
		meta = map[string]any{}
	}
	meta["gltf_bytes"] = gltfSize
	meta["generator"] = "digital-twin-platform/internal/assets (P68.0)"
	return Result{
		Format: normalized, ObjectCount: objects, VertexCount: vertices, TriangleCount: triangles,
		Bounds: boundsFromParts(parts), LODHints: lod, InstancingHints: instancing, Metadata: meta, GLTF: gltf,
	}, nil
}
