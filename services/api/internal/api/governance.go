package api

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/store"
)

// thresholdAdvice is the adaptive-threshold suggestion for one camera (P58.0).
type thresholdAdvice struct {
	CameraID             string  `json:"camera_id"`
	CameraCode           string  `json:"camera_code,omitempty"`
	CameraName           string  `json:"camera_name,omitempty"`
	CurrentThreshold     float64 `json:"current_threshold"`
	RecommendedThreshold float64 `json:"recommended_threshold"`
	Changed              bool    `json:"changed"`
	Events               int     `json:"events"`
	FalsePositives       int     `json:"false_positives"`
	Confirmed            int     `json:"confirmed"`
	Reviewed             int     `json:"reviewed"`
	FalsePositiveRate    float64 `json:"false_positive_rate"`
	Reason               string  `json:"reason"`
}

// handleReviewEvent is POST /api/events/{id}/review: move an event to the
// "review" (待复核) state before closing or marking it as a false positive.
func (s *Server) handleReviewEvent(w http.ResponseWriter, r *http.Request) {
	event, ok := s.allowEventCamera(w, r, auth.PermEventAction, r.PathValue("id"))
	if !ok {
		return
	}
	switch event.Status {
	case "false_positive":
		writeError(w, http.StatusConflict, "event_false_positive", "a false-positive event cannot be moved to review")
		return
	case "closed":
		writeError(w, http.StatusConflict, "event_closed", "a closed event cannot be moved to review")
		return
	case "review":
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": event})
		return
	}
	updated, err := s.store.ReviewEvent(r.Context(), event.ID)
	if err != nil {
		s.writeEventError(w, err)
		return
	}
	s.recordAction(r, updated, "review", "", "")
	s.hub.Broadcast(realtime.Frame{Type: "event_updated", Data: updated})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": updated})
}

