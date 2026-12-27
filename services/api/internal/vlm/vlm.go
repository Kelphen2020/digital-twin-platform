// Package vlm implements pluggable vision-language review and natural-language
// search intent parsing for P67.0.
//
// Providers:
//   - OpenAI-compatible chat/completions client (VLM_BASE_URL / VLM_API_KEY /
//     VLM_MODEL) for real vision models (GPT-4o, Qwen-VL, local vLLM/Ollama etc.);
//   - Mock provider (deterministic heuristics, no external key) used by default
//     when no endpoint is configured so demos and CI work offline.
package vlm

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Info describes the active provider (returned by GET /api/ai/status).
type Info struct {
	Name             string   `json:"name"`
	Mode             string   `json:"mode"` // mock | openai
	Model            string   `json:"model"`
	BaseURL          string   `json:"base_url,omitempty"`
	APIKeyConfigured bool     `json:"api_key_configured"`
	Mock             bool     `json:"mock"`
	Capabilities     []string `json:"capabilities"`
}

// CameraRef is the camera context passed to intent parsing.
type CameraRef struct {
	ID     string `json:"id"`
	Code   string `json:"code"`
	Name   string `json:"name"`
	AreaID string `json:"area_id,omitempty"`
}

// ReviewRequest is the input for one event review.
type ReviewRequest struct {
	EventID          string         `json:"event_id"`
	EventType        string         `json:"event_type"`
	Severity         string         `json:"severity"`
	Status           string         `json:"status"`
	Confidence       float64        `json:"confidence"`
	CameraCode       string         `json:"camera_code"`
	CameraName       string         `json:"camera_name"`
	OccurredAt       time.Time      `json:"occurred_at"`
	Attributes       map[string]any `json:"attributes,omitempty"`
	Image            []byte         `json:"-"`
	ImageContentType string         `json:"-"`
	SnapshotWidth    int            `json:"-"`
	SnapshotHeight   int            `json:"-"`
}

// ReviewResult is the structured outcome of an event review.
type ReviewResult struct {
	Verdict         string   `json:"verdict"` // confirm | false_positive | uncertain
	Confidence      float64  `json:"confidence"`
	Description     string   `json:"description"`
	Reason          string   `json:"reason"`
	SuggestedAction string   `json:"suggested_action"`
	Tags            []string `json:"tags"`
	UsedImage       bool     `json:"used_image"`
	LatencyMS       int64    `json:"latency_ms"`
	Raw             string   `json:"-"`
}

// IntentRequest is the input for natural-language search intent parsing.
type IntentRequest struct {
	Query   string      `json:"query"`
	Now     time.Time   `json:"now"`
	Cameras []CameraRef `json:"cameras,omitempty"`
}

// SearchIntent is the normalized structured search intent.
type SearchIntent struct {
	Type        string            `json:"type,omitempty"`
	Severity    string            `json:"severity,omitempty"`
	Status      string            `json:"status,omitempty"`
	CameraID    string            `json:"camera_id,omitempty"`
	CameraCode  string            `json:"camera_code,omitempty"`
	Attrs       map[string]string `json:"attrs,omitempty"`
	Query       string            `json:"q,omitempty"`
	From        string            `json:"from,omitempty"`
	To          string            `json:"to,omitempty"`
	Sort        string            `json:"sort,omitempty"`
	Explanation string            `json:"explanation,omitempty"`
}

// Provider is implemented by the mock and OpenAI-compatible adapters.
type Provider interface {
	Info() Info
	Review(ctx context.Context, req ReviewRequest) (ReviewResult, error)
	ParseSearchIntent(ctx context.Context, req IntentRequest) (SearchIntent, error)
}

// Select chooses a provider from configuration. auto/empty → OpenAI-compatible
// when base URL + model are both configured, otherwise mock. Explicit openai
// requires both values.
func Select(providerName, baseURL, apiKey, model string, timeout time.Duration, maxTokens int, temperature float64) (Provider, error) {
	name := strings.ToLower(strings.TrimSpace(providerName))
	baseURL = strings.TrimSpace(baseURL)
	model = strings.TrimSpace(model)
	switch name {
	case "mock":
		return NewMock(), nil
	case "openai", "openai-compatible", "vlm":
		if baseURL == "" || model == "" {
			return nil, fmt.Errorf("VLM_PROVIDER=%s requires VLM_BASE_URL and VLM_MODEL", name)
		}
		return NewOpenAI(OpenAIConfig{BaseURL: baseURL, APIKey: apiKey, Model: model, Timeout: timeout, MaxTokens: maxTokens, Temperature: temperature}), nil
	case "", "auto":
		if baseURL != "" && model != "" {
			return NewOpenAI(OpenAIConfig{BaseURL: baseURL, APIKey: apiKey, Model: model, Timeout: timeout, MaxTokens: maxTokens, Temperature: temperature}), nil
		}
		return NewMock(), nil
	default:
		return nil, fmt.Errorf("unknown VLM_PROVIDER %q (use auto, mock or openai)", providerName)
	}
}

var capabilities = []string{"event_review", "search_intent"}

// ---- shared sanitization ---------------------------------------------------

func validReviewVerdict(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "confirm", "false_positive", "uncertain":
		return true
	}
	return false
}

