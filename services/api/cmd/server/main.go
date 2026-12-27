// Command server boots the P0 digital-twin API.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"digital-twin-platform/api/internal/api"
	"digital-twin-platform/api/internal/applog"
	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/bus"
	"digital-twin-platform/api/internal/config"
	"digital-twin-platform/api/internal/exports"
	"digital-twin-platform/api/internal/gb28181"
	"digital-twin-platform/api/internal/inference"
	"digital-twin-platform/api/internal/media"
	"digital-twin-platform/api/internal/metrics"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/onvif"
	"digital-twin-platform/api/internal/realtime"
	"digital-twin-platform/api/internal/recording"
	"digital-twin-platform/api/internal/rules"
	"digital-twin-platform/api/internal/store"
	"digital-twin-platform/api/internal/vlm"
)

func main() {
	// P65: explicit migration entrypoint for the Kubernetes migration Job
	// (the API server also auto-migrates under an advisory lock at startup).
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if err := runMigrate(); err != nil {
			log.Printf("api migrate: %v", err)
			os.Exit(1)
		}
		return
	}
	if err := run(); err != nil {
		log.Printf("api: %v", err)
		os.Exit(1)
	}
}

// runMigrate opens the configured store (which applies pending PostgreSQL
// migrations under an advisory lock) and exits. With the in-memory store there
// is nothing to migrate.
func runMigrate() error {
	cfg := config.Load()
	if cfg.DatabaseURL == "" {
		log.Printf("api migrate: DATABASE_URL is empty; in-memory store needs no migrations")
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, closeStore, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer closeStore()
	log.Printf("api migrate: PostgreSQL migrations applied")
	return nil
}

func run() error {

	cfg := config.Load()
	logger, closeLog, logErr := applog.New(applog.Config{
		Level: cfg.LogLevel, Format: cfg.LogFormat, File: cfg.LogFile,
		MaxBytes: int64(cfg.LogMaxMB) << 20, MaxBackups: cfg.LogMaxBackups, Console: cfg.LogConsole,
	})
	defer closeLog()
	slog.SetDefault(logger)
	restoreStd := applog.Install(logger)
	defer restoreStd()
	if logErr != nil {
		log.Printf("api: structured log file unavailable (%v); logging to stdout only", logErr)
	}
	log.Printf("api: structured logging enabled (format=%s level=%s file=%s max_mb=%d max_backups=%d)",
		cfg.LogFormat, cfg.LogLevel, cfg.LogFile, cfg.LogMaxMB, cfg.LogMaxBackups)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	database, closeStore, err := openStore(ctx, cfg)
	if err != nil {
		return fmt.Errorf("open store: %w", err)
	}
	defer closeStore()

	engine := rules.New(cfg.DedupeWindow)
	hub := realtime.NewHubWithBuffer(cfg.HubClientBuffer)
	meters := metrics.New()
	siteConfig, siteErr := loadSite(cfg)
	if siteErr != nil {
		return fmt.Errorf("load site config: %w", siteErr)
	}

	authService := auth.NewWithRepo(cfg.AuthMode, cfg.JWTSecret, database)
	if seedErr := authService.EnsureSeed(ctx); seedErr != nil {
		return fmt.Errorf("seed users: %w", seedErr)
	}
	server := api.New(database, engine, hub, meters, cfg.Version, authService, cfg.IngestToken)

	eventBus, err := openBus(cfg)
	if err != nil {
		return fmt.Errorf("open event bus: %w", err)
	}
	if eventBus != nil {
		server.AttachBus(eventBus)
		log.Printf("api: event bus driver=%s", cfg.BusDriver)
	}
	server.SetSite(siteConfig)
	server.SetTrackSample(cfg.WSTrackSample)
	server.SetIngestGuard(api.NewRateLimiter(cfg.IngestRateLimit, cfg.IngestBurst), cfg.MaxBodyBytes)
	server.SetLoginGuard(cfg.LoginMaxFailures, time.Duration(cfg.LoginLockoutSeconds)*time.Second)
	authService.SetAccessTTL(time.Duration(cfg.AccessTokenTTLSeconds) * time.Second)
	server.SetSessionTTL(time.Duration(cfg.RefreshTokenTTLSeconds) * time.Second)
	server.SetIngestFallback(cfg.IngestFallbackURL)
	server.SetExportStore(cfg.ExportDir, cfg.ExportWorkers, cfg.ExportRetention, cfg.ExportMaxJobs)
	if cfg.ExportS3Bucket != "" {
		artifactStore, s3Err := exports.NewS3(exports.S3Config{
			Endpoint:  cfg.ExportS3Endpoint,
			Bucket:    cfg.ExportS3Bucket,
			Prefix:    cfg.ExportS3Prefix,
			AccessKey: cfg.ExportS3AccessKey,
			SecretKey: cfg.ExportS3SecretKey,
			Region:    cfg.ExportS3Region,
			PathStyle: cfg.ExportS3PathStyle,
		})
		if s3Err != nil {
			return fmt.Errorf("export s3 store: %w", s3Err)
		}
		if bucketErr := artifactStore.EnsureBucket(); bucketErr != nil {
			log.Printf("api: export bucket check failed (%v); continuing and retrying on first write", bucketErr)
		}
		server.SetExportArtifacts(artifactStore)
		log.Printf("api: export artifacts backend=%s", artifactStore.Describe())
	}
	replicaID := cfg.ReplicaID
	if replicaID == "" {
		host, _ := os.Hostname()
		replicaID = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	server.SetReplicaIdentity(replicaID, cfg.ExportHeartbeatSeconds)
	server.SetOverviewCacheTTL(time.Duration(cfg.OverviewCacheSeconds) * time.Second)
	server.SetExportPresignTTL(time.Duration(cfg.ExportPresignSeconds) * time.Second)
	server.SetDownloadTokenTTL(time.Duration(cfg.ExportDownloadTokenSeconds) * time.Second)
	if cfg.OverviewCacheSeconds > 0 {
		log.Printf("api: overview cache ttl=%ds", cfg.OverviewCacheSeconds)
	}
	log.Printf("api: replica id=%s export heartbeat=%ds", replicaID, cfg.ExportHeartbeatSeconds)
	server.RecoverInterruptedExportJobs(ctx)
	server.StartExportRetention(ctx, 10*time.Minute)
	server.StartExportReclaimer(ctx, 1*time.Minute)
	server.SetArchiveJob(time.Duration(cfg.ArchiveRetentionSeconds)*time.Second,
		time.Duration(cfg.ArchiveIntervalSeconds)*time.Second)
	server.StartArchiveJob(ctx)
	server.StartReportScheduler(ctx, 30*time.Second)
	if cfg.RateStore == "postgres" {
		if pg, ok := database.(*store.Postgres); ok {
			server.SetRateStore(store.NewPostgresRateStore(pg))
			log.Printf("api: shared tenant rate store=postgres")
		} else {
			log.Printf("api: RATE_STORE=postgres requested but the store is in-memory; using the in-process limiter")
		}
	}
	server.SetPatrolTimeouts(
		time.Duration(cfg.PatrolPendingTimeoutMinutes)*time.Minute,
		time.Duration(cfg.PatrolRunningTimeoutMinutes)*time.Minute,
	)

	// P53: ffmpeg-backed media gateway for real camera sources (RTSP/HLS/file/test).
	mediaGateway := media.New(media.Config{
		FFmpeg:  cfg.FFmpegBin,
		FFprobe: cfg.FFprobeBin,
		HLSRoot: filepath.Join(cfg.MediaDir, "hls"),
	})
	server.SetMediaGateway(mediaGateway)
	server.SetLegacyHLS(cfg.MediaLegacyHLS)
	defer mediaGateway.Close()
	if mediaGateway.Available() {
		server.StartMediaGateway(ctx)
		log.Printf("api: media gateway ready (ffmpeg=%s, hls root=%s)", cfg.FFmpegBin, filepath.Join(cfg.MediaDir, "hls"))
	} else {
		log.Printf("api: ffmpeg not found (%s); media gateway disabled, source config can still be saved", cfg.FFmpegBin)
	}

	// P55: ffmpeg segment recorder + recording index/purge loop.
	recorder := recording.New(recording.Config{
		FFmpeg:         cfg.FFmpegBin,
		FFprobe:        cfg.FFprobeBin,
		Dir:            cfg.RecordingsDir,
		SegmentSeconds: cfg.RecordingSegmentSeconds,
	})
	server.SetRecording(recorder, time.Duration(cfg.RecordingRetentionHours)*time.Hour,
		time.Duration(cfg.RecordingIndexSeconds)*time.Second)
	defer recorder.Close()
	if recorder.Available() {
		server.StartRecording(ctx)
		log.Printf("api: recording ready (segment=%ds, retention=%dh, dir=%s)",
			cfg.RecordingSegmentSeconds, cfg.RecordingRetentionHours, cfg.RecordingsDir)
	} else {
		log.Printf("api: ffmpeg not found (%s); recording disabled", cfg.FFmpegBin)
	}

	// P56: ONVIF adapter (probe/apply/discover) + external GB28181 gateway adapter.
	server.SetOnvif(onvif.NewClient(time.Duration(cfg.OnvifTimeoutSeconds)*time.Second),
		time.Duration(cfg.OnvifDiscoverySeconds)*time.Second)
	gbAdapter := gb28181.New(gb28181.Config{
		MediaAPI: cfg.GB28181MediaAPI, Secret: cfg.GB28181MediaSecret,
		RTSPBase: cfg.GB28181RTSPBase, Timeout: time.Duration(cfg.GB28181TimeoutSeconds) * time.Second,
	})
	server.SetGB28181(gbAdapter)
	if gbAdapter.Available() {
		log.Printf("api: gb28181 media gateway adapter configured (%s)", cfg.GB28181MediaAPI)
	} else {
		log.Printf("api: gb28181 adapter disabled (set GB28181_MEDIA_API; e.g. ZLMediaKit HTTP API)")
	}

	// P57: optional external inference provider health probe + heartbeat staleness.
	inferenceStale := time.Duration(cfg.InferenceStaleSeconds) * time.Second
	if cfg.InferenceProviderURL != "" {
		server.SetInferenceProvider(inference.NewClient(cfg.InferenceProviderURL, cfg.InferenceProviderToken,
			time.Duration(cfg.InferenceTimeoutSeconds)*time.Second), inferenceStale)
		log.Printf("api: inference provider health checks enabled (%s)", cfg.InferenceProviderURL)
	} else {
		server.SetInferenceProvider(nil, inferenceStale)
		log.Printf("api: inference provider URL not set (heartbeats from services/inference are still accepted)")
	}

	server.SetLogger(logger)
	server.SetLogPolicy(logPolicyFor(cfg))
	vlmProvider, vlmErr := vlm.Select(cfg.VLMProvider, cfg.VLMBaseURL, cfg.VLMAPIKey, cfg.VLMModel,
		time.Duration(cfg.VLMTimeoutSeconds)*time.Second, cfg.VLMMaxTokens, cfg.VLMTemperature)
	if vlmErr != nil {
		log.Printf("api: VLM config error (%v); falling back to mock provider", vlmErr)
		vlmProvider = vlm.NewMock()
	}
	server.SetVLM(vlmProvider)
	{
		info := vlmProvider.Info()
		log.Printf("api: VLM provider=%s mode=%s model=%s base_url_configured=%v api_key_configured=%v",
			info.Name, info.Mode, info.Model, info.BaseURL != "", info.APIKeyConfigured)
	}
	server.SetAlertWebhookToken(cfg.AlertWebhookToken)
	server.SetAuditRetention(cfg.AuditRetentionDays, time.Duration(cfg.AuditRetentionIntervalSeconds)*time.Second)
	if cfg.AlertWebhookToken == "" {
		log.Printf("api: ALERT_WEBHOOK_TOKEN not set — /api/alerts/alertmanager accepts unauthenticated webhooks (local/dev only)")
	}
	server.LoadSettings(ctx)
	server.StartAuditRetention(ctx)
	go server.RunStats(ctx, 5*time.Second)
	go server.RunEscalation(ctx, 15*time.Second)
	go server.RunPatrolScheduler(ctx, time.Duration(cfg.PatrolTickSeconds)*time.Second)

	httpServer := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}

	serveErr := make(chan error, 1)
	go func() {
		log.Printf("api: listening on :%s (store=%s, version=%s)", cfg.Port, storeMode(cfg.DatabaseURL), cfg.Version)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErr <- err
		}
	}()

	select {
	case err := <-serveErr:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}
	log.Printf("api: shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("api: shutdown: %v", err)
	}
	return nil
}

