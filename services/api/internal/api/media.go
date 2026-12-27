package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/media"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// SetMediaGateway attaches the ffmpeg supervisor used for real camera sources
// (P53.0). When unset, /api/media/* reports ffmpeg_available=false and source
// configuration is still saved (the gateway starts on the next boot).
func (s *Server) SetMediaGateway(gateway *media.Gateway) {
	s.media = gateway
	if gateway != nil {
		s.hlsDir = gateway.HLSRoot()
	}
}

// SetLegacyHLS sets the directory that still serves the built-in demo playlist
// (/hls/test.m3u8 produced by scripts/make_hls.sh).
func (s *Server) SetLegacyHLS(dir string) { s.legacyHLS = dir }

// StartMediaGateway applies every camera that already has a source configured.
// It is called once after the store is ready.
func (s *Server) StartMediaGateway(ctx context.Context) {
	if s.media == nil || !s.media.Available() {
		return
	}
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		return
	}
	for _, tenant := range tenants {
		cameras, listErr := s.store.ListCameras(store.WithTenant(ctx, tenant.ID))
		if listErr != nil {
			continue
		}
		s.media.Start(cameras)
	}
}

// mediaStatusItem is one row of GET /api/media/status.
type mediaStatusItem struct {
	CameraID  string `json:"camera_id"`
	Code      string `json:"code"`
	Name      string `json:"name"`
	Protocol  string `json:"protocol"`
	SourceURL string `json:"source_url"`
	State     string `json:"state"`
	HLSURL    string `json:"hls_url"`
	StreamURL string `json:"stream_url"`
	Restarts  int    `json:"restarts"`
	Error     string `json:"error,omitempty"`
	StartedAt string `json:"started_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
	// P55: recording switch + recorder runtime state for the same camera.
	RecordEnabled  bool   `json:"record_enabled"`
	RecordingState string `json:"recording_state"`
}

// handleMediaStatus is GET /api/media/status: per-camera gateway state merged
// with the persisted source configuration.
func (s *Server) handleMediaStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	cameras, err := s.store.ListCameras(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	items := make([]mediaStatusItem, 0, len(cameras))
	for _, cam := range cameras {
		item := mediaStatusItem{
			CameraID:       cam.ID,
			Code:           cam.Code,
			Name:           cam.Name,
			Protocol:       cam.SourceProtocol,
			SourceURL:      media.RedactURL(cam.SourceURL),
			State:          media.StateIdle,
			RecordEnabled:  cam.RecordEnabled,
			RecordingState: s.recordingStatusFor(cam).State,
		}
		if cam.StreamURL != nil {
			item.StreamURL = *cam.StreamURL
		}
		if s.media != nil && cam.SourceProtocol != "" {
			if status, ok := s.media.StatusOf(cam.ID); ok {
				item.State = status.State
				item.Restarts = status.Restarts
				item.HLSURL = status.HLSURL
				item.Error = status.Error
				if !status.UpdatedAt.IsZero() {
					item.UpdatedAt = status.UpdatedAt.Format(time.RFC3339)
				}
				if status.StartedAt != nil {
					item.StartedAt = status.StartedAt.Format(time.RFC3339)
				}
				if status.SourceURL != "" {
					item.SourceURL = status.SourceURL
				}
				if status.Protocol != "" {
					item.Protocol = status.Protocol
				}
			}
		}
		items = append(items, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items":            items,
		"ffmpeg_available": s.media != nil && s.media.Available(),
	})
}

// handleSetCameraSource is PUT /api/cameras/{id}/source (P53.0): save the
// upstream source and (re)start the gateway worker, pointing stream_url at the
// republished HLS playlist.
func (s *Server) handleSetCameraSource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.allowCamera(w, r, auth.PermCameraWrite, id) {
		return
	}
	var body struct {
		SourceURL      string `json:"source_url"`
		SourceProtocol string `json:"source_protocol"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	protocol := strings.ToLower(strings.TrimSpace(body.SourceProtocol))
	url := strings.TrimSpace(body.SourceURL)
	if protocol == "" {
		protocol = media.ProtocolRTSP
	}
	if !media.ValidProtocol(protocol) {
		writeError(w, http.StatusBadRequest, "bad_request",
			"source_protocol must be rtsp, hls, file or test")
		return
	}
	if protocol == media.ProtocolTest && url == "" {
		url = "testsrc2"
	}
	if url == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "source_url is required")
		return
	}
	if len(url) > 1024 {
		writeError(w, http.StatusBadRequest, "bad_request", "source_url is too long")
		return
	}
	if !validSourceURL(protocol, url) {
		writeError(w, http.StatusBadRequest, "bad_request",
			"source_url does not match the protocol (rtsp://, http(s):// or a local file path)")
		return
	}
	if protocol == media.ProtocolFile {
		info, statErr := os.Stat(url)
		if statErr != nil || info.IsDir() {
			writeError(w, http.StatusBadRequest, "bad_request", "source file does not exist")
			return
		}
	}
	hlsURL := media.HLSURL(id)
	camera, err := s.store.UpdateCamera(r.Context(), id, model.CameraPatch{
		StreamURL:      &hlsURL,
		SourceURL:      &url,
		SourceProtocol: &protocol,
	})
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	if s.media != nil && s.media.Available() {
		s.media.Apply(media.Source{CameraID: camera.ID, Protocol: protocol, URL: url})
	}
	// P55: a recording camera follows source changes (or stops if cleared).
	s.applyRecorder(camera)
	s.audit(r, "camera.source.set", camera.ID, map[string]any{
		"protocol": protocol, "source": media.RedactURL(url),
	})
	available := s.media != nil && s.media.Available()
	payload := map[string]any{
		"camera": camera, "media": s.mediaStatusFor(camera),
		"ffmpeg_available": available,
	}
	if !available {
		payload["warning"] = "ffmpeg is not available; source saved but the stream will not start until ffmpeg is installed"
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleDeleteCameraSource is DELETE /api/cameras/{id}/source.
func (s *Server) handleDeleteCameraSource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.allowCamera(w, r, auth.PermCameraWrite, id) {
		return
	}
	current, err := s.store.GetCamera(r.Context(), id)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	if s.media != nil {
		s.media.Stop(id)
	}
	empty := ""
	patch := model.CameraPatch{SourceURL: &empty, SourceProtocol: &empty}
	if current.StreamURL != nil && *current.StreamURL == media.HLSURL(id) {
		patch.StreamURL = &empty
	}
	camera, err := s.store.UpdateCamera(r.Context(), id, patch)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	s.applyRecorder(camera)
	s.audit(r, "camera.source.clear", camera.ID, map[string]any{})
	writeJSON(w, http.StatusOK, map[string]any{"camera": camera, "media": s.mediaStatusFor(camera)})
}

