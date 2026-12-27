package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/quality"
	"digital-twin-platform/api/internal/store"
	"digital-twin-platform/api/internal/vision"
)

// ---- shared helpers --------------------------------------------------------

func (s *Server) readJSONBody(w http.ResponseWriter, r *http.Request, dst any, limit int64) bool {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return false
	}
	if len(strings.TrimSpace(string(body))) == 0 {
		return true
	}
	if err := json.Unmarshal(body, dst); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

func validCameraType(value string) bool {
	switch value {
	case "fixed", "ptz", "dome", "panoramic", "other":
		return true
	}
	return false
}

func validTicketCategory(value string) bool {
	switch value {
	case "quality", "recording", "maintenance", "offline", "other":
		return true
	}
	return false
}

func validTicketSeverity(value string) bool {
	switch value {
	case "info", "warning", "critical":
		return true
	}
	return false
}

func validTicketStatus(value string) bool {
	switch value {
	case "open", "in_progress", "resolved", "closed":
		return true
	}
	return false
}

// scopedCameras returns the cameras the caller may see (plus visibility meta).
func (s *Server) scopedCameras(r *http.Request) ([]model.Camera, map[string]bool, error) {
	cameras, err := s.store.ListCameras(r.Context())
	if err != nil {
		return nil, nil, err
	}
	visible, restricted := s.visibleCameras(r.Context(), userOf(r))
	if !restricted {
		return cameras, nil, nil
	}
	allowed := make(map[string]bool, len(visible))
	for _, id := range visible {
		allowed[id] = true
	}
	out := make([]model.Camera, 0, len(visible))
	for _, camera := range cameras {
		if allowed[camera.ID] {
			out = append(out, camera)
		}
	}
	return out, allowed, nil
}

// ---- maintenance views -----------------------------------------------------

type maintenanceComputed struct {
	WarrantyStatus    string     `json:"warranty_status"` // ok | due_soon | expired | unset
	DaysToWarranty    *int       `json:"days_to_warranty,omitempty"`
	MaintenanceStatus string     `json:"maintenance_status"` // ok | due_soon | overdue | unset
	NextMaintenanceAt *time.Time `json:"next_maintenance_at,omitempty"`
	DaysToMaintenance *int       `json:"days_to_maintenance,omitempty"`
}

type maintenanceView struct {
	model.CameraMaintenance
	CameraCode string              `json:"camera_code,omitempty"`
	CameraName string              `json:"camera_name,omitempty"`
	AreaID     string              `json:"area_id,omitempty"`
	Computed   maintenanceComputed `json:"computed"`
}

func defaultMaintenance(cameraID string) model.CameraMaintenance {
	return model.CameraMaintenance{CameraID: cameraID, CameraType: "fixed"}
}

func computeMaintenance(item model.CameraMaintenance, now time.Time) maintenanceComputed {
	computed := maintenanceComputed{WarrantyStatus: "unset", MaintenanceStatus: "unset"}
	if item.WarrantyUntil != nil {
		days := int(math.Floor(item.WarrantyUntil.Sub(now).Hours() / 24))
		computed.DaysToWarranty = &days
		switch {
		case days < 0:
			computed.WarrantyStatus = "expired"
		case days <= 30:
			computed.WarrantyStatus = "due_soon"
		default:
			computed.WarrantyStatus = "ok"
		}
	}
	if item.MaintenanceIntervalDays > 0 {
		base := item.LastMaintenanceAt
		if base == nil {
			base = item.InstallDate
		}
		if base != nil {
			next := base.Add(time.Duration(item.MaintenanceIntervalDays) * 24 * time.Hour)
			days := int(math.Floor(next.Sub(now).Hours() / 24))
			computed.NextMaintenanceAt = &next
			computed.DaysToMaintenance = &days
			switch {
			case days < 0:
				computed.MaintenanceStatus = "overdue"
			case days <= 14:
				computed.MaintenanceStatus = "due_soon"
			default:
				computed.MaintenanceStatus = "ok"
			}
		}
	}
	return computed
}

// handleGetCameraMaintenance is GET /api/cameras/{id}/maintenance.
func (s *Server) handleGetCameraMaintenance(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	cameraID := r.PathValue("id")
	visible, err := s.cameraVisible(r.Context(), userOf(r), cameraID)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	if !visible {
		writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
		return
	}
	camera, err := s.store.GetCamera(r.Context(), cameraID)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	item, found, err := s.store.GetCameraMaintenance(r.Context(), cameraID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		item = defaultMaintenance(cameraID)
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": maintenanceView{
		CameraMaintenance: item, CameraCode: camera.Code, CameraName: camera.Name, AreaID: camera.AreaID,
		Computed: computeMaintenance(item, time.Now().UTC()),
	}})
}

