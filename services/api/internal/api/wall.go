package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// videoWallPresetInput is the create/patch request body for wall presets (P54.0).
type videoWallPresetInput struct {
	Name         *string   `json:"name"`
	Layout       *int      `json:"layout"`
	DwellSeconds *int      `json:"dwell_seconds"`
	CameraIDs    *[]string `json:"camera_ids"`
	AutoRotate   *bool     `json:"auto_rotate"`
}

var wallLayouts = map[int]bool{1: true, 4: true, 9: true, 16: true}

// validateVideoWallPreset normalises and checks a preset, returning a user-facing
// error message when invalid.
func (s *Server) validateVideoWallPreset(r *http.Request, preset *model.VideoWallPreset) string {
	preset.Name = strings.TrimSpace(preset.Name)
	if preset.Name == "" {
		return "name is required"
	}
	if utf8.RuneCountInString(preset.Name) > 60 {
		return "name must be at most 60 characters"
	}
	if !wallLayouts[preset.Layout] {
		return "layout must be one of 1, 4, 9 or 16"
	}
	if preset.DwellSeconds < 5 || preset.DwellSeconds > 300 {
		return "dwell_seconds must be between 5 and 300"
	}
	if len(preset.CameraIDs) > 64 {
		return "camera_ids supports at most 64 cameras"
	}
	seen := make(map[string]struct{}, len(preset.CameraIDs))
	cleaned := make([]string, 0, len(preset.CameraIDs))
	for _, cameraID := range preset.CameraIDs {
		cameraID = strings.TrimSpace(cameraID)
		if cameraID == "" {
			continue
		}
		if _, duplicate := seen[cameraID]; duplicate {
			return "camera_ids contains a duplicate: " + cameraID
		}
		seen[cameraID] = struct{}{}
		if _, err := s.store.GetCamera(r.Context(), cameraID); err != nil {
			if errors.Is(err, model.ErrNotFound) {
				return "unknown camera: " + cameraID
			}
			return "cannot check camera " + cameraID
		}
		cleaned = append(cleaned, cameraID)
	}
	preset.CameraIDs = cleaned
	return ""
}

func (s *Server) handleListVideoWallPresets(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	presets, err := s.store.ListVideoWallPresets(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": presets})
}

func (s *Server) handleGetVideoWallPreset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	preset, found, err := s.store.GetVideoWallPreset(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "video wall preset not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": preset})
}

func (s *Server) handleCreateVideoWallPreset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	var input videoWallPresetInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	now := time.Now().UTC()
	preset := model.VideoWallPreset{
		TenantID:     store.TenantFrom(r.Context()),
		ID:           newID("wall"),
		Name:         "视频巡逻",
		Layout:       4,
		DwellSeconds: 15,
		CameraIDs:    []string{},
		AutoRotate:   true,
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	applyVideoWallInput(&preset, input)
	if message := s.validateVideoWallPreset(r, &preset); message != "" {
		writeError(w, http.StatusBadRequest, "bad_request", message)
		return
	}
	if err := s.store.CreateVideoWallPreset(r.Context(), preset); err != nil {
		if errors.Is(err, model.ErrConflict) {
			writeError(w, http.StatusConflict, "conflict", "video wall preset already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "video_wall.preset.create", preset.ID, map[string]any{
		"name": preset.Name, "layout": preset.Layout, "cameras": len(preset.CameraIDs),
	})
	writeJSON(w, http.StatusCreated, map[string]any{"item": preset})
}

func (s *Server) handlePatchVideoWallPreset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	id := r.PathValue("id")
	existing, found, err := s.store.GetVideoWallPreset(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "video wall preset not found")
		return
	}
	var input videoWallPresetInput
	if decodeErr := json.NewDecoder(r.Body).Decode(&input); decodeErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	applyVideoWallInput(&existing, input)
	if message := s.validateVideoWallPreset(r, &existing); message != "" {
		writeError(w, http.StatusBadRequest, "bad_request", message)
		return
	}
	existing.UpdatedAt = time.Now().UTC()
	updated, err := s.store.UpdateVideoWallPreset(r.Context(), existing)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "not_found", "video wall preset not found")
		return
	}
	s.audit(r, "video_wall.preset.update", existing.ID, map[string]any{
		"name": existing.Name, "layout": existing.Layout, "cameras": len(existing.CameraIDs),
	})
	writeJSON(w, http.StatusOK, map[string]any{"item": existing})
}

func (s *Server) handleDeleteVideoWallPreset(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	id := r.PathValue("id")
	deleted, err := s.store.DeleteVideoWallPreset(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "not_found", "video wall preset not found")
		return
	}
	s.audit(r, "video_wall.preset.delete", id, map[string]any{})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// applyVideoWallInput copies provided pointer fields onto a preset.
func applyVideoWallInput(preset *model.VideoWallPreset, input videoWallPresetInput) {
	if input.Name != nil {
		preset.Name = *input.Name
	}
	if input.Layout != nil {
		preset.Layout = *input.Layout
	}
	if input.DwellSeconds != nil {
		preset.DwellSeconds = *input.DwellSeconds
	}
	if input.CameraIDs != nil {
		preset.CameraIDs = append([]string{}, (*input.CameraIDs)...)
	}
	if input.AutoRotate != nil {
		preset.AutoRotate = *input.AutoRotate
	}
}
