package api

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

var integrationKinds = []map[string]string{
	{"value": "fire", "label": "消防"},
	{"value": "access", "label": "门禁"},
	{"value": "broadcast", "label": "广播"},
	{"value": "eam", "label": "EAM（资产/工单）"},
	{"value": "mes", "label": "MES（生产）"},
	{"value": "generic", "label": "通用 Webhook"},
}

func validIntegrationKind(value string) bool {
	for _, item := range integrationKinds {
		if item["value"] == value {
			return true
		}
	}
	return false
}

func integrationAdapterMatches(adapter model.IntegrationAdapter, event model.Event) bool {
	if !adapter.Enabled {
		return false
	}
	if len(adapter.EventTypes) > 0 && !containsString(adapter.EventTypes, event.Type) {
		return false
	}
	if len(adapter.Severities) > 0 && !containsString(adapter.Severities, event.Severity) {
		return false
	}
	return true
}

func validSignatureHeader(value string) bool {
	if value == "" || len(value) > 60 {
		return false
	}
	for _, ch := range value {
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '-' || ch == '_' {
			continue
		}
		return false
	}
	return true
}

func newIntegrationSecret() string { return "dtp_is_" + randomToken(24) }

func signIntegrationPayload(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// handleListIntegrationAdapters is GET /api/integrations/adapters.
func (s *Server) handleListIntegrationAdapters(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	items, err := s.store.ListIntegrationAdapters(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if items == nil {
		items = []model.IntegrationAdapter{}
	}
	events := []string{"person", "vehicle", "intrusion", "smoke", "no_helmet", "other"}
	severities := []string{"info", "warn", "critical"}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "kinds": integrationKinds, "event_types": events, "severities": severities,
		"signature": map[string]any{
			"algorithm": "HMAC-SHA256", "header": "X-DTP-Signature",
			"headers": []string{"X-DTP-Delivery-ID", "X-DTP-Adapter", "X-DTP-Event-ID", "X-DTP-Timestamp", "X-DTP-Signature"},
			"payload": "timestamp + \".\" + raw_request_body → hex digest, prefixed with sha256=",
		},
	})
}

