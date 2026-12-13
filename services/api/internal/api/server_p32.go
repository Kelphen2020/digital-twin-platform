package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/exports"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/store"
)

// exportJobAlias keeps the P32 field names readable inside this file.
type exportJob = model.ExportJob

const maxActiveExportJobs = 2

// exportStore keeps the on-disk location and worker budget for export jobs;
// job rows themselves live in the Store so they survive restarts (P33.0).
type exportStore struct {
	artifacts exports.Store
	dir       string
	workers   int
	retention time.Duration
	maxJobs   int
	slots     chan struct{}
	wg        sync.WaitGroup
}

// newExportStore builds the export runtime with defaults applied.
func newExportStore(dir string, workers int) *exportStore {
	return newExportStoreWithPolicy(dir, workers, 0, 0)
}

// newExportStoreWithPolicy applies defaults and stores the retention policy.
func newExportStoreWithPolicy(dir string, workers int, retention time.Duration, maxJobs int) *exportStore {
	if strings.TrimSpace(dir) == "" {
		dir = "data/exports"
	}
	if workers < 1 {
		workers = 1
	}
	return &exportStore{
		artifacts: exports.NewLocalDir(dir),
		dir:       dir, workers: workers, retention: retention, maxJobs: maxJobs,
		slots: make(chan struct{}, workers),
	}
}

// SetExportStore configures the asynchronous export directory, workers and policy.
func (s *Server) SetExportStore(dir string, workers int, retention time.Duration, maxJobs int) {
	s.exports = newExportStoreWithPolicy(dir, workers, retention, maxJobs)
}

// SetExportArtifacts replaces the artifact backend (e.g. S3) after SetExportStore.
func (s *Server) SetExportArtifacts(store exports.Store) {
	if store == nil {
		return
	}
	s.exportState().artifacts = store
}

func (s *Server) exportState() *exportStore {
	if s.exports == nil {
		s.exports = newExportStore("data/exports", 2)
	}
	return s.exports
}

// activeExports counts jobs still pending or running for a tenant.
func (s *Server) activeExports(ctx context.Context, tenantID string) int {
	jobs, err := s.store.ListExportJobs(ctx, tenantID, 200)
	if err != nil {
		return 0
	}
	count := 0
	for _, job := range jobs {
		if job.Status == model.ExportPending || job.Status == model.ExportRunning {
			count++
		}
	}
	return count
}

