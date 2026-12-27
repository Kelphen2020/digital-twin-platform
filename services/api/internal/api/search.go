package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
	"digital-twin-platform/api/internal/vision"
)

// ---- attribute / full-text event search (P60.0) ----------------------------

type searchFacetCamera struct {
	ID     string `json:"id"`
	Code   string `json:"code"`
	Name   string `json:"name"`
	AreaID string `json:"area_id,omitempty"`
	Count  int    `json:"count"`
}

// handleSearchEvents is GET /api/search/events. It supports type, severity,
// status, camera_id, area_id, from/to, min/max confidence, free-text `q` and
// dynamic `attr.<key>=<value>` attribute filters, plus sort/limit/offset.
func (s *Server) handleSearchEvents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	query := r.URL.Query()
	filter := store.EventSearchFilter{
		Type:     strings.TrimSpace(query.Get("type")),
		Severity: strings.TrimSpace(query.Get("severity")),
		Status:   strings.TrimSpace(query.Get("status")),
		CameraID: strings.TrimSpace(query.Get("camera_id")),
		Query:    strings.TrimSpace(query.Get("q")),
		Sort:     strings.TrimSpace(query.Get("sort")),
		Attrs:    map[string]string{},
	}
	if filter.Type != "" && !validSearchEventType(filter.Type) {
		writeError(w, http.StatusBadRequest, "bad_request", "unknown event type")
		return
	}
	if filter.Severity != "" && !validSearchSeverity(filter.Severity) {
		writeError(w, http.StatusBadRequest, "bad_request", "unknown severity")
		return
	}
	switch filter.Sort {
	case "", "occurred_desc", "occurred_asc", "confidence_desc":
	default:
		writeError(w, http.StatusBadRequest, "bad_request", "sort must be occurred_desc, occurred_asc or confidence_desc")
		return
	}
	from, fromErr := parseSearchTime(query.Get("from"), false)
	if fromErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "from must be RFC3339, YYYY-MM-DD or YYYY-MM-DDTHH:MM")
		return
	}
	to, toErr := parseSearchTime(query.Get("to"), true)
	if toErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "to must be RFC3339, YYYY-MM-DD or YYYY-MM-DDTHH:MM")
		return
	}
	if from != nil && to != nil && from.After(*to) {
		writeError(w, http.StatusBadRequest, "bad_request", "from must not be after to")
		return
	}
	filter.From, filter.To = from, to
	if raw := strings.TrimSpace(query.Get("min_confidence")); raw != "" {
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || value < 0 || value > 1 {
			writeError(w, http.StatusBadRequest, "bad_request", "min_confidence must be within [0,1]")
			return
		}
		filter.MinConfidence = &value
	}
	if raw := strings.TrimSpace(query.Get("max_confidence")); raw != "" {
		value, err := strconv.ParseFloat(raw, 64)
		if err != nil || value < 0 || value > 1 {
			writeError(w, http.StatusBadRequest, "bad_request", "max_confidence must be within [0,1]")
			return
		}
		filter.MaxConfidence = &value
	}
	if filter.MinConfidence != nil && filter.MaxConfidence != nil && *filter.MinConfidence > *filter.MaxConfidence {
		writeError(w, http.StatusBadRequest, "bad_request", "min_confidence must not exceed max_confidence")
		return
	}
	for key, values := range query {
		if !strings.HasPrefix(key, "attr.") {
			continue
		}
		attrKey := strings.TrimSpace(strings.TrimPrefix(key, "attr."))
		if attrKey == "" || len([]rune(attrKey)) > 40 {
			writeError(w, http.StatusBadRequest, "bad_request", "attr.<key> requires a key of at most 40 characters")
			return
		}
		if len(values) == 0 || strings.TrimSpace(values[0]) == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "attr."+attrKey+" requires a value")
			return
		}
		if len([]rune(values[0])) > 100 {
			writeError(w, http.StatusBadRequest, "bad_request", "attribute value is too long")
			return
		}
		filter.Attrs[attrKey] = strings.TrimSpace(values[0])
	}
	limit := 30
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 200)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 200")
			return
		}
		limit = parsed
	}
	offset := 0
	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			writeError(w, http.StatusBadRequest, "bad_request", "offset must be >= 0")
			return
		}
		offset = parsed
	}

	// Camera visibility + optional area filter (resolved to camera ids).
	visible, restricted := s.visibleCameras(r.Context(), userOf(r))
	if restricted && filter.CameraID != "" && !containsString(visible, filter.CameraID) {
		writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
		return
	}
	cameras, err := s.store.ListCameras(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	cameraByID := make(map[string]model.Camera, len(cameras))
	for _, camera := range cameras {
		cameraByID[camera.ID] = camera
	}
	var allowed []string
	if restricted {
		allowed = visible
	}
	if areaID := strings.TrimSpace(query.Get("area_id")); areaID != "" {
		areaCams := make([]string, 0, 4)
		for _, camera := range cameras {
			if camera.AreaID == areaID && (!restricted || containsString(visible, camera.ID)) {
				areaCams = append(areaCams, camera.ID)
			}
		}
		allowed = areaCams
		if len(areaCams) == 0 {
			writeSearchEmpty(w, limit, offset)
			return
		}
	}
	if restricted && len(allowed) == 0 {
		writeSearchEmpty(w, limit, offset)
		return
	}
	if len(allowed) > 0 {
		filter.CameraIDs = allowed
	}

	// Fetch matched events (capped) so facets are computed on the whole match set.
	filter.Limit = 5000
	matched, total, err := s.store.SearchEvents(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	snapshots, _ := s.store.ListEventSnapshots(r.Context())
	hasSnapshot := make(map[string]bool, len(snapshots))
	for _, snap := range snapshots {
		hasSnapshot[snap.EventID] = true
	}
	for i := range matched {
		matched[i].HasSnapshot = hasSnapshot[matched[i].ID]
	}
	if settings, applies := s.maskingForRequest(r); applies {
		// Mask before building facets so attribute facet values never leak the
		// original sensitive strings.
		for i := range matched {
			matched[i] = maskEvent(matched[i], settings)
		}
	}
	facets := buildSearchFacets(matched, cameraByID)

	page := []model.Event{}
	if offset < len(matched) {
		end := offset + limit
		if end > len(matched) {
			end = len(matched)
		}
		page = matched[offset:end]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": page, "total": total, "limit": limit, "offset": offset,
		"sort": filter.Sort, "facets": facets, "truncated": total > len(matched),
	})
}