// handlePutCameraMaintenance is PUT /api/cameras/{id}/maintenance.
func (s *Server) handlePutCameraMaintenance(w http.ResponseWriter, r *http.Request) {
	cameraID := r.PathValue("id")
	if !s.allowCamera(w, r, auth.PermCameraWrite, cameraID) {
		return
	}
	camera, err := s.store.GetCamera(r.Context(), cameraID)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	var body struct {
		CameraType              string  `json:"camera_type"`
		Vendor                  string  `json:"vendor"`
		Model                   string  `json:"model"`
		Serial                  string  `json:"serial"`
		Contact                 string  `json:"contact"`
		Note                    string  `json:"note"`
		InstallDate             *string `json:"install_date"`
		WarrantyUntil           *string `json:"warranty_until"`
		LastMaintenanceAt       *string `json:"last_maintenance_at"`
		MaintenanceIntervalDays int     `json:"maintenance_interval_days"`
	}
	body2, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if readErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid request body")
		return
	}
	if err := json.Unmarshal(body2, &body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	cameraType := strings.TrimSpace(body.CameraType)
	if cameraType == "" {
		cameraType = "fixed"
	}
	if !validCameraType(cameraType) {
		writeError(w, http.StatusBadRequest, "bad_request", "camera_type must be fixed, ptz, dome, panoramic or other")
		return
	}
	if body.MaintenanceIntervalDays < 0 || body.MaintenanceIntervalDays > 3650 {
		writeError(w, http.StatusBadRequest, "bad_request", "maintenance_interval_days must be within [0,3650]")
		return
	}
	if len([]rune(body.Vendor)) > 80 || len([]rune(body.Model)) > 80 || len([]rune(body.Serial)) > 80 ||
		len([]rune(body.Contact)) > 120 || len([]rune(body.Note)) > 500 {
		writeError(w, http.StatusBadRequest, "bad_request", "maintenance fields are too long")
		return
	}
	parseOptional := func(raw *string, field string) (*time.Time, bool) {
		if raw == nil || strings.TrimSpace(*raw) == "" {
			return nil, true
		}
		parsed, parseErr := parseSearchTime(*raw, false)
		if parseErr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", field+" must be RFC3339, YYYY-MM-DD or YYYY-MM-DDTHH:MM")
			return nil, false
		}
		return parsed, true
	}
	installDate, ok := parseOptional(body.InstallDate, "install_date")
	if !ok {
		return
	}
	warrantyUntil, ok := parseOptional(body.WarrantyUntil, "warranty_until")
	if !ok {
		return
	}
	lastMaintenance, ok := parseOptional(body.LastMaintenanceAt, "last_maintenance_at")
	if !ok {
		return
	}
	now := time.Now().UTC()
	item := model.CameraMaintenance{
		CameraID: cameraID, CameraType: cameraType, Vendor: strings.TrimSpace(body.Vendor),
		Model: strings.TrimSpace(body.Model), Serial: strings.TrimSpace(body.Serial),
		InstallDate: installDate, WarrantyUntil: warrantyUntil, LastMaintenanceAt: lastMaintenance,
		MaintenanceIntervalDays: body.MaintenanceIntervalDays, Contact: strings.TrimSpace(body.Contact),
		Note: strings.TrimSpace(body.Note), UpdatedAt: now,
	}
	if err := s.store.UpsertCameraMaintenance(r.Context(), item); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "ops.maintenance.update", cameraID, map[string]any{
		"camera_type": cameraType, "warranty_until": warrantyUntil, "maintenance_interval_days": body.MaintenanceIntervalDays,
	})
	writeJSON(w, http.StatusOK, map[string]any{"item": maintenanceView{
		CameraMaintenance: item, CameraCode: camera.Code, CameraName: camera.Name, AreaID: camera.AreaID,
		Computed: computeMaintenance(item, now),
	}})
}

