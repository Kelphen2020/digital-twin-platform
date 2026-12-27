package api

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/recording"
	"digital-twin-platform/api/internal/store"
)

// SetRecording attaches the ffmpeg segment recorder used for playback and
// event-linked replay (P55.0). retention == 0 disables automatic purging.
func (s *Server) SetRecording(rec *recording.Recorder, retention, indexEvery time.Duration) {
	s.recorder = rec
	if rec != nil {
		s.recordingDir = rec.Dir()
	}
	s.recordingRetention = retention
	s.recordingIndexEvery = indexEvery
}

// StartRecording starts recorders for cameras that already have recording
// enabled and launches the index/purge loop.
func (s *Server) StartRecording(ctx context.Context) {
	if s.recorder == nil || !s.recorder.Available() {
		return
	}
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		return
	}
	started := 0
	for _, tenant := range tenants {
		cameras, listErr := s.store.ListCameras(store.WithTenant(ctx, tenant.ID))
		if listErr != nil {
			continue
		}
		for _, camera := range cameras {
			if s.recordingWanted(camera) {
				s.recorder.Apply(recording.Source{CameraID: camera.ID, Protocol: camera.SourceProtocol, URL: camera.SourceURL})
				started++
			}
		}
	}
	log.Printf("api: recording started for %d camera(s)", started)
	go s.runRecordingLoop(ctx)
}

// recordingWanted reports whether a camera should be recording right now.
func (s *Server) recordingWanted(camera model.Camera) bool {
	return camera.RecordEnabled && camera.SourceURL != "" && camera.SourceProtocol != ""
}

// applyRecorder reconciles the ffmpeg recorder with a camera's current config.
func (s *Server) applyRecorder(camera model.Camera) {
	if s.recorder == nil {
		return
	}
	if s.recordingWanted(camera) {
		s.recorder.Apply(recording.Source{CameraID: camera.ID, Protocol: camera.SourceProtocol, URL: camera.SourceURL})
	} else {
		s.recorder.Stop(camera.ID)
	}
}

// runRecordingLoop indexes newly finalized segments and enforces retention.
func (s *Server) runRecordingLoop(ctx context.Context) {
	interval := s.recordingIndexEvery
	if interval <= 0 {
		interval = 10 * time.Second
	}
	lastPurge := time.Now()
	s.indexRecordings(ctx)
	if s.recordingRetention > 0 {
		s.purgeRecordingsBefore(ctx, time.Now().UTC().Add(-s.recordingRetention))
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.indexRecordings(ctx)
			if s.recordingRetention > 0 && time.Since(lastPurge) >= 5*time.Minute {
				s.purgeRecordingsBefore(ctx, time.Now().UTC().Add(-s.recordingRetention))
				lastPurge = time.Now()
			}
		}
	}
}

// indexRecordings scans each camera's recording directory and inserts segments
// that are complete and not yet indexed. Returns the number added.
func (s *Server) indexRecordings(ctx context.Context) int {
	if s.recorder == nil {
		return 0
	}
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		return 0
	}
	added := 0
	for _, tenant := range tenants {
		tenantCtx := store.WithTenant(ctx, tenant.ID)
		cameras, listErr := s.store.ListCameras(tenantCtx)
		if listErr != nil {
			continue
		}
		for _, camera := range cameras {
			existing, listErr := s.store.ListRecordingSegments(tenantCtx, store.RecordingFilter{CameraID: camera.ID})
			if listErr != nil {
				continue
			}
			known := make(map[string]bool, len(existing))
			for _, segment := range existing {
				known[segment.FileName] = true
			}
			files := s.recorder.Scan(tenantCtx, camera.ID, known)
			for _, file := range files {
				now := time.Now().UTC()
				segment := model.RecordingSegment{
					ID: newID("rec"), CameraID: camera.ID, CameraCode: camera.Code,
					FileName: file.FileName, StartedAt: file.StartedAt,
					EndedAt:         file.StartedAt.Add(time.Duration(file.DurationSeconds * float64(time.Second))),
					DurationSeconds: file.DurationSeconds, SizeBytes: file.SizeBytes, CreatedAt: now,
				}
				if ok, addErr := s.store.AddRecordingSegment(tenantCtx, segment); addErr == nil && ok {
					added++
				}
			}
		}
	}
	return added
}

