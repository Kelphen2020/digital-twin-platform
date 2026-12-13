package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/exports"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
)

// archiveSettings controls the scheduled event archive job (P51.0).
type archiveSettings struct {
	// retention: events older than this are archived + deleted. 0 disables it.
	retention time.Duration
	// interval: how often the job runs.
	interval time.Duration
	// prefix: artifact key prefix inside the export store.
	prefix string
}

// archiveResult summarises one archival run.
type archiveResult struct {
	Tenant    string    `json:"tenant"`
	Archived  int64     `json:"archived"`
	Purged    int64     `json:"purged"`
	ObjectKey string    `json:"object_key"`
	Bytes     int64     `json:"bytes"`
	Cutoff    time.Time `json:"cutoff"`
	Error     string    `json:"error,omitempty"`
}

// SetArchiveJob configures the retention window for the archive job.
func (s *Server) SetArchiveJob(retention, interval time.Duration) {
	if interval <= 0 {
		interval = 6 * time.Hour
	}
	s.archive = &archiveSettings{retention: retention, interval: interval, prefix: "event-archive"}
}

// StartArchiveJob runs the archive sweep until ctx is cancelled.
func (s *Server) StartArchiveJob(ctx context.Context) {
	if s.archive == nil || s.archive.retention <= 0 {
		log.Printf("api: event archive disabled (set ARCHIVE_RETENTION to enable)")
		return
	}
	log.Printf("api: event archive every %s, retention %s", s.archive.interval, s.archive.retention)
	go func() {
		ticker := time.NewTicker(s.archive.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.RunArchiveOnce(ctx)
			}
		}
	}()
}

// RunArchiveOnce archives and purges expired events for every tenant.
//
// The order matters: export first, then delete. A failed export leaves the data
// in place, so nothing is lost; a failed delete only means the next run retries.
func (s *Server) RunArchiveOnce(ctx context.Context) []archiveResult {
	if s.archive == nil || s.archive.retention <= 0 {
		return nil
	}
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		log.Printf("api: archive: list tenants: %v", err)
		return nil
	}
	cutoff := time.Now().UTC().Add(-s.archive.retention)
	results := make([]archiveResult, 0, len(tenants))
	for _, tenant := range tenants {
		result := s.archiveTenant(ctx, tenant, cutoff)
		s.metrics.RecordArchive(result.Archived, result.Purged)
		if result.Error != "" {
			log.Printf("api: archive %s: %s", tenant.ID, result.Error)
		} else if result.Archived > 0 {
			log.Printf("api: archive %s: archived=%d purged=%d key=%s",
				tenant.ID, result.Archived, result.Purged, result.ObjectKey)
		}
		results = append(results, result)
	}
	s.lastArchive = results
	return results
}

// archiveTenant exports and prunes one tenant's expired events.
func (s *Server) archiveTenant(ctx context.Context, tenant model.Tenant, cutoff time.Time) archiveResult {
	result := archiveResult{Tenant: tenant.ID, Cutoff: cutoff}

	// Determine whether there is anything to archive before creating an object.
	// EventSeverityCounts returns the exact window total; a histogram would be
	// capped at 400 buckets, which silently truncates a multi-year window.
	tenantCtxForCount := store.WithTenant(ctx, tenant.ID)
	_, expired, err := s.store.EventSeverityCounts(tenantCtxForCount, tenantTimeRangeStart(), cutoff)
	if err != nil {
		result.Error = err.Error()
		return result
	}
	if expired == 0 {
		return result
	}

	tenantCtx := store.WithTenant(ctx, tenant.ID)
	key := fmt.Sprintf("%s-%s-%s", s.archive.prefix, tenant.ID, cutoff.Format("20060102T150405Z"))

	// Buffer the archive artifact in memory: retained events are bounded by the
	// retention window, and object stores prefer a single PUT.
	var buffer bytes.Buffer
	archived, err := s.store.ExportEvents(tenantCtx, tenant.ID, tenantTimeRangeStart(), cutoff,
		func(line []byte) error {
			_, writeErr := buffer.Write(line)
			return writeErr
		})
	if err != nil {
		result.Error = "export: " + err.Error()
		return result
	}
	result.Archived = archived
	result.ObjectKey = key
	result.Bytes = int64(buffer.Len())

	artifactStore := s.exportState().artifacts
	if _, writeErr := artifactStore.Write(key, buffer.Bytes()); writeErr != nil {
		result.Error = "store artifact: " + writeErr.Error()
		return result
	}

	purged, err := s.store.PurgeEventsBefore(tenantCtx, tenant.ID, cutoff)
	if err != nil {
		result.Error = "purge: " + err.Error()
		return result
	}
	result.Purged = purged

	_ = s.store.AddAudit(tenantCtx, model.AuditEntry{
		ID: newID("aud"), At: time.Now().UTC(), Actor: "system", Action: "events.archive",
		Resource: key,
		Detail: map[string]any{
			"archived": archived, "purged": purged,
			"bytes": buffer.Len(), "cutoff": cutoff.Format(time.RFC3339),
		},
	})
	return result
}

