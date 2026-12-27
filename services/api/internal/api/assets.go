package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"digital-twin-platform/api/internal/assets"
	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// P68.0: 3D asset pipeline (GeoJSON/OBJ/CAD → glTF 2.0 + scene config/hints).

const maxAssetUploadBytes = 8 << 20

var sceneAssetKinds = map[string]bool{"building": true, "site": true, "prop": true, "floor": true, "other": true}

func sceneAssetFormatFromFilename(filename string) string {
	switch strings.ToLower(filepath.Ext(filename)) {
	case ".geojson", ".json":
		return "geojson"
	case ".obj":
		return "obj"
	case ".dxf", ".cad":
		return "cad"
	}
	return ""
}

// sceneAssetModelURL returns the public glTF URL (tenant included for the
// unauthenticated GLTFLoader fetch).
func (s *Server) sceneAssetModelURL(ctx context.Context, id string) string {
	return "/api/scene/assets/" + url.PathEscape(id) + "/model.gltf?tenant=" + url.QueryEscape(store.TenantFrom(ctx))
}

// siteWithAssets merges applied scene assets into the static site model list so
// the existing 3D client (GLTFLoader) loads them automatically.
func (s *Server) siteWithAssets(ctx context.Context) model.Site {
	site := s.site
	site.Models = append([]model.SiteModel(nil), s.site.Models...)
	items, err := s.store.ListSceneAssets(ctx)
	if err != nil {
		return site
	}
	for _, asset := range items {
		if !asset.Applied {
			continue
		}
		transform := asset.Transform
		if transform.Scale <= 0 {
			transform.Scale = 1
		}
		site.Models = append(site.Models, model.SiteModel{
			ID: asset.ID, Name: asset.Name, Format: "gltf", URL: s.sceneAssetModelURL(ctx, asset.ID), Transform: transform,
		})
	}
	return site
}

// handleSceneConfig is GET /api/scene/config (read): site models incl. applied
// assets + asset metadata + LOD/instancing hints.
func (s *Server) handleSceneConfig(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	items, err := s.store.ListSceneAssets(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if items == nil {
		items = []model.SceneAsset{}
	}
	hints := make([]map[string]any, 0, len(items))
	applied := 0
	for _, asset := range items {
		if asset.Applied {
			applied++
		}
		hints = append(hints, map[string]any{
			"asset_id": asset.ID, "name": asset.Name, "applied": asset.Applied,
			"lod_hints": asset.LODHints, "instancing_hints": asset.InstancingHints,
		})
	}
	site := s.siteWithAssets(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"site": site, "assets": items, "hints": hints, "applied_count": applied,
		"conventions": map[string]any{
			"coords":     "glTF/three: x=east, y=up, z=-north; ENU: x=east, y=north, z=up",
			"geojson":    "Polygon/MultiPolygon (WGS84 near site origin or local ENU metres); extruded by properties.height / levels*3.2 / default_height",
			"obj":        "v/f (tri/quad/ngon fan), o/g groups; coordinates in glTF axes",
			"cad":        "DXF simplified: closed LWPOLYLINE/POLYLINE loops extruded; layer_heights[<layer>] or default_height",
			"lod":        "advisory hints (distance LOD0/1/2); GLTFLoader currently loads full geometry only",
			"instancing": "advisory grouping by geometry signature (kind/vertices/triangles/height)",
		},
	})
}