func writeSearchEmpty(w http.ResponseWriter, limit, offset int) {
	writeJSON(w, http.StatusOK, map[string]any{
		"items": []model.Event{}, "total": 0, "limit": limit, "offset": offset,
		"facets": map[string]any{"types": map[string]int{}, "severities": map[string]int{}, "statuses": map[string]int{}, "cameras": []searchFacetCamera{}, "areas": map[string]int{}, "attributes": map[string]map[string]int{}},
	})
}

func validSearchEventType(value string) bool {
	switch value {
	case "person", "vehicle", "intrusion", "smoke", "no_helmet", "other":
		return true
	}
	return false
}

func validSearchSeverity(value string) bool {
	switch value {
	case "info", "warn", "critical":
		return true
	}
	return false
}

// parseSearchTime accepts RFC3339, "YYYY-MM-DDTHH:MM" (server local time) and
// "YYYY-MM-DD" (UTC). For date-only `to` values the whole day is included.
func parseSearchTime(raw string, endOfDay bool) (*time.Time, error) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return nil, nil
	}
	if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		utc := parsed.UTC()
		return &utc, nil
	}
	if parsed, err := time.ParseInLocation("2006-01-02T15:04", value, time.Local); err == nil {
		utc := parsed.UTC()
		return &utc, nil
	}
	if parsed, err := time.ParseInLocation("2006-01-02", value, time.UTC); err == nil {
		if endOfDay {
			parsed = parsed.Add(24*time.Hour - time.Nanosecond)
		}
		utc := parsed.UTC()
		return &utc, nil
	}
	return nil, errors.New("invalid time")
}

