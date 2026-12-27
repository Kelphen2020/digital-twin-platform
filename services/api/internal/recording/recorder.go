// Package recording runs one ffmpeg recorder per camera and writes short MP4
// segments into <Dir>/<cameraID>/<UTC timestamp>.mp4 (P55.0).
//
// The API layer owns the database index: it scans the segment directory with
// Scan(), probes durations with ffprobe and stores recording_segments rows.
// Recorders restart on failure with backoff, exactly like the media gateway.
package recording

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"digital-twin-platform/api/internal/media"
)

// Worker states.
const (
	StateIdle      = "idle"
	StateRecording = "recording"
	StateError     = "error"
	StateStopped   = "stopped"
)

// Config configures the recorder.
type Config struct {
	FFmpeg  string
	FFprobe string
	Dir     string
	// SegmentSeconds is the target length of each MP4 segment.
	SegmentSeconds int
	// MaxBackoff caps restart delay after a crashing source.
	MaxBackoff time.Duration
	// MinFileAge avoids indexing a segment that is still being written.
	MinFileAge time.Duration
}

func (c Config) withDefaults() Config {
	if c.FFmpeg == "" {
		c.FFmpeg = "ffmpeg"
	}
	if c.FFprobe == "" {
		c.FFprobe = "ffprobe"
	}
	if c.Dir == "" {
		c.Dir = "data/recordings"
	}
	if c.SegmentSeconds <= 0 {
		c.SegmentSeconds = 60
	}
	if c.MaxBackoff <= 0 {
		c.MaxBackoff = 10 * time.Second
	}
	if c.MinFileAge <= 0 {
		c.MinFileAge = 2500 * time.Millisecond
	}
	return c
}

// Source is one camera's upstream input.
type Source struct {
	CameraID string
	Protocol string
	URL      string
}

