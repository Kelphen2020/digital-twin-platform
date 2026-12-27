package api

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// P64.0 compliance: audit retention, structured request logging, watermark &
// screen-capture traceability, attribute masking and Alertmanager webhook
// notifications (Feishu template).

const (
	settingWatermark = "watermark"
	settingMasking   = "masking"
)

// ---- server-side configuration state --------------------------------------

type auditRetentionRun struct {
	At      time.Time `json:"at"`
	Cutoff  time.Time `json:"cutoff"`
	Purged  int64     `json:"purged"`
	Tenants int       `json:"tenants"`
}

// LogPolicy is the effective structured-logging configuration (set from main).
type LogPolicy struct {
	File       string `json:"file"`
	Format     string `json:"format"`
	Level      string `json:"level"`
	MaxMB      int    `json:"max_mb"`
	MaxBackups int    `json:"max_backups"`
	Console    bool   `json:"console"`
}

type complianceState struct {
	mu                     sync.Mutex
	alertWebhookToken      string
	auditRetentionDays     int
	auditRetentionInterval time.Duration
	auditRetentionLast     *auditRetentionRun
	log                    *LogPolicy
}

func (s *Server) SetLogger(logger *slog.Logger) { s.logger = logger }

// SetAlertWebhookToken configures the shared token expected from Alertmanager
// (X-Alert-Token or Authorization: Bearer). Empty disables the check (dev only).
func (s *Server) SetAlertWebhookToken(token string) {
	s.compliance.mu.Lock()
	s.compliance.alertWebhookToken = strings.TrimSpace(token)
	s.compliance.mu.Unlock()
}

// SetAuditRetention configures the audit-log retention window (days, default
// 180) and the background check interval (default 6h).
func (s *Server) SetAuditRetention(days int, interval time.Duration) {
	if days <= 0 {
		days = 180
	}
	if days > 3650 {
		days = 3650
	}
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	s.compliance.mu.Lock()
	s.compliance.auditRetentionDays = days
	s.compliance.auditRetentionInterval = interval
	s.compliance.mu.Unlock()
}

// SetLogPolicy records the effective logging configuration for the compliance
// overview endpoint.
func (s *Server) SetLogPolicy(policy LogPolicy) {
	s.compliance.mu.Lock()
	copied := policy
	s.compliance.log = &copied
	s.compliance.mu.Unlock()
}

func (s *Server) auditRetentionDaysValue() int {
	s.compliance.mu.Lock()
	defer s.compliance.mu.Unlock()
	if s.compliance.auditRetentionDays <= 0 {
		return 180
	}
	return s.compliance.auditRetentionDays
}

func (s *Server) auditRetentionIntervalValue() time.Duration {
	s.compliance.mu.Lock()
	defer s.compliance.mu.Unlock()
	if s.compliance.auditRetentionInterval <= 0 {
		return 6 * time.Hour
	}
	return s.compliance.auditRetentionInterval
}

func (s *Server) auditRetentionInfo(now time.Time) map[string]any {
	days := s.auditRetentionDaysValue()
	interval := s.auditRetentionIntervalValue()
	info := map[string]any{
		"retention_days": days, "interval_seconds": int(interval.Seconds()),
		"cutoff": now.Add(-time.Duration(days) * 24 * time.Hour),
	}
	s.compliance.mu.Lock()
	last := s.compliance.auditRetentionLast
	s.compliance.mu.Unlock()
	if last != nil {
		info["last_run_at"] = last.At
		info["last_cutoff"] = last.Cutoff
		info["last_purged"] = last.Purged
		info["last_tenants"] = last.Tenants
	}
	return info
}

// RunAuditRetention purges audit entries older than the retention window for
// every tenant and records a system audit entry for each purge.
func (s *Server) RunAuditRetention(ctx context.Context, now time.Time) (auditRetentionRun, error) {
	days := s.auditRetentionDaysValue()
	cutoff := now.Add(-time.Duration(days) * 24 * time.Hour)
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		return auditRetentionRun{}, err
	}
	run := auditRetentionRun{At: now, Cutoff: cutoff, Tenants: len(tenants)}
	var firstErr error
	for _, tenant := range tenants {
		tctx := store.WithTenant(ctx, tenant.ID)
		purged, purgeErr := s.store.PurgeAuditBefore(tctx, cutoff)
		if purgeErr != nil {
			if firstErr == nil {
				firstErr = purgeErr
			}
			continue
		}
		run.Purged += purged
		s.auditSystem(tctx, "audit.retention", "audit_log", map[string]any{
			"cutoff": cutoff, "purged": purged, "retention_days": days,
		})
	}
	s.compliance.mu.Lock()
	copied := run
	s.compliance.auditRetentionLast = &copied
	s.compliance.mu.Unlock()
	if s.logger != nil {
		s.logger.Info("audit_retention", "retention_days", days, "cutoff", cutoff.Format(time.RFC3339),
			"purged", run.Purged, "tenants", run.Tenants)
	}
	return run, firstErr
}