// buildSearchFacets aggregates the matched events into UI filter facets.
func buildSearchFacets(events []model.Event, cameras map[string]model.Camera) map[string]any {
	types := map[string]int{}
	severities := map[string]int{}
	statuses := map[string]int{}
	areas := map[string]int{}
	attrValues := map[string]map[string]int{}
	camCounts := map[string]int{}
	for _, event := range events {
		types[event.Type]++
		severities[event.Severity]++
		statuses[event.Status]++
		camCounts[event.CameraID]++
		if camera, ok := cameras[event.CameraID]; ok && camera.AreaID != "" {
			areas[camera.AreaID]++
		}
		for key, value := range event.Attributes {
			if value == nil {
				continue
			}
			text := fmt.Sprint(value)
			if len([]rune(text)) > 60 {
				continue
			}
			if attrValues[key] == nil {
				attrValues[key] = map[string]int{}
			}
			attrValues[key][text]++
		}
	}
	cameraFacets := make([]searchFacetCamera, 0, len(camCounts))
	for id, count := range camCounts {
		item := searchFacetCamera{ID: id, Count: count}
		if camera, ok := cameras[id]; ok {
			item.Code, item.Name, item.AreaID = camera.Code, camera.Name, camera.AreaID
		}
		cameraFacets = append(cameraFacets, item)
	}
	sort.Slice(cameraFacets, func(i, j int) bool { return cameraFacets[i].ID < cameraFacets[j].ID })
	return map[string]any{
		"types": types, "severities": severities, "statuses": statuses,
		"cameras": cameraFacets, "areas": areas, "attributes": attrValues,
	}
}

// ---- search by image (snapshot descriptors) --------------------------------

