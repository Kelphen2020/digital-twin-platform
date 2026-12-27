package api

import (
	"net/http"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
	"digital-twin-platform/api/internal/vlm"
)

// P67.0: pluggable VLM review + natural-language search intent APIs.

const maxVLMImageBytes = 6 << 20

// SetVLM configures the active VLM provider (nil → deterministic mock).
func (s *Server) SetVLM(provider vlm.Provider) {
	if provider == nil {
		provider = vlm.NewMock()
	}
	s.vlm = provider
}

func (s *Server) vlmProvider() vlm.Provider {
	if s.vlm == nil {
		return vlm.NewMock()
	}
	return s.vlm
}

// handleAIStatus is GET /api/ai/status (read): exposes the active provider
// mode/model/capabilities without ever returning the API key.
func (s *Server) handleAIStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	info := s.vlmProvider().Info()
	writeJSON(w, http.StatusOK, map[string]any{
		"provider": info,
		"configured_via": map[string]string{
			"provider": "VLM_PROVIDER", "base_url": "VLM_BASE_URL", "api_key": "VLM_API_KEY",
			"model": "VLM_MODEL", "timeout_seconds": "VLM_TIMEOUT_SECONDS",
		},
		"disclaimer": "AI 复核与意图解析结果仅作辅助参考，不会自动修改事件状态；误报/确认仍需人工处置。",
	})
}

// handleAIEventReview is POST /api/ai/events/{id}/review (read): runs the VLM
// (with the event snapshot when available) and stores an EventVLMReview.
func (s *Server) handleAIEventReview(w http.ResponseWriter, r *http.Request) {
	event, ok := s.allowEventCamera(w, r, auth.PermRead, r.PathValue("id"))
	if !ok {
		return
	}
	reviewReq := vlm.ReviewRequest{
		EventID: event.ID, EventType: event.Type, Severity: event.Severity, Status: event.Status,
		Confidence: event.Confidence, CameraCode: event.CameraCode, CameraName: event.CameraName,
		OccurredAt: event.OccurredAt, Attributes: event.Attributes,
	}
	if snapshot, found, err := s.store.GetEventSnapshot(r.Context(), event.ID); err == nil && found && len(snapshot.Image) > 0 {
		if len(snapshot.Image) <= maxVLMImageBytes {
			reviewReq.Image = snapshot.Image
			reviewReq.ImageContentType = snapshot.ContentType
			reviewReq.SnapshotWidth = snapshot.Width
			reviewReq.SnapshotHeight = snapshot.Height
		}
	}
	started := time.Now()
	result, err := s.vlmProvider().Review(r.Context(), reviewReq)
	if err != nil {
		writeError(w, http.StatusBadGateway, "vlm_error", err.Error())
		return
	}
	info := s.vlmProvider().Info()
	latency := result.LatencyMS
	if latency <= 0 {
		latency = time.Since(started).Milliseconds()
	}
	review := model.EventVLMReview{
		ID: newID("vlm"), EventID: event.ID, Provider: info.Name, Model: info.Model,
		Verdict: result.Verdict, Confidence: result.Confidence, Description: result.Description,
		Reason: result.Reason, Tags: result.Tags, SuggestedAction: result.SuggestedAction,
		UsedImage: result.UsedImage, LatencyMS: latency, RawResponse: truncate(result.Raw, 2000),
		Actor: userOf(r).Username, CreatedAt: time.Now().UTC(),
	}
	if review.Tags == nil {
		review.Tags = []string{}
	}
	if err := s.store.CreateEventVLMReview(r.Context(), review); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "vlm.review", review.ID, map[string]any{
		"event_id": event.ID, "verdict": review.Verdict, "confidence": review.Confidence,
		"provider": info.Name, "model": info.Model, "used_image": review.UsedImage,
		"latency_ms": review.LatencyMS,
	})
	review.RawResponse = ""
	writeJSON(w, http.StatusOK, map[string]any{"review": review, "provider": info})
}