// handleCreateExportJob is POST /api/tenants/{id}/exports (admin, P32.0).
func (s *Server) handleCreateExportJob(w http.ResponseWriter, r *http.Request) {
	user, ok := s.allow(w, r, auth.PermTenantAdmin)
	if !ok {
		return
	}
	tenant, ok := s.loadTenant(w, r)
	if !ok {
		return
	}
	var body struct {
		IncludeTracks bool `json:"include_tracks"`
		IncludeAudit  bool `json:"include_audit"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
			return
		}
	}
	now := time.Now().UTC()
	job := model.ExportJob{
		ID: newID("exp"), TenantID: tenant.ID, Status: model.ExportPending,
		IncludeTracks: body.IncludeTracks, IncludeAudit: body.IncludeAudit,
		CreatedBy: user.Username, CreatedAt: now, Counts: map[string]int{},
	}
	if s.activeExports(r.Context(), tenant.ID) >= maxActiveExportJobs {
		writeError(w, http.StatusTooManyRequests, "too_many_exports", "two exports are already running for this tenant")
		return
	}
	if err := s.store.CreateExportJob(r.Context(), job); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "tenant.export.start", job.ID, map[string]any{
		"tenant_id": tenant.ID, "include_tracks": job.IncludeTracks, "include_audit": job.IncludeAudit,
	})
	state := s.exportState()
	// Detach from the request: the handler returns immediately, and a cancelled
	// request context would abort the claim/write of every export (P38 fix).
	jobCtx := context.WithoutCancel(r.Context())
	jobCtx = store.WithTenant(jobCtx, tenant.ID)
	state.wg.Add(1)
	go func() {
		defer state.wg.Done()
		s.runExportJob(jobCtx, job, tenant)
	}()
	writeJSON(w, http.StatusAccepted, job)
}

// runExportJob renders the tenant package to disk in the background.
func (s *Server) runExportJob(ctx context.Context, job model.ExportJob, tenant model.Tenant) {
	state := s.exportState()
	state.slots <- struct{}{}
	defer func() { <-state.slots }()
	jobID := job.ID

	// P38: claim the job so two replicas never render the same export twice.
	claimed, claimErr := s.store.ClaimExportJob(ctx, jobID, s.replicaID)
	if claimErr != nil || !claimed {
		return
	}
	stopHeartbeat := s.startExportHeartbeat(ctx, jobID)
	defer stopHeartbeat()

	started := time.Now().UTC()
	job.Status = model.ExportRunning
	job.StartedAt = &started
	job.Owner = s.replicaID
	s.broadcastExport(job)

	payload, err := s.buildTenantExport(ctx, tenant, job.IncludeTracks, job.IncludeAudit)
	var size int64
	if err == nil {
		encoded, encodeErr := json.Marshal(payload)
		if encodeErr != nil {
			err = encodeErr
		} else {
			size, err = state.artifacts.Write(jobID, encoded)
		}
	}

	finished := time.Now().UTC()
	job.FinishedAt = &finished
	job.Owner = s.replicaID
	if err != nil {
		job.Status = model.ExportFailed
		job.Error = err.Error()
	} else {
		job.Status = model.ExportDone
		job.SizeBytes = size
		job.Counts = payload.Counts
	}
	_ = s.store.UpdateExportJob(ctx, job)
	s.broadcastExport(job)

	action := "tenant.export.done"
	detail := map[string]any{"tenant_id": tenant.ID, "size_bytes": size}
	if err != nil {
		action = "tenant.export.failed"
		detail["error"] = err.Error()
	}
	_ = s.store.AddAudit(store.WithTenant(ctx, tenant.ID), model.AuditEntry{
		ID: newID("aud"), At: finished, Actor: "system", Action: action, Resource: jobID, Detail: detail,
	})
}

func (s *Server) broadcastExport(job exportJob) {
	s.hub.Broadcast(realtime.Frame{Type: "export_status", Data: job})
}

// handleListExportJobs is GET /api/tenants/{id}/exports (admin).
func (s *Server) handleListExportJobs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermTenantAdmin); !ok {
		return
	}
	tenant, ok := s.loadTenant(w, r)
	if !ok {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if parsed, convErr := strconv.Atoi(raw); convErr == nil && parsed > 0 {
			limit = min(parsed, 200)
		}
	}
	items, err := s.store.ListExportJobs(r.Context(), tenant.ID, limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if items == nil {
		items = []model.ExportJob{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) exportJob(w http.ResponseWriter, r *http.Request) (exportJob, bool) {
	tenant, ok := s.loadTenant(w, r)
	if !ok {
		return exportJob{}, false
	}
	job, found, err := s.store.GetExportJob(r.Context(), r.PathValue("exportId"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return model.ExportJob{}, false
	}
	if !found || job.TenantID != tenant.ID {
		writeError(w, http.StatusNotFound, "export_not_found", "export job not found")
		return exportJob{}, false
	}
	return job, true
}

// handleGetExportJob is GET /api/tenants/{id}/exports/{exportId}.
func (s *Server) handleGetExportJob(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermTenantAdmin); !ok {
		return
	}
	job, ok := s.exportJob(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, job)
}

// handleDownloadExportJob is GET /api/tenants/{id}/exports/{exportId}/download.
func (s *Server) handleDownloadExportJob(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermTenantAdmin); !ok {
		return
	}
	job, ok := s.exportJob(w, r)
	if !ok {
		return
	}
	if job.Status != model.ExportDone {
		writeError(w, http.StatusConflict, "invalid_state", "export job is not finished")
		return
	}
	state := s.exportState()
	// P47: with one-shot tokens enabled, hand out a single-use URL instead of the
	// replayable presigned link. The token endpoint re-checks auth-free validity.
	if s.downloadTokens != nil && s.downloadTokens.active() {
		if token, _ := s.downloadTokens.issue(job.TenantID, job.ID, actorOf(r)); token != "" {
			oneShot := "/api/tenants/" + job.TenantID + "/exports/" + job.ID + "/download/" + token
			w.Header().Set("Location", oneShot)
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusFound)
			return
		}
	}
	// P46: when the backend can presign, redirect the client straight to object
	// storage instead of proxying the bytes through the API.
	if presigner, ok := state.artifacts.(exports.Presigner); ok {
		if direct, presignErr := presigner.PresignGet(job.ID, s.exportPresignTTL); presignErr == nil && direct != "" {
			s.metrics.RecordExportRedirect()
			w.Header().Set("Location", direct)
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusFound)
			return
		}
	}
	reader, size, err := state.artifacts.Read(job.ID)
	if err != nil {
		if errors.Is(err, exports.ErrNotFound) {
			writeError(w, http.StatusNotFound, "export_not_found", "export artifact is missing")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	defer reader.Close()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tenant-`+job.TenantID+`-`+job.ID+`.json"`)
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, reader)
}

