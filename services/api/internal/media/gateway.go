// Package media runs one ffmpeg process per camera source and republishes it as
// HLS so the web client can play real RTSP / HLS / local-file inputs through the
// same <video> pipeline as the built-in demo stream (P53.0).
//
// The gateway is intentionally small: it supervises ffmpeg, exposes per-camera
// state, and restarts crashed processes with backoff. It never proxies bytes
// itself — the API serves the generated HLS directory as static files.
package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"digital-twin-platform/api/internal/model"
)

// Supported protocols. `onvif` and `gb28181` are resolved to an RTSP URL by the
// P56 adapters before reaching the gateway; this package accepts the direct
// source types below.
const (
	ProtocolRTSP = "rtsp"
	ProtocolHLS  = "hls"
	ProtocolFile = "file"
	ProtocolTest = "test"
)

// ValidProtocol reports whether p is accepted by the gateway.
func ValidProtocol(p string) bool {
	switch p {
	case ProtocolRTSP, ProtocolHLS, ProtocolFile, ProtocolTest:
		return true
	default:
		return false
	}
}

// Worker states reported by Status.
const (
	StateIdle     = "idle"
	StateStarting = "starting"
	StateLive     = "live"
	StateError    = "error"
	StateStopped  = "stopped"
)

// Config configures the gateway.
type Config struct {
	// FFmpeg and FFprobe are binary names or absolute paths. Empty uses "ffmpeg"/"ffprobe".
	FFmpeg  string
	FFprobe string
	// HLSRoot is the directory that receives <cameraID>/index.m3u8.
	HLSRoot string
	// Transcode forces libx264 transcoding for every input; when false RTSP/HLS
	// inputs are copied when possible (cheaper) and file/test inputs transcode.
	Transcode bool
	// SegmentSeconds / ListSize control the HLS playlist window.
	SegmentSeconds int
	ListSize       int
	// MaxBackoff caps restart delay after a crashing source.
	MaxBackoff time.Duration
	// StaleAfter marks a playlist as stalled when it has not been refreshed.
	StaleAfter time.Duration
}

// Defaults applied to a zero Config.
func (c Config) withDefaults() Config {
	if c.FFmpeg == "" {
		c.FFmpeg = "ffmpeg"
	}
	if c.FFprobe == "" {
		c.FFprobe = "ffprobe"
	}
	if c.HLSRoot == "" {
		c.HLSRoot = "data/media/hls"
	}
	if c.SegmentSeconds <= 0 {
		c.SegmentSeconds = 2
	}
	if c.ListSize <= 0 {
		c.ListSize = 6
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = 10 * time.Second
	}
	if c.StaleAfter <= 0 {
		c.StaleAfter = 15 * time.Second
	}
	return c
}

// Source identifies one camera input.
type Source struct {
	CameraID string
	Protocol string
	URL      string
}

// Status is the runtime snapshot of one camera's media worker.
type Status struct {
	CameraID  string     `json:"camera_id"`
	Protocol  string     `json:"protocol"`
	SourceURL string     `json:"source_url"`
	State     string     `json:"state"`
	HLSURL    string     `json:"hls_url"`
	Restarts  int        `json:"restarts"`
	PID       int        `json:"pid,omitempty"`
	Error     string     `json:"error,omitempty"`
	StartedAt *time.Time `json:"started_at,omitempty"`
	UpdatedAt time.Time  `json:"updated_at"`
}

// ProbeResult is the ffprobe summary shown in the admin UI.
type ProbeResult struct {
	OK              bool    `json:"ok"`
	Protocol        string  `json:"protocol"`
	Format          string  `json:"format,omitempty"`
	DurationSeconds float64 `json:"duration_seconds,omitempty"`
	VideoCodec      string  `json:"video_codec,omitempty"`
	AudioCodec      string  `json:"audio_codec,omitempty"`
	Width           int     `json:"width,omitempty"`
	Height          int     `json:"height,omitempty"`
	FPS             string  `json:"fps,omitempty"`
	Error           string  `json:"error,omitempty"`
}

