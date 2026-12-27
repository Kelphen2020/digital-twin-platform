// Package rules is the P0 rule engine: it turns raw detections into events.
// The production design replaces this with a configurable rule service fed by
// Kafka; the input/output contract stays the same.
package rules

import (
	"crypto/rand"
	"encoding/hex"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"digital-twin-platform/api/internal/model"
)

// FallbackDistanceM is where a detection without world coordinates and without
// camera calibration is placed along the camera's optical axis.
const FallbackDistanceM = 30.0

// P1 assumes a 1920x1080 camera image so normalized bboxes can be turned into
// the pixel coordinates a calibration matrix expects.
const (
	PixelWidth  = 1920.0
	PixelHeight = 1080.0
)

// Result is one evaluation outcome.
type Result struct {
	Events  []model.Event
	Dropped int
}

type classMapping struct {
	eventType string
	severity  string
}

var classMap = map[string]classMapping{
	"person":    {eventType: "person", severity: "info"},
	"vehicle":   {eventType: "vehicle", severity: "info"},
	"intrusion": {eventType: "intrusion", severity: "warn"},
	"smoke":     {eventType: "smoke", severity: "critical"},
	"no_helmet": {eventType: "no_helmet", severity: "warn"},
}

// Engine applies the P0 rules from docs/API.md §0:
// drop confidence < 0.6, dedupe the same camera+class inside the window,
// map class to type/severity, and place the event in world coordinates.
type Engine struct {
	mu     sync.Mutex
	window time.Duration
	last   map[string]time.Time
	// P58: pending multi-frame / track-duration confirmation streaks.
	pending map[string]pendingTrack
}

// pendingTrack counts consecutive detections of one camera+class before an
// event is allowed to be emitted.
type pendingTrack struct {
	hits  int
	first time.Time
	last  time.Time
}

// New creates an engine with the given dedupe window.
func New(window time.Duration) *Engine {
	if window <= 0 {
		window = 5 * time.Second
	}
	return &Engine{window: window, last: make(map[string]time.Time), pending: make(map[string]pendingTrack)}
}

// Evaluate processes one ingest batch under the camera's P2.0 rule config:
// confidence threshold, enabled classes, ROI polygon and dedupe window.
func (e *Engine) Evaluate(camera model.Camera, cfg model.CameraRules, batch []model.Detection, occurredAt time.Time) Result {
	e.mu.Lock()
	defer e.mu.Unlock()

	window := e.window
	if cfg.DedupeSeconds > 0 {
		window = time.Duration(cfg.DedupeSeconds) * time.Second
	} else if cfg.CameraID != "" {
		window = 0
	}
	threshold := cfg.ConfidenceThreshold
	if cfg.CameraID == "" {
		threshold = 0.6
	}
	// P58 time policy: a matching local-time window overrides the base threshold.
	threshold = thresholdAt(cfg.TimeThresholds, occurredAt, threshold)
	enabled := make(map[string]struct{}, len(cfg.EnabledClasses))
	for _, class := range cfg.EnabledClasses {
		enabled[class] = struct{}{}
	}

	result := Result{}
	for _, detection := range batch {
		if detection.Confidence < threshold {
			result.Dropped++
			continue
		}
		if len(enabled) > 0 {
			if _, ok := enabled[detection.Class]; !ok {
				result.Dropped++
				continue
			}
		}
		if len(cfg.ROI) >= 3 && !inROI(cfg.ROI, detection.BBox) {
			result.Dropped++
			continue
		}
		// P58 size policy: bound the normalized bbox area.
		boxArea := (detection.BBox[2] - detection.BBox[0]) * (detection.BBox[3] - detection.BBox[1])
		if cfg.MinBoxArea > 0 && boxArea < cfg.MinBoxArea {
			result.Dropped++
			continue
		}
		if cfg.MaxBoxArea > 0 && boxArea > cfg.MaxBoxArea {
			result.Dropped++
			continue
		}
		mapping, known := classMap[detection.Class]
		if !known {
			mapping = classMapping{eventType: "other", severity: "info"}
		}
		key := camera.ID + "|" + detection.Class
		if previous, seen := e.last[key]; seen && window > 0 && occurredAt.Sub(previous) < window {
			result.Dropped++
			continue
		}
		// P58 false-positive governance: multi-frame confirmation and minimum
		// track duration. A streak resets after a gap longer than the window.
		if !e.confirm(key, cfg, occurredAt) {
			result.Dropped++
			continue
		}
		e.last[key] = occurredAt
		x, y, z, source := ProjectToWorld(camera, detection)
		payload := map[string]any{
			"class":        detection.Class,
			"bbox":         detection.BBox,
			"confidence":   detection.Confidence,
			"world_source": source,
		}
		if detection.TrackID != "" {
			payload["track_id"] = detection.TrackID
		}
		event := model.Event{
			ID:         newEventID(),
			CameraID:   camera.ID,
			CameraCode: camera.Code,
			CameraName: camera.Name,
			Type:       mapping.eventType,
			Severity:   mapping.severity,
			Confidence: detection.Confidence,
			X:          x,
			Y:          y,
			Z:          z,
			OccurredAt: occurredAt.UTC(),
			Status:     "new",
			Payload:    payload,
		}
		if len(detection.Attributes) > 0 {
			attributes := make(map[string]any, len(detection.Attributes))
			for key, value := range detection.Attributes {
				attributes[key] = value
			}
			event.Attributes = attributes
		}
		result.Events = append(result.Events, event)
	}
	e.prune(occurredAt)
	return result
}