// handleListSceneAssets is GET /api/scene/assets (read).
func (s *Server) handleListSceneAssets(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	items, err := s.store.ListSceneAssets(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if items == nil {
		items = []model.SceneAsset{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// handleGetSceneAsset is GET /api/scene/assets/{id} (read, metadata only).
func (s *Server) handleGetSceneAsset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	asset, found, err := s.store.GetSceneAsset(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "scene asset not found")
		return
	}
	asset.Gltf = nil
	writeJSON(w, http.StatusOK, map[string]any{"item": asset, "gltf_url": s.sceneAssetModelURL(r.Context(), asset.ID)})
}

// handleSceneAssetModel is GET /api/scene/assets/{id}/model.gltf — public (like
// /models/site.gltf) because GLTFLoader cannot send an Authorization header;
// the optional ?tenant= query carries the tenant (defaults to default).
func (s *Server) handleSceneAssetModel(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if tenant := strings.TrimSpace(r.URL.Query().Get("tenant")); tenant != "" {
		ctx = store.WithTenant(ctx, tenant)
	}
	asset, found, err := s.store.GetSceneAsset(ctx, r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found || len(asset.Gltf) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "scene asset model not found")
		return
	}
	w.Header().Set("Content-Type", "model/gltf+json")
	w.Header().Set("Content-Disposition", `inline; filename="`+asset.ID+`.gltf"`)
	w.Header().Set("Cache-Control", "public, max-age=60")
	w.Header().Set("Content-Length", strconv.Itoa(len(asset.Gltf)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(asset.Gltf)
}

func parseOptionalFloat(value string) (float64, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return 0, false
	}
	return parsed, true
}

func parseOptionalBool(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// assetImportInput is the normalized input for both multipart and JSON uploads.
type assetImportInput struct {
	Name          string
	Kind          string
	Format        string
	Filename      string
	Data          []byte
	DefaultHeight float64
	LayerHeights  map[string]float64
	Apply         bool
}

func (s *Server) readAssetUpload(w http.ResponseWriter, r *http.Request) (assetImportInput, bool) {
	input := assetImportInput{Kind: "building", DefaultHeight: 10}
	contentType := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(contentType, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, 12<<20)
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			var maxErr *http.MaxBytesError
			if errors.As(err, &maxErr) {
				writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "asset upload exceeds 12 MiB")
			} else {
				writeError(w, http.StatusBadRequest, "bad_request", "invalid multipart upload: "+err.Error())
			}
			return input, false
		}
		if r.MultipartForm != nil {
			defer func() { _ = r.MultipartForm.RemoveAll() }()
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "multipart field 'file' is required")
			return input, false
		}
		defer file.Close()
		data, readErr := io.ReadAll(io.LimitReader(file, maxAssetUploadBytes+1))
		if readErr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "cannot read uploaded file")
			return input, false
		}
		if len(data) > maxAssetUploadBytes {
			writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "asset file exceeds 8 MiB")
			return input, false
		}
		input.Data = data
		input.Filename = header.Filename
		input.Name = strings.TrimSpace(r.FormValue("name"))
		input.Format = strings.TrimSpace(r.FormValue("format"))
		if kind := strings.TrimSpace(r.FormValue("kind")); kind != "" {
			input.Kind = kind
		}
		if value, ok := parseOptionalFloat(r.FormValue("default_height")); ok {
			input.DefaultHeight = value
		}
		if raw := strings.TrimSpace(r.FormValue("layer_heights")); raw != "" {
			if err := json.Unmarshal([]byte(raw), &input.LayerHeights); err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "layer_heights must be a JSON object of {layer: height}")
				return input, false
			}
		}
		input.Apply = parseOptionalBool(r.FormValue("apply"))
	} else {
		var body struct {
			Name          string             `json:"name"`
			Kind          string             `json:"kind"`
			Format        string             `json:"format"`
			Filename      string             `json:"filename"`
			Content       string             `json:"content"`
			DataBase64    string             `json:"data_base64"`
			DefaultHeight float64            `json:"default_height"`
			LayerHeights  map[string]float64 `json:"layer_heights"`
			Apply         bool               `json:"apply"`
		}
		if !s.readJSONBody(w, r, &body, 12<<20) {
			return input, false
		}
		if body.Content != "" {
			input.Data = []byte(body.Content)
		} else if body.DataBase64 != "" {
			decoded, err := base64.StdEncoding.DecodeString(body.DataBase64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "bad_request", "data_base64 is not valid base64")
				return input, false
			}
			input.Data = decoded
		}
		input.Name = strings.TrimSpace(body.Name)
		input.Format = strings.TrimSpace(body.Format)
		input.Filename = body.Filename
		if body.Kind != "" {
			input.Kind = body.Kind
		}
		if body.DefaultHeight > 0 {
			input.DefaultHeight = body.DefaultHeight
		}
		input.LayerHeights = body.LayerHeights
		input.Apply = body.Apply
	}
	if len(input.Data) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "asset file/content is required")
		return input, false
	}
	if len(input.Data) > maxAssetUploadBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "payload_too_large", "asset data exceeds 8 MiB")
		return input, false
	}
	if input.Format == "" {
		input.Format = sceneAssetFormatFromFilename(input.Filename)
	}
	if input.Name == "" && input.Filename != "" {
		base := filepath.Base(input.Filename)
		input.Name = strings.TrimSuffix(base, filepath.Ext(base))
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" {
		input.Name = "imported-asset"
	}
	if len([]rune(input.Name)) > 80 {
		writeError(w, http.StatusBadRequest, "bad_request", "name must be at most 80 characters")
		return input, false
	}
	input.Kind = strings.ToLower(strings.TrimSpace(input.Kind))
	if input.Kind == "" {
		input.Kind = "building"
	}
	if !sceneAssetKinds[input.Kind] {
		writeError(w, http.StatusBadRequest, "bad_request", "kind must be building, site, prop, floor or other")
		return input, false
	}
	if input.DefaultHeight <= 0 {
		input.DefaultHeight = 10
	}
	if input.DefaultHeight > 500 {
		writeError(w, http.StatusBadRequest, "bad_request", "default_height must be between 0 and 500")
		return input, false
	}
	for layer, height := range input.LayerHeights {
		if height <= 0 || height > 500 {
			writeError(w, http.StatusBadRequest, "bad_request", "layer_heights["+layer+"] must be between 0 and 500")
			return input, false
		}
	}
	return input, true
}

