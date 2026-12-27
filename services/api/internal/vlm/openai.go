package vlm

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// OpenAIConfig configures an OpenAI-compatible /chat/completions endpoint.
type OpenAIConfig struct {
	BaseURL     string
	APIKey      string
	Model       string
	Timeout     time.Duration
	MaxTokens   int
	Temperature float64
}

// OpenAI calls any OpenAI-compatible chat completions endpoint (OpenAI, Qwen-VL
// gateways, vLLM, Ollama /v1, …). It supports image_url data URLs for vision.
type OpenAI struct {
	cfg    OpenAIConfig
	client *http.Client
}

// NewOpenAI builds the adapter with sane defaults.
func NewOpenAI(cfg OpenAIConfig) *OpenAI {
	cfg.BaseURL = strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if cfg.Timeout <= 0 {
		cfg.Timeout = 30 * time.Second
	}
	if cfg.MaxTokens <= 0 {
		cfg.MaxTokens = 600
	}
	if cfg.Temperature < 0 {
		cfg.Temperature = 0
	}
	if cfg.Temperature == 0 {
		cfg.Temperature = 0.2
	}
	return &OpenAI{cfg: cfg, client: &http.Client{Timeout: cfg.Timeout}}
}

// Info implements Provider.
func (o *OpenAI) Info() Info {
	return Info{
		Name: "openai", Mode: "openai", Model: o.cfg.Model, BaseURL: o.cfg.BaseURL,
		APIKeyConfigured: strings.TrimSpace(o.cfg.APIKey) != "", Mock: false,
		Capabilities: append([]string(nil), capabilities...),
	}
}

func (o *OpenAI) endpoint() string { return o.cfg.BaseURL + "/chat/completions" }

