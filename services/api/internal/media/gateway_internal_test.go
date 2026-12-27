package media

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"digital-twin-platform/api/internal/model"
)

// writeScript creates an executable POSIX shell script used as a stand-in for
// ffmpeg/ffprobe so the gateway can be tested on hosts (or CI images) without
// ffmpeg installed.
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
	if cfg.FFmpeg != "ffmpeg" || cfg.FFprobe != "ffprobe" || cfg.HLSRoot != "data/media/hls" {
		t.Fatalf("binary/root defaults wrong: %+v", cfg)
	}
	if cfg.SegmentSeconds != 2 || cfg.ListSize != 6 || cfg.MaxBackoff != 10*time.Second || cfg.StaleAfter != 15*time.Second {
		t.Fatalf("timing defaults wrong: %+v", cfg)
	}
	custom := Config{FFmpeg: "x", FFprobe: "y", HLSRoot: "/tmp", SegmentSeconds: 4, ListSize: 3, MaxBackoff: time.Second, StaleAfter: time.Second}.withDefaults()
	if custom.FFmpeg != "x" || custom.SegmentSeconds != 4 || custom.ListSize != 3 {
		t.Fatalf("explicit config overwritten: %+v", custom)
	}
}

func TestResolveBinary(t *testing.T) {
	dir := t.TempDir()
	script := writeScript(t, dir, "fake-ffmpeg", "exit 0")
	if got := resolveBinary(script, "ffmpeg"); got != script {
		t.Fatalf("explicit path should resolve to itself, got %q", got)
	}
	if got := resolveBinary(filepath.Join(dir, "missing"), "ffmpeg"); got != "" {
		t.Fatalf("missing explicit path should be empty, got %q", got)
	}
	// A bare name resolves through PATH (the temp dir is added by the test).
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if got := resolveBinary("fake-ffmpeg", "ffmpeg"); got != script {
		t.Fatalf("bare name should resolve through PATH, got %q", got)
	}
}

func TestFfmpegArgsPerProtocol(t *testing.T) {
	gw := &Gateway{cfg: Config{}.withDefaults()}
	root := t.TempDir()

	rtsp := gw.ffmpegArgs(Source{CameraID: "c", Protocol: ProtocolRTSP, URL: "rtsp://u:p@h/s"}, root)
	if !containsArgPair(rtsp, "-rtsp_transport", "tcp") || !containsArg(rtsp, "rtsp://u:p@h/s") {
		t.Fatalf("rtsp args missing transport/url: %v", rtsp)
	}
	hlsArgs := gw.ffmpegArgs(Source{CameraID: "c", Protocol: ProtocolHLS, URL: "http://h/live.m3u8"}, root)
	if !containsArg(hlsArgs, "-re") || !containsArg(hlsArgs, "http://h/live.m3u8") {
		t.Fatalf("hls args missing -re/url: %v", hlsArgs)
	}
	fileArgs := gw.ffmpegArgs(Source{CameraID: "c", Protocol: ProtocolFile, URL: "/tmp/a.mp4"}, root)
	if !containsArg(fileArgs, "-stream_loop") || !containsArg(fileArgs, "/tmp/a.mp4") {
		t.Fatalf("file args missing loop/url: %v", fileArgs)
	}
	testArgs := gw.ffmpegArgs(Source{CameraID: "c", Protocol: ProtocolTest}, root)
	if !containsArg(testArgs, "testsrc2=size=1280x720:rate=25") {
		t.Fatalf("test args missing lavfi source: %v", testArgs)
	}
	for _, args := range [][]string{rtsp, hlsArgs, fileArgs, testArgs} {
		if args[len(args)-1] != filepath.Join(root, "index.m3u8") {
			t.Fatalf("playlist must be the last argument: %v", args)
		}
		if !containsArgPair(args, "-hls_flags", "delete_segments+independent_segments") {
			t.Fatalf("missing hls flags: %v", args)
		}
	}
}

func containsArg(args []string, want string) bool {
	for _, arg := range args {
		if arg == want {
			return true
		}
	}
	return false
}

func containsArgPair(args []string, first, second string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == first && args[i+1] == second {
			return true
		}
	}
	return false
}

