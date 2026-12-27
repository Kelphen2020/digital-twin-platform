// Package store defines persistence for the API. The in-memory implementation
// is used when DATABASE_URL is empty (smoke tests, laptop demo); the PostgreSQL
// implementation is used by docker compose and production.
//
// P27.0 adds multi-tenancy: every tenant-scoped entity lives behind the tenant
// carried by the request context (store.WithTenant / store.TenantFrom). The
// "default" tenant keeps the pre-P27 behaviour, so old clients keep working.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/quality"
)

// ErrNotFound is the canonical not-found sentinel, aliased to model so that
// store implementations and API handlers can compare with errors.Is.
var ErrNotFound = model.ErrNotFound

// ErrConflict is the canonical conflict sentinel shared with model.
var ErrConflict = model.ErrConflict

// IsNotFound reports whether err is a not-found error from any Store
// implementation (memory or PostgreSQL).
func IsNotFound(err error) bool { return errors.Is(err, model.ErrNotFound) }

// IsConflict reports whether err is a uniqueness/conflict error.
func IsConflict(err error) bool { return errors.Is(err, model.ErrConflict) }

// Store is the persistence seam. Every method is safe for concurrent use.
type Store interface {
	CreateTenant(ctx context.Context, tenant model.Tenant) error
	GetTenant(ctx context.Context, id string) (model.Tenant, bool, error)
	ListTenants(ctx context.Context) ([]model.Tenant, error)
	UpdateTenant(ctx context.Context, tenant model.Tenant) error
	DeleteTenant(ctx context.Context, id string) (map[string]int, error)

	CreateExportJob(ctx context.Context, job model.ExportJob) error
	UpdateExportJob(ctx context.Context, job model.ExportJob) error
	GetExportJob(ctx context.Context, id string) (model.ExportJob, bool, error)
	ListExportJobs(ctx context.Context, tenantID string, limit int) ([]model.ExportJob, error)
	DeleteExportJob(ctx context.Context, id string) error
	// ClaimExportJob atomically moves a pending job to running for this owner.
	// It returns false when another replica already owns the job (P38.0).
	ClaimExportJob(ctx context.Context, id, owner string) (bool, error)
	PurgeExportJobs(ctx context.Context, tenantID string, before time.Time, keep int) ([]string, error)

	ListAreas(ctx context.Context) ([]model.Area, error)
	CreateArea(ctx context.Context, area model.Area) error
	ListCameras(ctx context.Context) ([]model.Camera, error)
	CreateCamera(ctx context.Context, camera model.Camera) error
	GetCamera(ctx context.Context, id string) (model.Camera, error)
	GetCameraByCode(ctx context.Context, code string) (model.Camera, error)
	UpdateCamera(ctx context.Context, id string, patch model.CameraPatch) (model.Camera, error)
	SetCameraCalibration(ctx context.Context, id string, calibration *model.Calibration) (model.Camera, error)
	ListEvents(ctx context.Context, filter model.EventFilter) ([]model.Event, error)
	GetEvent(ctx context.Context, id string) (model.Event, error)
	CreateEvents(ctx context.Context, events []model.Event) error
	AckEvent(ctx context.Context, id string) (model.Event, error)
	CloseEvent(ctx context.Context, id string) (model.Event, error)
	ReviewEvent(ctx context.Context, id string) (model.Event, error)
	MarkEventFalsePositive(ctx context.Context, id string) (model.Event, error)
	AddEventFeedback(ctx context.Context, feedback model.EventFeedback) error
	ListEventFeedback(ctx context.Context, filter FeedbackFilter) ([]model.EventFeedback, error)
	EventVerdictStats(ctx context.Context, from, to time.Time) ([]model.VerdictStat, error)
	CreateEventAction(ctx context.Context, action model.EventAction) error
	ListEventActions(ctx context.Context, eventID string) ([]model.EventAction, error)
	CreateTrackPoints(ctx context.Context, points []model.TrackPoint) error
	ListTrackPoints(ctx context.Context, filter model.TrackFilter) ([]model.TrackPoint, error)
	AddAudit(ctx context.Context, entry model.AuditEntry) error
	ListAudit(ctx context.Context, filter model.AuditFilter) ([]model.AuditEntry, error)
	PurgeAuditBefore(ctx context.Context, before time.Time) (int64, error)
	CreateScreenTrace(ctx context.Context, trace model.ScreenTrace) error
	GetScreenTrace(ctx context.Context, code string) (model.ScreenTrace, bool, error)
	CreateEventVLMReview(ctx context.Context, review model.EventVLMReview) error
	ListEventVLMReviews(ctx context.Context, eventID string, limit int) ([]model.EventVLMReview, error)
	CreateSceneAsset(ctx context.Context, asset model.SceneAsset) error
	GetSceneAsset(ctx context.Context, id string) (model.SceneAsset, bool, error)
	ListSceneAssets(ctx context.Context) ([]model.SceneAsset, error)
	UpdateSceneAsset(ctx context.Context, asset model.SceneAsset) (bool, error)
	DeleteSceneAsset(ctx context.Context, id string) (bool, error)
	GetCameraRules(ctx context.Context, cameraID string) (model.CameraRules, error)
	SetCameraRules(ctx context.Context, rules model.CameraRules) (model.CameraRules, error)
	FindOpenOrderForEvent(ctx context.Context, eventID string) (model.Order, bool, error)
	CreateOrder(ctx context.Context, order model.Order) error
	GetOrder(ctx context.Context, id string) (model.Order, error)
	UpdateOrder(ctx context.Context, id string, update model.OrderUpdate) (model.Order, error)
	ListOrders(ctx context.Context, filter model.OrderFilter) ([]model.Order, error)
	GetSetting(ctx context.Context, key string) ([]byte, bool, error)
	SetSetting(ctx context.Context, key string, value []byte) error
	CreateNotificationLog(ctx context.Context, entry model.NotificationLog) error
	ListNotificationLog(ctx context.Context, limit int) ([]model.NotificationLog, error)
	EscalateStale(ctx context.Context, before time.Time, severities []string) ([]model.Event, error)
	ReEscalateStale(ctx context.Context, before time.Time, severities []string) ([]model.Event, error)
	CreatePatrolRoute(ctx context.Context, route model.PatrolRoute) error
	GetPatrolRoute(ctx context.Context, id string) (model.PatrolRoute, bool, error)
	ListPatrolRoutes(ctx context.Context) ([]model.PatrolRoute, error)
	UpdatePatrolRoute(ctx context.Context, route model.PatrolRoute) error
	DeletePatrolRoute(ctx context.Context, id string) error
	CreatePatrolSchedule(ctx context.Context, schedule model.PatrolSchedule) error
	GetPatrolSchedule(ctx context.Context, id string) (model.PatrolSchedule, bool, error)
	ListPatrolSchedules(ctx context.Context) ([]model.PatrolSchedule, error)
	UpdatePatrolSchedule(ctx context.Context, schedule model.PatrolSchedule) error
	DeletePatrolSchedule(ctx context.Context, id string) error
	CreatePatrolExecution(ctx context.Context, execution model.PatrolExecution) error
	GetPatrolExecution(ctx context.Context, id string) (model.PatrolExecution, bool, error)
	ListPatrolExecutions(ctx context.Context, filter model.PatrolExecutionFilter) ([]model.PatrolExecution, error)
	UpdatePatrolExecution(ctx context.Context, execution model.PatrolExecution) error
	DeletePatrolExecutions(ctx context.Context, before time.Time, statuses []string) (int, error)
	CreateRefreshToken(ctx context.Context, token model.RefreshToken) error
	GetRefreshTokenByHash(ctx context.Context, tokenHash string) (model.RefreshToken, bool, error)
	RevokeRefreshToken(ctx context.Context, id string) error
	RevokeUserRefreshTokens(ctx context.Context, userID string) error
	ListUserRefreshTokens(ctx context.Context, userID string) ([]model.RefreshToken, error)
	GetUserAccountByUsername(ctx context.Context, username string) (model.UserAccount, bool, error)
	GetUserAccountByID(ctx context.Context, id string) (model.UserAccount, bool, error)
	ListUserAccounts(ctx context.Context) ([]model.UserAccount, error)
	CreateUserAccount(ctx context.Context, account model.UserAccount) error
	UpdateUserAccount(ctx context.Context, account model.UserAccount) error
	DeleteUserAccount(ctx context.Context, id string) error
	CreateDutyGroup(ctx context.Context, group model.DutyGroup) error
	GetDutyGroup(ctx context.Context, id string) (model.DutyGroup, error)
	ListDutyGroups(ctx context.Context) ([]model.DutyGroup, error)
	UpdateDutyGroup(ctx context.Context, id string, group model.DutyGroup) (model.DutyGroup, error)
	DeleteDutyGroup(ctx context.Context, id string) error
	Stats(ctx context.Context, from, to time.Time, cameraIDs []string) (model.StatsSummary, error)
	// EventHistogram buckets the tenant's events into fixed-size windows (P42.0).
	EventHistogram(ctx context.Context, from, to time.Time, bucket time.Duration) ([]model.HourStat, error)
	// ExportEvents streams the tenant's events in a window as JSON lines, and
	// PurgeEventsBefore deletes them. Together they implement archival (P51.0).
	ExportEvents(ctx context.Context, tenantID string, from, to time.Time, write func([]byte) error) (int64, error)
	PurgeEventsBefore(ctx context.Context, tenantID string, before time.Time) (int64, error)
	// ImportEvents restores previously archived events, skipping rows whose
	// (id, occurred_at) already exists (P52.0).
	ImportEvents(ctx context.Context, tenantID string, events []model.Event) (imported, skipped int64, err error)
	// Recording segments: indexed MP4 files for playback/replay (P55.0).
	ListRecordingSegments(ctx context.Context, filter RecordingFilter) ([]model.RecordingSegment, error)
	AddRecordingSegment(ctx context.Context, segment model.RecordingSegment) (bool, error)
	DeleteRecordingSegment(ctx context.Context, id string) (bool, error)
	DeleteRecordingSegmentsBefore(ctx context.Context, before time.Time) ([]model.RecordingSegment, error)
	// P63.0 OAuth2 clients/tokens + outbound integration adapters.
	CreateOAuthClient(ctx context.Context, client model.OAuthClient) error
	GetOAuthClient(ctx context.Context, id string) (model.OAuthClient, bool, error)
	GetOAuthClientByClientID(ctx context.Context, clientID string) (model.OAuthClient, bool, error)
	ListOAuthClients(ctx context.Context) ([]model.OAuthClient, error)
	UpdateOAuthClient(ctx context.Context, client model.OAuthClient) (bool, error)
	UpdateOAuthClientSecret(ctx context.Context, id, secretHash, secretPrefix string, updatedAt time.Time) (bool, error)
	DeleteOAuthClient(ctx context.Context, id string) (bool, error)
	CreateOAuthAccessToken(ctx context.Context, token model.OAuthAccessToken) error
	GetOAuthAccessTokenByHash(ctx context.Context, tokenHash string) (model.OAuthAccessToken, bool, error)
	RevokeOAuthClientTokens(ctx context.Context, clientRef string) (int64, error)
	CreateIntegrationAdapter(ctx context.Context, adapter model.IntegrationAdapter) error
	GetIntegrationAdapter(ctx context.Context, id string) (model.IntegrationAdapter, bool, error)
	ListIntegrationAdapters(ctx context.Context) ([]model.IntegrationAdapter, error)
	UpdateIntegrationAdapter(ctx context.Context, adapter model.IntegrationAdapter) (bool, error)
	DeleteIntegrationAdapter(ctx context.Context, id string) (bool, error)
	CreateIntegrationDelivery(ctx context.Context, delivery model.IntegrationDelivery) error
	ListIntegrationDeliveries(ctx context.Context, filter IntegrationDeliveryFilter) ([]model.IntegrationDelivery, error)
	// P62.0 reports: persisted weekly/monthly report runs.
	CreateReportRun(ctx context.Context, run model.ReportRun) error
	ListReportRuns(ctx context.Context, limit int) ([]model.ReportRun, error)
	GetReportRun(ctx context.Context, id string) (model.ReportRun, bool, error)
	// P61.0 device operations: maintenance, quality checks, device tickets.
	GetCameraMaintenance(ctx context.Context, cameraID string) (model.CameraMaintenance, bool, error)
	ListCameraMaintenance(ctx context.Context) ([]model.CameraMaintenance, error)
	UpsertCameraMaintenance(ctx context.Context, maintenance model.CameraMaintenance) error
	CreateQualityCheck(ctx context.Context, check model.QualityCheck) error
	ListQualityChecks(ctx context.Context, filter QualityCheckFilter) ([]model.QualityCheck, error)
	GetQualityCheck(ctx context.Context, id string) (model.QualityCheck, bool, error)
	CreateDeviceTicket(ctx context.Context, ticket model.DeviceTicket) error
	GetDeviceTicket(ctx context.Context, id string) (model.DeviceTicket, bool, error)
	ListDeviceTickets(ctx context.Context, filter DeviceTicketFilter) ([]model.DeviceTicket, error)
	UpdateDeviceTicket(ctx context.Context, ticket model.DeviceTicket) (bool, error)
	// P60.0 search: structured event search, snapshots, descriptors.
	SearchEvents(ctx context.Context, filter EventSearchFilter) ([]model.Event, int, error)
	UpsertEventSnapshot(ctx context.Context, snapshot model.EventSnapshot) error
	GetEventSnapshot(ctx context.Context, eventID string) (model.EventSnapshot, bool, error)
	ListEventSnapshots(ctx context.Context) ([]model.EventSnapshot, error)
	// Alarm linkage playbooks (P59.0).
	ListPlaybooks(ctx context.Context) ([]model.Playbook, error)
	GetPlaybook(ctx context.Context, id string) (model.Playbook, bool, error)
	CreatePlaybook(ctx context.Context, playbook model.Playbook) error
	UpdatePlaybook(ctx context.Context, playbook model.Playbook) (bool, error)
	DeletePlaybook(ctx context.Context, id string) (bool, error)
	CreatePlaybookRun(ctx context.Context, run model.PlaybookRun) error
	GetPlaybookRun(ctx context.Context, id string) (model.PlaybookRun, bool, error)
	ListPlaybookRuns(ctx context.Context, filter PlaybookRunFilter) ([]model.PlaybookRun, error)
	// ONVIF / GB28181 adapter metadata (P56.0).
	SaveOnvifDevice(ctx context.Context, device model.OnvifDevice) error
	GetOnvifDevice(ctx context.Context, cameraID string) (model.OnvifDevice, bool, error)
	DeleteOnvifDevice(ctx context.Context, cameraID string) (bool, error)
	ListGB28181Devices(ctx context.Context) ([]model.GB28181Device, error)
	SaveGB28181Device(ctx context.Context, device model.GB28181Device) error
	DeleteGB28181Device(ctx context.Context, id string) (bool, error)
	// Video-wall presets: saved split-screen layouts and rotation tours (P54.0).
	ListVideoWallPresets(ctx context.Context) ([]model.VideoWallPreset, error)
	GetVideoWallPreset(ctx context.Context, id string) (model.VideoWallPreset, bool, error)
	CreateVideoWallPreset(ctx context.Context, preset model.VideoWallPreset) error
	UpdateVideoWallPreset(ctx context.Context, preset model.VideoWallPreset) (bool, error)
	DeleteVideoWallPreset(ctx context.Context, id string) (bool, error)
	// EventSeverityCounts returns the severity breakdown and total for a window
	// with a single aggregate query (P43.0).
	EventSeverityCounts(ctx context.Context, from, to time.Time) (map[string]int64, int64, error)
	Counts(ctx context.Context) (model.Counts, error)
}

