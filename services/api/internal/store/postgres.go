package store

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/quality"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// Postgres is the durable Store backed by PostgreSQL/PostGIS.
type Postgres struct {
	pool *pgxpool.Pool
}

// nullableString maps empty text to SQL NULL so optional foreign keys work.
func nullableString(value string) any {
	if value == "" {
		return nil
	}
	return value
}

// NewPostgres connects, verifies the database and applies pending migrations.
func NewPostgres(ctx context.Context, databaseURL string) (*Postgres, error) {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	store := &Postgres{pool: pool}
	if err := store.migrate(ctx); err != nil {
		pool.Close()
		return nil, err
	}
	return store, nil
}

// Close releases the connection pool.
func (p *Postgres) Close() { p.pool.Close() }

// migrationLockID is an arbitrary but stable PostgreSQL advisory lock key used to
// serialise migrations when several replicas start at the same time (P39.0).
const migrationLockID int64 = 4815162342

// migrate applies pending migrations under an advisory lock. Without the lock a
// second replica booting concurrently re-runs DDL and fails with errors such as
// duplicate key on pg_type (seen in multi-replica deployments).
func (p *Postgres) migrate(ctx context.Context) error {
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockID); err != nil {
		return fmt.Errorf("acquire migration lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock($1)`, migrationLockID)
	}()
	return p.applyMigrations(ctx)
}

// applyMigrations runs every embedded migration in name order.
func (p *Postgres) applyMigrations(ctx context.Context) error {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return fmt.Errorf("read migrations: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	for _, name := range names {
		body, err := migrationFiles.ReadFile("migrations/" + name)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", name, err)
		}
		// pgx sends a multi-statement string as ONE implicit batch: statements in
		// it cannot observe partitions created earlier in the same string (the
		// parent's partition list is resolved up front). Migrations that build a
		// partitioned table therefore declare `-- migrate:split` and are executed
		// statement by statement (P49.0).
		if strings.Contains(string(body), "-- migrate:split") {
			if err := p.execStatements(ctx, string(body)); err != nil {
				return fmt.Errorf("apply migration %s: %w", name, err)
			}
			continue
		}
		if _, err := p.pool.Exec(ctx, string(body)); err != nil {
			return fmt.Errorf("apply migration %s: %w", name, err)
		}
	}
	return nil
}

// ---- tenants (P27.0) ------------------------------------------------------

func (p *Postgres) CreateTenant(ctx context.Context, tenant model.Tenant) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO tenants (id, name, active, archived, archived_at,
            max_cameras, max_users, max_events, ingest_qps, created_at, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		tenant.ID, tenant.Name, tenant.Active, tenant.Archived, tenant.ArchivedAt,
		tenant.Limits.MaxCameras, tenant.Limits.MaxUsers, tenant.Limits.MaxEvents, tenant.Limits.IngestQPS,
		tenant.CreatedAt, tenant.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return model.ErrConflict
		}
	}
	return err
}

const tenantColumns = `id, name, active, archived, archived_at, max_cameras, max_users, max_events, ingest_qps, created_at, updated_at`

func scanTenant(row interface{ Scan(dest ...any) error }) (model.Tenant, error) {
	var tenant model.Tenant
	err := row.Scan(&tenant.ID, &tenant.Name, &tenant.Active, &tenant.Archived, &tenant.ArchivedAt,
		&tenant.Limits.MaxCameras, &tenant.Limits.MaxUsers, &tenant.Limits.MaxEvents, &tenant.Limits.IngestQPS,
		&tenant.CreatedAt, &tenant.UpdatedAt)
	if err != nil {
		return model.Tenant{}, err
	}
	tenant.CreatedAt = tenant.CreatedAt.UTC()
	tenant.UpdatedAt = tenant.UpdatedAt.UTC()
	return tenant, nil
}

func (p *Postgres) GetTenant(ctx context.Context, id string) (model.Tenant, bool, error) {
	tenant, err := scanTenant(p.pool.QueryRow(ctx, `SELECT `+tenantColumns+` FROM tenants WHERE id=$1`, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.Tenant{}, false, nil
		}
		return model.Tenant{}, false, err
	}
	return tenant, true, nil
}

func (p *Postgres) ListTenants(ctx context.Context) ([]model.Tenant, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+tenantColumns+` FROM tenants ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tenants := make([]model.Tenant, 0, 4)
	for rows.Next() {
		tenant, scanErr := scanTenant(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		tenants = append(tenants, tenant)
	}
	return tenants, rows.Err()
}

func (p *Postgres) UpdateTenant(ctx context.Context, tenant model.Tenant) error {
	tag, err := p.pool.Exec(ctx, `
        UPDATE tenants SET name=$2, active=$3, archived=$4, archived_at=$5,
            max_cameras=$6, max_users=$7, max_events=$8, ingest_qps=$9, updated_at=now() WHERE id=$1`,
		tenant.ID, tenant.Name, tenant.Active, tenant.Archived, tenant.ArchivedAt,
		tenant.Limits.MaxCameras, tenant.Limits.MaxUsers, tenant.Limits.MaxEvents, tenant.Limits.IngestQPS)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

// DeleteTenant removes every record of one tenant in one transaction and
// returns per-entity counts (P30.0). The implicit default tenant is protected.
func (p *Postgres) DeleteTenant(ctx context.Context, id string) (map[string]int, error) {
	if id == model.DefaultTenantID {
		return nil, ErrProtectedTenant
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var exists int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM tenants WHERE id=$1`, id).Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, model.ErrNotFound
	}

	counts := make(map[string]int, 16)
	type cleanupStep struct {
		key   string
		count string
		del   string
	}
	steps := []cleanupStep{
		{"refresh_tokens", `SELECT count(*) FROM refresh_tokens WHERE tenant_id=$1`, `DELETE FROM refresh_tokens WHERE tenant_id=$1`},
		{"video_wall_presets", `SELECT count(*) FROM video_wall_presets WHERE tenant_id=$1`, `DELETE FROM video_wall_presets WHERE tenant_id=$1`},
		{"recording_segments", `SELECT count(*) FROM recording_segments WHERE tenant_id=$1`, `DELETE FROM recording_segments WHERE tenant_id=$1`},
		{"event_feedback", `SELECT count(*) FROM event_feedback WHERE tenant_id=$1`, `DELETE FROM event_feedback WHERE tenant_id=$1`},
		{"event_snapshots", `SELECT count(*) FROM event_snapshots WHERE tenant_id=$1`, `DELETE FROM event_snapshots WHERE tenant_id=$1`},
		{"camera_quality_checks", `SELECT count(*) FROM camera_quality_checks WHERE tenant_id=$1`, `DELETE FROM camera_quality_checks WHERE tenant_id=$1`},
		{"report_runs", `SELECT count(*) FROM report_runs WHERE tenant_id=$1`, `DELETE FROM report_runs WHERE tenant_id=$1`},
		{"screen_traces", `SELECT count(*) FROM screen_traces WHERE tenant_id=$1`, `DELETE FROM screen_traces WHERE tenant_id=$1`},
		{"scene_assets", `SELECT count(*) FROM scene_assets WHERE tenant_id=$1`, `DELETE FROM scene_assets WHERE tenant_id=$1`},
		{"event_vlm_reviews", `SELECT count(*) FROM event_vlm_reviews WHERE tenant_id=$1`, `DELETE FROM event_vlm_reviews WHERE tenant_id=$1`},
		{"oauth_access_tokens", `SELECT count(*) FROM oauth_access_tokens WHERE tenant_id=$1`, `DELETE FROM oauth_access_tokens WHERE tenant_id=$1`},
		{"oauth_clients", `SELECT count(*) FROM oauth_clients WHERE tenant_id=$1`, `DELETE FROM oauth_clients WHERE tenant_id=$1`},
		{"integration_deliveries", `SELECT count(*) FROM integration_deliveries WHERE tenant_id=$1`, `DELETE FROM integration_deliveries WHERE tenant_id=$1`},
		{"integration_adapters", `SELECT count(*) FROM integration_adapters WHERE tenant_id=$1`, `DELETE FROM integration_adapters WHERE tenant_id=$1`},
		{"camera_maintenance", `SELECT count(*) FROM camera_maintenance WHERE tenant_id=$1`, `DELETE FROM camera_maintenance WHERE tenant_id=$1`},
		{"device_tickets", `SELECT count(*) FROM device_tickets WHERE tenant_id=$1`, `DELETE FROM device_tickets WHERE tenant_id=$1`},
		{"playbook_runs", `SELECT count(*) FROM playbook_runs WHERE tenant_id=$1`, `DELETE FROM playbook_runs WHERE tenant_id=$1`},
		{"playbooks", `SELECT count(*) FROM playbooks WHERE tenant_id=$1`, `DELETE FROM playbooks WHERE tenant_id=$1`},
		{"camera_onvif_devices", `SELECT count(*) FROM camera_onvif_devices WHERE tenant_id=$1`, `DELETE FROM camera_onvif_devices WHERE tenant_id=$1`},
		{"gb28181_devices", `SELECT count(*) FROM gb28181_devices WHERE tenant_id=$1`, `DELETE FROM gb28181_devices WHERE tenant_id=$1`},
		{"patrol_executions", `SELECT count(*) FROM patrol_executions WHERE tenant_id=$1`, `DELETE FROM patrol_executions WHERE tenant_id=$1`},
		{"patrol_schedules", `SELECT count(*) FROM patrol_schedules WHERE tenant_id=$1`, `DELETE FROM patrol_schedules WHERE tenant_id=$1`},
		{"patrol_routes", `SELECT count(*) FROM patrol_routes WHERE tenant_id=$1`, `DELETE FROM patrol_routes WHERE tenant_id=$1`},
		{"actions", `SELECT count(*) FROM event_actions WHERE event_id IN (SELECT id FROM events WHERE tenant_id=$1)`,
			`DELETE FROM event_actions WHERE event_id IN (SELECT id FROM events WHERE tenant_id=$1)`},
		{"orders", `SELECT count(*) FROM orders WHERE tenant_id=$1`, `DELETE FROM orders WHERE tenant_id=$1`},
		{"events", `SELECT count(*) FROM events WHERE tenant_id=$1`, `DELETE FROM events WHERE tenant_id=$1`},
		{"rules", `SELECT count(*) FROM camera_rules WHERE tenant_id=$1`, `DELETE FROM camera_rules WHERE tenant_id=$1`},
		{"tracks", `SELECT count(*) FROM track_points WHERE tenant_id=$1`, `DELETE FROM track_points WHERE tenant_id=$1`},
		{"cameras", `SELECT count(*) FROM cameras WHERE tenant_id=$1`, `DELETE FROM cameras WHERE tenant_id=$1`},
		{"areas", `SELECT count(*) FROM areas WHERE tenant_id=$1`, `DELETE FROM areas WHERE tenant_id=$1`},
		{"duty_groups", `SELECT count(*) FROM duty_groups WHERE tenant_id=$1`, `DELETE FROM duty_groups WHERE tenant_id=$1`},
		{"audit", `SELECT count(*) FROM audit_log WHERE tenant_id=$1`, `DELETE FROM audit_log WHERE tenant_id=$1`},
		{"notifications", `SELECT count(*) FROM notification_log WHERE tenant_id=$1`, `DELETE FROM notification_log WHERE tenant_id=$1`},
		{"settings", `SELECT count(*) FROM settings WHERE tenant_id=$1`, `DELETE FROM settings WHERE tenant_id=$1`},
		{"users", `SELECT count(*) FROM users WHERE tenant_id=$1`, `DELETE FROM users WHERE tenant_id=$1`},
	}
	for _, step := range steps {
		var n int
		if err := tx.QueryRow(ctx, step.count, id).Scan(&n); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, step.del, id); err != nil {
			return nil, err
		}
		counts[step.key] = n
	}
	if _, err := tx.Exec(ctx, `DELETE FROM tenants WHERE id=$1`, id); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return counts, nil
}

func (p *Postgres) ListAreas(ctx context.Context) ([]model.Area, error) {
	rows, err := p.pool.Query(ctx, `
        SELECT id, name, type, polygon, tenant_id FROM areas
        WHERE tenant_id=$1 ORDER BY id`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	areas := make([]model.Area, 0, 8)
	for rows.Next() {
		var area model.Area
		var polygon []byte
		if err := rows.Scan(&area.ID, &area.Name, &area.Type, &polygon, &area.TenantID); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(polygon, &area.Polygon); err != nil {
			area.Polygon = nil
		}
		areas = append(areas, area)
	}
	return areas, rows.Err()
}

func (p *Postgres) CreateArea(ctx context.Context, area model.Area) error {
	polygon, err := json.Marshal(area.Polygon)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO areas (id, name, type, polygon, tenant_id)
        VALUES ($1,$2,$3,$4,$5)`,
		area.ID, area.Name, area.Type, polygon, tenantOf(ctx))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return model.ErrConflict
		}
	}
	return err
}

func (p *Postgres) CreateCamera(ctx context.Context, camera model.Camera) error {
	var calibration []byte
	if camera.Calibration != nil {
		raw, err := json.Marshal(camera.Calibration)
		if err != nil {
			return err
		}
		calibration = raw
	}
	_, err := p.pool.Exec(ctx, `
        INSERT INTO cameras (id, code, name, area_id, x, y, z, heading, fov_h, fov_v, range_m, status, stream_url, calibration, updated_at, tenant_id, source_url, source_protocol, record_enabled)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`,
		camera.ID, camera.Code, camera.Name, camera.AreaID, camera.X, camera.Y, camera.Z, camera.Heading,
		camera.FovH, camera.FovV, camera.RangeM, camera.Status, camera.StreamURL, calibration, camera.UpdatedAt, tenantOf(ctx),
		camera.SourceURL, camera.SourceProtocol, camera.RecordEnabled)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return model.ErrConflict
		}
	}
	return err
}

func (p *Postgres) ListCameras(ctx context.Context) ([]model.Camera, error) {
	rows, err := p.pool.Query(ctx, cameraSelect+` WHERE tenant_id=$1 ORDER BY code`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cameras := make([]model.Camera, 0, 16)
	for rows.Next() {
		camera, err := scanCamera(rows)
		if err != nil {
			return nil, err
		}
		cameras = append(cameras, camera)
	}
	return cameras, rows.Err()
}

func (p *Postgres) GetCamera(ctx context.Context, id string) (model.Camera, error) {
	return scanCamera(p.pool.QueryRow(ctx, cameraSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
}

func (p *Postgres) GetCameraByCode(ctx context.Context, code string) (model.Camera, error) {
	return scanCamera(p.pool.QueryRow(ctx, cameraSelect+` WHERE code=$1 AND tenant_id=$2`, code, tenantOf(ctx)))
}

func (p *Postgres) UpdateCamera(ctx context.Context, id string, patch model.CameraPatch) (model.Camera, error) {
	current, err := p.GetCamera(ctx, id)
	if err != nil {
		return model.Camera{}, err
	}
	applyPatch(&current, patch)
	_, err = p.pool.Exec(ctx, `
        UPDATE cameras SET status=$2, x=$3, y=$4, z=$5, heading=$6, stream_url=$8,
            source_url=$9, source_protocol=$10, record_enabled=$11, updated_at=now()
        WHERE id=$1 AND tenant_id=$7`, id, current.Status, current.X, current.Y, current.Z, current.Heading,
		tenantOf(ctx), current.StreamURL, current.SourceURL, current.SourceProtocol, current.RecordEnabled)
	if err != nil {
		return model.Camera{}, err
	}
	return p.GetCamera(ctx, id)
}

func (p *Postgres) SetCameraCalibration(ctx context.Context, id string, calibration *model.Calibration) (model.Camera, error) {
	if calibration == nil {
		_, err := p.pool.Exec(ctx, `UPDATE cameras SET calibration=NULL, updated_at=now() WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
		if err != nil {
			return model.Camera{}, err
		}
		return p.GetCamera(ctx, id)
	}
	now := time.Now().UTC()
	clone := *calibration
	clone.SolvedAt = &now
	raw, err := json.Marshal(clone)
	if err != nil {
		return model.Camera{}, err
	}
	_, err = p.pool.Exec(ctx, `UPDATE cameras SET calibration=$2, updated_at=now() WHERE id=$1 AND tenant_id=$3`, id, raw, tenantOf(ctx))
	if err != nil {
		return model.Camera{}, err
	}
	return p.GetCamera(ctx, id)
}