// handleCreateIntegrationAdapter is POST /api/integrations/adapters (admin).
// The secret is returned in the response (and on rotate); list only shows a hint.
func (s *Server) handleCreateIntegrationAdapter(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	var body struct {
		Name            string   `json:"name"`
		Kind            string   `json:"kind"`
		Description     string   `json:"description"`
		WebhookURL      string   `json:"webhook_url"`
		Secret          string   `json:"secret"`
		Enabled         *bool    `json:"enabled"`
		EventTypes      []string `json:"event_types"`
		Severities      []string `json:"severities"`
		TimeoutSeconds  int      `json:"timeout_seconds"`
		MaxAttempts     int      `json:"max_attempts"`
		BackoffSeconds  int      `json:"backoff_seconds"`
		SignatureHeader string   `json:"signature_header"`
	}
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len([]rune(name)) > 80 {
		writeError(w, http.StatusBadRequest, "bad_request", "name must be 1–80 characters")
		return
	}
	kind := strings.TrimSpace(body.Kind)
	if kind == "" {
		kind = "generic"
	}
	if !validIntegrationKind(kind) {
		writeError(w, http.StatusBadRequest, "bad_request", "kind must be fire, access, broadcast, eam, mes or generic")
		return
	}
	url := strings.TrimSpace(body.WebhookURL)
	if url == "" || (!strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://")) || len(url) > 500 {
		writeError(w, http.StatusBadRequest, "bad_request", "webhook_url must be an http(s) URL (≤500 chars)")
		return
	}
	eventTypes, errMsg := normalizeIntegrationFilter(body.EventTypes, []string{"person", "vehicle", "intrusion", "smoke", "no_helmet", "other"}, "event type")
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", errMsg)
		return
	}
	severities, errMsg := normalizeIntegrationFilter(body.Severities, []string{"info", "warn", "critical"}, "severity")
	if errMsg != "" {
		writeError(w, http.StatusBadRequest, "bad_request", errMsg)
		return
	}
	timeout := body.TimeoutSeconds
	if timeout == 0 {
		timeout = 5
	}
	if timeout < 1 || timeout > 30 {
		writeError(w, http.StatusBadRequest, "bad_request", "timeout_seconds must be between 1 and 30")
		return
	}
	maxAttempts := body.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = 3
	}
	if maxAttempts < 1 || maxAttempts > 5 {
		writeError(w, http.StatusBadRequest, "bad_request", "max_attempts must be between 1 and 5")
		return
	}
	if body.BackoffSeconds < 0 || body.BackoffSeconds > 60 {
		writeError(w, http.StatusBadRequest, "bad_request", "backoff_seconds must be between 0 and 60")
		return
	}
	header := strings.TrimSpace(body.SignatureHeader)
	if header == "" {
		header = "X-DTP-Signature"
	}
	if !validSignatureHeader(header) {
		writeError(w, http.StatusBadRequest, "bad_request", "signature_header must be a valid HTTP header name (letters/digits/-/_)")
		return
	}
	if len([]rune(body.Description)) > 300 {
		writeError(w, http.StatusBadRequest, "bad_request", "description must be at most 300 characters")
		return
	}
	secret := strings.TrimSpace(body.Secret)
	if secret == "" {
		secret = newIntegrationSecret()
	} else if len(secret) < 8 || len(secret) > 200 {
		writeError(w, http.StatusBadRequest, "bad_request", "secret must be 8–200 characters when provided")
		return
	}
	enabled := true
	if body.Enabled != nil {
		enabled = *body.Enabled
	}
	now := time.Now().UTC()
	adapter := model.IntegrationAdapter{
		ID: newID("int"), Name: name, Kind: kind, Description: strings.TrimSpace(body.Description),
		WebhookURL: url, Secret: secret, SecretHint: secretHint(secret), Enabled: enabled,
		EventTypes: eventTypes, Severities: severities, TimeoutSeconds: timeout, MaxAttempts: maxAttempts,
		BackoffSeconds: body.BackoffSeconds, SignatureHeader: header, CreatedBy: userOf(r).Username,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.CreateIntegrationAdapter(r.Context(), adapter); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "integration.adapter.create", adapter.ID, map[string]any{
		"name": adapter.Name, "kind": adapter.Kind, "event_types": adapter.EventTypes,
		"severities": adapter.Severities, "max_attempts": adapter.MaxAttempts,
	})
	writeJSON(w, http.StatusCreated, map[string]any{"item": adapter, "secret": secret, "secret_shown_once": true})
}

func normalizeIntegrationFilter(input, allowed []string, label string) ([]string, string) {
	seen := map[string]bool{}
	out := make([]string, 0, len(input))
	for _, raw := range input {
		value := strings.TrimSpace(raw)
		if value == "" || seen[value] {
			continue
		}
		if !containsString(allowed, value) {
			return nil, "unknown " + label + " " + value
		}
		seen[value] = true
		out = append(out, value)
	}
	if out == nil {
		out = []string{}
	}
	return out, ""
}

// handleGetIntegrationAdapter is GET /api/integrations/adapters/{id}.
func (s *Server) handleGetIntegrationAdapter(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	adapter, found, err := s.store.GetIntegrationAdapter(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "integration adapter not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": adapter})
}