// memoryState holds the per-tenant dataset. duty_groups and track_points stay
// global for now (docs/API_P27.md §3) and live on Memory directly.
type memoryState struct {
	cameras       map[string]*model.Camera
	order         []string
	areas         []model.Area
	events        []model.Event
	rules         map[string]model.CameraRules
	orders        []model.Order
	settings      map[string][]byte
	logs          []model.NotificationLog
	users         map[string]model.UserAccount
	usernames     map[string]string
	refresh       map[string]model.RefreshToken
	refreshByHash map[string]string
	patrols       map[string]model.PatrolRoute
	schedules     map[string]model.PatrolSchedule
	executions    map[string]model.PatrolExecution
	actions       map[string][]model.EventAction
	audit         []model.AuditEntry
	duty          []model.DutyGroup
	tracks        []model.TrackPoint
	videoWalls    map[string]model.VideoWallPreset
	recordings    map[string]model.RecordingSegment
	onvifDevices  map[string]model.OnvifDevice
	gbDevices     map[string]model.GB28181Device
	feedback      []model.EventFeedback
	playbooks     map[string]model.Playbook
	playbookRuns  []model.PlaybookRun
	snapshots     map[string]model.EventSnapshot
	maintenance   map[string]model.CameraMaintenance
	qualityChecks []model.QualityCheck
	deviceTickets []model.DeviceTicket
	reportRuns    []model.ReportRun
	oauthClients  map[string]model.OAuthClient
	oauthTokens   map[string]model.OAuthAccessToken
	adapters      map[string]model.IntegrationAdapter
	deliveries    []model.IntegrationDelivery
	screenTraces  map[string]model.ScreenTrace
	vlmReviews    []model.EventVLMReview
	sceneAssets   map[string]model.SceneAsset
}

// Memory is the in-memory Store used without a database.
type Memory struct {
	mu     sync.RWMutex
	states map[string]*memoryState
	// tenant metadata (P27)
	tenants map[string]model.Tenant

	maxEvents int
	maxTracks int
	maxAudit  int
	// export jobs are stored per tenant and survive only in this process (P33)
	exportJobs map[string]model.ExportJob
}

// NewMemory creates an empty in-memory store with the seeded default tenant.
func NewMemory(maxEvents int) *Memory {
	if maxEvents < 100 {
		maxEvents = 100
	}
	m := &Memory{
		states:     make(map[string]*memoryState),
		tenants:    make(map[string]model.Tenant),
		maxEvents:  maxEvents,
		maxTracks:  50000,
		maxAudit:   5000,
		exportJobs: make(map[string]model.ExportJob),
	}
	m.states[model.DefaultTenantID] = newMemoryState()
	now := time.Now().UTC()
	m.tenants[model.DefaultTenantID] = model.Tenant{
		ID: model.DefaultTenantID, Name: "默认园区", Active: true,
		CreatedAt: now, UpdatedAt: now,
	}
	return m
}

func newMemoryState() *memoryState {
	return &memoryState{
		cameras:       make(map[string]*model.Camera),
		actions:       make(map[string][]model.EventAction),
		rules:         make(map[string]model.CameraRules),
		settings:      make(map[string][]byte),
		users:         make(map[string]model.UserAccount),
		usernames:     make(map[string]string),
		refresh:       make(map[string]model.RefreshToken),
		refreshByHash: make(map[string]string),
		patrols:       make(map[string]model.PatrolRoute),
		schedules:     make(map[string]model.PatrolSchedule),
		executions:    make(map[string]model.PatrolExecution),
		videoWalls:    make(map[string]model.VideoWallPreset),
		recordings:    make(map[string]model.RecordingSegment),
		onvifDevices:  make(map[string]model.OnvifDevice),
		gbDevices:     make(map[string]model.GB28181Device),
		oauthClients:  make(map[string]model.OAuthClient),
		oauthTokens:   make(map[string]model.OAuthAccessToken),
		adapters:      make(map[string]model.IntegrationAdapter),
		screenTraces:  make(map[string]model.ScreenTrace),
		sceneAssets:   make(map[string]model.SceneAsset),
		playbooks:     make(map[string]model.Playbook),
		snapshots:     make(map[string]model.EventSnapshot),
		maintenance:   make(map[string]model.CameraMaintenance),
	}
}

// stateLocked returns the dataset for the context tenant. Callers must hold at
// least the read lock; create must only be true under the write lock.
func (m *Memory) stateLocked(tenantID string, create bool) *memoryState {
	if state, ok := m.states[tenantID]; ok {
		return state
	}
	if !create {
		return nil
	}
	state := newMemoryState()
	m.states[tenantID] = state
	return state
}

func (m *Memory) state(ctx context.Context, create bool) *memoryState {
	return m.stateLocked(tenantOf(ctx), create)
}

// ---- tenants (P27.0) ------------------------------------------------------

func (m *Memory) CreateTenant(_ context.Context, tenant model.Tenant) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.tenants[tenant.ID]; exists {
		return model.ErrConflict
	}
	m.tenants[tenant.ID] = tenant
	m.stateLocked(tenant.ID, true)
	return nil
}

func (m *Memory) GetTenant(_ context.Context, id string) (model.Tenant, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	tenant, ok := m.tenants[id]
	return tenant, ok, nil
}

func (m *Memory) ListTenants(_ context.Context) ([]model.Tenant, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]model.Tenant, 0, len(m.tenants))
	for _, tenant := range m.tenants {
		out = append(out, tenant)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (m *Memory) UpdateTenant(_ context.Context, tenant model.Tenant) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.tenants[tenant.ID]; !exists {
		return model.ErrNotFound
	}
	m.tenants[tenant.ID] = tenant
	return nil
}

// ErrProtectedTenant is returned when an operation targets the implicit
// default tenant (which may not be archived or deleted).
var ErrProtectedTenant = errors.New("default tenant is protected")

// DeleteTenant removes every record of one tenant and returns per-entity counts.
func (m *Memory) DeleteTenant(_ context.Context, id string) (map[string]int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.tenants[id]; !exists {
		return nil, model.ErrNotFound
	}
	if id == model.DefaultTenantID {
		return nil, ErrProtectedTenant
	}
	counts := map[string]int{}
	if state, ok := m.states[id]; ok {
		counts["cameras"] = len(state.cameras)
		counts["areas"] = len(state.areas)
		counts["rules"] = len(state.rules)
		counts["settings"] = len(state.settings)
		counts["events"] = len(state.events)
		counts["orders"] = len(state.orders)
		counts["users"] = len(state.users)
		counts["refresh_tokens"] = len(state.refresh)
		counts["patrol_routes"] = len(state.patrols)
		counts["patrol_schedules"] = len(state.schedules)
		counts["patrol_executions"] = len(state.executions)
		counts["audit"] = len(state.audit)
		counts["notifications"] = len(state.logs)
		counts["tracks"] = len(state.tracks)
		counts["duty_groups"] = len(state.duty)
		actions := 0
		for _, list := range state.actions {
			actions += len(list)
		}
		counts["actions"] = actions
	}
	delete(m.states, id)
	delete(m.tenants, id)
	return counts, nil
}

// Seed loads the demo site into the default tenant. It is idempotent per id.
func (m *Memory) Seed(cameras []model.Camera, areas []model.Area) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.stateLocked(model.DefaultTenantID, true)
	for i := range areas {
		areas[i].TenantID = model.DefaultTenantID
	}
	state.areas = append([]model.Area(nil), areas...)
	for i := range cameras {
		clone := cameras[i]
		clone.TenantID = model.DefaultTenantID
		if _, exists := state.cameras[clone.ID]; !exists {
			state.order = append(state.order, clone.ID)
		}
		state.cameras[clone.ID] = &clone
	}
}