// handleOpsMaintenance is GET /api/ops/maintenance — profiles + computed status
// for every visible camera plus summary counts.
func (s *Server) handleOpsMaintenance(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	cameras, _, err := s.scopedCameras(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	profiles, err := s.store.ListCameraMaintenance(r.Context())
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	byCamera := make(map[string]model.CameraMaintenance, len(profiles))
	for _, profile := range profiles {
		byCamera[profile.CameraID] = profile
	}
	now := time.Now().UTC()
	items := make([]maintenanceView, 0, len(cameras))
	summary := map[string]int{"total": 0, "warranty_expired": 0, "warranty_due_soon": 0, "maintenance_overdue": 0, "maintenance_due_soon": 0, "unset": 0}
	for _, camera := range cameras {
		item, found := byCamera[camera.ID]
		if !found {
			item = defaultMaintenance(camera.ID)
		}
		computed := computeMaintenance(item, now)
		view := maintenanceView{CameraMaintenance: item, CameraCode: camera.Code, CameraName: camera.Name, AreaID: camera.AreaID, Computed: computed}
		items = append(items, view)
		summary["total"]++
		switch computed.WarrantyStatus {
		case "expired":
			summary["warranty_expired"]++
		case "due_soon":
			summary["warranty_due_soon"]++
		}
		switch computed.MaintenanceStatus {
		case "overdue":
			summary["maintenance_overdue"]++
		case "due_soon":
			summary["maintenance_due_soon"]++
		case "unset":
			summary["unset"]++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "summary": summary, "generated_at": now})
}

// handleOpsMaintenanceReminders is POST /api/ops/maintenance/reminders: create
// (deduplicated) device tickets for warranty / maintenance due or overdue.
func (s *Server) handleOpsMaintenanceReminders(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	cameras, allowed, err := s.scopedCameras(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	_ = allowed
	profiles, _ := s.store.ListCameraMaintenance(r.Context())
	byCamera := make(map[string]model.CameraMaintenance, len(profiles))
	for _, profile := range profiles {
		byCamera[profile.CameraID] = profile
	}
	now := time.Now().UTC()
	actor := userOf(r).Username
	created := make([]model.DeviceTicket, 0, 8)
	for _, camera := range cameras {
		item, found := byCamera[camera.ID]
		if !found {
			continue
		}
		computed := computeMaintenance(item, now)
		reasons := make([]string, 0, 2)
		severity := "warning"
		if computed.WarrantyStatus == "expired" {
			reasons = append(reasons, fmt.Sprintf("保修已过期 %d 天", -derefInt(computed.DaysToWarranty)))
			severity = "critical"
		} else if computed.WarrantyStatus == "due_soon" {
			reasons = append(reasons, fmt.Sprintf("保修将在 %d 天后到期", derefInt(computed.DaysToWarranty)))
		}
		if computed.MaintenanceStatus == "overdue" {
			reasons = append(reasons, fmt.Sprintf("维保已逾期 %d 天", -derefInt(computed.DaysToMaintenance)))
			severity = "critical"
		} else if computed.MaintenanceStatus == "due_soon" {
			reasons = append(reasons, fmt.Sprintf("维保将在 %d 天后到期", derefInt(computed.DaysToMaintenance)))
		}
		if len(reasons) == 0 {
			continue
		}
		ticket, wasCreated, ticketErr := s.ensureDeviceTicket(r.Context(), camera, "maintenance", severity,
			"[维保] "+camera.Code+" "+strings.Join(reasons, "；"), strings.Join(reasons, "；"), "", actor)
		if ticketErr != nil {
			continue
		}
		if wasCreated {
			created = append(created, ticket)
			s.audit(r, "ops.ticket.create", ticket.ID, map[string]any{"camera_id": camera.ID, "category": "maintenance", "auto": true})
		}
	}
	s.audit(r, "ops.maintenance.reminders", "maintenance", map[string]any{"tickets_created": len(created)})
	writeJSON(w, http.StatusOK, map[string]any{"tickets_created": len(created), "items": created})
}

func derefInt(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

// ---- device tickets --------------------------------------------------------

// ensureDeviceTicket returns an existing open/in_progress ticket for the same
// camera+category or creates a new one (dedupe).
func (s *Server) ensureDeviceTicket(ctx context.Context, camera model.Camera, category, severity, title, description, sourceRef, actor string) (model.DeviceTicket, bool, error) {
	existing, err := s.store.ListDeviceTickets(ctx, store.DeviceTicketFilter{CameraID: camera.ID, Limit: 200})
	if err != nil {
		return model.DeviceTicket{}, false, err
	}
	for _, ticket := range existing {
		if ticket.Category == category && (ticket.Status == "open" || ticket.Status == "in_progress") {
			return ticket, false, nil
		}
	}
	now := time.Now().UTC()
	ticket := model.DeviceTicket{
		ID: newID("dt"), CameraID: camera.ID, CameraCode: camera.Code, Category: category, Severity: severity,
		Title: truncate(title, 120), Description: truncate(description, 1000), Status: "open",
		SourceRef: sourceRef, CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.CreateDeviceTicket(ctx, ticket); err != nil {
		return model.DeviceTicket{}, false, err
	}
	return ticket, true, nil
}

// handleListDeviceTickets is GET /api/ops/tickets.
func (s *Server) handleListDeviceTickets(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	query := r.URL.Query()
	status := strings.TrimSpace(query.Get("status"))
	if status != "" && !validTicketStatus(status) {
		writeError(w, http.StatusBadRequest, "bad_request", "status must be open, in_progress, resolved or closed")
		return
	}
	limit := 100
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 500)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 500")
			return
		}
		limit = parsed
	}
	cameraID := strings.TrimSpace(query.Get("camera_id"))
	visible, restricted := s.visibleCameras(r.Context(), userOf(r))
	if restricted && cameraID != "" && !containsString(visible, cameraID) {
		writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
		return
	}
	filter := store.DeviceTicketFilter{Status: status, CameraID: cameraID, Limit: limit}
	if restricted {
		filter.CameraIDs = visible
		if len(visible) == 0 {
			writeJSON(w, http.StatusOK, map[string]any{"items": []model.DeviceTicket{}, "total": 0})
			return
		}
	}
	items, err := s.store.ListDeviceTickets(r.Context(), filter)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// handleCreateDeviceTicket is POST /api/ops/tickets.
func (s *Server) handleCreateDeviceTicket(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	var body struct {
		CameraID    string `json:"camera_id"`
		Category    string `json:"category"`
		Severity    string `json:"severity"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Assignee    string `json:"assignee"`
		SourceRef   string `json:"source_ref"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	cameraID := strings.TrimSpace(body.CameraID)
	if cameraID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "camera_id is required")
		return
	}
	if !s.allowCamera(w, r, auth.PermCameraWrite, cameraID) {
		return
	}
	camera, err := s.store.GetCamera(r.Context(), cameraID)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	category := strings.TrimSpace(body.Category)
	if category == "" {
		category = "other"
	}
	if !validTicketCategory(category) {
		writeError(w, http.StatusBadRequest, "bad_request", "category must be quality, recording, maintenance, offline or other")
		return
	}
	severity := strings.TrimSpace(body.Severity)
	if severity == "" {
		severity = "warning"
	}
	if !validTicketSeverity(severity) {
		writeError(w, http.StatusBadRequest, "bad_request", "severity must be info, warning or critical")
		return
	}
	title := strings.TrimSpace(body.Title)
	if title == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "title is required")
		return
	}
	if len([]rune(title)) > 120 || len([]rune(body.Description)) > 1000 || len([]rune(body.Assignee)) > 80 {
		writeError(w, http.StatusBadRequest, "bad_request", "title/description/assignee is too long")
		return
	}
	now := time.Now().UTC()
	ticket := model.DeviceTicket{
		ID: newID("dt"), CameraID: camera.ID, CameraCode: camera.Code, Category: category, Severity: severity,
		Title: title, Description: strings.TrimSpace(body.Description), Status: "open",
		Assignee: strings.TrimSpace(body.Assignee), SourceRef: strings.TrimSpace(body.SourceRef),
		CreatedBy: userOf(r).Username, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.store.CreateDeviceTicket(r.Context(), ticket); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "ops.ticket.create", ticket.ID, map[string]any{"camera_id": camera.ID, "category": category, "severity": severity})
	writeJSON(w, http.StatusCreated, map[string]any{"item": ticket})
}

// handleGetDeviceTicket is GET /api/ops/tickets/{id}.
func (s *Server) handleGetDeviceTicket(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	ticket, found, err := s.store.GetDeviceTicket(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "device ticket not found")
		return
	}
	if visible, visErr := s.cameraVisible(r.Context(), userOf(r), ticket.CameraID); visErr == nil && !visible {
		writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": ticket})
}

// handleUpdateDeviceTicket is PATCH /api/ops/tickets/{id}.
func (s *Server) handleUpdateDeviceTicket(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	id := r.PathValue("id")
	ticket, found, err := s.store.GetDeviceTicket(r.Context(), id)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "device ticket not found")
		return
	}
	if visible, visErr := s.cameraVisible(r.Context(), userOf(r), ticket.CameraID); visErr == nil && !visible {
		writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
		return
	}
	var body struct {
		Status      *string `json:"status"`
		Assignee    *string `json:"assignee"`
		Description *string `json:"description"`
	}
	if decodeErr := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); decodeErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if body.Status != nil {
		status := strings.TrimSpace(*body.Status)
		if !validTicketStatus(status) {
			writeError(w, http.StatusBadRequest, "bad_request", "status must be open, in_progress, resolved or closed")
			return
		}
		ticket.Status = status
	}
	if body.Assignee != nil {
		if len([]rune(*body.Assignee)) > 80 {
			writeError(w, http.StatusBadRequest, "bad_request", "assignee is too long")
			return
		}
		ticket.Assignee = strings.TrimSpace(*body.Assignee)
	}
	if body.Description != nil {
		if len([]rune(*body.Description)) > 1000 {
			writeError(w, http.StatusBadRequest, "bad_request", "description is too long")
			return
		}
		ticket.Description = strings.TrimSpace(*body.Description)
	}
	now := time.Now().UTC()
	ticket.UpdatedAt = now
	if ticket.Status == "resolved" || ticket.Status == "closed" {
		if ticket.ClosedAt == nil {
			ticket.ClosedAt = &now
		}
	} else {
		ticket.ClosedAt = nil
	}
	updated, err := s.store.UpdateDeviceTicket(r.Context(), ticket)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !updated {
		writeError(w, http.StatusNotFound, "not_found", "device ticket not found")
		return
	}
	s.audit(r, "ops.ticket.update", ticket.ID, map[string]any{"status": ticket.Status, "assignee": ticket.Assignee})
	writeJSON(w, http.StatusOK, map[string]any{"item": ticket})
}