// StartAuditRetention runs the retention job immediately and then every
// configured interval until ctx is cancelled.
func (s *Server) StartAuditRetention(ctx context.Context) {
	interval := s.auditRetentionIntervalValue()
	go func() {
		_, _ = s.RunAuditRetention(ctx, time.Now().UTC())
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.RunAuditRetention(ctx, time.Now().UTC())
			}
		}
	}()
}

// handleGetAuditRetention is GET /api/admin/audit/retention (admin).
func (s *Server) handleGetAuditRetention(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": s.auditRetentionInfo(time.Now().UTC())})
}

// handleRunAuditRetention is POST /api/admin/audit/retention/run (admin).
func (s *Server) handleRunAuditRetention(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	run, err := s.RunAuditRetention(r.Context(), time.Now().UTC())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "audit.retention.run", "audit_log", map[string]any{
		"retention_days": s.auditRetentionDaysValue(), "cutoff": run.Cutoff, "purged": run.Purged,
	})
	writeJSON(w, http.StatusOK, map[string]any{"item": s.auditRetentionInfo(time.Now().UTC()), "result": run})
}

// ---- watermark & masking settings -----------------------------------------

func defaultWatermarkSettings() model.WatermarkSettings {
	return model.WatermarkSettings{Enabled: true, Text: "{tenant} · {user} · {time} · {trace}"}
}

func defaultMaskingSettings() model.MaskingSettings {
	return model.MaskingSettings{
		Enabled: true, Fields: []string{"plate", "phone", "id_card"},
		Roles: []string{"viewer", "operator", "oauth"}, KeepPrefix: 2, KeepSuffix: 2,
	}
}

func (s *Server) loadWatermarkSettings(ctx context.Context) model.WatermarkSettings {
	settings := defaultWatermarkSettings()
	if raw, ok, err := s.store.GetSetting(ctx, settingWatermark); err == nil && ok && len(raw) > 0 {
		var saved model.WatermarkSettings
		if json.Unmarshal(raw, &saved) == nil {
			if strings.TrimSpace(saved.Text) == "" {
				saved.Text = settings.Text
			}
			settings = saved
		}
	}
	if strings.TrimSpace(settings.Text) == "" {
		settings.Text = defaultWatermarkSettings().Text
	}
	return settings
}

func (s *Server) loadMaskingSettings(ctx context.Context) model.MaskingSettings {
	settings := defaultMaskingSettings()
	if raw, ok, err := s.store.GetSetting(ctx, settingMasking); err == nil && ok && len(raw) > 0 {
		var saved model.MaskingSettings
		if json.Unmarshal(raw, &saved) == nil {
			if saved.Fields == nil {
				saved.Fields = settings.Fields
			}
			if saved.Roles == nil {
				saved.Roles = settings.Roles
			}
			settings = saved
		}
	}
	return settings
}

// watermarkRender fills {tenant}, {user}, {time} and {trace} placeholders.
func watermarkRender(template, tenant, actor, trace string, at time.Time) string {
	if trace == "" {
		trace = "—"
	}
	replacer := strings.NewReplacer(
		"{tenant}", tenant, "{user}", actor,
		"{time}", at.In(time.Local).Format("2006-01-02 15:04:05"),
		"{trace}", trace,
	)
	return strings.TrimSpace(replacer.Replace(template))
}

// handleGetWatermarkSettings is GET /api/settings/watermark (read).
func (s *Server) handleGetWatermarkSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"item":          s.loadWatermarkSettings(r.Context()),
		"template_vars": []string{"{tenant}", "{user}", "{time}", "{trace}"},
	})
}