func (m *Memory) ListAreas(ctx context.Context) ([]model.Area, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.Area{}, nil
	}
	return append([]model.Area(nil), state.areas...), nil
}

func (m *Memory) CreateArea(ctx context.Context, area model.Area) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	area.TenantID = tenantOf(ctx)
	state.areas = append(state.areas, area)
	return nil
}

func (m *Memory) CreateCamera(ctx context.Context, camera model.Camera) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	tenant := tenantOf(ctx)
	for _, existing := range state.cameras {
		if existing.Code == camera.Code && existing.TenantID == tenant {
			return model.ErrConflict
		}
	}
	camera.TenantID = tenant
	clone := camera
	state.cameras[clone.ID] = &clone
	state.order = append(state.order, clone.ID)
	return nil
}

func (m *Memory) ListCameras(ctx context.Context) ([]model.Camera, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.Camera{}, nil
	}
	out := make([]model.Camera, 0, len(state.order))
	for _, id := range state.order {
		if camera, ok := state.cameras[id]; ok {
			out = append(out, *camera)
		}
	}
	return out, nil
}

func (m *Memory) GetCamera(ctx context.Context, id string) (model.Camera, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Camera{}, model.ErrNotFound
	}
	camera, ok := state.cameras[id]
	if !ok || camera.TenantID != tenantOf(ctx) {
		return model.Camera{}, model.ErrNotFound
	}
	return *camera, nil
}

func (m *Memory) GetCameraByCode(ctx context.Context, code string) (model.Camera, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Camera{}, model.ErrNotFound
	}
	tenant := tenantOf(ctx)
	for _, camera := range state.cameras {
		if camera.Code == code && camera.TenantID == tenant {
			return *camera, nil
		}
	}
	return model.Camera{}, model.ErrNotFound
}

func (m *Memory) UpdateCamera(ctx context.Context, id string, patch model.CameraPatch) (model.Camera, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Camera{}, model.ErrNotFound
	}
	camera, ok := state.cameras[id]
	if !ok || camera.TenantID != tenantOf(ctx) {
		return model.Camera{}, model.ErrNotFound
	}
	applyPatch(camera, patch)
	camera.UpdatedAt = time.Now().UTC()
	return *camera, nil
}

func (m *Memory) SetCameraCalibration(ctx context.Context, id string, calibration *model.Calibration) (model.Camera, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Camera{}, model.ErrNotFound
	}
	camera, ok := state.cameras[id]
	if !ok || camera.TenantID != tenantOf(ctx) {
		return model.Camera{}, model.ErrNotFound
	}
	if calibration != nil {
		now := time.Now().UTC()
		clone := *calibration
		clone.SolvedAt = &now
		camera.Calibration = &clone
	} else {
		camera.Calibration = nil
	}
	camera.UpdatedAt = time.Now().UTC()
	return *camera, nil
}

func (m *Memory) ListEvents(ctx context.Context, filter model.EventFilter) ([]model.Event, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.Event{}, nil
	}
	tenant := tenantOf(ctx)
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	out := make([]model.Event, 0, limit)
	for i := len(state.events) - 1; i >= 0 && len(out) < limit; i-- {
		event := state.events[i]
		if event.TenantID != tenant {
			continue
		}
		if filter.Status != "" && event.Status != filter.Status {
			continue
		}
		if filter.Type != "" && event.Type != filter.Type {
			continue
		}
		if filter.Since != nil && event.OccurredAt.Before(*filter.Since) {
			continue
		}
		if len(filter.CameraIDs) > 0 && !containsString(filter.CameraIDs, event.CameraID) {
			continue
		}
		out = append(out, event)
	}
	return out, nil
}

func (m *Memory) GetEvent(ctx context.Context, id string) (model.Event, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Event{}, model.ErrNotFound
	}
	tenant := tenantOf(ctx)
	for i := range state.events {
		if state.events[i].ID == id && state.events[i].TenantID == tenant {
			return state.events[i], nil
		}
	}
	return model.Event{}, model.ErrNotFound
}

func (m *Memory) CreateEvents(ctx context.Context, events []model.Event) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	tenant := tenantOf(ctx)
	for i := range events {
		events[i].TenantID = tenant
	}
	state.events = append(state.events, events...)
	if len(state.events) > m.maxEvents {
		state.events = append([]model.Event(nil), state.events[len(state.events)-m.maxEvents:]...)
	}
	return nil
}

func (m *Memory) AckEvent(ctx context.Context, id string) (model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Event{}, model.ErrNotFound
	}
	tenant := tenantOf(ctx)
	for i := range state.events {
		if state.events[i].ID != id || state.events[i].TenantID != tenant {
			continue
		}
		state.events[i].Status = "acked"
		return state.events[i], nil
	}
	return model.Event{}, model.ErrNotFound
}

func (m *Memory) CloseEvent(ctx context.Context, id string) (model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Event{}, model.ErrNotFound
	}
	tenant := tenantOf(ctx)
	for i := range state.events {
		if state.events[i].ID != id || state.events[i].TenantID != tenant {
			continue
		}
		now := time.Now().UTC()
		state.events[i].Status = "closed"
		state.events[i].ClosedAt = &now
		return state.events[i], nil
	}
	return model.Event{}, model.ErrNotFound
}

// ReviewEvent moves an event to the "review" (待复核) state.
func (m *Memory) ReviewEvent(ctx context.Context, id string) (model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Event{}, model.ErrNotFound
	}
	tenant := tenantOf(ctx)
	for i := range state.events {
		if state.events[i].ID != id || state.events[i].TenantID != tenant {
			continue
		}
		state.events[i].Status = "review"
		return state.events[i], nil
	}
	return model.Event{}, model.ErrNotFound
}

// MarkEventFalsePositive marks an event as a human-confirmed false positive.
func (m *Memory) MarkEventFalsePositive(ctx context.Context, id string) (model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Event{}, model.ErrNotFound
	}
	tenant := tenantOf(ctx)
	for i := range state.events {
		if state.events[i].ID != id || state.events[i].TenantID != tenant {
			continue
		}
		now := time.Now().UTC()
		state.events[i].Status = "false_positive"
		state.events[i].ClosedAt = &now
		return state.events[i], nil
	}
	return model.Event{}, model.ErrNotFound
}

// AddEventFeedback appends a human verdict record.
func (m *Memory) AddEventFeedback(ctx context.Context, feedback model.EventFeedback) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	feedback.TenantID = tenantOf(ctx)
	state.feedback = append(state.feedback, feedback)
	return nil
}

// ListEventFeedback returns verdict records, newest first.
func (m *Memory) ListEventFeedback(ctx context.Context, filter FeedbackFilter) ([]model.EventFeedback, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.EventFeedback{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.EventFeedback, 0, 16)
	for _, item := range state.feedback {
		if item.TenantID != tenant {
			continue
		}
		if filter.CameraID != "" && item.CameraID != filter.CameraID {
			continue
		}
		if filter.Verdict != "" && item.Verdict != filter.Verdict {
			continue
		}
		if !filter.From.IsZero() && item.CreatedAt.Before(filter.From) {
			continue
		}
		if !filter.To.IsZero() && !item.CreatedAt.Before(filter.To) {
			continue
		}
		out = append(out, item)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

// EventVerdictStats aggregates events and the latest verdict per event into
// per-camera/type counts and false-positive rates.
func (m *Memory) EventVerdictStats(ctx context.Context, from, to time.Time) ([]model.VerdictStat, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.VerdictStat{}, nil
	}
	tenant := tenantOf(ctx)
	latestVerdict := make(map[string]string, len(state.feedback))
	latestAt := make(map[string]time.Time, len(state.feedback))
	for _, item := range state.feedback {
		if item.TenantID != tenant {
			continue
		}
		if previous, ok := latestAt[item.EventID]; !ok || item.CreatedAt.After(previous) ||
			(item.CreatedAt.Equal(previous) && item.ID > "") {
			latestVerdict[item.EventID] = item.Verdict
			latestAt[item.EventID] = item.CreatedAt
		}
	}
	byKey := make(map[string]*model.VerdictStat)
	for _, event := range state.events {
		if event.TenantID != tenant {
			continue
		}
		if !from.IsZero() && event.OccurredAt.Before(from) {
			continue
		}
		if !to.IsZero() && !event.OccurredAt.Before(to) {
			continue
		}
		key := event.CameraID + "\x00" + event.Type
		stat, ok := byKey[key]
		if !ok {
			stat = &model.VerdictStat{CameraID: event.CameraID, CameraCode: event.CameraCode, EventType: event.Type}
			byKey[key] = stat
		}
		stat.Events++
		switch latestVerdict[event.ID] {
		case "false_positive":
			stat.FalsePositives++
		case "confirmed":
			stat.Confirmed++
		}
	}
	out := make([]model.VerdictStat, 0, len(byKey))
	for _, stat := range byKey {
		if reviewed := stat.FalsePositives + stat.Confirmed; reviewed > 0 {
			stat.FalsePositiveRate = float64(stat.FalsePositives) / float64(reviewed)
		}
		out = append(out, *stat)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CameraID == out[j].CameraID {
			return out[i].EventType < out[j].EventType
		}
		return out[i].CameraID < out[j].CameraID
	})
	return out, nil
}

// FeedbackFilter narrows feedback listings. Zero times are ignored.
type FeedbackFilter struct {
	CameraID string
	Verdict  string
	From     time.Time
	To       time.Time
	Limit    int
}

func (m *Memory) CreateEventAction(ctx context.Context, action model.EventAction) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	if _, ok := findEventLocked(state, action.EventID, tenantOf(ctx)); !ok {
		return model.ErrNotFound
	}
	state.actions[action.EventID] = append(state.actions[action.EventID], action)
	return nil
}

func (m *Memory) ListEventActions(ctx context.Context, eventID string) ([]model.EventAction, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.EventAction{}, nil
	}
	return append([]model.EventAction(nil), state.actions[eventID]...), nil
}

func (m *Memory) CreateTrackPoints(ctx context.Context, points []model.TrackPoint) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	tenant := tenantOf(ctx)
	for i := range points {
		points[i].TenantID = tenant
	}
	state.tracks = append(state.tracks, points...)
	if len(state.tracks) > m.maxTracks {
		state.tracks = append([]model.TrackPoint(nil), state.tracks[len(state.tracks)-m.maxTracks:]...)
	}
	return nil
}

func (m *Memory) ListTrackPoints(ctx context.Context, filter model.TrackFilter) ([]model.TrackPoint, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.TrackPoint{}, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 500
	}
	out := make([]model.TrackPoint, 0, limit)
	for i := len(state.tracks) - 1; i >= 0 && len(out) < limit; i-- {
		point := state.tracks[i]
		if filter.CameraID != "" && point.CameraID != filter.CameraID {
			continue
		}
		if filter.Since != nil && point.TS.Before(*filter.Since) {
			continue
		}
		if len(filter.CameraIDs) > 0 && !containsString(filter.CameraIDs, point.CameraID) {
			continue
		}
		if filter.TrackID != "" && point.TrackID != filter.TrackID {
			continue
		}
		if filter.Class != "" && point.Class != filter.Class {
			continue
		}
		if filter.From != nil && point.TS.Before(*filter.From) {
			continue
		}
		if filter.To != nil && point.TS.After(*filter.To) {
			continue
		}
		out = append(out, point)
	}
	return out, nil
}

func (m *Memory) AddAudit(ctx context.Context, entry model.AuditEntry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	entry.TenantID = tenantOf(ctx)
	state.audit = append(state.audit, entry)
	if len(state.audit) > m.maxAudit {
		state.audit = append([]model.AuditEntry(nil), state.audit[len(state.audit)-m.maxAudit:]...)
	}
	return nil
}

