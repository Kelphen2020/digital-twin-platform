// Package applog provides structured application logging (log/slog) with a
// size-based rotating file writer (P64.0) and an adapter that routes the legacy
// stdlib log package into the same structured stream.
package applog

import (
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// Config configures the application logger.
type Config struct {
	Level      string // debug | info | warn | error (default info)
	Format     string // json | text (default json)
	File       string // optional rotating log file path
	MaxBytes   int64  // rotate when the file would exceed this size (default 20 MiB)
	MaxBackups int    // number of rotated files to keep (default 5)
	Console    bool   // also write to stdout (default true)
}

// RotatingWriter is a size-based rotating file writer: when a write would push
// the active file over maxBytes it is renamed to <path>.1 (shifting older
// backups up to maxBackups; the oldest is removed) and a fresh file is opened.
type RotatingWriter struct {
	mu         sync.Mutex
	path       string
	maxBytes   int64
	maxBackups int
	file       *os.File
	size       int64
}

// NewRotatingWriter opens (or creates) the log file and prepares rotation.
func NewRotatingWriter(path string, maxBytes int64, maxBackups int) (*RotatingWriter, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("log file path is empty")
	}
	if maxBytes <= 0 {
		maxBytes = 20 << 20
	}
	if maxBackups < 1 {
		maxBackups = 5
	}
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, fmt.Errorf("create log dir: %w", err)
		}
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return nil, err
	}
	info, statErr := file.Stat()
	var size int64
	if statErr == nil {
		size = info.Size()
	}
	return &RotatingWriter{path: path, maxBytes: maxBytes, maxBackups: maxBackups, file: file, size: size}, nil
}

// Write appends p, rotating first when the size limit would be exceeded.
func (w *RotatingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return 0, os.ErrClosed
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *RotatingWriter) rotateLocked() error {
	_ = w.file.Close()
	oldest := fmt.Sprintf("%s.%d", w.path, w.maxBackups)
	_ = os.Remove(oldest)
	for i := w.maxBackups - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", w.path, i), fmt.Sprintf("%s.%d", w.path, i+1))
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil && !os.IsNotExist(err) {
		return err
	}
	file, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return err
	}
	w.file = file
	w.size = 0
	return nil
}

// Close closes the active file.
func (w *RotatingWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	return err
}

// StdAdapter is an io.Writer that turns each line written by the stdlib `log`
// package into a structured slog record (so legacy log.Printf calls end up in
// the same JSON log stream).
type StdAdapter struct {
	Logger *slog.Logger
	Source string
}

func (a *StdAdapter) Write(p []byte) (int, error) {
	logger := a.Logger
	if logger == nil {
		logger = slog.Default()
	}
	source := a.Source
	if source == "" {
		source = "stdlib"
	}
	for _, line := range strings.Split(strings.TrimRight(string(p), "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		logger.Info(line, "component", source)
	}
	return len(p), nil
}

func parseLevel(raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// New builds a structured logger. It returns a closer (never nil; safe to call)
// and an error when the log file could not be opened — the returned logger then
// still writes to stdout so logging never breaks the process.
func New(cfg Config) (*slog.Logger, func(), error) {
	level := parseLevel(cfg.Level)
	options := &slog.HandlerOptions{Level: level}
	var writers []io.Writer
	if cfg.Console || strings.TrimSpace(cfg.File) == "" {
		writers = append(writers, os.Stdout)
	}
	var closer func() = func() {}
	var openErr error
	if strings.TrimSpace(cfg.File) != "" {
		rotating, err := NewRotatingWriter(cfg.File, cfg.MaxBytes, cfg.MaxBackups)
		if err != nil {
			openErr = err
		} else {
			writers = append(writers, rotating)
			closer = func() { _ = rotating.Close() }
		}
	}
	output := io.Writer(os.Stdout)
	if len(writers) == 1 {
		output = writers[0]
	} else if len(writers) > 1 {
		output = io.MultiWriter(writers...)
	}
	var handler slog.Handler
	if strings.EqualFold(strings.TrimSpace(cfg.Format), "text") {
		handler = slog.NewTextHandler(output, options)
	} else {
		handler = slog.NewJSONHandler(output, options)
	}
	logger := slog.New(handler)
	return logger, closer, openErr
}

// Install routes the stdlib log package into the structured logger (so legacy
// log.Printf calls become JSON/text records in the same stream) and returns a
// restore function.
func Install(logger *slog.Logger) func() {
	previous := log.Writer()
	log.SetFlags(0)
	log.SetOutput(&StdAdapter{Logger: logger, Source: "stdlib"})
	return func() { log.SetOutput(previous) }
}