// handlePutWatermarkSettings is PUT /api/settings/watermark (admin).
func (s *Server) handlePutWatermarkSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	var body model.WatermarkSettings
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	body.Text = strings.TrimSpace(body.Text)
	if body.Enabled && body.Text == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "text is required when watermark is enabled")
		return
	}
	if len([]rune(body.Text)) > 200 {
		writeError(w, http.StatusBadRequest, "bad_request", "text must be at most 200 characters")
		return
	}
	raw, _ := json.Marshal(body)
	if err := s.store.SetSetting(r.Context(), settingWatermark, raw); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "settings.watermark.put", settingWatermark, map[string]any{"enabled": body.Enabled, "text": body.Text})
	writeJSON(w, http.StatusOK, map[string]any{"item": body})
}

// handleGetMaskingSettings is GET /api/settings/masking (read).
func (s *Server) handleGetMaskingSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"item":             s.loadMaskingSettings(r.Context()),
		"available_fields": []string{"plate", "phone", "id_card", "name", "address"},
		"roles":            []string{"viewer", "operator", "oauth"},
	})
}

var maskingFieldPattern = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)

// handlePutMaskingSettings is PUT /api/settings/masking (admin).
func (s *Server) handlePutMaskingSettings(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	var body model.MaskingSettings
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	seenFields := map[string]bool{}
	fields := make([]string, 0, len(body.Fields))
	for _, raw := range body.Fields {
		field := strings.ToLower(strings.TrimSpace(raw))
		if field == "" || seenFields[field] {
			continue
		}
		if !maskingFieldPattern.MatchString(field) {
			writeError(w, http.StatusBadRequest, "bad_request", "masking field must match [a-z0-9_-]{1,40}: "+field)
			return
		}
		seenFields[field] = true
		fields = append(fields, field)
	}
	if len(fields) > 20 {
		writeError(w, http.StatusBadRequest, "bad_request", "at most 20 masking fields")
		return
	}
	seenRoles := map[string]bool{}
	roles := make([]string, 0, len(body.Roles))
	for _, raw := range body.Roles {
		role := strings.ToLower(strings.TrimSpace(raw))
		if role == "" || seenRoles[role] {
			continue
		}
		if role != "viewer" && role != "operator" && role != "oauth" {
			writeError(w, http.StatusBadRequest, "bad_request", "masking roles must be viewer, operator or oauth")
			return
		}
		seenRoles[role] = true
		roles = append(roles, role)
	}
	if body.KeepPrefix < 0 || body.KeepPrefix > 8 || body.KeepSuffix < 0 || body.KeepSuffix > 8 {
		writeError(w, http.StatusBadRequest, "bad_request", "keep_prefix and keep_suffix must be between 0 and 8")
		return
	}
	if body.Enabled && len(fields) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "fields must not be empty when masking is enabled")
		return
	}
	body.Fields = fields
	body.Roles = roles
	raw, _ := json.Marshal(body)
	if err := s.store.SetSetting(r.Context(), settingMasking, raw); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "settings.masking.put", settingMasking, map[string]any{
		"enabled": body.Enabled, "fields": body.Fields, "roles": body.Roles,
	})
	writeJSON(w, http.StatusOK, map[string]any{"item": body})
}

// maskValue keeps the configured prefix/suffix of a sensitive string and
// replaces the middle with '*'. Short values are fully masked.
func maskValue(value string, keepPrefix, keepSuffix int) string {
	runes := []rune(value)
	if len(runes) == 0 {
		return ""
	}
	if keepPrefix < 0 {
		keepPrefix = 0
	}
	if keepSuffix < 0 {
		keepSuffix = 0
	}
	if len(runes) <= 1 || keepPrefix+keepSuffix >= len(runes) {
		return strings.Repeat("*", len(runes))
	}
	return string(runes[:keepPrefix]) + strings.Repeat("*", len(runes)-keepPrefix-keepSuffix) + string(runes[len(runes)-keepSuffix:])
}

func maskingApplies(settings model.MaskingSettings, role string) bool {
	if !settings.Enabled || len(settings.Fields) == 0 {
		return false
	}
	for _, allowed := range settings.Roles {
		if allowed == role {
			return true
		}
	}
	return false
}