// handleSimilarEvents is POST /api/search/similar-events with either
// {image_base64} or {event_id} (uses that event's snapshot).
func (s *Server) handleSimilarEvents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	var body struct {
		ImageBase64 string  `json:"image_base64"`
		EventID     string  `json:"event_id"`
		CameraID    string  `json:"camera_id"`
		Limit       int     `json:"limit"`
		MinScore    float64 `json:"min_score"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if body.Limit <= 0 {
		body.Limit = 10
	}
	if body.Limit > 50 {
		writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 50")
		return
	}
	if body.MinScore < 0 || body.MinScore > 1 {
		writeError(w, http.StatusBadRequest, "bad_request", "min_score must be within [0,1]")
		return
	}
	visible, restricted := s.visibleCameras(r.Context(), userOf(r))
	if restricted && body.CameraID != "" && !containsString(visible, body.CameraID) {
		writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
		return
	}

	var queryDesc vision.Descriptor
	excludeID := ""
	var queryInfo map[string]any
	if eventID := strings.TrimSpace(body.EventID); eventID != "" {
		event, err := s.store.GetEvent(r.Context(), eventID)
		if err != nil {
			s.writeEventError(w, err)
			return
		}
		if restricted && !containsString(visible, event.CameraID) {
			writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
			return
		}
		snap, found, err := s.store.GetEventSnapshot(r.Context(), eventID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
			return
		}
		if !found {
			writeError(w, http.StatusBadRequest, "no_snapshot", "event has no snapshot; upload one first")
			return
		}
		hash, hashErr := vision.ParseDHashHex(snap.DHash)
		if hashErr != nil {
			writeError(w, http.StatusInternalServerError, "internal_error", "snapshot descriptor is corrupt")
			return
		}
		queryDesc = vision.Descriptor{DHash: hash}
		copy(queryDesc.Histogram[:], snap.Histogram)
		excludeID = eventID
		queryInfo = map[string]any{"event_id": eventID, "dhash": snap.DHash}
	} else if body.ImageBase64 != "" {
		data, decodeErr := vision.DecodeBase64(body.ImageBase64)
		if decodeErr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", decodeErr.Error())
			return
		}
		desc, _, _, _, computeErr := vision.ComputeBytes(data)
		if computeErr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", computeErr.Error())
			return
		}
		queryDesc = desc
		queryInfo = map[string]any{"image": true, "dhash": vision.DHashHex(desc.DHash)}
	} else {
		writeError(w, http.StatusBadRequest, "bad_request", "image_base64 or event_id is required")
		return
	}

	snapshots, err := s.store.ListEventSnapshots(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	type scored struct {
		eventID string
		score   float64
		hashSim float64
		histSim float64
	}
	candidates := make([]scored, 0, len(snapshots))
	for _, snap := range snapshots {
		if snap.EventID == excludeID {
			continue
		}
		if body.CameraID != "" && snap.CameraID != body.CameraID {
			continue
		}
		if restricted && !containsString(visible, snap.CameraID) {
			continue
		}
		hash, hashErr := vision.ParseDHashHex(snap.DHash)
		if hashErr != nil {
			continue
		}
		candidate := vision.Descriptor{DHash: hash}
		copy(candidate.Histogram[:], snap.Histogram)
		score, hashSim, histSim := vision.Similarity(queryDesc, candidate)
		if score < body.MinScore {
			continue
		}
		candidates = append(candidates, scored{eventID: snap.EventID, score: score, hashSim: hashSim, histSim: histSim})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].score == candidates[j].score {
			return candidates[i].eventID > candidates[j].eventID
		}
		return candidates[i].score > candidates[j].score
	})
	total := len(candidates)
	if len(candidates) > body.Limit {
		candidates = candidates[:body.Limit]
	}
	items := make([]map[string]any, 0, len(candidates))
	for _, candidate := range candidates {
		event, getErr := s.store.GetEvent(r.Context(), candidate.eventID)
		if getErr != nil {
			continue
		}
		event.HasSnapshot = true
		items = append(items, map[string]any{
			"event":            event,
			"score":            math.Round(candidate.score*10000) / 10000,
			"hash_similarity":  math.Round(candidate.hashSim*10000) / 10000,
			"color_similarity": math.Round(candidate.histSim*10000) / 10000,
			"snapshot_url":     "/api/events/" + event.ID + "/snapshot",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"query": queryInfo, "items": items, "total": total, "limit": body.Limit, "min_score": body.MinScore,
		"weights": map[string]float64{"hash": vision.HashWeight, "color": vision.HistWeight},
	})
}

// ---- event snapshots -------------------------------------------------------

// handleUploadSnapshot is POST /api/events/{id}/snapshot with {image_base64}.
func (s *Server) handleUploadSnapshot(w http.ResponseWriter, r *http.Request) {
	event, ok := s.allowEventCamera(w, r, auth.PermEventAction, r.PathValue("id"))
	if !ok {
		return
	}
	var body struct {
		ImageBase64 string `json:"image_base64"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	data, err := vision.DecodeBase64(body.ImageBase64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	desc, contentType, width, height, computeErr := vision.ComputeBytes(data)
	if computeErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", computeErr.Error())
		return
	}
	now := time.Now().UTC()
	snapshot := model.EventSnapshot{
		EventID: event.ID, CameraID: event.CameraID, ContentType: contentType,
		Width: width, Height: height, SizeBytes: len(data),
		DHash: vision.DHashHex(desc.DHash), Histogram: desc.Histogram[:], Image: data,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.UpsertEventSnapshot(r.Context(), snapshot); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "event.snapshot.upload", event.ID, map[string]any{
		"content_type": contentType, "width": width, "height": height, "size_bytes": len(data), "dhash": snapshot.DHash,
	})
	meta := snapshot
	meta.Image = nil
	writeJSON(w, http.StatusOK, map[string]any{
		"snapshot": meta, "url": "/api/events/" + event.ID + "/snapshot", "has_snapshot": true,
	})
}

// handleGetSnapshot is GET /api/events/{id}/snapshot — serves the stored image.
func (s *Server) handleGetSnapshot(w http.ResponseWriter, r *http.Request) {
	event, ok := s.allowEventCamera(w, r, auth.PermRead, r.PathValue("id"))
	if !ok {
		return
	}
	snapshot, found, err := s.store.GetEventSnapshot(r.Context(), event.ID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "event has no snapshot")
		return
	}
	contentType := snapshot.ContentType
	if contentType == "" {
		contentType = "image/jpeg"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(snapshot.Image)))
	w.Header().Set("Cache-Control", "private, max-age=30")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(snapshot.Image)
}

// ---- track summaries + companion analysis ----------------------------------