type worker struct {
	src      Source
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	hlsDir   string
	mu       sync.Mutex
	state    string
	errMsg   string
	restarts int
	pid      int
	started  time.Time
	updated  time.Time
}

func (w *worker) snapshot() (state, errMsg string, restarts, pid int, started, updated time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.state, w.errMsg, w.restarts, w.pid, w.started, w.updated
}

func (w *worker) setState(state, errMsg string) {
	w.mu.Lock()
	w.state = state
	if errMsg != "" {
		w.errMsg = errMsg
	}
	w.updated = time.Now().UTC()
	w.mu.Unlock()
}

func (w *worker) bumpRestarts() {
	w.mu.Lock()
	w.restarts++
	w.updated = time.Now().UTC()
	w.mu.Unlock()
}

// Gateway supervises one ffmpeg worker per camera.
type Gateway struct {
	cfg     Config
	ffmpeg  string
	ffprobe string

	opMu    sync.Mutex
	mu      sync.Mutex
	workers map[string]*worker
	closed  bool
}

// New builds a gateway. Call Close when done to stop every worker.
func New(cfg Config) *Gateway {
	cfg = cfg.withDefaults()
	return &Gateway{
		cfg:     cfg,
		ffmpeg:  resolveBinary(cfg.FFmpeg, "ffmpeg"),
		ffprobe: resolveBinary(cfg.FFprobe, "ffprobe"),
		workers: make(map[string]*worker),
	}
}

