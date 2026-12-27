package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/playbook"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/store"
)

// ---- CRUD ------------------------------------------------------------------

func (s *Server) handleListPlaybooks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	items, err := s.store.ListPlaybooks(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) handleGetPlaybook(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	pb, found, err := s.store.GetPlaybook(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "playbook not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": pb})
}

// decodePlaybookInput decodes a playbook body; the enabled flag defaults to
// true on create and keeps the existing value when omitted on update.
func decodePlaybookInput(body []byte, existing *model.Playbook) (model.Playbook, error) {
	var pb model.Playbook
	if err := json.Unmarshal(body, &pb); err != nil {
		return model.Playbook{}, err
	}
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(body, &raw)
	if _, present := raw["enabled"]; !present {
		if existing != nil {
			pb.Enabled = existing.Enabled
		} else {
			pb.Enabled = true
		}
	}
	if _, present := raw["description"]; !present && existing != nil {
		pb.Description = existing.Description
	}
	return pb, nil
}

func (s *Server) handleCreatePlaybook(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if readErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	pb, err := decodePlaybookInput(body, nil)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if err := playbook.Validate(&pb); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	now := time.Now().UTC()
	pb.ID = newID("pb")
	pb.CreatedAt = now
	pb.UpdatedAt = now
	if err := s.store.CreatePlaybook(r.Context(), pb); err != nil {
		if errors.Is(err, model.ErrConflict) {
			writeError(w, http.StatusConflict, "conflict", "playbook already exists")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "playbook.create", pb.ID, map[string]any{"name": pb.Name, "nodes": len(pb.Nodes), "enabled": pb.Enabled})
	writeJSON(w, http.StatusCreated, map[string]any{"item": pb})
}

func (s *Server) handleUpdatePlaybook(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	id := r.PathValue("id")
	existing, found, err := s.store.GetPlaybook(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "playbook not found")
		return
	}
	body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if readErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	pb, decodeErr := decodePlaybookInput(body, &existing)
	if decodeErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if validateErr := playbook.Validate(&pb); validateErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", validateErr.Error())
		return
	}
	pb.ID = id
	pb.CreatedAt = existing.CreatedAt
	pb.UpdatedAt = time.Now().UTC()
	updated, err := s.store.UpdatePlaybook(r.Context(), pb)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "not_found", "playbook not found")
		return
	}
	s.audit(r, "playbook.update", pb.ID, map[string]any{"name": pb.Name, "nodes": len(pb.Nodes), "enabled": pb.Enabled})
	writeJSON(w, http.StatusOK, map[string]any{"item": pb})
}

func (s *Server) handleDeletePlaybook(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	id := r.PathValue("id")
	deleted, err := s.store.DeletePlaybook(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "not_found", "playbook not found")
		return
	}
	s.audit(r, "playbook.delete", id, map[string]any{})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// ---- runs ------------------------------------------------------------------