func (p *Postgres) ListEvents(ctx context.Context, filter model.EventFilter) ([]model.Event, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	conditions := []string{}
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(condition, len(args)))
	}
	add("tenant_id = $%d", tenantOf(ctx))
	if filter.Status != "" {
		add("status = $%d", filter.Status)
	}
	if filter.Type != "" {
		add("type = $%d", filter.Type)
	}
	if filter.Since != nil {
		add("occurred_at >= $%d", *filter.Since)
	}
	if len(filter.CameraIDs) > 0 {
		add("camera_id = ANY($%d)", filter.CameraIDs)
	}
	query := eventSelect
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY occurred_at DESC LIMIT %d", limit)
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]model.Event, 0, limit)
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (p *Postgres) GetEvent(ctx context.Context, id string) (model.Event, error) {
	return scanEvent(p.pool.QueryRow(ctx, eventSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
}

func (p *Postgres) CreateEvents(ctx context.Context, events []model.Event) error {
	if len(events) == 0 {
		return nil
	}
	tenant := tenantOf(ctx)
	batch := &pgx.Batch{}
	for i := range events {
		payload, err := json.Marshal(events[i].Payload)
		if err != nil {
			return err
		}
		attrJSON, err := marshalEventAttributes(events[i].Attributes)
		if err != nil {
			return err
		}
		batch.Queue(`INSERT INTO events
            (id, camera_id, camera_code, camera_name, type, severity, confidence, x, y, z, occurred_at, status, payload, attributes, tenant_id)
            VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
			events[i].ID, events[i].CameraID, events[i].CameraCode, events[i].CameraName, events[i].Type, events[i].Severity,
			events[i].Confidence, events[i].X, events[i].Y, events[i].Z, events[i].OccurredAt, events[i].Status, payload, attrJSON, tenant)
	}
	results := p.pool.SendBatch(ctx, batch)
	defer results.Close()
	for range events {
		if _, err := results.Exec(); err != nil {
			return err
		}
	}
	return nil
}

func (p *Postgres) AckEvent(ctx context.Context, id string) (model.Event, error) {
	_, err := p.pool.Exec(ctx, `UPDATE events SET status='acked' WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return model.Event{}, err
	}
	return p.GetEvent(ctx, id)
}

func (p *Postgres) CloseEvent(ctx context.Context, id string) (model.Event, error) {
	_, err := p.pool.Exec(ctx, `UPDATE events SET status='closed', closed_at=now() WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return model.Event{}, err
	}
	return p.GetEvent(ctx, id)
}

// ReviewEvent moves an event to the "review" (待复核) state.
func (p *Postgres) ReviewEvent(ctx context.Context, id string) (model.Event, error) {
	_, err := p.pool.Exec(ctx, `UPDATE events SET status='review' WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return model.Event{}, err
	}
	return p.GetEvent(ctx, id)
}

// MarkEventFalsePositive marks an event as a human-confirmed false positive.
func (p *Postgres) MarkEventFalsePositive(ctx context.Context, id string) (model.Event, error) {
	_, err := p.pool.Exec(ctx, `UPDATE events SET status='false_positive', closed_at=now() WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return model.Event{}, err
	}
	return p.GetEvent(ctx, id)
}

// AddEventFeedback appends a human verdict record.
func (p *Postgres) AddEventFeedback(ctx context.Context, feedback model.EventFeedback) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO event_feedback (id, tenant_id, event_id, camera_id, camera_code, event_type, severity, verdict, actor, note, created_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		feedback.ID, tenantOf(ctx), feedback.EventID, feedback.CameraID, feedback.CameraCode,
		feedback.EventType, feedback.Severity, feedback.Verdict, feedback.Actor, feedback.Note, feedback.CreatedAt)
	return err
}

// ListEventFeedback returns verdict records, newest first.
func (p *Postgres) ListEventFeedback(ctx context.Context, filter FeedbackFilter) ([]model.EventFeedback, error) {
	query := `SELECT id, event_id, camera_id, camera_code, event_type, severity, verdict, actor, note, created_at, tenant_id
          FROM event_feedback WHERE tenant_id=$1`
	args := []any{tenantOf(ctx)}
	if filter.CameraID != "" {
		args = append(args, filter.CameraID)
		query += fmt.Sprintf(` AND camera_id=$%d`, len(args))
	}
	if filter.Verdict != "" {
		args = append(args, filter.Verdict)
		query += fmt.Sprintf(` AND verdict=$%d`, len(args))
	}
	if !filter.From.IsZero() {
		args = append(args, filter.From)
		query += fmt.Sprintf(` AND created_at >= $%d`, len(args))
	}
	if !filter.To.IsZero() {
		args = append(args, filter.To)
		query += fmt.Sprintf(` AND created_at < $%d`, len(args))
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args))
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.EventFeedback, 0, 16)
	for rows.Next() {
		var item model.EventFeedback
		if scanErr := rows.Scan(&item.ID, &item.EventID, &item.CameraID, &item.CameraCode, &item.EventType,
			&item.Severity, &item.Verdict, &item.Actor, &item.Note, &item.CreatedAt, &item.TenantID); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// EventVerdictStats aggregates events and each event's latest verdict into
// per-camera/type counts and false-positive rates.
func (p *Postgres) EventVerdictStats(ctx context.Context, from, to time.Time) ([]model.VerdictStat, error) {
	rows, err := p.pool.Query(ctx, `
        SELECT e.camera_id, MAX(e.camera_code), e.type,
               count(*)::int,
               count(*) FILTER (WHERE f.verdict = 'false_positive')::int,
               count(*) FILTER (WHERE f.verdict = 'confirmed')::int
          FROM events e
          LEFT JOIN LATERAL (
                SELECT verdict FROM event_feedback ef
                 WHERE ef.tenant_id = e.tenant_id AND ef.event_id = e.id
                 ORDER BY ef.created_at DESC, ef.id DESC LIMIT 1
          ) f ON true
         WHERE e.tenant_id = $1 AND e.occurred_at >= $2 AND e.occurred_at < $3
         GROUP BY e.camera_id, e.type
         ORDER BY e.camera_id, e.type`, tenantOf(ctx), from, to)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.VerdictStat, 0, 16)
	for rows.Next() {
		var stat model.VerdictStat
		var cameraCode string
		if scanErr := rows.Scan(&stat.CameraID, &cameraCode, &stat.EventType, &stat.Events, &stat.FalsePositives, &stat.Confirmed); scanErr != nil {
			return nil, scanErr
		}
		stat.CameraCode = cameraCode
		if reviewed := stat.FalsePositives + stat.Confirmed; reviewed > 0 {
			stat.FalsePositiveRate = float64(stat.FalsePositives) / float64(reviewed)
		}
		out = append(out, stat)
	}
	return out, rows.Err()
}

func (p *Postgres) CreateEventAction(ctx context.Context, action model.EventAction) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO event_actions (id, event_id, action, actor, target, note, at)
        VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		action.ID, action.EventID, action.Action, action.Actor, action.Target, action.Note, action.At)
	return err
}

func (p *Postgres) ListEventActions(ctx context.Context, eventID string) ([]model.EventAction, error) {
	rows, err := p.pool.Query(ctx, `
        SELECT id, event_id, action, actor, target, note, at
        FROM event_actions WHERE event_id=$1 ORDER BY at`, eventID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	actions := make([]model.EventAction, 0, 4)
	for rows.Next() {
		var action model.EventAction
		if err := rows.Scan(&action.ID, &action.EventID, &action.Action, &action.Actor,
			&action.Target, &action.Note, &action.At); err != nil {
			return nil, err
		}
		actions = append(actions, action)
	}
	return actions, rows.Err()
}

func (p *Postgres) CreateTrackPoints(ctx context.Context, points []model.TrackPoint) error {
	if len(points) == 0 {
		return nil
	}
	batch := &pgx.Batch{}
	for _, point := range points {
		batch.Queue(`INSERT INTO track_points (tenant_id, camera_id, track_id, class, x, y, z, ts)
            VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			tenantOf(ctx), point.CameraID, point.TrackID, point.Class, point.X, point.Y, point.Z, point.TS)
	}
	results := p.pool.SendBatch(ctx, batch)
	defer results.Close()
	for range points {
		if _, err := results.Exec(); err != nil {
			return err
		}
	}
	return nil
}

func (p *Postgres) ListTrackPoints(ctx context.Context, filter model.TrackFilter) ([]model.TrackPoint, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 500
	}
	conditions := []string{}
	args := []any{tenantOf(ctx)}
	conditions = append(conditions, "tenant_id = $1")
	add := func(condition string, value any) {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(condition, len(args)))
	}
	if filter.CameraID != "" {
		add("camera_id = $%d", filter.CameraID)
	}
	if filter.Since != nil {
		add("ts >= $%d", *filter.Since)
	}
	if len(filter.CameraIDs) > 0 {
		add("camera_id = ANY($%d)", filter.CameraIDs)
	}
	if filter.TrackID != "" {
		add("track_id = $%d", filter.TrackID)
	}
	if filter.Class != "" {
		add("class = $%d", filter.Class)
	}
	if filter.From != nil {
		add("ts >= $%d", *filter.From)
	}
	if filter.To != nil {
		add("ts <= $%d", *filter.To)
	}
	query := `SELECT tenant_id, track_id, camera_id, class, x, y, z, ts FROM track_points`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY ts DESC LIMIT %d", limit)
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := make([]model.TrackPoint, 0, limit)
	for rows.Next() {
		var point model.TrackPoint
		if err := rows.Scan(&point.TenantID, &point.TrackID, &point.CameraID, &point.Class,
			&point.X, &point.Y, &point.Z, &point.TS); err != nil {
			return nil, err
		}
		points = append(points, point)
	}
	return points, rows.Err()
}

func (p *Postgres) AddAudit(ctx context.Context, entry model.AuditEntry) error {
	detail, err := json.Marshal(entry.Detail)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO audit_log (id, at, actor, action, resource, detail, tenant_id)
        VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		entry.ID, entry.At, entry.Actor, entry.Action, entry.Resource, detail, tenantOf(ctx))
	return err
}

func (p *Postgres) ListAudit(ctx context.Context, filter model.AuditFilter) ([]model.AuditEntry, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	conditions := []string{}
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(condition, len(args)))
	}
	add("tenant_id = $%d", tenantOf(ctx))
	if filter.Action != "" {
		add("action = $%d", filter.Action)
	}
	if filter.Actor != "" {
		add("actor = $%d", filter.Actor)
	}
	if filter.From != nil {
		add("at >= $%d", *filter.From)
	}
	if filter.To != nil {
		add("at <= $%d", *filter.To)
	}
	query := `SELECT id, at, actor, action, resource, detail, tenant_id FROM audit_log`
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY at DESC LIMIT %d", limit)
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]model.AuditEntry, 0, limit)
	for rows.Next() {
		var entry model.AuditEntry
		var detail []byte
		if err := rows.Scan(&entry.ID, &entry.At, &entry.Actor, &entry.Action, &entry.Resource, &detail, &entry.TenantID); err != nil {
			return nil, err
		}
		if len(detail) > 0 {
			_ = json.Unmarshal(detail, &entry.Detail)
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (p *Postgres) Stats(ctx context.Context, from, to time.Time, cameraIDs []string) (model.StatsSummary, error) {
	tenant := tenantOf(ctx)
	summary := model.StatsSummary{
		From:   from,
		To:     to,
		Totals: model.StatsTotals{BySeverity: map[string]int64{}, ByType: map[string]int64{}},
	}

	var filterArg []string
	if len(cameraIDs) > 0 {
		filterArg = cameraIDs
	}
	severityRows, err := p.pool.Query(ctx,
		`SELECT severity, count(*) FROM events
		 WHERE tenant_id = $4 AND occurred_at >= $1 AND occurred_at <= $2 AND ($3::text[] IS NULL OR camera_id = ANY($3))
		 GROUP BY severity`, from, to, filterArg, tenant)
	if err != nil {
		return summary, err
	}
	for severityRows.Next() {
		var severity string
		var count int64
		if scanErr := severityRows.Scan(&severity, &count); scanErr != nil {
			severityRows.Close()
			return summary, scanErr
		}
		summary.Totals.BySeverity[severity] = count
		summary.Totals.Events += count
	}
	severityRows.Close()

	typeRows, err := p.pool.Query(ctx,
		`SELECT type, count(*) FROM events
		 WHERE tenant_id = $4 AND occurred_at >= $1 AND occurred_at <= $2 AND ($3::text[] IS NULL OR camera_id = ANY($3))
		 GROUP BY type`, from, to, filterArg, tenant)
	if err != nil {
		return summary, err
	}
	for typeRows.Next() {
		var eventType string
		var count int64
		if scanErr := typeRows.Scan(&eventType, &count); scanErr != nil {
			typeRows.Close()
			return summary, scanErr
		}
		summary.Totals.ByType[eventType] = count
	}
	typeRows.Close()

	cameraRows, err := p.pool.Query(ctx, `
        SELECT e.camera_id, c.code, c.name, count(*) AS count
        FROM events e JOIN cameras c ON c.id = e.camera_id AND c.tenant_id = e.tenant_id
        WHERE e.tenant_id = $4 AND e.occurred_at >= $1 AND e.occurred_at <= $2 AND ($3::text[] IS NULL OR e.camera_id = ANY($3))
        GROUP BY e.camera_id, c.code, c.name ORDER BY count DESC LIMIT 20`, from, to, filterArg, tenant)
	if err != nil {
		return summary, err
	}
	for cameraRows.Next() {
		var stat model.CameraStat
		if scanErr := cameraRows.Scan(&stat.CameraID, &stat.Code, &stat.Name, &stat.Count); scanErr != nil {
			cameraRows.Close()
			return summary, scanErr
		}
		summary.ByCamera = append(summary.ByCamera, stat)
	}
	cameraRows.Close()

	hourRows, err := p.pool.Query(ctx, `
        SELECT date_trunc('hour', occurred_at) AS hour, count(*)
        FROM events WHERE tenant_id = $4 AND occurred_at >= $1 AND occurred_at <= $2 AND ($3::text[] IS NULL OR camera_id = ANY($3))
        GROUP BY hour ORDER BY hour`, from, to, filterArg, tenant)
	if err != nil {
		return summary, err
	}
	for hourRows.Next() {
		var stat model.HourStat
		if scanErr := hourRows.Scan(&stat.Hour, &stat.Count); scanErr != nil {
			hourRows.Close()
			return summary, scanErr
		}
		summary.ByHour = append(summary.ByHour, stat)
	}
	hourRows.Close()
	return summary, nil
}

func (p *Postgres) Counts(ctx context.Context) (model.Counts, error) {
	tenant := tenantOf(ctx)
	var counts model.Counts
	err := p.pool.QueryRow(ctx, `
        SELECT (SELECT count(*) FROM events WHERE tenant_id=$1),
               (SELECT count(*) FROM cameras WHERE status='online' AND tenant_id=$1)`, tenant).
		Scan(&counts.EventsTotal, &counts.OnlineCameras)
	return counts, err
}

const cameraSelect = `SELECT id, code, name, area_id, x, y, z, heading, fov_h, fov_v, range_m, status, stream_url, calibration, updated_at, tenant_id, source_url, source_protocol, record_enabled FROM cameras`

const eventSelect = `SELECT id, camera_id, camera_code, camera_name, type, severity, confidence,
                            x, y, z, occurred_at, status, closed_at, escalated_at, re_escalated_at, payload, attributes, tenant_id FROM events`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanCamera(row rowScanner) (model.Camera, error) {
	var camera model.Camera
	var calibration []byte
	err := row.Scan(&camera.ID, &camera.Code, &camera.Name, &camera.AreaID, &camera.X, &camera.Y, &camera.Z,
		&camera.Heading, &camera.FovH, &camera.FovV, &camera.RangeM, &camera.Status, &camera.StreamURL,
		&calibration, &camera.UpdatedAt, &camera.TenantID, &camera.SourceURL, &camera.SourceProtocol,
		&camera.RecordEnabled)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.Camera{}, model.ErrNotFound
		}
		return model.Camera{}, err
	}
	if len(calibration) > 0 {
		var parsed model.Calibration
		if err := json.Unmarshal(calibration, &parsed); err == nil {
			camera.Calibration = &parsed
		}
	}
	return camera, nil
}

func scanEvent(row rowScanner) (model.Event, error) {
	var event model.Event
	var payload, attributes []byte
	err := row.Scan(&event.ID, &event.CameraID, &event.CameraCode, &event.CameraName, &event.Type, &event.Severity,
		&event.Confidence, &event.X, &event.Y, &event.Z, &event.OccurredAt, &event.Status, &event.ClosedAt,
		&event.EscalatedAt, &event.ReEscalatedAt, &payload, &attributes, &event.TenantID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.Event{}, model.ErrNotFound
		}
		return model.Event{}, err
	}
	event.OccurredAt = event.OccurredAt.UTC()
	if event.ClosedAt != nil {
		closed := event.ClosedAt.UTC()
		event.ClosedAt = &closed
	}
	if event.EscalatedAt != nil {
		escalated := event.EscalatedAt.UTC()
		event.EscalatedAt = &escalated
	}
	if event.ReEscalatedAt != nil {
		stamp := event.ReEscalatedAt.UTC()
		event.ReEscalatedAt = &stamp
	}
	if len(payload) > 0 {
		_ = json.Unmarshal(payload, &event.Payload)
	}
	if len(attributes) > 0 {
		_ = json.Unmarshal(attributes, &event.Attributes)
	}
	if len(event.Attributes) == 0 {
		event.Attributes = nil
	}
	return event, nil
}

