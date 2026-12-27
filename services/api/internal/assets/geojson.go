package assets

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
)

type geoJSONFeature struct {
	Type       string         `json:"type"`
	Properties map[string]any `json:"properties"`
	Geometry   *struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	} `json:"geometry"`
}

type geoJSONDocument struct {
	Type       string           `json:"type"`
	Features   []geoJSONFeature `json:"features"`
	Properties map[string]any   `json:"properties"`
	Geometry   *struct {
		Type        string          `json:"type"`
		Coordinates json.RawMessage `json:"coordinates"`
	} `json:"geometry"`
}

func floatProp(props map[string]any, keys ...string) (float64, bool) {
	for _, key := range keys {
		if value, ok := props[key]; ok {
			switch typed := value.(type) {
			case float64:
				return typed, true
			case int:
				return float64(typed), true
			case string:
				var parsed float64
				if _, err := fmt.Sscanf(strings.TrimSpace(typed), "%f", &parsed); err == nil {
					return parsed, true
				}
			}
		}
	}
	return 0, false
}

func stringProp(props map[string]any, keys ...string) string {
	for _, key := range keys {
		if value, ok := props[key]; ok {
			if text, ok := value.(string); ok && strings.TrimSpace(text) != "" {
				return strings.TrimSpace(text)
			}
		}
	}
	return ""
}

// detectGeoJSONMode decides whether coordinates are WGS84 lon/lat (near the
// site origin) or local ENU metres.
func detectGeoJSONMode(mode string, raw json.RawMessage, opts Options) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "wgs84", "wgs", "lonlat":
		return true
	case "local", "enu", "metres", "meters":
		return false
	}
	var coords [][][]float64 // rings: [[x,y],...]
	if err := json.Unmarshal(raw, &coords); err != nil {
		var multi [][][][]float64
		if err2 := json.Unmarshal(raw, &multi); err2 != nil {
			return false
		}
		for _, poly := range multi {
			for _, ring := range poly {
				coords = append(coords, ring)
			}
		}
	}
	if opts.OriginLat == 0 && opts.OriginLng == 0 {
		return false
	}
	seen := 0
	for _, ring := range coords {
		for _, pt := range ring {
			if len(pt) < 2 {
				continue
			}
			seen++
			if math.Abs(pt[0]-opts.OriginLng) > 1.0 || math.Abs(pt[1]-opts.OriginLat) > 1.0 {
				return false
			}
		}
	}
	return seen > 0
}

func wgs84ToENU(lng, lat float64, opts Options) (float64, float64) {
	latRad := opts.OriginLat * math.Pi / 180
	x := (lng - opts.OriginLng) * math.Cos(latRad) * 111320.0
	y := (lat - opts.OriginLat) * 110540.0
	return x, y
}

func appendPart(dst *meshPart, src *meshPart) {
	base := uint32(len(dst.positions))
	dst.positions = append(dst.positions, src.positions...)
	dst.normals = append(dst.normals, src.normals...)
	for _, index := range src.indices {
		dst.indices = append(dst.indices, base+index)
	}
}

func parseGeoJSON(data []byte, opts Options) ([]meshPart, map[string]any, error) {
	var doc geoJSONDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, nil, fmt.Errorf("invalid GeoJSON: %w", err)
	}
	features := doc.Features
	if len(features) == 0 && doc.Geometry != nil {
		features = []geoJSONFeature{{Type: "Feature", Properties: doc.Properties, Geometry: doc.Geometry}}
	}
	if len(features) == 0 {
		return nil, nil, fmt.Errorf("GeoJSON has no features")
	}
	parts := make([]meshPart, 0, len(features))
	meta := map[string]any{"features": len(features), "skipped": 0, "holes_ignored": 0}
	imported := 0
	for index, feature := range features {
		if feature.Geometry == nil {
			meta["skipped"] = meta["skipped"].(int) + 1
			continue
		}
		props := feature.Properties
		if props == nil {
			props = map[string]any{}
		}
		name := stringProp(props, "name", "title", "id")
		if name == "" {
			name = fmt.Sprintf("feature-%d", index+1)
		}
		kind := stringProp(props, "kind", "category", "type")
		if kind == "" {
			kind = opts.DefaultKind
		}
		height := opts.DefaultHeight
		if value, ok := floatProp(props, "height", "elevation"); ok && value > 0 {
			height = value
		} else if levels, ok := floatProp(props, "levels", "floors"); ok && levels > 0 {
			height = levels * 3.2
		}
		if height < 0.5 {
			height = 0.5
		}
		if height > 500 {
			height = 500
		}
		z0 := opts.BaseZ
		if base, ok := floatProp(props, "base", "base_z"); ok {
			z0 += base
		}
		part := meshPart{name: name, kind: kind, meta: map[string]any{"height": height, "feature_index": index, "source_type": feature.Geometry.Type}}
		wgs := detectGeoJSONMode(opts.CoordinateMode, feature.Geometry.Coordinates, opts)
		toENU := func(lng, lat float64) (float64, float64) {
			if wgs {
				return wgs84ToENU(lng, lat, opts)
			}
			return lng, lat
		}
		addPolygon := func(rings [][][]float64) {
			if len(rings) == 0 {
				return
			}
			meta["holes_ignored"] = meta["holes_ignored"].(int) + (len(rings) - 1)
			outer := rings[0]
			poly := make([][2]float64, 0, len(outer))
			for _, pt := range outer {
				if len(pt) < 2 {
					continue
				}
				x, y := toENU(pt[0], pt[1])
				poly = append(poly, [2]float64{x, y})
			}
			if len(poly) < 3 {
				return
			}
			prism := prismPart(name, kind, nil, poly, z0, z0+height)
			appendPart(&part, &prism)
		}
		switch strings.ToLower(feature.Geometry.Type) {
		case "polygon":
			var rings [][][]float64
			if err := json.Unmarshal(feature.Geometry.Coordinates, &rings); err != nil {
				meta["skipped"] = meta["skipped"].(int) + 1
				continue
			}
			addPolygon(rings)
		case "multipolygon":
			var polygons [][][][]float64
			if err := json.Unmarshal(feature.Geometry.Coordinates, &polygons); err != nil {
				meta["skipped"] = meta["skipped"].(int) + 1
				continue
			}
			for _, rings := range polygons {
				addPolygon(rings)
			}
		default:
			meta["skipped"] = meta["skipped"].(int) + 1
			continue
		}
		if len(part.indices) == 0 {
			meta["skipped"] = meta["skipped"].(int) + 1
			continue
		}
		imported++
		parts = append(parts, part)
	}
	meta["imported_features"] = imported
	meta["coordinate_mode"] = "local"
	if len(parts) > 0 {
		// Record whether the first imported feature used WGS84 conversion.
		if detectGeoJSONMode(opts.CoordinateMode, features[0].Geometry.Coordinates, opts) {
			meta["coordinate_mode"] = "wgs84"
		}
	}
	return parts, meta, nil
}