func maskEvent(event model.Event, settings model.MaskingSettings) model.Event {
	if len(event.Attributes) == 0 {
		return event
	}
	fieldSet := make(map[string]bool, len(settings.Fields))
	for _, field := range settings.Fields {
		fieldSet[strings.ToLower(field)] = true
	}
	attrs := make(map[string]any, len(event.Attributes))
	masked := false
	for key, value := range event.Attributes {
		if fieldSet[strings.ToLower(key)] {
			if text, ok := value.(string); ok {
				attrs[key] = maskValue(text, settings.KeepPrefix, settings.KeepSuffix)
				masked = true
				continue
			}
		}
		attrs[key] = value
	}
	if masked {
		event.Attributes = attrs
	}
	return event
}

// maskingForRequest returns the masking settings and whether they apply to the
// caller's role (viewer/operator; OAuth tokens use the "oauth" pseudo-role).
func (s *Server) maskingForRequest(r *http.Request) (model.MaskingSettings, bool) {
	settings := s.loadMaskingSettings(r.Context())
	role := userOf(r).Role
	if principal, ok := oauthOf(r); ok && principal != nil {
		role = "oauth"
	}
	return settings, maskingApplies(settings, role)
}

// maskEventsForRequest masks sensitive event attributes for the caller's role.
func (s *Server) maskEventsForRequest(r *http.Request, events []model.Event) []model.Event {
	if len(events) == 0 {
		return events
	}
	settings, applies := s.maskingForRequest(r)
	if !applies {
		return events
	}
	out := make([]model.Event, len(events))
	for i, event := range events {
		out[i] = maskEvent(event, settings)
	}
	return out
}

// ---- screen-capture traceability ------------------------------------------

func (s *Server) issueTrace(r *http.Request, note string) model.ScreenTrace {
	trace := model.ScreenTrace{
		Code: "trc_" + randomToken(9), Actor: userOf(r).Username,
		Path: truncate(strings.TrimSpace(r.URL.Path), 300), Note: truncate(strings.TrimSpace(note), 160),
		UserAgent: truncate(r.UserAgent(), 200), CreatedAt: time.Now().UTC(),
	}
	if trace.Path == "" {
		trace.Path = "/"
	}
	_ = s.store.CreateScreenTrace(r.Context(), trace)
	return trace
}

// handleCreateScreenTrace is POST /api/watermark/traces (read): allocates a
// trace code shown in the watermark so a screenshot can be matched to the audit
// trail (who/when/where).
func (s *Server) handleCreateScreenTrace(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	var body struct {
		Path string `json:"path"`
		Note string `json:"note"`
	}
	if r.ContentLength != 0 {
		if !s.readJSONBody(w, r, &body, 1<<20) {
			return
		}
	}
	note := strings.TrimSpace(body.Note)
	if note == "" {
		note = "screen capture"
	}
	if len([]rune(note)) > 160 || len([]rune(body.Path)) > 300 {
		writeError(w, http.StatusBadRequest, "bad_request", "note must be ≤160 and path ≤300 characters")
		return
	}
	now := time.Now().UTC()
	trace := model.ScreenTrace{
		Code: "trc_" + randomToken(9), Actor: userOf(r).Username,
		Path: truncate(strings.TrimSpace(body.Path), 300), Note: note,
		UserAgent: truncate(r.UserAgent(), 200), CreatedAt: now,
	}
	if trace.Path == "" {
		trace.Path = "/"
	}
	if err := s.store.CreateScreenTrace(r.Context(), trace); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	settings := s.loadWatermarkSettings(r.Context())
	text := watermarkRender(settings.Text, store.TenantFrom(r.Context()), trace.Actor, trace.Code, now)
	s.audit(r, "screen.trace", trace.Code, map[string]any{"path": trace.Path, "note": trace.Note, "watermark": text})
	writeJSON(w, http.StatusCreated, map[string]any{"item": trace, "watermark": text})
}