func (p *Postgres) GetCameraRules(ctx context.Context, cameraID string) (model.CameraRules, error) {
	var rules model.CameraRules
	var classes, roi []byte
	var timeThresholds []byte
	err := p.pool.QueryRow(ctx, `
        SELECT camera_id, confidence_threshold, dedupe_seconds, enabled_classes, roi, updated_at, tenant_id,
               confirm_frames, confirm_window_seconds, min_track_seconds, min_box_area, max_box_area, time_thresholds
        FROM camera_rules WHERE camera_id=$1 AND tenant_id=$2`, cameraID, tenantOf(ctx)).
		Scan(&rules.CameraID, &rules.ConfidenceThreshold, &rules.DedupeSeconds, &classes, &roi, &rules.UpdatedAt, &rules.TenantID,
			&rules.ConfirmFrames, &rules.ConfirmWindowSeconds, &rules.MinTrackSeconds, &rules.MinBoxArea, &rules.MaxBoxArea, &timeThresholds)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.CameraRules{}, model.ErrNotFound
		}
		return model.CameraRules{}, err
	}
	if len(classes) > 0 {
		_ = json.Unmarshal(classes, &rules.EnabledClasses)
	}
	if len(roi) > 0 {
		_ = json.Unmarshal(roi, &rules.ROI)
	}
	if len(timeThresholds) > 0 {
		_ = json.Unmarshal(timeThresholds, &rules.TimeThresholds)
	}
	if rules.TimeThresholds == nil {
		rules.TimeThresholds = []model.CameraTimeThreshold{}
	}
	return rules, nil
}

func (p *Postgres) SetCameraRules(ctx context.Context, rules model.CameraRules) (model.CameraRules, error) {
	classes, err := json.Marshal(rules.EnabledClasses)
	if err != nil {
		return model.CameraRules{}, err
	}
	var roi []byte
	if len(rules.ROI) > 0 {
		roi, err = json.Marshal(rules.ROI)
		if err != nil {
			return model.CameraRules{}, err
		}
	}
	timeThresholds, err := json.Marshal(rules.TimeThresholds)
	if err != nil {
		return model.CameraRules{}, err
	}
	if rules.TimeThresholds == nil {
		timeThresholds = []byte("[]")
	}
	tenant := tenantOf(ctx)
	_, err = p.pool.Exec(ctx, `
        INSERT INTO camera_rules (camera_id, confidence_threshold, dedupe_seconds, enabled_classes, roi, updated_at, tenant_id,
                                  confirm_frames, confirm_window_seconds, min_track_seconds, min_box_area, max_box_area, time_thresholds)
        VALUES ($1,$2,$3,$4,$5,now(),$6,$7,$8,$9,$10,$11,$12)
        ON CONFLICT (tenant_id, camera_id) DO UPDATE SET
            confidence_threshold=EXCLUDED.confidence_threshold,
            dedupe_seconds=EXCLUDED.dedupe_seconds,
            enabled_classes=EXCLUDED.enabled_classes,
            roi=EXCLUDED.roi,
            confirm_frames=EXCLUDED.confirm_frames,
            confirm_window_seconds=EXCLUDED.confirm_window_seconds,
            min_track_seconds=EXCLUDED.min_track_seconds,
            min_box_area=EXCLUDED.min_box_area,
            max_box_area=EXCLUDED.max_box_area,
            time_thresholds=EXCLUDED.time_thresholds,
            updated_at=now()`,
		rules.CameraID, rules.ConfidenceThreshold, rules.DedupeSeconds, classes, roi, tenant,
		rules.ConfirmFrames, rules.ConfirmWindowSeconds, rules.MinTrackSeconds, rules.MinBoxArea, rules.MaxBoxArea, timeThresholds)
	if err != nil {
		return model.CameraRules{}, err
	}
	return p.GetCameraRules(ctx, rules.CameraID)
}

func (p *Postgres) CreateOrder(ctx context.Context, order model.Order) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO orders (id, event_id, camera_id, title, status, priority, assignee, note, created_at, updated_at, tenant_id)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		order.ID, nullableString(order.EventID), order.CameraID, order.Title, order.Status, order.Priority,
		order.Assignee, order.Note, order.CreatedAt, order.UpdatedAt, tenantOf(ctx))
	return err
}

func (p *Postgres) GetOrder(ctx context.Context, id string) (model.Order, error) {
	return scanOrder(p.pool.QueryRow(ctx, orderSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
}

func (p *Postgres) UpdateOrder(ctx context.Context, id string, update model.OrderUpdate) (model.Order, error) {
	current, err := p.GetOrder(ctx, id)
	if err != nil {
		return model.Order{}, err
	}
	now := time.Now().UTC()
	if update.Status != nil {
		current.Status = *update.Status
		if current.Status == "done" || current.Status == "cancelled" {
			closed := now
			current.ClosedAt = &closed
		}
	}
	if update.Assignee != nil {
		current.Assignee = *update.Assignee
	}
	if update.Note != nil {
		current.Note = *update.Note
	}
	_, err = p.pool.Exec(ctx, `
        UPDATE orders SET status=$2, assignee=$3, note=$4, updated_at=$5, closed_at=$6
        WHERE id=$1 AND tenant_id=$7`,
		id, current.Status, current.Assignee, current.Note, now, current.ClosedAt, tenantOf(ctx))
	if err != nil {
		return model.Order{}, err
	}
	return p.GetOrder(ctx, id)
}

func (p *Postgres) ListOrders(ctx context.Context, filter model.OrderFilter) ([]model.Order, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	conditions := []string{}
	args := []any{}
	add := func(condition string, value any) {
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf(condition, len(args)))
	}
	add("tenant_id = $%d", tenantOf(ctx))
	if filter.Status != "" {
		add("status = $%d", filter.Status)
	}
	if filter.Assignee != "" {
		add("assignee = $%d", filter.Assignee)
	}
	if filter.EventID != "" {
		add("event_id = $%d", filter.EventID)
	}
	if len(filter.CameraIDs) > 0 {
		add("camera_id = ANY($%d)", filter.CameraIDs)
	}
	query := orderSelect
	if len(conditions) > 0 {
		query += " WHERE " + strings.Join(conditions, " AND ")
	}
	query += fmt.Sprintf(" ORDER BY created_at DESC LIMIT %d", limit)
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	orders := make([]model.Order, 0, limit)
	for rows.Next() {
		order, err := scanOrder(rows)
		if err != nil {
			return nil, err
		}
		orders = append(orders, order)
	}
	return orders, rows.Err()
}

const orderSelect = `SELECT id, event_id, camera_id, title, status, priority, assignee, note, created_at, updated_at, closed_at, tenant_id FROM orders`

func scanOrder(row rowScanner) (model.Order, error) {
	var order model.Order
	var eventID sql.NullString
	err := row.Scan(&order.ID, &eventID, &order.CameraID, &order.Title, &order.Status, &order.Priority,
		&order.Assignee, &order.Note, &order.CreatedAt, &order.UpdatedAt, &order.ClosedAt, &order.TenantID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.Order{}, model.ErrNotFound
		}
		return model.Order{}, err
	}
	order.EventID = eventID.String
	order.CreatedAt = order.CreatedAt.UTC()
	order.UpdatedAt = order.UpdatedAt.UTC()
	if order.ClosedAt != nil {
		closed := order.ClosedAt.UTC()
		order.ClosedAt = &closed
	}
	return order, nil
}

func (p *Postgres) GetSetting(ctx context.Context, key string) ([]byte, bool, error) {
	var value []byte
	err := p.pool.QueryRow(ctx, `SELECT value FROM settings WHERE tenant_id=$1 AND key=$2`, tenantOf(ctx), key).Scan(&value)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, false, nil
		}
		return nil, false, err
	}
	return value, true, nil
}

func (p *Postgres) SetSetting(ctx context.Context, key string, value []byte) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO settings (tenant_id, key, value, updated_at) VALUES ($1,$2,$3,now())
        ON CONFLICT (tenant_id, key) DO UPDATE SET value=EXCLUDED.value, updated_at=now()`,
		tenantOf(ctx), key, value)
	return err
}

func (p *Postgres) CreateNotificationLog(ctx context.Context, entry model.NotificationLog) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO notification_log (id, at, kind, event_id, url, format, ok, status_code, error, attempts, tenant_id)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		entry.ID, entry.At, entry.Kind, entry.EventID, entry.URL, entry.Format,
		entry.OK, entry.StatusCode, entry.Error, entry.Attempts, tenantOf(ctx))
	return err
}

func (p *Postgres) ListNotificationLog(ctx context.Context, limit int) ([]model.NotificationLog, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := p.pool.Query(ctx, `
        SELECT id, at, kind, event_id, url, format, ok, status_code, error, attempts, tenant_id
        FROM notification_log WHERE tenant_id=$1 ORDER BY at DESC LIMIT $2`, tenantOf(ctx), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.NotificationLog, 0, limit)
	for rows.Next() {
		var entry model.NotificationLog
		if err := rows.Scan(&entry.ID, &entry.At, &entry.Kind, &entry.EventID, &entry.URL,
			&entry.Format, &entry.OK, &entry.StatusCode, &entry.Error, &entry.Attempts, &entry.TenantID); err != nil {
			return nil, err
		}
		entry.At = entry.At.UTC()
		out = append(out, entry)
	}
	return out, rows.Err()
}

func (p *Postgres) EscalateStale(ctx context.Context, before time.Time, severities []string) ([]model.Event, error) {
	if len(severities) == 0 {
		return nil, nil
	}
	rows, err := p.pool.Query(ctx, `
        UPDATE events SET escalated_at = now()
        WHERE tenant_id = $3 AND status NOT IN ('closed','false_positive','review') AND escalated_at IS NULL
          AND occurred_at < $1 AND severity = ANY($2)
        RETURNING id, camera_id, camera_code, camera_name, type, severity, confidence,
                  x, y, z, occurred_at, status, closed_at, escalated_at, re_escalated_at, payload, attributes, tenant_id`, before, severities, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]model.Event, 0, 8)
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (p *Postgres) CreateDutyGroup(ctx context.Context, group model.DutyGroup) error {
	areas, _ := json.Marshal(group.Areas)
	operators, _ := json.Marshal(group.Operators)
	shifts, _ := json.Marshal(group.Shifts)
	_, err := p.pool.Exec(ctx, `
        INSERT INTO duty_groups (id, tenant_id, name, areas, operators, rotation, shifts, active, created_at, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		group.ID, tenantOf(ctx), group.Name, areas, operators, group.Rotation, shifts, group.Active, group.CreatedAt, group.UpdatedAt)
	return err
}