// handleUpdateIntegrationAdapter is PATCH /api/integrations/adapters/{id} (admin).
func (s *Server) handleUpdateIntegrationAdapter(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	adapter, found, err := s.store.GetIntegrationAdapter(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "integration adapter not found")
		return
	}
	var body struct {
		Name            *string   `json:"name"`
		Kind            *string   `json:"kind"`
		Description     *string   `json:"description"`
		WebhookURL      *string   `json:"webhook_url"`
		Enabled         *bool     `json:"enabled"`
		EventTypes      *[]string `json:"event_types"`
		Severities      *[]string `json:"severities"`
		TimeoutSeconds  *int      `json:"timeout_seconds"`
		MaxAttempts     *int      `json:"max_attempts"`
		BackoffSeconds  *int      `json:"backoff_seconds"`
		SignatureHeader *string   `json:"signature_header"`
	}
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" || len([]rune(name)) > 80 {
			writeError(w, http.StatusBadRequest, "bad_request", "name must be 1–80 characters")
			return
		}
		adapter.Name = name
	}
	if body.Kind != nil {
		kind := strings.TrimSpace(*body.Kind)
		if !validIntegrationKind(kind) {
			writeError(w, http.StatusBadRequest, "bad_request", "kind must be fire, access, broadcast, eam, mes or generic")
			return
		}
		adapter.Kind = kind
	}
	if body.Description != nil {
		if len([]rune(*body.Description)) > 300 {
			writeError(w, http.StatusBadRequest, "bad_request", "description must be at most 300 characters")
			return
		}
		adapter.Description = strings.TrimSpace(*body.Description)
	}
	if body.WebhookURL != nil {
		url := strings.TrimSpace(*body.WebhookURL)
		if url == "" || (!strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://")) || len(url) > 500 {
			writeError(w, http.StatusBadRequest, "bad_request", "webhook_url must be an http(s) URL (≤500 chars)")
			return
		}
		adapter.WebhookURL = url
	}
	if body.EventTypes != nil {
		types, errMsg := normalizeIntegrationFilter(*body.EventTypes, []string{"person", "vehicle", "intrusion", "smoke", "no_helmet", "other"}, "event type")
		if errMsg != "" {
			writeError(w, http.StatusBadRequest, "bad_request", errMsg)
			return
		}
		adapter.EventTypes = types
	}
	if body.Severities != nil {
		severities, errMsg := normalizeIntegrationFilter(*body.Severities, []string{"info", "warn", "critical"}, "severity")
		if errMsg != "" {
			writeError(w, http.StatusBadRequest, "bad_request", errMsg)
			return
		}
		adapter.Severities = severities
	}
	if body.TimeoutSeconds != nil {
		if *body.TimeoutSeconds < 1 || *body.TimeoutSeconds > 30 {
			writeError(w, http.StatusBadRequest, "bad_request", "timeout_seconds must be between 1 and 30")
			return
		}
		adapter.TimeoutSeconds = *body.TimeoutSeconds
	}
	if body.MaxAttempts != nil {
		if *body.MaxAttempts < 1 || *body.MaxAttempts > 5 {
			writeError(w, http.StatusBadRequest, "bad_request", "max_attempts must be between 1 and 5")
			return
		}
		adapter.MaxAttempts = *body.MaxAttempts
	}
	if body.BackoffSeconds != nil {
		if *body.BackoffSeconds < 0 || *body.BackoffSeconds > 60 {
			writeError(w, http.StatusBadRequest, "bad_request", "backoff_seconds must be between 0 and 60")
			return
		}
		adapter.BackoffSeconds = *body.BackoffSeconds
	}
	if body.SignatureHeader != nil {
		header := strings.TrimSpace(*body.SignatureHeader)
		if header == "" {
			header = "X-DTP-Signature"
		}
		if !validSignatureHeader(header) {
			writeError(w, http.StatusBadRequest, "bad_request", "signature_header must be a valid HTTP header name")
			return
		}
		adapter.SignatureHeader = header
	}
	if body.Enabled != nil {
		adapter.Enabled = *body.Enabled
	}
	adapter.UpdatedAt = time.Now().UTC()
	updated, err := s.store.UpdateIntegrationAdapter(r.Context(), adapter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "not_found", "integration adapter not found")
		return
	}
	s.audit(r, "integration.adapter.update", adapter.ID, map[string]any{
		"name": adapter.Name, "kind": adapter.Kind, "enabled": adapter.Enabled,
		"event_types": adapter.EventTypes, "severities": adapter.Severities,
	})
	writeJSON(w, http.StatusOK, map[string]any{"item": adapter})
}