// ---- quality checks --------------------------------------------------------

// qualityTicketTitle builds a concise ticket title from the check's issue codes.
func qualityTicketTitle(camera model.Camera, check model.QualityCheck) string {
	labels := map[string]string{
		"black_screen": "黑屏/断流", "occlusion": "画面遮挡/无细节", "overexposed": "过曝/无信号",
		"blur": "画面模糊", "too_dark": "画面偏暗", "low_contrast": "对比度偏低", "color_cast": "画面偏色", "no_frame": "无法取流",
	}
	parts := make([]string, 0, len(check.Issues))
	for _, issue := range check.Issues {
		if label, ok := labels[issue.Code]; ok {
			parts = append(parts, label)
		} else {
			parts = append(parts, issue.Code)
		}
	}
	summary := strings.Join(parts, "、")
	if summary == "" {
		summary = "检测异常"
	}
	return "[图像质量] " + camera.Code + " " + summary
}

// storeQualityCheck persists a check and auto-creates a ticket when it failed.
// The third return value is false when the check could not be stored (the
// caller must then return without writing a response body; the error is sent).
func (s *Server) storeQualityCheck(w http.ResponseWriter, r *http.Request, camera model.Camera, check model.QualityCheck) (model.DeviceTicket, bool, bool) {
	if err := s.store.CreateQualityCheck(r.Context(), check); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return model.DeviceTicket{}, false, false
	}
	s.audit(r, "ops.quality.check", check.ID, map[string]any{
		"camera_id": camera.ID, "status": check.Status, "score": check.Score,
		"source": check.Source, "issues": quality.IssueCodes(quality.Result{Issues: check.Issues}),
	})
	if check.Status != "failed" {
		return model.DeviceTicket{}, false, true
	}
	description := make([]string, 0, len(check.Issues))
	for _, issue := range check.Issues {
		description = append(description, "• "+issue.Message)
	}
	description = append(description, fmt.Sprintf("检查 %s · 得分 %d · 来源 %s", check.ID, check.Score, check.Source))
	ticket, created, err := s.ensureDeviceTicket(r.Context(), camera, "quality", "critical",
		qualityTicketTitle(camera, check), strings.Join(description, "\n"), check.ID, userOf(r).Username)
	if err == nil && created {
		s.audit(r, "ops.ticket.create", ticket.ID, map[string]any{"camera_id": camera.ID, "category": "quality", "auto": true})
	}
	if created {
		return ticket, true, true
	}
	return model.DeviceTicket{}, false, true
}

// handleQualityCheck is POST /api/cameras/{id}/quality-check. It analyses an
// uploaded sample image ({image_base64}) or grabs a live frame from the HLS
// gateway when no image is supplied.
func (s *Server) handleQualityCheck(w http.ResponseWriter, r *http.Request) {
	cameraID := r.PathValue("id")
	if !s.allowCamera(w, r, auth.PermCameraWrite, cameraID) {
		return
	}
	camera, err := s.store.GetCamera(r.Context(), cameraID)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	var body struct {
		ImageBase64 string `json:"image_base64"`
	}
	if !s.readJSONBody(w, r, &body, 8<<20) {
		return
	}
	now := time.Now().UTC()
	check := model.QualityCheck{
		ID: newID("qc"), CameraID: camera.ID, CameraCode: camera.Code, CreatedAt: now,
		SampleContentType: "image/jpeg", HasSample: true,
	}
	if strings.TrimSpace(body.ImageBase64) != "" {
		data, decodeErr := decodeUploadedImage(body.ImageBase64)
		if decodeErr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", decodeErr.Error())
			return
		}
		result, analyzeErr := quality.AnalyzeBytes(data)
		if analyzeErr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", analyzeErr.Error())
			return
		}
		check.Source = "upload"
		check.Status, check.Score, check.Issues, check.Metrics = result.Status, result.Score, result.Issues, result.Metrics
		check.Sample = data
		check.SampleContentType = http.DetectContentType(data)
	} else {
		check.Source = "live"
		if s.media == nil || !s.media.Available() {
			writeError(w, http.StatusServiceUnavailable, "ffmpeg_unavailable", "ffmpeg is not available on this host; supply image_base64 instead")
			return
		}
		frame, grabErr := s.media.GrabFrame(r.Context(), camera.ID)
		if grabErr != nil {
			writeError(w, http.StatusConflict, "no_live_frame", "无法从直播流取帧："+grabErr.Error())
			return
		}
		result, analyzeErr := quality.AnalyzeBytes(frame)
		if analyzeErr != nil {
			writeError(w, http.StatusBadGateway, "bad_frame", "无法解析取到的帧："+analyzeErr.Error())
			return
		}
		check.Status, check.Score, check.Issues, check.Metrics = result.Status, result.Score, result.Issues, result.Metrics
		check.Sample = frame
		check.SampleContentType = "image/jpeg"
	}
	ticket, ticketCreated, stored := s.storeQualityCheck(w, r, camera, check)
	if !stored {
		return
	}
	response := map[string]any{"check": check}
	if ticketCreated {
		response["ticket"] = ticket
		response["ticket_created"] = true
	}
	writeJSON(w, http.StatusOK, response)
}

