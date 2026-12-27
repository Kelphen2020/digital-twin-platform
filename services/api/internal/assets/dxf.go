package assets

import (
	"bufio"
	"bytes"
	"fmt"
	"strconv"
	"strings"
)

// parseDXF implements a simplified CAD import: closed LWPOLYLINE / POLYLINE
// loops are extruded to prisms (layer heights via Options.LayerHeights or
// DefaultHeight). Other DXF entities (LINE, TEXT, ARC, …) are ignored.
// Coordinates are ENU metres (x east, y north); elevation (code 38) is the base.
func parseDXF(data []byte, opts Options) ([]meshPart, map[string]any, error) {
	type pair struct {
		code  int
		value string
	}
	var pairs []pair
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	lines := make([]string, 0)
	for scanner.Scan() {
		lines = append(lines, strings.TrimRight(scanner.Text(), "\r"))
	}
	if err := scanner.Err(); err != nil {
		return nil, nil, fmt.Errorf("read DXF: %w", err)
	}
	for i := 0; i < len(lines); {
		codeText := strings.TrimSpace(lines[i])
		if codeText == "" {
			i++
			continue
		}
		code, err := strconv.Atoi(codeText)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid DXF group code %q", codeText)
		}
		i++
		value := ""
		if i < len(lines) {
			value = strings.TrimSpace(lines[i])
			i++
		}
		pairs = append(pairs, pair{code: code, value: value})
	}
	if len(pairs) == 0 {
		return nil, nil, fmt.Errorf("empty DXF")
	}

	inEntities := false
	var parts []meshPart
	skipped := 0
	layersSeen := map[string]bool{}
	imported := 0
	entityIndex := 0

	finalize := func(layer string, xs, ys []float64, closed bool, elevation, layerHeight float64) {
		entityIndex++
		if !closed || len(xs) < 3 || len(xs) != len(ys) {
			skipped++
			return
		}
		poly := make([][2]float64, 0, len(xs))
		for i := range xs {
			poly = append(poly, [2]float64{xs[i], ys[i]})
		}
		height := opts.DefaultHeight
		if layerHeight > 0 {
			height = layerHeight
		}
		z0 := opts.BaseZ + elevation
		name := fmt.Sprintf("%s-%d", layer, entityIndex)
		if layer == "" {
			name = fmt.Sprintf("cad-%d", entityIndex)
		}
		kind := strings.ToLower(strings.TrimSpace(layer))
		if kind == "" {
			kind = "cad"
		}
		part := prismPart(name, kind, map[string]any{"layer": layer, "height": height, "source": "dxf"}, poly, z0, z0+height)
		if len(part.indices) == 0 {
			skipped++
			return
		}
		layersSeen[layer] = true
		imported++
		parts = append(parts, part)
	}

	for i := 0; i < len(pairs); {
		if pairs[i].code != 0 {
			i++
			continue
		}
		entity := strings.ToUpper(strings.TrimSpace(pairs[i].value))
		i++
		switch entity {
		case "SECTION":
			// Next pair is (2, section name).
			if i < len(pairs) && pairs[i].code == 2 && strings.EqualFold(pairs[i].value, "ENTITIES") {
				inEntities = true
			}
			i++
		case "ENDSEC":
			inEntities = false
		case "EOF":
			i = len(pairs)
		case "LWPOLYLINE":
			if !inEntities {
				continue
			}
			var xs, ys []float64
			closed := false
			layer := ""
			elevation, layerHeight := 0.0, 0.0
			for i < len(pairs) && pairs[i].code != 0 {
				p := pairs[i]
				switch p.code {
				case 8:
					layer = p.value
				case 10:
					if parsed, err := strconv.ParseFloat(p.value, 64); err == nil {
						xs = append(xs, parsed)
					}
				case 20:
					if parsed, err := strconv.ParseFloat(p.value, 64); err == nil {
						ys = append(ys, parsed)
					}
				case 38:
					if parsed, err := strconv.ParseFloat(p.value, 64); err == nil {
						elevation = parsed
					}
				case 70:
					if flag, err := strconv.Atoi(p.value); err == nil {
						closed = flag&1 == 1
					}
				}
				i++
			}
			if h, ok := opts.LayerHeights[layer]; ok {
				layerHeight = h
			}
			finalize(layer, xs, ys, closed, elevation, layerHeight)
		case "POLYLINE":
			if !inEntities {
				continue
			}
			closed := false
			layer := ""
			elevation, layerHeight := 0.0, 0.0
			for i < len(pairs) && pairs[i].code != 0 {
				p := pairs[i]
				switch p.code {
				case 8:
					layer = p.value
				case 38:
					if parsed, err := strconv.ParseFloat(p.value, 64); err == nil {
						elevation = parsed
					}
				case 70:
					if flag, err := strconv.Atoi(p.value); err == nil {
						closed = flag&1 == 1
					}
				}
				i++
			}
			var xs, ys []float64
			// VERTEX entities until SEQEND.
			for i < len(pairs) {
				if pairs[i].code == 0 && strings.EqualFold(strings.TrimSpace(pairs[i].value), "VERTEX") {
					i++
					x, y := 0.0, 0.0
					for i < len(pairs) && pairs[i].code != 0 {
						switch pairs[i].code {
						case 10:
							x, _ = strconv.ParseFloat(pairs[i].value, 64)
						case 20:
							y, _ = strconv.ParseFloat(pairs[i].value, 64)
						}
						i++
					}
					xs = append(xs, x)
					ys = append(ys, y)
					continue
				}
				if pairs[i].code == 0 && strings.EqualFold(strings.TrimSpace(pairs[i].value), "SEQEND") {
					i++
					for i < len(pairs) && pairs[i].code != 0 {
						i++
					}
				}
				break
			}
			if h, ok := opts.LayerHeights[layer]; ok {
				layerHeight = h
			}
			finalize(layer, xs, ys, closed, elevation, layerHeight)
		default:
			// Skip the groups of unknown entities.
			for i < len(pairs) && pairs[i].code != 0 {
				i++
			}
		}
	}
	if len(parts) == 0 {
		return nil, nil, fmt.Errorf("DXF contains no closed LWPOLYLINE/POLYLINE loops to extrude")
	}
	layers := make([]string, 0, len(layersSeen))
	for layer := range layersSeen {
		layers = append(layers, layer)
	}
	meta := map[string]any{
		"entities": entityIndex, "imported": imported, "skipped": skipped, "layers": layers,
		"note": "简化 CAD：仅闭合 LWPOLYLINE/POLYLINE 拉伸为棱柱；LINE/ARC/TEXT 等忽略",
	}
	return parts, meta, nil
}