// purgeRecordingsBefore deletes indexed segments (and their files) that ended
// before the cutoff, across every tenant.
func (s *Server) purgeRecordingsBefore(ctx context.Context, before time.Time) (int, int64) {
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		return 0, 0
	}
	removedCount := 0
	var freed int64
	for _, tenant := range tenants {
		tenantCtx := store.WithTenant(ctx, tenant.ID)
		removed, purgeErr := s.store.DeleteRecordingSegmentsBefore(tenantCtx, before)
		if purgeErr != nil {
			continue
		}
		for _, segment := range removed {
			freed += segment.SizeBytes
			if full, ok := s.recordingPath(segment.FileName); ok {
				_ = os.Remove(full)
			}
			removedCount++
		}
	}
	if removedCount > 0 {
		log.Printf("api: recordings purged before %s: %d segment(s), %d bytes", before.Format(time.RFC3339), removedCount, freed)
	}
	return removedCount, freed
}

// recordingPath resolves a relative recording file name, refusing traversal.
func (s *Server) recordingPath(rel string) (string, bool) {
	base := filepath.Clean(s.recordingDir)
	if s.recordingDir == "" {
		return "", false
	}
	cleanRel := path.Clean("/" + rel)
	cleanRel = strings.TrimPrefix(cleanRel, "/")
	if cleanRel == "" || cleanRel == "." {
		return "", false
	}
	full := filepath.Join(base, filepath.FromSlash(cleanRel))
	if !strings.HasPrefix(full, base+string(os.PathSeparator)) {
		return "", false
	}
	return full, true
}

// recordingStatusItem is one row of GET /api/recordings/status.
type recordingStatusItem struct {
	CameraID       string `json:"camera_id"`
	Code           string `json:"code"`
	Name           string `json:"name"`
	RecordEnabled  bool   `json:"record_enabled"`
	State          string `json:"state"`
	Restarts       int    `json:"restarts"`
	Error          string `json:"error,omitempty"`
	SegmentSeconds int    `json:"segment_seconds"`
	SegmentDir     string `json:"segment_dir,omitempty"`
}

// recordingStatusFor merges a camera's record switch with recorder runtime state.
func (s *Server) recordingStatusFor(camera model.Camera) recordingStatusItem {
	item := recordingStatusItem{
		CameraID: camera.ID, Code: camera.Code, Name: camera.Name,
		RecordEnabled: camera.RecordEnabled, State: "idle",
	}
	if s.recorder != nil {
		item.SegmentSeconds = s.recorder.SegmentSeconds()
	}
	if camera.RecordEnabled && s.recorder != nil {
		if status, ok := s.recorder.StatusOf(camera.ID); ok {
			item.State = status.State
			item.Restarts = status.Restarts
			item.Error = status.Error
			item.SegmentDir = status.SegmentDir
		}
	}
	return item
}

// handleSetCameraRecording is PUT /api/cameras/{id}/recording (P55.0).
func (s *Server) handleSetCameraRecording(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.allowCamera(w, r, auth.PermCameraWrite, id) {
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Enabled == nil {
		writeError(w, http.StatusBadRequest, "bad_request", "enabled (boolean) is required")
		return
	}
	camera, err := s.store.GetCamera(r.Context(), id)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	if *body.Enabled && (camera.SourceURL == "" || camera.SourceProtocol == "") {
		writeError(w, http.StatusBadRequest, "source_required",
			"configure a media source (PUT /api/cameras/{id}/source) before enabling recording")
		return
	}
	updated, err := s.store.UpdateCamera(r.Context(), id, model.CameraPatch{RecordEnabled: body.Enabled})
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	s.applyRecorder(updated)
	s.audit(r, "camera.recording.set", id, map[string]any{
		"enabled": updated.RecordEnabled, "segment_seconds": s.recorder.SegmentSeconds(),
	})
	payload := map[string]any{
		"camera": updated, "recording": s.recordingStatusFor(updated),
		"ffmpeg_available": s.recorder != nil && s.recorder.Available(),
	}
	if *body.Enabled && (s.recorder == nil || !s.recorder.Available()) {
		payload["warning"] = "ffmpeg is not available; recording switch saved but no segments will be written"
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleRecordingStatus is GET /api/recordings/status.
func (s *Server) handleRecordingStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	cameras, err := s.store.ListCameras(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	items := make([]recordingStatusItem, 0, len(cameras))
	for _, camera := range cameras {
		items = append(items, s.recordingStatusFor(camera))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":            items,
		"ffmpeg_available": s.recorder != nil && s.recorder.Available(),
		"retention_hours":  s.recordingRetention.Hours(),
		"index_seconds":    s.recordingIndexEvery.Seconds(),
	})
}

// handleListRecordings is GET /api/recordings?camera_id=&from=&to=&limit=.
func (s *Server) handleListRecordings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	from, to, timeErr := parseRecordingWindow(r)
	if timeErr != "" {
		writeError(w, http.StatusBadRequest, "bad_request", timeErr)
		return
	}
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 1000 {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 1000")
			return
		}
		limit = parsed
	}
	segments, err := s.store.ListRecordingSegments(r.Context(), store.RecordingFilter{
		CameraID: strings.TrimSpace(r.URL.Query().Get("camera_id")),
		From:     from, To: to, Limit: limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": segments, "from": from, "to": to, "total": len(segments),
	})
}