// confirm implements P58 multi-frame confirmation and minimum track duration for
// one camera+class. It returns true when the event may be emitted now.
// With confirm_frames<=1 and min_track_seconds<=0 it is a no-op (returns true).
func (e *Engine) confirm(key string, cfg model.CameraRules, at time.Time) bool {
	frames := cfg.ConfirmFrames
	if frames < 1 {
		frames = 1
	}
	minTrack := time.Duration(cfg.MinTrackSeconds * float64(time.Second))
	if frames <= 1 && minTrack <= 0 {
		return true
	}
	window := time.Duration(cfg.ConfirmWindowSeconds) * time.Second
	if window <= 0 {
		window = 10 * time.Second
	}
	streak := e.pending[key]
	if streak.hits == 0 || at.Sub(streak.last) > window {
		streak = pendingTrack{first: at}
	}
	streak.hits++
	streak.last = at
	if streak.hits < frames || at.Sub(streak.first) < minTrack {
		e.pending[key] = streak
		return false
	}
	delete(e.pending, key)
	return true
}

// thresholdAt applies the first matching local-time window from time_thresholds.
func thresholdAt(windows []model.CameraTimeThreshold, at time.Time, fallback float64) float64 {
	if len(windows) == 0 {
		return fallback
	}
	local := at.Local()
	minutes := local.Hour()*60 + local.Minute()
	for _, window := range windows {
		start, startOK := parseClock(window.Start)
		end, endOK := parseClock(window.End)
		if !startOK || !endOK {
			continue
		}
		if start == end {
			return window.Threshold
		}
		if start < end {
			if minutes >= start && minutes < end {
				return window.Threshold
			}
			continue
		}
		// Wrap-around window, e.g. 22:00 -> 06:00.
		if minutes >= start || minutes < end {
			return window.Threshold
		}
	}
	return fallback
}

// parseClock parses "HH:MM" into minutes since midnight.
func parseClock(raw string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(raw), ":")
	if len(parts) != 2 {
		return 0, false
	}
	hour, hourErr := strconv.Atoi(parts[0])
	minute, minuteErr := strconv.Atoi(parts[1])
	if hourErr != nil || minuteErr != nil || hour < 0 || hour > 23 || minute < 0 || minute > 59 {
		return 0, false
	}
	return hour*60 + minute, true
}

// prune bounds the dedupe/pending maps so a long-running process cannot leak keys.
func (e *Engine) prune(now time.Time) {
	if len(e.last) >= 4096 {
		for key, seen := range e.last {
			if now.Sub(seen) > 10*e.window {
				delete(e.last, key)
			}
		}
	}
	if len(e.pending) >= 4096 {
		for key, streak := range e.pending {
			if now.Sub(streak.last) > time.Minute {
				delete(e.pending, key)
			}
		}
	}
}

// ProjectToWorld resolves a detection's world position. Priority follows
// docs/API_P1.md: explicit world coordinates, then the camera calibration
// matrix, then the P0 fallback along the optical axis. The returned source is
// "world", "calibration", "fallback" or "none".
func ProjectToWorld(camera model.Camera, detection model.Detection) (x, y, z float64, source string) {
	if detection.World != nil {
		return detection.World.X, detection.World.Y, detection.World.Z, "world"
	}
	if camera.Calibration != nil {
		px := (detection.BBox[0] + detection.BBox[2]) / 2 * PixelWidth
		py := detection.BBox[3] * PixelHeight
		if wx, wy, ok := project(camera.Calibration.Matrix, px, py); ok {
			return wx, wy, 0, "calibration"
		}
	}
	return camera.X + math.Sin(radians(camera.Heading))*FallbackDistanceM,
		camera.Y + math.Cos(radians(camera.Heading))*FallbackDistanceM, 0, "fallback"
}

func project(matrix [3][3]float64, px, py float64) (float64, float64, bool) {
	w := matrix[2][0]*px + matrix[2][1]*py + matrix[2][2]
	if math.Abs(w) < 1e-9 {
		return 0, 0, false
	}
	x := (matrix[0][0]*px + matrix[0][1]*py + matrix[0][2]) / w
	y := (matrix[1][0]*px + matrix[1][1]*py + matrix[1][2]) / w
	if math.IsNaN(x) || math.IsNaN(y) || math.IsInf(x, 0) || math.IsInf(y, 0) {
		return 0, 0, false
	}
	return x, y, true
}

// inROI tests whether the detection's ground-contact point (bbox bottom center,
// normalized image coordinates) lies inside the configured polygon.
func inROI(polygon [][2]float64, bbox [4]float64) bool {
	x := (bbox[0] + bbox[2]) / 2
	y := bbox[3]
	inside := false
	for i, j := 0, len(polygon)-1; i < len(polygon); j, i = i, i+1 {
		xi, yi := polygon[i][0], polygon[i][1]
		xj, yj := polygon[j][0], polygon[j][1]
		intersects := (yi > y) != (yj > y) && x < (xj-xi)*(y-yi)/(yj-yi)+xi
		if intersects {
			inside = !inside
		}
	}
	return inside
}

func radians(degrees float64) float64 { return degrees * math.Pi / 180 }

func newEventID() string {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "evt_task"
	}
	return "evt_" + hex.EncodeToString(raw[:])
}
