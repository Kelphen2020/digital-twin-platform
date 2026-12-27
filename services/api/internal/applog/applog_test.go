package applog

import (
	"bytes"
	"encoding/json"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotatingWriterRotatesAndKeepsBackups(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nested", "api.log")
	writer, err := NewRotatingWriter(path, 250, 3)
	if err != nil {
		t.Fatalf("new writer: %v", err)
	}
	line := strings.Repeat("x", 90) + "\n" // 91 bytes
	for i := 0; i < 12; i++ {
		if _, err := writer.Write([]byte(line)); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	names := map[string]bool{}
	for _, entry := range entries {
		names[entry.Name()] = true
	}
	if !names["api.log"] || !names["api.log.1"] || !names["api.log.2"] || !names["api.log.3"] {
		t.Fatalf("expected active + 3 rotated backups, got %v", names)
	}
	if names["api.log.4"] {
		t.Fatalf("rotated backups should be capped at maxBackups=3, got %v", names)
	}
	info, _ := os.Stat(path)
	if info.Size() > 250 {
		t.Fatalf("active file exceeds maxBytes: %d", info.Size())
	}
	backup, _ := os.ReadFile(path + ".1")
	if len(backup) == 0 || !strings.HasSuffix(string(backup), "\n") {
		t.Fatalf("rotated backup content wrong: %d bytes", len(backup))
	}
	// Reopening appends to the existing file and counts its size.
	reopened, err := NewRotatingWriter(path, 250, 3)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if reopened.size != info.Size() {
		t.Fatalf("reopen size = %d want %d", reopened.size, info.Size())
	}
	_ = reopened.Close()
}

func TestNewJSONLoggerWritesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api.log")
	logger, closer, err := New(Config{Level: "info", Format: "json", File: path, MaxBytes: 5000, MaxBackups: 2, Console: false})
	if err != nil {
		t.Fatalf("new logger: %v", err)
	}
	logger.Info("api started", "port", 8080, "store", "memory")
	logger.Warn("slow request", "path", "/api/events", "duration_ms", 1234)
	closer()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(content)), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 log lines, got %d: %s", len(lines), content)
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("first line not JSON: %v (%s)", err, lines[0])
	}
	if first["msg"] != "api started" || first["port"].(float64) != 8080 || first["store"] != "memory" || first["level"] != "INFO" || first["time"] == "" {
		t.Fatalf("structured fields wrong: %+v", first)
	}
	var second map[string]any
	_ = json.Unmarshal([]byte(lines[1]), &second)
	if second["level"] != "WARN" || second["duration_ms"].(float64) != 1234 {
		t.Fatalf("second line wrong: %+v", second)
	}
}

func TestStdAdapterRoutesLegacyLog(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	adapter := &StdAdapter{Logger: logger}
	if n, err := adapter.Write([]byte("api: listening on :8080\napi: second line\n")); err != nil || n == 0 {
		t.Fatalf("adapter write: n=%d err=%v", n, err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d: %s", len(lines), buf.String())
	}
	var first map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &first)
	if first["msg"] != "api: listening on :8080" || first["component"] != "stdlib" {
		t.Fatalf("legacy line not structured: %+v", first)
	}
}

func TestInstallRedirectsStdlibLog(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, nil))
	restore := Install(logger)
	log.Printf("legacy message %d", 42)
	restore()
	if !strings.Contains(buf.String(), `"msg":"legacy message 42"`) {
		t.Fatalf("stdlib log not captured: %s", buf.String())
	}
}

func TestNewFallsBackWhenFileCannotBeOpened(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatalf("write blocker: %v", err)
	}
	logger, closer, err := New(Config{Format: "json", File: filepath.Join(blocker, "api.log"), Console: false})
	if err == nil {
		t.Fatal("opening a file below a regular file should error")
	}
	if logger == nil || closer == nil {
		t.Fatal("logger/closer must still be returned")
	}
	logger.Warn("fallback works")
	closer()
}

func TestTextFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "api.log")
	logger, closer, err := New(Config{Format: "text", Level: "warn", File: path, Console: false})
	if err != nil {
		t.Fatalf("new text logger: %v", err)
	}
	logger.Info("hidden info")
	logger.Error("boom", "code", 500)
	closer()
	content, _ := os.ReadFile(path)
	if strings.Contains(string(content), "hidden info") || !strings.Contains(string(content), "boom") || !strings.Contains(string(content), "level=ERROR") {
		t.Fatalf("text format/level wrong: %s", content)
	}
}
