package rules

import (
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
)

func p58Detection(class string, confidence float64, bbox [4]float64) model.Detection {
	return model.Detection{Class: class, Confidence: confidence, BBox: bbox}
}

var personBox = [4]float64{0.4, 0.3, 0.5, 0.8} // area 0.05

func p58Config() model.CameraRules {
	cfg := model.DefaultCameraRules("cam_001")
	cfg.DedupeSeconds = 5
	return cfg
}

func TestConfirmFramesRequiresConsecutiveHits(t *testing.T) {
	engine := New(5 * time.Second)
	cfg := p58Config()
	cfg.ConfirmFrames = 3
	cfg.ConfirmWindowSeconds = 10
	base := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	det := []model.Detection{p58Detection("person", 0.9, personBox)}

	if result := engine.Evaluate(testCamera(), cfg, det, base); len(result.Events) != 0 || result.Dropped != 1 {
		t.Fatalf("hit 1/3 must be dropped: %+v", result)
	}
	if result := engine.Evaluate(testCamera(), cfg, det, base.Add(2*time.Second)); len(result.Events) != 0 {
		t.Fatalf("hit 2/3 must be dropped: %+v", result)
	}
	result := engine.Evaluate(testCamera(), cfg, det, base.Add(4*time.Second))
	if len(result.Events) != 1 {
		t.Fatalf("hit 3/3 must emit: %+v", result)
	}
	// After emitting, the dedupe window (5s) still suppresses an immediate repeat.
	if result := engine.Evaluate(testCamera(), cfg, det, base.Add(6*time.Second)); len(result.Events) != 0 {
		t.Fatalf("repeat within dedupe must be dropped: %+v", result)
	}
	// A new streak after the dedupe window needs 3 more hits.
	if result := engine.Evaluate(testCamera(), cfg, det, base.Add(10*time.Second)); len(result.Events) != 0 {
		t.Fatalf("new streak hit 1/3 must be dropped: %+v", result)
	}
	if result := engine.Evaluate(testCamera(), cfg, det, base.Add(12*time.Second)); len(result.Events) != 0 {
		t.Fatalf("new streak hit 2/3 must be dropped: %+v", result)
	}
	if result := engine.Evaluate(testCamera(), cfg, det, base.Add(14*time.Second)); len(result.Events) != 1 {
		t.Fatalf("new streak hit 3/3 must emit: %+v", result)
	}
}

func TestConfirmStreakResetsAfterGap(t *testing.T) {
	engine := New(5 * time.Second)
	cfg := p58Config()
	cfg.ConfirmFrames = 2
	cfg.ConfirmWindowSeconds = 3
	base := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	det := []model.Detection{p58Detection("vehicle", 0.9, personBox)}
	if result := engine.Evaluate(testCamera(), cfg, det, base); len(result.Events) != 0 {
		t.Fatalf("first hit dropped: %+v", result)
	}
	// Gap of 5s > confirm window 3s → streak restarts, still no event.
	if result := engine.Evaluate(testCamera(), cfg, det, base.Add(5*time.Second)); len(result.Events) != 0 {
		t.Fatalf("streak should reset after gap: %+v", result)
	}
	if result := engine.Evaluate(testCamera(), cfg, det, base.Add(6*time.Second)); len(result.Events) != 1 {
		t.Fatalf("second consecutive hit should emit: %+v", result)
	}
}

func TestMinTrackSeconds(t *testing.T) {
	engine := New(5 * time.Second)
	cfg := p58Config()
	cfg.MinTrackSeconds = 4
	base := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	det := []model.Detection{p58Detection("person", 0.9, personBox)}
	if result := engine.Evaluate(testCamera(), cfg, det, base); len(result.Events) != 0 {
		t.Fatalf("track age 0s must not emit: %+v", result)
	}
	if result := engine.Evaluate(testCamera(), cfg, det, base.Add(2*time.Second)); len(result.Events) != 0 {
		t.Fatalf("track age 2s must not emit: %+v", result)
	}
	if result := engine.Evaluate(testCamera(), cfg, det, base.Add(4*time.Second)); len(result.Events) != 1 {
		t.Fatalf("track age 4s should emit: %+v", result)
	}
}