// SetExportPresignTTL configures how long presigned download URLs stay valid.
func (s *Server) SetExportPresignTTL(ttl time.Duration) {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	s.exportPresignTTL = ttl
}

// handleDeleteExportJob is DELETE /api/tenants/{id}/exports/{exportId}.
func (s *Server) handleDeleteExportJob(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermTenantAdmin); !ok {
		return
	}
	job, ok := s.exportJob(w, r)
	if !ok {
		return
	}
	state := s.exportState()
	_ = state.artifacts.Remove(job.ID)
	if err := s.store.DeleteExportJob(r.Context(), job.ID); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "tenant.export.delete", job.ID, map[string]any{"tenant_id": job.TenantID})
	w.WriteHeader(http.StatusNoContent)
}

// WaitForExports blocks until every queued export worker has finished. Tests and
// graceful shutdown use it so background writers cannot outlive their data dir.
func (s *Server) WaitForExports() {
	if s.exports != nil {
		s.exports.wg.Wait()
	}
}

// handlePurgeExportJobs is POST /api/tenants/{id}/exports/purge (admin, P33.0).
func (s *Server) handlePurgeExportJobs(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermTenantAdmin); !ok {
		return
	}
	tenant, ok := s.loadTenant(w, r)
	if !ok {
		return
	}
	before := time.Now().Add(-7 * 24 * time.Hour)
	if raw := r.URL.Query().Get("before"); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "before must be RFC3339")
			return
		}
		before = parsed
	}
	state := s.exportState()
	removed, err := s.store.PurgeExportJobs(r.Context(), tenant.ID, before, state.maxJobs)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	for _, id := range removed {
		_ = state.artifacts.Remove(id)
	}
	s.metrics.ExportJobsPurged(int64(len(removed)))
	s.audit(r, "tenant.export.purge", tenant.ID, map[string]any{"purged": len(removed), "before": before})
	writeJSON(w, http.StatusOK, map[string]any{"purged": len(removed)})
}

// StartExportRetention runs the periodic retention sweep until ctx ends.
func (s *Server) StartExportRetention(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.SweepExportJobs(ctx)
			}
		}
	}()
}

// SweepExportJobs prunes finished jobs older than the retention window.
func (s *Server) SweepExportJobs(ctx context.Context) {
	state := s.exportState()
	if state.retention <= 0 && state.maxJobs <= 0 {
		return
	}
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		log.Printf("api: export retention: list tenants: %v", err)
		return
	}
	before := time.Now().UTC()
	if state.retention > 0 {
		before = before.Add(-state.retention)
	}
	purged := 0
	for _, tenant := range tenants {
		removed, purgeErr := s.store.PurgeExportJobs(ctx, tenant.ID, before, state.maxJobs)
		if purgeErr != nil {
			log.Printf("api: export retention: purge %s: %v", tenant.ID, purgeErr)
			continue
		}
		for _, id := range removed {
			_ = state.artifacts.Remove(id)
		}
		purged += len(removed)
	}
	if purged > 0 {
		s.metrics.ExportJobsPurged(int64(purged))
		log.Printf("api: export retention purged %d jobs", purged)
	}
}

// RecoverInterruptedExportJobs marks jobs left running by a previous process.
func (s *Server) RecoverInterruptedExportJobs(ctx context.Context) {
	type failedMover interface {
		FailPendingExportJobs(context.Context, string) (int, error)
	}
	mover, ok := s.store.(failedMover)
	if !ok {
		return
	}
	count, err := mover.FailPendingExportJobs(ctx, "interrupted by restart")
	if err != nil {
		log.Printf("api: export recovery: %v", err)
		return
	}
	if count > 0 {
		log.Printf("api: export recovery marked %d interrupted jobs as failed", count)
	}
}

