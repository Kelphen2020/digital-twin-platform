package recording

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/media"
)

func writeScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("write script %s: %v", name, err)
	}
	return path
}

func TestConfigDefaults(t *testing.T) {
	cfg := Config{}.withDefaults()
	if cfg.FFmpeg != "ffmpeg" || cfg.FFprobe != "ffprobe" || cfg.Dir != "data/recordings" {
		t.Fatalf("defaults wrong: %+v", cfg)
	}
	if cfg.SegmentSeconds != 60 || cfg.MinFileAge != 2500*time.Millisecond || cfg.MaxBackoff != 10*time.Second {
		t.Fatalf("timing defaults wrong: %+v", cfg)
	}
	custom := Config{FFmpeg: "x", FFprobe: "y", Dir: "/tmp", SegmentSeconds: 5, MinFileAge: time.Second, MaxBackoff: time.Second}.withDefaults()
	if custom.SegmentSeconds != 5 || custom.MinFileAge != time.Second {
		t.Fatalf("explicit values overwritten: %+v", custom)
	}
}

func TestFFmpegArgs(t *testing.T) {
	rec := New(Config{Dir: t.TempDir(), SegmentSeconds: 20})
	dir := filepath.Join(rec.Dir(), "cam_001")
	args := rec.ffmpegArgs(Source{CameraID: "cam_001", Protocol: media.ProtocolRTSP, URL: "rtsp://u:p@h/s"}, dir)
	joined := strings.Join(args, " ")
	for _, want := range []string{"-rtsp_transport tcp", "rtsp://u:p@h/s", "-f segment", "-segment_time 20", "-strftime 1", "-reset_timestamps 1"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("rtsp args missing %q: %s", want, joined)
		}
	}
	if !strings.HasSuffix(joined, filepath.Join(dir, "%Y%m%dT%H%M%SZ.mp4")) {
		t.Fatalf("output pattern missing: %s", joined)
	}
	test := rec.ffmpegArgs(Source{CameraID: "cam_001", Protocol: media.ProtocolTest}, dir)
	if !strings.Contains(strings.Join(test, " "), "testsrc2=size=640x360:rate=15") {
		t.Fatalf("test source args missing: %v", test)
	}
	file := rec.ffmpegArgs(Source{CameraID: "cam_001", Protocol: media.ProtocolFile, URL: "/tmp/a.mp4"}, dir)
	if !strings.Contains(strings.Join(file, " "), "-stream_loop -1") {
		t.Fatalf("file args missing loop: %v", file)
	}
}