func TestBoxAreaBounds(t *testing.T) {
	cases := []struct {
		name string
		bbox [4]float64
		want int
	}{
		{"too small", [4]float64{0.40, 0.40, 0.44, 0.44}, 0}, // area 0.0016
		{"inside", [4]float64{0.30, 0.30, 0.60, 0.60}, 1},    // area 0.09
		{"too large", [4]float64{0.0, 0.0, 0.9, 0.9}, 0},     // area 0.81
	}
	for _, c := range cases {
		engine := New(5 * time.Second)
		cfg := p58Config()
		cfg.MinBoxArea = 0.02
		cfg.MaxBoxArea = 0.40
		result := engine.Evaluate(testCamera(), cfg, []model.Detection{p58Detection("person", 0.9, c.bbox)}, time.Now())
		if len(result.Events) != c.want {
			t.Fatalf("%s: events=%d want %d (dropped=%d)", c.name, len(result.Events), c.want, result.Dropped)
		}
	}
}

func TestTimeThresholdWindow(t *testing.T) {
	// 23:30 local falls inside the 22:00–06:00 wrap-around window; the base
	// threshold is 0.6 but the window raises it to 0.85.
	night := time.Date(2026, 1, 1, 23, 30, 0, 0, time.Local)
	noon := time.Date(2026, 1, 1, 12, 0, 0, 0, time.Local)
	cfg := p58Config()
	cfg.TimeThresholds = []model.CameraTimeThreshold{{Start: "22:00", End: "06:00", Threshold: 0.85}}
	low := []model.Detection{p58Detection("person", 0.7, personBox)}
	high := []model.Detection{p58Detection("person", 0.9, personBox)}

	engine := New(5 * time.Second)
	if result := engine.Evaluate(testCamera(), cfg, low, night); len(result.Events) != 0 {
		t.Fatalf("0.7 should be below the night threshold 0.85: %+v", result)
	}
	engine = New(5 * time.Second)
	if result := engine.Evaluate(testCamera(), cfg, high, night); len(result.Events) != 1 {
		t.Fatalf("0.9 should pass the night threshold: %+v", result)
	}
	engine = New(5 * time.Second)
	if result := engine.Evaluate(testCamera(), cfg, low, noon); len(result.Events) != 1 {
		t.Fatalf("at noon the base threshold 0.6 applies: %+v", result)
	}
	// A non-wrapping day window (06:00–22:00) must not match 23:30.
	cfg.TimeThresholds = []model.CameraTimeThreshold{{Start: "06:00", End: "22:00", Threshold: 0.95}}
	engine = New(5 * time.Second)
	if result := engine.Evaluate(testCamera(), cfg, low, night); len(result.Events) != 1 {
		t.Fatalf("out-of-window detection should use base threshold: %+v", result)
	}
	// Malformed windows are ignored (fallback threshold).
	cfg.TimeThresholds = []model.CameraTimeThreshold{{Start: "bad", End: "06:00", Threshold: 0.99}}
	engine = New(5 * time.Second)
	if result := engine.Evaluate(testCamera(), cfg, low, night); len(result.Events) != 1 {
		t.Fatalf("malformed window should be ignored: %+v", result)
	}
}

func TestConfirmDoesNotAffectDefaultRules(t *testing.T) {
	cfg := model.DefaultCameraRules("cam_001")
	if cfg.ConfirmFrames != 1 || cfg.ConfirmWindowSeconds != 10 || cfg.MinTrackSeconds != 0 {
		t.Fatalf("default confirm fields wrong: %+v", cfg)
	}
	engine := New(5 * time.Second)
	result := engine.Evaluate(testCamera(), cfg, []model.Detection{p58Detection("person", 0.9, personBox)}, time.Now())
	if len(result.Events) != 1 {
		t.Fatalf("default rules must emit immediately (no confirmation): %+v", result)
	}
}