// handleEventFeedback is POST /api/events/{id}/feedback: record a human verdict.
// verdict=false_positive marks the event as a false positive (status
// "false_positive"); verdict=confirmed records that the alert was genuine.
func (s *Server) handleEventFeedback(w http.ResponseWriter, r *http.Request) {
	event, ok := s.allowEventCamera(w, r, auth.PermEventAction, r.PathValue("id"))
	if !ok {
		return
	}
	var body struct {
		Verdict string `json:"verdict"`
		Note    string `json:"note"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	verdict := strings.TrimSpace(body.Verdict)
	if verdict != "false_positive" && verdict != "confirmed" {
		writeError(w, http.StatusBadRequest, "bad_request", "verdict must be false_positive or confirmed")
		return
	}
	if event.Status == "false_positive" {
		writeError(w, http.StatusConflict, "event_false_positive", "event is already marked as a false positive")
		return
	}
	if verdict == "false_positive" && event.Status == "closed" {
		writeError(w, http.StatusConflict, "event_closed", "a closed event cannot be marked as a false positive")
		return
	}
	note := truncate(strings.TrimSpace(body.Note), 500)
	feedback := model.EventFeedback{
		ID: newID("fb"), EventID: event.ID, CameraID: event.CameraID, CameraCode: event.CameraCode,
		EventType: event.Type, Severity: event.Severity, Verdict: verdict,
		Actor: userOf(r).Username, Note: note, CreatedAt: time.Now().UTC(),
	}
	if err := s.store.AddEventFeedback(r.Context(), feedback); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	updated := event
	if verdict == "false_positive" {
		marked, err := s.store.MarkEventFalsePositive(r.Context(), event.ID)
		if err != nil {
			s.writeEventError(w, err)
			return
		}
		updated = marked
		s.recordAction(r, updated, "false_positive", "", note)
		s.hub.Broadcast(realtime.Frame{Type: "event_updated", Data: updated})
	} else {
		s.recordAction(r, event, "confirmed", "", note)
	}
	s.audit(r, "event.feedback", event.ID, map[string]any{
		"verdict": verdict, "camera_id": event.CameraID, "note": note,
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "event": updated, "feedback": feedback})
}

// handleFeedbackList is GET /api/events/feedback?camera_id=&verdict=&limit=.
func (s *Server) handleFeedbackList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := parseIntBound(raw, 1, 200)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 200")
			return
		}
		limit = parsed
	}
	verdict := strings.TrimSpace(r.URL.Query().Get("verdict"))
	if verdict != "" && verdict != "false_positive" && verdict != "confirmed" {
		writeError(w, http.StatusBadRequest, "bad_request", "verdict must be false_positive or confirmed")
		return
	}
	items, err := s.store.ListEventFeedback(r.Context(), store.FeedbackFilter{
		CameraID: strings.TrimSpace(r.URL.Query().Get("camera_id")),
		Verdict:  verdict, Limit: limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// handleFeedbackStats is GET /api/events/feedback/stats?days=7: false-positive
// rates per camera + event type, plus totals.
func (s *Server) handleFeedbackStats(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	days, from, to, errMsg := parseDaysWindow(r)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", errMsg)
		return
	}
	stats, err := s.store.EventVerdictStats(r.Context(), from, to)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	totals := map[string]any{"events": 0, "false_positives": 0, "confirmed": 0, "reviewed": 0, "false_positive_rate": 0.0}
	var totalEvents, totalFP, totalConfirmed int
	for i := range stats {
		stats[i].FalsePositiveRate = round4(stats[i].FalsePositiveRate)
		totalEvents += stats[i].Events
		totalFP += stats[i].FalsePositives
		totalConfirmed += stats[i].Confirmed
	}
	reviewed := totalFP + totalConfirmed
	rate := 0.0
	if reviewed > 0 {
		rate = float64(totalFP) / float64(reviewed)
	}
	totals["events"] = totalEvents
	totals["false_positives"] = totalFP
	totals["confirmed"] = totalConfirmed
	totals["reviewed"] = reviewed
	totals["false_positive_rate"] = round4(rate)
	writeJSON(w, http.StatusOK, map[string]any{
		"days": days, "from": from, "to": to, "items": stats, "totals": totals,
	})
}

// handleRulesAdvice is GET /api/rules/advice?days=7: per-camera threshold advice
// derived from the human verdicts in the window.
func (s *Server) handleRulesAdvice(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	days, from, to, errMsg := parseDaysWindow(r)
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", errMsg)
		return
	}
	advice, err := s.buildRulesAdvice(r, from, to)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"days": days, "from": from, "to": to, "items": advice})
}

// buildRulesAdvice computes adaptive threshold advice for every tenant camera.
func (s *Server) buildRulesAdvice(r *http.Request, from, to time.Time) ([]thresholdAdvice, error) {
	stats, err := s.store.EventVerdictStats(r.Context(), from, to)
	if err != nil {
		return nil, err
	}
	type agg struct{ events, fp, confirmed int }
	byCamera := make(map[string]*agg)
	for _, stat := range stats {
		item := byCamera[stat.CameraID]
		if item == nil {
			item = &agg{}
			byCamera[stat.CameraID] = item
		}
		item.events += stat.Events
		item.fp += stat.FalsePositives
		item.confirmed += stat.Confirmed
	}
	cameras, err := s.store.ListCameras(r.Context())
	if err != nil {
		return nil, err
	}
	out := make([]thresholdAdvice, 0, len(cameras))
	for _, camera := range cameras {
		counts := byCamera[camera.ID]
		advice := thresholdAdvice{CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name}
		rules, rulesErr := s.store.GetCameraRules(r.Context(), camera.ID)
		if rulesErr != nil {
			rules = model.DefaultCameraRules(camera.ID)
		}
		advice.CurrentThreshold = rules.ConfidenceThreshold
		advice.RecommendedThreshold = rules.ConfidenceThreshold
		if counts == nil {
			advice.Reason = "窗口内没有事件，维持当前阈值"
			out = append(out, advice)
			continue
		}
		advice.Events = counts.events
		advice.FalsePositives = counts.fp
		advice.Confirmed = counts.confirmed
		advice.Reviewed = counts.fp + counts.confirmed
		if advice.Reviewed > 0 {
			advice.FalsePositiveRate = round4(float64(advice.FalsePositives) / float64(advice.Reviewed))
		}
		advice.RecommendedThreshold, advice.Changed, advice.Reason = recommendThreshold(rules.ConfidenceThreshold, advice.Events, advice.Reviewed, advice.FalsePositives, advice.FalsePositiveRate)
		out = append(out, advice)
	}
	return out, nil
}

// recommendThreshold applies the P58 adaptive rule:
//   - fewer than 5 reviewed events → keep the current threshold;
//   - FP rate > 40% → +0.10; > 20% → +0.05;
//   - FP rate < 5% with ≥10 reviewed → -0.05;
//   - clamp to [0.35, 0.90].
func recommendThreshold(current float64, events, reviewed, falsePositives int, rate float64) (float64, bool, string) {
	if reviewed < 5 {
		return current, false, "有效复核样本不足（<5 条），维持当前阈值"
	}
	next := current
	switch {
	case rate > 0.40:
		next = current + 0.10
	case rate > 0.20:
		next = current + 0.05
	case rate < 0.05 && reviewed >= 10:
		next = current - 0.05
	}
	next = math.Round(math.Min(0.90, math.Max(0.35, next))*100) / 100
	changed := math.Abs(next-current) >= 0.005
	if !changed {
		return current, false, "误报率处于合理区间，维持当前阈值"
	}
	direction := "上调"
	if next < current {
		direction = "下调"
	}
	reason := "复核 " + strconv.Itoa(reviewed) + " 条（误报 " + strconv.Itoa(falsePositives) + "，占 " +
		strconv.Itoa(int(math.Round(rate*100))) + "%），建议" + direction + "阈值"
	if events > reviewed {
		reason += "（窗口内共 " + strconv.Itoa(events) + " 条事件）"
	}
	return next, true, reason
}

// handleApplyRulesAdvice is POST /api/cameras/{id}/rules/apply-advice: compute
// the recommendation and save it as the camera's confidence threshold.
func (s *Server) handleApplyRulesAdvice(w http.ResponseWriter, r *http.Request) {
	cameraID := r.PathValue("id")
	var body struct {
		Days int `json:"days"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	days := body.Days
	if days <= 0 {
		days = 7
	}
	if days > 90 {
		writeError(w, http.StatusBadRequest, "bad_request", "days must be between 1 and 90")
		return
	}
	if !s.allowCamera(w, r, auth.PermCameraRules, cameraID) {
		return
	}
	camera, err := s.store.GetCamera(r.Context(), cameraID)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	to := time.Now().UTC()
	from := to.Add(-time.Duration(days) * 24 * time.Hour)
	advice, err := s.buildRulesAdvice(r, from, to)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	var selected *thresholdAdvice
	for i := range advice {
		if advice[i].CameraID == cameraID {
			selected = &advice[i]
			break
		}
	}
	if selected == nil {
		s.writeCameraError(w, model.ErrNotFound)
		return
	}
	if !selected.Changed {
		writeJSON(w, http.StatusOK, map[string]any{"applied": false, "advice": selected, "camera": camera})
		return
	}
	rules, rulesErr := s.store.GetCameraRules(r.Context(), cameraID)
	if rulesErr != nil {
		rules = model.DefaultCameraRules(cameraID)
	}
	oldThreshold := rules.ConfidenceThreshold
	rules.CameraID = cameraID
	rules.ConfidenceThreshold = selected.RecommendedThreshold
	saved, err := s.store.SetCameraRules(r.Context(), rules)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	s.audit(r, "camera.rules.auto_tune", cameraID, map[string]any{
		"from": oldThreshold, "to": saved.ConfidenceThreshold,
		"false_positive_rate": selected.FalsePositiveRate, "reviewed": selected.Reviewed, "days": days,
	})
	writeJSON(w, http.StatusOK, map[string]any{"applied": true, "advice": selected, "rules": saved, "camera": camera})
}

// parseDaysWindow parses ?days= (1..90, default 7) and returns the UTC window.
func parseDaysWindow(r *http.Request) (int, time.Time, time.Time, string) {
	days := 7
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 90)
		if err != nil {
			return 0, time.Time{}, time.Time{}, "days must be between 1 and 90"
		}
		days = parsed
	}
	to := time.Now().UTC()
	return days, to.Add(-time.Duration(days) * 24 * time.Hour), to, ""
}

func round4(value float64) float64 { return math.Round(value*10000) / 10000 }

// parseIntBound parses an integer and enforces [min, max].
func parseIntBound(raw string, min, max int) (int, error) {
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value < min || value > max {
		return 0, errors.New("out of range")
	}
	return value, nil
}