// handleGetScreenTrace is GET /api/watermark/traces/{code} (read).
func (s *Server) handleGetScreenTrace(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	trace, found, err := s.store.GetScreenTrace(r.Context(), r.PathValue("code"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "screen trace not found")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": trace})
}

// issueExportWatermark allocates a trace record for an export/download and
// returns the rendered watermark text + trace code (empty when disabled).
func (s *Server) issueExportWatermark(r *http.Request, note string) (string, string) {
	settings := s.loadWatermarkSettings(r.Context())
	if !settings.Enabled {
		return "", ""
	}
	now := time.Now().UTC()
	trace := s.issueTrace(r, note)
	text := watermarkRender(settings.Text, store.TenantFrom(r.Context()), userOf(r).Username, trace.Code, now)
	return text, trace.Code
}

// applyCSVWatermark sets the export trace headers for CSV downloads (CSV header
// rows stay unchanged for compatibility; the watermark travels in headers + a
// screen trace record + audit).
func (s *Server) applyCSVWatermark(w http.ResponseWriter, r *http.Request, note string) {
	text, trace := s.issueExportWatermark(r, note)
	if trace == "" {
		return
	}
	w.Header().Set("X-DTP-Trace", trace)
	w.Header().Set("X-DTP-Watermark", url.QueryEscape(text))
}

// ---- Alertmanager webhook --------------------------------------------------

type alertmanagerAlert struct {
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
	Fingerprint string            `json:"fingerprint"`
}

type alertmanagerPayload struct {
	Receiver          string              `json:"receiver"`
	Status            string              `json:"status"`
	Alerts            []alertmanagerAlert `json:"alerts"`
	GroupLabels       map[string]string   `json:"groupLabels"`
	CommonLabels      map[string]string   `json:"commonLabels"`
	CommonAnnotations map[string]string   `json:"commonAnnotations"`
	ExternalURL       string              `json:"externalURL"`
	Version           string              `json:"version"`
	GroupKey          string              `json:"groupKey"`
}

func alertStatusLabel(status string) string {
	if strings.EqualFold(status, "resolved") {
		return "已恢复"
	}
	return "告警中"
}

func alertSeverityLabel(severity string) string {
	switch strings.ToLower(severity) {
	case "critical":
		return "严重"
	case "warning", "warn":
		return "警告"
	case "info":
		return "提示"
	default:
		if severity == "" {
			return "未知"
		}
		return severity
	}
}

// alertFeishuText renders the Feishu (text msg_type) template for one alert.
func alertFeishuText(payload alertmanagerPayload, alert alertmanagerAlert) string {
	name := alert.Labels["alertname"]
	if name == "" {
		name = "未知告警"
	}
	severity := alertSeverityLabel(alert.Labels["severity"])
	statusRaw := alert.Status
	if statusRaw == "" {
		statusRaw = payload.Status
	}
	status := alertStatusLabel(statusRaw)
	header := "【告警通知】"
	if strings.EqualFold(statusRaw, "resolved") {
		header = "【告警恢复】"
	}
	lines := []string{
		header + " " + name + "（" + severity + "）",
		"状态：" + status,
	}
	if instance := alert.Labels["instance"]; instance != "" {
		lines = append(lines, "实例："+instance)
	}
	if job := alert.Labels["job"]; job != "" {
		lines = append(lines, "任务："+job)
	}
	if summary := alert.Annotations["summary"]; summary != "" {
		lines = append(lines, "摘要："+summary)
	}
	if description := alert.Annotations["description"]; description != "" {
		lines = append(lines, "描述："+description)
	}
	if !alert.StartsAt.IsZero() {
		lines = append(lines, "开始："+alert.StartsAt.In(time.Local).Format("2006-01-02 15:04:05"))
	}
	if strings.EqualFold(statusRaw, "resolved") && !alert.EndsAt.IsZero() {
		lines = append(lines, "恢复："+alert.EndsAt.In(time.Local).Format("2006-01-02 15:04:05"))
	}
	if payload.Receiver != "" {
		lines = append(lines, "接收器："+payload.Receiver)
	}
	if payload.ExternalURL != "" {
		lines = append(lines, "Alertmanager："+payload.ExternalURL)
	}
	return strings.Join(lines, "\n")
}

// alertGenericPayload is the generic JSON webhook body for one alert.
func alertGenericPayload(payload alertmanagerPayload, alert alertmanagerAlert, text string) map[string]any {
	name := alert.Labels["alertname"]
	severity := alert.Labels["severity"]
	statusRaw := alert.Status
	if statusRaw == "" {
		statusRaw = payload.Status
	}
	fingerprint := alert.Fingerprint
	if fingerprint == "" {
		fingerprint = name + "/" + alert.Labels["instance"]
	}
	return map[string]any{
		"kind": "alert", "source": "alertmanager", "status": statusRaw, "receiver": payload.Receiver,
		"alertname": name, "severity": severity, "fingerprint": fingerprint,
		"labels": alert.Labels, "annotations": alert.Annotations,
		"starts_at": alert.StartsAt, "ends_at": alert.EndsAt,
		"group_labels": payload.GroupLabels, "external_url": payload.ExternalURL, "text": text,
	}
}

// handleAlertmanagerWebhook is POST /api/alerts/alertmanager: receives
// Alertmanager webhook alerts and relays each one to the configured notification
// webhook (Feishu text template or generic JSON), logging every delivery.
func (s *Server) handleAlertmanagerWebhook(w http.ResponseWriter, r *http.Request) {
	s.compliance.mu.Lock()
	expectedToken := s.compliance.alertWebhookToken
	s.compliance.mu.Unlock()
	if expectedToken != "" {
		presented := strings.TrimSpace(r.Header.Get("X-Alert-Token"))
		if presented == "" {
			presented = strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
		}
		if subtle.ConstantTimeCompare([]byte(presented), []byte(expectedToken)) != 1 {
			writeError(w, http.StatusUnauthorized, "alert_unauthorized", "a valid X-Alert-Token is required")
			return
		}
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 2<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "cannot read Alertmanager payload")
		return
	}
	var payload alertmanagerPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid Alertmanager JSON payload")
		return
	}
	if len(payload.Alerts) == 0 {
		writeError(w, http.StatusBadRequest, "bad_request", "alerts must not be empty")
		return
	}
	if len(payload.Alerts) > 200 {
		writeError(w, http.StatusBadRequest, "bad_request", "too many alerts (max 200)")
		return
	}
	cfg := s.loadNotificationSettings(r.Context())
	format := strings.ToLower(strings.TrimSpace(cfg.Format))
	if format == "" {
		format = "generic"
	}
	webhookURL := strings.TrimSpace(cfg.WebhookURL)
	deliver := cfg.Enabled && webhookURL != ""
	firing, resolved, delivered, failed, skipped := 0, 0, 0, 0, 0
	results := make([]map[string]any, 0, len(payload.Alerts))
	for _, alert := range payload.Alerts {
		statusRaw := alert.Status
		if statusRaw == "" {
			statusRaw = payload.Status
		}
		if strings.EqualFold(statusRaw, "resolved") {
			resolved++
		} else {
			firing++
		}
		text := alertFeishuText(payload, alert)
		name := alert.Labels["alertname"]
		severity := alert.Labels["severity"]
		fingerprint := alert.Fingerprint
		if fingerprint == "" {
			fingerprint = name + "/" + alert.Labels["instance"]
		}
		result := map[string]any{
			"fingerprint": fingerprint, "alertname": name, "severity": severity, "status": statusRaw,
			"ok": false, "attempts": 0, "http_status": 0, "skipped": false, "error": "",
		}
		if !deliver {
			skipped++
			result["skipped"] = true
			result["error"] = "notifications disabled or webhook URL not configured"
			results = append(results, result)
			continue
		}
		var outbound []byte
		if format == "feishu" {
			outbound, _ = json.Marshal(map[string]any{"msg_type": "text", "content": map[string]string{"text": text}})
		} else {
			outbound, _ = json.Marshal(alertGenericPayload(payload, alert, text))
		}
		entry := model.NotificationLog{
			ID: newID("ntf"), At: time.Now().UTC(), Kind: "alert", EventID: fingerprint,
			URL: webhookURL, Format: format,
		}
		timeout := time.Duration(cfg.TimeoutSeconds) * time.Second
		if timeout <= 0 {
			timeout = 5 * time.Second
		}
		maxAttempts := cfg.MaxAttempts
		if maxAttempts < 1 {
			maxAttempts = 1
		}
		if maxAttempts > 5 {
			maxAttempts = 5
		}
		for attempt := 1; attempt <= maxAttempts; attempt++ {
			entry.Attempts = attempt
			entry.Error = ""
			entry.OK = false
			attemptCtx, cancel := context.WithTimeout(r.Context(), timeout)
			req, reqErr := http.NewRequestWithContext(attemptCtx, http.MethodPost, webhookURL, strings.NewReader(string(outbound)))
			if reqErr != nil {
				entry.Error = reqErr.Error()
				cancel()
				break
			}
			req.Header.Set("Content-Type", "application/json")
			resp, doErr := http.DefaultClient.Do(req)
			if doErr != nil {
				entry.Error = doErr.Error()
				entry.StatusCode = 0
				cancel()
			} else {
				respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
				_ = resp.Body.Close()
				cancel()
				entry.StatusCode = resp.StatusCode
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					entry.OK = true
					break
				}
				entry.Error = fmt.Sprintf("webhook returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
			}
			if attempt < maxAttempts && cfg.BackoffSeconds > 0 {
				select {
				case <-r.Context().Done():
				case <-time.After(time.Duration(cfg.BackoffSeconds) * time.Second * time.Duration(1<<(attempt-1))):
				}
			}
		}
		if entry.OK {
			delivered++
			s.metrics.NotificationsOK.Add(1)
		} else {
			failed++
			s.metrics.NotificationsFailed.Add(1)
		}
		_ = s.store.CreateNotificationLog(r.Context(), entry)
		result["ok"] = entry.OK
		result["attempts"] = entry.Attempts
		result["http_status"] = entry.StatusCode
		result["error"] = entry.Error
		result["notification_id"] = entry.ID
		results = append(results, result)
	}
	s.auditSystem(r.Context(), "alert.webhook", payload.Receiver, map[string]any{
		"status": payload.Status, "alerts": len(payload.Alerts), "firing": firing, "resolved": resolved,
		"delivered": delivered, "failed": failed, "skipped": skipped, "format": format,
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"received": len(payload.Alerts), "firing": firing, "resolved": resolved,
		"delivered": delivered, "failed": failed, "skipped": skipped, "format": format,
		"delivered_all": failed == 0, "results": results,
	})
}