// chat sends one chat completion request and returns the assistant text content.
func (o *OpenAI) chat(ctx context.Context, system, userText string, image []byte, imageContentType string) (string, int64, error) {
	start := time.Now()
	var userContent any = userText
	if len(image) > 0 {
		contentType := imageContentType
		if contentType == "" {
			contentType = "image/jpeg"
		}
		dataURL := "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(image)
		userContent = []map[string]any{
			{"type": "text", "text": userText},
			{"type": "image_url", "image_url": map[string]string{"url": dataURL}},
		}
	}
	body := map[string]any{
		"model": o.cfg.Model,
		"messages": []map[string]any{
			{"role": "system", "content": system},
			{"role": "user", "content": userContent},
		},
		"temperature": o.cfg.Temperature,
		"max_tokens":  o.cfg.MaxTokens,
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return "", 0, fmt.Errorf("encode VLM request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint(), bytes.NewReader(encoded))
	if err != nil {
		return "", 0, fmt.Errorf("build VLM request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key := strings.TrimSpace(o.cfg.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return "", time.Since(start).Milliseconds(), fmt.Errorf("VLM 请求失败: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	latency := time.Since(start).Milliseconds()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", latency, fmt.Errorf("VLM 返回 HTTP %d: %s", resp.StatusCode, truncate(strings.TrimSpace(string(raw)), 240))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Error *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return "", latency, fmt.Errorf("VLM 响应不是有效 JSON: %w", err)
	}
	if parsed.Error != nil && parsed.Error.Message != "" {
		return "", latency, fmt.Errorf("VLM 返回错误: %s", truncate(parsed.Error.Message, 200))
	}
	if len(parsed.Choices) == 0 {
		return "", latency, fmt.Errorf("VLM 响应缺少 choices")
	}
	content := extractMessageContent(parsed.Choices[0].Message.Content)
	if strings.TrimSpace(content) == "" {
		return "", latency, fmt.Errorf("VLM 响应内容为空")
	}
	return content, latency, nil
}

// extractMessageContent accepts both string and [{type:"text",text:"…"}] content.
func extractMessageContent(raw json.RawMessage) string {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &parts); err == nil {
		var builder strings.Builder
		for _, part := range parts {
			if part.Text != "" {
				builder.WriteString(part.Text)
			}
		}
		return builder.String()
	}
	return strings.Trim(string(raw), `"`)
}

// extractJSONObject strips markdown fences and extracts the first JSON object.
func extractJSONObject(content string) string {
	text := strings.TrimSpace(content)
	text = strings.TrimPrefix(text, "```json")
	text = strings.TrimPrefix(text, "```JSON")
	text = strings.TrimPrefix(text, "```")
	text = strings.TrimSuffix(text, "```")
	text = strings.TrimSpace(text)
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start >= 0 && end > start {
		return text[start : end+1]
	}
	return text
}

const reviewSystemPrompt = `你是数字孪生安防平台的事件复核助手。根据事件元数据和可选的事件快照截图，判断该告警：
- confirm：画面/证据支持真实事件；
- false_positive：疑似误报/虚警（如树影、反光、空场景误检）；
- uncertain：证据不足或画面不清晰，需要人工复核。
只输出一个 JSON 对象，不要 markdown 代码块，不要额外文字：
{"verdict":"confirm|false_positive|uncertain","confidence":0.0,"description":"一句话中文描述画面/事件","reason":"判断依据","suggested_action":"建议处置","tags":["标签"]}
confidence 为 0–1。不要修改事件状态；你的结论仅作为人工复核参考。`

// Review implements Provider using the vision chat completions endpoint.
func (o *OpenAI) Review(ctx context.Context, req ReviewRequest) (ReviewResult, error) {
	attrs, _ := json.Marshal(req.Attributes)
	if len(attrs) == 0 || string(attrs) == "null" {
		attrs = []byte("{}")
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "事件元数据：\n- 事件ID：%s\n- 事件类型：%s\n- 等级：%s\n- 状态：%s\n- 上报置信度：%.2f\n- 相机：%s（%s）\n- 发生时间：%s（服务器本地时间）\n- 属性：%s\n",
		req.EventID, req.EventType, req.Severity, req.Status, req.Confidence, req.CameraCode, req.CameraName,
		req.OccurredAt.In(time.Local).Format("2006-01-02 15:04:05"), string(attrs))
	if len(req.Image) > 0 {
		fmt.Fprintf(&builder, "已附加事件快照（%d×%d，%s），请结合画面判断。\n", req.SnapshotWidth, req.SnapshotHeight, req.ImageContentType)
	} else {
		builder.WriteString("没有事件快照，只能基于元数据给出保守判断；证据不足时请返回 uncertain。\n")
	}
	content, latency, err := o.chat(ctx, reviewSystemPrompt, builder.String(), req.Image, req.ImageContentType)
	if err != nil {
		return ReviewResult{}, err
	}
	var result ReviewResult
	if err := json.Unmarshal([]byte(extractJSONObject(content)), &result); err != nil {
		return ReviewResult{}, fmt.Errorf("VLM 复核结果不是有效 JSON: %w (%.120s)", err, content)
	}
	sanitizeReview(&result, len(req.Image) > 0)
	result.Raw = truncate(content, 2000)
	result.LatencyMS = latency
	return result, nil
}

const intentSystemPrompt = `你是数字孪生安防平台的自然语言检索意图解析器。把用户的中文/英文查询解析成结构化检索条件。
只输出一个 JSON 对象，不要 markdown 代码块，不要额外文字：
{"type":"person|vehicle|intrusion|smoke|no_helmet|other|","severity":"info|warn|critical|","status":"new|acked|closed|false_positive|review|","camera_id":"","camera_code":"","attrs":{"键":"值"},"q":"","from":"","to":"","sort":"occurred_desc|occurred_asc|","explanation":"一句话解释"}
规则：
- 未提及的字段用空字符串/空对象；不要猜测。
- 相对时间（最近N分钟/小时/天、今天、昨天、近7天）换算为带时区的 RFC3339；"to" 为空表示不限制结束时间。
- 相机只能从下面给出的可选相机中选择（camera_id + camera_code 同时给出）；找不到就留空。
- attrs 只放用户明确提到的属性键值（如 color=red、plate=京A12345），键用小写英文；颜色用 red/blue/yellow/green/gray/white/black。
- 无法归入结构化字段的关键词放到 q。
- 当前时间、时区与可选相机由用户消息给出。`

// ParseSearchIntent implements Provider using the chat completions endpoint.
func (o *OpenAI) ParseSearchIntent(ctx context.Context, req IntentRequest) (SearchIntent, error) {
	now := req.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	local := now.In(time.Local)
	cameras, _ := json.Marshal(req.Cameras)
	if len(cameras) == 0 || string(cameras) == "null" {
		cameras = []byte("[]")
	}
	var builder strings.Builder
	fmt.Fprintf(&builder, "当前时间：%s（RFC3339 UTC）；服务器本地时间：%s；时区：%s。\n可选相机：%s\n用户查询：%s\n",
		now.UTC().Format(time.RFC3339), local.Format("2006-01-02 15:04:05"), local.Format("MST"), string(cameras), req.Query)
	content, _, err := o.chat(ctx, intentSystemPrompt, builder.String(), nil, "")
	if err != nil {
		return SearchIntent{}, err
	}
	var raw struct {
		Type        string         `json:"type"`
		Severity    string         `json:"severity"`
		Status      string         `json:"status"`
		CameraID    string         `json:"camera_id"`
		CameraCode  string         `json:"camera_code"`
		Attrs       map[string]any `json:"attrs"`
		Query       string         `json:"q"`
		From        string         `json:"from"`
		To          string         `json:"to"`
		Sort        string         `json:"sort"`
		Explanation string         `json:"explanation"`
	}
	if err := json.Unmarshal([]byte(extractJSONObject(content)), &raw); err != nil {
		return SearchIntent{}, fmt.Errorf("VLM 意图结果不是有效 JSON: %w (%.120s)", err, content)
	}
	intent := SearchIntent{
		Type: raw.Type, Severity: raw.Severity, Status: raw.Status,
		CameraID: raw.CameraID, CameraCode: raw.CameraCode, Query: raw.Query,
		From: raw.From, To: raw.To, Sort: raw.Sort, Explanation: raw.Explanation,
	}
	if len(raw.Attrs) > 0 {
		intent.Attrs = make(map[string]string, len(raw.Attrs))
		for key, value := range raw.Attrs {
			switch typed := value.(type) {
			case string:
				intent.Attrs[key] = typed
			case float64:
				intent.Attrs[key] = fmt.Sprintf("%v", typed)
			case bool:
				intent.Attrs[key] = fmt.Sprintf("%v", typed)
			}
		}
	}
	if strings.TrimSpace(intent.Explanation) == "" {
		intent.Explanation = "OpenAI-compatible 意图解析"
	}
	SanitizeIntent(&intent, req.Cameras)
	return intent, nil
}