// handleEventReplay is GET /api/events/{id}/replay?before=10&after=30: the
// recording segments around an event, plus the offset to seek to inside the
// first segment.
func (s *Server) handleEventReplay(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	event, err := s.store.GetEvent(r.Context(), r.PathValue("id"))
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "event not found")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	before := clampQueryInt(r, "before", 10, 0, 120)
	after := clampQueryInt(r, "after", 30, 0, 300)
	windowStart := event.OccurredAt.Add(-time.Duration(before) * time.Second)
	windowEnd := event.OccurredAt.Add(time.Duration(after) * time.Second)
	segments, err := s.store.ListRecordingSegments(r.Context(), store.RecordingFilter{
		CameraID: event.CameraID, From: windowStart, To: windowEnd, Limit: 200,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	offset := 0.0
	if len(segments) > 0 && windowStart.After(segments[0].StartedAt) {
		offset = windowStart.Sub(segments[0].StartedAt).Seconds()
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"event_id": event.ID, "camera_id": event.CameraID, "camera_code": event.CameraCode,
		"event_at": event.OccurredAt, "window_start": windowStart, "window_end": windowEnd,
		"before_seconds": before, "after_seconds": after,
		"segments": segments, "start_offset_seconds": offset,
		"has_recording": len(segments) > 0,
	})
}

// handlePurgeRecordings is POST /api/recordings/purge (admin): delete recordings
// older than the retention window (or an explicit before timestamp).
func (s *Server) handlePurgeRecordings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	var body struct {
		Before string `json:"before"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	var before time.Time
	switch {
	case strings.TrimSpace(body.Before) != "":
		parsed, err := parseFlexibleTime(body.Before)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "before must be RFC3339 or unix seconds")
			return
		}
		before = parsed
	case s.recordingRetention > 0:
		before = time.Now().UTC().Add(-s.recordingRetention)
	default:
		writeError(w, http.StatusBadRequest, "bad_request",
			"recording retention is disabled; pass an explicit before timestamp")
		return
	}
	removed, freed := s.purgeRecordingsBefore(r.Context(), before)
	s.audit(r, "recordings.purge", "recordings", map[string]any{
		"before": before.Format(time.RFC3339), "removed": removed, "bytes_freed": freed,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"removed": removed, "bytes_freed": freed, "before": before,
	})
}

// handleRecordingsFile serves MP4 segments (with Range support via ServeFile).
func (s *Server) handleRecordingsFile(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/recordings/")
	full, ok := s.recordingPath(rel)
	if !ok {
		http.NotFound(w, r)
		return
	}
	info, err := os.Stat(full)
	if err != nil || info.IsDir() {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	http.ServeFile(w, r, full)
}

// parseRecordingWindow reads from/to (RFC3339 or unix seconds); defaults to the
// last 24 hours.
func parseRecordingWindow(r *http.Request) (time.Time, time.Time, string) {
	now := time.Now().UTC()
	from := now.Add(-24 * time.Hour)
	to := now
	if raw := strings.TrimSpace(r.URL.Query().Get("from")); raw != "" {
		parsed, err := parseFlexibleTime(raw)
		if err != nil {
			return time.Time{}, time.Time{}, "from must be RFC3339 or unix seconds"
		}
		from = parsed
	}
	if raw := strings.TrimSpace(r.URL.Query().Get("to")); raw != "" {
		parsed, err := parseFlexibleTime(raw)
		if err != nil {
			return time.Time{}, time.Time{}, "to must be RFC3339 or unix seconds"
		}
		to = parsed
	}
	if !from.Before(to) {
		return time.Time{}, time.Time{}, "from must be before to"
	}
	return from, to, ""
}

func parseFlexibleTime(raw string) (time.Time, error) {
	if parsed, err := time.Parse(time.RFC3339, raw); err == nil {
		return parsed.UTC(), nil
	}
	seconds, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(seconds, 0).UTC(), nil
}

// clampQueryInt parses a bounded integer query parameter and clamps it to
// [min, max]; an absent or unparseable value uses fallback.
func clampQueryInt(r *http.Request, name string, fallback, min, max int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	if value < min {
		return min
	}
	if value > max {
		return max
	}
	return value
}