func (m *Memory) ListAudit(ctx context.Context, filter model.AuditFilter) ([]model.AuditEntry, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.AuditEntry{}, nil
	}
	tenant := tenantOf(ctx)
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	out := make([]model.AuditEntry, 0, limit)
	for i := len(state.audit) - 1; i >= 0 && len(out) < limit; i-- {
		entry := state.audit[i]
		if entry.TenantID != tenant {
			continue
		}
		if filter.Action != "" && entry.Action != filter.Action {
			continue
		}
		if filter.Actor != "" && entry.Actor != filter.Actor {
			continue
		}
		if filter.From != nil && entry.At.Before(*filter.From) {
			continue
		}
		if filter.To != nil && entry.At.After(*filter.To) {
			continue
		}
		out = append(out, entry)
	}
	return out, nil
}

// ExportEvents writes one JSON object per line for events in [from, to).
func (m *Memory) ExportEvents(ctx context.Context, tenantID string, from, to time.Time, write func([]byte) error) (int64, error) {
	m.mu.RLock()
	state := m.stateLocked(tenantID, false)
	if state == nil {
		m.mu.RUnlock()
		return 0, nil
	}
	events := make([]model.Event, 0, 64)
	for _, event := range state.events {
		if event.TenantID != tenantID || event.OccurredAt.Before(from) || !event.OccurredAt.Before(to) {
			continue
		}
		events = append(events, event)
	}
	m.mu.RUnlock()

	var count int64
	for _, event := range events {
		encoded, err := json.Marshal(event)
		if err != nil {
			return count, err
		}
		encoded = append(encoded, '\n')
		if err := write(encoded); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// ImportEvents restores archived events, skipping duplicates by (id, occurredAt).
func (m *Memory) ImportEvents(ctx context.Context, tenantID string, events []model.Event) (int64, int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.stateLocked(tenantID, true)
	existing := make(map[string]struct{}, len(state.events))
	for _, event := range state.events {
		existing[event.ID+"|"+event.OccurredAt.UTC().Format(time.RFC3339Nano)] = struct{}{}
	}
	var imported, skipped int64
	for _, event := range events {
		key := event.ID + "|" + event.OccurredAt.UTC().Format(time.RFC3339Nano)
		if _, exists := existing[key]; exists {
			skipped++
			continue
		}
		event.TenantID = tenantID
		state.events = append(state.events, event)
		existing[key] = struct{}{}
		imported++
	}
	if len(state.events) > m.maxEvents {
		state.events = state.events[len(state.events)-m.maxEvents:]
	}
	return imported, skipped, nil
}

// PurgeEventsBefore removes events older than the cutoff and returns the count.
func (m *Memory) PurgeEventsBefore(ctx context.Context, tenantID string, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.stateLocked(tenantID, false)
	if state == nil {
		return 0, nil
	}
	kept := state.events[:0]
	var removed int64
	for _, event := range state.events {
		if event.TenantID == tenantID && event.OccurredAt.Before(before) {
			removed++
			continue
		}
		kept = append(kept, event)
	}
	state.events = kept
	return removed, nil
}

// EventSeverityCounts counts events per severity within a window.
func (m *Memory) EventSeverityCounts(ctx context.Context, from, to time.Time) (map[string]int64, int64, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	counts := make(map[string]int64, 3)
	var total int64
	state := m.state(ctx, false)
	if state != nil {
		tenant := tenantOf(ctx)
		for _, event := range state.events {
			if event.TenantID != tenant || event.OccurredAt.Before(from) || event.OccurredAt.After(to) {
				continue
			}
			counts[event.Severity]++
			total++
		}
	}
	return counts, total, nil
}

// EventHistogram buckets events by bucket size, filling empty buckets with zero.
func (m *Memory) EventHistogram(ctx context.Context, from, to time.Time, bucket time.Duration) ([]model.HourStat, error) {
	if bucket <= 0 {
		bucket = time.Hour
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	count := int(to.Sub(from)/bucket) + 1
	if count < 1 {
		count = 1
	}
	if count > 400 {
		count = 400
	}
	buckets := make([]int64, count)
	if state != nil {
		tenant := tenantOf(ctx)
		for _, event := range state.events {
			if event.TenantID != tenant || event.OccurredAt.Before(from) || event.OccurredAt.After(to) {
				continue
			}
			index := int(event.OccurredAt.Sub(from) / bucket)
			if index >= 0 && index < count {
				buckets[index]++
			}
		}
	}
	out := make([]model.HourStat, 0, count)
	for i := 0; i < count; i++ {
		out = append(out, model.HourStat{
			Hour:  from.Add(time.Duration(i) * bucket).UTC(),
			Count: buckets[i],
		})
	}
	return out, nil
}

func (m *Memory) Stats(ctx context.Context, from, to time.Time, cameraIDs []string) (model.StatsSummary, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	summary := model.StatsSummary{
		From:   from,
		To:     to,
		Totals: model.StatsTotals{BySeverity: map[string]int64{}, ByType: map[string]int64{}},
	}
	if state == nil {
		return summary, nil
	}
	tenant := tenantOf(ctx)
	perCamera := map[string]int64{}
	perHour := map[time.Time]int64{}
	for _, event := range state.events {
		if event.TenantID != tenant {
			continue
		}
		if event.OccurredAt.Before(from) || event.OccurredAt.After(to) {
			continue
		}
		if len(cameraIDs) > 0 && !containsString(cameraIDs, event.CameraID) {
			continue
		}
		summary.Totals.Events++
		summary.Totals.BySeverity[event.Severity]++
		summary.Totals.ByType[event.Type]++
		perCamera[event.CameraID]++
		perHour[event.OccurredAt.UTC().Truncate(time.Hour)]++
	}
	for _, id := range state.order {
		camera, ok := state.cameras[id]
		if !ok || camera.TenantID != tenant {
			continue
		}
		count := perCamera[id]
		if count == 0 {
			continue
		}
		summary.ByCamera = append(summary.ByCamera, model.CameraStat{
			CameraID: id, Code: camera.Code, Name: camera.Name, Count: count,
		})
	}
	sort.Slice(summary.ByCamera, func(i, j int) bool { return summary.ByCamera[i].Count > summary.ByCamera[j].Count })
	for hour, count := range perHour {
		summary.ByHour = append(summary.ByHour, model.HourStat{Hour: hour, Count: count})
	}
	sort.Slice(summary.ByHour, func(i, j int) bool { return summary.ByHour[i].Hour.Before(summary.ByHour[j].Hour) })
	return summary, nil
}

func (m *Memory) GetCameraRules(ctx context.Context, cameraID string) (model.CameraRules, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.CameraRules{}, model.ErrNotFound
	}
	rules, ok := state.rules[cameraID]
	if !ok || rules.TenantID != tenantOf(ctx) {
		return model.CameraRules{}, model.ErrNotFound
	}
	return rules, nil
}

func (m *Memory) SetCameraRules(ctx context.Context, rules model.CameraRules) (model.CameraRules, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.CameraRules{}, model.ErrNotFound
	}
	tenant := tenantOf(ctx)
	if camera, ok := state.cameras[rules.CameraID]; !ok || camera.TenantID != tenant {
		return model.CameraRules{}, model.ErrNotFound
	}
	now := time.Now().UTC()
	rules.TenantID = tenant
	rules.UpdatedAt = &now
	if rules.EnabledClasses == nil {
		rules.EnabledClasses = []string{}
	}
	state.rules[rules.CameraID] = rules
	return rules, nil
}

func (m *Memory) FindOpenOrderForEvent(ctx context.Context, eventID string) (model.Order, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Order{}, false, nil
	}
	tenant := tenantOf(ctx)
	for i := len(state.orders) - 1; i >= 0; i-- {
		order := state.orders[i]
		if order.EventID != eventID || order.TenantID != tenant {
			continue
		}
		switch order.Status {
		case "open", "assigned", "processing":
			return order, true, nil
		}
	}
	return model.Order{}, false, nil
}

func (m *Memory) ReEscalateStale(ctx context.Context, before time.Time, severities []string) ([]model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.Event{}, nil
	}
	tenant := tenantOf(ctx)
	now := time.Now().UTC()
	escalated := make([]model.Event, 0, 4)
	for i := range state.events {
		event := &state.events[i]
		if event.TenantID != tenant {
			continue
		}
		if event.Status == "closed" || event.Status == "false_positive" || event.Status == "review" ||
			event.EscalatedAt == nil || event.ReEscalatedAt != nil {
			continue
		}
		if event.EscalatedAt.After(before) {
			continue
		}
		if len(severities) > 0 && !containsString(severities, event.Severity) {
			continue
		}
		stamp := now
		event.ReEscalatedAt = &stamp
		escalated = append(escalated, *event)
	}
	return escalated, nil
}

func (m *Memory) CreateOrder(ctx context.Context, order model.Order) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	order.TenantID = tenantOf(ctx)
	state.orders = append(state.orders, order)
	if len(state.orders) > 10000 {
		state.orders = append([]model.Order(nil), state.orders[len(state.orders)-10000:]...)
	}
	return nil
}

func (m *Memory) GetOrder(ctx context.Context, id string) (model.Order, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Order{}, model.ErrNotFound
	}
	tenant := tenantOf(ctx)
	for i := range state.orders {
		if state.orders[i].ID == id && state.orders[i].TenantID == tenant {
			return state.orders[i], nil
		}
	}
	return model.Order{}, model.ErrNotFound
}

func (m *Memory) UpdateOrder(ctx context.Context, id string, update model.OrderUpdate) (model.Order, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Order{}, model.ErrNotFound
	}
	tenant := tenantOf(ctx)
	for i := range state.orders {
		if state.orders[i].ID != id || state.orders[i].TenantID != tenant {
			continue
		}
		applyOrderUpdate(&state.orders[i], update)
		return state.orders[i], nil
	}
	return model.Order{}, model.ErrNotFound
}

func (m *Memory) ListOrders(ctx context.Context, filter model.OrderFilter) ([]model.Order, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.Order{}, nil
	}
	tenant := tenantOf(ctx)
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	out := make([]model.Order, 0, limit)
	for i := len(state.orders) - 1; i >= 0 && len(out) < limit; i-- {
		order := state.orders[i]
		if order.TenantID != tenant {
			continue
		}
		if filter.Status != "" && order.Status != filter.Status {
			continue
		}
		if filter.Assignee != "" && order.Assignee != filter.Assignee {
			continue
		}
		if filter.EventID != "" && order.EventID != filter.EventID {
			continue
		}
		if len(filter.CameraIDs) > 0 && !containsString(filter.CameraIDs, order.CameraID) {
			continue
		}
		out = append(out, order)
	}
	return out, nil
}

func applyOrderUpdate(order *model.Order, update model.OrderUpdate) {
	now := time.Now().UTC()
	if update.Status != nil {
		order.Status = *update.Status
		if order.Status == "done" || order.Status == "cancelled" {
			closed := now
			order.ClosedAt = &closed
		}
	}
	if update.Assignee != nil {
		order.Assignee = *update.Assignee
	}
	if update.Note != nil {
		order.Note = *update.Note
	}
	order.UpdatedAt = now
}

func (m *Memory) Counts(ctx context.Context) (model.Counts, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	counts := model.Counts{}
	if state == nil {
		return counts, nil
	}
	tenant := tenantOf(ctx)
	for _, event := range state.events {
		if event.TenantID == tenant {
			counts.EventsTotal++
		}
	}
	for _, camera := range state.cameras {
		if camera.TenantID == tenant && camera.Status == "online" {
			counts.OnlineCameras++
		}
	}
	return counts, nil
}