// resolveBinary returns the absolute path of a binary when it can be found in
// PATH or common install locations (Homebrew / usr-local on macOS).
func resolveBinary(name, fallback string) string {
	candidates := []string{name}
	if !strings.ContainsRune(name, os.PathSeparator) {
		candidates = append(candidates,
			"/opt/homebrew/bin/"+fallback,
			"/usr/local/bin/"+fallback,
			"/usr/bin/"+fallback,
		)
	}
	for _, candidate := range candidates {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	return ""
}

// Available reports whether ffmpeg could be located.
func (g *Gateway) Available() bool { return g.ffmpeg != "" }

// HLSRoot returns the directory that holds per-camera HLS output.
func (g *Gateway) HLSRoot() string { return g.cfg.HLSRoot }

// HLSURL is the public path under which the camera's playlist is served.
func HLSURL(cameraID string) string { return "/hls/" + cameraID + "/index.m3u8" }

// Apply starts (or restarts) the worker for src, or removes it when the source
// is empty. It is safe to call repeatedly.
func (g *Gateway) Apply(src Source) {
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.applyLocked(src)
}

func (g *Gateway) applyLocked(src Source) {
	g.mu.Lock()
	old := g.workers[src.CameraID]
	delete(g.workers, src.CameraID)
	g.mu.Unlock()
	if old != nil {
		old.cancel()
		<-old.done
	}
	if g.closed {
		return
	}
	if strings.TrimSpace(src.URL) == "" && src.Protocol != ProtocolTest {
		return
	}
	if !ValidProtocol(src.Protocol) {
		return
	}
	if g.ffmpeg == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := &worker{
		src:     src,
		ctx:     ctx,
		cancel:  cancel,
		done:    make(chan struct{}),
		hlsDir:  filepath.Join(g.cfg.HLSRoot, src.CameraID),
		state:   StateStarting,
		started: time.Now().UTC(),
		updated: time.Now().UTC(),
	}
	g.mu.Lock()
	g.workers[src.CameraID] = w
	g.mu.Unlock()
	go g.run(w)
}

// Stop stops one camera's worker (the source configuration is left untouched
// by the caller; Apply with an empty source clears it).
func (g *Gateway) Stop(cameraID string) {
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.mu.Lock()
	w := g.workers[cameraID]
	delete(g.workers, cameraID)
	g.mu.Unlock()
	if w != nil {
		w.cancel()
		<-w.done
	}
}

// Restart re-applies the last known source for a camera.
func (g *Gateway) Restart(cameraID string) {
	g.opMu.Lock()
	defer g.opMu.Unlock()
	g.mu.Lock()
	w, ok := g.workers[cameraID]
	g.mu.Unlock()
	if !ok || w == nil {
		return
	}
	g.applyLocked(w.src)
}

// Close stops every worker and prevents new ones from starting.
func (g *Gateway) Close() {
	g.opMu.Lock()
	g.mu.Lock()
	g.closed = true
	workers := make([]*worker, 0, len(g.workers))
	for _, w := range g.workers {
		workers = append(workers, w)
	}
	g.workers = make(map[string]*worker)
	g.mu.Unlock()
	g.opMu.Unlock()
	for _, w := range workers {
		w.cancel()
	}
	for _, w := range workers {
		<-w.done
	}
}

// Start applies every camera that has a configured source. Cameras without a
// source are ignored. It is typically called once after the store is ready.
func (g *Gateway) Start(cameras []model.Camera) {
	if !g.Available() {
		return
	}
	for _, cam := range cameras {
		if cam.SourceURL == "" || cam.SourceProtocol == "" {
			continue
		}
		g.Apply(Source{CameraID: cam.ID, Protocol: cam.SourceProtocol, URL: cam.SourceURL})
	}
}

// StatusOf returns the current snapshot for one camera.
func (g *Gateway) StatusOf(cameraID string) (Status, bool) {
	g.mu.Lock()
	w, ok := g.workers[cameraID]
	g.mu.Unlock()
	if !ok || w == nil {
		return Status{}, false
	}
	return g.snapshot(w), true
}

// Snapshot builds a Status from a worker, deriving "live" from playlist freshness.
func (g *Gateway) snapshot(w *worker) Status {
	state, errMsg, restarts, pid, started, updated := w.snapshot()
	status := Status{
		CameraID:  w.src.CameraID,
		Protocol:  w.src.Protocol,
		SourceURL: RedactURL(w.src.URL),
		State:     state,
		HLSURL:    HLSURL(w.src.CameraID),
		Restarts:  restarts,
		PID:       pid,
		Error:     errMsg,
		UpdatedAt: updated,
	}
	if !started.IsZero() {
		t := started
		status.StartedAt = &t
	}
	// A running process whose playlist stopped refreshing is "starting" until the
	// first segments appear; after a stale period it is reported as stalled.
	if state == StateStarting || state == StateLive {
		if fresh, ok := g.playlistFresh(w.hlsDir); ok {
			if fresh {
				status.State = StateLive
			} else if state == StateLive {
				status.State = StateStarting
			}
		} else if time.Since(started) > 2*g.cfg.StaleAfter {
			// The process is alive but never produced a playlist: surface it as an
			// error so the operator does not wait forever on an unreachable source.
			status.State = StateError
			if status.Error == "" {
				status.Error = "no HLS segments produced yet (source unreachable or still connecting)"
			}
		}
	}
	return status
}

// playlistFresh reports whether <hlsDir>/index.m3u8 was updated recently.
func (g *Gateway) playlistFresh(hlsDir string) (bool, bool) {
	info, err := os.Stat(filepath.Join(hlsDir, "index.m3u8"))
	if err != nil {
		return false, false
	}
	return time.Since(info.ModTime()) <= g.cfg.StaleAfter, true
}

// run is the worker loop: spawn ffmpeg, wait, restart with backoff until the
// worker context is cancelled.
func (g *Gateway) run(w *worker) {
	defer close(w.done)
	backoff := time.Second
	for {
		if w.ctx.Err() != nil {
			return
		}
		err := g.launch(w)
		if w.ctx.Err() != nil {
			return
		}
		if err != nil {
			w.setState(StateError, err.Error())
		} else {
			w.setState(StateError, "ffmpeg exited unexpectedly")
		}
		w.bumpRestarts()
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < g.cfg.MaxBackoff {
			backoff *= 2
			if backoff > g.cfg.MaxBackoff {
				backoff = g.cfg.MaxBackoff
			}
		}
		w.setState(StateStarting, "")
	}
}

// launch starts one ffmpeg process and blocks until it exits or the worker is
// cancelled. It records the error message on abnormal exit.
func (g *Gateway) launch(w *worker) error {
	if err := os.MkdirAll(w.hlsDir, 0o755); err != nil {
		return fmt.Errorf("create hls dir: %w", err)
	}
	// Remove a stale playlist so "live" is only reported once new segments exist.
	_ = os.Remove(filepath.Join(w.hlsDir, "index.m3u8"))
	cleanupSegments(w.hlsDir)

	args := g.ffmpegArgs(w.src, w.hlsDir)
	cmd := exec.CommandContext(w.ctx, g.ffmpeg, args...)
	logPath := filepath.Join(w.hlsDir, "ffmpeg.log")
	logFile, logErr := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if logErr == nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
		defer func() { _ = logFile.Close() }()
	}
	w.setState(StateStarting, "")
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start ffmpeg: %w", err)
	}
	w.mu.Lock()
	w.pid = cmd.Process.Pid
	w.updated = time.Now().UTC()
	w.mu.Unlock()

	waitErr := cmd.Wait()
	w.mu.Lock()
	w.pid = 0
	w.updated = time.Now().UTC()
	w.mu.Unlock()
	if w.ctx.Err() != nil {
		w.setState(StateStopped, "")
		return nil
	}
	message := lastLogLine(logPath)
	if waitErr != nil && message == "" {
		message = waitErr.Error()
	}
	if message == "" {
		message = "ffmpeg exited"
	}
	return errors.New(message)
}

