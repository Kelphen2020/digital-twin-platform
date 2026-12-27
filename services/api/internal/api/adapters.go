package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/gb28181"
	"digital-twin-platform/api/internal/media"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/onvif"
)

// SetOnvif configures the ONVIF client used by the adapter endpoints (P56.0).
func (s *Server) SetOnvif(client *onvif.Client, discoveryTimeout time.Duration) {
	s.onvifClient = client
	if discoveryTimeout > 0 {
		s.onvifDiscoveryTimeout = discoveryTimeout
	}
}

// SetOnvifDiscoveryTarget overrides the WS-Discovery target (used by tests to
// point at a local UDP responder instead of the multicast group).
func (s *Server) SetOnvifDiscoveryTarget(target string) { s.onvifDiscoveryTarget = target }

// SetGB28181 attaches the external GB28181 media-gateway adapter (P56.0).
func (s *Server) SetGB28181(adapter *gb28181.Adapter) { s.gbAdapter = adapter }

func (s *Server) onvif() *onvif.Client {
	if s.onvifClient != nil {
		return s.onvifClient
	}
	return onvif.NewClient(6 * time.Second)
}

// handleOnvifProbe is POST /api/onvif/probe: probe an ONVIF device and return
// its identity, media profiles and (redacted) RTSP stream URIs.
func (s *Server) handleOnvifProbe(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	var body struct {
		Endpoint string `json:"endpoint"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if strings.TrimSpace(body.Endpoint) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "endpoint is required (e.g. http://192.168.1.100/onvif/device_service)")
		return
	}
	result, err := s.onvif().Probe(r.Context(), strings.TrimSpace(body.Endpoint), body.Username, body.Password)
	if err != nil {
		writeError(w, http.StatusBadGateway, "onvif_probe_failed", err.Error())
		return
	}
	response := struct {
		Endpoint   string           `json:"endpoint"`
		Device     onvif.DeviceInfo `json:"device"`
		MediaXAddr string           `json:"media_xaddr"`
		Profiles   []onvif.Profile  `json:"profiles"`
		StreamURI  string           `json:"stream_uri"`
	}{Endpoint: result.Endpoint, Device: result.Device, MediaXAddr: result.MediaXAddr, StreamURI: onvif.RedactURI(result.StreamURI)}
	response.Profiles = make([]onvif.Profile, 0, len(result.Profiles))
	for _, profile := range result.Profiles {
		profile.StreamURI = onvif.RedactURI(profile.StreamURI)
		response.Profiles = append(response.Profiles, profile)
	}
	writeJSON(w, http.StatusOK, response)
}

// handleOnvifDiscover is POST /api/onvif/discover: WS-Discovery probe.
func (s *Server) handleOnvifDiscover(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	var body struct {
		TimeoutSeconds int `json:"timeout_seconds"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
	}
	timeout := s.onvifDiscoveryTimeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	if body.TimeoutSeconds > 0 {
		seconds := body.TimeoutSeconds
		if seconds < 1 {
			seconds = 1
		}
		if seconds > 5 {
			seconds = 5
		}
		timeout = time.Duration(seconds) * time.Second
	}
	devices, err := onvif.Discover(r.Context(), s.onvifDiscoveryTarget, timeout)
	if err != nil {
		writeError(w, http.StatusBadGateway, "onvif_discovery_failed", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": devices, "timeout_seconds": int(timeout.Seconds())})
}

// withRTSPCredentials injects the ONVIF account into an RTSP URI when the
// device did not include it (most devices return a bare rtsp:// URL).
func withRTSPCredentials(raw, username, password string) (string, error) {
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", err
	}
	if parsed.Scheme != "rtsp" && parsed.Scheme != "rtsps" {
		return "", errors.New("stream URI is not an rtsp:// URL")
	}
	if parsed.Host == "" {
		return "", errors.New("stream URI has no host")
	}
	if username != "" && parsed.User == nil {
		parsed.User = url.UserPassword(username, password)
	}
	return parsed.String(), nil
}

// handleOnvifApply is POST /api/cameras/{id}/onvif/apply: probe the device,
// pick a media profile, adopt its RTSP URL as the camera source (with
// credentials embedded for ffmpeg) and remember the device identity.
func (s *Server) handleOnvifApply(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.allowCamera(w, r, auth.PermCameraWrite, id) {
		return
	}
	var body struct {
		Endpoint     string `json:"endpoint"`
		Username     string `json:"username"`
		Password     string `json:"password"`
		ProfileToken string `json:"profile_token"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if strings.TrimSpace(body.Endpoint) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "endpoint is required")
		return
	}
	result, err := s.onvif().Probe(r.Context(), strings.TrimSpace(body.Endpoint), body.Username, body.Password)
	if err != nil {
		writeError(w, http.StatusBadGateway, "onvif_probe_failed", err.Error())
		return
	}
	profile, ok := pickOnvifProfile(result, body.ProfileToken)
	if !ok {
		writeError(w, http.StatusBadRequest, "profile_not_found",
			"the requested profile does not exist or has no RTSP stream URI")
		return
	}
	rtspURL, credErr := withRTSPCredentials(profile.StreamURI, body.Username, body.Password)
	if credErr != nil {
		writeError(w, http.StatusBadGateway, "onvif_stream_uri_invalid", credErr.Error())
		return
	}
	camera, applyErr := s.adoptCameraSource(r, id, rtspURL, media.ProtocolRTSP)
	if applyErr != nil {
		s.writeCameraError(w, applyErr)
		return
	}
	device := model.OnvifDevice{
		CameraID: camera.ID, Endpoint: strings.TrimSpace(body.Endpoint),
		Manufacturer: result.Device.Manufacturer, Model: result.Device.Model,
		FirmwareVersion: result.Device.FirmwareVersion, SerialNumber: result.Device.SerialNumber,
		HardwareID: result.Device.HardwareID, ProfileToken: profile.Token, ProfileName: profile.Name,
		StreamURI: onvif.RedactURI(rtspURL), UpdatedAt: time.Now().UTC(),
	}
	if saveErr := s.store.SaveOnvifDevice(r.Context(), device); saveErr != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", saveErr.Error())
		return
	}
	s.audit(r, "camera.onvif.apply", camera.ID, map[string]any{
		"endpoint": device.Endpoint, "model": device.Model, "profile": device.ProfileToken,
	})
	payload := map[string]any{
		"camera": camera, "media": s.mediaStatusFor(camera), "onvif": device,
		"ffmpeg_available": s.media != nil && s.media.Available(),
	}
	if s.media == nil || !s.media.Available() {
		payload["warning"] = "ffmpeg is not available; the ONVIF source was saved but no stream will start until ffmpeg is installed"
	}
	writeJSON(w, http.StatusOK, payload)
}

// pickOnvifProfile returns the requested profile (by token) or the first one
// that has a stream URI.
func pickOnvifProfile(result onvif.ProbeResult, token string) (onvif.Profile, bool) {
	if token != "" {
		for _, profile := range result.Profiles {
			if profile.Token == token && profile.StreamURI != "" {
				return profile, true
			}
		}
		return onvif.Profile{}, false
	}
	for _, profile := range result.Profiles {
		if profile.StreamURI != "" {
			return profile, true
		}
	}
	return onvif.Profile{}, false
}

// adoptCameraSource saves the upstream source + gateway HLS URL, starts the
// media gateway and reconciles the recorder. Shared by the ONVIF and GB28181
// adapters.
func (s *Server) adoptCameraSource(r *http.Request, cameraID, sourceURL, protocol string) (model.Camera, error) {
	hlsURL := media.HLSURL(cameraID)
	camera, err := s.store.UpdateCamera(r.Context(), cameraID, model.CameraPatch{
		StreamURL: &hlsURL, SourceURL: &sourceURL, SourceProtocol: &protocol,
	})
	if err != nil {
		return model.Camera{}, err
	}
	if s.media != nil && s.media.Available() {
		s.media.Apply(media.Source{CameraID: camera.ID, Protocol: protocol, URL: sourceURL})
	}
	s.applyRecorder(camera)
	return camera, nil
}

// handleGetCameraOnvif is GET /api/cameras/{id}/onvif.
func (s *Server) handleGetCameraOnvif(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	device, found, err := s.store.GetOnvifDevice(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "no ONVIF identity recorded for this camera")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": device})
}

// handleGB28181Streams is GET /api/gb28181/streams: list live streams from the
// external GB28181 media gateway.
func (s *Server) handleGB28181Streams(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	if s.gbAdapter == nil || !s.gbAdapter.Available() {
		writeError(w, http.StatusServiceUnavailable, "gb28181_unavailable",
			"GB28181 media gateway is not configured (set GB28181_MEDIA_API)")
		return
	}
	streams, err := s.gbAdapter.ListStreams(r.Context())
	if err != nil {
		writeError(w, http.StatusBadGateway, "gb28181_gateway_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": streams, "total": len(streams)})
}

// handleGB28181Import is POST /api/gb28181/import: bind a gateway stream to a
// camera and adopt its RTSP URL as the camera source.
func (s *Server) handleGB28181Import(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	var body struct {
		CameraID string `json:"camera_id"`
		App      string `json:"app"`
		Stream   string `json:"stream"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	body.CameraID = strings.TrimSpace(body.CameraID)
	body.App = strings.TrimSpace(body.App)
	body.Stream = strings.TrimSpace(body.Stream)
	if body.CameraID == "" || body.App == "" || body.Stream == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "camera_id, app and stream are required")
		return
	}
	if !s.allowCamera(w, r, auth.PermCameraWrite, body.CameraID) {
		return
	}
	if s.gbAdapter == nil || !s.gbAdapter.Available() {
		writeError(w, http.StatusServiceUnavailable, "gb28181_unavailable",
			"GB28181 media gateway is not configured (set GB28181_MEDIA_API)")
		return
	}
	stream, err := s.gbAdapter.StreamFor(r.Context(), body.App, body.Stream)
	if err != nil {
		if errors.Is(err, gb28181.ErrNotFound) {
			writeError(w, http.StatusNotFound, "stream_not_found", "stream is not present at the GB28181 media gateway")
			return
		}
		writeError(w, http.StatusBadGateway, "gb28181_gateway_error", err.Error())
		return
	}
	if stream.RTSPURL == "" {
		writeError(w, http.StatusBadRequest, "rtsp_base_missing",
			"GB28181 RTSP base is not configured (set GB28181_RTSP_BASE)")
		return
	}
	camera, applyErr := s.adoptCameraSource(r, body.CameraID, stream.RTSPURL, media.ProtocolRTSP)
	if applyErr != nil {
		s.writeCameraError(w, applyErr)
		return
	}
	now := time.Now().UTC()
	device := model.GB28181Device{
		ID: newID("gb"), CameraID: camera.ID, CameraCode: camera.Code,
		DeviceID: stream.DeviceID, ChannelID: stream.ChannelID,
		App: stream.App, Stream: stream.Stream, SourceURI: onvif.RedactURI(stream.RTSPURL),
		CreatedAt: now, UpdatedAt: now,
	}
	// Re-use an existing binding's ID (and creation time) for the same tuple.
	existingList, _ := s.store.ListGB28181Devices(r.Context())
	for _, existing := range existingList {
		if existing.CameraID == camera.ID && existing.App == stream.App && existing.Stream == stream.Stream {
			device.ID = existing.ID
			device.CreatedAt = existing.CreatedAt
		}
	}
	if saveErr := s.store.SaveGB28181Device(r.Context(), device); saveErr != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", saveErr.Error())
		return
	}
	s.audit(r, "gb28181.import", device.ID, map[string]any{
		"camera_id": camera.ID, "app": stream.App, "stream": stream.Stream,
		"device_id": stream.DeviceID, "channel_id": stream.ChannelID,
	})
	payload := map[string]any{
		"camera": camera, "media": s.mediaStatusFor(camera), "device": device,
		"ffmpeg_available": s.media != nil && s.media.Available(),
	}
	if s.media == nil || !s.media.Available() {
		payload["warning"] = "ffmpeg is not available; the GB28181 source was saved but no stream will start until ffmpeg is installed"
	}
	writeJSON(w, http.StatusOK, payload)
}

// handleGB28181Devices is GET /api/gb28181/devices.
func (s *Server) handleGB28181Devices(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	devices, err := s.store.ListGB28181Devices(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": devices})
}

// handleGB28181Delete is DELETE /api/gb28181/devices/{id}.
func (s *Server) handleGB28181Delete(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	id := r.PathValue("id")
	deleted, err := s.store.DeleteGB28181Device(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "not_found", "GB28181 binding not found")
		return
	}
	s.audit(r, "gb28181.device.delete", id, map[string]any{})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