func TestCleanupSegments(t *testing.T) {
	dir := t.TempDir()
	keep := []string{"ffmpeg.log", "notes.txt"}
	for _, name := range append(keep, "seg_00001.ts", "seg_00002.ts", "index.m3u8") {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	cleanupSegments(dir)
	for _, name := range keep {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatalf("%s should be kept: %v", name, err)
		}
	}
	for _, name := range []string{"seg_00001.ts", "seg_00002.ts", "index.m3u8"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Fatalf("%s should be removed", name)
		}
	}
	cleanupSegments(filepath.Join(dir, "missing-dir")) // must not panic
}

func TestLastLogLine(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ffmpeg.log")
	if got := lastLogLine(filepath.Join(dir, "missing.log")); got != "" {
		t.Fatalf("missing file should return empty, got %q", got)
	}
	if err := os.WriteFile(path, []byte("first line\n\nlast  line  \n\n"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := lastLogLine(path); got != "last  line" {
		t.Fatalf("unexpected last line %q", got)
	}
	long := strings.Repeat("a", 500)
	if err := os.WriteFile(path, []byte(long+"\n"), 0o644); err != nil {
		t.Fatalf("write long: %v", err)
	}
	if got := lastLogLine(path); len(got) != 240 {
		t.Fatalf("long line should be truncated to 240 chars, got %d", len(got))
	}
}

// P53: a script that fails immediately must drive the worker into the error
// state with the stderr tail captured.
func TestWorkerFailingBinaryReportsError(t *testing.T) {
	dir := t.TempDir()
	fake := writeScript(t, dir, "ffmpeg-fail", "echo 'cannot open input stream' >&2; exit 1")
	gw := New(Config{FFmpeg: fake, FFprobe: fake, HLSRoot: filepath.Join(dir, "hls"), MaxBackoff: 50 * time.Millisecond})
	defer gw.Close()
	gw.Apply(Source{CameraID: "cam_x", Protocol: ProtocolRTSP, URL: "rtsp://example/stream"})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, ok := gw.StatusOf("cam_x")
		if ok && status.State == StateError && strings.Contains(status.Error, "cannot open input") && status.Restarts >= 1 {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	status, _ := gw.StatusOf("cam_x")
	t.Fatalf("worker never reported error: %+v", status)
}

// P53: a script that writes a playlist and stays alive must be reported live;
// Stop must terminate the worker and Remove it from the map.
func TestWorkerPublishesPlaylistBecomesLive(t *testing.T) {
	dir := t.TempDir()
	fake := writeScript(t, dir, "ffmpeg-ok", `for last; do :; done
printf '#EXTM3U\n#EXT-X-VERSION:3\n' > "$last"
exec sleep 30`)
	gw := New(Config{FFmpeg: fake, FFprobe: fake, HLSRoot: filepath.Join(dir, "hls")})
	defer gw.Close()
	gw.Apply(Source{CameraID: "cam_y", Protocol: ProtocolTest, URL: "testsrc2"})

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		status, ok := gw.StatusOf("cam_y")
		if ok && status.State == StateLive {
			if status.HLSURL != "/hls/cam_y/index.m3u8" || status.PID == 0 {
				t.Fatalf("live status missing hls url/pid: %+v", status)
			}
			// Restart re-applies the same source.
			gw.Restart("cam_y")
			// Empty Apply removes the worker without stopping the gateway.
			gw.Stop("cam_y")
			if _, still := gw.StatusOf("cam_y"); still {
				t.Fatal("worker still present after Stop")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	status, _ := gw.StatusOf("cam_y")
	t.Fatalf("worker never became live: %+v", status)
}

func TestApplyGuards(t *testing.T) {
	gw := New(Config{HLSRoot: t.TempDir()})
	defer gw.Close()
	// Unknown protocol / empty url are ignored without creating a worker.
	gw.Apply(Source{CameraID: "bad_proto", Protocol: "ftp", URL: "ftp://x"})
	gw.Apply(Source{CameraID: "empty_url", Protocol: ProtocolRTSP, URL: ""})
	if _, ok := gw.StatusOf("bad_proto"); ok {
		t.Fatal("invalid protocol must not start a worker")
	}
	if _, ok := gw.StatusOf("empty_url"); ok {
		t.Fatal("empty url must not start a worker")
	}
	// A gateway whose ffmpeg is missing silently ignores Apply.
	noBin := New(Config{FFmpeg: "/nonexistent/ffmpeg", HLSRoot: t.TempDir()})
	noBin.Apply(Source{CameraID: "cam", Protocol: ProtocolTest})
	if _, ok := noBin.StatusOf("cam"); ok {
		t.Fatal("gateway without ffmpeg must not create workers")
	}
	if noBin.Available() {
		t.Fatal("gateway with a bogus path should be unavailable")
	}
	// Start on an unavailable gateway is a no-op.
	noBin.Start([]model.Camera{{ID: "cam", SourceProtocol: "test", SourceURL: "testsrc2"}})
	noBin.Close()
	noBin.Close() // idempotent
	gw.Close()
	// Apply after Close is ignored.
	gw.Apply(Source{CameraID: "after_close", Protocol: ProtocolTest})
	if _, ok := gw.StatusOf("after_close"); ok {
		t.Fatal("Apply after Close must be a no-op")
	}
}

func TestStartAppliesConfiguredOnly(t *testing.T) {
	gw := New(Config{FFmpeg: "/nonexistent/ffmpeg", HLSRoot: t.TempDir()})
	defer gw.Close()
	gw.Start([]model.Camera{
		{ID: "no_source"},
		{ID: "no_protocol", SourceURL: "testsrc2"},
		{ID: "both", SourceProtocol: "test", SourceURL: "testsrc2"},
	})
	// No ffmpeg → nothing starts, but the guard branches are exercised.
	if _, ok := gw.StatusOf("both"); ok {
		t.Fatal("no worker expected without ffmpeg")
	}
}

func TestSnapshotStallAndStoppedStates(t *testing.T) {
	gw := &Gateway{cfg: Config{}.withDefaults(), workers: map[string]*worker{}}
	dir := t.TempDir()

	// Starting, process alive, no playlist yet, recently started → still starting.
	now := time.Now().UTC()
	w := &worker{src: Source{CameraID: "cam_s", Protocol: ProtocolTest}, hlsDir: dir, state: StateStarting, started: now, updated: now}
	if got := gw.snapshot(w); got.State != StateStarting {
		t.Fatalf("fresh starting worker should be starting, got %s", got.State)
	}
	// Starting, never produced a playlist, long past the stale window → error.
	w.started = now.Add(-time.Hour)
	if got := gw.snapshot(w); got.State != StateError || got.Error == "" {
		t.Fatalf("stalled worker should be error with a message: %+v", got)
	}
	// Stopped worker keeps its state.
	w.state = StateStopped
	if got := gw.snapshot(w); got.State != StateStopped {
		t.Fatalf("stopped state lost: %s", got.State)
	}
	// Source credentials are redacted in the snapshot.
	w.src.URL = "rtsp://admin:secret@10.0.0.1/live"
	w.state = StateError
	if got := gw.snapshot(w); strings.Contains(got.SourceURL, "secret@") {
		t.Fatalf("snapshot leaked credentials: %q", got.SourceURL)
	}
	// Fresh playlist + starting state → live.
	freshDir := filepath.Join(dir, "fresh")
	if err := os.MkdirAll(freshDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(freshDir, "index.m3u8"), []byte("#EXTM3U"), 0o644); err != nil {
		t.Fatalf("write playlist: %v", err)
	}
	w2 := &worker{src: Source{CameraID: "cam_l", Protocol: ProtocolTest}, hlsDir: freshDir, state: StateStarting, started: now, updated: now}
	if got := gw.snapshot(w2); got.State != StateLive {
		t.Fatalf("fresh playlist should report live, got %s", got.State)
	}
	// Live state with a stale playlist falls back to starting.
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(freshDir, "index.m3u8"), old, old); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	w2.state = StateLive
	if got := gw.snapshot(w2); got.State != StateStarting {
		t.Fatalf("stale playlist should downgrade live→starting, got %s", got.State)
	}
}

func TestProbeWithFakeFFprobe(t *testing.T) {
	dir := t.TempDir()
	okScript := writeScript(t, dir, "ffprobe-ok", `cat <<'JSON'
{"format":{"format_name":"hls","duration":"12.5"},"streams":[{"codec_type":"video","codec_name":"h264","width":640,"height":360,"r_frame_rate":"30000/1001"},{"codec_type":"audio","codec_name":"aac"}]}
JSON`)
	gw := New(Config{FFmpeg: okScript, FFprobe: okScript, HLSRoot: dir})
	res := gw.Probe(context.Background(), ProtocolHLS, "http://host/live.m3u8")
	if !res.OK || res.Width != 640 || res.Height != 360 || res.VideoCodec != "h264" || res.AudioCodec != "aac" || res.Format != "hls" {
		t.Fatalf("unexpected probe result: %+v", res)
	}
	if res.FPS != "29.97" || res.DurationSeconds != 12.5 {
		t.Fatalf("fps/duration not parsed: %+v", res)
	}

	failScript := writeScript(t, dir, "ffprobe-fail", "echo 'connection refused' >&2; exit 1")
	gwFail := New(Config{FFmpeg: failScript, FFprobe: failScript, HLSRoot: dir})
	bad := gwFail.Probe(context.Background(), ProtocolRTSP, "rtsp://host/x")
	if bad.OK || !strings.Contains(bad.Error, "connection refused") {
		t.Fatalf("failing ffprobe should surface stderr: %+v", bad)
	}

	// Validation branches.
	if got := gw.Probe(context.Background(), "ftp", "ftp://x"); got.OK || got.Error == "" {
		t.Fatalf("unsupported protocol should error: %+v", got)
	}
	if got := gw.Probe(context.Background(), ProtocolHLS, ""); got.OK || got.Error == "" {
		t.Fatalf("empty url should error: %+v", got)
	}
	// Missing ffprobe binary.
	gwNoProbe := New(Config{FFprobe: "/nonexistent/ffprobe", HLSRoot: dir})
	if got := gwNoProbe.Probe(context.Background(), ProtocolTest, ""); got.OK || got.Error == "" {
		t.Fatalf("missing ffprobe should error: %+v", got)
	}
	// Successful test-source probe (lavfi branch) via the fake binary.
	if got := gw.Probe(context.Background(), ProtocolTest, ""); !got.OK {
		t.Fatalf("test protocol probe should succeed: %+v", got)
	}
}

func TestProbeErrorMessageBranches(t *testing.T) {
	timeoutCtx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if got := probeErrorMessage(errors.New("x"), timeoutCtx); !strings.Contains(got, "timed out") {
		t.Fatalf("deadline should map to timeout message, got %q", got)
	}
	if got := probeErrorMessage(errors.New("boom"), context.Background()); got != "boom" {
		t.Fatalf("plain error should be returned: %q", got)
	}
}

func TestFillProbeResultBranches(t *testing.T) {
	// Invalid JSON.
	var bad ProbeResult
	fillProbeResult(&bad, []byte("not-json"))
	if bad.OK || bad.Error == "" {
		t.Fatalf("invalid JSON should error: %+v", bad)
	}
	// No streams at all.
	var empty ProbeResult
	fillProbeResult(&empty, []byte(`{"format":{"format_name":"mpegts"},"streams":[]}`))
	if empty.OK || empty.Error == "" {
		t.Fatalf("no streams should error: %+v", empty)
	}
	// Audio-only source is valid (OK) with no video.
	var audioOnly ProbeResult
	fillProbeResult(&audioOnly, []byte(`{"format":{"format_name":"mp3"},"streams":[{"codec_type":"audio","codec_name":"mp3"}]}`))
	if !audioOnly.OK || audioOnly.AudioCodec != "mp3" || audioOnly.VideoCodec != "" {
		t.Fatalf("audio only probe result wrong: %+v", audioOnly)
	}
	// avg_frame_rate is used when r_frame_rate is absent.
	var fallback ProbeResult
	fillProbeResult(&fallback, []byte(`{"format":{},"streams":[{"codec_type":"video","codec_name":"vp9","avg_frame_rate":"25/1"}]}`))
	if !fallback.OK || fallback.FPS != "25" {
		t.Fatalf("avg_frame_rate fallback wrong: %+v", fallback)
	}
}

func TestFormatFrameRate(t *testing.T) {
	cases := map[string]string{
		"25/1":       "25",
		"30000/1001": "29.97",
		"":           "",
		"nonsense":   "nonsense",
		"10/0":       "10/0",
		"bad/bad":    "bad/bad",
	}
	for in, want := range cases {
		if got := formatFrameRate(in, ""); got != want {
			t.Fatalf("formatFrameRate(%q)=%q, want %q", in, got, want)
		}
	}
	if got := formatFrameRate("", "25/1"); got != "25" {
		t.Fatalf("fallback not used: %q", got)
	}
}
