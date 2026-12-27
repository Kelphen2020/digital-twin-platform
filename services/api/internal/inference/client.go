// Package inference probes an external HTTP inference provider (P57.0).
//
// The provider contract is deliberately small: GET <endpoint>/health returns a
// JSON body describing the running detector (status/service/version/backend/
// model/cameras). The bundled Python service (services/inference) implements it,
// and any Triton/KServe gateway wrapper or custom model server can implement the
// same health shape to be surfaced in the platform UI.
package inference

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"
)

// Health is the probe result shown by GET /api/inference/status.
type Health struct {
	Reachable bool      `json:"reachable"`
	Endpoint  string    `json:"endpoint"`
	Status    string    `json:"status,omitempty"`
	Service   string    `json:"service,omitempty"`
	Version   string    `json:"version,omitempty"`
	Backend   string    `json:"backend,omitempty"`
	Model     string    `json:"model,omitempty"`
	Cameras   []string  `json:"cameras,omitempty"`
	LatencyMS int64     `json:"latency_ms"`
	Error     string    `json:"error,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
}

// Client probes one provider endpoint.
type Client struct {
	endpoint string
	token    string
	timeout  time.Duration
	http     *http.Client
}

// NewClient builds a provider client. Empty endpoint means "not configured".
func NewClient(endpoint, token string, timeout time.Duration) *Client {
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	return &Client{
		endpoint: strings.TrimRight(strings.TrimSpace(endpoint), "/"),
		token:    token,
		timeout:  timeout,
		http:     &http.Client{Timeout: timeout},
	}
}

// Configured reports whether a provider endpoint is set.
func (c *Client) Configured() bool { return c != nil && c.endpoint != "" }

// Endpoint returns the configured base URL.
func (c *Client) Endpoint() string {
	if c == nil {
		return ""
	}
	return c.endpoint
}

// healthURL appends /health unless the configured endpoint already points at it.
func (c *Client) healthURL() string {
	if strings.HasSuffix(c.endpoint, "/health") {
		return c.endpoint
	}
	return c.endpoint + "/health"
}

// Health performs one health probe. It never panics and always returns a Health
// value: network/HTTP/JSON failures are reported as Reachable=false + Error.
func (c *Client) Health(ctx context.Context) Health {
	start := time.Now()
	result := Health{}
	if c == nil || c.endpoint == "" {
		result.Error = "inference provider is not configured (set INFERENCE_PROVIDER_URL)"
		result.CheckedAt = time.Now().UTC()
		return result
	}
	result.Endpoint = c.endpoint
	probeCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, c.healthURL(), nil)
	if err != nil {
		result.Error = err.Error()
		result.CheckedAt = time.Now().UTC()
		return result
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.http.Do(req)
	elapsed := time.Since(start).Milliseconds()
	if err != nil {
		result.Error = err.Error()
		result.LatencyMS = elapsed
		result.CheckedAt = time.Now().UTC()
		return result
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		result.Error = err.Error()
		result.LatencyMS = elapsed
		result.CheckedAt = time.Now().UTC()
		return result
	}
	if resp.StatusCode != http.StatusOK {
		result.Error = "provider returned HTTP " + http.StatusText(resp.StatusCode)
		result.LatencyMS = elapsed
		result.CheckedAt = time.Now().UTC()
		return result
	}
	var parsed struct {
		Status  string   `json:"status"`
		Service string   `json:"service"`
		Version string   `json:"version"`
		Backend string   `json:"backend"`
		Model   string   `json:"model"`
		Cameras []string `json:"cameras"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		result.Error = "provider returned invalid JSON: " + err.Error()
		result.LatencyMS = elapsed
		result.CheckedAt = time.Now().UTC()
		return result
	}
	result.Reachable = true
	result.Status = parsed.Status
	result.Service = parsed.Service
	result.Version = parsed.Version
	result.Backend = parsed.Backend
	result.Model = parsed.Model
	result.Cameras = parsed.Cameras
	result.LatencyMS = elapsed
	result.CheckedAt = time.Now().UTC()
	return result
}
