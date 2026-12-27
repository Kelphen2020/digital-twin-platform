package api

import (
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
)

func TestNextReportRunWeekly(t *testing.T) {
	loc := time.Local
	sch := model.ReportSchedule{Enabled: true, Frequency: "weekly", Weekday: 1, Hour: 9, Minute: 0}
	// Monday 08:00 → same day 09:00.
	mondayMorning := time.Date(2026, 12, 28, 8, 0, 0, 0, loc)
	want := time.Date(2026, 12, 28, 9, 0, 0, 0, loc).UTC()
	if got := nextReportRun(sch, mondayMorning); !got.Equal(want) {
		t.Fatalf("monday morning: got %v want %v", got, want)
	}
	// Monday 10:00 → next Monday 09:00.
	mondayLate := time.Date(2026, 12, 28, 10, 0, 0, 0, loc)
	wantNext := time.Date(2027, 1, 4, 9, 0, 0, 0, loc).UTC()
	if got := nextReportRun(sch, mondayLate); !got.Equal(wantNext) {
		t.Fatalf("monday late: got %v want %v", got, wantNext)
	}
	// Sunday 23:00 → Monday 09:00 the following day.
	sunday := time.Date(2026, 12, 27, 23, 0, 0, 0, loc)
	if got := nextReportRun(sch, sunday); !got.Equal(want) {
		t.Fatalf("sunday: got %v want %v", got, want)
	}
	// Sunday target (ISO 7) works too.
	sch.Weekday = 7
	sundaySchedule := time.Date(2026, 12, 28, 0, 0, 0, 0, loc) // Monday
	wantSunday := time.Date(2027, 1, 3, 9, 0, 0, 0, loc).UTC()
	if got := nextReportRun(sch, sundaySchedule); !got.Equal(wantSunday) {
		t.Fatalf("sunday target: got %v want %v", got, wantSunday)
	}
	// LastRunAt drives the next occurrence; disabled → zero.
	last := time.Date(2026, 12, 28, 9, 0, 0, 0, loc) // exactly at the schedule slot
	sch.Weekday = 1
	sch.LastRunAt = &last
	if got := nextReportRun(sch, time.Date(2026, 12, 28, 9, 0, 1, 0, loc)); !got.Equal(wantNext) {
		t.Fatalf("after last run: got %v want %v", got, wantNext)
	}
	sch.LastRunAt = nil
	sch.Enabled = false
	if got := nextReportRun(sch, mondayMorning); !got.IsZero() {
		t.Fatalf("disabled schedule should return zero, got %v", got)
	}
}

func TestNextReportRunMonthly(t *testing.T) {
	loc := time.Local
	sch := model.ReportSchedule{Enabled: true, Frequency: "monthly", DayOfMonth: 1, Hour: 8, Minute: 30}
	ref := time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	want := time.Date(2027, 1, 1, 8, 30, 0, 0, loc).UTC()
	if got := nextReportRun(sch, ref); !got.Equal(want) {
		t.Fatalf("monthly Jan 1: got %v want %v", got, want)
	}
	sch.DayOfMonth = 25
	want = time.Date(2026, 12, 25, 8, 30, 0, 0, loc).UTC()
	if got := nextReportRun(sch, ref); !got.Equal(want) {
		t.Fatalf("monthly Dec 25: got %v want %v", got, want)
	}
	// Out-of-range day falls back to the 1st.
	sch.DayOfMonth = 31
	want = time.Date(2027, 1, 1, 8, 30, 0, 0, loc).UTC()
	if got := nextReportRun(sch, ref); !got.Equal(want) {
		t.Fatalf("monthly invalid day fallback: got %v want %v", got, want)
	}
}

func TestTrailingReportWindow(t *testing.T) {
	now := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	from, to := trailingReportWindow("weekly", now)
	if !to.Equal(now) || now.Sub(from) != 7*24*time.Hour {
		t.Fatalf("weekly window: %v ~ %v", from, to)
	}
	from, to = trailingReportWindow("monthly", now)
	if !to.Equal(now) || now.Sub(from) != 30*24*time.Hour {
		t.Fatalf("monthly window: %v ~ %v", from, to)
	}
}

func TestSafetyMetricsFinalize(t *testing.T) {
	m := (&safetyMetrics{events: 10, critical: 2, warn: 3, info: 5, closed: 8, escalated: 1, fp: 2, confirmed: 8}).finalize()
	if m.closedRate != 0.8 || m.fpRate != 0.2 {
		t.Fatalf("rates wrong: %+v", m)
	}
	// 100 - 12 - 6 - 2.5 - 4 - 1 - 3 = 71.5
	if m.score != 71.5 {
		t.Fatalf("score = %v want 71.5", m.score)
	}
	empty := (&safetyMetrics{}).finalize()
	if empty.score != 100 {
		t.Fatalf("empty group should score 100: %v", empty.score)
	}
	worst := (&safetyMetrics{events: 50, critical: 40}).finalize()
	if worst.score != 0 {
		t.Fatalf("score should clamp to 0: %v", worst.score)
	}
}

func TestDeviceScore(t *testing.T) {
	online := model.Camera{ID: "c1", Status: "online"}
	degraded := model.Camera{ID: "c2", Status: "degraded"}
	offline := model.Camera{ID: "c3", Status: "offline"}
	clean := maintenanceComputed{WarrantyStatus: "ok", MaintenanceStatus: "ok"}
	base := deviceScore(online, nil, 0, 0, recordingCameraIntegrity{}, clean)
	if base != 95 { // no quality check → -5
		t.Fatalf("base score = %v want 95", base)
	}
	okCheck := model.QualityCheck{Status: "ok", Score: 100}
	if got := deviceScore(online, &okCheck, 0, 0, recordingCameraIntegrity{}, clean); got != 100 {
		t.Fatalf("clean online score = %v", got)
	}
	failed := model.QualityCheck{Status: "failed", Score: 35}
	// online 100 - 20 (failed latest) - 3 (one extra failed in window) - 3 (one open ticket) = 74
	if got := deviceScore(online, &failed, 2, 1, recordingCameraIntegrity{}, clean); got != 74 {
		t.Fatalf("failed score = %v want 74", got)
	}
	if got := deviceScore(degraded, &failed, 2, 1, recordingCameraIntegrity{}, clean); got != 64 {
		t.Fatalf("degraded score = %v want 64", got)
	}
	if got := deviceScore(offline, &okCheck, 0, 0, recordingCameraIntegrity{}, maintenanceComputed{WarrantyStatus: "expired", MaintenanceStatus: "overdue"}); got != 60 {
		t.Fatalf("offline score = %v want 60", got)
	}
	recGap := recordingCameraIntegrity{Status: "gap"}
	recOn := model.Camera{ID: "c4", Status: "online", RecordEnabled: true}
	if got := deviceScore(recOn, &okCheck, 0, 0, recGap, clean); got != 85 {
		t.Fatalf("recording gap score = %v want 85", got)
	}
	warning := model.QualityCheck{Status: "warning", Score: 75}
	if got := deviceScore(online, &warning, 0, 0, recordingCameraIntegrity{Status: "disabled"}, clean); got != 92 {
		t.Fatalf("warning score = %v want 92", got)
	}
}