func sanitizeReview(res *ReviewResult, usedImage bool) {
	res.Verdict = strings.ToLower(strings.TrimSpace(res.Verdict))
	if !validReviewVerdict(res.Verdict) {
		res.Verdict = "uncertain"
	}
	if res.Confidence < 0 {
		res.Confidence = 0
	}
	if res.Confidence > 1 {
		res.Confidence = 1
	}
	res.Description = truncate(strings.TrimSpace(res.Description), 600)
	res.Reason = truncate(strings.TrimSpace(res.Reason), 600)
	res.SuggestedAction = truncate(strings.TrimSpace(res.SuggestedAction), 200)
	if res.SuggestedAction == "" {
		res.SuggestedAction = defaultAction(res.Verdict)
	}
	clean := make([]string, 0, len(res.Tags))
	seen := map[string]bool{}
	for _, tag := range res.Tags {
		tag = truncate(strings.TrimSpace(tag), 40)
		if tag == "" || seen[tag] {
			continue
		}
		seen[tag] = true
		clean = append(clean, tag)
		if len(clean) >= 10 {
			break
		}
	}
	if clean == nil {
		clean = []string{}
	}
	res.Tags = clean
	res.UsedImage = usedImage
}

func defaultAction(verdict string) string {
	switch verdict {
	case "confirm":
		return "确认事件并按预案派单处置"
	case "false_positive":
		return "人工复核后标记误报并回流样本"
	default:
		return "人工复核（可补拍快照或调取录像）"
	}
}

const (
	validTypes      = "person,vehicle,intrusion,smoke,no_helmet,other"
	validSeverities = "info,warn,critical"
	validStatuses   = "new,acked,closed,false_positive,review"
)

func validIntentType(value string) bool {
	return containsCSV(validTypes, value)
}

func validIntentSeverity(value string) bool {
	return containsCSV(validSeverities, value)
}

func validIntentStatus(value string) bool {
	return containsCSV(validStatuses, value)
}

func containsCSV(csv, value string) bool {
	for _, item := range strings.Split(csv, ",") {
		if item == value {
			return true
		}
	}
	return false
}

// parseFlexibleTime accepts RFC3339, RFC3339Nano and common local layouts.
func parseFlexibleTime(value string) (time.Time, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05", "2006-01-02 15:04:05", "2006-01-02T15:04", "2006-01-02"} {
		if parsed, err := time.ParseInLocation(layout, value, time.Local); err == nil {
			return parsed.UTC(), true
		}
	}
	return time.Time{}, false
}

// SanitizeIntent validates/repairs a model-produced intent against the allowed
// enums and the visible camera list. Invalid fields are cleared rather than
// failing the whole request.
func SanitizeIntent(intent *SearchIntent, cameras []CameraRef) {
	intent.Type = strings.ToLower(strings.TrimSpace(intent.Type))
	if !validIntentType(intent.Type) {
		intent.Type = ""
	}
	intent.Severity = strings.ToLower(strings.TrimSpace(intent.Severity))
	if !validIntentSeverity(intent.Severity) {
		intent.Severity = ""
	}
	intent.Status = strings.ToLower(strings.TrimSpace(intent.Status))
	if !validIntentStatus(intent.Status) {
		intent.Status = ""
	}
	intent.Query = truncate(strings.TrimSpace(intent.Query), 200)
	intent.Sort = strings.ToLower(strings.TrimSpace(intent.Sort))
	if intent.Sort != "occurred_desc" && intent.Sort != "occurred_asc" {
		intent.Sort = ""
	}
	intent.Explanation = truncate(strings.TrimSpace(intent.Explanation), 500)

	// Camera: resolve by id first, then by code; drop anything not visible.
	camByID := map[string]CameraRef{}
	camByCode := map[string]CameraRef{}
	for _, cam := range cameras {
		camByID[cam.ID] = cam
		if cam.Code != "" {
			camByCode[strings.ToLower(cam.Code)] = cam
		}
	}
	var resolved *CameraRef
	if intent.CameraID != "" {
		if cam, ok := camByID[intent.CameraID]; ok {
			resolved = &cam
		}
	}
	if resolved == nil && intent.CameraCode != "" {
		if cam, ok := camByCode[strings.ToLower(intent.CameraCode)]; ok {
			resolved = &cam
		}
	}
	if resolved == nil && intent.CameraID != "" {
		// allow a model to put a code into camera_id
		if cam, ok := camByCode[strings.ToLower(intent.CameraID)]; ok {
			resolved = &cam
		}
	}
	if resolved != nil {
		intent.CameraID = resolved.ID
		intent.CameraCode = resolved.Code
	} else {
		intent.CameraID = ""
		intent.CameraCode = ""
	}

	// Attrs: bound count and length.
	if len(intent.Attrs) > 0 {
		clean := make(map[string]string, len(intent.Attrs))
		for key, value := range intent.Attrs {
			key = truncate(strings.ToLower(strings.TrimSpace(key)), 40)
			value = truncate(strings.TrimSpace(value), 80)
			if key == "" || value == "" || len(clean) >= 12 {
				continue
			}
			clean[key] = value
		}
		if len(clean) == 0 {
			clean = nil
		}
		intent.Attrs = clean
	} else {
		intent.Attrs = nil
	}

	// Time range: accept only parseable instants; swap if reversed.
	from, fromOK := parseFlexibleTime(intent.From)
	to, toOK := parseFlexibleTime(intent.To)
	if !fromOK {
		intent.From = ""
	}
	if !toOK {
		intent.To = ""
	}
	if fromOK && toOK && from.After(to) {
		from, to = to, from
	}
	if fromOK {
		intent.From = from.UTC().Format(time.RFC3339)
	}
	if toOK {
		intent.To = to.UTC().Format(time.RFC3339)
	}
}

func truncate(value string, max int) string {
	runes := []rune(value)
	if len(runes) <= max {
		return value
	}
	return string(runes[:max])
}

// attrString extracts a string attribute value.
func attrString(attrs map[string]any, key string) string {
	if attrs == nil {
		return ""
	}
	if value, ok := attrs[key]; ok {
		if text, ok := value.(string); ok {
			return strings.TrimSpace(text)
		}
		return fmt.Sprint(value)
	}
	return ""
}