// startExportHeartbeat refreshes the job lease while the worker renders, and
// returns a stop function. A replica whose row was stolen (or whose lease
// expired) stops heartbeating and abandons the work (P38.0).
func (s *Server) startExportHeartbeat(ctx context.Context, jobID string) func() {
	if s.replicaID == "" {
		return func() {}
	}
	beater, ok := s.store.(interface {
		HeartbeatExportJob(context.Context, string, string) (bool, error)
	})
	if !ok {
		return func() {}
	}
	beatCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(time.Duration(s.exportHeartbeat) * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-beatCtx.Done():
				return
			case <-ticker.C:
				if still, err := beater.HeartbeatExportJob(beatCtx, jobID, s.replicaID); err == nil && !still {
					log.Printf("api: export %s lost its lease; abandoning", jobID)
					cancel()
					return
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// SetReplicaIdentity configures the replica id and heartbeat interval used for
// cross-replica job ownership (P38.0).
func (s *Server) SetReplicaIdentity(replicaID string, heartbeatSeconds int) {
	if heartbeatSeconds < 1 {
		heartbeatSeconds = 10
	}
	s.replicaID = replicaID
	s.exportHeartbeat = heartbeatSeconds
}

// ReclaimStaleExportJobs resets jobs whose owner stopped heartbeating so another
// replica can pick them up (P38.0).
func (s *Server) ReclaimStaleExportJobs(ctx context.Context, staleAfter time.Duration) (int, error) {
	reclaimer, ok := s.store.(interface {
		ReclaimStaleExportJobs(context.Context, time.Duration) (int, error)
	})
	if !ok {
		return 0, nil
	}
	count, err := reclaimer.ReclaimStaleExportJobs(ctx, staleAfter)
	if err == nil && count > 0 {
		log.Printf("api: reclaimed %d stale export jobs", count)
	}
	return count, err
}

// StartExportReclaimer periodically returns abandoned exports to the queue so a
// surviving replica can finish them (P38.0).
func (s *Server) StartExportReclaimer(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	staleAfter := time.Duration(s.exportHeartbeat) * 6 * time.Second
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_, _ = s.ReclaimStaleExportJobs(ctx, staleAfter)
			}
		}
	}()
}

// handleDownloadExportWithToken is GET /api/tenants/{id}/exports/{exportId}/download/{token}.
// The path token IS the credential (it was issued to an authenticated admin and
// is consumed on first use), so this route is allow-listed in the middleware.
func (s *Server) handleDownloadExportWithToken(w http.ResponseWriter, r *http.Request) {
	tenantID := r.PathValue("id")
	exportID := r.PathValue("exportId")
	token := r.PathValue("token")
	var (
		issuer   string
		consumed bool
	)
	if s.downloadTokens != nil {
		issuer, consumed = s.downloadTokens.consume(token, tenantID, exportID)
		if !consumed {
			// Replay or forgery: still attribute the attempt when we know the issuer.
			s.auditDownload(r, tenantID, exportID, s.downloadTokens.issuerOf(token), false)
			writeError(w, http.StatusForbidden, "invalid_download_token", "download link is invalid or already used")
			return
		}
	}
	job, ok, err := s.store.GetExportJob(r.Context(), exportID)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !ok || job.TenantID != tenantID || job.Status != model.ExportDone {
		s.auditDownload(r, tenantID, exportID, issuer, false)
		writeError(w, http.StatusNotFound, "export_not_found", "export artifact is not available")
		return
	}
	s.serveExportArtifact(w, r, job)
	s.auditDownload(r, tenantID, exportID, issuer, true)
}

// auditDownload records who issued and how a one-shot link was used (P48.0).
func (s *Server) auditDownload(r *http.Request, tenantID, exportID, issuer string, ok bool) {
	ctx := store.WithTenant(r.Context(), tenantID)
	actor := "anonymous"
	if issuer != "" {
		actor = issuer
	}
	entry := model.AuditEntry{
		ID: newID("aud"), At: time.Now().UTC(), Actor: actor,
		Action: "tenant.export.download", Resource: exportID,
		Detail: map[string]any{
			"ok": ok, "issued_by": issuer, "ip": clientIP(r),
			"user_agent": truncate(r.UserAgent(), 120),
		},
	}
	if err := s.store.AddAudit(ctx, entry); err != nil {
		log.Printf("api: audit download: %v", err)
	}
}

// truncate shortens s to at most n runes.
func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}

// serveExportArtifact streams or redirects one finished artifact.
func (s *Server) serveExportArtifact(w http.ResponseWriter, r *http.Request, job model.ExportJob) {
	state := s.exportState()
	if presigner, ok := state.artifacts.(exports.Presigner); ok {
		if direct, presignErr := presigner.PresignGet(job.ID, s.exportPresignTTL); presignErr == nil && direct != "" {
			s.metrics.RecordExportRedirect()
			w.Header().Set("Location", direct)
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusFound)
			return
		}
	}
	reader, size, err := state.artifacts.Read(job.ID)
	if err != nil {
		if errors.Is(err, exports.ErrNotFound) {
			writeError(w, http.StatusNotFound, "export_not_found", "export artifact is missing")
			return
		}
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	defer reader.Close()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="tenant-`+job.TenantID+`-`+job.ID+`.json"`)
	if size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, reader)
}

// SetDownloadTokenTTL configures one-shot download links (0 disables them).
func (s *Server) SetDownloadTokenTTL(ttl time.Duration) {
	s.downloadTokens = newDownloadTokenStore(ttl)
}