// ffmpegArgs builds the ffmpeg command line for one source.
func (g *Gateway) ffmpegArgs(src Source, hlsDir string) []string {
	args := []string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-y"}
	switch src.Protocol {
	case ProtocolRTSP:
		args = append(args, "-rtsp_transport", "tcp", "-timeout", "5000000", "-i", src.URL)
	case ProtocolHLS:
		args = append(args, "-re", "-user_agent", "dtp-media-gateway", "-i", src.URL)
	case ProtocolFile:
		args = append(args, "-re", "-stream_loop", "-1", "-i", src.URL)
	case ProtocolTest:
		args = append(args,
			"-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=25",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000")
	}
	args = append(args,
		"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p",
		"-g", "50", "-sc_threshold", "0", "-b:v", "1200k", "-maxrate", "1200k", "-bufsize", "2400k",
		"-c:a", "aac", "-b:a", "96k", "-ac", "2", "-ar", "48000")
	args = append(args,
		"-f", "hls",
		"-hls_time", fmt.Sprintf("%d", g.cfg.SegmentSeconds),
		"-hls_list_size", fmt.Sprintf("%d", g.cfg.ListSize),
		"-hls_flags", "delete_segments+independent_segments",
		"-hls_segment_filename", filepath.Join(hlsDir, "seg_%05d.ts"),
		filepath.Join(hlsDir, "index.m3u8"))
	return args
}

// cleanupSegments removes leftover segment files from a previous run.
func cleanupSegments(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".ts") || name == "index.m3u8" {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// lastLogLine returns the last non-empty line of the ffmpeg log, truncated.
func lastLogLine(path string) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			if len(line) > 240 {
				return line[len(line)-240:]
			}
			return line
		}
	}
	return ""
}