func (p *Postgres) GetDutyGroup(ctx context.Context, id string) (model.DutyGroup, error) {
	return scanDutyGroup(p.pool.QueryRow(ctx, dutySelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
}

func (p *Postgres) ListDutyGroups(ctx context.Context) ([]model.DutyGroup, error) {
	rows, err := p.pool.Query(ctx, dutySelect+` WHERE tenant_id=$1 ORDER BY created_at`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	groups := make([]model.DutyGroup, 0, 4)
	for rows.Next() {
		group, err := scanDutyGroup(rows)
		if err != nil {
			return nil, err
		}
		groups = append(groups, group)
	}
	return groups, rows.Err()
}

func (p *Postgres) UpdateDutyGroup(ctx context.Context, id string, group model.DutyGroup) (model.DutyGroup, error) {
	areas, _ := json.Marshal(group.Areas)
	operators, _ := json.Marshal(group.Operators)
	shifts, _ := json.Marshal(group.Shifts)
	_, err := p.pool.Exec(ctx, `
        UPDATE duty_groups SET name=$2, areas=$3, operators=$4, rotation=$5, shifts=$6, active=$7, updated_at=now()
        WHERE id=$1 AND tenant_id=$8`, id, group.Name, areas, operators, group.Rotation, shifts, group.Active, tenantOf(ctx))
	if err != nil {
		return model.DutyGroup{}, err
	}
	return p.GetDutyGroup(ctx, id)
}

func (p *Postgres) DeleteDutyGroup(ctx context.Context, id string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM duty_groups WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

const dutySelect = `SELECT id, tenant_id, name, areas, operators, rotation, shifts, active, created_at, updated_at FROM duty_groups`

type dutyScanner interface {
	Scan(dest ...any) error
}

func scanDutyGroup(row dutyScanner) (model.DutyGroup, error) {
	var group model.DutyGroup
	var areas, operators, shifts []byte
	err := row.Scan(&group.ID, &group.TenantID, &group.Name, &areas, &operators, &group.Rotation, &shifts, &group.Active, &group.CreatedAt, &group.UpdatedAt)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.DutyGroup{}, model.ErrNotFound
		}
		return model.DutyGroup{}, err
	}
	if len(areas) > 0 {
		_ = json.Unmarshal(areas, &group.Areas)
	}
	if len(operators) > 0 {
		_ = json.Unmarshal(operators, &group.Operators)
	}
	if len(shifts) > 0 {
		_ = json.Unmarshal(shifts, &group.Shifts)
	}
	group.CreatedAt = group.CreatedAt.UTC()
	group.UpdatedAt = group.UpdatedAt.UTC()
	return group, nil
}

func (p *Postgres) GetUserAccountByUsername(ctx context.Context, username string) (model.UserAccount, bool, error) {
	account, err := scanUserAccount(p.pool.QueryRow(ctx, userSelect+` WHERE username=$1 AND tenant_id=$2`, username, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return model.UserAccount{}, false, nil
		}
		return model.UserAccount{}, false, err
	}
	return account, true, nil
}

func (p *Postgres) GetUserAccountByID(ctx context.Context, id string) (model.UserAccount, bool, error) {
	account, err := scanUserAccount(p.pool.QueryRow(ctx, userSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return model.UserAccount{}, false, nil
		}
		return model.UserAccount{}, false, err
	}
	return account, true, nil
}

func (p *Postgres) ListUserAccounts(ctx context.Context) ([]model.UserAccount, error) {
	rows, err := p.pool.Query(ctx, userSelect+` WHERE tenant_id=$1 ORDER BY username`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	accounts := make([]model.UserAccount, 0, 8)
	for rows.Next() {
		account, err := scanUserAccount(rows)
		if err != nil {
			return nil, err
		}
		accounts = append(accounts, account)
	}
	return accounts, rows.Err()
}

func (p *Postgres) CreateUserAccount(ctx context.Context, account model.UserAccount) error {
	areas, _ := json.Marshal(account.Areas)
	_, err := p.pool.Exec(ctx, `
        INSERT INTO users (id, username, display_name, role, areas, active, token_version, password_hash, created_at, updated_at, tenant_id)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		account.ID, account.Username, account.DisplayName, account.Role, areas, account.Active,
		account.TokenVersion, account.PasswordHash, account.CreatedAt, account.UpdatedAt, tenantOf(ctx))
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return model.ErrConflict
	}
	return err
}

func (p *Postgres) UpdateUserAccount(ctx context.Context, account model.UserAccount) error {
	areas, _ := json.Marshal(account.Areas)
	tag, err := p.pool.Exec(ctx, `
        UPDATE users SET username=$2, display_name=$3, role=$4, areas=$5, active=$6,
                         token_version=$7, password_hash=$8, updated_at=now()
        WHERE id=$1 AND tenant_id=$9`,
		account.ID, account.Username, account.DisplayName, account.Role, areas,
		account.Active, account.TokenVersion, account.PasswordHash, tenantOf(ctx))
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return model.ErrConflict
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func (p *Postgres) DeleteUserAccount(ctx context.Context, id string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM users WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

const userSelect = `SELECT id, username, display_name, role, areas, active, token_version, password_hash, created_at, updated_at, tenant_id FROM users`

func scanUserAccount(row rowScanner) (model.UserAccount, error) {
	var account model.UserAccount
	var areas []byte
	err := row.Scan(&account.ID, &account.Username, &account.DisplayName, &account.Role,
		&areas, &account.Active, &account.TokenVersion, &account.PasswordHash, &account.CreatedAt, &account.UpdatedAt, &account.TenantID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.UserAccount{}, model.ErrNotFound
		}
		return model.UserAccount{}, err
	}
	if len(areas) > 0 {
		_ = json.Unmarshal(areas, &account.Areas)
	}
	account.CreatedAt = account.CreatedAt.UTC()
	account.UpdatedAt = account.UpdatedAt.UTC()
	return account, nil
}

func (p *Postgres) FindOpenOrderForEvent(ctx context.Context, eventID string) (model.Order, bool, error) {
	order, err := scanOrder(p.pool.QueryRow(ctx, orderSelect+`
        WHERE event_id=$1 AND tenant_id=$2 AND status IN ('open','assigned','processing')
        ORDER BY created_at DESC LIMIT 1`, eventID, tenantOf(ctx)))
	if err != nil {
		if err == model.ErrNotFound {
			return model.Order{}, false, nil
		}
		return model.Order{}, false, err
	}
	return order, true, nil
}

func (p *Postgres) ReEscalateStale(ctx context.Context, before time.Time, severities []string) ([]model.Event, error) {
	if len(severities) == 0 {
		return nil, nil
	}
	rows, err := p.pool.Query(ctx, `
        UPDATE events SET re_escalated_at = now()
        WHERE tenant_id = $3 AND status NOT IN ('closed','false_positive','review') AND escalated_at IS NOT NULL AND re_escalated_at IS NULL
          AND escalated_at < $1 AND severity = ANY($2)
        RETURNING id, camera_id, camera_code, camera_name, type, severity, confidence,
                  x, y, z, occurred_at, status, closed_at, escalated_at, re_escalated_at, payload, attributes, tenant_id`, before, severities, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := make([]model.Event, 0, 4)
	for rows.Next() {
		event, err := scanEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, event)
	}
	return events, rows.Err()
}

func (p *Postgres) CreateRefreshToken(ctx context.Context, token model.RefreshToken) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO refresh_tokens (id, user_id, token_hash, expires_at, created_at, revoked, ip, user_agent, tenant_id)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		token.ID, token.UserID, token.TokenHash, token.ExpiresAt, token.CreatedAt,
		token.Revoked, token.IP, token.UserAgent, tenantOf(ctx))
	return err
}

func (p *Postgres) GetRefreshTokenByHash(ctx context.Context, tokenHash string) (model.RefreshToken, bool, error) {
	token, err := scanRefreshToken(p.pool.QueryRow(ctx, refreshSelect+` WHERE token_hash=$1 AND tenant_id=$2`, tokenHash, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return model.RefreshToken{}, false, nil
		}
		return model.RefreshToken{}, false, err
	}
	return token, true, nil
}

func (p *Postgres) RevokeRefreshToken(ctx context.Context, id string) error {
	_, err := p.pool.Exec(ctx, `UPDATE refresh_tokens SET revoked=true WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	return err
}

func (p *Postgres) RevokeUserRefreshTokens(ctx context.Context, userID string) error {
	_, err := p.pool.Exec(ctx, `UPDATE refresh_tokens SET revoked=true WHERE user_id=$1 AND tenant_id=$2`, userID, tenantOf(ctx))
	return err
}

func (p *Postgres) ListUserRefreshTokens(ctx context.Context, userID string) ([]model.RefreshToken, error) {
	rows, err := p.pool.Query(ctx, refreshSelect+` WHERE user_id=$1 AND tenant_id=$2 ORDER BY created_at DESC`, userID, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tokens := make([]model.RefreshToken, 0, 4)
	for rows.Next() {
		token, err := scanRefreshToken(rows)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, token)
	}
	return tokens, rows.Err()
}

const refreshSelect = `SELECT id, user_id, token_hash, expires_at, created_at, revoked, ip, user_agent, tenant_id FROM refresh_tokens`

func scanRefreshToken(row rowScanner) (model.RefreshToken, error) {
	var token model.RefreshToken
	err := row.Scan(&token.ID, &token.UserID, &token.TokenHash, &token.ExpiresAt,
		&token.CreatedAt, &token.Revoked, &token.IP, &token.UserAgent, &token.TenantID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.RefreshToken{}, model.ErrNotFound
		}
		return model.RefreshToken{}, err
	}
	token.ExpiresAt = token.ExpiresAt.UTC()
	token.CreatedAt = token.CreatedAt.UTC()
	return token, nil
}

func (p *Postgres) CreatePatrolRoute(ctx context.Context, route model.PatrolRoute) error {
	waypoints, _ := json.Marshal(route.Waypoints)
	cameras, _ := json.Marshal(route.CameraIDs)
	_, err := p.pool.Exec(ctx, `
        INSERT INTO patrol_routes (id, name, waypoints, camera_ids, interval_seconds, created_by, created_at, updated_at, tenant_id)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		route.ID, route.Name, waypoints, cameras, route.IntervalSeconds, route.CreatedBy,
		route.CreatedAt, route.UpdatedAt, tenantOf(ctx))
	return err
}

func (p *Postgres) GetPatrolRoute(ctx context.Context, id string) (model.PatrolRoute, bool, error) {
	route, err := scanPatrolRoute(p.pool.QueryRow(ctx, patrolSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return model.PatrolRoute{}, false, nil
		}
		return model.PatrolRoute{}, false, err
	}
	return route, true, nil
}

func (p *Postgres) ListPatrolRoutes(ctx context.Context) ([]model.PatrolRoute, error) {
	rows, err := p.pool.Query(ctx, patrolSelect+` WHERE tenant_id=$1 ORDER BY created_at DESC`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	routes := make([]model.PatrolRoute, 0, 4)
	for rows.Next() {
		route, err := scanPatrolRoute(rows)
		if err != nil {
			return nil, err
		}
		routes = append(routes, route)
	}
	return routes, rows.Err()
}

func (p *Postgres) UpdatePatrolRoute(ctx context.Context, route model.PatrolRoute) error {
	waypoints, _ := json.Marshal(route.Waypoints)
	cameras, _ := json.Marshal(route.CameraIDs)
	tag, err := p.pool.Exec(ctx, `
        UPDATE patrol_routes SET name=$2, waypoints=$3, camera_ids=$4, interval_seconds=$5, updated_at=now()
        WHERE id=$1 AND tenant_id=$6`, route.ID, route.Name, waypoints, cameras, route.IntervalSeconds, tenantOf(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func (p *Postgres) DeletePatrolRoute(ctx context.Context, id string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM patrol_routes WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

const patrolSelect = `SELECT id, name, waypoints, camera_ids, interval_seconds, created_by, created_at, updated_at, tenant_id FROM patrol_routes`

func scanPatrolRoute(row rowScanner) (model.PatrolRoute, error) {
	var route model.PatrolRoute
	var waypoints, cameras []byte
	err := row.Scan(&route.ID, &route.Name, &waypoints, &cameras, &route.IntervalSeconds,
		&route.CreatedBy, &route.CreatedAt, &route.UpdatedAt, &route.TenantID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.PatrolRoute{}, model.ErrNotFound
		}
		return model.PatrolRoute{}, err
	}
	if len(waypoints) > 0 {
		_ = json.Unmarshal(waypoints, &route.Waypoints)
	}
	if len(cameras) > 0 {
		_ = json.Unmarshal(cameras, &route.CameraIDs)
	}
	route.CreatedAt = route.CreatedAt.UTC()
	route.UpdatedAt = route.UpdatedAt.UTC()
	return route, nil
}

func (p *Postgres) CreatePatrolSchedule(ctx context.Context, schedule model.PatrolSchedule) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO patrol_schedules (id, name, route_id, interval_minutes, enabled, created_by, created_at, updated_at, next_run_at, tenant_id)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		schedule.ID, schedule.Name, schedule.RouteID, schedule.IntervalMinutes, schedule.Enabled,
		schedule.CreatedBy, schedule.CreatedAt, schedule.UpdatedAt, schedule.NextRunAt, tenantOf(ctx))
	return err
}

func (p *Postgres) GetPatrolSchedule(ctx context.Context, id string) (model.PatrolSchedule, bool, error) {
	schedule, err := scanPatrolSchedule(p.pool.QueryRow(ctx, patrolScheduleSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return model.PatrolSchedule{}, false, nil
		}
		return model.PatrolSchedule{}, false, err
	}
	return schedule, true, nil
}

func (p *Postgres) ListPatrolSchedules(ctx context.Context) ([]model.PatrolSchedule, error) {
	rows, err := p.pool.Query(ctx, patrolScheduleSelect+` WHERE tenant_id=$1 ORDER BY created_at DESC`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	schedules := make([]model.PatrolSchedule, 0, 4)
	for rows.Next() {
		schedule, err := scanPatrolSchedule(rows)
		if err != nil {
			return nil, err
		}
		schedules = append(schedules, schedule)
	}
	return schedules, rows.Err()
}

func (p *Postgres) UpdatePatrolSchedule(ctx context.Context, schedule model.PatrolSchedule) error {
	tag, err := p.pool.Exec(ctx, `
        UPDATE patrol_schedules SET name=$2, route_id=$3, interval_minutes=$4, enabled=$5, updated_at=now(), next_run_at=$6
        WHERE id=$1 AND tenant_id=$7`, schedule.ID, schedule.Name, schedule.RouteID, schedule.IntervalMinutes, schedule.Enabled, schedule.NextRunAt, tenantOf(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func (p *Postgres) DeletePatrolSchedule(ctx context.Context, id string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM patrol_schedules WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

func (p *Postgres) CreatePatrolExecution(ctx context.Context, execution model.PatrolExecution) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO patrol_executions (id, schedule_id, route_id, route_name, event_id, status, assignee, result, note, order_id, scheduled_at, created_at, started_at, finished_at, tenant_id)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		execution.ID, execution.ScheduleID, execution.RouteID, execution.RouteName, execution.EventID, execution.Status,
		execution.Assignee, execution.Result, execution.Note, execution.OrderID,
		execution.ScheduledAt, execution.CreatedAt, execution.StartedAt, execution.FinishedAt, tenantOf(ctx))
	return err
}

func (p *Postgres) GetPatrolExecution(ctx context.Context, id string) (model.PatrolExecution, bool, error) {
	execution, err := scanPatrolExecution(p.pool.QueryRow(ctx, patrolExecutionSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, model.ErrNotFound) {
			return model.PatrolExecution{}, false, nil
		}
		return model.PatrolExecution{}, false, err
	}
	return execution, true, nil
}

func (p *Postgres) ListPatrolExecutions(ctx context.Context, filter model.PatrolExecutionFilter) ([]model.PatrolExecution, error) {
	where := " WHERE tenant_id=$1"
	args := make([]any, 1, 6)
	args[0] = tenantOf(ctx)
	if filter.Status != "" {
		args = append(args, filter.Status)
		where += fmt.Sprintf(" AND status=$%d", len(args))
	}
	if filter.ScheduleID != "" {
		args = append(args, filter.ScheduleID)
		where += fmt.Sprintf(" AND schedule_id=$%d", len(args))
	}
	if filter.EventID != "" {
		args = append(args, filter.EventID)
		where += fmt.Sprintf(" AND event_id=$%d", len(args))
	}
	if filter.From != nil {
		args = append(args, *filter.From)
		where += fmt.Sprintf(" AND created_at >= $%d", len(args))
	}
	if filter.To != nil {
		args = append(args, *filter.To)
		where += fmt.Sprintf(" AND created_at <= $%d", len(args))
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	args = append(args, limit)
	rows, err := p.pool.Query(ctx, patrolExecutionSelect+where+fmt.Sprintf(" ORDER BY created_at DESC LIMIT $%d", len(args)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	executions := make([]model.PatrolExecution, 0, limit)
	for rows.Next() {
		execution, err := scanPatrolExecution(rows)
		if err != nil {
			return nil, err
		}
		executions = append(executions, execution)
	}
	return executions, rows.Err()
}

func (p *Postgres) UpdatePatrolExecution(ctx context.Context, execution model.PatrolExecution) error {
	tag, err := p.pool.Exec(ctx, `
        UPDATE patrol_executions SET status=$2, assignee=$3, result=$4, note=$5, order_id=$6, started_at=$7, finished_at=$8
        WHERE id=$1 AND tenant_id=$9`, execution.ID, execution.Status, execution.Assignee, execution.Result,
		execution.Note, execution.OrderID, execution.StartedAt, execution.FinishedAt, tenantOf(ctx))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return model.ErrNotFound
	}
	return nil
}

const patrolScheduleSelect = `SELECT id, name, route_id, interval_minutes, enabled, created_by, created_at, updated_at, next_run_at, tenant_id FROM patrol_schedules`

func scanPatrolSchedule(row rowScanner) (model.PatrolSchedule, error) {
	var schedule model.PatrolSchedule
	err := row.Scan(&schedule.ID, &schedule.Name, &schedule.RouteID, &schedule.IntervalMinutes,
		&schedule.Enabled, &schedule.CreatedBy, &schedule.CreatedAt, &schedule.UpdatedAt, &schedule.NextRunAt, &schedule.TenantID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.PatrolSchedule{}, model.ErrNotFound
		}
		return model.PatrolSchedule{}, err
	}
	schedule.CreatedAt = schedule.CreatedAt.UTC()
	schedule.UpdatedAt = schedule.UpdatedAt.UTC()
	schedule.NextRunAt = schedule.NextRunAt.UTC()
	return schedule, nil
}

const patrolExecutionSelect = `SELECT id, schedule_id, route_id, route_name, event_id, status, assignee, result, note, order_id, scheduled_at, created_at, started_at, finished_at, tenant_id FROM patrol_executions`

func scanPatrolExecution(row rowScanner) (model.PatrolExecution, error) {
	var execution model.PatrolExecution
	err := row.Scan(&execution.ID, &execution.ScheduleID, &execution.RouteID, &execution.RouteName,
		&execution.EventID, &execution.Status, &execution.Assignee, &execution.Result, &execution.Note, &execution.OrderID,
		&execution.ScheduledAt, &execution.CreatedAt, &execution.StartedAt, &execution.FinishedAt, &execution.TenantID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return model.PatrolExecution{}, model.ErrNotFound
		}
		return model.PatrolExecution{}, err
	}
	execution.ScheduledAt = execution.ScheduledAt.UTC()
	execution.CreatedAt = execution.CreatedAt.UTC()
	if execution.StartedAt != nil {
		stamp := execution.StartedAt.UTC()
		execution.StartedAt = &stamp
	}
	if execution.FinishedAt != nil {
		stamp := execution.FinishedAt.UTC()
		execution.FinishedAt = &stamp
	}
	return execution, nil
}

func (p *Postgres) DeletePatrolExecutions(ctx context.Context, before time.Time, statuses []string) (int, error) {
	tag, err := p.pool.Exec(ctx,
		`DELETE FROM patrol_executions WHERE tenant_id=$1 AND created_at <= $2 AND status = ANY($3)`,
		tenantOf(ctx), before, statuses)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}

// EventHistogram aggregates events with date_bin in SQL so large windows never
// load rows into the API process (P42.0). Missing buckets are filled with zero
// so the caller can render a continuous timeline.
func (p *Postgres) EventHistogram(ctx context.Context, from, to time.Time, bucket time.Duration) ([]model.HourStat, error) {
	if bucket <= 0 {
		bucket = time.Hour
	}
	tenant := tenantOf(ctx)
	rows, err := p.pool.Query(ctx, `
        SELECT date_bin(make_interval(secs => $4::double precision), occurred_at, $1) AS bucket,
               count(*) AS total
          FROM events
         WHERE tenant_id = $3 AND occurred_at >= $1 AND occurred_at <= $2
         GROUP BY bucket
         ORDER BY bucket`, from, to, tenant, bucket.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[time.Time]int64, 32)
	for rows.Next() {
		var slot time.Time
		var total int64
		if scanErr := rows.Scan(&slot, &total); scanErr != nil {
			return nil, scanErr
		}
		counts[slot.UTC()] = total
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	total := int(to.Sub(from)/bucket) + 1
	if total < 1 {
		total = 1
	}
	if total > 400 {
		total = 400
	}
	out := make([]model.HourStat, 0, total)
	for i := 0; i < total; i++ {
		slot := from.Add(time.Duration(i) * bucket).UTC()
		out = append(out, model.HourStat{Hour: slot, Count: counts[slot]})
	}
	return out, nil
}

// EventSeverityCounts aggregates the window's severity breakdown in one query so
// callers that only need totals never pay for the by-camera/by-type joins (P43.0).
func (p *Postgres) EventSeverityCounts(ctx context.Context, from, to time.Time) (map[string]int64, int64, error) {
	rows, err := p.pool.Query(ctx, `
        SELECT severity, count(*) FROM events
         WHERE tenant_id = $3 AND occurred_at >= $1 AND occurred_at <= $2
         GROUP BY severity`, from, to, tenantOf(ctx))
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	counts := make(map[string]int64, 3)
	var total int64
	for rows.Next() {
		var severity string
		var count int64
		if scanErr := rows.Scan(&severity, &count); scanErr != nil {
			return nil, 0, scanErr
		}
		counts[severity] = count
		total += count
	}
	return counts, total, rows.Err()
}

// execStatements runs a multi-statement migration one statement at a time so each
// statement sees the objects created by the previous ones (P49.0).
func (p *Postgres) execStatements(ctx context.Context, body string) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range splitSQLStatements(body) {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%w\n--- statement ---\n%s", err, truncateStatement(statement))
		}
	}
	return tx.Commit(ctx)
}

// splitSQLStatements splits on semicolons that are outside quotes, dollar-quoted
// blocks and line comments. Migration files are simple enough that this covers
// every construct they use.
func splitSQLStatements(body string) []string {
	var (
		out      []string
		current  strings.Builder
		inSingle bool
		inDouble bool
		lineCom  bool
		dollar   string
	)
	runes := []rune(body)
	for i := 0; i < len(runes); i++ {
		ch := runes[i]
		switch {
		case lineCom:
			current.WriteRune(ch)
			if ch == '\n' {
				lineCom = false
			}
			continue
		case inSingle:
			current.WriteRune(ch)
			if ch == '\'' {
				// '' is an escaped quote inside a literal.
				if i+1 < len(runes) && runes[i+1] == '\'' {
					current.WriteRune(runes[i+1])
					i++
					continue
				}
				inSingle = false
			}
			continue
		case inDouble:
			current.WriteRune(ch)
			if ch == '"' {
				inDouble = false
			}
			continue
		case dollar != "":
			// Inside a dollar-quoted body: look for the closing tag.
			if ch == '$' {
				tag := matchDollarTag(runes, i)
				if tag != "" && tag == dollar {
					current.WriteString(tag)
					i += len(tag) - 1
					dollar = ""
					continue
				}
			}
			current.WriteRune(ch)
			continue
		}
		switch ch {
		case '-':
			if i+1 < len(runes) && runes[i+1] == '-' {
				lineCom = true
				current.WriteString("--")
				i++
				continue
			}
			current.WriteRune(ch)
		case '\'':
			inSingle = true
			current.WriteRune(ch)
		case '"':
			inDouble = true
			current.WriteRune(ch)
		case '$':
			if tag := matchDollarTag(runes, i); tag != "" {
				dollar = tag
				current.WriteString(tag)
				i += len(tag) - 1
				continue
			}
			current.WriteRune(ch)
		case ';':
			out = append(out, current.String())
			current.Reset()
		default:
			current.WriteRune(ch)
		}
	}
	if strings.TrimSpace(current.String()) != "" {
		out = append(out, current.String())
	}
	return out
}

// matchDollarTag returns the dollar-quote tag starting at index i (e.g. "$$" or
// "$fn$"), or "" when the dollar sign is not a quote delimiter.
func matchDollarTag(runes []rune, i int) string {
	if runes[i] != '$' {
		return ""
	}
	for j := i + 1; j < len(runes); j++ {
		ch := runes[j]
		if ch == '$' {
			return string(runes[i : j+1])
		}
		if !(ch == '_' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9') {
			return ""
		}
	}
	return ""
}

// truncateStatement shortens a failing statement for the error message.
func truncateStatement(statement string) string {
	trimmed := strings.TrimSpace(statement)
	if len(trimmed) > 400 {
		return trimmed[:400] + "..."
	}
	return trimmed
}

// ExportEvents streams the tenant's events in [from, to) as JSON lines. It reads
// in batches so a long window never materialises the whole result set (P51.0).
func (p *Postgres) ExportEvents(ctx context.Context, tenantID string, from, to time.Time, write func([]byte) error) (int64, error) {
	rows, err := p.pool.Query(ctx, `
        SELECT id, camera_id, camera_code, camera_name, type, severity, confidence,
               x, y, z, occurred_at, status, payload, closed_at, escalated_at,
               re_escalated_at, attributes, tenant_id
          FROM events
         WHERE tenant_id = $3 AND occurred_at >= $1 AND occurred_at < $2
         ORDER BY occurred_at`, from, to, tenantID)
	if err != nil {
		return 0, err
	}
	defer rows.Close()

	var count int64
	for rows.Next() {
		var event model.Event
		var payload, attributes []byte
		if scanErr := rows.Scan(&event.ID, &event.CameraID, &event.CameraCode, &event.CameraName,
			&event.Type, &event.Severity, &event.Confidence, &event.X, &event.Y, &event.Z,
			&event.OccurredAt, &event.Status, &payload, &event.ClosedAt, &event.EscalatedAt,
			&event.ReEscalatedAt, &attributes, &event.TenantID); scanErr != nil {
			return count, scanErr
		}
		if len(payload) > 0 {
			_ = json.Unmarshal(payload, &event.Payload)
		}
		if len(attributes) > 0 {
			_ = json.Unmarshal(attributes, &event.Attributes)
		}
		encoded, encodeErr := json.Marshal(event)
		if encodeErr != nil {
			return count, encodeErr
		}
		encoded = append(encoded, '\n')
		if writeErr := write(encoded); writeErr != nil {
			return count, writeErr
		}
		count++
	}
	return count, rows.Err()
}

// PurgeEventsBefore deletes the tenant's events older than the cutoff. With a
// partitioned table this only touches the affected monthly partitions (P51.0).
func (p *Postgres) PurgeEventsBefore(ctx context.Context, tenantID string, before time.Time) (int64, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM events WHERE tenant_id = $1 AND occurred_at < $2`, tenantID, before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ImportEvents restores archived events. ON CONFLICT (id, occurred_at) DO NOTHING
// makes the operation idempotent: re-importing the same archive is a no-op
// (P52.0). The composite key matches the partitioned primary key from P49.
func (p *Postgres) ImportEvents(ctx context.Context, tenantID string, events []model.Event) (int64, int64, error) {
	if len(events) == 0 {
		return 0, 0, nil
	}
	batch := &pgx.Batch{}
	for i := range events {
		payload, err := json.Marshal(events[i].Payload)
		if err != nil {
			return 0, 0, err
		}
		attrJSON, err := marshalEventAttributes(events[i].Attributes)
		if err != nil {
			return 0, 0, err
		}
		batch.Queue(`INSERT INTO events
            (id, camera_id, camera_code, camera_name, type, severity, confidence, x, y, z,
             occurred_at, status, payload, attributes, closed_at, escalated_at, re_escalated_at, tenant_id)
            VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)
            ON CONFLICT (id, occurred_at) DO NOTHING`,
			events[i].ID, events[i].CameraID, events[i].CameraCode, events[i].CameraName,
			events[i].Type, events[i].Severity, events[i].Confidence,
			events[i].X, events[i].Y, events[i].Z, events[i].OccurredAt, events[i].Status,
			payload, attrJSON, events[i].ClosedAt, events[i].EscalatedAt, events[i].ReEscalatedAt, tenantID)
	}
	results := p.pool.SendBatch(ctx, batch)
	defer results.Close()
	var imported int64
	for range events {
		tag, err := results.Exec()
		if err != nil {
			return imported, 0, err
		}
		if tag.RowsAffected() > 0 {
			imported++
		}
	}
	return imported, int64(len(events)) - imported, nil
}

// ---- P54.0: video wall presets ----------------------------------------------

const videoWallSelect = `SELECT id, name, layout, dwell_seconds, camera_ids, auto_rotate, created_at, updated_at, tenant_id FROM video_wall_presets`

func scanVideoWallPreset(row rowScanner) (model.VideoWallPreset, error) {
	var preset model.VideoWallPreset
	var cameraIDs []byte
	if err := row.Scan(&preset.ID, &preset.Name, &preset.Layout, &preset.DwellSeconds, &cameraIDs,
		&preset.AutoRotate, &preset.CreatedAt, &preset.UpdatedAt, &preset.TenantID); err != nil {
		return model.VideoWallPreset{}, err
	}
	preset.CameraIDs = []string{}
	if len(cameraIDs) > 0 {
		_ = json.Unmarshal(cameraIDs, &preset.CameraIDs)
	}
	if preset.CameraIDs == nil {
		preset.CameraIDs = []string{}
	}
	return preset, nil
}

// ListVideoWallPresets returns the tenant's saved wall layouts.
func (p *Postgres) ListVideoWallPresets(ctx context.Context) ([]model.VideoWallPreset, error) {
	rows, err := p.pool.Query(ctx, videoWallSelect+` WHERE tenant_id=$1 ORDER BY created_at, id`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.VideoWallPreset, 0, 8)
	for rows.Next() {
		preset, scanErr := scanVideoWallPreset(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, preset)
	}
	return out, rows.Err()
}

// GetVideoWallPreset returns one tenant-scoped preset.
func (p *Postgres) GetVideoWallPreset(ctx context.Context, id string) (model.VideoWallPreset, bool, error) {
	preset, err := scanVideoWallPreset(p.pool.QueryRow(ctx, videoWallSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.VideoWallPreset{}, false, nil
		}
		return model.VideoWallPreset{}, false, err
	}
	return preset, true, nil
}

// CreateVideoWallPreset inserts a new preset.
func (p *Postgres) CreateVideoWallPreset(ctx context.Context, preset model.VideoWallPreset) error {
	cameraIDs, err := json.Marshal(preset.CameraIDs)
	if err != nil {
		return err
	}
	if len(preset.CameraIDs) == 0 {
		cameraIDs = []byte("[]")
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO video_wall_presets (id, tenant_id, name, layout, dwell_seconds, camera_ids, auto_rotate, created_at, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		preset.ID, tenantOf(ctx), preset.Name, preset.Layout, preset.DwellSeconds, cameraIDs, preset.AutoRotate,
		preset.CreatedAt, preset.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return model.ErrConflict
		}
	}
	return err
}

// UpdateVideoWallPreset replaces an existing tenant preset.
func (p *Postgres) UpdateVideoWallPreset(ctx context.Context, preset model.VideoWallPreset) (bool, error) {
	cameraIDs, err := json.Marshal(preset.CameraIDs)
	if err != nil {
		return false, err
	}
	if len(preset.CameraIDs) == 0 {
		cameraIDs = []byte("[]")
	}
	tag, err := p.pool.Exec(ctx, `
        UPDATE video_wall_presets SET name=$2, layout=$3, dwell_seconds=$4, camera_ids=$5,
            auto_rotate=$6, updated_at=$7
        WHERE id=$1 AND tenant_id=$8`,
		preset.ID, preset.Name, preset.Layout, preset.DwellSeconds, cameraIDs, preset.AutoRotate,
		preset.UpdatedAt, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteVideoWallPreset removes one tenant preset.
func (p *Postgres) DeleteVideoWallPreset(ctx context.Context, id string) (bool, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM video_wall_presets WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ---- P55.0: recording segments ---------------------------------------------

const recordingSegmentSelect = `SELECT id, camera_id, camera_code, file_name, started_at, ended_at, duration_seconds, size_bytes, created_at, tenant_id FROM recording_segments`

func scanRecordingSegment(row rowScanner) (model.RecordingSegment, error) {
	var seg model.RecordingSegment
	err := row.Scan(&seg.ID, &seg.CameraID, &seg.CameraCode, &seg.FileName, &seg.StartedAt, &seg.EndedAt,
		&seg.DurationSeconds, &seg.SizeBytes, &seg.CreatedAt, &seg.TenantID)
	if err != nil {
		return model.RecordingSegment{}, err
	}
	return seg, nil
}

// ListRecordingSegments returns segments overlapping [From, To), oldest first.
func (p *Postgres) ListRecordingSegments(ctx context.Context, filter RecordingFilter) ([]model.RecordingSegment, error) {
	query := recordingSegmentSelect + ` WHERE tenant_id=$1`
	args := []any{tenantOf(ctx)}
	if filter.CameraID != "" {
		args = append(args, filter.CameraID)
		query += fmt.Sprintf(` AND camera_id=$%d`, len(args))
	}
	if !filter.From.IsZero() {
		args = append(args, filter.From)
		query += fmt.Sprintf(` AND ended_at >= $%d`, len(args))
	}
	if !filter.To.IsZero() {
		args = append(args, filter.To)
		query += fmt.Sprintf(` AND started_at < $%d`, len(args))
	}
	query += ` ORDER BY started_at, id`
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.RecordingSegment, 0, 32)
	for rows.Next() {
		seg, scanErr := scanRecordingSegment(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, seg)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if filter.Limit > 0 && len(out) > filter.Limit {
		out = out[len(out)-filter.Limit:]
	}
	return out, nil
}

// AddRecordingSegment inserts a segment; a duplicate (tenant, file_name) is ignored.
func (p *Postgres) AddRecordingSegment(ctx context.Context, segment model.RecordingSegment) (bool, error) {
	tag, err := p.pool.Exec(ctx, `
        INSERT INTO recording_segments (id, tenant_id, camera_id, camera_code, file_name, started_at, ended_at, duration_seconds, size_bytes, created_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)
        ON CONFLICT (tenant_id, file_name) DO NOTHING`,
		segment.ID, tenantOf(ctx), segment.CameraID, segment.CameraCode, segment.FileName,
		segment.StartedAt, segment.EndedAt, segment.DurationSeconds, segment.SizeBytes, segment.CreatedAt)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteRecordingSegment removes one tenant segment.
func (p *Postgres) DeleteRecordingSegment(ctx context.Context, id string) (bool, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM recording_segments WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteRecordingSegmentsBefore removes every tenant segment that ended before
// the cutoff and returns the removed rows so the caller can delete their files.
func (p *Postgres) DeleteRecordingSegmentsBefore(ctx context.Context, before time.Time) ([]model.RecordingSegment, error) {
	rows, err := p.pool.Query(ctx, recordingSegmentSelect+` WHERE tenant_id=$1 AND ended_at < $2 ORDER BY started_at`, tenantOf(ctx), before)
	if err != nil {
		return nil, err
	}
	removed := make([]model.RecordingSegment, 0, 8)
	for rows.Next() {
		seg, scanErr := scanRecordingSegment(rows)
		if scanErr != nil {
			rows.Close()
			return nil, scanErr
		}
		removed = append(removed, seg)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(removed) > 0 {
		if _, err := p.pool.Exec(ctx, `DELETE FROM recording_segments WHERE tenant_id=$1 AND ended_at < $2`, tenantOf(ctx), before); err != nil {
			return nil, err
		}
	}
	return removed, nil
}

// ---- P56.0: ONVIF / GB28181 metadata ---------------------------------------

// SaveOnvifDevice upserts the last probed ONVIF identity for a camera.
func (p *Postgres) SaveOnvifDevice(ctx context.Context, device model.OnvifDevice) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO camera_onvif_devices (tenant_id, camera_id, endpoint, manufacturer, model, firmware_version,
            serial_number, hardware_id, profile_token, profile_name, stream_uri, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)
        ON CONFLICT (tenant_id, camera_id) DO UPDATE SET
            endpoint=EXCLUDED.endpoint, manufacturer=EXCLUDED.manufacturer, model=EXCLUDED.model,
            firmware_version=EXCLUDED.firmware_version, serial_number=EXCLUDED.serial_number,
            hardware_id=EXCLUDED.hardware_id, profile_token=EXCLUDED.profile_token,
            profile_name=EXCLUDED.profile_name, stream_uri=EXCLUDED.stream_uri, updated_at=EXCLUDED.updated_at`,
		tenantOf(ctx), device.CameraID, device.Endpoint, device.Manufacturer, device.Model,
		device.FirmwareVersion, device.SerialNumber, device.HardwareID, device.ProfileToken,
		device.ProfileName, device.StreamURI, device.UpdatedAt)
	return err
}

// GetOnvifDevice returns the stored ONVIF identity for a camera.
func (p *Postgres) GetOnvifDevice(ctx context.Context, cameraID string) (model.OnvifDevice, bool, error) {
	var device model.OnvifDevice
	err := p.pool.QueryRow(ctx, `
        SELECT tenant_id, camera_id, endpoint, manufacturer, model, firmware_version, serial_number,
               hardware_id, profile_token, profile_name, stream_uri, updated_at
          FROM camera_onvif_devices WHERE tenant_id=$1 AND camera_id=$2`, tenantOf(ctx), cameraID).
		Scan(&device.TenantID, &device.CameraID, &device.Endpoint, &device.Manufacturer, &device.Model,
			&device.FirmwareVersion, &device.SerialNumber, &device.HardwareID, &device.ProfileToken,
			&device.ProfileName, &device.StreamURI, &device.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.OnvifDevice{}, false, nil
		}
		return model.OnvifDevice{}, false, err
	}
	return device, true, nil
}

// DeleteOnvifDevice removes stored ONVIF metadata for a camera.
func (p *Postgres) DeleteOnvifDevice(ctx context.Context, cameraID string) (bool, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM camera_onvif_devices WHERE tenant_id=$1 AND camera_id=$2`, tenantOf(ctx), cameraID)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ListGB28181Devices returns the tenant's GB28181 stream bindings, newest first.
func (p *Postgres) ListGB28181Devices(ctx context.Context) ([]model.GB28181Device, error) {
	rows, err := p.pool.Query(ctx, `
        SELECT id, camera_id, camera_code, device_id, channel_id, app, stream, source_uri, created_at, updated_at, tenant_id
          FROM gb28181_devices WHERE tenant_id=$1 ORDER BY updated_at DESC, id`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.GB28181Device, 0, 8)
	for rows.Next() {
		var device model.GB28181Device
		if scanErr := rows.Scan(&device.ID, &device.CameraID, &device.CameraCode, &device.DeviceID,
			&device.ChannelID, &device.App, &device.Stream, &device.SourceURI, &device.CreatedAt,
			&device.UpdatedAt, &device.TenantID); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, device)
	}
	return out, rows.Err()
}

// SaveGB28181Device upserts by (tenant, camera, app, stream).
func (p *Postgres) SaveGB28181Device(ctx context.Context, device model.GB28181Device) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO gb28181_devices (id, tenant_id, camera_id, camera_code, device_id, channel_id, app, stream, source_uri, created_at, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
        ON CONFLICT (tenant_id, camera_id, app, stream) DO UPDATE SET
            camera_code=EXCLUDED.camera_code, device_id=EXCLUDED.device_id, channel_id=EXCLUDED.channel_id,
            source_uri=EXCLUDED.source_uri, updated_at=EXCLUDED.updated_at`,
		device.ID, tenantOf(ctx), device.CameraID, device.CameraCode, device.DeviceID, device.ChannelID,
		device.App, device.Stream, device.SourceURI, device.CreatedAt, device.UpdatedAt)
	return err
}

// DeleteGB28181Device removes one binding.
func (p *Postgres) DeleteGB28181Device(ctx context.Context, id string) (bool, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM gb28181_devices WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ---- P59.0: alarm linkage playbooks ----------------------------------------

const playbookSelect = `SELECT id, name, description, enabled, trigger, nodes, edges, created_at, updated_at, tenant_id FROM playbooks`

func scanPlaybook(row rowScanner) (model.Playbook, error) {
	var pb model.Playbook
	var triggerJSON, nodesJSON, edgesJSON []byte
	if err := row.Scan(&pb.ID, &pb.Name, &pb.Description, &pb.Enabled, &triggerJSON, &nodesJSON, &edgesJSON,
		&pb.CreatedAt, &pb.UpdatedAt, &pb.TenantID); err != nil {
		return model.Playbook{}, err
	}
	_ = json.Unmarshal(triggerJSON, &pb.Trigger)
	_ = json.Unmarshal(nodesJSON, &pb.Nodes)
	_ = json.Unmarshal(edgesJSON, &pb.Edges)
	if pb.Nodes == nil {
		pb.Nodes = []model.PlaybookNode{}
	}
	if pb.Edges == nil {
		pb.Edges = []model.PlaybookEdge{}
	}
	return pb, nil
}

// ListPlaybooks returns the tenant's playbooks ordered by creation time.
func (p *Postgres) ListPlaybooks(ctx context.Context) ([]model.Playbook, error) {
	rows, err := p.pool.Query(ctx, playbookSelect+` WHERE tenant_id=$1 ORDER BY created_at, id`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.Playbook, 0, 8)
	for rows.Next() {
		pb, scanErr := scanPlaybook(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, pb)
	}
	return out, rows.Err()
}

// GetPlaybook returns one tenant-scoped playbook.
func (p *Postgres) GetPlaybook(ctx context.Context, id string) (model.Playbook, bool, error) {
	pb, err := scanPlaybook(p.pool.QueryRow(ctx, playbookSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.Playbook{}, false, nil
		}
		return model.Playbook{}, false, err
	}
	return pb, true, nil
}

// CreatePlaybook stores a new playbook.
func (p *Postgres) CreatePlaybook(ctx context.Context, playbook model.Playbook) error {
	triggerJSON, err := json.Marshal(playbook.Trigger)
	if err != nil {
		return err
	}
	nodesJSON, err := json.Marshal(playbook.Nodes)
	if err != nil {
		return err
	}
	edgesJSON, err := json.Marshal(playbook.Edges)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO playbooks (id, tenant_id, name, description, enabled, trigger, nodes, edges, created_at, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
		playbook.ID, tenantOf(ctx), playbook.Name, playbook.Description, playbook.Enabled,
		triggerJSON, nodesJSON, edgesJSON, playbook.CreatedAt, playbook.UpdatedAt)
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23505" {
			return model.ErrConflict
		}
	}
	return err
}

// UpdatePlaybook replaces an existing tenant playbook.
func (p *Postgres) UpdatePlaybook(ctx context.Context, playbook model.Playbook) (bool, error) {
	triggerJSON, err := json.Marshal(playbook.Trigger)
	if err != nil {
		return false, err
	}
	nodesJSON, err := json.Marshal(playbook.Nodes)
	if err != nil {
		return false, err
	}
	edgesJSON, err := json.Marshal(playbook.Edges)
	if err != nil {
		return false, err
	}
	tag, err := p.pool.Exec(ctx, `
        UPDATE playbooks SET name=$2, description=$3, enabled=$4, trigger=$5, nodes=$6, edges=$7, updated_at=$8
        WHERE id=$1 AND tenant_id=$9`,
		playbook.ID, playbook.Name, playbook.Description, playbook.Enabled, triggerJSON, nodesJSON, edgesJSON,
		playbook.UpdatedAt, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeletePlaybook removes one tenant playbook (runs are kept as history).
func (p *Postgres) DeletePlaybook(ctx context.Context, id string) (bool, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM playbooks WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

const playbookRunSelect = `SELECT id, playbook_id, playbook_name, event_id, event_type, severity, camera_id, camera_code, status, nodes, started_at, finished_at, created_at, tenant_id FROM playbook_runs`

func scanPlaybookRun(row rowScanner) (model.PlaybookRun, error) {
	var run model.PlaybookRun
	var nodesJSON []byte
	if err := row.Scan(&run.ID, &run.PlaybookID, &run.PlaybookName, &run.EventID, &run.EventType, &run.Severity,
		&run.CameraID, &run.CameraCode, &run.Status, &nodesJSON, &run.StartedAt, &run.FinishedAt,
		&run.CreatedAt, &run.TenantID); err != nil {
		return model.PlaybookRun{}, err
	}
	_ = json.Unmarshal(nodesJSON, &run.Nodes)
	if run.Nodes == nil {
		run.Nodes = []model.PlaybookNodeRun{}
	}
	return run, nil
}

// CreatePlaybookRun appends one run record.
func (p *Postgres) CreatePlaybookRun(ctx context.Context, run model.PlaybookRun) error {
	nodesJSON, err := json.Marshal(run.Nodes)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO playbook_runs (id, tenant_id, playbook_id, playbook_name, event_id, event_type, severity, camera_id, camera_code, status, nodes, started_at, finished_at, created_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
		run.ID, tenantOf(ctx), run.PlaybookID, run.PlaybookName, run.EventID, run.EventType, run.Severity,
		run.CameraID, run.CameraCode, run.Status, nodesJSON, run.StartedAt, run.FinishedAt, run.CreatedAt)
	return err
}

// GetPlaybookRun returns one run by id.
func (p *Postgres) GetPlaybookRun(ctx context.Context, id string) (model.PlaybookRun, bool, error) {
	run, err := scanPlaybookRun(p.pool.QueryRow(ctx, playbookRunSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.PlaybookRun{}, false, nil
		}
		return model.PlaybookRun{}, false, err
	}
	return run, true, nil
}

// ListPlaybookRuns returns runs newest first, optionally filtered.
func (p *Postgres) ListPlaybookRuns(ctx context.Context, filter PlaybookRunFilter) ([]model.PlaybookRun, error) {
	query := playbookRunSelect + ` WHERE tenant_id=$1`
	args := []any{tenantOf(ctx)}
	if filter.EventID != "" {
		args = append(args, filter.EventID)
		query += fmt.Sprintf(` AND event_id=$%d`, len(args))
	}
	if filter.PlaybookID != "" {
		args = append(args, filter.PlaybookID)
		query += fmt.Sprintf(` AND playbook_id=$%d`, len(args))
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args))
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.PlaybookRun, 0, 16)
	for rows.Next() {
		run, scanErr := scanPlaybookRun(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// ---- P60.0: structured search + snapshots ----------------------------------

func marshalEventAttributes(attributes map[string]any) ([]byte, error) {
	if attributes == nil {
		attributes = map[string]any{}
	}
	return json.Marshal(attributes)
}

func likePattern(query string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(query) + "%"
}

// SearchEvents returns matching events (sorted, paginated) and the total count.
func (p *Postgres) SearchEvents(ctx context.Context, filter EventSearchFilter) ([]model.Event, int, error) {
	conditions := []string{"tenant_id = $1"}
	args := []any{tenantOf(ctx)}
	if filter.Type != "" {
		args = append(args, filter.Type)
		conditions = append(conditions, fmt.Sprintf("type = $%d", len(args)))
	}
	if filter.Severity != "" {
		args = append(args, filter.Severity)
		conditions = append(conditions, fmt.Sprintf("severity = $%d", len(args)))
	}
	if filter.Status != "" {
		args = append(args, filter.Status)
		conditions = append(conditions, fmt.Sprintf("status = $%d", len(args)))
	}
	if filter.CameraID != "" {
		args = append(args, filter.CameraID)
		conditions = append(conditions, fmt.Sprintf("camera_id = $%d", len(args)))
	}
	if len(filter.CameraIDs) > 0 {
		args = append(args, filter.CameraIDs)
		conditions = append(conditions, fmt.Sprintf("camera_id = ANY($%d)", len(args)))
	}
	if filter.From != nil {
		args = append(args, *filter.From)
		conditions = append(conditions, fmt.Sprintf("occurred_at >= $%d", len(args)))
	}
	if filter.To != nil {
		args = append(args, *filter.To)
		conditions = append(conditions, fmt.Sprintf("occurred_at <= $%d", len(args)))
	}
	if filter.MinConfidence != nil {
		args = append(args, *filter.MinConfidence)
		conditions = append(conditions, fmt.Sprintf("confidence >= $%d", len(args)))
	}
	if filter.MaxConfidence != nil {
		args = append(args, *filter.MaxConfidence)
		conditions = append(conditions, fmt.Sprintf("confidence <= $%d", len(args)))
	}
	for key, value := range filter.Attrs {
		args = append(args, key)
		keyPos := len(args)
		args = append(args, value)
		conditions = append(conditions, fmt.Sprintf("lower(COALESCE(attributes->>$%d,'')) = lower($%d)", keyPos, len(args)))
	}
	if query := strings.TrimSpace(filter.Query); query != "" {
		args = append(args, likePattern(query))
		pos := len(args)
		conditions = append(conditions, fmt.Sprintf(
			"(id ILIKE $%d ESCAPE '\\' OR camera_code ILIKE $%d ESCAPE '\\' OR camera_name ILIKE $%d ESCAPE '\\' OR type ILIKE $%d ESCAPE '\\' OR COALESCE(payload::text,'') ILIKE $%d ESCAPE '\\' OR COALESCE(attributes::text,'') ILIKE $%d ESCAPE '\\')",
			pos, pos, pos, pos, pos, pos))
	}
	where := " WHERE " + strings.Join(conditions, " AND ")
	var total int
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM events`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	orderBy := " ORDER BY occurred_at DESC, id DESC"
	switch filter.Sort {
	case "occurred_asc":
		orderBy = " ORDER BY occurred_at ASC, id ASC"
	case "confidence_desc":
		orderBy = " ORDER BY confidence DESC, occurred_at DESC, id DESC"
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 5000
	}
	if limit > 5000 {
		limit = 5000
	}
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	args = append(args, limit, offset)
	query := eventSelect + where + orderBy + fmt.Sprintf(" LIMIT $%d OFFSET $%d", len(args)-1, len(args))
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := make([]model.Event, 0, 32)
	for rows.Next() {
		event, scanErr := scanEvent(rows)
		if scanErr != nil {
			return nil, 0, scanErr
		}
		out = append(out, event)
	}
	return out, total, rows.Err()
}

// UpsertEventSnapshot stores or replaces an event's snapshot + descriptors.
func (p *Postgres) UpsertEventSnapshot(ctx context.Context, snapshot model.EventSnapshot) error {
	histogram, err := json.Marshal(snapshot.Histogram)
	if err != nil {
		return err
	}
	if len(snapshot.Histogram) == 0 {
		histogram = []byte("[]")
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO event_snapshots (event_id, tenant_id, camera_id, content_type, width, height, size_bytes, dhash, histogram, image, created_at, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,now(),now())
        ON CONFLICT (event_id) DO UPDATE SET
            camera_id=EXCLUDED.camera_id, content_type=EXCLUDED.content_type, width=EXCLUDED.width,
            height=EXCLUDED.height, size_bytes=EXCLUDED.size_bytes, dhash=EXCLUDED.dhash,
            histogram=EXCLUDED.histogram, image=EXCLUDED.image, updated_at=now()`,
		snapshot.EventID, tenantOf(ctx), snapshot.CameraID, snapshot.ContentType, snapshot.Width, snapshot.Height,
		snapshot.SizeBytes, snapshot.DHash, histogram, snapshot.Image)
	return err
}

const eventSnapshotSelect = `SELECT event_id, tenant_id, camera_id, content_type, width, height, size_bytes, dhash, histogram, created_at, updated_at FROM event_snapshots`

func scanEventSnapshot(row rowScanner) (model.EventSnapshot, error) {
	var snap model.EventSnapshot
	var histogram []byte
	if err := row.Scan(&snap.EventID, &snap.TenantID, &snap.CameraID, &snap.ContentType, &snap.Width, &snap.Height,
		&snap.SizeBytes, &snap.DHash, &histogram, &snap.CreatedAt, &snap.UpdatedAt); err != nil {
		return model.EventSnapshot{}, err
	}
	if len(histogram) > 0 {
		_ = json.Unmarshal(histogram, &snap.Histogram)
	}
	return snap, nil
}

// GetEventSnapshot returns one snapshot including its image bytes.
func (p *Postgres) GetEventSnapshot(ctx context.Context, eventID string) (model.EventSnapshot, bool, error) {
	var snap model.EventSnapshot
	var histogram []byte
	err := p.pool.QueryRow(ctx, `SELECT event_id, tenant_id, camera_id, content_type, width, height, size_bytes, dhash, histogram, created_at, updated_at, image
        FROM event_snapshots WHERE event_id=$1 AND tenant_id=$2`, eventID, tenantOf(ctx)).
		Scan(&snap.EventID, &snap.TenantID, &snap.CameraID, &snap.ContentType, &snap.Width, &snap.Height,
			&snap.SizeBytes, &snap.DHash, &histogram, &snap.CreatedAt, &snap.UpdatedAt, &snap.Image)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.EventSnapshot{}, false, nil
		}
		return model.EventSnapshot{}, false, err
	}
	if len(histogram) > 0 {
		_ = json.Unmarshal(histogram, &snap.Histogram)
	}
	return snap, true, nil
}

// ListEventSnapshots returns descriptor metadata (no image bytes), newest first.
func (p *Postgres) ListEventSnapshots(ctx context.Context) ([]model.EventSnapshot, error) {
	rows, err := p.pool.Query(ctx, eventSnapshotSelect+` WHERE tenant_id=$1 ORDER BY created_at DESC, event_id DESC LIMIT 2000`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.EventSnapshot, 0, 16)
	for rows.Next() {
		snap, scanErr := scanEventSnapshot(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, snap)
	}
	return out, rows.Err()
}

// ---- P61.0: device operations ----------------------------------------------

const maintenanceSelect = `SELECT camera_id, tenant_id, camera_type, vendor, model, serial, install_date,
       warranty_until, last_maintenance_at, maintenance_interval_days, contact, note, updated_at FROM camera_maintenance`

func scanMaintenance(row rowScanner) (model.CameraMaintenance, error) {
	var item model.CameraMaintenance
	err := row.Scan(&item.CameraID, &item.TenantID, &item.CameraType, &item.Vendor, &item.Model, &item.Serial,
		&item.InstallDate, &item.WarrantyUntil, &item.LastMaintenanceAt, &item.MaintenanceIntervalDays,
		&item.Contact, &item.Note, &item.UpdatedAt)
	return item, err
}

// GetCameraMaintenance returns one camera's maintenance profile.
func (p *Postgres) GetCameraMaintenance(ctx context.Context, cameraID string) (model.CameraMaintenance, bool, error) {
	item, err := scanMaintenance(p.pool.QueryRow(ctx, maintenanceSelect+` WHERE camera_id=$1 AND tenant_id=$2`, cameraID, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.CameraMaintenance{}, false, nil
		}
		return model.CameraMaintenance{}, false, err
	}
	return item, true, nil
}

// ListCameraMaintenance returns all maintenance profiles of the tenant.
func (p *Postgres) ListCameraMaintenance(ctx context.Context) ([]model.CameraMaintenance, error) {
	rows, err := p.pool.Query(ctx, maintenanceSelect+` WHERE tenant_id=$1 ORDER BY camera_id`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.CameraMaintenance, 0, 8)
	for rows.Next() {
		item, scanErr := scanMaintenance(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// UpsertCameraMaintenance stores or replaces a camera maintenance profile.
func (p *Postgres) UpsertCameraMaintenance(ctx context.Context, maintenance model.CameraMaintenance) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO camera_maintenance (camera_id, tenant_id, camera_type, vendor, model, serial, install_date,
            warranty_until, last_maintenance_at, maintenance_interval_days, contact, note, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,now())
        ON CONFLICT (camera_id) DO UPDATE SET
            tenant_id=EXCLUDED.tenant_id, camera_type=EXCLUDED.camera_type, vendor=EXCLUDED.vendor,
            model=EXCLUDED.model, serial=EXCLUDED.serial, install_date=EXCLUDED.install_date,
            warranty_until=EXCLUDED.warranty_until, last_maintenance_at=EXCLUDED.last_maintenance_at,
            maintenance_interval_days=EXCLUDED.maintenance_interval_days, contact=EXCLUDED.contact,
            note=EXCLUDED.note, updated_at=now()`,
		maintenance.CameraID, tenantOf(ctx), maintenance.CameraType, maintenance.Vendor, maintenance.Model,
		maintenance.Serial, maintenance.InstallDate, maintenance.WarrantyUntil, maintenance.LastMaintenanceAt,
		maintenance.MaintenanceIntervalDays, maintenance.Contact, maintenance.Note)
	return err
}

const qualityCheckSelect = `SELECT id, tenant_id, camera_id, camera_code, status, score, source, issues, metrics, sample_content_type, created_at`

func scanQualityCheck(row rowScanner, withSample bool) (model.QualityCheck, error) {
	var check model.QualityCheck
	var issuesJSON, metricsJSON []byte
	var hasSample bool
	dest := []any{&check.ID, &check.TenantID, &check.CameraID, &check.CameraCode, &check.Status, &check.Score,
		&check.Source, &issuesJSON, &metricsJSON, &check.SampleContentType, &check.CreatedAt}
	if withSample {
		dest = append(dest, &hasSample, &check.Sample)
	} else {
		dest = append(dest, &hasSample)
	}
	if err := row.Scan(dest...); err != nil {
		return model.QualityCheck{}, err
	}
	if len(issuesJSON) > 0 {
		_ = json.Unmarshal(issuesJSON, &check.Issues)
	}
	if len(metricsJSON) > 0 {
		_ = json.Unmarshal(metricsJSON, &check.Metrics)
	}
	if check.Issues == nil {
		check.Issues = []quality.Issue{}
	}
	check.HasSample = hasSample
	return check, nil
}

// CreateQualityCheck appends one image-quality diagnostic result.
func (p *Postgres) CreateQualityCheck(ctx context.Context, check model.QualityCheck) error {
	issuesJSON, err := json.Marshal(check.Issues)
	if err != nil {
		return err
	}
	if check.Issues == nil {
		issuesJSON = []byte("[]")
	}
	metricsJSON, err := json.Marshal(check.Metrics)
	if err != nil {
		return err
	}
	var sample any
	if len(check.Sample) > 0 {
		sample = check.Sample
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO camera_quality_checks (id, tenant_id, camera_id, camera_code, status, score, source, issues, metrics, sample, sample_content_type, created_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		check.ID, tenantOf(ctx), check.CameraID, check.CameraCode, check.Status, check.Score, check.Source,
		issuesJSON, metricsJSON, sample, check.SampleContentType, check.CreatedAt)
	return err
}

// ListQualityChecks returns checks newest first (without sample bytes).
func (p *Postgres) ListQualityChecks(ctx context.Context, filter QualityCheckFilter) ([]model.QualityCheck, error) {
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	query := qualityCheckSelect + `, (sample IS NOT NULL) FROM camera_quality_checks WHERE tenant_id=$1`
	args := []any{tenantOf(ctx)}
	if filter.CameraID != "" {
		args = append(args, filter.CameraID)
		query += fmt.Sprintf(` AND camera_id=$%d`, len(args))
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args))
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.QualityCheck, 0, 16)
	for rows.Next() {
		check, scanErr := scanQualityCheck(rows, false)
		if scanErr != nil {
			return nil, scanErr
		}
		check.Sample = nil
		out = append(out, check)
	}
	return out, rows.Err()
}

// GetQualityCheck returns one check including its sample bytes.
func (p *Postgres) GetQualityCheck(ctx context.Context, id string) (model.QualityCheck, bool, error) {
	check, err := scanQualityCheck(p.pool.QueryRow(ctx, qualityCheckSelect+`, (sample IS NOT NULL), sample FROM camera_quality_checks WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)), true)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.QualityCheck{}, false, nil
		}
		return model.QualityCheck{}, false, err
	}
	return check, true, nil
}

const deviceTicketSelect = `SELECT id, tenant_id, camera_id, camera_code, category, severity, title, description, status, assignee, source_ref, created_by, created_at, updated_at, closed_at FROM device_tickets`

func scanDeviceTicket(row rowScanner) (model.DeviceTicket, error) {
	var ticket model.DeviceTicket
	err := row.Scan(&ticket.ID, &ticket.TenantID, &ticket.CameraID, &ticket.CameraCode, &ticket.Category,
		&ticket.Severity, &ticket.Title, &ticket.Description, &ticket.Status, &ticket.Assignee,
		&ticket.SourceRef, &ticket.CreatedBy, &ticket.CreatedAt, &ticket.UpdatedAt, &ticket.ClosedAt)
	return ticket, err
}

// CreateDeviceTicket appends a device fault ticket.
func (p *Postgres) CreateDeviceTicket(ctx context.Context, ticket model.DeviceTicket) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO device_tickets (id, tenant_id, camera_id, camera_code, category, severity, title, description, status, assignee, source_ref, created_by, created_at, updated_at, closed_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		ticket.ID, tenantOf(ctx), ticket.CameraID, ticket.CameraCode, ticket.Category, ticket.Severity,
		ticket.Title, ticket.Description, ticket.Status, ticket.Assignee, ticket.SourceRef, ticket.CreatedBy,
		ticket.CreatedAt, ticket.UpdatedAt, ticket.ClosedAt)
	return err
}

// GetDeviceTicket returns one ticket.
func (p *Postgres) GetDeviceTicket(ctx context.Context, id string) (model.DeviceTicket, bool, error) {
	ticket, err := scanDeviceTicket(p.pool.QueryRow(ctx, deviceTicketSelect+` WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.DeviceTicket{}, false, nil
		}
		return model.DeviceTicket{}, false, err
	}
	return ticket, true, nil
}

// ListDeviceTickets returns tickets newest first, optionally filtered.
func (p *Postgres) ListDeviceTickets(ctx context.Context, filter DeviceTicketFilter) ([]model.DeviceTicket, error) {
	query := deviceTicketSelect + ` WHERE tenant_id=$1`
	args := []any{tenantOf(ctx)}
	if filter.Status != "" {
		args = append(args, filter.Status)
		query += fmt.Sprintf(` AND status=$%d`, len(args))
	}
	if filter.CameraID != "" {
		args = append(args, filter.CameraID)
		query += fmt.Sprintf(` AND camera_id=$%d`, len(args))
	}
	if len(filter.CameraIDs) > 0 {
		args = append(args, filter.CameraIDs)
		query += fmt.Sprintf(` AND camera_id = ANY($%d)`, len(args))
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args))
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.DeviceTicket, 0, 16)
	for rows.Next() {
		ticket, scanErr := scanDeviceTicket(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, ticket)
	}
	return out, rows.Err()
}

// UpdateDeviceTicket replaces an existing ticket.
func (p *Postgres) UpdateDeviceTicket(ctx context.Context, ticket model.DeviceTicket) (bool, error) {
	tag, err := p.pool.Exec(ctx, `
        UPDATE device_tickets SET camera_code=$2, category=$3, severity=$4, title=$5, description=$6, status=$7,
            assignee=$8, source_ref=$9, updated_at=$10, closed_at=$11
        WHERE id=$1 AND tenant_id=$12`,
		ticket.ID, ticket.CameraCode, ticket.Category, ticket.Severity, ticket.Title, ticket.Description,
		ticket.Status, ticket.Assignee, ticket.SourceRef, ticket.UpdatedAt, ticket.ClosedAt, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// ---- P62.0: report runs ----------------------------------------------------

const reportRunColumns = `id, tenant_id, report_type, title, period_from, period_to, generated_at, triggered_by, actor,
       format, webhook_url, status, http_status, error, filename, size_bytes, summary, (xlsx IS NOT NULL)`

func scanReportRun(row rowScanner, withFile bool) (model.ReportRun, error) {
	var run model.ReportRun
	var summaryJSON []byte
	dest := []any{&run.ID, &run.TenantID, &run.ReportType, &run.Title, &run.PeriodFrom, &run.PeriodTo,
		&run.GeneratedAt, &run.TriggeredBy, &run.Actor, &run.Format, &run.WebhookURL, &run.Status,
		&run.HTTPStatus, &run.Error, &run.Filename, &run.SizeBytes, &summaryJSON, &run.HasFile}
	if withFile {
		dest = append(dest, &run.Xlsx)
	}
	if err := row.Scan(dest...); err != nil {
		return model.ReportRun{}, err
	}
	if len(summaryJSON) > 0 {
		_ = json.Unmarshal(summaryJSON, &run.Summary)
	}
	return run, nil
}

// CreateReportRun persists one generated report + delivery outcome.
func (p *Postgres) CreateReportRun(ctx context.Context, run model.ReportRun) error {
	summaryJSON, err := json.Marshal(run.Summary)
	if err != nil {
		return err
	}
	if run.Summary == nil {
		summaryJSON = []byte("{}")
	}
	var xlsxData any
	if len(run.Xlsx) > 0 {
		xlsxData = run.Xlsx
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO report_runs (id, tenant_id, report_type, title, period_from, period_to, generated_at, triggered_by, actor,
            format, webhook_url, status, http_status, error, filename, size_bytes, xlsx, summary)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18)`,
		run.ID, tenantOf(ctx), run.ReportType, run.Title, run.PeriodFrom, run.PeriodTo, run.GeneratedAt,
		run.TriggeredBy, run.Actor, run.Format, run.WebhookURL, run.Status, run.HTTPStatus, run.Error,
		run.Filename, run.SizeBytes, xlsxData, summaryJSON)
	return err
}

// ListReportRuns returns runs newest first (xlsx bytes omitted).
func (p *Postgres) ListReportRuns(ctx context.Context, limit int) ([]model.ReportRun, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	rows, err := p.pool.Query(ctx, `SELECT `+reportRunColumns+` FROM report_runs WHERE tenant_id=$1 ORDER BY generated_at DESC, id DESC LIMIT $2`, tenantOf(ctx), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.ReportRun, 0, limit)
	for rows.Next() {
		run, scanErr := scanReportRun(rows, false)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, run)
	}
	return out, rows.Err()
}

// GetReportRun returns one run including its xlsx bytes.
func (p *Postgres) GetReportRun(ctx context.Context, id string) (model.ReportRun, bool, error) {
	run, err := scanReportRun(p.pool.QueryRow(ctx, `SELECT `+reportRunColumns+`, xlsx FROM report_runs WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)), true)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ReportRun{}, false, nil
		}
		return model.ReportRun{}, false, err
	}
	return run, true, nil
}

// ---- P63.0: OAuth2 clients & tokens ----------------------------------------

const oauthClientColumns = `id, tenant_id, client_id, secret_hash, secret_prefix, name, description, scopes, enabled, created_by, created_at, updated_at, last_used_at`

func scanOAuthClient(row rowScanner) (model.OAuthClient, error) {
	var client model.OAuthClient
	var scopesJSON []byte
	if err := row.Scan(&client.ID, &client.TenantID, &client.ClientID, &client.SecretHash, &client.SecretPrefix,
		&client.Name, &client.Description, &scopesJSON, &client.Enabled, &client.CreatedBy,
		&client.CreatedAt, &client.UpdatedAt, &client.LastUsedAt); err != nil {
		return model.OAuthClient{}, err
	}
	if len(scopesJSON) > 0 {
		_ = json.Unmarshal(scopesJSON, &client.Scopes)
	}
	if client.Scopes == nil {
		client.Scopes = []string{}
	}
	return client, nil
}

// CreateOAuthClient stores a new OAuth client.
func (p *Postgres) CreateOAuthClient(ctx context.Context, client model.OAuthClient) error {
	scopesJSON, err := json.Marshal(client.Scopes)
	if err != nil {
		return err
	}
	if client.Scopes == nil {
		scopesJSON = []byte("[]")
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO oauth_clients (id, tenant_id, client_id, secret_hash, secret_prefix, name, description, scopes, enabled, created_by, created_at, updated_at, last_used_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		client.ID, tenantOf(ctx), client.ClientID, client.SecretHash, client.SecretPrefix, client.Name,
		client.Description, scopesJSON, client.Enabled, client.CreatedBy, client.CreatedAt, client.UpdatedAt, client.LastUsedAt)
	return err
}

// GetOAuthClient returns a client by internal id.
func (p *Postgres) GetOAuthClient(ctx context.Context, id string) (model.OAuthClient, bool, error) {
	client, err := scanOAuthClient(p.pool.QueryRow(ctx, `SELECT `+oauthClientColumns+` FROM oauth_clients WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.OAuthClient{}, false, nil
		}
		return model.OAuthClient{}, false, err
	}
	return client, true, nil
}

// GetOAuthClientByClientID returns a client by public client_id.
func (p *Postgres) GetOAuthClientByClientID(ctx context.Context, clientID string) (model.OAuthClient, bool, error) {
	client, err := scanOAuthClient(p.pool.QueryRow(ctx, `SELECT `+oauthClientColumns+` FROM oauth_clients WHERE client_id=$1 AND tenant_id=$2`, clientID, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.OAuthClient{}, false, nil
		}
		return model.OAuthClient{}, false, err
	}
	return client, true, nil
}

// ListOAuthClients returns the tenant's clients ordered by creation time.
func (p *Postgres) ListOAuthClients(ctx context.Context) ([]model.OAuthClient, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+oauthClientColumns+` FROM oauth_clients WHERE tenant_id=$1 ORDER BY created_at, id`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.OAuthClient, 0, 8)
	for rows.Next() {
		client, scanErr := scanOAuthClient(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, client)
	}
	return out, rows.Err()
}

// UpdateOAuthClient replaces mutable fields (not secret/client_id).
func (p *Postgres) UpdateOAuthClient(ctx context.Context, client model.OAuthClient) (bool, error) {
	scopesJSON, err := json.Marshal(client.Scopes)
	if err != nil {
		return false, err
	}
	if client.Scopes == nil {
		scopesJSON = []byte("[]")
	}
	tag, err := p.pool.Exec(ctx, `
        UPDATE oauth_clients SET name=$2, description=$3, scopes=$4, enabled=$5, updated_at=$6, last_used_at=$7
        WHERE id=$1 AND tenant_id=$8`,
		client.ID, client.Name, client.Description, scopesJSON, client.Enabled, client.UpdatedAt, client.LastUsedAt, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// UpdateOAuthClientSecret replaces only the client's secret hash/prefix.
func (p *Postgres) UpdateOAuthClientSecret(ctx context.Context, id, secretHash, secretPrefix string, updatedAt time.Time) (bool, error) {
	tag, err := p.pool.Exec(ctx, `UPDATE oauth_clients SET secret_hash=$2, secret_prefix=$3, updated_at=$4 WHERE id=$1 AND tenant_id=$5`,
		id, secretHash, secretPrefix, updatedAt, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteOAuthClient removes a client and its tokens.
func (p *Postgres) DeleteOAuthClient(ctx context.Context, id string) (bool, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM oauth_clients WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	_, _ = p.pool.Exec(ctx, `DELETE FROM oauth_access_tokens WHERE client_ref=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	return true, nil
}

// CreateOAuthAccessToken stores a newly issued access token (hashed).
func (p *Postgres) CreateOAuthAccessToken(ctx context.Context, token model.OAuthAccessToken) error {
	scopesJSON, err := json.Marshal(token.Scopes)
	if err != nil {
		return err
	}
	if token.Scopes == nil {
		scopesJSON = []byte("[]")
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO oauth_access_tokens (token_hash, tenant_id, client_id, client_ref, scopes, created_at, expires_at, revoked_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
		token.TokenHash, tenantOf(ctx), token.ClientID, token.ClientRef, scopesJSON, token.CreatedAt, token.ExpiresAt, token.RevokedAt)
	return err
}

// GetOAuthAccessTokenByHash looks a token up across all tenants.
func (p *Postgres) GetOAuthAccessTokenByHash(ctx context.Context, tokenHash string) (model.OAuthAccessToken, bool, error) {
	var token model.OAuthAccessToken
	var scopesJSON []byte
	err := p.pool.QueryRow(ctx, `SELECT token_hash, tenant_id, client_id, client_ref, scopes, created_at, expires_at, revoked_at
        FROM oauth_access_tokens WHERE token_hash=$1`, tokenHash).
		Scan(&token.TokenHash, &token.TenantID, &token.ClientID, &token.ClientRef, &scopesJSON, &token.CreatedAt, &token.ExpiresAt, &token.RevokedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.OAuthAccessToken{}, false, nil
		}
		return model.OAuthAccessToken{}, false, err
	}
	if len(scopesJSON) > 0 {
		_ = json.Unmarshal(scopesJSON, &token.Scopes)
	}
	return token, true, nil
}

// RevokeOAuthClientTokens marks all active tokens of a client as revoked.
func (p *Postgres) RevokeOAuthClientTokens(ctx context.Context, clientRef string) (int64, error) {
	tag, err := p.pool.Exec(ctx, `UPDATE oauth_access_tokens SET revoked_at=now() WHERE client_ref=$1 AND tenant_id=$2 AND revoked_at IS NULL`, clientRef, tenantOf(ctx))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// ---- P63.0: integration adapters & deliveries ------------------------------

const integrationAdapterColumns = `id, tenant_id, name, kind, description, webhook_url, secret, secret_hint, enabled, event_types, severities,
       timeout_seconds, max_attempts, backoff_seconds, signature_header, created_by, created_at, updated_at,
       last_delivery_at, last_status, last_error`

func scanIntegrationAdapter(row rowScanner) (model.IntegrationAdapter, error) {
	var adapter model.IntegrationAdapter
	var eventTypesJSON, severitiesJSON []byte
	if err := row.Scan(&adapter.ID, &adapter.TenantID, &adapter.Name, &adapter.Kind, &adapter.Description,
		&adapter.WebhookURL, &adapter.Secret, &adapter.SecretHint, &adapter.Enabled, &eventTypesJSON, &severitiesJSON,
		&adapter.TimeoutSeconds, &adapter.MaxAttempts, &adapter.BackoffSeconds, &adapter.SignatureHeader,
		&adapter.CreatedBy, &adapter.CreatedAt, &adapter.UpdatedAt, &adapter.LastDeliveryAt, &adapter.LastStatus, &adapter.LastError); err != nil {
		return model.IntegrationAdapter{}, err
	}
	if len(eventTypesJSON) > 0 {
		_ = json.Unmarshal(eventTypesJSON, &adapter.EventTypes)
	}
	if len(severitiesJSON) > 0 {
		_ = json.Unmarshal(severitiesJSON, &adapter.Severities)
	}
	if adapter.EventTypes == nil {
		adapter.EventTypes = []string{}
	}
	if adapter.Severities == nil {
		adapter.Severities = []string{}
	}
	return adapter, nil
}

// CreateIntegrationAdapter stores a new outbound adapter.
func (p *Postgres) CreateIntegrationAdapter(ctx context.Context, adapter model.IntegrationAdapter) error {
	eventTypesJSON, err := json.Marshal(adapter.EventTypes)
	if err != nil {
		return err
	}
	if adapter.EventTypes == nil {
		eventTypesJSON = []byte("[]")
	}
	severitiesJSON, err := json.Marshal(adapter.Severities)
	if err != nil {
		return err
	}
	if adapter.Severities == nil {
		severitiesJSON = []byte("[]")
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO integration_adapters (id, tenant_id, name, kind, description, webhook_url, secret, secret_hint, enabled,
            event_types, severities, timeout_seconds, max_attempts, backoff_seconds, signature_header, created_by,
            created_at, updated_at, last_delivery_at, last_status, last_error)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)`,
		adapter.ID, tenantOf(ctx), adapter.Name, adapter.Kind, adapter.Description, adapter.WebhookURL, adapter.Secret,
		adapter.SecretHint, adapter.Enabled, eventTypesJSON, severitiesJSON, adapter.TimeoutSeconds, adapter.MaxAttempts,
		adapter.BackoffSeconds, adapter.SignatureHeader, adapter.CreatedBy, adapter.CreatedAt, adapter.UpdatedAt,
		adapter.LastDeliveryAt, adapter.LastStatus, adapter.LastError)
	return err
}

// GetIntegrationAdapter returns one adapter.
func (p *Postgres) GetIntegrationAdapter(ctx context.Context, id string) (model.IntegrationAdapter, bool, error) {
	adapter, err := scanIntegrationAdapter(p.pool.QueryRow(ctx, `SELECT `+integrationAdapterColumns+` FROM integration_adapters WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.IntegrationAdapter{}, false, nil
		}
		return model.IntegrationAdapter{}, false, err
	}
	return adapter, true, nil
}

// ListIntegrationAdapters returns the tenant's adapters ordered by creation.
func (p *Postgres) ListIntegrationAdapters(ctx context.Context) ([]model.IntegrationAdapter, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+integrationAdapterColumns+` FROM integration_adapters WHERE tenant_id=$1 ORDER BY created_at, id`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.IntegrationAdapter, 0, 8)
	for rows.Next() {
		adapter, scanErr := scanIntegrationAdapter(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, adapter)
	}
	return out, rows.Err()
}

// UpdateIntegrationAdapter replaces an adapter.
func (p *Postgres) UpdateIntegrationAdapter(ctx context.Context, adapter model.IntegrationAdapter) (bool, error) {
	eventTypesJSON, err := json.Marshal(adapter.EventTypes)
	if err != nil {
		return false, err
	}
	if adapter.EventTypes == nil {
		eventTypesJSON = []byte("[]")
	}
	severitiesJSON, err := json.Marshal(adapter.Severities)
	if err != nil {
		return false, err
	}
	if adapter.Severities == nil {
		severitiesJSON = []byte("[]")
	}
	var secret any
	if adapter.Secret != "" {
		secret = adapter.Secret
	}
	tag, err := p.pool.Exec(ctx, `
        UPDATE integration_adapters SET name=$2, kind=$3, description=$4, webhook_url=$5,
            secret=COALESCE($6, secret), secret_hint=$7, enabled=$8, event_types=$9, severities=$10,
            timeout_seconds=$11, max_attempts=$12, backoff_seconds=$13, signature_header=$14, updated_at=$15,
            last_delivery_at=$16, last_status=$17, last_error=$18
        WHERE id=$1 AND tenant_id=$19`,
		adapter.ID, adapter.Name, adapter.Kind, adapter.Description, adapter.WebhookURL, secret, adapter.SecretHint,
		adapter.Enabled, eventTypesJSON, severitiesJSON, adapter.TimeoutSeconds, adapter.MaxAttempts,
		adapter.BackoffSeconds, adapter.SignatureHeader, adapter.UpdatedAt, adapter.LastDeliveryAt,
		adapter.LastStatus, adapter.LastError, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteIntegrationAdapter removes an adapter (deliveries are kept).
func (p *Postgres) DeleteIntegrationAdapter(ctx context.Context, id string) (bool, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM integration_adapters WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

const integrationDeliveryColumns = `id, tenant_id, adapter_id, adapter_name, kind, event_id, event_type, severity, camera_id, camera_code,
       status, attempts, http_status, duration_ms, error, request_sha256, response_snippet, triggered_by, created_at`

func scanIntegrationDelivery(row rowScanner) (model.IntegrationDelivery, error) {
	var delivery model.IntegrationDelivery
	err := row.Scan(&delivery.ID, &delivery.TenantID, &delivery.AdapterID, &delivery.AdapterName, &delivery.Kind,
		&delivery.EventID, &delivery.EventType, &delivery.Severity, &delivery.CameraID, &delivery.CameraCode,
		&delivery.Status, &delivery.Attempts, &delivery.HTTPStatus, &delivery.DurationMS, &delivery.Error,
		&delivery.RequestSHA256, &delivery.ResponseSnippet, &delivery.TriggeredBy, &delivery.CreatedAt)
	return delivery, err
}

// CreateIntegrationDelivery appends one delivery outcome.
func (p *Postgres) CreateIntegrationDelivery(ctx context.Context, delivery model.IntegrationDelivery) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO integration_deliveries (id, tenant_id, adapter_id, adapter_name, kind, event_id, event_type, severity,
            camera_id, camera_code, status, attempts, http_status, duration_ms, error, request_sha256, response_snippet, triggered_by, created_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19)`,
		delivery.ID, tenantOf(ctx), delivery.AdapterID, delivery.AdapterName, delivery.Kind, delivery.EventID,
		delivery.EventType, delivery.Severity, delivery.CameraID, delivery.CameraCode, delivery.Status, delivery.Attempts,
		delivery.HTTPStatus, delivery.DurationMS, delivery.Error, delivery.RequestSHA256, delivery.ResponseSnippet,
		delivery.TriggeredBy, delivery.CreatedAt)
	return err
}

// ListIntegrationDeliveries returns deliveries newest first, optionally filtered.
func (p *Postgres) ListIntegrationDeliveries(ctx context.Context, filter IntegrationDeliveryFilter) ([]model.IntegrationDelivery, error) {
	query := `SELECT ` + integrationDeliveryColumns + ` FROM integration_deliveries WHERE tenant_id=$1`
	args := []any{tenantOf(ctx)}
	if filter.AdapterID != "" {
		args = append(args, filter.AdapterID)
		query += fmt.Sprintf(` AND adapter_id=$%d`, len(args))
	}
	if filter.EventID != "" {
		args = append(args, filter.EventID)
		query += fmt.Sprintf(` AND event_id=$%d`, len(args))
	}
	limit := filter.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	args = append(args, limit)
	query += fmt.Sprintf(` ORDER BY created_at DESC, id DESC LIMIT $%d`, len(args))
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.IntegrationDelivery, 0, limit)
	for rows.Next() {
		delivery, scanErr := scanIntegrationDelivery(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, delivery)
	}
	return out, rows.Err()
}

// ---- P64.0: compliance helpers ---------------------------------------------

// PurgeAuditBefore deletes audit entries older than the cutoff (tenant-scoped).
func (p *Postgres) PurgeAuditBefore(ctx context.Context, before time.Time) (int64, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM audit_log WHERE tenant_id=$1 AND at < $2`, tenantOf(ctx), before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// CreateScreenTrace stores a screen-capture trace code.
func (p *Postgres) CreateScreenTrace(ctx context.Context, trace model.ScreenTrace) error {
	_, err := p.pool.Exec(ctx, `
        INSERT INTO screen_traces (code, tenant_id, actor, path, note, user_agent, created_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7)`,
		trace.Code, tenantOf(ctx), trace.Actor, trace.Path, trace.Note, trace.UserAgent, trace.CreatedAt)
	return err
}

// GetScreenTrace returns one trace record by code.
func (p *Postgres) GetScreenTrace(ctx context.Context, code string) (model.ScreenTrace, bool, error) {
	var trace model.ScreenTrace
	err := p.pool.QueryRow(ctx, `SELECT code, tenant_id, actor, path, note, user_agent, created_at FROM screen_traces WHERE code=$1 AND tenant_id=$2`, code, tenantOf(ctx)).
		Scan(&trace.Code, &trace.TenantID, &trace.Actor, &trace.Path, &trace.Note, &trace.UserAgent, &trace.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.ScreenTrace{}, false, nil
		}
		return model.ScreenTrace{}, false, err
	}
	return trace, true, nil
}

// ---- P67.0: VLM event reviews -----------------------------------------------

// CreateEventVLMReview stores one AI review result.
func (p *Postgres) CreateEventVLMReview(ctx context.Context, review model.EventVLMReview) error {
	tagsJSON, err := json.Marshal(review.Tags)
	if err != nil {
		return err
	}
	if review.Tags == nil {
		tagsJSON = []byte("[]")
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO event_vlm_reviews (id, tenant_id, event_id, provider, model, verdict, confidence, description, reason,
            tags, suggested_action, used_image, latency_ms, raw_response, actor, created_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
		review.ID, tenantOf(ctx), review.EventID, review.Provider, review.Model, review.Verdict, review.Confidence,
		review.Description, review.Reason, tagsJSON, review.SuggestedAction, review.UsedImage, review.LatencyMS,
		review.RawResponse, review.Actor, review.CreatedAt)
	return err
}

// ListEventVLMReviews returns the latest reviews for one event (newest first).
func (p *Postgres) ListEventVLMReviews(ctx context.Context, eventID string, limit int) ([]model.EventVLMReview, error) {
	if limit <= 0 {
		limit = 10
	}
	if limit > 100 {
		limit = 100
	}
	rows, err := p.pool.Query(ctx, `
        SELECT id, tenant_id, event_id, provider, model, verdict, confidence, description, reason, tags,
               suggested_action, used_image, latency_ms, raw_response, actor, created_at
        FROM event_vlm_reviews WHERE tenant_id=$1 AND event_id=$2
        ORDER BY created_at DESC, id DESC LIMIT $3`, tenantOf(ctx), eventID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.EventVLMReview, 0, limit)
	for rows.Next() {
		var review model.EventVLMReview
		var tagsJSON []byte
		if scanErr := rows.Scan(&review.ID, &review.TenantID, &review.EventID, &review.Provider, &review.Model,
			&review.Verdict, &review.Confidence, &review.Description, &review.Reason, &tagsJSON,
			&review.SuggestedAction, &review.UsedImage, &review.LatencyMS, &review.RawResponse, &review.Actor, &review.CreatedAt); scanErr != nil {
			return nil, scanErr
		}
		if len(tagsJSON) > 0 {
			_ = json.Unmarshal(tagsJSON, &review.Tags)
		}
		if review.Tags == nil {
			review.Tags = []string{}
		}
		out = append(out, review)
	}
	return out, rows.Err()
}

// ---- P68.0: 3D scene assets -------------------------------------------------

const sceneAssetColumns = `id, tenant_id, name, kind, source_format, filename, size_bytes, gltf_size_bytes,
       object_count, vertex_count, triangle_count, bounds, lod_hints, instancing_hints, metadata,
       applied, transform, created_by, created_at, updated_at`

func scanSceneAsset(row rowScanner, withGltf bool) (model.SceneAsset, error) {
	var asset model.SceneAsset
	var boundsJSON, lodJSON, instancingJSON, metaJSON, transformJSON []byte
	dest := []any{&asset.ID, &asset.TenantID, &asset.Name, &asset.Kind, &asset.SourceFormat, &asset.Filename,
		&asset.SizeBytes, &asset.GltfSizeBytes, &asset.ObjectCount, &asset.VertexCount, &asset.TriangleCount,
		&boundsJSON, &lodJSON, &instancingJSON, &metaJSON, &asset.Applied, &transformJSON,
		&asset.CreatedBy, &asset.CreatedAt, &asset.UpdatedAt}
	if withGltf {
		dest = append(dest, &asset.Gltf)
	}
	if err := row.Scan(dest...); err != nil {
		return model.SceneAsset{}, err
	}
	_ = json.Unmarshal(boundsJSON, &asset.Bounds)
	_ = json.Unmarshal(lodJSON, &asset.LODHints)
	_ = json.Unmarshal(instancingJSON, &asset.InstancingHints)
	_ = json.Unmarshal(metaJSON, &asset.Metadata)
	_ = json.Unmarshal(transformJSON, &asset.Transform)
	if asset.Transform.Scale == 0 {
		asset.Transform.Scale = 1
	}
	return asset, nil
}

// CreateSceneAsset stores an imported asset (glTF bytes included).
func (p *Postgres) CreateSceneAsset(ctx context.Context, asset model.SceneAsset) error {
	boundsJSON, err := json.Marshal(asset.Bounds)
	if err != nil {
		return err
	}
	lodJSON, err := json.Marshal(asset.LODHints)
	if err != nil {
		return err
	}
	instancingJSON, err := json.Marshal(asset.InstancingHints)
	if err != nil {
		return err
	}
	metaJSON, err := json.Marshal(asset.Metadata)
	if err != nil {
		return err
	}
	transformJSON, err := json.Marshal(asset.Transform)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `
        INSERT INTO scene_assets (id, tenant_id, name, kind, source_format, filename, size_bytes, gltf, gltf_size_bytes,
            object_count, vertex_count, triangle_count, bounds, lod_hints, instancing_hints, metadata, applied, transform,
            created_by, created_at, updated_at)
        VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)`,
		asset.ID, tenantOf(ctx), asset.Name, asset.Kind, asset.SourceFormat, asset.Filename, asset.SizeBytes, asset.Gltf,
		asset.GltfSizeBytes, asset.ObjectCount, asset.VertexCount, asset.TriangleCount, boundsJSON, lodJSON, instancingJSON,
		metaJSON, asset.Applied, transformJSON, asset.CreatedBy, asset.CreatedAt, asset.UpdatedAt)
	return err
}

// GetSceneAsset returns one asset including glTF bytes.
func (p *Postgres) GetSceneAsset(ctx context.Context, id string) (model.SceneAsset, bool, error) {
	asset, err := scanSceneAsset(p.pool.QueryRow(ctx, `SELECT `+sceneAssetColumns+`, gltf FROM scene_assets WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx)), true)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return model.SceneAsset{}, false, nil
		}
		return model.SceneAsset{}, false, err
	}
	return asset, true, nil
}

// ListSceneAssets returns metadata (glTF bytes omitted), newest first.
func (p *Postgres) ListSceneAssets(ctx context.Context) ([]model.SceneAsset, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+sceneAssetColumns+` FROM scene_assets WHERE tenant_id=$1 ORDER BY created_at DESC, id DESC`, tenantOf(ctx))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]model.SceneAsset, 0, 8)
	for rows.Next() {
		asset, scanErr := scanSceneAsset(rows, false)
		if scanErr != nil {
			return nil, scanErr
		}
		out = append(out, asset)
	}
	return out, rows.Err()
}

// UpdateSceneAsset updates mutable fields (name/kind/applied/transform/updated_at).
func (p *Postgres) UpdateSceneAsset(ctx context.Context, asset model.SceneAsset) (bool, error) {
	transformJSON, err := json.Marshal(asset.Transform)
	if err != nil {
		return false, err
	}
	tag, err := p.pool.Exec(ctx, `UPDATE scene_assets SET name=$2, kind=$3, applied=$4, transform=$5, updated_at=$6 WHERE id=$1 AND tenant_id=$7`,
		asset.ID, asset.Name, asset.Kind, asset.Applied, transformJSON, asset.UpdatedAt, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// DeleteSceneAsset removes one asset.
func (p *Postgres) DeleteSceneAsset(ctx context.Context, id string) (bool, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM scene_assets WHERE id=$1 AND tenant_id=$2`, id, tenantOf(ctx))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}