// handleRestartCameraSource is POST /api/cameras/{id}/source/restart.
func (s *Server) handleRestartCameraSource(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.allowCamera(w, r, auth.PermCameraWrite, id) {
		return
	}
	camera, err := s.store.GetCamera(r.Context(), id)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	if camera.SourceURL == "" || camera.SourceProtocol == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "camera has no media source configured")
		return
	}
	if s.media == nil || !s.media.Available() {
		writeError(w, http.StatusServiceUnavailable, "media_unavailable", "ffmpeg is not available on this host")
		return
	}
	s.media.Apply(media.Source{CameraID: camera.ID, Protocol: camera.SourceProtocol, URL: camera.SourceURL})
	s.applyRecorder(camera)
	s.audit(r, "camera.source.restart", camera.ID, map[string]any{"protocol": camera.SourceProtocol})
	writeJSON(w, http.StatusOK, map[string]any{"camera": camera, "media": s.mediaStatusFor(camera)})
}

// handleProbeMedia is POST /api/media/probe: inspect a source with ffprobe.
func (s *Server) handleProbeMedia(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	var body struct {
		SourceURL      string `json:"source_url"`
		SourceProtocol string `json:"source_protocol"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	protocol := strings.ToLower(strings.TrimSpace(body.SourceProtocol))
	if protocol == "" {
		protocol = media.ProtocolRTSP
	}
	url := strings.TrimSpace(body.SourceURL)
	if !media.ValidProtocol(protocol) {
		writeError(w, http.StatusBadRequest, "bad_request",
			"source_protocol must be rtsp, hls, file or test")
		return
	}
	if s.media == nil {
		writeJSON(w, http.StatusOK, media.ProbeResult{OK: false, Protocol: protocol, Error: "media gateway is not configured"})
		return
	}
	writeJSON(w, http.StatusOK, s.media.Probe(r.Context(), protocol, url))
}

// mediaStatusFor returns the current status row for one camera.
func (s *Server) mediaStatusFor(camera model.Camera) mediaStatusItem {
	item := mediaStatusItem{
		CameraID:       camera.ID,
		Code:           camera.Code,
		Name:           camera.Name,
		Protocol:       camera.SourceProtocol,
		SourceURL:      media.RedactURL(camera.SourceURL),
		State:          media.StateIdle,
		RecordEnabled:  camera.RecordEnabled,
		RecordingState: s.recordingStatusFor(camera).State,
	}
	if camera.StreamURL != nil {
		item.StreamURL = *camera.StreamURL
	}
	if s.media != nil && camera.SourceProtocol != "" {
		if status, ok := s.media.StatusOf(camera.ID); ok {
			item.State = status.State
			item.Restarts = status.Restarts
			item.HLSURL = status.HLSURL
			item.Error = status.Error
			if status.StartedAt != nil {
				item.StartedAt = status.StartedAt.Format(time.RFC3339)
			}
			if !status.UpdatedAt.IsZero() {
				item.UpdatedAt = status.UpdatedAt.Format(time.RFC3339)
			}
		}
	}
	return item
}

// handleHLS serves the media gateway's HLS output and the legacy demo playlist.
// Playlists are never cached; segments may be cached briefly.
func (s *Server) handleHLS(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/hls/")
	clean := path.Clean("/" + name)
	rel := strings.TrimPrefix(clean, "/")
	if rel == "" || rel == "." {
		http.NotFound(w, r)
		return
	}
	for _, dir := range []string{s.hlsDir, s.legacyHLS} {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		base := filepath.Clean(dir)
		full := filepath.Join(base, filepath.FromSlash(rel))
		if !strings.HasPrefix(full, base+string(os.PathSeparator)) {
			continue
		}
		info, err := os.Stat(full)
		if err != nil || info.IsDir() {
			continue
		}
		if strings.HasSuffix(rel, ".m3u8") {
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=30")
		}
		w.Header().Set("Access-Control-Allow-Origin", "*")
		http.ServeFile(w, r, full)
		return
	}
	http.NotFound(w, r)
}

// validSourceURL checks the URL shape against the protocol before saving.
func validSourceURL(protocol, raw string) bool {
	switch protocol {
	case media.ProtocolRTSP:
		return strings.HasPrefix(raw, "rtsp://") || strings.HasPrefix(raw, "rtsps://")
	case media.ProtocolHLS:
		return strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") ||
			strings.HasPrefix(raw, "/hls/")
	case media.ProtocolFile:
		return !strings.Contains(raw, "://")
	case media.ProtocolTest:
		return true
	default:
		return false
	}
}