// decodeUploadedImage reuses the P60 vision base64 decoder.
func decodeUploadedImage(imageBase64 string) ([]byte, error) {
	return vision.DecodeBase64(imageBase64)
}

// handleListQualityChecks is GET /api/cameras/{id}/quality-checks.
func (s *Server) handleListQualityChecks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	cameraID := r.PathValue("id")
	visible, err := s.cameraVisible(r.Context(), userOf(r), cameraID)
	if err != nil {
		s.writeCameraError(w, err)
		return
	}
	if !visible {
		writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
		return
	}
	if _, cameraErr := s.store.GetCamera(r.Context(), cameraID); cameraErr != nil {
		s.writeCameraError(w, cameraErr)
		return
	}
	limit := 20
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, parseErr := parseIntBound(raw, 1, 200)
		if parseErr != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 200")
			return
		}
		limit = parsed
	}
	items, err := s.store.ListQualityChecks(r.Context(), store.QualityCheckFilter{CameraID: cameraID, Limit: limit})
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

// handleQualityCheckSample is GET /api/ops/quality/checks/{id}/sample.
func (s *Server) handleQualityCheckSample(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	check, found, err := s.store.GetQualityCheck(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "quality check not found")
		return
	}
	if visible, visErr := s.cameraVisible(r.Context(), userOf(r), check.CameraID); visErr == nil && !visible {
		writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
		return
	}
	if len(check.Sample) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "this check has no sample image")
		return
	}
	contentType := check.SampleContentType
	if contentType == "" || contentType == "application/octet-stream" {
		contentType = "image/jpeg"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(check.Sample)))
	w.Header().Set("Cache-Control", "private, max-age=30")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(check.Sample)
}

// handleRunDiagnostics is POST /api/ops/diagnostics/run: capture a live frame for
// each selected camera, analyse it, persist the check and auto-open tickets for
// failed checks. Cameras without a live stream produce a "no_frame" failure.
func (s *Server) handleRunDiagnostics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	var body struct {
		CameraIDs []string `json:"camera_ids"`
	}
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	cameras, allowed, err := s.scopedCameras(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if len(body.CameraIDs) > 0 {
		requested := make(map[string]bool, len(body.CameraIDs))
		for _, id := range body.CameraIDs {
			requested[strings.TrimSpace(id)] = true
		}
		for id := range requested {
			if allowed != nil && !allowed[id] {
				writeError(w, http.StatusForbidden, "out_of_scope", "camera is outside your assigned areas")
				return
			}
		}
		filtered := make([]model.Camera, 0, len(cameras))
		for _, camera := range cameras {
			if requested[camera.ID] {
				filtered = append(filtered, camera)
			}
		}
		cameras = filtered
	}
	now := time.Now().UTC()
	items := make([]map[string]any, 0, len(cameras))
	errorsList := make([]map[string]any, 0)
	counts := map[string]int{"checked": 0, "ok": 0, "warning": 0, "failed": 0, "tickets_created": 0}
	for _, camera := range cameras {
		check := model.QualityCheck{
			ID: newID("qc"), CameraID: camera.ID, CameraCode: camera.Code, Source: "live", CreatedAt: now,
			SampleContentType: "image/jpeg", HasSample: true,
		}
		var frame []byte
		if s.media == nil || !s.media.Available() {
			check.Status = "failed"
			check.Score = 0
			check.Issues = []quality.Issue{{Code: "no_frame", Severity: "failed", Message: "ffmpeg 不可用，无法从直播流取帧"}}
			check.HasSample = false
			check.SampleContentType = ""
		} else if grabbed, grabErr := s.media.GrabFrame(r.Context(), camera.ID); grabErr != nil {
			check.Status = "failed"
			check.Score = 0
			check.Issues = []quality.Issue{{Code: "no_frame", Severity: "failed", Message: "无法从直播流取帧：" + truncate(grabErr.Error(), 200)}}
			check.HasSample = false
			check.SampleContentType = ""
			errorsList = append(errorsList, map[string]any{"camera_id": camera.ID, "error": grabErr.Error()})
		} else {
			frame = grabbed
			result, analyzeErr := quality.AnalyzeBytes(frame)
			if analyzeErr != nil {
				check.Status = "failed"
				check.Score = 0
				check.Issues = []quality.Issue{{Code: "bad_frame", Severity: "failed", Message: "无法解析取到的帧：" + truncate(analyzeErr.Error(), 160)}}
				check.HasSample = false
				check.SampleContentType = ""
			} else {
				check.Status, check.Score, check.Issues, check.Metrics = result.Status, result.Score, result.Issues, result.Metrics
				check.Sample = frame
			}
		}
		counts["checked"]++
		counts[check.Status]++
		ticket, ticketCreated, stored := s.storeQualityCheck(w, r, camera, check)
		if !stored {
			return
		}
		item := map[string]any{"camera_id": camera.ID, "camera_code": camera.Code, "check_id": check.ID, "status": check.Status, "score": check.Score, "issues": check.Issues}
		if ticketCreated {
			counts["tickets_created"]++
			item["ticket_id"] = ticket.ID
		}
		items = append(items, item)
	}
	s.audit(r, "ops.diagnostics.run", "diagnostics", map[string]any{
		"checked": counts["checked"], "ok": counts["ok"], "warning": counts["warning"], "failed": counts["failed"],
		"tickets_created": counts["tickets_created"],
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"checked": counts["checked"], "ok": counts["ok"], "warning": counts["warning"], "failed": counts["failed"],
		"tickets_created": counts["tickets_created"], "items": items, "errors": errorsList, "generated_at": now,
	})
}

// ---- recording integrity ---------------------------------------------------

type recordingGap struct {
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Seconds float64   `json:"seconds"`
}

type recordingCameraIntegrity struct {
	CameraID        string         `json:"camera_id"`
	CameraCode      string         `json:"camera_code"`
	CameraName      string         `json:"camera_name,omitempty"`
	RecordEnabled   bool           `json:"record_enabled"`
	Segments        int            `json:"segments"`
	CoverageSeconds float64        `json:"coverage_seconds"`
	ExpectedSeconds float64        `json:"expected_seconds"`
	CoverageRate    float64        `json:"coverage_rate"`
	Gaps            []recordingGap `json:"gaps"`
	Status          string         `json:"status"` // ok | gap | no_data | disabled
}