// handleDeleteIntegrationAdapter is DELETE /api/integrations/adapters/{id} (admin).
func (s *Server) handleDeleteIntegrationAdapter(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	id := r.PathValue("id")
	deleted, err := s.store.DeleteIntegrationAdapter(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !deleted {
		writeError(w, http.StatusNotFound, "not_found", "integration adapter not found")
		return
	}
	s.audit(r, "integration.adapter.delete", id, map[string]any{})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// handleRotateIntegrationSecret is POST /api/integrations/adapters/{id}/rotate-secret.
func (s *Server) handleRotateIntegrationSecret(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	adapter, found, err := s.store.GetIntegrationAdapter(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "integration adapter not found")
		return
	}
	secret := newIntegrationSecret()
	adapter.Secret = secret
	adapter.SecretHint = secretHint(secret)
	adapter.UpdatedAt = time.Now().UTC()
	updated, err := s.store.UpdateIntegrationAdapter(r.Context(), adapter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "not_found", "integration adapter not found")
		return
	}
	s.audit(r, "integration.adapter.rotate_secret", adapter.ID, map[string]any{})
	writeJSON(w, http.StatusOK, map[string]any{"item": adapter, "secret": secret, "secret_shown_once": true})
}

// handleTestIntegrationAdapter is POST /api/integrations/adapters/{id}/test
// (admin): delivers a chosen (or the latest) event synchronously and returns
// the delivery record. Filters are ignored for manual tests.
func (s *Server) handleTestIntegrationAdapter(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	adapter, found, err := s.store.GetIntegrationAdapter(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "integration adapter not found")
		return
	}
	var body struct {
		EventID string `json:"event_id"`
	}
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	var event model.Event
	if eventID := strings.TrimSpace(body.EventID); eventID != "" {
		loaded, getErr := s.store.GetEvent(r.Context(), eventID)
		if getErr != nil {
			s.writeEventError(w, getErr)
			return
		}
		event = loaded
	} else {
		latest, _, searchErr := s.store.SearchEvents(r.Context(), store.EventSearchFilter{Limit: 1, Sort: "occurred_desc"})
		if searchErr != nil {
			writeError(w, http.StatusInternalServerError, "internal_error", searchErr.Error())
			return
		}
		if len(latest) == 0 {
			writeError(w, http.StatusBadRequest, "no_events", "there are no events to test with; ingest one first or pass event_id")
			return
		}
		event = latest[0]
	}
	delivery := s.deliverIntegration(r.Context(), adapter, event, "manual")
	s.audit(r, "integration.test", adapter.ID, map[string]any{
		"event_id": event.ID, "delivery_id": delivery.ID, "status": delivery.Status,
		"attempts": delivery.Attempts, "http_status": delivery.HTTPStatus,
	})
	writeJSON(w, http.StatusOK, map[string]any{"delivery": delivery, "adapter": adapter})
}