func (s *Server) handleRunPlaybook(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	id := r.PathValue("id")
	var body struct {
		EventID string `json:"event_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if strings.TrimSpace(body.EventID) == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "event_id is required")
		return
	}
	pb, found, err := s.store.GetPlaybook(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "playbook not found")
		return
	}
	event, err := s.store.GetEvent(r.Context(), strings.TrimSpace(body.EventID))
	if err != nil {
		s.writeEventError(w, err)
		return
	}
	run := s.executePlaybook(r.Context(), pb, event)
	if err := s.store.CreatePlaybookRun(r.Context(), run); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "playbook.run", run.ID, map[string]any{
		"playbook_id": pb.ID, "event_id": event.ID, "status": run.Status, "nodes": len(run.Nodes),
	})
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "item": run})
}

func (s *Server) handleListPlaybookRuns(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 200)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 200")
			return
		}
		limit = parsed
	}
	runs, err := s.store.ListPlaybookRuns(r.Context(), store.PlaybookRunFilter{
		EventID:    strings.TrimSpace(r.URL.Query().Get("event_id")),
		PlaybookID: strings.TrimSpace(r.URL.Query().Get("playbook_id")),
		Limit:      limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": runs, "total": len(runs)})
}

func (s *Server) handleGetPlaybookRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	run, found, err := s.store.GetPlaybookRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "playbook run not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": run})
}

// ---- execution -------------------------------------------------------------

// executePlaybook runs the DAG for one event and returns the (unsaved) run.
// Node actions run with the request/background context and per-node timeout.
func (s *Server) executePlaybook(ctx context.Context, pb model.Playbook, event model.Event) model.PlaybookRun {
	started := time.Now().UTC()
	nodeRuns := playbook.Execute(ctx, pb, func(nodeCtx context.Context, node model.PlaybookNode) (string, error) {
		return s.executePlaybookNode(nodeCtx, pb, node, event)
	})
	finished := time.Now().UTC()
	return model.PlaybookRun{
		ID: newID("pbrun"), PlaybookID: pb.ID, PlaybookName: pb.Name,
		EventID: event.ID, EventType: event.Type, Severity: event.Severity,
		CameraID: event.CameraID, CameraCode: event.CameraCode,
		Status: playbook.RunStatus(nodeRuns), Nodes: nodeRuns,
		StartedAt: started, FinishedAt: finished, CreatedAt: finished,
	}
}

// triggerPlaybooks asynchronously evaluates enabled playbooks for freshly
// ingested events. It runs detached from the request lifetime (a slow webhook
// must never block ingest) while keeping the request's tenant values.
func (s *Server) triggerPlaybooks(ctx context.Context, tenantID string, events []model.Event) {
	if len(events) == 0 {
		return
	}
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
	go func() {
		defer cancel()
		tctx := store.WithTenant(runCtx, tenantID)
		for _, event := range events {
			s.runMatchingPlaybooks(tctx, event)
		}
	}()
}

// runMatchingPlaybooks executes every enabled playbook whose trigger matches.
func (s *Server) runMatchingPlaybooks(ctx context.Context, event model.Event) {
	playbooks, err := s.store.ListPlaybooks(ctx)
	if err != nil {
		return
	}
	camera, cameraErr := s.store.GetCamera(ctx, event.CameraID)
	areaID := ""
	if cameraErr == nil {
		areaID = camera.AreaID
	}
	for _, pb := range playbooks {
		if !playbookMatches(pb, event, areaID) {
			continue
		}
		run := s.executePlaybook(ctx, pb, event)
		if err := s.store.CreatePlaybookRun(ctx, run); err != nil {
			continue
		}
		s.auditSystem(ctx, "playbook.run", run.ID, map[string]any{
			"playbook_id": pb.ID, "event_id": event.ID, "status": run.Status,
			"nodes": len(run.Nodes), "auto": true,
		})
	}
}

// playbookMatches reports whether a trigger selects this event.
func playbookMatches(pb model.Playbook, event model.Event, areaID string) bool {
	if !pb.Enabled {
		return false
	}
	if len(pb.Trigger.EventTypes) > 0 && !containsString(pb.Trigger.EventTypes, event.Type) {
		return false
	}
	if len(pb.Trigger.Severities) > 0 && !containsString(pb.Trigger.Severities, event.Severity) {
		return false
	}
	if len(pb.Trigger.AreaIDs) > 0 && !containsString(pb.Trigger.AreaIDs, areaID) {
		return false
	}
	if pb.Trigger.MinConfidence > 0 && event.Confidence < pb.Trigger.MinConfidence {
		return false
	}
	return true
}

func containsString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

// auditSystem writes an audit entry for background (non-request) work.
func (s *Server) auditSystem(ctx context.Context, action, resource string, detail map[string]any) {
	_ = s.store.AddAudit(ctx, model.AuditEntry{
		ID: newID("aud"), At: time.Now().UTC(), Actor: "system", Action: action, Resource: resource, Detail: detail,
	})
}

// executePlaybookNode dispatches one action. Output is a short human-readable
// summary stored in the run record.
func (s *Server) executePlaybookNode(ctx context.Context, pb model.Playbook, node model.PlaybookNode, event model.Event) (string, error) {
	switch node.Type {
	case playbook.TypeNotify:
		return s.playbookNotify(ctx, pb, node, event)
	case playbook.TypeWebhook:
		return s.playbookWebhook(ctx, pb, node, event)
	case playbook.TypeOrder:
		return s.playbookOrder(ctx, event, node)
	case playbook.TypeReplay:
		return s.playbookReplay(ctx, event, node)
	default:
		return "", fmt.Errorf("unsupported action type %q", node.Type)
	}
}

// postPlaybookJSON POSTs a JSON body with the node's timeout context.
func postPlaybookJSON(ctx context.Context, url string, payload []byte) (string, error) {
	url = strings.TrimSpace(url)
	if url == "" {
		return "", errors.New("webhook url is empty")
	}
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return "", errors.New("webhook url must start with http:// or https://")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(string(payload)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("webhook returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	return fmt.Sprintf("HTTP %d", resp.StatusCode), nil
}

func configString(config map[string]any, key string) string {
	if config == nil {
		return ""
	}
	if value, ok := config[key].(string); ok {
		return strings.TrimSpace(value)
	}
	return ""
}

func configNumber(config map[string]any, key string, fallback float64) float64 {
	if config == nil {
		return fallback
	}
	switch value := config[key].(type) {
	case float64:
		return value
	case int:
		return float64(value)
	case int64:
		return float64(value)
	default:
		return fallback
	}
}

// playbookNotify sends a notification webhook. config.url overrides the system
// webhook; config.format can be "generic" (default) or "feishu".
func (s *Server) playbookNotify(ctx context.Context, pb model.Playbook, node model.PlaybookNode, event model.Event) (string, error) {
	url := configString(node.Config, "url")
	format := configString(node.Config, "format")
	if url == "" {
		cfg := s.loadNotificationSettings(ctx)
		url = strings.TrimSpace(cfg.WebhookURL)
		if format == "" {
			format = cfg.Format
		}
	}
	if url == "" {
		return "", errors.New("notify: no url configured and the system notification webhook is not set")
	}
	text := configString(node.Config, "text")
	if text == "" {
		text = fmt.Sprintf("[联动预案] %s · %s %s %s（置信度 %.2f）事件 %s",
			pb.Name, event.Severity, event.CameraCode, event.CameraName, event.Confidence, event.ID)
	}
	var payload []byte
	if format == "feishu" {
		payload, _ = json.Marshal(map[string]any{"msg_type": "text", "content": map[string]string{"text": text}})
	} else {
		payload, _ = json.Marshal(map[string]any{"kind": "playbook", "playbook": pb.Name, "node": node.ID, "text": text, "event": event})
	}
	status, err := postPlaybookJSON(ctx, url, payload)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("notify sent (%s)", status), nil
}

// playbookWebhook POSTs a generic payload to config.url for external systems
// (e.g. a door-access / broadcast / video-wall adapter).
func (s *Server) playbookWebhook(ctx context.Context, pb model.Playbook, node model.PlaybookNode, event model.Event) (string, error) {
	url := configString(node.Config, "url")
	if url == "" {
		return "", errors.New("webhook: config.url is required")
	}
	body := map[string]any{
		"kind": "playbook", "playbook_id": pb.ID, "playbook": pb.Name, "node": node.ID,
		"note": configString(node.Config, "note"), "event": event,
	}
	if extra, ok := node.Config["payload"]; ok {
		body["payload"] = extra
	}
	payload, _ := json.Marshal(body)
	status, err := postPlaybookJSON(ctx, url, payload)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("webhook delivered (%s)", status), nil
}

// playbookOrder creates a work order for the event unless one is already open.
func (s *Server) playbookOrder(ctx context.Context, event model.Event, node model.PlaybookNode) (string, error) {
	if existing, ok, err := s.store.FindOpenOrderForEvent(ctx, event.ID); err != nil {
		return "", err
	} else if ok {
		return "order already open: " + existing.ID, nil
	}
	priority := configString(node.Config, "priority")
	if priority == "" {
		priority = "normal"
	}
	if !validPriority(priority) {
		return "", fmt.Errorf("order: invalid priority %q", priority)
	}
	assignee := configString(node.Config, "assignee")
	if assignee == "" {
		assignee = "自动预案"
	}
	title := configString(node.Config, "title")
	if title == "" {
		title = fmt.Sprintf("联动处置 · %s %s %s", event.Type, event.CameraCode, event.CameraName)
	}
	now := time.Now().UTC()
	order := model.Order{
		ID: newID("ord"), EventID: event.ID, CameraID: event.CameraID, Title: title,
		Status: "open", Priority: priority, Assignee: assignee,
		Note: configString(node.Config, "note"), CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.CreateOrder(ctx, order); err != nil {
		return "", err
	}
	s.metrics.Orders.Add(1)
	s.hub.Broadcast(realtime.Frame{Type: "order_updated", Data: order})
	return "order created: " + order.ID, nil
}

// playbookReplay resolves the event's replay window (P55) and reports it.
func (s *Server) playbookReplay(ctx context.Context, event model.Event, node model.PlaybookNode) (string, error) {
	before := int(configNumber(node.Config, "before_seconds", 10))
	after := int(configNumber(node.Config, "after_seconds", 30))
	if before < 0 {
		before = 0
	}
	if before > 120 {
		before = 120
	}
	if after < 0 {
		after = 0
	}
	if after > 300 {
		after = 300
	}
	from := event.OccurredAt.Add(-time.Duration(before) * time.Second)
	to := event.OccurredAt.Add(time.Duration(after) * time.Second)
	segments, err := s.store.ListRecordingSegments(ctx, store.RecordingFilter{
		CameraID: event.CameraID, From: from, To: to, Limit: 200,
	})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("replay window: %d segment(s), /api/events/%s/replay?before=%d&after=%d",
		len(segments), event.ID, before, after), nil
}