func TestLastLogLine(t *testing.T) {
	dir := t.TempDir()
	if got := lastLogLine(filepath.Join(dir, "missing.log")); got != "" {
		t.Fatalf("missing log should be empty: %q", got)
	}
	path := filepath.Join(dir, "ffmpeg.log")
	if err := os.WriteFile(path, []byte("\nfirst\n\nlast line  \n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := lastLogLine(path); got != "last line" {
		t.Fatalf("unexpected last line: %q", got)
	}
}

// P55: Scan discovers finalized segments, probes their duration and honours the
// MinFileAge guard (so an in-progress segment is not indexed).
func TestScanSegments(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "cam_001")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	fakeProbe := writeScript(t, root, "ffprobe", "echo 12.5")
	first := filepath.Join(dir, "20261227T100000Z.mp4")
	second := filepath.Join(dir, "20261227T100030Z.mp4")
	fresh := filepath.Join(dir, "20261227T100100Z.mp4")
	for _, p := range []string{first, second, fresh} {
		if err := os.WriteFile(p, []byte("0123456789"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	old := time.Now().Add(-time.Hour)
	for _, p := range []string{first, second} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatalf("chtimes: %v", err)
		}
	}
	// Unparseable name and a non-mp4 file must be ignored.
	_ = os.WriteFile(filepath.Join(dir, "junk.txt"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "not-a-timestamp.mp4"), []byte("x"), 0o644)

	rec := New(Config{Dir: root, FFprobe: fakeProbe, MinFileAge: 2 * time.Second})
	files := rec.Scan(context.Background(), "cam_001", map[string]bool{"cam_001/20261227T100030Z.mp4": true})
	if len(files) != 1 {
		t.Fatalf("expected exactly the first finalized, unknown segment, got %+v", files)
	}
	got := files[0]
	if got.FileName != "cam_001/20261227T100000Z.mp4" {
		t.Fatalf("unexpected file name: %q", got.FileName)
	}
	wantStart := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	if !got.StartedAt.Equal(wantStart) {
		t.Fatalf("started_at = %s, want %s", got.StartedAt, wantStart)
	}
	if got.DurationSeconds != 12.5 || got.SizeBytes != 10 {
		t.Fatalf("duration/size wrong: %+v", got)
	}

	// With MinFileAge=0 the fresh file appears too.
	rec2 := New(Config{Dir: root, FFprobe: fakeProbe, MinFileAge: 1 * time.Nanosecond})
	if files := rec2.Scan(context.Background(), "cam_001", nil); len(files) != 3 {
		t.Fatalf("expected 3 segments with no age guard, got %d", len(files))
	}
	// A missing camera directory is simply empty.
	if files := rec2.Scan(context.Background(), "missing", nil); len(files) != 0 {
		t.Fatalf("missing camera should scan empty: %+v", files)
	}
}

// P55: a failing fake ffmpeg drives the recorder to error with stderr captured.
func TestRecorderFailingBinary(t *testing.T) {
	dir := t.TempDir()
	fail := writeScript(t, dir, "ffmpeg-fail", "echo 'device busy' >&2; exit 1")
	rec := New(Config{FFmpeg: fail, FFprobe: fail, Dir: filepath.Join(dir, "rec"), MaxBackoff: 50 * time.Millisecond})
	defer rec.Close()
	rec.Apply(Source{CameraID: "cam_x", Protocol: media.ProtocolTest, URL: "testsrc2"})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, ok := rec.StatusOf("cam_x")
		if ok && status.State == StateError && strings.Contains(status.Error, "device busy") && status.Restarts >= 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	status, _ := rec.StatusOf("cam_x")
	t.Fatalf("recorder never reported error: %+v", status)
}

// P55: a fake ffmpeg that keeps running reports StateRecording and is listed by Status.
func TestRecorderRunningState(t *testing.T) {
	dir := t.TempDir()
	fake := writeScript(t, dir, "ffmpeg-run", "exec sleep 30")
	rec := New(Config{FFmpeg: fake, FFprobe: fake, Dir: filepath.Join(dir, "rec")})
	defer rec.Close()
	rec.Apply(Source{CameraID: "cam_a", Protocol: media.ProtocolTest})
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if status, ok := rec.StatusOf("cam_a"); ok && status.State == StateRecording && status.PID > 0 {
			if list := rec.Status(); len(list) != 1 || list[0].CameraID != "cam_a" {
				t.Fatalf("unexpected status list: %+v", list)
			}
			rec.Stop("cam_a")
			if _, still := rec.StatusOf("cam_a"); still {
				t.Fatal("worker should be gone after Stop")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	status, _ := rec.StatusOf("cam_a")
	t.Fatalf("recorder never reached recording state: %+v", status)
}

func TestApplyGuards(t *testing.T) {
	rec := New(Config{Dir: t.TempDir()})
	defer rec.Close()
	rec.Apply(Source{CameraID: "bad_proto", Protocol: "ftp", URL: "ftp://x"})
	rec.Apply(Source{CameraID: "empty_url", Protocol: media.ProtocolRTSP, URL: ""})
	if _, ok := rec.StatusOf("bad_proto"); ok {
		t.Fatal("invalid protocol must not start a recorder")
	}
	if _, ok := rec.StatusOf("empty_url"); ok {
		t.Fatal("empty URL must not start a recorder")
	}
	noBin := New(Config{FFmpeg: "/nonexistent/ffmpeg", Dir: t.TempDir()})
	if noBin.Available() {
		t.Fatal("bogus binary should be unavailable")
	}
	noBin.Apply(Source{CameraID: "cam", Protocol: media.ProtocolTest, URL: "testsrc2"})
	if _, ok := noBin.StatusOf("cam"); ok {
		t.Fatal("recorder without ffmpeg must not create workers")
	}
	noBin.Close()
	noBin.Close() // idempotent
	rec.Close()
	rec.Apply(Source{CameraID: "after_close", Protocol: media.ProtocolTest, URL: "testsrc2"})
	if _, ok := rec.StatusOf("after_close"); ok {
		t.Fatal("Apply after Close must be a no-op")
	}
}

func requireRealFFmpeg(t *testing.T) *Recorder {
	t.Helper()
	rec := New(Config{Dir: t.TempDir(), SegmentSeconds: 2, MinFileAge: 500 * time.Millisecond})
	if !rec.Available() {
		t.Skip("ffmpeg is not available on this host")
	}
	return rec
}

// P55: real ffmpeg records a test source into finalized MP4 segments.
func TestRealRecordingProducesSegments(t *testing.T) {
	rec := requireRealFFmpeg(t)
	defer rec.Close()
	rec.Apply(Source{CameraID: "cam_real", Protocol: media.ProtocolTest, URL: "testsrc2"})
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if status, ok := rec.StatusOf("cam_real"); ok && status.State == StateError {
			t.Fatalf("recorder failed: %+v", status)
		}
		files, _ := filepath.Glob(filepath.Join(rec.Dir(), "cam_real", "*.mp4"))
		if len(files) >= 1 {
			info, err := os.Stat(files[0])
			if err == nil && time.Since(info.ModTime()) > 700*time.Millisecond {
				rec.Stop("cam_real")
				segments := rec.Scan(context.Background(), "cam_real", nil)
				if len(segments) == 0 {
					t.Fatalf("Scan found no segments in %v", files)
				}
				if segments[0].DurationSeconds <= 0 {
					t.Fatalf("segment duration not probed: %+v", segments[0])
				}
				if segments[0].SizeBytes <= 0 {
					t.Fatalf("segment size missing: %+v", segments[0])
				}
				return
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatal("no recording segment was produced within 30s")
}
