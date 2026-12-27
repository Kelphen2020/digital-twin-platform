package assets

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// parseOBJ parses a Wavefront OBJ subset (v, f, o, g). Vertex coordinates are
// used directly in glTF/three axes (x east, y up, z south). Polygons are
// triangulated as fans; normals are recomputed (flat shading).
func parseOBJ(data []byte) ([]meshPart, map[string]any, error) {
	type group struct {
		part  *meshPart
		order int
	}
	var vertices []vec3
	groups := map[string]*group{}
	order := make([]string, 0)
	totalFaces, skipped := 0, 0
	groupName := "default"
	ensure := func(name string) *group {
		if existing, ok := groups[name]; ok {
			return existing
		}
		g := &group{part: &meshPart{name: name, kind: "obj", meta: map[string]any{}}, order: len(order)}
		groups[name] = g
		order = append(order, name)
		return g
	}
	ensure(groupName)

	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "o", "g":
			if len(fields) > 1 {
				groupName = strings.Join(fields[1:], " ")
			} else {
				groupName = "default"
			}
			ensure(groupName)
		case "v":
			if len(fields) < 4 {
				continue
			}
			x, err1 := strconv.ParseFloat(fields[1], 64)
			y, err2 := strconv.ParseFloat(fields[2], 64)
			z, err3 := strconv.ParseFloat(fields[3], 64)
			if err1 != nil || err2 != nil || err3 != nil {
				continue
			}
			vertices = append(vertices, vec3{x, y, z})
		case "f":
			if len(fields) < 4 {
				skipped++
				continue
			}
			indexes := make([]int, 0, len(fields)-1)
			valid := true
			for _, token := range fields[1:] {
				part := token
				if slash := strings.Index(part, "/"); slash >= 0 {
					part = part[:slash]
				}
				raw, err := strconv.Atoi(part)
				if err != nil {
					valid = false
					break
				}
				switch {
				case raw > 0:
					raw--
				case raw < 0:
					raw = len(vertices) + raw
				default:
					valid = false
				}
				if !valid {
					break
				}
				if raw < 0 || raw >= len(vertices) {
					valid = false
					break
				}
				indexes = append(indexes, raw)
			}
			if !valid || len(indexes) < 3 {
				skipped++
				continue
			}
			g := ensure(groupName)
			for i := 1; i < len(indexes)-1; i++ {
				g.part.addTriangle(vertices[indexes[0]], vertices[indexes[i]], vertices[indexes[i+1]])
			}
			totalFaces++
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, fmt.Errorf("read OBJ: %w", err)
	}
	parts := make([]meshPart, 0, len(order))
	for _, name := range order {
		g := groups[name]
		if len(g.part.indices) == 0 {
			continue
		}
		g.part.meta["group"] = name
		parts = append(parts, *g.part)
	}
	if len(parts) == 0 {
		return nil, nil, fmt.Errorf("OBJ contains no faces (v/f records required)")
	}
	meta := map[string]any{
		"vertices": len(vertices), "faces": totalFaces, "groups": len(parts), "skipped_faces": skipped,
		"axis": "gltf/three (x east, y up, z south)", "line": lineNo,
	}
	return parts, meta, nil
}
