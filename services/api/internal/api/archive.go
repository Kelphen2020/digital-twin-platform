package api

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"time"

	"digital-twin-platform/api/internal/auth"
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