// ---- request logging middleware --------------------------------------------

type statusWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(p []byte) (int, error) {
	n, err := w.ResponseWriter.Write(p)
	w.bytes += n
	return n, err
}

func (w *statusWriter) Flush() {
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// requestLogInfo carries the authenticated actor from the inner auth middleware
// back to the outer request-logging middleware (the auth middleware derives a
// new request context, so the original request cannot be inspected afterwards).
type requestLogInfo struct{ actor string }

type requestLogInfoKey struct{}

func setRequestLogActor(r *http.Request, actor string) {
	if info, ok := r.Context().Value(requestLogInfoKey{}).(*requestLogInfo); ok && info != nil && actor != "" {
		info.actor = actor
	}
}

// requestLogging emits one structured JSON log line per HTTP request (method,
// path, status, duration, request_id, tenant, actor). WebSocket upgrades are
// passed through unwrapped so the hijacker keeps working.
func (s *Server) requestLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.logger == nil {
			next.ServeHTTP(w, r)
			return
		}
		if r.URL.Path == "/ws" {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		logCtx := r.Context()
		requestID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
		if requestID == "" {
			requestID = newID("req")
		}
		w.Header().Set("X-Request-ID", requestID)
		logInfo := &requestLogInfo{}
		r = r.WithContext(context.WithValue(r.Context(), requestLogInfoKey{}, logInfo))
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		actor := logInfo.actor
		if actor == "" {
			if user, ok := r.Context().Value(userContextKey{}).(auth.User); ok {
				actor = user.Username
			}
			if principal, ok := oauthOf(r); ok && principal != nil {
				actor = "oauth:" + principal.ClientID
			}
		}
		level := slog.LevelInfo
		if r.URL.Path == "/metrics" || r.URL.Path == "/api/health" {
			level = slog.LevelDebug
		}
		s.logger.Log(logCtx, level, "http_request",
			"request_id", requestID, "method", r.Method, "path", r.URL.Path,
			"status", sw.status, "duration_ms", time.Since(start).Milliseconds(), "bytes", sw.bytes,
			"tenant", store.TenantFrom(logCtx), "user", actor, "remote", r.RemoteAddr, "user_agent", r.UserAgent())
	})
}

// handleComplianceOverview is GET /api/compliance/overview (admin).
func (s *Server) handleComplianceOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	now := time.Now().UTC()
	s.compliance.mu.Lock()
	tokenConfigured := s.compliance.alertWebhookToken != ""
	var logInfo *LogPolicy
	if s.compliance.log != nil {
		copied := *s.compliance.log
		logInfo = &copied
	}
	s.compliance.mu.Unlock()
	notify := s.loadNotificationSettings(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"watermark":       s.loadWatermarkSettings(r.Context()),
		"masking":         s.loadMaskingSettings(r.Context()),
		"audit_retention": s.auditRetentionInfo(now),
		"alert_webhook": map[string]any{
			"path": "/api/alerts/alertmanager", "method": "POST", "token_configured": tokenConfigured,
			"header": "X-Alert-Token", "notifications_enabled": notify.Enabled, "notify_format": notify.Format,
			"send_resolved": true,
		},
		"log": logInfo,
	})
}