// tenantTimeRangeStart is the lower bound for archival exports. Events cannot
// predate the product, so a fixed early date keeps the query simple.
func tenantTimeRangeStart() time.Time { return time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC) }

// ArchiveStatus returns the most recent archive run for the admin panel.
func (s *Server) ArchiveStatus() []archiveResult {
	if s.lastArchive == nil {
		return []archiveResult{}
	}
	return s.lastArchive
}

// handleRunArchive is POST /api/admin/archive/run (admin): run the sweep now.
func (s *Server) handleRunArchive(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	if s.archive == nil || s.archive.retention <= 0 {
		writeError(w, http.StatusBadRequest, "archive_disabled", "event archive is disabled (set ARCHIVE_RETENTION_SECONDS)")
		return
	}
	results := s.RunArchiveOnce(r.Context())
	s.audit(r, "events.archive.run", "archive", map[string]any{"tenants": len(results)})
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// handleArchiveStatus is GET /api/admin/archive/status (admin).
func (s *Server) handleArchiveStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	enabled := s.archive != nil && s.archive.retention > 0
	payload := map[string]any{
		"enabled": enabled,
		"results": s.ArchiveStatus(),
	}
	if enabled {
		payload["retention_seconds"] = int(s.archive.retention.Seconds())
		payload["interval_seconds"] = int(s.archive.interval.Seconds())
	}
	archived, purged := s.metrics.ArchiveTotals()
	payload["archived_total"] = archived
	payload["purged_total"] = purged
	writeJSON(w, http.StatusOK, payload)
}

// handleRestoreArchive is POST /api/admin/archive/restore (admin): re-import one
// archived JSONL object back into events (P52.0). Import is idempotent, so
// replaying the same archive is safe.
func (s *Server) handleRestoreArchive(w http.ResponseWriter, r *http.Request) {
	user, ok := s.allow(w, r, auth.PermAdmin)
	if !ok {
		return
	}
	var body struct {
		Key      string `json:"key"`
		TenantID string `json:"tenant_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	key := strings.TrimSpace(body.Key)
	if key == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "key is required")
		return
	}
	tenantID := strings.TrimSpace(body.TenantID)
	if tenantID == "" {
		// Archive keys are "<prefix>-<tenant>-<cutoff>"; derive the tenant when the
		// caller does not pass it explicitly.
		tenantID = tenantFromArchiveKey(key)
	}
	if tenantID == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "tenant_id is required (could not derive it from the key)")
		return
	}
	if _, found, err := s.store.GetTenant(r.Context(), tenantID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	} else if !found {
		writeError(w, http.StatusBadRequest, "unknown_tenant", "unknown tenant "+tenantID)
		return
	}

	reader, _, err := s.exportState().artifacts.Read(key)
	if err != nil {
		if errors.Is(err, exports.ErrNotFound) {
			writeError(w, http.StatusNotFound, "archive_not_found", "archive artifact is missing")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	defer reader.Close()

	events, parseErr := decodeArchivedEvents(reader)
	if parseErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "archive is not valid JSON Lines: "+parseErr.Error())
		return
	}
	tenantCtx := store.WithTenant(r.Context(), tenantID)
	imported, skipped, importErr := s.store.ImportEvents(tenantCtx, tenantID, events)
	if importErr != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", importErr.Error())
		return
	}
	s.audit(r, "events.archive.restore", key, map[string]any{
		"tenant_id": tenantID, "imported": imported, "skipped": skipped, "total": len(events),
	})
	log.Printf("api: archive restore key=%s tenant=%s imported=%d skipped=%d by=%s",
		key, tenantID, imported, skipped, user.Username)
	writeJSON(w, http.StatusOK, map[string]any{
		"key": key, "tenant_id": tenantID,
		"total": len(events), "imported": imported, "skipped": skipped,
	})
}

// decodeArchivedEvents parses a JSONL archive produced by ExportEvents.
func decodeArchivedEvents(reader io.Reader) ([]model.Event, error) {
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	events := make([]model.Event, 0, 256)
	line := 0
	for scanner.Scan() {
		line++
		raw := bytes.TrimSpace(scanner.Bytes())
		if len(raw) == 0 {
			continue
		}
		var event model.Event
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, fmt.Errorf("line %d: %w", line, err)
		}
		if event.ID == "" || event.OccurredAt.IsZero() {
			return nil, fmt.Errorf("line %d: event id and occurred_at are required", line)
		}
		events = append(events, event)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, errors.New("archive contains no events")
	}
	return events, nil
}

// tenantFromArchiveKey extracts the tenant from "<prefix>-<tenant>-<cutoff>".
// Archive keys never contain dashes inside the prefix, so the tenant is the
// second-to-last dash-separated segment.
func tenantFromArchiveKey(key string) string {
	parts := strings.Split(key, "-")
	if len(parts) < 3 {
		return ""
	}
	return parts[len(parts)-2]
}