// Probe inspects a source with ffprobe and returns codec/size/duration details.
// It is used by the admin UI before saving a source.
func (g *Gateway) Probe(ctx context.Context, protocol, url string) ProbeResult {
	result := ProbeResult{Protocol: protocol}
	if !ValidProtocol(protocol) {
		result.Error = "unsupported protocol"
		return result
	}
	if g.ffprobe == "" {
		result.Error = "ffprobe is not available on this host"
		return result
	}
	if strings.TrimSpace(url) == "" && protocol != ProtocolTest {
		result.Error = "source_url is required"
		return result
	}
	probeCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()

	args := []string{"-v", "error", "-print_format", "json", "-show_format", "-show_streams"}
	switch protocol {
	case ProtocolRTSP:
		args = append(args, "-rtsp_transport", "tcp", "-i", url)
	case ProtocolTest:
		args = append(args, "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=25")
	default:
		args = append(args, "-i", url)
	}
	cmd := exec.CommandContext(probeCtx, g.ffprobe, args...)
	output, err := cmd.Output()
	if err != nil {
		result.Error = probeErrorMessage(err, probeCtx)
		return result
	}
	fillProbeResult(&result, output)
	return result
}

func probeErrorMessage(err error, ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "probe timed out after 8s"
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && len(exitErr.Stderr) > 0 {
		msg := strings.TrimSpace(string(exitErr.Stderr))
		if len(msg) > 240 {
			msg = msg[len(msg)-240:]
		}
		return msg
	}
	return err.Error()
}

// RedactURL hides credentials and common secret query parameters so status
// endpoints never leak source secrets.
func RedactURL(raw string) string {
	if raw == "" {
		return ""
	}
	// Test sources have no URL.
	if strings.HasPrefix(raw, "testsrc") {
		return raw
	}
	if !strings.Contains(raw, "://") {
		return raw
	}
	schemeIdx := strings.Index(raw, "://")
	scheme := raw[:schemeIdx+3]
	rest := raw[schemeIdx+3:]
	// Strip query secrets.
	base, query, hasQuery := strings.Cut(rest, "?")
	// Redact userinfo password.
	if at := strings.LastIndex(base, "@"); at >= 0 {
		userinfo := base[:at]
		host := base[at+1:]
		if colon := strings.Index(userinfo, ":"); colon >= 0 {
			userinfo = userinfo[:colon] + ":***"
		}
		base = userinfo + "@" + host
	}
	if hasQuery && query != "" {
		parts := strings.Split(query, "&")
		for i, part := range parts {
			key := part
			if eq := strings.Index(part, "="); eq >= 0 {
				key = part[:eq]
			}
			switch strings.ToLower(key) {
			case "password", "pass", "pwd", "token", "secret", "key", "access_token":
				parts[i] = key + "=***"
			}
		}
		return scheme + base + "?" + strings.Join(parts, "&")
	}
	if hasQuery {
		return scheme + base + "?"
	}
	return scheme + base
}

// GrabFrame captures one JPEG frame from a camera's live HLS playlist (P61.0).
// It is used by the image-quality diagnostics; callers must ensure the camera
// source is live (a playlist exists). Returns a descriptive error when ffmpeg
// is unavailable or the stream cannot be decoded.
func (g *Gateway) GrabFrame(ctx context.Context, cameraID string) ([]byte, error) {
	if g.ffmpeg == "" {
		return nil, errors.New("ffmpeg is not available on this host")
	}
	playlist := filepath.Join(g.cfg.HLSRoot, cameraID, "index.m3u8")
	if _, err := os.Stat(playlist); err != nil {
		return nil, fmt.Errorf("camera has no live HLS stream (playlist not found): %w", err)
	}
	grabCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	args := []string{
		"-hide_banner", "-loglevel", "error", "-y",
		"-i", playlist,
		"-frames:v", "1", "-q:v", "2",
		"-f", "image2pipe", "-vcodec", "mjpeg", "pipe:1",
	}
	cmd := exec.CommandContext(grabCtx, g.ffmpeg, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(grabCtx.Err(), context.DeadlineExceeded) {
			return nil, errors.New("frame grab timed out")
		}
		return nil, fmt.Errorf("ffmpeg frame grab failed: %v: %s", err, lastLogLine(stderr.String()))
	}
	if stdout.Len() == 0 {
		return nil, errors.New("ffmpeg returned no frame")
	}
	return stdout.Bytes(), nil
}
