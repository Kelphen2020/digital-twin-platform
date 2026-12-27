// Package config loads the P0 API configuration from the environment.
package config

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// Config is the process configuration. Every field has a safe default so the
// API can run with no environment variables at all (in-memory store).
type Config struct {
	Port                        string
	DatabaseURL                 string
	DedupeWindow                time.Duration
	MaxEvents                   int
	Version                     string
	AuthToken                   string
	AuthMode                    string
	JWTSecret                   string
	IngestToken                 string
	BusDriver                   string
	BusDir                      string
	BusBuffer                   int
	SiteConfigFile              string
	HubClientBuffer             int
	WSTrackSample               int
	IngestRateLimit             int
	IngestBurst                 int
	MaxBodyBytes                int64
	LoginMaxFailures            int
	LoginLockoutSeconds         int
	AccessTokenTTLSeconds       int
	RefreshTokenTTLSeconds      int
	PatrolTickSeconds           int
	PatrolPendingTimeoutMinutes int
	PatrolRunningTimeoutMinutes int
	IngestFallbackURL           string
	RateStore                   string
	ExportDir                   string
	ExportWorkers               int
	ExportRetention             time.Duration
	ExportMaxJobs               int
	ExportS3Endpoint            string
	ExportS3Bucket              string
	ExportS3Prefix              string
	ExportS3AccessKey           string
	ExportS3SecretKey           string
	ExportS3Region              string
	ExportS3PathStyle           bool
	MediaDir                    string
	MediaLegacyHLS              string
	FFmpegBin                   string
	FFprobeBin                  string
	RecordingsDir               string
	RecordingSegmentSeconds     int
	RecordingRetentionHours     int
	RecordingIndexSeconds       int
	OnvifTimeoutSeconds         int
	OnvifDiscoverySeconds       int
	GB28181MediaAPI             string
	GB28181MediaSecret          string
	GB28181RTSPBase             string
	GB28181TimeoutSeconds       int
	InferenceProviderURL        string
	InferenceProviderToken      string
	InferenceTimeoutSeconds     int
	InferenceStaleSeconds       int
	OverviewCacheSeconds        int
	ExportPresignSeconds        int
	ExportDownloadTokenSeconds  int
	ArchiveRetentionSeconds     int
	ArchiveIntervalSeconds      int
	ReplicaID                   string
	ExportHeartbeatSeconds      int
	// P64.0 compliance: structured logging, audit retention, alert webhook.
	LogFormat                     string
	LogFile                       string
	LogLevel                      string
	LogMaxMB                      int
	LogMaxBackups                 int
	LogConsole                    bool
	VLMProvider                   string
	VLMBaseURL                    string
	VLMAPIKey                     string
	VLMModel                      string
	VLMTimeoutSeconds             int
	VLMMaxTokens                  int
	VLMTemperature                float64
	AuditRetentionDays            int
	AuditRetentionIntervalSeconds int
	AlertWebhookToken             string
}