func openStore(ctx context.Context, cfg config.Config) (store.Store, func(), error) {
	if cfg.DatabaseURL != "" {
		postgres, err := store.NewPostgres(ctx, cfg.DatabaseURL)
		if err != nil {
			return nil, nil, err
		}
		log.Printf("api: PostgreSQL store ready")
		return postgres, postgres.Close, nil
	}
	memory := store.NewMemory(cfg.MaxEvents)
	memory.Seed(store.SeedCameras(), store.SeedAreas())
	log.Printf("api: in-memory store ready (6 demo cameras)")
	return memory, func() {}, nil
}

func loadSite(cfg config.Config) (model.Site, error) {
	site := model.DefaultSite()
	if cfg.SiteConfigFile == "" {
		return site, nil
	}
	data, err := os.ReadFile(cfg.SiteConfigFile)
	if err != nil {
		return site, err
	}
	if err := json.Unmarshal(data, &site); err != nil {
		return site, err
	}
	if site.Name == "" {
		site.Name = model.DefaultSite().Name
	}
	log.Printf("api: site config loaded from %s", cfg.SiteConfigFile)
	return site, nil
}

func openBus(cfg config.Config) (*bus.Bus, error) {
	switch cfg.BusDriver {
	case "jsonl":
		return bus.NewJSONL(cfg.BusDir)
	case "memory", "":
		return bus.NewMemory(cfg.BusBuffer), nil
	default:
		return nil, fmt.Errorf("unknown BUS_DRIVER %q", cfg.BusDriver)
	}
}

func storeMode(databaseURL string) string {
	if databaseURL == "" {
		return "memory"
	}
	return "postgres"
}

// logPolicyFor exposes the effective structured-log settings to /api/compliance/overview.
func logPolicyFor(cfg config.Config) api.LogPolicy {
	return api.LogPolicy{
		File: cfg.LogFile, Format: cfg.LogFormat, Level: cfg.LogLevel,
		MaxMB: cfg.LogMaxMB, MaxBackups: cfg.LogMaxBackups, Console: cfg.LogConsole,
	}
}