type interval struct{ start, end time.Time }

func mergeIntervals(items []interval) []interval {
	if len(items) == 0 {
		return nil
	}
	sort.Slice(items, func(i, j int) bool { return items[i].start.Before(items[j].start) })
	merged := []interval{items[0]}
	for _, item := range items[1:] {
		last := &merged[len(merged)-1]
		if !item.start.After(last.end) {
			if item.end.After(last.end) {
				last.end = item.end
			}
			continue
		}
		merged = append(merged, item)
	}
	return merged
}

func integrityStatus(recordEnabled bool, segments int, coverageRate float64, gaps int) string {
	switch {
	case !recordEnabled && segments == 0:
		return "disabled"
	case segments == 0:
		return "no_data"
	case coverageRate >= 0.9 && gaps == 0:
		return "ok"
	default:
		return "gap"
	}
}

// computeRecordingIntegrity analyses recorded-segment coverage over the window:
// clips segments to [from,to], merges intervals, sums coverage and reports gaps
// longer than gapSeconds. Cameras with recording disabled and no segments are
// reported as "disabled" (not counted as failures).
func (s *Server) computeRecordingIntegrity(ctx context.Context, cameras []model.Camera, hours, gapSeconds int) (map[string]any, []recordingCameraIntegrity, error) {
	now := time.Now().UTC()
	from := now.Add(-time.Duration(hours) * time.Hour)
	expected := float64(hours * 3600)
	gapThreshold := time.Duration(gapSeconds) * time.Second
	results := make([]recordingCameraIntegrity, 0, len(cameras))
	totals := map[string]any{"cameras": len(cameras), "enabled": 0, "ok": 0, "gap": 0, "no_data": 0, "disabled": 0, "segments": 0, "gaps": 0, "coverage_seconds": 0.0, "expected_seconds": 0.0, "coverage_rate": 0.0}
	enabledExpected := 0.0
	enabledCovered := 0.0
	for _, camera := range cameras {
		client := recordingCameraIntegrity{
			CameraID: camera.ID, CameraCode: camera.Code, CameraName: camera.Name,
			RecordEnabled: camera.RecordEnabled, ExpectedSeconds: expected, Gaps: []recordingGap{},
		}
		segments, err := s.store.ListRecordingSegments(ctx, store.RecordingFilter{CameraID: camera.ID, From: from, To: now, Limit: 5000})
		if err != nil {
			return nil, nil, err
		}
		client.Segments = len(segments)
		if !camera.RecordEnabled && len(segments) == 0 {
			// Recording is disabled and there is no history: nothing is required,
			// so report "disabled" without a full-window gap.
			client.Status = "disabled"
			client.ExpectedSeconds = 0
			client.CoverageSeconds = 0
			client.CoverageRate = 0
			client.Gaps = []recordingGap{}
			results = append(results, client)
			totals[client.Status] = totals[client.Status].(int) + 1
			continue
		}
		intervals := make([]interval, 0, len(segments))
		for _, segment := range segments {
			start, end := segment.StartedAt, segment.EndedAt
			if start.Before(from) {
				start = from
			}
			if end.After(now) {
				end = now
			}
			if end.After(start) {
				intervals = append(intervals, interval{start: start, end: end})
			}
		}
		merged := mergeIntervals(intervals)
		covered := 0.0
		for _, item := range merged {
			covered += item.end.Sub(item.start).Seconds()
		}
		client.CoverageSeconds = math.Round(covered*100) / 100
		client.CoverageRate = math.Round(covered/expected*10000) / 10000
		// Gaps: complement of merged intervals within [from, now].
		cursor := from
		for _, item := range merged {
			if item.start.Sub(cursor) > gapThreshold {
				client.Gaps = append(client.Gaps, recordingGap{From: cursor, To: item.start, Seconds: math.Round(item.start.Sub(cursor).Seconds()*100) / 100})
			}
			if item.end.After(cursor) {
				cursor = item.end
			}
		}
		if now.Sub(cursor) > gapThreshold {
			client.Gaps = append(client.Gaps, recordingGap{From: cursor, To: now, Seconds: math.Round(now.Sub(cursor).Seconds()*100) / 100})
		}
		if len(client.Gaps) > 20 {
			client.Gaps = client.Gaps[:20]
		}
		client.Status = integrityStatus(camera.RecordEnabled, len(segments), client.CoverageRate, len(client.Gaps))
		results = append(results, client)
		totals["segments"] = totals["segments"].(int) + len(segments)
		totals["gaps"] = totals["gaps"].(int) + len(client.Gaps)
		totals[client.Status] = totals[client.Status].(int) + 1
		if camera.RecordEnabled {
			totals["enabled"] = totals["enabled"].(int) + 1
			enabledExpected += expected
			enabledCovered += covered
		}
	}
	totals["coverage_seconds"] = math.Round(enabledCovered*100) / 100
	totals["expected_seconds"] = enabledExpected
	if enabledExpected > 0 {
		totals["coverage_rate"] = math.Round(enabledCovered/enabledExpected*10000) / 10000
	}
	sort.Slice(results, func(i, j int) bool { return results[i].CameraID < results[j].CameraID })
	return map[string]any{
		"from": from, "to": now, "hours": hours, "gap_seconds": gapSeconds,
		"cameras": results, "totals": totals,
	}, results, nil
}

func parseHoursAndGap(r *http.Request) (int, int, string) {
	hours := 24
	if raw := strings.TrimSpace(r.URL.Query().Get("hours")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 720)
		if err != nil {
			return 0, 0, "hours must be between 1 and 720"
		}
		hours = parsed
	}
	gapSeconds := 90
	if raw := strings.TrimSpace(r.URL.Query().Get("gap_seconds")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 3600)
		if err != nil {
			return 0, 0, "gap_seconds must be between 1 and 3600"
		}
		gapSeconds = parsed
	}
	return hours, gapSeconds, ""
}

