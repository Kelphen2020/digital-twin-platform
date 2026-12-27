// Package gb28181 adapts an external GB28181 signalling/media gateway (for
// example ZLMediaKit + WVP-GB28181-pro) to the platform (P56.0).
//
// The platform does not implement SIP signalling itself: the external gateway
// registers GB28181 devices, exposes their live streams through its HTTP API
// (ZLMediaKit's getMediaList) and serves RTSP. This adapter lists those streams,
// derives stable device/channel identifiers and builds the RTSP URL handed to
// the P53 media gateway.
package gb28181

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
)

// ErrNotFound is returned when a requested stream is not present at the gateway.
var ErrNotFound = errors.New("gb28181 stream not found")

// Config points at the external media gateway's HTTP API.
type Config struct {
	// MediaAPI is the ZLMediaKit HTTP base, e.g. http://127.0.0.1:8080.
	MediaAPI string
	// Secret is ZLMediaKit's api.secret (optional when the gateway allows anonymous).
	Secret string
	// RTSPBase is the externally reachable RTSP base, e.g. rtsp://127.0.0.1:554.
	RTSPBase string
	Timeout  time.Duration
}

// Stream is one live stream discovered at the GB28181 media gateway.
type Stream struct {
	App         string `json:"app"`
	Stream      string `json:"stream"`
	Schema      string `json:"schema,omitempty"`
	RTSPURL     string `json:"rtsp_url"`
	DeviceID    string `json:"device_id,omitempty"`
	ChannelID   string `json:"channel_id,omitempty"`
	ReaderCount int    `json:"reader_count,omitempty"`
}

// Adapter talks to the external media gateway.
type Adapter struct {
	cfg  Config
	http *http.Client
}

// New builds an adapter. An empty MediaAPI means "not configured".
func New(cfg Config) *Adapter {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	cfg.MediaAPI = strings.TrimRight(strings.TrimSpace(cfg.MediaAPI), "/")
	cfg.RTSPBase = strings.TrimRight(strings.TrimSpace(cfg.RTSPBase), "/")
	return &Adapter{cfg: cfg, http: &http.Client{Timeout: cfg.Timeout}}
}

// Available reports whether a media gateway API is configured.
func (a *Adapter) Available() bool { return a != nil && a.cfg.MediaAPI != "" }

// MediaAPI returns the configured gateway base URL.
func (a *Adapter) MediaAPI() string { return a.cfg.MediaAPI }

type rawMedia struct {
	App         string `json:"app"`
	Stream      string `json:"stream"`
	Schema      string `json:"schema"`
	URL         string `json:"url"`
	ReaderCount int    `json:"readerCount"`
}

type mediaListResponse struct {
	Code int        `json:"code"`
	Msg  string     `json:"msg"`
	Data []rawMedia `json:"data"`
}

// ListStreams fetches the gateway's media list and normalises it into streams
// with RTSP URLs. Items are deduplicated by (app, stream) — an RTSP entry wins
// over other schemas for the same pair — and sorted for deterministic output.
func (a *Adapter) ListStreams(ctx context.Context) ([]Stream, error) {
	if !a.Available() {
		return nil, errors.New("gb28181 media gateway is not configured (set GB28181_MEDIA_API)")
	}
	endpoint := a.cfg.MediaAPI + "/index/api/getMediaList"
	if a.cfg.Secret != "" {
		endpoint += "?secret=" + url.QueryEscape(a.cfg.Secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := a.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("media gateway unreachable: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("media gateway returned HTTP %d", resp.StatusCode)
	}
	var parsed mediaListResponse
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("media gateway returned invalid JSON: %w", err)
	}
	if parsed.Code != 0 {
		message := strings.TrimSpace(parsed.Msg)
		if message == "" {
			message = "unknown error"
		}
		return nil, fmt.Errorf("media gateway error %d: %s", parsed.Code, message)
	}

	byKey := make(map[string]Stream, len(parsed.Data))
	for _, item := range parsed.Data {
		app := strings.TrimSpace(item.App)
		name := strings.TrimSpace(item.Stream)
		if app == "" || name == "" {
			continue
		}
		key := app + "\x00" + name
		existing, seen := byKey[key]
		if seen && existing.Schema == "rtsp" && item.Schema != "rtsp" {
			continue
		}
		stream := Stream{
			App: app, Stream: name, Schema: strings.TrimSpace(item.Schema),
			ReaderCount: item.ReaderCount,
		}
		stream.DeviceID, stream.ChannelID = parseIDs(name)
		stream.RTSPURL = a.rtspURL(item, app, name)
		if seen && existing.ReaderCount > stream.ReaderCount {
			stream.ReaderCount = existing.ReaderCount
		}
		byKey[key] = stream
	}
	out := make([]Stream, 0, len(byKey))
	for _, stream := range byKey {
		out = append(out, stream)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].App == out[j].App {
			return out[i].Stream < out[j].Stream
		}
		return out[i].App < out[j].App
	})
	return out, nil
}

// rtspURL picks the RTSP URL for a media item: an absolute URL from the gateway
// wins; otherwise the configured RTSP base plus /<app>/<stream> is used.
func (a *Adapter) rtspURL(item rawMedia, app, name string) string {
	if raw := strings.TrimSpace(item.URL); strings.HasPrefix(raw, "rtsp://") || strings.HasPrefix(raw, "rtsps://") {
		return raw
	}
	if a.cfg.RTSPBase == "" {
		return ""
	}
	return a.cfg.RTSPBase + "/" + url.PathEscape(app) + "/" + url.PathEscape(name)
}

// StreamFor returns one stream by (app, stream), validating it exists at the gateway.
func (a *Adapter) StreamFor(ctx context.Context, app, stream string) (Stream, error) {
	streams, err := a.ListStreams(ctx)
	if err != nil {
		return Stream{}, err
	}
	for _, candidate := range streams {
		if candidate.App == app && candidate.Stream == stream {
			if candidate.RTSPURL == "" {
				return Stream{}, errors.New("gb28181 rtsp base is not configured (set GB28181_RTSP_BASE)")
			}
			return candidate, nil
		}
	}
	return Stream{}, ErrNotFound
}

var (
	reDeviceChannel = regexp.MustCompile(`^(\d{20})_(\d{20})(?:_|$)`)
	reDeviceOnly    = regexp.MustCompile(`^(\d{20})(?:_|$)`)
)

// parseIDs extracts GB28181 device/channel IDs from a stream name.
// Common forms: "<device>_<channel>" and "<device>_<channel>_<extra>".
func parseIDs(stream string) (deviceID, channelID string) {
	if match := reDeviceChannel.FindStringSubmatch(stream); len(match) == 3 {
		return match[1], match[2]
	}
	if match := reDeviceOnly.FindStringSubmatch(stream); len(match) == 2 {
		return match[1], match[1]
	}
	return "", ""
}