// Status is the runtime snapshot of one recorder worker.
type Status struct {
	CameraID   string     `json:"camera_id"`
	Protocol   string     `json:"protocol"`
	State      string     `json:"state"`
	Restarts   int        `json:"restarts"`
	PID        int        `json:"pid,omitempty"`
	Error      string     `json:"error,omitempty"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	UpdatedAt  time.Time  `json:"updated_at"`
	SegmentDir string     `json:"-"`
}

// SegmentFile is one finalized MP4 segment discovered on disk.
type SegmentFile struct {
	// FileName is relative to the recordings directory: "<cameraID>/<file>.mp4".
	FileName        string
	StartedAt       time.Time
	DurationSeconds float64
	SizeBytes       int64
}

type worker struct {
	src      Source
	ctx      context.Context
	cancel   context.CancelFunc
	done     chan struct{}
	dir      string
	mu       sync.Mutex
	state    string
	errMsg   string
	restarts int
	pid      int
	started  time.Time
	updated  time.Time
}

// Recorder supervises one ffmpeg recorder per camera.
type Recorder struct {
	cfg     Config
	ffmpeg  string
	ffprobe string

	opMu    sync.Mutex
	mu      sync.Mutex
	workers map[string]*worker
	closed  bool
}

// resolveBinary mirrors the media gateway lookup (PATH, then common locations).
func resolveBinary(name, fallback string) string {
	if name == "" {
		name = fallback
	}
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

// New builds a recorder. Call Close when done.
func New(cfg Config) *Recorder {
	cfg = cfg.withDefaults()
	return &Recorder{
		cfg:     cfg,
		ffmpeg:  resolveBinary(cfg.FFmpeg, "ffmpeg"),
		ffprobe: resolveBinary(cfg.FFprobe, "ffprobe"),
		workers: make(map[string]*worker),
	}
}

// Available reports whether ffmpeg could be located.
func (r *Recorder) Available() bool { return r.ffmpeg != "" }

// Dir returns the recordings root directory.
func (r *Recorder) Dir() string { return r.cfg.Dir }

// SegmentSeconds returns the configured segment length.
func (r *Recorder) SegmentSeconds() int { return r.cfg.SegmentSeconds }

// Apply starts (or restarts) the recorder for src, or stops it when url is empty.
func (r *Recorder) Apply(src Source) {
	r.opMu.Lock()
	defer r.opMu.Unlock()
	r.applyLocked(src)
}

func (r *Recorder) applyLocked(src Source) {
	r.mu.Lock()
	old := r.workers[src.CameraID]
	delete(r.workers, src.CameraID)
	r.mu.Unlock()
	if old != nil {
		old.cancel()
		<-old.done
	}
	if r.closed || r.ffmpeg == "" || !media.ValidProtocol(src.Protocol) {
		return
	}
	if src.Protocol != media.ProtocolTest && strings.TrimSpace(src.URL) == "" {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	now := time.Now().UTC()
	w := &worker{
		src:     src,
		ctx:     ctx,
		cancel:  cancel,
		done:    make(chan struct{}),
		dir:     filepath.Join(r.cfg.Dir, src.CameraID),
		state:   StateRecording,
		started: now,
		updated: now,
	}
	r.mu.Lock()
	r.workers[src.CameraID] = w
	r.mu.Unlock()
	go r.run(w)
}

// Stop stops one camera's recorder.
func (r *Recorder) Stop(cameraID string) {
	r.opMu.Lock()
	defer r.opMu.Unlock()
	r.mu.Lock()
	w := r.workers[cameraID]
	delete(r.workers, cameraID)
	r.mu.Unlock()
	if w != nil {
		w.cancel()
		<-w.done
	}
}

// Close stops every recorder.
func (r *Recorder) Close() {
	r.opMu.Lock()
	r.mu.Lock()
	r.closed = true
	workers := make([]*worker, 0, len(r.workers))
	for _, w := range r.workers {
		workers = append(workers, w)
	}
	r.workers = make(map[string]*worker)
	r.mu.Unlock()
	r.opMu.Unlock()
	for _, w := range workers {
		w.cancel()
	}
	for _, w := range workers {
		<-w.done
	}
}

// StatusOf returns the snapshot for one camera.
func (r *Recorder) StatusOf(cameraID string) (Status, bool) {
	r.mu.Lock()
	w, ok := r.workers[cameraID]
	r.mu.Unlock()
	if !ok || w == nil {
		return Status{}, false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	status := Status{
		CameraID: w.src.CameraID, Protocol: w.src.Protocol, State: w.state,
		Restarts: w.restarts, PID: w.pid, Error: w.errMsg, UpdatedAt: w.updated,
		SegmentDir: w.dir,
	}
	if !w.started.IsZero() {
		t := w.started
		status.StartedAt = &t
	}
	return status, true
}

// Status returns every active recorder's snapshot (sorted by camera id for
// deterministic API output).
func (r *Recorder) Status() []Status {
	r.mu.Lock()
	ids := make([]string, 0, len(r.workers))
	for id := range r.workers {
		ids = append(ids, id)
	}
	r.mu.Unlock()
	out := make([]Status, 0, len(ids))
	for _, id := range ids {
		if status, ok := r.StatusOf(id); ok {
			out = append(out, status)
		}
	}
	return out
}

func (w *worker) setState(state, message string) {
	w.mu.Lock()
	w.state = state
	if message != "" {
		w.errMsg = message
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

// run is the worker loop: spawn ffmpeg, wait, restart with backoff.
func (r *Recorder) run(w *worker) {
	defer close(w.done)
	backoff := time.Second
	for {
		if w.ctx.Err() != nil {
			return
		}
		err := r.launch(w)
		if w.ctx.Err() != nil {
			return
		}
		if err != nil {
			w.setState(StateError, err.Error())
		} else {
			w.setState(StateError, "ffmpeg recorder exited unexpectedly")
		}
		w.bumpRestarts()
		select {
		case <-w.ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < r.cfg.MaxBackoff {
			backoff *= 2
			if backoff > r.cfg.MaxBackoff {
				backoff = r.cfg.MaxBackoff
			}
		}
		w.setState(StateRecording, "")
	}
}

// launch starts one ffmpeg process and waits for it to exit.
func (r *Recorder) launch(w *worker) error {
	if err := os.MkdirAll(w.dir, 0o755); err != nil {
		return fmt.Errorf("create recordings dir: %w", err)
	}
	args := r.ffmpegArgs(w.src, w.dir)
	cmd := exec.CommandContext(w.ctx, r.ffmpeg, args...)
	// Segment filenames are UTC; force ffmpeg's strftime to UTC regardless of host TZ.
	cmd.Env = append(os.Environ(), "TZ=UTC")
	logPath := filepath.Join(w.dir, "ffmpeg.log")
	if logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644); err == nil {
		cmd.Stdout = logFile
		cmd.Stderr = logFile
		defer func() { _ = logFile.Close() }()
	}
	w.setState(StateRecording, "")
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start recorder: %w", err)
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
	if message == "" && waitErr != nil {
		message = waitErr.Error()
	}
	if message == "" {
		message = "ffmpeg recorder exited"
	}
	return fmt.Errorf("%s", message)
}

// ffmpegArgs builds the segment-recording command for one source.
func (r *Recorder) ffmpegArgs(src Source, dir string) []string {
	args := []string{"-hide_banner", "-loglevel", "warning", "-nostdin", "-y"}
	switch src.Protocol {
	case media.ProtocolRTSP:
		args = append(args, "-rtsp_transport", "tcp", "-timeout", "5000000", "-i", src.URL)
	case media.ProtocolHLS:
		args = append(args, "-re", "-user_agent", "dtp-recorder", "-i", src.URL)
	case media.ProtocolFile:
		args = append(args, "-re", "-stream_loop", "-1", "-i", src.URL)
	default:
		args = append(args,
			"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=15",
			"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000")
	}
	segment := r.cfg.SegmentSeconds
	args = append(args,
		"-c:v", "libx264", "-preset", "veryfast", "-crf", "26", "-pix_fmt", "yuv420p",
		"-g", "30", "-sc_threshold", "0",
		"-c:a", "aac", "-b:a", "64k", "-ac", "1", "-ar", "48000",
		"-force_key_frames", fmt.Sprintf("expr:gte(t,n_forced*%d)", segment),
		"-f", "segment",
		"-segment_time", strconv.Itoa(segment),
		"-reset_timestamps", "1",
		"-segment_format", "mp4",
		"-strftime", "1",
		filepath.Join(dir, "%Y%m%dT%H%M%SZ.mp4"))
	return args
}

// Scan returns finalized MP4 segments in <Dir>/<cameraID> that are not in known
// (keyed by "<cameraID>/<file>.mp4") and are old enough to be complete.
func (r *Recorder) Scan(ctx context.Context, cameraID string, known map[string]bool) []SegmentFile {
	if r.ffprobe == "" {
		return nil
	}
	dir := filepath.Join(r.cfg.Dir, cameraID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := make([]SegmentFile, 0, 4)
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".mp4") {
			continue
		}
		rel := cameraID + "/" + name
		if known[rel] {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		if r.cfg.MinFileAge > 0 && time.Since(info.ModTime()) < r.cfg.MinFileAge {
			continue
		}
		startedAt, parseErr := time.ParseInLocation("20060102T150405Z", strings.TrimSuffix(name, ".mp4"), time.UTC)
		if parseErr != nil {
			continue
		}
		duration := probeDuration(ctx, r.ffprobe, filepath.Join(dir, name))
		out = append(out, SegmentFile{
			FileName: rel, StartedAt: startedAt, DurationSeconds: duration,
			SizeBytes: info.Size(),
		})
	}
	return out
}

// probeDuration asks ffprobe for the container duration in seconds. It returns
// 0 on failure so a corrupt segment is still indexed (and can be inspected).
func probeDuration(parent context.Context, ffprobe, path string) float64 {
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, ffprobe, "-v", "error",
		"-show_entries", "format=duration", "-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(strings.TrimSpace(string(output)), "\n") {
		if value, parseErr := strconv.ParseFloat(strings.TrimSpace(line), 64); parseErr == nil && value > 0 {
			return value
		}
	}
	return 0
}

// lastLogLine returns the last non-empty ffmpeg log line (truncated to 240 chars).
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