func findEventLocked(state *memoryState, id, tenantID string) (*model.Event, bool) {
	for i := range state.events {
		if state.events[i].ID == id && state.events[i].TenantID == tenantID {
			return &state.events[i], true
		}
	}
	return nil, false
}

func (m *Memory) CreatePatrolRoute(ctx context.Context, route model.PatrolRoute) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	route.TenantID = tenantOf(ctx)
	state.patrols[route.ID] = route
	return nil
}

func (m *Memory) GetPatrolRoute(ctx context.Context, id string) (model.PatrolRoute, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.PatrolRoute{}, false, nil
	}
	route, ok := state.patrols[id]
	if !ok || route.TenantID != tenantOf(ctx) {
		return model.PatrolRoute{}, false, nil
	}
	return route, true, nil
}

func (m *Memory) ListPatrolRoutes(ctx context.Context) ([]model.PatrolRoute, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.PatrolRoute{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.PatrolRoute, 0, len(state.patrols))
	for _, route := range state.patrols {
		if route.TenantID == tenant {
			out = append(out, route)
		}
	}
	return out, nil
}

func (m *Memory) UpdatePatrolRoute(ctx context.Context, route model.PatrolRoute) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	existing, ok := state.patrols[route.ID]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return model.ErrNotFound
	}
	route.TenantID = existing.TenantID
	state.patrols[route.ID] = route
	return nil
}

func (m *Memory) DeletePatrolRoute(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	existing, ok := state.patrols[id]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return model.ErrNotFound
	}
	delete(state.patrols, id)
	return nil
}

func (m *Memory) CreatePatrolSchedule(ctx context.Context, schedule model.PatrolSchedule) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	schedule.TenantID = tenantOf(ctx)
	state.schedules[schedule.ID] = schedule
	return nil
}

func (m *Memory) GetPatrolSchedule(ctx context.Context, id string) (model.PatrolSchedule, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.PatrolSchedule{}, false, nil
	}
	schedule, ok := state.schedules[id]
	if !ok || schedule.TenantID != tenantOf(ctx) {
		return model.PatrolSchedule{}, false, nil
	}
	return schedule, true, nil
}

func (m *Memory) ListPatrolSchedules(ctx context.Context) ([]model.PatrolSchedule, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.PatrolSchedule{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.PatrolSchedule, 0, len(state.schedules))
	for _, schedule := range state.schedules {
		if schedule.TenantID == tenant {
			out = append(out, schedule)
		}
	}
	return out, nil
}

func (m *Memory) UpdatePatrolSchedule(ctx context.Context, schedule model.PatrolSchedule) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	existing, ok := state.schedules[schedule.ID]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return model.ErrNotFound
	}
	schedule.TenantID = existing.TenantID
	state.schedules[schedule.ID] = schedule
	return nil
}

func (m *Memory) DeletePatrolSchedule(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	existing, ok := state.schedules[id]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return model.ErrNotFound
	}
	delete(state.schedules, id)
	return nil
}

func (m *Memory) CreatePatrolExecution(ctx context.Context, execution model.PatrolExecution) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	execution.TenantID = tenantOf(ctx)
	state.executions[execution.ID] = execution
	return nil
}

func (m *Memory) GetPatrolExecution(ctx context.Context, id string) (model.PatrolExecution, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.PatrolExecution{}, false, nil
	}
	execution, ok := state.executions[id]
	if !ok || execution.TenantID != tenantOf(ctx) {
		return model.PatrolExecution{}, false, nil
	}
	return execution, true, nil
}

func (m *Memory) ListPatrolExecutions(ctx context.Context, filter model.PatrolExecutionFilter) ([]model.PatrolExecution, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.PatrolExecution{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.PatrolExecution, 0, len(state.executions))
	for _, execution := range state.executions {
		if execution.TenantID != tenant {
			continue
		}
		if filter.Status != "" && execution.Status != filter.Status {
			continue
		}
		if filter.ScheduleID != "" && execution.ScheduleID != filter.ScheduleID {
			continue
		}
		if filter.EventID != "" && execution.EventID != filter.EventID {
			continue
		}
		if filter.From != nil && execution.CreatedAt.Before(*filter.From) {
			continue
		}
		if filter.To != nil && execution.CreatedAt.After(*filter.To) {
			continue
		}
		out = append(out, execution)
	}
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

func (m *Memory) DeletePatrolExecutions(ctx context.Context, before time.Time, statuses []string) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return 0, nil
	}
	tenant := tenantOf(ctx)
	allowed := make(map[string]struct{}, len(statuses))
	for _, status := range statuses {
		allowed[status] = struct{}{}
	}
	deleted := 0
	for id, execution := range state.executions {
		if execution.TenantID != tenant {
			continue
		}
		if _, ok := allowed[execution.Status]; !ok {
			continue
		}
		if execution.CreatedAt.After(before) {
			continue
		}
		delete(state.executions, id)
		deleted++
	}
	return deleted, nil
}

func (m *Memory) UpdatePatrolExecution(ctx context.Context, execution model.PatrolExecution) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	existing, ok := state.executions[execution.ID]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return model.ErrNotFound
	}
	execution.TenantID = existing.TenantID
	state.executions[execution.ID] = execution
	return nil
}

func (m *Memory) CreateRefreshToken(ctx context.Context, token model.RefreshToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	token.TenantID = tenantOf(ctx)
	state.refresh[token.ID] = token
	state.refreshByHash[token.TokenHash] = token.ID
	return nil
}

func (m *Memory) GetRefreshTokenByHash(ctx context.Context, tokenHash string) (model.RefreshToken, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.RefreshToken{}, false, nil
	}
	id, ok := state.refreshByHash[tokenHash]
	if !ok {
		return model.RefreshToken{}, false, nil
	}
	token, exists := state.refresh[id]
	if !exists || token.TenantID != tenantOf(ctx) {
		return model.RefreshToken{}, false, nil
	}
	return token, true, nil
}

func (m *Memory) RevokeRefreshToken(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	token, ok := state.refresh[id]
	if !ok || token.TenantID != tenantOf(ctx) {
		return model.ErrNotFound
	}
	token.Revoked = true
	state.refresh[id] = token
	return nil
}

func (m *Memory) RevokeUserRefreshTokens(ctx context.Context, userID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return nil
	}
	tenant := tenantOf(ctx)
	for id, token := range state.refresh {
		if token.UserID == userID && token.TenantID == tenant {
			token.Revoked = true
			state.refresh[id] = token
		}
	}
	return nil
}

func (m *Memory) ListUserRefreshTokens(ctx context.Context, userID string) ([]model.RefreshToken, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.RefreshToken{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.RefreshToken, 0, 4)
	for _, token := range state.refresh {
		if token.UserID == userID && token.TenantID == tenant {
			out = append(out, token)
		}
	}
	return out, nil
}

func (m *Memory) GetUserAccountByUsername(ctx context.Context, username string) (model.UserAccount, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.UserAccount{}, false, nil
	}
	id, ok := state.usernames[username]
	if !ok {
		return model.UserAccount{}, false, nil
	}
	account, exists := state.users[id]
	if !exists || account.TenantID != tenantOf(ctx) {
		return model.UserAccount{}, false, nil
	}
	return account, true, nil
}

func (m *Memory) GetUserAccountByID(ctx context.Context, id string) (model.UserAccount, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.UserAccount{}, false, nil
	}
	account, ok := state.users[id]
	if !ok || account.TenantID != tenantOf(ctx) {
		return model.UserAccount{}, false, nil
	}
	return account, true, nil
}

func (m *Memory) ListUserAccounts(ctx context.Context) ([]model.UserAccount, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.UserAccount{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.UserAccount, 0, len(state.users))
	for _, account := range state.users {
		if account.TenantID == tenant {
			out = append(out, account)
		}
	}
	return out, nil
}

func (m *Memory) CreateUserAccount(ctx context.Context, account model.UserAccount) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	if _, exists := state.usernames[account.Username]; exists {
		return model.ErrConflict
	}
	account.TenantID = tenantOf(ctx)
	state.users[account.ID] = account
	state.usernames[account.Username] = account.ID
	return nil
}

func (m *Memory) UpdateUserAccount(ctx context.Context, account model.UserAccount) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	existing, exists := state.users[account.ID]
	if !exists || existing.TenantID != tenantOf(ctx) {
		return model.ErrNotFound
	}
	account.TenantID = existing.TenantID
	state.users[account.ID] = account
	state.usernames[account.Username] = account.ID
	return nil
}

func (m *Memory) DeleteUserAccount(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	account, exists := state.users[id]
	if !exists || account.TenantID != tenantOf(ctx) {
		return model.ErrNotFound
	}
	delete(state.users, id)
	delete(state.usernames, account.Username)
	return nil
}

func (m *Memory) CreateDutyGroup(ctx context.Context, group model.DutyGroup) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	group.TenantID = tenantOf(ctx)
	state.duty = append(state.duty, group)
	return nil
}

func (m *Memory) GetDutyGroup(ctx context.Context, id string) (model.DutyGroup, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.DutyGroup{}, model.ErrNotFound
	}
	for i := range state.duty {
		if state.duty[i].ID == id {
			return state.duty[i], nil
		}
	}
	return model.DutyGroup{}, model.ErrNotFound
}

func (m *Memory) ListDutyGroups(ctx context.Context) ([]model.DutyGroup, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.DutyGroup{}, nil
	}
	return append([]model.DutyGroup(nil), state.duty...), nil
}

func (m *Memory) UpdateDutyGroup(ctx context.Context, id string, group model.DutyGroup) (model.DutyGroup, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	for i := range state.duty {
		if state.duty[i].ID != id {
			continue
		}
		group.ID = id
		group.TenantID = tenantOf(ctx)
		group.CreatedAt = state.duty[i].CreatedAt
		group.UpdatedAt = time.Now().UTC()
		state.duty[i] = group
		return group, nil
	}
	return model.DutyGroup{}, model.ErrNotFound
}

func (m *Memory) DeleteDutyGroup(ctx context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ErrNotFound
	}
	for i := range state.duty {
		if state.duty[i].ID == id {
			state.duty = append(state.duty[:i], state.duty[i+1:]...)
			return nil
		}
	}
	return model.ErrNotFound
}

func (m *Memory) GetSetting(ctx context.Context, key string) ([]byte, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return nil, false, nil
	}
	value, ok := state.settings[key]
	if !ok {
		return nil, false, nil
	}
	return append([]byte(nil), value...), true, nil
}

func (m *Memory) SetSetting(ctx context.Context, key string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	state.settings[key] = append([]byte(nil), value...)
	return nil
}

func (m *Memory) CreateNotificationLog(ctx context.Context, entry model.NotificationLog) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	entry.TenantID = tenantOf(ctx)
	state.logs = append(state.logs, entry)
	if len(state.logs) > 1000 {
		state.logs = append([]model.NotificationLog(nil), state.logs[len(state.logs)-1000:]...)
	}
	return nil
}

func (m *Memory) ListNotificationLog(ctx context.Context, limit int) ([]model.NotificationLog, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.NotificationLog{}, nil
	}
	tenant := tenantOf(ctx)
	if limit <= 0 {
		limit = 50
	}
	out := make([]model.NotificationLog, 0, limit)
	for i := len(state.logs) - 1; i >= 0 && len(out) < limit; i-- {
		if state.logs[i].TenantID != tenant {
			continue
		}
		out = append(out, state.logs[i])
	}
	return out, nil
}