// handleCreateSceneAsset is POST /api/scene/assets (admin): multipart upload
// (field "file") or JSON {content|data_base64}. Imports to glTF 2.0 + hints.
func (s *Server) handleCreateSceneAsset(w http.ResponseWriter, r *http.Request) {
	user, ok := s.allow(w, r, auth.PermAdmin)
	if !ok {
		return
	}
	input, ok := s.readAssetUpload(w, r)
	if !ok {
		return
	}
	result, err := assets.Import(input.Format, input.Data, assets.Options{
		OriginLat: s.site.Origin.Lat, OriginLng: s.site.Origin.Lng,
		DefaultHeight: input.DefaultHeight, DefaultKind: input.Kind, LayerHeights: input.LayerHeights,
	})
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	now := time.Now().UTC()
	asset := model.SceneAsset{
		ID: newID("ast"), Name: input.Name, Kind: input.Kind, SourceFormat: result.Format,
		Filename: input.Filename, SizeBytes: len(input.Data), Gltf: result.GLTF, GltfSizeBytes: len(result.GLTF),
		ObjectCount: result.ObjectCount, VertexCount: result.VertexCount, TriangleCount: result.TriangleCount,
		Bounds: result.Bounds, LODHints: result.LODHints, InstancingHints: result.InstancingHints,
		Metadata: result.Metadata, Applied: input.Apply, Transform: model.SiteModelXform{Scale: 1},
		CreatedBy: user.Username, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.CreateSceneAsset(r.Context(), asset); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "scene.asset.import", asset.ID, map[string]any{
		"name": asset.Name, "kind": asset.Kind, "source_format": asset.SourceFormat, "filename": asset.Filename,
		"objects": asset.ObjectCount, "triangles": asset.TriangleCount, "gltf_size_bytes": asset.GltfSizeBytes,
		"applied": asset.Applied,
	})
	gltfURL := s.sceneAssetModelURL(r.Context(), asset.ID)
	asset.Gltf = nil
	writeJSON(w, http.StatusCreated, map[string]any{"item": asset, "gltf_url": gltfURL, "hints": map[string]any{
		"lod_hints": asset.LODHints, "instancing_hints": asset.InstancingHints,
	}})
}

// handleApplySceneAsset is POST /api/scene/assets/{id}/apply (admin).
func (s *Server) handleApplySceneAsset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	asset, found, err := s.store.GetSceneAsset(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "scene asset not found")
		return
	}
	var body struct {
		Applied   *bool `json:"applied"`
		Transform *struct {
			X         *float64 `json:"x"`
			Y         *float64 `json:"y"`
			Z         *float64 `json:"z"`
			RotationY *float64 `json:"rotation_y"`
			Scale     *float64 `json:"scale"`
		} `json:"transform"`
	}
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	if body.Applied != nil {
		asset.Applied = *body.Applied
	} else {
		asset.Applied = true
	}
	if body.Transform != nil {
		transform := asset.Transform
		if body.Transform.X != nil {
			transform.X = *body.Transform.X
		}
		if body.Transform.Y != nil {
			transform.Y = *body.Transform.Y
		}
		if body.Transform.Z != nil {
			transform.Z = *body.Transform.Z
		}
		if body.Transform.RotationY != nil {
			transform.RotationY = *body.Transform.RotationY
		}
		if body.Transform.Scale != nil {
			if *body.Transform.Scale <= 0 || *body.Transform.Scale > 100 {
				writeError(w, http.StatusBadRequest, "bad_request", "transform.scale must be between 0 (exclusive) and 100")
				return
			}
			transform.Scale = *body.Transform.Scale
		}
		if transform.Scale <= 0 {
			transform.Scale = 1
		}
		asset.Transform = transform
	}
	if asset.Transform.Scale <= 0 {
		asset.Transform.Scale = 1
	}
	asset.UpdatedAt = time.Now().UTC()
	updated, err := s.store.UpdateSceneAsset(r.Context(), asset)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "not_found", "scene asset not found")
		return
	}
	action := "scene.asset.unapply"
	if asset.Applied {
		action = "scene.asset.apply"
	}
	s.audit(r, action, asset.ID, map[string]any{
		"name": asset.Name, "applied": asset.Applied, "transform": asset.Transform,
	})
	asset.Gltf = nil
	writeJSON(w, http.StatusOK, map[string]any{"item": asset, "site_models": len(s.siteWithAssets(r.Context()).Models)})
}

// handleDeleteSceneAsset is DELETE /api/scene/assets/{id} (admin).
func (s *Server) handleDeleteSceneAsset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	id := r.PathValue("id")
	deleted, err := s.store.DeleteSceneAsset(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "not_found", "scene asset not found")
		return
	}
	s.audit(r, "scene.asset.delete", id, map[string]any{})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