// handleTrackSummary is GET /api/tracks/summary?camera_id=&from=&to=&class=&track_id=&limit=
// It aggregates raw track points into per-track summaries.
func (s *Server) handleTrackSummary(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	query := r.URL.Query()
	filter := model.TrackFilter{
		CameraID: strings.TrimSpace(query.Get("camera_id")),
		Class:    strings.TrimSpace(query.Get("class")),
		TrackID:  strings.TrimSpace(query.Get("track_id")),
		Limit:    5000,
	}
	from, err := parseSearchTime(query.Get("from"), false)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "from must be RFC3339 or YYYY-MM-DD")
		return
	}
	to, err := parseSearchTime(query.Get("to"), true)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "to must be RFC3339 or YYYY-MM-DD")
		return
	}
	if from != nil && to != nil && from.After(*to) {
		writeError(w, http.StatusBadRequest, "bad_request", "from must not be after to")
		return
	}
	filter.From, filter.To = from, to
	if filter.Class != "" && !validSearchEventType(filter.Class) {
		writeError(w, http.StatusBadRequest, "bad_request", "unknown class")
		return
	}
	limit := 100
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		parsed, parseErr := parseIntBound(raw, 1, 500)
		if parseErr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 500")
			return
		}
		limit = parsed
	}
	if ids, restricted := s.visibleCameras(r.Context(), userOf(r)); restricted {
		if filter.CameraID != "" && !containsString(ids, filter.CameraID) {
			writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
			return
		}
		if len(ids) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"items": []model.TrackSummary{}, "total": 0})
			return
		}
		filter.CameraIDs = ids
	}
	points, err := s.store.ListTrackPoints(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	summaries := summarizeTracks(points)
	total := len(summaries)
	if total > limit {
		summaries = summaries[:limit]
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": summaries, "total": total})
}

// summarizeTracks groups track points by camera+track id and computes simple
// trajectory statistics (duration, point count, start/end, path distance).
func summarizeTracks(points []model.TrackPoint) []model.TrackSummary {
	type bucket struct {
		points []model.TrackPoint
	}
	groups := map[string]*bucket{}
	for _, point := range points {
		if point.TrackID == "" {
			continue
		}
		key := point.CameraID + "|" + point.TrackID
		if groups[key] == nil {
			groups[key] = &bucket{}
		}
		groups[key].points = append(groups[key].points, point)
	}
	out := make([]model.TrackSummary, 0, len(groups))
	for _, group := range groups {
		pts := group.points
		sort.Slice(pts, func(i, j int) bool { return pts[i].TS.Before(pts[j].TS) })
		first, last := pts[0], pts[len(pts)-1]
		summary := model.TrackSummary{
			TrackID: first.TrackID, Class: first.Class, CameraID: first.CameraID,
			FirstSeen: first.TS, LastSeen: last.TS,
			DurationSeconds: math.Round(last.TS.Sub(first.TS).Seconds()*100) / 100,
			Points:          len(pts),
			StartX:          first.X, StartY: first.Y, StartZ: first.Z,
			EndX: last.X, EndY: last.Y, EndZ: last.Z,
		}
		distance := 0.0
		for i := 1; i < len(pts); i++ {
			distance += distance3(pts[i-1], pts[i])
		}
		summary.DistanceM = math.Round(distance*100) / 100
		out = append(out, summary)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].LastSeen.Equal(out[j].LastSeen) {
			return out[i].TrackID < out[j].TrackID
		}
		return out[i].LastSeen.After(out[j].LastSeen)
	})
	return out
}