func (m *Memory) EscalateStale(ctx context.Context, before time.Time, severities []string) ([]model.Event, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.Event{}, nil
	}
	tenant := tenantOf(ctx)
	now := time.Now().UTC()
	escalated := make([]model.Event, 0, 4)
	for i := range state.events {
		event := &state.events[i]
		if event.TenantID != tenant {
			continue
		}
		if event.Status == "closed" || event.Status == "false_positive" || event.Status == "review" ||
			event.EscalatedAt != nil {
			continue
		}
		if event.OccurredAt.After(before) {
			continue
		}
		if len(severities) > 0 && !containsString(severities, event.Severity) {
			continue
		}
		stamp := now
		event.EscalatedAt = &stamp
		escalated = append(escalated, *event)
	}
	return escalated, nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func applyPatch(camera *model.Camera, patch model.CameraPatch) {
	if patch.Status != nil {
		camera.Status = *patch.Status
	}
	if patch.X != nil {
		camera.X = *patch.X
	}
	if patch.Y != nil {
		camera.Y = *patch.Y
	}
	if patch.Z != nil {
		camera.Z = *patch.Z
	}
	if patch.Heading != nil {
		camera.Heading = *patch.Heading
	}
	if patch.StreamURL != nil {
		camera.StreamURL = patch.StreamURL
	}
	if patch.SourceURL != nil {
		camera.SourceURL = *patch.SourceURL
	}
	if patch.SourceProtocol != nil {
		camera.SourceProtocol = *patch.SourceProtocol
	}
	if patch.RecordEnabled != nil {
		camera.RecordEnabled = *patch.RecordEnabled
	}
}

// SortCamerasByCode is a helper for deterministic seeding and tests.
func SortCamerasByCode(cameras []model.Camera) {
	sort.Slice(cameras, func(i, j int) bool { return cameras[i].Code < cameras[j].Code })
}

// ---- P54.0: video wall presets ----------------------------------------------

// ListVideoWallPresets returns the tenant's saved wall layouts in creation order.
func (m *Memory) ListVideoWallPresets(ctx context.Context) ([]model.VideoWallPreset, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.VideoWallPreset{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.VideoWallPreset, 0, len(state.videoWalls))
	for _, preset := range state.videoWalls {
		if preset.TenantID == tenant {
			out = append(out, preset)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// GetVideoWallPreset returns one preset scoped to the tenant.
func (m *Memory) GetVideoWallPreset(ctx context.Context, id string) (model.VideoWallPreset, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.VideoWallPreset{}, false, nil
	}
	preset, ok := state.videoWalls[id]
	if !ok || preset.TenantID != tenantOf(ctx) {
		return model.VideoWallPreset{}, false, nil
	}
	return preset, true, nil
}

// CreateVideoWallPreset stores a new preset.
func (m *Memory) CreateVideoWallPreset(ctx context.Context, preset model.VideoWallPreset) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	preset.TenantID = tenantOf(ctx)
	state.videoWalls[preset.ID] = preset
	return nil
}

// UpdateVideoWallPreset replaces an existing tenant preset.
func (m *Memory) UpdateVideoWallPreset(ctx context.Context, preset model.VideoWallPreset) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.videoWalls[preset.ID]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	preset.TenantID = tenantOf(ctx)
	preset.CreatedAt = existing.CreatedAt
	state.videoWalls[preset.ID] = preset
	return true, nil
}

// DeleteVideoWallPreset removes one tenant preset.
func (m *Memory) DeleteVideoWallPreset(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.videoWalls[id]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	delete(state.videoWalls, id)
	return true, nil
}

// ---- P55.0: recording segments ---------------------------------------------

// RecordingFilter narrows a recording segment listing. Zero times are ignored.
type RecordingFilter struct {
	CameraID string
	From     time.Time
	To       time.Time
	// Limit keeps only the most recent N segments (0 = no limit).
	Limit int
}

// ListRecordingSegments returns segments overlapping [From, To), oldest first.
func (m *Memory) ListRecordingSegments(ctx context.Context, filter RecordingFilter) ([]model.RecordingSegment, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.RecordingSegment{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.RecordingSegment, 0, 32)
	for _, seg := range state.recordings {
		if seg.TenantID != tenant {
			continue
		}
		if filter.CameraID != "" && seg.CameraID != filter.CameraID {
			continue
		}
		if !filter.From.IsZero() && seg.EndedAt.Before(filter.From) {
			continue
		}
		if !filter.To.IsZero() && !seg.StartedAt.Before(filter.To) {
			continue
		}
		out = append(out, seg)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].StartedAt.Equal(out[j].StartedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].StartedAt.Before(out[j].StartedAt)
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[len(out)-filter.Limit:]
	}
	return out, nil
}

// AddRecordingSegment inserts a segment; duplicate (tenant, file_name) is ignored.
func (m *Memory) AddRecordingSegment(ctx context.Context, segment model.RecordingSegment) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	segment.TenantID = tenantOf(ctx)
	for _, existing := range state.recordings {
		if existing.TenantID == segment.TenantID && existing.FileName == segment.FileName {
			return false, nil
		}
	}
	state.recordings[segment.ID] = segment
	return true, nil
}

// DeleteRecordingSegment removes one tenant segment.
func (m *Memory) DeleteRecordingSegment(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	segment, ok := state.recordings[id]
	if !ok || segment.TenantID != tenantOf(ctx) {
		return false, nil
	}
	delete(state.recordings, id)
	return true, nil
}

// DeleteRecordingSegmentsBefore removes every tenant segment that ended before
// the cutoff and returns the removed rows (so the caller can delete their files).
func (m *Memory) DeleteRecordingSegmentsBefore(ctx context.Context, before time.Time) ([]model.RecordingSegment, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return nil, nil
	}
	tenant := tenantOf(ctx)
	removed := make([]model.RecordingSegment, 0, 8)
	for id, segment := range state.recordings {
		if segment.TenantID == tenant && segment.EndedAt.Before(before) {
			removed = append(removed, segment)
			delete(state.recordings, id)
		}
	}
	sort.Slice(removed, func(i, j int) bool { return removed[i].StartedAt.Before(removed[j].StartedAt) })
	return removed, nil
}

// ---- P56.0: ONVIF / GB28181 metadata ---------------------------------------

// SaveOnvifDevice upserts the last probed ONVIF identity for a camera.
func (m *Memory) SaveOnvifDevice(ctx context.Context, device model.OnvifDevice) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	device.TenantID = tenantOf(ctx)
	state.onvifDevices[device.CameraID] = device
	return nil
}

// GetOnvifDevice returns the stored ONVIF identity for a camera.
func (m *Memory) GetOnvifDevice(ctx context.Context, cameraID string) (model.OnvifDevice, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.OnvifDevice{}, false, nil
	}
	device, ok := state.onvifDevices[cameraID]
	if !ok || device.TenantID != tenantOf(ctx) {
		return model.OnvifDevice{}, false, nil
	}
	return device, true, nil
}

// DeleteOnvifDevice removes stored ONVIF metadata for a camera.
func (m *Memory) DeleteOnvifDevice(ctx context.Context, cameraID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	device, ok := state.onvifDevices[cameraID]
	if !ok || device.TenantID != tenantOf(ctx) {
		return false, nil
	}
	delete(state.onvifDevices, cameraID)
	return true, nil
}

// ListGB28181Devices returns the tenant's GB28181 stream bindings.
func (m *Memory) ListGB28181Devices(ctx context.Context) ([]model.GB28181Device, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.GB28181Device{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.GB28181Device, 0, len(state.gbDevices))
	for _, device := range state.gbDevices {
		if device.TenantID == tenant {
			out = append(out, device)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].UpdatedAt.Equal(out[j].UpdatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	return out, nil
}

// SaveGB28181Device upserts by (tenant, camera, app, stream).
func (m *Memory) SaveGB28181Device(ctx context.Context, device model.GB28181Device) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	device.TenantID = tenantOf(ctx)
	for id, existing := range state.gbDevices {
		if existing.TenantID == device.TenantID && existing.CameraID == device.CameraID &&
			existing.App == device.App && existing.Stream == device.Stream {
			device.ID = id
			device.CreatedAt = existing.CreatedAt
		}
	}
	state.gbDevices[device.ID] = device
	return nil
}

// DeleteGB28181Device removes one binding.
func (m *Memory) DeleteGB28181Device(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	device, ok := state.gbDevices[id]
	if !ok || device.TenantID != tenantOf(ctx) {
		return false, nil
	}
	delete(state.gbDevices, id)
	return true, nil
}

// ---- P59.0: alarm linkage playbooks ----------------------------------------

// PlaybookRunFilter narrows run listings. Zero values are ignored.
type PlaybookRunFilter struct {
	EventID    string
	PlaybookID string
	Limit      int
}

// ListPlaybooks returns the tenant's playbooks ordered by creation time.
func (m *Memory) ListPlaybooks(ctx context.Context) ([]model.Playbook, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.Playbook{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.Playbook, 0, len(state.playbooks))
	for _, pb := range state.playbooks {
		if pb.TenantID == tenant {
			out = append(out, pb)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// GetPlaybook returns one tenant-scoped playbook.
func (m *Memory) GetPlaybook(ctx context.Context, id string) (model.Playbook, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.Playbook{}, false, nil
	}
	pb, ok := state.playbooks[id]
	if !ok || pb.TenantID != tenantOf(ctx) {
		return model.Playbook{}, false, nil
	}
	return pb, true, nil
}

// CreatePlaybook stores a new playbook.
func (m *Memory) CreatePlaybook(ctx context.Context, playbook model.Playbook) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	playbook.TenantID = tenantOf(ctx)
	if _, exists := state.playbooks[playbook.ID]; exists {
		return model.ErrConflict
	}
	state.playbooks[playbook.ID] = playbook
	return nil
}

// UpdatePlaybook replaces an existing tenant playbook.
func (m *Memory) UpdatePlaybook(ctx context.Context, playbook model.Playbook) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.playbooks[playbook.ID]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	playbook.TenantID = tenantOf(ctx)
	playbook.CreatedAt = existing.CreatedAt
	state.playbooks[playbook.ID] = playbook
	return true, nil
}

// DeletePlaybook removes one tenant playbook (runs are kept as history).
func (m *Memory) DeletePlaybook(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.playbooks[id]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	delete(state.playbooks, id)
	return true, nil
}

// CreatePlaybookRun appends one run record.
func (m *Memory) CreatePlaybookRun(ctx context.Context, run model.PlaybookRun) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	run.TenantID = tenantOf(ctx)
	state.playbookRuns = append(state.playbookRuns, run)
	return nil
}

// GetPlaybookRun returns one run by id.
func (m *Memory) GetPlaybookRun(ctx context.Context, id string) (model.PlaybookRun, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.PlaybookRun{}, false, nil
	}
	tenant := tenantOf(ctx)
	for _, run := range state.playbookRuns {
		if run.ID == id && run.TenantID == tenant {
			return run, true, nil
		}
	}
	return model.PlaybookRun{}, false, nil
}

// ListPlaybookRuns returns runs newest first, optionally filtered.
func (m *Memory) ListPlaybookRuns(ctx context.Context, filter PlaybookRunFilter) ([]model.PlaybookRun, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.PlaybookRun{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.PlaybookRun, 0, 16)
	for _, run := range state.playbookRuns {
		if run.TenantID != tenant {
			continue
		}
		if filter.EventID != "" && run.EventID != filter.EventID {
			continue
		}
		if filter.PlaybookID != "" && run.PlaybookID != filter.PlaybookID {
			continue
		}
		out = append(out, run)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID > out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[:filter.Limit]
	}
	return out, nil
}

// ---- P60.0: structured search, snapshots, track helpers ---------------------

// EventSearchFilter drives SearchEvents. Slice/map/pointer fields are optional.
type EventSearchFilter struct {
	Type          string
	Severity      string
	Status        string
	CameraID      string
	CameraIDs     []string
	From          *time.Time
	To            *time.Time
	MinConfidence *float64
	MaxConfidence *float64
	Query         string
	Attrs         map[string]string
	Sort          string
	Limit         int
	Offset        int
}