// Load reads the environment, falling back to P0 defaults.
func Load() Config {
	cfg := Config{
		Port:                          env("PORT", "8080"),
		DatabaseURL:                   env("DATABASE_URL", ""),
		DedupeWindow:                  time.Duration(envInt("DEDUPE_WINDOW_SECONDS", 5)) * time.Second,
		MaxEvents:                     envInt("MAX_EVENTS", 20000),
		Version:                       env("VERSION", "0.1.0"),
		AuthToken:                     env("AUTH_TOKEN", ""),
		AuthMode:                      env("AUTH_MODE", "on"),
		JWTSecret:                     env("JWT_SECRET", "dev-secret-change-me"),
		IngestToken:                   env("INGEST_TOKEN", ""),
		BusDriver:                     env("BUS_DRIVER", "memory"),
		BusDir:                        env("BUS_DIR", "data/bus"),
		BusBuffer:                     envInt("BUS_BUFFER", 10000),
		SiteConfigFile:                env("SITE_CONFIG_FILE", ""),
		HubClientBuffer:               envInt("HUB_CLIENT_BUFFER", 256),
		WSTrackSample:                 envInt("WS_TRACK_SAMPLE", 1),
		IngestRateLimit:               envInt("INGEST_RATE_LIMIT", 0),
		IngestBurst:                   envInt("INGEST_BURST", 200),
		MaxBodyBytes:                  int64(envInt("MAX_BODY_BYTES", 1048576)),
		LoginMaxFailures:              envInt("LOGIN_MAX_FAILURES", 5),
		LoginLockoutSeconds:           envInt("LOGIN_LOCKOUT_SECONDS", 60),
		AccessTokenTTLSeconds:         envInt("ACCESS_TOKEN_TTL_SECONDS", 3600),
		RefreshTokenTTLSeconds:        envInt("REFRESH_TOKEN_TTL_SECONDS", 604800),
		PatrolTickSeconds:             envInt("PATROL_TICK_SECONDS", 15),
		PatrolPendingTimeoutMinutes:   envInt("PATROL_PENDING_TIMEOUT_MINUTES", 60),
		PatrolRunningTimeoutMinutes:   envInt("PATROL_RUNNING_TIMEOUT_MINUTES", 120),
		IngestFallbackURL:             env("INGEST_FALLBACK_URL", ""),
		RateStore:                     env("RATE_STORE", "memory"),
		ExportDir:                     env("EXPORT_DIR", "data/exports"),
		ExportWorkers:                 envInt("EXPORT_WORKERS", 2),
		ExportRetention:               envDuration("EXPORT_RETENTION", 168*time.Hour),
		ExportMaxJobs:                 envInt("EXPORT_MAX_JOBS", 200),
		ExportS3Endpoint:              env("EXPORT_S3_ENDPOINT", ""),
		ExportS3Bucket:                env("EXPORT_S3_BUCKET", ""),
		ExportS3Prefix:                env("EXPORT_S3_PREFIX", ""),
		ExportS3AccessKey:             env("EXPORT_S3_ACCESS_KEY", ""),
		ExportS3SecretKey:             env("EXPORT_S3_SECRET_KEY", ""),
		ExportS3Region:                env("EXPORT_S3_REGION", ""),
		ExportS3PathStyle:             envBool("EXPORT_S3_PATH_STYLE", true),
		MediaDir:                      env("MEDIA_DIR", "data/media"),
		MediaLegacyHLS:                env("MEDIA_LEGACY_HLS", "../../apps/web/public/hls"),
		FFmpegBin:                     env("FFMPEG_BIN", "ffmpeg"),
		FFprobeBin:                    env("FFPROBE_BIN", "ffprobe"),
		RecordingsDir:                 env("RECORDINGS_DIR", "data/recordings"),
		RecordingSegmentSeconds:       envInt("RECORDING_SEGMENT_SECONDS", 60),
		RecordingRetentionHours:       envInt("RECORDING_RETENTION_HOURS", 72),
		RecordingIndexSeconds:         envInt("RECORDING_INDEX_SECONDS", 10),
		OnvifTimeoutSeconds:           envInt("ONVIF_TIMEOUT_SECONDS", 6),
		OnvifDiscoverySeconds:         envInt("ONVIF_DISCOVERY_SECONDS", 2),
		GB28181MediaAPI:               env("GB28181_MEDIA_API", ""),
		GB28181MediaSecret:            env("GB28181_MEDIA_SECRET", ""),
		GB28181RTSPBase:               env("GB28181_RTSP_BASE", ""),
		GB28181TimeoutSeconds:         envInt("GB28181_TIMEOUT_SECONDS", 5),
		InferenceProviderURL:          env("INFERENCE_PROVIDER_URL", ""),
		InferenceProviderToken:        env("INFERENCE_PROVIDER_TOKEN", ""),
		InferenceTimeoutSeconds:       envInt("INFERENCE_TIMEOUT_SECONDS", 3),
		InferenceStaleSeconds:         envInt("INFERENCE_STALE_SECONDS", 30),
		OverviewCacheSeconds:          envInt("OVERVIEW_CACHE_SECONDS", 5),
		ExportPresignSeconds:          envInt("EXPORT_PRESIGN_SECONDS", 600),
		ExportDownloadTokenSeconds:    envInt("EXPORT_DOWNLOAD_TOKEN_SECONDS", 300),
		ArchiveRetentionSeconds:       envInt("ARCHIVE_RETENTION_SECONDS", 0),
		ArchiveIntervalSeconds:        envInt("ARCHIVE_INTERVAL_SECONDS", 21600),
		ReplicaID:                     env("REPLICA_ID", ""),
		ExportHeartbeatSeconds:        envInt("EXPORT_HEARTBEAT_SECONDS", 10),
		LogFormat:                     env("LOG_FORMAT", "json"),
		LogFile:                       env("LOG_FILE", "data/logs/api.log"),
		LogLevel:                      env("LOG_LEVEL", "info"),
		LogMaxMB:                      envInt("LOG_MAX_MB", 20),
		LogMaxBackups:                 envInt("LOG_MAX_BACKUPS", 5),
		LogConsole:                    envBool("LOG_CONSOLE", true),
		AuditRetentionDays:            envInt("AUDIT_RETENTION_DAYS", 180),
		AuditRetentionIntervalSeconds: envInt("AUDIT_RETENTION_INTERVAL_SECONDS", 21600),
		AlertWebhookToken:             env("ALERT_WEBHOOK_TOKEN", ""),
		VLMProvider:                   env("VLM_PROVIDER", "auto"),
		VLMBaseURL:                    env("VLM_BASE_URL", ""),
		VLMAPIKey:                     env("VLM_API_KEY", ""),
		VLMModel:                      env("VLM_MODEL", ""),
		VLMTimeoutSeconds:             envInt("VLM_TIMEOUT_SECONDS", 30),
		VLMMaxTokens:                  envInt("VLM_MAX_TOKENS", 600),
		VLMTemperature:                envFloat("VLM_TEMPERATURE", 0.2),
	}
	if cfg.MaxEvents < 100 {
		cfg.MaxEvents = 100
	}
	return cfg
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// envDuration parses a Go duration ("168h", "0"); empty or invalid uses the fallback.
func envDuration(key string, fallback time.Duration) time.Duration {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fallback
	}
	return parsed
}

// envBool parses "1/true/yes/on" (case-insensitive); anything else uses the fallback.
func envBool(key string, fallback bool) bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	if value == "" {
		return fallback
	}
	switch value {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func envInt(key string, fallback int) int {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

// envFloat parses a float environment variable; empty or invalid uses the fallback.
func envFloat(key string, fallback float64) float64 {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.ParseFloat(value, 64)
	if err != nil {
		return fallback
	}
	return parsed
}
