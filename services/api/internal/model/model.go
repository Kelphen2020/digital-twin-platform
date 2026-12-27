// Package model holds the domain types shared by the store, rules and API
// layers. Field names are the JSON contract in docs/API.md and docs/API_P1.md.
package model

import (
	"digital-twin-platform/api/internal/quality"
	"errors"
	"time"
)

// Shared repository sentinels.
var (
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("conflict")
)

// TenantLimits are the optional per-tenant quotas (P30.0). A zero/absent
// value means unlimited for that dimension.
type TenantLimits struct {
	MaxCameras int `json:"max_cameras"`
	MaxUsers   int `json:"max_users"`
	MaxEvents  int `json:"max_events"`
	IngestQPS  int `json:"ingest_qps"`
}

// Tenant is one isolation boundary. All tenant-scoped entities carry TenantID;
// "default" is the seeded implicit tenant and keeps legacy clients working.
type Tenant struct {
	ID         string       `json:"id"`
	Name       string       `json:"name"`
	Active     bool         `json:"active"`
	Archived   bool         `json:"archived"`
	ArchivedAt *time.Time   `json:"archived_at"`
	Limits     TenantLimits `json:"limits"`
	CreatedAt  time.Time    `json:"created_at"`
	UpdatedAt  time.Time    `json:"updated_at"`
}

// ExportJob statuses (P33.0).
const (
	ExportPending = "pending"
	ExportRunning = "running"
	ExportDone    = "done"
	ExportFailed  = "failed"
)

// ExportJob is a persisted asynchronous tenant export task (P33.0).
type ExportJob struct {
	ID            string         `json:"id"`
	TenantID      string         `json:"tenant_id"`
	Status        string         `json:"status"`
	IncludeTracks bool           `json:"include_tracks"`
	IncludeAudit  bool           `json:"include_audit"`
	CreatedBy     string         `json:"created_by"`
	CreatedAt     time.Time      `json:"created_at"`
	StartedAt     *time.Time     `json:"started_at,omitempty"`
	FinishedAt    *time.Time     `json:"finished_at,omitempty"`
	SizeBytes     int64          `json:"size_bytes"`
	Counts        map[string]int `json:"counts"`
	Error         string         `json:"error"`
	// Owner is the API replica that claimed the job (P38.0); heartbeat_at lets
	// other replicas detect a crashed owner and reclaim the work.
	Owner       string     `json:"owner,omitempty"`
	HeartbeatAt *time.Time `json:"heartbeat_at,omitempty"`
}

// DefaultTenantID is the implicit tenant used when no X-Tenant-ID is supplied.
const DefaultTenantID = "default"

// Calibration is the pixel → world homography of one camera.
type Calibration struct {
	// Matrix maps homogeneous pixel coordinates to world ENU metres.
	Matrix      [3][3]float64 `json:"matrix"`
	RMSE        float64       `json:"rmse"`
	MaxResidual float64       `json:"max_residual"`
	PointsCount int           `json:"points_count"`
	SolvedAt    *time.Time    `json:"solved_at,omitempty"`
}