func distance3(a, b model.TrackPoint) float64 {
	dx, dy, dz := a.X-b.X, a.Y-b.Y, a.Z-b.Z
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

// handleEventCompanions is GET /api/events/{id}/companions?window_seconds=30:
// finds other tracks co-occurring with the event's track in the same camera
// within a time window around the event (P60 companion analysis basics).
func (s *Server) handleEventCompanions(w http.ResponseWriter, r *http.Request) {
	event, ok := s.allowEventCamera(w, r, auth.PermRead, r.PathValue("id"))
	if !ok {
		return
	}
	windowSeconds := 30
	if raw := strings.TrimSpace(r.URL.Query().Get("window_seconds")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 300)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "window_seconds must be between 1 and 300")
			return
		}
		windowSeconds = parsed
	}
	from := event.OccurredAt.Add(-time.Duration(windowSeconds) * time.Second)
	to := event.OccurredAt.Add(time.Duration(windowSeconds) * time.Second)
	points, err := s.store.ListTrackPoints(r.Context(), model.TrackFilter{
		CameraID: event.CameraID, From: &from, To: &to, Limit: 5000,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	targetTrack := ""
	if value, ok := event.Attributes["track_id"].(string); ok && strings.TrimSpace(value) != "" {
		targetTrack = strings.TrimSpace(value)
	}
	if targetTrack == "" {
		if value, ok := event.Payload["track_id"].(string); ok && strings.TrimSpace(value) != "" {
			targetTrack = strings.TrimSpace(value)
		}
	}
	if targetTrack == "" {
		// Fallback: nearest track point within ±3s of the event.
		best := time.Duration(math.MaxInt64)
		for _, point := range points {
			delta := point.TS.Sub(event.OccurredAt)
			if delta < 0 {
				delta = -delta
			}
			if delta <= 3*time.Second && delta < best {
				best = delta
				targetTrack = point.TrackID
			}
		}
	}
	if targetTrack == "" {
		writeJSON(w, http.StatusOK, map[string]any{
			"event_id": event.ID, "camera_id": event.CameraID, "track_id": "",
			"window_seconds": windowSeconds, "from": from, "to": to,
			"subject": nil, "companions": []model.Companion{},
			"message": "事件未关联轨迹（检测未带 track_id，且事件附近 3 秒内没有轨迹点）",
		})
		return
	}
	subjectPoints := make([]model.TrackPoint, 0, 16)
	byTrack := map[string][]model.TrackPoint{}
	classByTrack := map[string]string{}
	for _, point := range points {
		if point.TrackID == targetTrack {
			subjectPoints = append(subjectPoints, point)
			continue
		}
		if point.TrackID == "" {
			continue
		}
		byTrack[point.TrackID] = append(byTrack[point.TrackID], point)
		classByTrack[point.TrackID] = point.Class
	}
	companions := make([]model.Companion, 0, len(byTrack))
	for trackID, otherPoints := range byTrack {
		sort.Slice(otherPoints, func(i, j int) bool { return otherPoints[i].TS.Before(otherPoints[j].TS) })
		first, last := otherPoints[0].TS, otherPoints[len(otherPoints)-1].TS
		overlap := last.Sub(first).Seconds()
		if overlap < 0 {
			overlap = 0
		}
		minDistance := math.MaxFloat64
		meanDistance := 0.0
		for _, other := range otherPoints {
			nearest := math.MaxFloat64
			for _, subject := range subjectPoints {
				if d := distance3(other, subject); d < nearest {
					nearest = d
				}
			}
			if nearest < minDistance {
				minDistance = nearest
			}
			meanDistance += nearest
		}
		if len(subjectPoints) == 0 || minDistance == math.MaxFloat64 {
			minDistance = 0
		}
		if len(otherPoints) > 0 {
			meanDistance /= float64(len(otherPoints))
		}
		class := otherPoints[0].Class
		if class == "" {
			class = classByTrack[trackID]
		}
		companions = append(companions, model.Companion{
			TrackID: trackID, Class: class, Points: len(otherPoints),
			FirstSeen: first, LastSeen: last,
			OverlapSeconds: math.Round(overlap*100) / 100,
			MinDistanceM:   math.Round(minDistance*100) / 100,
			MeanDistanceM:  math.Round(meanDistance*100) / 100,
		})
	}
	sort.Slice(companions, func(i, j int) bool {
		if companions[i].OverlapSeconds == companions[j].OverlapSeconds {
			return companions[i].MinDistanceM < companions[j].MinDistanceM
		}
		return companions[i].OverlapSeconds > companions[j].OverlapSeconds
	})
	subject := map[string]any{"track_id": targetTrack, "class": "", "points": len(subjectPoints)}
	if len(subjectPoints) > 0 {
		sorted := append([]model.TrackPoint(nil), subjectPoints...)
		sort.Slice(sorted, func(i, j int) bool { return sorted[i].TS.Before(sorted[j].TS) })
		subject["class"] = sorted[0].Class
		subject["first_seen"] = sorted[0].TS
		subject["last_seen"] = sorted[len(sorted)-1].TS
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"event_id": event.ID, "camera_id": event.CameraID, "track_id": targetTrack,
		"window_seconds": windowSeconds, "from": from, "to": to,
		"subject": subject, "companions": companions,
	})
}