// handleRecordingIntegrity is GET /api/ops/recording-integrity?hours=24&gap_seconds=90.
func (s *Server) handleRecordingIntegrity(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	hours, gapSeconds, message := parseHoursAndGap(r)
	if message != "" {
		writeError(w, http.StatusBadRequest, "bad_request", message)
		return
	}
	cameras, _, err := s.scopedCameras(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	response, _, err := s.computeRecordingIntegrity(r.Context(), cameras, hours, gapSeconds)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, response)
}

// handleRecordingIntegrityCheck is POST /api/ops/recording-integrity/check:
// runs the integrity analysis and opens (deduplicated) tickets for cameras with
// gaps / no data.
func (s *Server) handleRecordingIntegrityCheck(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermCameraWrite); !ok {
		return
	}
	var body struct {
		Hours      int `json:"hours"`
		GapSeconds int `json:"gap_seconds"`
	}
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	if body.Hours <= 0 {
		body.Hours = 24
	}
	if body.Hours > 720 {
		writeError(w, http.StatusBadRequest, "bad_request", "hours must be between 1 and 720")
		return
	}
	if body.GapSeconds <= 0 {
		body.GapSeconds = 90
	}
	if body.GapSeconds > 3600 {
		writeError(w, http.StatusBadRequest, "bad_request", "gap_seconds must be between 1 and 3600")
		return
	}
	cameras, _, err := s.scopedCameras(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	response, integrity, err := s.computeRecordingIntegrity(r.Context(), cameras, body.Hours, body.GapSeconds)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	byCamera := make(map[string]model.Camera, len(cameras))
	for _, camera := range cameras {
		byCamera[camera.ID] = camera
	}
	actor := userOf(r).Username
	created := make([]model.DeviceTicket, 0)
	for _, item := range integrity {
		if item.Status != "gap" && item.Status != "no_data" {
			continue
		}
		camera, ok := byCamera[item.CameraID]
		if !ok {
			continue
		}
		title := fmt.Sprintf("[录像完整性] %s 近 %d 小时覆盖率 %.1f%%", camera.Code, body.Hours, item.CoverageRate*100)
		description := fmt.Sprintf("录像段 %d 个，覆盖 %.0f 秒 / 期望 %.0f 秒（%.1f%%），缺口 %d 处；每个缺口阈值 %d 秒。",
			item.Segments, item.CoverageSeconds, item.ExpectedSeconds, item.CoverageRate*100, len(item.Gaps), body.GapSeconds)
		if len(item.Gaps) > 0 {
			description += fmt.Sprintf(" 最大缺口 %.0f 秒（%s ~ %s）。", item.Gaps[0].Seconds,
				item.Gaps[0].From.Format(time.RFC3339), item.Gaps[0].To.Format(time.RFC3339))
		}
		severity := "warning"
		if item.Status == "no_data" || item.CoverageRate < 0.5 {
			severity = "critical"
		}
		ticket, wasCreated, ticketErr := s.ensureDeviceTicket(r.Context(), camera, "recording", severity, title, description, "recording-integrity:"+camera.ID, actor)
		if ticketErr == nil && wasCreated {
			created = append(created, ticket)
			s.audit(r, "ops.ticket.create", ticket.ID, map[string]any{"camera_id": camera.ID, "category": "recording", "auto": true})
		}
	}
	s.audit(r, "ops.recording.check", "recording-integrity", map[string]any{"hours": body.Hours, "tickets_created": len(created)})
	response["tickets_created"] = len(created)
	response["tickets"] = created
	writeJSON(w, http.StatusOK, response)
}

// ---- ops overview ----------------------------------------------------------