func (m *Memory) searchEventMatches(event model.Event, filter EventSearchFilter) bool {
	if filter.Type != "" && event.Type != filter.Type {
		return false
	}
	if filter.Severity != "" && event.Severity != filter.Severity {
		return false
	}
	if filter.Status != "" && event.Status != filter.Status {
		return false
	}
	if filter.CameraID != "" && event.CameraID != filter.CameraID {
		return false
	}
	if len(filter.CameraIDs) > 0 && !containsString(filter.CameraIDs, event.CameraID) {
		return false
	}
	if filter.From != nil && event.OccurredAt.Before(*filter.From) {
		return false
	}
	if filter.To != nil && event.OccurredAt.After(*filter.To) {
		return false
	}
	if filter.MinConfidence != nil && event.Confidence < *filter.MinConfidence {
		return false
	}
	if filter.MaxConfidence != nil && event.Confidence > *filter.MaxConfidence {
		return false
	}
	for key, want := range filter.Attrs {
		got, ok := event.Attributes[key]
		if !ok {
			return false
		}
		if !strings.EqualFold(fmt.Sprint(got), want) {
			return false
		}
	}
	if query := strings.ToLower(strings.TrimSpace(filter.Query)); query != "" {
		haystack := strings.ToLower(strings.Join([]string{
			event.ID, event.CameraCode, event.CameraName, event.Type, event.Severity, event.Status,
			jsonString(event.Payload), jsonString(event.Attributes),
		}, " "))
		if !strings.Contains(haystack, query) {
			return false
		}
	}
	return true
}

// SearchEvents returns matching events (sorted, paginated) and the total count.
func (m *Memory) SearchEvents(ctx context.Context, filter EventSearchFilter) ([]model.Event, int, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.Event{}, 0, nil
	}
	tenant := tenantOf(ctx)
	matched := make([]model.Event, 0, 32)
	for _, event := range state.events {
		if event.TenantID != tenant {
			continue
		}
		if m.searchEventMatches(event, filter) {
			matched = append(matched, event)
		}
	}
	sort.SliceStable(matched, func(i, j int) bool {
		switch filter.Sort {
		case "occurred_asc":
			if matched[i].OccurredAt.Equal(matched[j].OccurredAt) {
				return matched[i].ID < matched[j].ID
			}
			return matched[i].OccurredAt.Before(matched[j].OccurredAt)
		case "confidence_desc":
			if matched[i].Confidence == matched[j].Confidence {
				return matched[i].OccurredAt.After(matched[j].OccurredAt)
			}
			return matched[i].Confidence > matched[j].Confidence
		default: // occurred_desc
			if matched[i].OccurredAt.Equal(matched[j].OccurredAt) {
				return matched[i].ID > matched[j].ID
			}
			return matched[i].OccurredAt.After(matched[j].OccurredAt)
		}
	})
	total := len(matched)
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	if offset > total {
		return []model.Event{}, total, nil
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 5000
	}
	if limit > 5000 {
		limit = 5000
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return append([]model.Event(nil), matched[offset:end]...), total, nil
}

// UpsertEventSnapshot stores or replaces an event's snapshot + descriptors.
func (m *Memory) UpsertEventSnapshot(ctx context.Context, snapshot model.EventSnapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	now := time.Now().UTC()
	snapshot.TenantID = tenantOf(ctx)
	if existing, ok := state.snapshots[snapshot.EventID]; ok && existing.TenantID == snapshot.TenantID {
		snapshot.CreatedAt = existing.CreatedAt
	} else if snapshot.CreatedAt.IsZero() {
		snapshot.CreatedAt = now
	}
	if snapshot.UpdatedAt.IsZero() {
		snapshot.UpdatedAt = now
	}
	state.snapshots[snapshot.EventID] = snapshot
	return nil
}

// GetEventSnapshot returns one snapshot including its image bytes.
func (m *Memory) GetEventSnapshot(ctx context.Context, eventID string) (model.EventSnapshot, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.EventSnapshot{}, false, nil
	}
	snap, ok := state.snapshots[eventID]
	if !ok || snap.TenantID != tenantOf(ctx) {
		return model.EventSnapshot{}, false, nil
	}
	return snap, true, nil
}

// ListEventSnapshots returns descriptor metadata (no image bytes), newest first.
func (m *Memory) ListEventSnapshots(ctx context.Context) ([]model.EventSnapshot, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.EventSnapshot{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.EventSnapshot, 0, len(state.snapshots))
	for _, snap := range state.snapshots {
		if snap.TenantID != tenant {
			continue
		}
		snap.Image = nil
		out = append(out, snap)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].EventID > out[j].EventID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

func jsonString(value any) string {
	if value == nil {
		return ""
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// ---- P61.0: device operations ----------------------------------------------

// QualityCheckFilter narrows quality-check listings.
type QualityCheckFilter struct {
	CameraID string
	Limit    int
}

// DeviceTicketFilter narrows device-ticket listings.
type DeviceTicketFilter struct {
	Status    string
	CameraID  string
	CameraIDs []string
	Limit     int
}

// GetCameraMaintenance returns one camera's maintenance profile.
func (m *Memory) GetCameraMaintenance(ctx context.Context, cameraID string) (model.CameraMaintenance, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.CameraMaintenance{}, false, nil
	}
	item, ok := state.maintenance[cameraID]
	if !ok || item.TenantID != tenantOf(ctx) {
		return model.CameraMaintenance{}, false, nil
	}
	return item, true, nil
}

// ListCameraMaintenance returns all maintenance profiles of the tenant.
func (m *Memory) ListCameraMaintenance(ctx context.Context) ([]model.CameraMaintenance, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.CameraMaintenance{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.CameraMaintenance, 0, len(state.maintenance))
	for _, item := range state.maintenance {
		if item.TenantID == tenant {
			out = append(out, item)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CameraID < out[j].CameraID })
	return out, nil
}

// UpsertCameraMaintenance stores or replaces a camera maintenance profile.
func (m *Memory) UpsertCameraMaintenance(ctx context.Context, maintenance model.CameraMaintenance) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	maintenance.TenantID = tenantOf(ctx)
	if maintenance.UpdatedAt.IsZero() {
		maintenance.UpdatedAt = time.Now().UTC()
	}
	state.maintenance[maintenance.CameraID] = maintenance
	return nil
}

// CreateQualityCheck appends one image-quality diagnostic result.
func (m *Memory) CreateQualityCheck(ctx context.Context, check model.QualityCheck) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	check.TenantID = tenantOf(ctx)
	check.HasSample = len(check.Sample) > 0
	if check.Issues == nil {
		check.Issues = []quality.Issue{}
	}
	state.qualityChecks = append(state.qualityChecks, check)
	return nil
}

// ListQualityChecks returns checks newest first (without sample bytes).
func (m *Memory) ListQualityChecks(ctx context.Context, filter QualityCheckFilter) ([]model.QualityCheck, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.QualityCheck{}, nil
	}
	tenant := tenantOf(ctx)
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	out := make([]model.QualityCheck, 0, limit)
	for i := len(state.qualityChecks) - 1; i >= 0 && len(out) < limit; i-- {
		check := state.qualityChecks[i]
		if check.TenantID != tenant {
			continue
		}
		if filter.CameraID != "" && check.CameraID != filter.CameraID {
			continue
		}
		check.HasSample = len(check.Sample) > 0
		check.Sample = nil
		out = append(out, check)
	}
	return out, nil
}

// GetQualityCheck returns one check including its sample bytes.
func (m *Memory) GetQualityCheck(ctx context.Context, id string) (model.QualityCheck, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.QualityCheck{}, false, nil
	}
	tenant := tenantOf(ctx)
	for _, check := range state.qualityChecks {
		if check.ID == id && check.TenantID == tenant {
			check.HasSample = len(check.Sample) > 0
			return check, true, nil
		}
	}
	return model.QualityCheck{}, false, nil
}

// CreateDeviceTicket appends a device fault ticket.
func (m *Memory) CreateDeviceTicket(ctx context.Context, ticket model.DeviceTicket) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	ticket.TenantID = tenantOf(ctx)
	state.deviceTickets = append(state.deviceTickets, ticket)
	return nil
}

// GetDeviceTicket returns one ticket.
func (m *Memory) GetDeviceTicket(ctx context.Context, id string) (model.DeviceTicket, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.DeviceTicket{}, false, nil
	}
	tenant := tenantOf(ctx)
	for _, ticket := range state.deviceTickets {
		if ticket.ID == id && ticket.TenantID == tenant {
			return ticket, true, nil
		}
	}
	return model.DeviceTicket{}, false, nil
}

// ListDeviceTickets returns tickets newest first, optionally filtered.
func (m *Memory) ListDeviceTickets(ctx context.Context, filter DeviceTicketFilter) ([]model.DeviceTicket, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.DeviceTicket{}, nil
	}
	tenant := tenantOf(ctx)
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	out := make([]model.DeviceTicket, 0, limit)
	for i := len(state.deviceTickets) - 1; i >= 0 && len(out) < limit; i-- {
		ticket := state.deviceTickets[i]
		if ticket.TenantID != tenant {
			continue
		}
		if filter.Status != "" && ticket.Status != filter.Status {
			continue
		}
		if filter.CameraID != "" && ticket.CameraID != filter.CameraID {
			continue
		}
		if len(filter.CameraIDs) > 0 && !containsString(filter.CameraIDs, ticket.CameraID) {
			continue
		}
		out = append(out, ticket)
	}
	return out, nil
}

// UpdateDeviceTicket replaces an existing ticket.
func (m *Memory) UpdateDeviceTicket(ctx context.Context, ticket model.DeviceTicket) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	tenant := tenantOf(ctx)
	for i := range state.deviceTickets {
		if state.deviceTickets[i].ID == ticket.ID && state.deviceTickets[i].TenantID == tenant {
			ticket.TenantID = tenant
			ticket.CreatedAt = state.deviceTickets[i].CreatedAt
			state.deviceTickets[i] = ticket
			return true, nil
		}
	}
	return false, nil
}

// ---- P62.0: report runs ----------------------------------------------------

// CreateReportRun persists one generated report + delivery outcome.
func (m *Memory) CreateReportRun(ctx context.Context, run model.ReportRun) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	run.TenantID = tenantOf(ctx)
	run.HasFile = len(run.Xlsx) > 0
	state.reportRuns = append(state.reportRuns, run)
	return nil
}

// ListReportRuns returns runs newest first (xlsx bytes omitted).
func (m *Memory) ListReportRuns(ctx context.Context, limit int) ([]model.ReportRun, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.ReportRun{}, nil
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	tenant := tenantOf(ctx)
	out := make([]model.ReportRun, 0, limit)
	for i := len(state.reportRuns) - 1; i >= 0 && len(out) < limit; i-- {
		run := state.reportRuns[i]
		if run.TenantID != tenant {
			continue
		}
		run.HasFile = len(run.Xlsx) > 0
		run.Xlsx = nil
		out = append(out, run)
	}
	return out, nil
}

// GetReportRun returns one run including its xlsx bytes.
func (m *Memory) GetReportRun(ctx context.Context, id string) (model.ReportRun, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ReportRun{}, false, nil
	}
	tenant := tenantOf(ctx)
	for _, run := range state.reportRuns {
		if run.ID == id && run.TenantID == tenant {
			run.HasFile = len(run.Xlsx) > 0
			return run, true, nil
		}
	}
	return model.ReportRun{}, false, nil
}

// ---- P63.0: OAuth2 clients & tokens ----------------------------------------