// Camera is one fixed camera on the site. Coordinates are local ENU metres:
// X east, Y north, Z up. Heading is degrees clockwise from north.
type Camera struct {
	TenantID    string       `json:"tenant_id"`
	ID          string       `json:"id"`
	Code        string       `json:"code"`
	Name        string       `json:"name"`
	AreaID      string       `json:"area_id"`
	X           float64      `json:"x"`
	Y           float64      `json:"y"`
	Z           float64      `json:"z"`
	Heading     float64      `json:"heading"`
	FovH        float64      `json:"fov_h"`
	FovV        float64      `json:"fov_v"`
	RangeM      float64      `json:"range_m"`
	Status      string       `json:"status"`
	StreamURL   *string      `json:"stream_url"`
	Calibration *Calibration `json:"calibration"`
	// SourceURL / SourceProtocol describe the upstream input the media gateway
	// pulls and republishes as HLS (P53.0). Empty means no gateway source.
	SourceURL      string `json:"source_url"`
	SourceProtocol string `json:"source_protocol"`
	// RecordEnabled turns on ffmpeg segment recording for this camera (P55.0).
	RecordEnabled bool      `json:"record_enabled"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// CameraPatch carries the mutable camera fields of PATCH /api/cameras/{id}.
type CameraPatch struct {
	Status  *string  `json:"status,omitempty"`
	X       *float64 `json:"x,omitempty"`
	Y       *float64 `json:"y,omitempty"`
	Z       *float64 `json:"z,omitempty"`
	Heading *float64 `json:"heading,omitempty"`
	// P53.0: media source + playback URL fields (used by the gateway handlers).
	StreamURL      *string `json:"stream_url,omitempty"`
	SourceURL      *string `json:"source_url,omitempty"`
	SourceProtocol *string `json:"source_protocol,omitempty"`
	RecordEnabled  *bool   `json:"record_enabled,omitempty"`
}

// Area is a site zone. The polygon is a closed ring of ENU points.
type Area struct {
	TenantID string       `json:"tenant_id"`
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Type     string       `json:"type"`
	Polygon  [][2]float64 `json:"polygon"`
}

// Event is one produced event (P0 stand-in for the Kafka event envelope).
type Event struct {
	TenantID      string         `json:"tenant_id"`
	ID            string         `json:"id"`
	CameraID      string         `json:"camera_id"`
	CameraCode    string         `json:"camera_code"`
	CameraName    string         `json:"camera_name"`
	Type          string         `json:"type"`
	Severity      string         `json:"severity"`
	Confidence    float64        `json:"confidence"`
	X             float64        `json:"x"`
	Y             float64        `json:"y"`
	Z             float64        `json:"z"`
	OccurredAt    time.Time      `json:"occurred_at"`
	Status        string         `json:"status"`
	ClosedAt      *time.Time     `json:"closed_at,omitempty"`
	EscalatedAt   *time.Time     `json:"escalated_at,omitempty"`
	ReEscalatedAt *time.Time     `json:"re_escalated_at,omitempty"`
	Payload       map[string]any `json:"payload"`
	// P60: structured attributes extracted from the detection (color, plate, …).
	Attributes map[string]any `json:"attributes,omitempty"`
	// HasSnapshot is filled by list/search responses when a snapshot exists.
	HasSnapshot bool `json:"has_snapshot,omitempty"`
}

// NotificationSettings controls webhook delivery of events and escalations.
type NotificationSettings struct {
	Enabled        bool   `json:"enabled"`
	WebhookURL     string `json:"webhook_url"`
	Format         string `json:"format"`
	MinSeverity    string `json:"min_severity"`
	TimeoutSeconds int    `json:"timeout_seconds"`
	MaxAttempts    int    `json:"max_attempts"`
	BackoffSeconds int    `json:"backoff_seconds"`
	SilenceSeconds int    `json:"silence_seconds"`
}

// DefaultNotificationSettings is the disabled-by-default webhook configuration.
func DefaultNotificationSettings() NotificationSettings {
	return NotificationSettings{
		Enabled: false, WebhookURL: "", Format: "generic", MinSeverity: "warn",
		TimeoutSeconds: 5, MaxAttempts: 3, BackoffSeconds: 2, SilenceSeconds: 30,
	}
}

// EscalationSettings controls the stale-alert escalation worker.
type EscalationSettings struct {
	Enabled            bool     `json:"enabled"`
	AfterSeconds       int      `json:"after_seconds"`
	Severities         []string `json:"severities"`
	AutoDispatch       bool     `json:"auto_dispatch"`
	SecondAfterSeconds int      `json:"second_after_seconds"`
	AutoPatrol         bool     `json:"auto_patrol"`
}

// DefaultEscalationSettings escalates warn/critical alerts after five minutes.
func DefaultEscalationSettings() EscalationSettings {
	return EscalationSettings{Enabled: true, AfterSeconds: 300, Severities: []string{"warn", "critical"}, AutoDispatch: true}
}

// NotificationLog is one webhook delivery attempt.
type NotificationLog struct {
	TenantID   string    `json:"tenant_id"`
	ID         string    `json:"id"`
	At         time.Time `json:"at"`
	Kind       string    `json:"kind"`
	EventID    string    `json:"event_id"`
	URL        string    `json:"url"`
	Format     string    `json:"format"`
	OK         bool      `json:"ok"`
	StatusCode int       `json:"status_code"`
	Attempts   int       `json:"attempts"`
	Error      string    `json:"error"`
}

// DutyGroup is one on-duty roster bound to a set of areas. An empty area list
// is the global fallback group.
type DutyGroup struct {
	ID        string      `json:"id"`
	TenantID  string      `json:"tenant_id"`
	Name      string      `json:"name"`
	Areas     []string    `json:"areas"`
	Operators []string    `json:"operators"`
	Rotation  string      `json:"rotation"`
	Shifts    []DutyShift `json:"shifts"`
	Active    bool        `json:"active"`
	CreatedAt time.Time   `json:"created_at"`
	UpdatedAt time.Time   `json:"updated_at"`
}

// DutyShift is one staffing window inside a duty group.
type DutyShift struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Start     string   `json:"start"`
	End       string   `json:"end"`
	Weekdays  []int    `json:"weekdays"`
	Operators []string `json:"operators"`
}

// SeverityRank orders severities for notification thresholds.
func SeverityRank(severity string) int {
	switch severity {
	case "critical":
		return 3
	case "warn":
		return 2
	case "info":
		return 1
	}
	return 0
}

// EventAction is one workflow action recorded against an event.
type EventAction struct {
	ID      string    `json:"id"`
	EventID string    `json:"event_id"`
	Action  string    `json:"action"`
	Actor   string    `json:"actor"`
	Target  string    `json:"target"`
	Note    string    `json:"note"`
	At      time.Time `json:"at"`
}

// AuditEntry is one recorded mutation.
type AuditEntry struct {
	TenantID string         `json:"tenant_id"`
	ID       string         `json:"id"`
	At       time.Time      `json:"at"`
	Actor    string         `json:"actor"`
	Action   string         `json:"action"`
	Resource string         `json:"resource"`
	Detail   map[string]any `json:"detail"`
}

// TrackPoint is one sampled position of a tracked target.
type TrackPoint struct {
	TenantID string    `json:"tenant_id"`
	TrackID  string    `json:"track_id"`
	CameraID string    `json:"camera_id"`
	Class    string    `json:"class"`
	X        float64   `json:"x"`
	Y        float64   `json:"y"`
	Z        float64   `json:"z"`
	TS       time.Time `json:"ts"`
}

// TrackFilter narrows GET /api/tracks.
type TrackFilter struct {
	CameraID  string
	Since     *time.Time
	Limit     int
	CameraIDs []string
	// P60: range / identity filters for trajectory and companion analysis.
	From    *time.Time
	To      *time.Time
	TrackID string
	Class   string
}

// World is an optional pre-computed ground position for a detection.
type World struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	Z float64 `json:"z"`
}

// Detection is one model output posted to /api/ingest/detections.
type Detection struct {
	Class      string     `json:"class"`
	Confidence float64    `json:"confidence"`
	BBox       [4]float64 `json:"bbox"`
	TrackID    string     `json:"track_id,omitempty"`
	World      *World     `json:"world,omitempty"`
	// P60: optional structured attributes (color, vehicle_type, plate, …).
	Attributes map[string]any `json:"attributes,omitempty"`
}

// IngestRequest is the body of POST /api/ingest/detections.
type IngestRequest struct {
	CameraCode string      `json:"camera_code"`
	TS         *time.Time  `json:"ts,omitempty"`
	Detections []Detection `json:"detections"`
}

// EventFilter narrows GET /api/events.
type EventFilter struct {
	Limit     int
	Status    string
	Type      string
	Since     *time.Time
	CameraIDs []string
}

// AuditFilter narrows GET /api/audit.
type AuditFilter struct {
	Limit  int
	Action string
	Actor  string
	From   *time.Time
	To     *time.Time
}

// Counts is the cheap aggregate the stats frame and the sidebar need.
type Counts struct {
	EventsTotal   int64 `json:"events_total"`
	OnlineCameras int64 `json:"online_cameras"`
}

// StatsTotals is the aggregate block of GET /api/stats/summary.
type StatsTotals struct {
	Events     int64            `json:"events"`
	BySeverity map[string]int64 `json:"by_severity"`
	ByType     map[string]int64 `json:"by_type"`
}

// CameraStat is one row of the per-camera breakdown.
type CameraStat struct {
	CameraID string `json:"camera_id"`
	Code     string `json:"code"`
	Name     string `json:"name"`
	Count    int64  `json:"count"`
}

// HourStat is one row of the hourly histogram.
type HourStat struct {
	Hour  time.Time `json:"hour"`
	Count int64     `json:"count"`
}

// StatsSummary is the body of GET /api/stats/summary.
type StatsSummary struct {
	From     time.Time    `json:"from"`
	To       time.Time    `json:"to"`
	Totals   StatsTotals  `json:"totals"`
	ByCamera []CameraStat `json:"by_camera"`
	ByHour   []HourStat   `json:"by_hour"`
}

// SolveRequest is the body of POST /api/calibration/solve.
type SolveRequest struct {
	CameraID string       `json:"camera_id"`
	Points   []SolvePoint `json:"points"`
}

// SolvePoint is one pixel↔world control point.
type SolvePoint struct {
	PX float64 `json:"px"`
	PY float64 `json:"py"`
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
}

// SolveResult is the body of POST /api/calibration/solve.
type SolveResult struct {
	Matrix      [3][3]float64 `json:"matrix"`
	RMSE        float64       `json:"rmse"`
	MaxResidual float64       `json:"max_residual"`
	PointsCount int           `json:"points_count"`
}

// CameraRules is the per-camera detection rule configuration (P2.0).
type CameraRules struct {
	TenantID            string   `json:"tenant_id"`
	CameraID            string   `json:"camera_id"`
	ConfidenceThreshold float64  `json:"confidence_threshold"`
	DedupeSeconds       int      `json:"dedupe_seconds"`
	EnabledClasses      []string `json:"enabled_classes"`
	// ROI is a normalized image polygon (0..1). Nil means the full frame.
	ROI       [][2]float64 `json:"roi"`
	UpdatedAt *time.Time   `json:"updated_at,omitempty"`
	// P58 false-positive governance knobs (all zero/empty = disabled).
	// ConfirmFrames requires N consecutive hits of the same class within
	// ConfirmWindowSeconds before an event is emitted (1 = no confirmation).
	ConfirmFrames int `json:"confirm_frames"`
	// ConfirmWindowSeconds resets the pending confirmation streak after a gap.
	ConfirmWindowSeconds int `json:"confirm_window_seconds"`
	// MinTrackSeconds requires the same class to persist for at least this long
	// before emitting (0 = disabled).
	MinTrackSeconds float64 `json:"min_track_seconds"`
	// MinBoxArea / MaxBoxArea bound the normalized bbox area (0 = no bound).
	MinBoxArea float64 `json:"min_box_area"`
	MaxBoxArea float64 `json:"max_box_area"`
	// TimeThresholds overrides the confidence threshold inside daily local-time
	// windows (first matching window wins; wrap-around midnight supported).
	TimeThresholds []CameraTimeThreshold `json:"time_thresholds"`
}

// CameraTimeThreshold is one daily rule window, e.g. 22:00–06:00 threshold 0.8.
type CameraTimeThreshold struct {
	Start     string  `json:"start"`
	End       string  `json:"end"`
	Threshold float64 `json:"threshold"`
}

// DefaultCameraRules returns the P0 defaults for a camera without stored rules.
func DefaultCameraRules(cameraID string) CameraRules {
	return CameraRules{
		CameraID:             cameraID,
		ConfidenceThreshold:  0.6,
		DedupeSeconds:        5,
		EnabledClasses:       []string{"person", "vehicle", "intrusion", "smoke", "no_helmet"},
		ROI:                  nil,
		ConfirmFrames:        1,
		ConfirmWindowSeconds: 10,
		TimeThresholds:       []CameraTimeThreshold{},
	}
}

// Order is one work order created from an event (P2.0).
type Order struct {
	TenantID  string     `json:"tenant_id"`
	ID        string     `json:"id"`
	EventID   string     `json:"event_id"`
	CameraID  string     `json:"camera_id"`
	Title     string     `json:"title"`
	Status    string     `json:"status"`
	Priority  string     `json:"priority"`
	Assignee  string     `json:"assignee"`
	Note      string     `json:"note"`
	CreatedAt time.Time  `json:"created_at"`
	UpdatedAt time.Time  `json:"updated_at"`
	ClosedAt  *time.Time `json:"closed_at,omitempty"`
}

// OrderFilter narrows GET /api/orders.
type OrderFilter struct {
	Status    string
	Assignee  string
	EventID   string
	Limit     int
	CameraIDs []string
}

// OrderUpdate carries the mutable fields of PATCH /api/orders/{id}.
type OrderUpdate struct {
	Status   *string `json:"status,omitempty"`
	Assignee *string `json:"assignee,omitempty"`
	Note     *string `json:"note,omitempty"`
}

// SiteOrigin is the ENU origin in WGS84 (for future GIS integration).
type SiteOrigin struct {
	Lat float64 `json:"lat"`
	Lng float64 `json:"lng"`
	Alt float64 `json:"alt"`
}

// SiteExtent bounds the scene in local ENU metres.
type SiteExtent struct {
	MinX float64 `json:"min_x"`
	MaxX float64 `json:"max_x"`
	MinY float64 `json:"min_y"`
	MaxY float64 `json:"max_y"`
	MinZ float64 `json:"min_z"`
	MaxZ float64 `json:"max_z"`
}

// SiteModel is one optional 3D asset the client may load.
type SiteModel struct {
	ID        string         `json:"id"`
	Name      string         `json:"name"`
	Format    string         `json:"format"`
	URL       string         `json:"url"`
	Transform SiteModelXform `json:"transform"`
}

// SiteModelXform places a model in the scene (three.js axes after ENU mapping).
type SiteModelXform struct {
	X         float64 `json:"x"`
	Y         float64 `json:"y"`
	Z         float64 `json:"z"`
	RotationY float64 `json:"rotation_y"`
	Scale     float64 `json:"scale"`
}

// SiteMap describes the 2.5D base map style.
type SiteMap struct {
	Style    string  `json:"style"`
	ImageURL *string `json:"image_url"`
}

// Site is the P6.0 site/scene configuration served to the client.
type Site struct {
	Name   string      `json:"name"`
	Origin SiteOrigin  `json:"origin"`
	Extent SiteExtent  `json:"extent"`
	Models []SiteModel `json:"models"`
	Map    SiteMap     `json:"map"`
}

// DefaultSite returns the built-in demo site matching the seeded cameras.
func DefaultSite() Site {
	return Site{
		Name:   "示范园区",
		Origin: SiteOrigin{Lat: 30.2741, Lng: 120.1551, Alt: 0},
		Extent: SiteExtent{MinX: -200, MaxX: 200, MinY: -200, MaxY: 200, MinZ: 0, MaxZ: 60},
		Models: []SiteModel{{
			ID: "site-overview", Name: "园区总览模型", Format: "gltf", URL: "/models/site.gltf",
			Transform: SiteModelXform{X: 0, Y: 0, Z: 0, RotationY: 0, Scale: 1},
		}},
		Map: SiteMap{Style: "vector", ImageURL: nil},
	}
}

// UserAccount is one login account. PasswordHash never leaves the server.
type UserAccount struct {
	TenantID     string    `json:"tenant_id"`
	ID           string    `json:"id"`
	Username     string    `json:"username"`
	DisplayName  string    `json:"display_name"`
	Role         string    `json:"role"`
	Areas        []string  `json:"areas"`
	Active       bool      `json:"active"`
	TokenVersion int       `json:"-"`
	PasswordHash string    `json:"-"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// RefreshToken is one opaque refresh-token record (only its SHA-256 is stored).
type RefreshToken struct {
	TenantID  string    `json:"tenant_id"`
	ID        string    `json:"id"`
	UserID    string    `json:"-"`
	TokenHash string    `json:"-"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
	Revoked   bool      `json:"-"`
	IP        string    `json:"ip"`
	UserAgent string    `json:"user_agent"`
}

// Waypoint is one patrol tour stop in local ENU metres.
type Waypoint struct {
	X       float64 `json:"x"`
	Y       float64 `json:"y"`
	Z       float64 `json:"z"`
	Heading float64 `json:"heading"`
}

// PatrolRoute is a saved camera tour over the 3D scene.
type PatrolRoute struct {
	TenantID        string     `json:"tenant_id"`
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Waypoints       []Waypoint `json:"waypoints"`
	CameraIDs       []string   `json:"camera_ids"`
	IntervalSeconds int        `json:"interval_seconds"`
	CreatedBy       string     `json:"created_by"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// PatrolSchedule schedules a patrol route to run periodically.
type PatrolSchedule struct {
	TenantID        string    `json:"tenant_id"`
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	RouteID         string    `json:"route_id"`
	IntervalMinutes int       `json:"interval_minutes"`
	Enabled         bool      `json:"enabled"`
	CreatedBy       string    `json:"created_by"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
	NextRunAt       time.Time `json:"next_run_at"`
}

// PatrolExecution is one due/manual patrol run with its workflow state.
type PatrolExecution struct {
	TenantID    string     `json:"tenant_id"`
	ID          string     `json:"id"`
	ScheduleID  string     `json:"schedule_id"`
	RouteID     string     `json:"route_id"`
	RouteName   string     `json:"route_name"`
	EventID     string     `json:"event_id"`
	Status      string     `json:"status"`
	Assignee    string     `json:"assignee"`
	Result      string     `json:"result"`
	Note        string     `json:"note"`
	OrderID     string     `json:"order_id"`
	ScheduledAt time.Time  `json:"scheduled_at"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at,omitempty"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
}

// PatrolExecutionFilter narrows execution listings.
type PatrolExecutionFilter struct {
	Status     string
	ScheduleID string
	EventID    string
	From       *time.Time
	To         *time.Time
	Limit      int
}

// VideoWallPreset is a saved split-screen layout with an optional auto-rotation
// tour (P54.0). Layout is the grid size (1/4/9/16); CameraIDs may hold more
// cameras than one page — the wall rotates through pages every DwellSeconds.
type VideoWallPreset struct {
	TenantID     string    `json:"tenant_id"`
	ID           string    `json:"id"`
	Name         string    `json:"name"`
	Layout       int       `json:"layout"`
	DwellSeconds int       `json:"dwell_seconds"`
	CameraIDs    []string  `json:"camera_ids"`
	AutoRotate   bool      `json:"auto_rotate"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// RecordingSegment is one finalized MP4 recording segment produced by the
// per-camera ffmpeg recorder (P55.0). FileName is relative to the recordings
// directory ("<cameraID>/<UTC timestamp>.mp4").
type RecordingSegment struct {
	TenantID        string    `json:"tenant_id"`
	ID              string    `json:"id"`
	CameraID        string    `json:"camera_id"`
	CameraCode      string    `json:"camera_code"`
	FileName        string    `json:"file_name"`
	StartedAt       time.Time `json:"started_at"`
	EndedAt         time.Time `json:"ended_at"`
	DurationSeconds float64   `json:"duration_seconds"`
	SizeBytes       int64     `json:"size_bytes"`
	CreatedAt       time.Time `json:"created_at"`
}

// OnvifDevice is the last successfully probed ONVIF identity of a camera
// (P56.0). StreamURI is stored redacted — credentials stay in camera.source_url.
type OnvifDevice struct {
	TenantID        string    `json:"tenant_id,omitempty"`
	CameraID        string    `json:"camera_id"`
	Endpoint        string    `json:"endpoint"`
	Manufacturer    string    `json:"manufacturer"`
	Model           string    `json:"model"`
	FirmwareVersion string    `json:"firmware_version"`
	SerialNumber    string    `json:"serial_number"`
	HardwareID      string    `json:"hardware_id"`
	ProfileToken    string    `json:"profile_token"`
	ProfileName     string    `json:"profile_name"`
	StreamURI       string    `json:"stream_uri"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// GB28181Device binds a stream discovered at an external GB28181 media gateway
// to a platform camera (P56.0).
type GB28181Device struct {
	TenantID   string    `json:"tenant_id,omitempty"`
	ID         string    `json:"id"`
	CameraID   string    `json:"camera_id"`
	CameraCode string    `json:"camera_code,omitempty"`
	DeviceID   string    `json:"device_id"`
	ChannelID  string    `json:"channel_id"`
	App        string    `json:"app"`
	Stream     string    `json:"stream"`
	SourceURI  string    `json:"source_uri"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// EventFeedback records a human verdict on an event (P58.0): a false-positive
// mark or a confirmation that the alert was genuine.
type EventFeedback struct {
	TenantID   string    `json:"tenant_id,omitempty"`
	ID         string    `json:"id"`
	EventID    string    `json:"event_id"`
	CameraID   string    `json:"camera_id"`
	CameraCode string    `json:"camera_code,omitempty"`
	EventType  string    `json:"event_type"`
	Severity   string    `json:"severity,omitempty"`
	Verdict    string    `json:"verdict"` // false_positive | confirmed
	Actor      string    `json:"actor"`
	Note       string    `json:"note,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// VerdictStat aggregates events and human verdicts per camera + event type.
type VerdictStat struct {
	CameraID          string  `json:"camera_id"`
	CameraCode        string  `json:"camera_code,omitempty"`
	EventType         string  `json:"event_type"`
	Events            int     `json:"events"`
	FalsePositives    int     `json:"false_positives"`
	Confirmed         int     `json:"confirmed"`
	FalsePositiveRate float64 `json:"false_positive_rate"`
}

// PlaybookTrigger selects which events a playbook reacts to (P59.0). Empty
// slices mean "any"; MinConfidence <= 0 means no confidence filter.
type PlaybookTrigger struct {
	EventTypes    []string `json:"event_types"`
	Severities    []string `json:"severities"`
	AreaIDs       []string `json:"area_ids"`
	MinConfidence float64  `json:"min_confidence,omitempty"`
}

// PlaybookNode is one action in a playbook DAG. Node types implemented by the
// executor: notify, webhook, order, replay (see docs/API_P59.md).
type PlaybookNode struct {
	ID              string         `json:"id"`
	Type            string         `json:"type"`
	Name            string         `json:"name,omitempty"`
	Config          map[string]any `json:"config,omitempty"`
	Retries         int            `json:"retries,omitempty"`
	TimeoutSeconds  int            `json:"timeout_seconds,omitempty"`
	ContinueOnError bool           `json:"continue_on_error,omitempty"`
}

// PlaybookEdge connects two nodes; the target runs after the source finishes.
type PlaybookEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Playbook is a tenant-scoped alarm-linkage plan (trigger + JSON DAG).
type Playbook struct {
	TenantID    string          `json:"tenant_id,omitempty"`
	ID          string          `json:"id"`
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Enabled     bool            `json:"enabled"`
	Trigger     PlaybookTrigger `json:"trigger"`
	Nodes       []PlaybookNode  `json:"nodes"`
	Edges       []PlaybookEdge  `json:"edges"`
	CreatedAt   time.Time       `json:"created_at"`
	UpdatedAt   time.Time       `json:"updated_at"`
}

// PlaybookNodeRun is the execution result of one node.
type PlaybookNodeRun struct {
	NodeID     string `json:"node_id"`
	Type       string `json:"type"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status"` // success | failed | skipped
	Attempts   int    `json:"attempts"`
	DurationMS int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
	Output     string `json:"output,omitempty"`
}

// PlaybookRun is one execution of a playbook for an event.
type PlaybookRun struct {
	TenantID     string            `json:"tenant_id,omitempty"`
	ID           string            `json:"id"`
	PlaybookID   string            `json:"playbook_id"`
	PlaybookName string            `json:"playbook_name"`
	EventID      string            `json:"event_id"`
	EventType    string            `json:"event_type"`
	Severity     string            `json:"severity"`
	CameraID     string            `json:"camera_id"`
	CameraCode   string            `json:"camera_code"`
	Status       string            `json:"status"` // success | partial | failed
	Nodes        []PlaybookNodeRun `json:"nodes"`
	StartedAt    time.Time         `json:"started_at"`
	FinishedAt   time.Time         `json:"finished_at"`
	CreatedAt    time.Time         `json:"created_at"`
}

// EventSnapshot is an event's still image plus P60 image-search descriptors
// (64-bit difference hash + 4x4x4 RGB colour histogram).
type EventSnapshot struct {
	EventID     string    `json:"event_id"`
	TenantID    string    `json:"tenant_id,omitempty"`
	CameraID    string    `json:"camera_id,omitempty"`
	ContentType string    `json:"content_type"`
	Width       int       `json:"width"`
	Height      int       `json:"height"`
	SizeBytes   int       `json:"size_bytes"`
	DHash       string    `json:"dhash"`
	Histogram   []float64 `json:"histogram,omitempty"`
	Image       []byte    `json:"-"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// TrackSummary aggregates one track's points (P60 trajectory basics).
type TrackSummary struct {
	TrackID         string    `json:"track_id"`
	Class           string    `json:"class"`
	CameraID        string    `json:"camera_id,omitempty"`
	FirstSeen       time.Time `json:"first_seen"`
	LastSeen        time.Time `json:"last_seen"`
	DurationSeconds float64   `json:"duration_seconds"`
	Points          int       `json:"points"`
	StartX          float64   `json:"start_x"`
	StartY          float64   `json:"start_y"`
	StartZ          float64   `json:"start_z"`
	EndX            float64   `json:"end_x"`
	EndY            float64   `json:"end_y"`
	EndZ            float64   `json:"end_z"`
	DistanceM       float64   `json:"distance_m"`
}

// Companion is another track observed near the subject event (P60 companion
// analysis). Distances are world-space metres (may be 0 for fallback points).
type Companion struct {
	TrackID        string    `json:"track_id"`
	Class          string    `json:"class"`
	Points         int       `json:"points"`
	FirstSeen      time.Time `json:"first_seen"`
	LastSeen       time.Time `json:"last_seen"`
	OverlapSeconds float64   `json:"overlap_seconds"`
	MinDistanceM   float64   `json:"min_distance_m"`
	MeanDistanceM  float64   `json:"mean_distance_m"`
}

// CameraMaintenance is the device-maintenance profile of one camera (P61.0).
// CameraType is one of fixed / ptz / dome / panoramic / other.
type CameraMaintenance struct {
	TenantID                string     `json:"tenant_id,omitempty"`
	CameraID                string     `json:"camera_id"`
	CameraType              string     `json:"camera_type"`
	Vendor                  string     `json:"vendor"`
	Model                   string     `json:"model"`
	Serial                  string     `json:"serial"`
	InstallDate             *time.Time `json:"install_date,omitempty"`
	WarrantyUntil           *time.Time `json:"warranty_until,omitempty"`
	LastMaintenanceAt       *time.Time `json:"last_maintenance_at,omitempty"`
	MaintenanceIntervalDays int        `json:"maintenance_interval_days"`
	Contact                 string     `json:"contact"`
	Note                    string     `json:"note"`
	UpdatedAt               time.Time  `json:"updated_at"`
}

// QualityCheck is one image-quality diagnostic result for a camera (P61.0).
// Sample holds the analysed frame; it is omitted from JSON/list responses.
type QualityCheck struct {
	TenantID          string          `json:"tenant_id,omitempty"`
	ID                string          `json:"id"`
	CameraID          string          `json:"camera_id"`
	CameraCode        string          `json:"camera_code,omitempty"`
	Status            string          `json:"status"` // ok | warning | failed
	Score             int             `json:"score"`
	Source            string          `json:"source"` // live | upload
	Issues            []quality.Issue `json:"issues"`
	Metrics           quality.Metrics `json:"metrics"`
	Sample            []byte          `json:"-"`
	SampleContentType string          `json:"sample_content_type,omitempty"`
	HasSample         bool            `json:"has_sample"`
	CreatedAt         time.Time       `json:"created_at"`
}

// DeviceTicket is a maintenance / fault work order for a camera (P61.0).
type DeviceTicket struct {
	TenantID    string     `json:"tenant_id,omitempty"`
	ID          string     `json:"id"`
	CameraID    string     `json:"camera_id"`
	CameraCode  string     `json:"camera_code,omitempty"`
	Category    string     `json:"category"` // quality | recording | maintenance | offline | other
	Severity    string     `json:"severity"` // warning | critical
	Title       string     `json:"title"`
	Description string     `json:"description"`
	Status      string     `json:"status"` // open | in_progress | resolved | closed
	Assignee    string     `json:"assignee"`
	SourceRef   string     `json:"source_ref,omitempty"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	ClosedAt    *time.Time `json:"closed_at,omitempty"`
}

// ReportSchedule is the tenant's weekly/monthly report delivery configuration
// (P62.0). It is persisted in the settings store under key "report_schedule".
// Weekday uses ISO numbering 1=Monday … 7=Sunday; time-of-day is server local.
type ReportSchedule struct {
	Enabled    bool       `json:"enabled"`
	Frequency  string     `json:"frequency"` // weekly | monthly
	Weekday    int        `json:"weekday"`
	DayOfMonth int        `json:"day_of_month"`
	Hour       int        `json:"hour"`
	Minute     int        `json:"minute"`
	Format     string     `json:"format"` // generic | feishu
	WebhookURL string     `json:"webhook_url"`
	LastRunAt  *time.Time `json:"last_run_at,omitempty"`
	NextRunAt  *time.Time `json:"next_run_at,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
	UpdatedBy  string     `json:"updated_by,omitempty"`
}

// ReportRun is one generated weekly/monthly report with delivery outcome.
type ReportRun struct {
	TenantID    string         `json:"tenant_id,omitempty"`
	ID          string         `json:"id"`
	ReportType  string         `json:"report_type"` // weekly | monthly
	Title       string         `json:"title"`
	PeriodFrom  time.Time      `json:"period_from"`
	PeriodTo    time.Time      `json:"period_to"`
	GeneratedAt time.Time      `json:"generated_at"`
	TriggeredBy string         `json:"triggered_by"` // schedule | manual
	Actor       string         `json:"actor,omitempty"`
	Format      string         `json:"format"`
	WebhookURL  string         `json:"webhook_url,omitempty"`
	Status      string         `json:"status"` // sent | failed | skipped
	HTTPStatus  int            `json:"http_status,omitempty"`
	Error       string         `json:"error,omitempty"`
	Filename    string         `json:"filename"`
	SizeBytes   int            `json:"size_bytes"`
	Xlsx        []byte         `json:"-"`
	HasFile     bool           `json:"has_file"`
	Summary     map[string]any `json:"summary,omitempty"`
}

// OAuthClient is a third-party machine client for the OAuth2 client_credentials
// flow (P63.0). Only the internal id + public client_id are returned; the secret
// is stored as a SHA-256 hash and shown once at creation/rotation.
type OAuthClient struct {
	TenantID     string     `json:"tenant_id,omitempty"`
	ID           string     `json:"id"`
	ClientID     string     `json:"client_id"`
	Name         string     `json:"name"`
	Description  string     `json:"description"`
	Scopes       []string   `json:"scopes"`
	Enabled      bool       `json:"enabled"`
	SecretHash   string     `json:"-"`
	SecretPrefix string     `json:"secret_prefix,omitempty"`
	CreatedBy    string     `json:"created_by,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	LastUsedAt   *time.Time `json:"last_used_at,omitempty"`
}

// OAuthAccessToken is an issued bearer token (stored as SHA-256 hash).
type OAuthAccessToken struct {
	TokenHash string     `json:"-"`
	TenantID  string     `json:"tenant_id,omitempty"`
	ClientID  string     `json:"client_id"`
	ClientRef string     `json:"client_ref,omitempty"`
	Scopes    []string   `json:"scopes"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt time.Time  `json:"expires_at"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
}

// IntegrationAdapter is an outbound HTTP webhook adapter for third-party systems
// (fire / access / broadcast / EAM / MES / generic; P63.0).
type IntegrationAdapter struct {
	TenantID        string     `json:"tenant_id,omitempty"`
	ID              string     `json:"id"`
	Name            string     `json:"name"`
	Kind            string     `json:"kind"`
	Description     string     `json:"description"`
	WebhookURL      string     `json:"webhook_url"`
	Secret          string     `json:"-"`
	SecretHint      string     `json:"secret_hint,omitempty"`
	Enabled         bool       `json:"enabled"`
	EventTypes      []string   `json:"event_types"`
	Severities      []string   `json:"severities"`
	TimeoutSeconds  int        `json:"timeout_seconds"`
	MaxAttempts     int        `json:"max_attempts"`
	BackoffSeconds  int        `json:"backoff_seconds"`
	SignatureHeader string     `json:"signature_header"`
	CreatedBy       string     `json:"created_by,omitempty"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	LastDeliveryAt  *time.Time `json:"last_delivery_at,omitempty"`
	LastStatus      string     `json:"last_status,omitempty"`
	LastError       string     `json:"last_error,omitempty"`
}

// IntegrationDelivery records one adapter delivery (after retries).
type IntegrationDelivery struct {
	TenantID        string    `json:"tenant_id,omitempty"`
	ID              string    `json:"id"`
	AdapterID       string    `json:"adapter_id"`
	AdapterName     string    `json:"adapter_name,omitempty"`
	Kind            string    `json:"kind,omitempty"`
	EventID         string    `json:"event_id"`
	EventType       string    `json:"event_type,omitempty"`
	Severity        string    `json:"severity,omitempty"`
	CameraID        string    `json:"camera_id,omitempty"`
	CameraCode      string    `json:"camera_code,omitempty"`
	Status          string    `json:"status"` // success | failed
	Attempts        int       `json:"attempts"`
	HTTPStatus      int       `json:"http_status,omitempty"`
	DurationMS      int64     `json:"duration_ms"`
	Error           string    `json:"error,omitempty"`
	RequestSHA256   string    `json:"request_sha256,omitempty"`
	ResponseSnippet string    `json:"response_snippet,omitempty"`
	TriggeredBy     string    `json:"triggered_by"` // auto | manual
	CreatedAt       time.Time `json:"created_at"`
}

// WatermarkSettings controls the on-screen/export traceability watermark (P64.0).
// Text placeholders: {tenant}, {user}, {time}, {trace}.
type WatermarkSettings struct {
	Enabled bool   `json:"enabled"`
	Text    string `json:"text"`
}

// MaskingSettings controls sensitive-attribute masking for roles (P64.0).
// Fields are attribute keys (case-insensitive); roles: viewer, operator, oauth.
type MaskingSettings struct {
	Enabled    bool     `json:"enabled"`
	Fields     []string `json:"fields"`
	Roles      []string `json:"roles"`
	KeepPrefix int      `json:"keep_prefix"`
	KeepSuffix int      `json:"keep_suffix"`
}

// ScreenTrace is a traceable screenshot/screen-capture watermark record (P64.0).
type ScreenTrace struct {
	TenantID  string    `json:"tenant_id,omitempty"`
	Code      string    `json:"code"`
	Actor     string    `json:"actor"`
	Path      string    `json:"path"`
	Note      string    `json:"note,omitempty"`
	UserAgent string    `json:"user_agent,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// EventVLMReview is the stored result of one AI/VLM event review (P67.0).
type EventVLMReview struct {
	TenantID        string    `json:"tenant_id,omitempty"`
	ID              string    `json:"id"`
	EventID         string    `json:"event_id"`
	Provider        string    `json:"provider"`
	Model           string    `json:"model"`
	Verdict         string    `json:"verdict"` // confirm | false_positive | uncertain
	Confidence      float64   `json:"confidence"`
	Description     string    `json:"description"`
	Reason          string    `json:"reason"`
	Tags            []string  `json:"tags"`
	SuggestedAction string    `json:"suggested_action"`
	UsedImage       bool      `json:"used_image"`
	LatencyMS       int64     `json:"latency_ms"`
	RawResponse     string    `json:"-"`
	Actor           string    `json:"actor,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
}

// SceneAsset is one imported 3D asset (P68.0): source file → glTF 2.0 bytes +
// LOD/instancing hints; applied assets are merged into GET /api/site models.
type SceneAsset struct {
	TenantID        string             `json:"tenant_id,omitempty"`
	ID              string             `json:"id"`
	Name            string             `json:"name"`
	Kind            string             `json:"kind"`
	SourceFormat    string             `json:"source_format"`
	Filename        string             `json:"filename,omitempty"`
	SizeBytes       int                `json:"size_bytes"`
	Gltf            []byte             `json:"-"`
	GltfSizeBytes   int                `json:"gltf_size_bytes"`
	ObjectCount     int                `json:"object_count"`
	VertexCount     int                `json:"vertex_count"`
	TriangleCount   int                `json:"triangle_count"`
	Bounds          map[string]float64 `json:"bounds"`
	LODHints        map[string]any     `json:"lod_hints"`
	InstancingHints map[string]any     `json:"instancing_hints"`
	Metadata        map[string]any     `json:"metadata,omitempty"`
	Applied         bool               `json:"applied"`
	Transform       SiteModelXform     `json:"transform"`
	CreatedBy       string             `json:"created_by,omitempty"`
	CreatedAt       time.Time          `json:"created_at"`
	UpdatedAt       time.Time          `json:"updated_at"`
}