// handleListIntegrationDeliveries is GET /api/integrations/deliveries.
func (s *Server) handleListIntegrationDeliveries(w http.ResponseWriter, r *http.Request) {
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
	items, err := s.store.ListIntegrationDeliveries(r.Context(), store.IntegrationDeliveryFilter{
		AdapterID: strings.TrimSpace(r.URL.Query().Get("adapter_id")),
		EventID:   strings.TrimSpace(r.URL.Query().Get("event_id")),
		Limit:     limit,
	})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if items == nil {
		items = []model.IntegrationDelivery{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// deliverIntegration performs the signed webhook delivery with retries, stores
// the delivery record, updates adapter last-delivery state and writes an audit
// entry. It never returns an error: failures are captured in the record.
func (s *Server) deliverIntegration(ctx context.Context, adapter model.IntegrationAdapter, event model.Event, triggeredBy string) model.IntegrationDelivery {
	now := time.Now().UTC()
	deliveryID := newID("dlv")
	payload := map[string]any{
		"delivery_id": deliveryID, "kind": "event",
		"adapter": map[string]any{"id": adapter.ID, "name": adapter.Name, "kind": adapter.Kind},
		"event":   event, "sent_at": now, "source": "digital-twin-platform",
	}
	body, err := json.Marshal(payload)
	if err != nil {
		body = []byte("{}")
	}
	sum := sha256.Sum256(body)
	requestHash := hex.EncodeToString(sum[:])
	timestamp := strconv.FormatInt(now.Unix(), 10)
	signature := signIntegrationPayload(adapter.Secret, timestamp, body)
	signatureHeader := adapter.SignatureHeader
	if signatureHeader == "" {
		signatureHeader = "X-DTP-Signature"
	}
	maxAttempts := adapter.MaxAttempts
	if maxAttempts < 1 {
		maxAttempts = 1
	}
	if maxAttempts > 5 {
		maxAttempts = 5
	}
	timeout := time.Duration(adapter.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	if timeout > 30*time.Second {
		timeout = 30 * time.Second
	}
	started := time.Now()
	attempts, lastStatus, lastError, snippet := 0, 0, "", ""
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		attempts = attempt
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		req, buildErr := http.NewRequestWithContext(attemptCtx, http.MethodPost, adapter.WebhookURL, bytes.NewReader(body))
		if buildErr != nil {
			lastError = buildErr.Error()
			cancel()
			break
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-DTP-Delivery-ID", deliveryID)
		req.Header.Set("X-DTP-Adapter", adapter.ID)
		req.Header.Set("X-DTP-Event-ID", event.ID)
		req.Header.Set("X-DTP-Timestamp", timestamp)
		req.Header.Set(signatureHeader, signature)
		resp, doErr := http.DefaultClient.Do(req)
		if doErr != nil {
			if attemptCtx.Err() != nil {
				lastError = "request timed out or cancelled: " + doErr.Error()
			} else {
				lastError = doErr.Error()
			}
			lastStatus = 0
			cancel()
		} else {
			respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			cancel()
			lastStatus = resp.StatusCode
			snippet = truncate(strings.TrimSpace(string(respBody)), 300)
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				lastError = ""
				break
			}
			lastError = fmt.Sprintf("webhook returned HTTP %d: %s", resp.StatusCode, snippet)
		}
		if attempt < maxAttempts && adapter.BackoffSeconds > 0 {
			select {
			case <-ctx.Done():
			case <-time.After(time.Duration(adapter.BackoffSeconds) * time.Duration(attempt) * time.Second):
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	status := "failed"
	if lastError == "" && lastStatus >= 200 && lastStatus < 300 {
		status = "success"
	}
	delivery := model.IntegrationDelivery{
		ID: deliveryID, AdapterID: adapter.ID, AdapterName: adapter.Name, Kind: adapter.Kind,
		EventID: event.ID, EventType: event.Type, Severity: event.Severity,
		CameraID: event.CameraID, CameraCode: event.CameraCode, Status: status, Attempts: attempts,
		HTTPStatus: lastStatus, DurationMS: time.Since(started).Milliseconds(),
		Error: truncate(lastError, 400), RequestSHA256: requestHash, ResponseSnippet: snippet,
		TriggeredBy: triggeredBy, CreatedAt: time.Now().UTC(),
	}
	if storeErr := s.store.CreateIntegrationDelivery(ctx, delivery); storeErr != nil {
		log.Printf("api: persist integration delivery: %v", storeErr)
	}
	adapter.LastDeliveryAt = &delivery.CreatedAt
	adapter.LastStatus = status
	adapter.LastError = delivery.Error
	adapter.UpdatedAt = delivery.CreatedAt
	_, _ = s.store.UpdateIntegrationAdapter(ctx, adapter)
	s.auditSystem(ctx, "integration.deliver", delivery.ID, map[string]any{
		"adapter_id": adapter.ID, "event_id": event.ID, "status": status, "attempts": attempts,
		"http_status": lastStatus, "triggered_by": triggeredBy,
	})
	return delivery
}

// triggerIntegrations asynchronously delivers freshly ingested events to all
// matching enabled adapters (detached from the ingest request).
func (s *Server) triggerIntegrations(ctx context.Context, tenantID string, events []model.Event) {
	if len(events) == 0 {
		return
	}
	runCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 90*time.Second)
	go func() {
		defer cancel()
		tctx := store.WithTenant(runCtx, tenantID)
		adapters, err := s.store.ListIntegrationAdapters(tctx)
		if err != nil || len(adapters) == 0 {
			return
		}
		for _, event := range events {
			for _, adapter := range adapters {
				if !integrationAdapterMatches(adapter, event) {
					continue
				}
				s.deliverIntegration(tctx, adapter, event, "auto")
			}
		}
	}()
}