// IntegrationDeliveryFilter narrows integration delivery listings.
type IntegrationDeliveryFilter struct {
	AdapterID string
	EventID   string
	Limit     int
}

// CreateOAuthClient stores a new OAuth client (secret hash only).
func (m *Memory) CreateOAuthClient(ctx context.Context, client model.OAuthClient) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	client.TenantID = tenantOf(ctx)
	state.oauthClients[client.ID] = client
	return nil
}

// GetOAuthClient returns a client by internal id.
func (m *Memory) GetOAuthClient(ctx context.Context, id string) (model.OAuthClient, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.OAuthClient{}, false, nil
	}
	client, ok := state.oauthClients[id]
	if !ok || client.TenantID != tenantOf(ctx) {
		return model.OAuthClient{}, false, nil
	}
	return client, true, nil
}

// GetOAuthClientByClientID returns a client by public client_id.
func (m *Memory) GetOAuthClientByClientID(ctx context.Context, clientID string) (model.OAuthClient, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.OAuthClient{}, false, nil
	}
	for _, client := range state.oauthClients {
		if client.ClientID == clientID && client.TenantID == tenantOf(ctx) {
			return client, true, nil
		}
	}
	return model.OAuthClient{}, false, nil
}

// ListOAuthClients returns the tenant's clients ordered by creation time.
func (m *Memory) ListOAuthClients(ctx context.Context) ([]model.OAuthClient, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.OAuthClient{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.OAuthClient, 0, len(state.oauthClients))
	for _, client := range state.oauthClients {
		if client.TenantID == tenant {
			out = append(out, client)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// UpdateOAuthClient replaces an existing client (keeps CreatedAt).
func (m *Memory) UpdateOAuthClient(ctx context.Context, client model.OAuthClient) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.oauthClients[client.ID]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	client.TenantID = tenantOf(ctx)
	client.CreatedAt = existing.CreatedAt
	client.SecretHash = existing.SecretHash
	client.SecretPrefix = existing.SecretPrefix
	client.ClientID = existing.ClientID
	client.CreatedBy = existing.CreatedBy
	state.oauthClients[client.ID] = client
	return true, nil
}

// UpdateOAuthClientSecret replaces only the client's secret hash/prefix.
func (m *Memory) UpdateOAuthClientSecret(ctx context.Context, id, secretHash, secretPrefix string, updatedAt time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.oauthClients[id]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	existing.SecretHash = secretHash
	existing.SecretPrefix = secretPrefix
	existing.UpdatedAt = updatedAt
	state.oauthClients[id] = existing
	return true, nil
}

// DeleteOAuthClient removes a client and its tokens.
func (m *Memory) DeleteOAuthClient(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.oauthClients[id]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	delete(state.oauthClients, id)
	for hash, token := range state.oauthTokens {
		if token.ClientRef == id {
			delete(state.oauthTokens, hash)
		}
	}
	return true, nil
}

// CreateOAuthAccessToken stores a newly issued access token (hashed).
func (m *Memory) CreateOAuthAccessToken(ctx context.Context, token model.OAuthAccessToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	token.TenantID = tenantOf(ctx)
	state.oauthTokens[token.TokenHash] = token
	return nil
}

// GetOAuthAccessTokenByHash looks a token up across all tenants (the hash is a
// globally unique primary key; the middleware has no tenant before resolving it).
func (m *Memory) GetOAuthAccessTokenByHash(ctx context.Context, tokenHash string) (model.OAuthAccessToken, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, state := range m.states {
		if token, ok := state.oauthTokens[tokenHash]; ok {
			return token, true, nil
		}
	}
	return model.OAuthAccessToken{}, false, nil
}

// RevokeOAuthClientTokens marks all active tokens of a client as revoked.
func (m *Memory) RevokeOAuthClientTokens(ctx context.Context, clientRef string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return 0, nil
	}
	now := time.Now().UTC()
	var count int64
	for hash, token := range state.oauthTokens {
		if token.ClientRef == clientRef && token.TenantID == tenantOf(ctx) && token.RevokedAt == nil {
			token.RevokedAt = &now
			state.oauthTokens[hash] = token
			count++
		}
	}
	return count, nil
}

// ---- P63.0: integration adapters & deliveries ------------------------------

// CreateIntegrationAdapter stores a new outbound adapter.
func (m *Memory) CreateIntegrationAdapter(ctx context.Context, adapter model.IntegrationAdapter) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	adapter.TenantID = tenantOf(ctx)
	state.adapters[adapter.ID] = adapter
	return nil
}

// GetIntegrationAdapter returns one adapter.
func (m *Memory) GetIntegrationAdapter(ctx context.Context, id string) (model.IntegrationAdapter, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.IntegrationAdapter{}, false, nil
	}
	adapter, ok := state.adapters[id]
	if !ok || adapter.TenantID != tenantOf(ctx) {
		return model.IntegrationAdapter{}, false, nil
	}
	return adapter, true, nil
}

// ListIntegrationAdapters returns the tenant's adapters ordered by creation.
func (m *Memory) ListIntegrationAdapters(ctx context.Context) ([]model.IntegrationAdapter, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.IntegrationAdapter{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.IntegrationAdapter, 0, len(state.adapters))
	for _, adapter := range state.adapters {
		if adapter.TenantID == tenant {
			out = append(out, adapter)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// UpdateIntegrationAdapter replaces an adapter (keeps CreatedAt + secret if the
// caller left Secret empty).
func (m *Memory) UpdateIntegrationAdapter(ctx context.Context, adapter model.IntegrationAdapter) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.adapters[adapter.ID]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	adapter.TenantID = tenantOf(ctx)
	adapter.CreatedAt = existing.CreatedAt
	adapter.CreatedBy = existing.CreatedBy
	if adapter.Secret == "" {
		adapter.Secret = existing.Secret
		adapter.SecretHint = existing.SecretHint
	}
	state.adapters[adapter.ID] = adapter
	return true, nil
}

// DeleteIntegrationAdapter removes an adapter (deliveries are kept).
func (m *Memory) DeleteIntegrationAdapter(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.adapters[id]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	delete(state.adapters, id)
	return true, nil
}

// CreateIntegrationDelivery appends one delivery outcome.
func (m *Memory) CreateIntegrationDelivery(ctx context.Context, delivery model.IntegrationDelivery) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	delivery.TenantID = tenantOf(ctx)
	state.deliveries = append(state.deliveries, delivery)
	return nil
}

// ListIntegrationDeliveries returns deliveries newest first, optionally filtered.
func (m *Memory) ListIntegrationDeliveries(ctx context.Context, filter IntegrationDeliveryFilter) ([]model.IntegrationDelivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.IntegrationDelivery{}, nil
	}
	tenant := tenantOf(ctx)
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	out := make([]model.IntegrationDelivery, 0, limit)
	for i := len(state.deliveries) - 1; i >= 0 && len(out) < limit; i-- {
		delivery := state.deliveries[i]
		if delivery.TenantID != tenant {
			continue
		}
		if filter.AdapterID != "" && delivery.AdapterID != filter.AdapterID {
			continue
		}
		if filter.EventID != "" && delivery.EventID != filter.EventID {
			continue
		}
		out = append(out, delivery)
	}
	return out, nil
}

// ---- P64.0: compliance helpers ---------------------------------------------

// PurgeAuditBefore deletes audit entries older than the cutoff (tenant-scoped)
// and returns the number removed.
func (m *Memory) PurgeAuditBefore(ctx context.Context, before time.Time) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return 0, nil
	}
	kept := make([]model.AuditEntry, 0, len(state.audit))
	var removed int64
	for _, entry := range state.audit {
		if entry.At.Before(before) {
			removed++
			continue
		}
		kept = append(kept, entry)
	}
	state.audit = kept
	return removed, nil
}

// CreateScreenTrace stores a screen-capture trace code.
func (m *Memory) CreateScreenTrace(ctx context.Context, trace model.ScreenTrace) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	trace.TenantID = tenantOf(ctx)
	state.screenTraces[trace.Code] = trace
	return nil
}

// GetScreenTrace returns one trace record by code.
func (m *Memory) GetScreenTrace(ctx context.Context, code string) (model.ScreenTrace, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.ScreenTrace{}, false, nil
	}
	trace, ok := state.screenTraces[code]
	if !ok || trace.TenantID != tenantOf(ctx) {
		return model.ScreenTrace{}, false, nil
	}
	return trace, true, nil
}

// ---- P67.0: VLM event reviews -----------------------------------------------

// CreateEventVLMReview appends one stored AI review result.
func (m *Memory) CreateEventVLMReview(ctx context.Context, review model.EventVLMReview) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	review.TenantID = tenantOf(ctx)
	if review.Tags == nil {
		review.Tags = []string{}
	}
	state.vlmReviews = append(state.vlmReviews, review)
	return nil
}

// ListEventVLMReviews returns the latest reviews for one event (newest first).
func (m *Memory) ListEventVLMReviews(ctx context.Context, eventID string, limit int) ([]model.EventVLMReview, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.EventVLMReview{}, nil
	}
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	tenant := tenantOf(ctx)
	out := make([]model.EventVLMReview, 0, limit)
	for i := len(state.vlmReviews) - 1; i >= 0 && len(out) < limit; i-- {
		review := state.vlmReviews[i]
		if review.TenantID != tenant || review.EventID != eventID {
			continue
		}
		out = append(out, review)
	}
	return out, nil
}

// ---- P68.0: 3D scene assets -------------------------------------------------

// CreateSceneAsset stores an imported asset (glTF bytes included).
func (m *Memory) CreateSceneAsset(ctx context.Context, asset model.SceneAsset) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, true)
	asset.TenantID = tenantOf(ctx)
	state.sceneAssets[asset.ID] = asset
	return nil
}

// GetSceneAsset returns one asset including glTF bytes.
func (m *Memory) GetSceneAsset(ctx context.Context, id string) (model.SceneAsset, bool, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return model.SceneAsset{}, false, nil
	}
	asset, ok := state.sceneAssets[id]
	if !ok || asset.TenantID != tenantOf(ctx) {
		return model.SceneAsset{}, false, nil
	}
	return asset, true, nil
}

// ListSceneAssets returns metadata (glTF bytes omitted), newest first.
func (m *Memory) ListSceneAssets(ctx context.Context) ([]model.SceneAsset, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	state := m.state(ctx, false)
	if state == nil {
		return []model.SceneAsset{}, nil
	}
	tenant := tenantOf(ctx)
	out := make([]model.SceneAsset, 0, len(state.sceneAssets))
	for _, asset := range state.sceneAssets {
		if asset.TenantID != tenant {
			continue
		}
		asset.Gltf = nil
		out = append(out, asset)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

// UpdateSceneAsset replaces metadata/applied state while keeping glTF bytes
// when the caller leaves Gltf empty.
func (m *Memory) UpdateSceneAsset(ctx context.Context, asset model.SceneAsset) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.sceneAssets[asset.ID]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	asset.TenantID = tenantOf(ctx)
	asset.CreatedAt = existing.CreatedAt
	asset.CreatedBy = existing.CreatedBy
	if len(asset.Gltf) == 0 {
		asset.Gltf = existing.Gltf
		asset.GltfSizeBytes = existing.GltfSizeBytes
	}
	state.sceneAssets[asset.ID] = asset
	return true, nil
}

// DeleteSceneAsset removes one asset.
func (m *Memory) DeleteSceneAsset(ctx context.Context, id string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	state := m.state(ctx, false)
	if state == nil {
		return false, nil
	}
	existing, ok := state.sceneAssets[id]
	if !ok || existing.TenantID != tenantOf(ctx) {
		return false, nil
	}
	delete(state.sceneAssets, id)
	return true, nil
}