// handleOpsOverview is GET /api/ops/overview?days=7 — the device-operations
// dashboard: online rate by area and camera type, latest quality status,
// recording coverage, maintenance due items and open device tickets.
func (s *Server) handleOpsOverview(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	days := 7
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 90)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "days must be between 1 and 90")
			return
		}
		days = parsed
	}
	cameras, allowed, err := s.scopedCameras(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	areas, _ := s.store.ListAreas(r.Context())
	areaNames := make(map[string]string, len(areas))
	for _, area := range areas {
		areaNames[area.ID] = area.Name
	}
	profiles, _ := s.store.ListCameraMaintenance(r.Context())
	maintByCamera := make(map[string]model.CameraMaintenance, len(profiles))
	for _, profile := range profiles {
		maintByCamera[profile.CameraID] = profile
	}
	checks, _ := s.store.ListQualityChecks(r.Context(), store.QualityCheckFilter{Limit: 200})
	latestCheck := make(map[string]model.QualityCheck)
	for _, check := range checks {
		if _, seen := latestCheck[check.CameraID]; seen {
			continue
		}
		if allowed != nil && !allowed[check.CameraID] {
			continue
		}
		latestCheck[check.CameraID] = check
	}
	ticketFilter := store.DeviceTicketFilter{Limit: 500}
	if allowed != nil {
		visibleIDs := make([]string, 0, len(allowed))
		for id := range allowed {
			visibleIDs = append(visibleIDs, id)
		}
		ticketFilter.CameraIDs = visibleIDs
	}
	tickets, _ := s.store.ListDeviceTickets(r.Context(), ticketFilter)
	ticketByCamera := make(map[string]map[string]int)
	ticketCounts := map[string]int{"open": 0, "in_progress": 0, "resolved": 0, "closed": 0, "total": 0, "critical_open": 0}
	ticketCategory := map[string]int{}
	for _, ticket := range tickets {
		ticketCounts["total"]++
		ticketCounts[ticket.Status]++
		if (ticket.Status == "open" || ticket.Status == "in_progress") && ticket.Severity == "critical" {
			ticketCounts["critical_open"]++
		}
		if ticket.Status == "open" || ticket.Status == "in_progress" {
			ticketCategory[ticket.Category]++
			if ticketByCamera[ticket.CameraID] == nil {
				ticketByCamera[ticket.CameraID] = map[string]int{}
			}
			ticketByCamera[ticket.CameraID]["open"]++
		}
	}

	recording, _, recErr := s.computeRecordingIntegrity(r.Context(), cameras, days*24, 90)
	recByCamera := make(map[string]recordingCameraIntegrity)
	if recErr == nil {
		if list, ok := recording["cameras"].([]recordingCameraIntegrity); ok {
			for _, item := range list {
				recByCamera[item.CameraID] = item
			}
		}
	}

	now := time.Now().UTC()
	byArea := map[string]map[string]any{}
	byType := map[string]map[string]any{}
	qualityCounts := map[string]int{"ok": 0, "warning": 0, "failed": 0, "checked": 0}
	maintenanceSummary := map[string]int{"warranty_expired": 0, "warranty_due_soon": 0, "maintenance_overdue": 0, "maintenance_due_soon": 0}
	var lastCheckAt *time.Time
	cameraRows := make([]map[string]any, 0, len(cameras))
	onlineCount, offlineCount, degradedCount := 0, 0, 0
	for _, camera := range cameras {
		status := camera.Status
		switch status {
		case "online":
			onlineCount++
		case "offline":
			offlineCount++
		case "degraded":
			degradedCount++
		}
		areaKey := camera.AreaID
		if byArea[areaKey] == nil {
			byArea[areaKey] = map[string]any{
				"area_id": areaKey, "area_name": areaNames[areaKey], "total": 0, "online": 0, "offline": 0, "degraded": 0,
				"quality_failed": 0,
			}
		}
		areaRow := byArea[areaKey]
		areaRow["total"] = areaRow["total"].(int) + 1
		areaRow[status] = areaRow[status].(int) + 1
		profile, hasProfile := maintByCamera[camera.ID]
		if !hasProfile {
			profile = defaultMaintenance(camera.ID)
		}
		cameraType := profile.CameraType
		if cameraType == "" {
			cameraType = "fixed"
		}
		if byType[cameraType] == nil {
			byType[cameraType] = map[string]any{"camera_type": cameraType, "total": 0, "online": 0, "online_rate": 0.0}
		}
		typeRow := byType[cameraType]
		typeRow["total"] = typeRow["total"].(int) + 1
		if status == "online" {
			typeRow["online"] = typeRow["online"].(int) + 1
		}
		computed := computeMaintenance(profile, now)
		switch computed.WarrantyStatus {
		case "expired":
			maintenanceSummary["warranty_expired"]++
		case "due_soon":
			maintenanceSummary["warranty_due_soon"]++
		}
		switch computed.MaintenanceStatus {
		case "overdue":
			maintenanceSummary["maintenance_overdue"]++
		case "due_soon":
			maintenanceSummary["maintenance_due_soon"]++
		}
		var qualityRow map[string]any
		if check, ok := latestCheck[camera.ID]; ok {
			qualityCounts["checked"]++
			qualityCounts[check.Status]++
			if lastCheckAt == nil || check.CreatedAt.After(*lastCheckAt) {
				stamp := check.CreatedAt
				lastCheckAt = &stamp
			}
			issueCodes := make([]string, 0, len(check.Issues))
			for _, issue := range check.Issues {
				issueCodes = append(issueCodes, issue.Code)
			}
			qualityRow = map[string]any{"check_id": check.ID, "status": check.Status, "score": check.Score, "created_at": check.CreatedAt, "issues": issueCodes}
			if check.Status == "failed" {
				areaRow["quality_failed"] = areaRow["quality_failed"].(int) + 1
			}
		}
		recItem := recByCamera[camera.ID]
		openTickets := 0
		if items := ticketByCamera[camera.ID]; items != nil {
			openTickets = items["open"]
		}
		cameraRows = append(cameraRows, map[string]any{
			"camera_id": camera.ID, "code": camera.Code, "name": camera.Name, "area_id": camera.AreaID,
			"area_name": areaNames[camera.AreaID], "status": camera.Status, "camera_type": cameraType,
			"source_protocol": camera.SourceProtocol, "record_enabled": camera.RecordEnabled,
			"latest_quality": qualityRow, "recording_status": recItem.Status, "recording_coverage_rate": recItem.CoverageRate,
			"maintenance_status": computed.MaintenanceStatus, "warranty_status": computed.WarrantyStatus,
			"open_tickets": openTickets,
		})
	}
	areaRows := make([]map[string]any, 0, len(byArea))
	for _, row := range byArea {
		total := row["total"].(int)
		online := row["online"].(int)
		rate := 0.0
		if total > 0 {
			rate = math.Round(float64(online)/float64(total)*10000) / 10000
		}
		row["online_rate"] = rate
		areaRows = append(areaRows, row)
	}
	sort.Slice(areaRows, func(i, j int) bool { return areaRows[i]["area_id"].(string) < areaRows[j]["area_id"].(string) })
	typeRows := make([]map[string]any, 0, len(byType))
	for _, row := range byType {
		total := row["total"].(int)
		online := row["online"].(int)
		rate := 0.0
		if total > 0 {
			rate = math.Round(float64(online)/float64(total)*10000) / 10000
		}
		row["online_rate"] = rate
		typeRows = append(typeRows, row)
	}
	sort.Slice(typeRows, func(i, j int) bool { return typeRows[i]["camera_type"].(string) < typeRows[j]["camera_type"].(string) })
	onlineRate := 0.0
	if len(cameras) > 0 {
		onlineRate = math.Round(float64(onlineCount)/float64(len(cameras))*10000) / 10000
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"generated_at": now, "days": days,
		"cameras": map[string]any{
			"total": len(cameras), "online": onlineCount, "offline": offlineCount, "degraded": degradedCount,
			"online_rate": onlineRate,
		},
		"by_area": areaRows, "by_type": typeRows,
		"quality": map[string]any{
			"checked": qualityCounts["checked"], "ok": qualityCounts["ok"], "warning": qualityCounts["warning"],
			"failed": qualityCounts["failed"], "last_check_at": lastCheckAt,
		},
		"recording":   recording["totals"],
		"maintenance": maintenanceSummary,
		"tickets": map[string]any{
			"open": ticketCounts["open"], "in_progress": ticketCounts["in_progress"], "resolved": ticketCounts["resolved"],
			"closed": ticketCounts["closed"], "total": ticketCounts["total"], "critical_open": ticketCounts["critical_open"],
			"by_category": ticketCategory,
		},
		"camera_items": cameraRows,
	})
}