// handleAIEventReviews is GET /api/ai/events/{id}/reviews (read).
func (s *Server) handleAIEventReviews(w http.ResponseWriter, r *http.Request) {
	event, ok := s.allowEventCamera(w, r, auth.PermRead, r.PathValue("id"))
	if !ok {
		return
	}
	limit := 10
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 50)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 50")
			return
		}
		limit = parsed
	}
	items, err := s.store.ListEventVLMReviews(r.Context(), event.ID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if items == nil {
		items = []model.EventVLMReview{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// handleAISearchIntent is POST /api/ai/search-intent (read): parses a natural
// language query into a structured search intent (and optionally executes it).
func (s *Server) handleAISearchIntent(w http.ResponseWriter, r *http.Request) {
	user, ok := s.allow(w, r, auth.PermRead)
	if !ok {
		return
	}
	var body struct {
		Query   string `json:"query"`
		Execute *bool  `json:"execute"`
		Limit   int    `json:"limit"`
	}
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	query := strings.TrimSpace(body.Query)
	if query == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "query is required")
		return
	}
	if len([]rune(query)) > 500 {
		writeError(w, http.StatusBadRequest, "bad_request", "query must be at most 500 characters")
		return
	}
	visibleIDs, restricted := s.visibleCameras(r.Context(), user)
	allowed := make(map[string]bool, len(visibleIDs))
	for _, id := range visibleIDs {
		allowed[id] = true
	}
	cameras, err := s.store.ListCameras(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	refs := make([]vlm.CameraRef, 0, len(cameras))
	for _, camera := range cameras {
		if restricted && !allowed[camera.ID] {
			continue
		}
		refs = append(refs, vlm.CameraRef{ID: camera.ID, Code: camera.Code, Name: camera.Name, AreaID: camera.AreaID})
	}
	intent, err := s.vlmProvider().ParseSearchIntent(r.Context(), vlm.IntentRequest{Query: query, Now: time.Now().UTC(), Cameras: refs})
	if err != nil {
		writeError(w, http.StatusBadGateway, "vlm_error", err.Error())
		return
	}
	warning := ""
	if restricted && intent.CameraID != "" && !allowed[intent.CameraID] {
		intent.CameraID, intent.CameraCode = "", ""
		warning = "相机不在当前用户的可见范围内，已忽略相机筛选"
	}
	info := s.vlmProvider().Info()
	execute := true
	if body.Execute != nil {
		execute = *body.Execute
	}
	limit := 20
	if body.Limit > 0 {
		limit = body.Limit
	}
	if limit > 100 {
		limit = 100
	}
	resp := map[string]any{
		"query": query, "intent": intent, "provider": info, "executed": execute,
		"limit": limit, "warning": warning, "items": []model.Event{}, "total": 0,
	}
	total := 0
	if execute {
		filter := store.EventSearchFilter{
			Type: intent.Type, Severity: intent.Severity, Status: intent.Status,
			CameraID: intent.CameraID, Query: intent.Query, Attrs: map[string]string{}, Sort: intent.Sort, Limit: limit,
		}
		if filter.Sort == "" {
			filter.Sort = "occurred_desc"
		}
		for key, value := range intent.Attrs {
			filter.Attrs[key] = value
		}
		if intent.From != "" {
			if parsed, parseErr := time.Parse(time.RFC3339, intent.From); parseErr == nil {
				filter.From = &parsed
			}
		}
		if intent.To != "" {
			if parsed, parseErr := time.Parse(time.RFC3339, intent.To); parseErr == nil {
				filter.To = &parsed
			}
		}
		if restricted {
			if len(visibleIDs) == 0 {
				// no visible cameras → no results (do not run an unscoped search)
				resp["items"] = []model.Event{}
				resp["total"] = 0
			} else {
				filter.CameraIDs = visibleIDs
				items, searched, searchErr := s.store.SearchEvents(r.Context(), filter)
				if searchErr != nil {
					writeError(w, http.StatusInternalServerError, "internal_error", searchErr.Error())
					return
				}
				items = s.maskEventsForRequest(r, items)
				if items == nil {
					items = []model.Event{}
				}
				resp["items"] = items
				resp["total"] = searched
				total = searched
			}
		} else {
			items, searched, searchErr := s.store.SearchEvents(r.Context(), filter)
			if searchErr != nil {
				writeError(w, http.StatusInternalServerError, "internal_error", searchErr.Error())
				return
			}
			items = s.maskEventsForRequest(r, items)
			if items == nil {
				items = []model.Event{}
			}
			resp["items"] = items
			resp["total"] = searched
			total = searched
		}
	}
	s.audit(r, "vlm.search_intent", "search_intent", map[string]any{
		"query": truncate(query, 200), "type": intent.Type, "severity": intent.Severity, "status": intent.Status,
		"camera_id": intent.CameraID, "attrs": intent.Attrs, "from": intent.From, "to": intent.To,
		"executed": execute, "total": total, "provider": info.Name, "model": info.Model,
	})
	writeJSON(w, http.StatusOK, resp)
}
