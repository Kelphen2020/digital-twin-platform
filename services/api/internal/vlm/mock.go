package vlm

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Mock is a deterministic, dependency-free provider used when no external VLM
// endpoint is configured (and for CI/offline tests). It never performs real
// vision inference: reviews are rule-based on event metadata/confidence and
// intent parsing uses Chinese/English keyword rules.
type Mock struct{}

// NewMock returns the built-in mock provider.
func NewMock() *Mock { return &Mock{} }

// Info implements Provider.
func (m *Mock) Info() Info {
	return Info{
		Name: "mock", Mode: "mock", Model: "mock-heuristic-v1", Mock: true,
		APIKeyConfigured: false, Capabilities: append([]string(nil), capabilities...),
	}
}

var eventTypeLabels = map[string]string{
	"person": "人员", "vehicle": "车辆", "intrusion": "入侵", "smoke": "烟雾",
	"no_helmet": "未戴安全帽", "other": "其他",
}

func typeLabel(eventType string) string {
	if label, ok := eventTypeLabels[eventType]; ok {
		return label
	}
	return eventType
}

// Review implements Provider with deterministic rules:
//  1. attributes.mock_verdict (confirm|false_positive|uncertain) overrides;
//  2. status=false_positive → false_positive;
//  3. confidence < 0.60 → uncertain;
//  4. severity=critical or confidence >= 0.85 → confirm;
//  5. otherwise uncertain.
func (m *Mock) Review(_ context.Context, req ReviewRequest) (ReviewResult, error) {
	start := time.Now()
	override := strings.ToLower(strings.TrimSpace(attrString(req.Attributes, "mock_verdict")))
	verdict := ""
	reason := ""
	switch override {
	case "confirm", "false_positive", "uncertain":
		verdict = override
		reason = "mock 规则：属性 mock_verdict=" + override + " 覆盖判定"
	}
	if verdict == "" {
		switch {
		case req.Status == "false_positive":
			verdict = "false_positive"
			reason = "mock 规则：事件已被人工标记为误报（status=false_positive）"
		case req.Confidence < 0.60:
			verdict = "uncertain"
			reason = fmt.Sprintf("mock 规则：置信度 %.2f < 0.60，证据不足建议人工复核", req.Confidence)
		case req.Severity == "critical" || req.Confidence >= 0.85:
			verdict = "confirm"
			reason = fmt.Sprintf("mock 规则：%s且置信度 %.2f，建议确认", map[bool]string{true: "等级为严重（critical）", false: "置信度 ≥ 0.85"}[req.Severity == "critical"], req.Confidence)
		default:
			verdict = "uncertain"
			reason = fmt.Sprintf("mock 规则：置信度 %.2f 处于中等区间（0.60–0.85）且非严重事件，建议人工复核", req.Confidence)
		}
	}

	confidence := 0.5
	switch verdict {
	case "confirm":
		confidence = 0.62 + 0.36*req.Confidence
		if req.Severity == "critical" {
			confidence += 0.04
		}
	case "false_positive":
		confidence = 0.80
		if override == "false_positive" {
			confidence = 0.90
		}
	case "uncertain":
		confidence = 0.50
	}
	if confidence > 0.98 {
		confidence = 0.98
	}
	confidence = float64(int(confidence*100+0.5)) / 100

	usedImage := len(req.Image) > 0
	description := fmt.Sprintf("mock 复核：%s事件（%s · %s），上报置信度 %.0f%%，严重等级 %s，发生于 %s。",
		typeLabel(req.EventType), req.CameraCode, req.CameraName, req.Confidence*100, req.Severity,
		req.OccurredAt.In(time.Local).Format("2006-01-02 15:04:05"))
	if usedImage {
		description += fmt.Sprintf(" 已附加事件快照（%d×%d，%s）。", req.SnapshotWidth, req.SnapshotHeight, req.ImageContentType)
	} else {
		description += " 未提供事件快照，仅基于事件元数据与规则。"
	}
	if hint := attrString(req.Attributes, "mock_note"); hint != "" {
		description += " 线索：" + truncate(hint, 120)
	}
	tags := []string{"mock", req.EventType, req.Severity}
	if usedImage {
		tags = append(tags, "with_snapshot")
	}
	if override != "" {
		tags = append(tags, "override")
	}
	result := ReviewResult{
		Verdict: verdict, Confidence: confidence, Description: description, Reason: reason,
		SuggestedAction: defaultAction(verdict), Tags: tags, UsedImage: usedImage,
		LatencyMS: time.Since(start).Milliseconds(),
	}
	return result, nil
}

// ---- mock natural-language intent parser ----------------------------------

var (
	reLastNum   = regexp.MustCompile(`(?i)(?:最近|近|过去|last)\s*(\d+)\s*(分钟|分|min(?:ute)?s?|小时|时|hours?|hrs?|h|天|日|days?|d)`)
	reCamCode   = regexp.MustCompile(`(?i)cam-\d+`)
	reQ         = regexp.MustCompile(`["“]([^"”]+)["”]`)
	reAttrKV    = regexp.MustCompile(`(?i)attr\.([a-z0-9_]+)\s*[=：:]\s*([^\s，,;；]+)`)
	reGenericKV = regexp.MustCompile(`([\p{Han}A-Za-z_][\p{Han}A-Za-z0-9_]*)\s*[=：:]\s*([^\s，,;；]+)`)
	rePlate     = regexp.MustCompile(`(?i)(?:车牌号?|plate)\s*[=：:]?\s*([A-Za-z0-9\p{Han}]+)`)
	reColor     = regexp.MustCompile(`(?i)(红色|红|red|蓝色|蓝|blue|黄色|黄|yellow|绿色|绿|green|灰色|灰|gr[ae]y|白色|白|white|黑色|黑|black)`)
)

var colorMap = map[string]string{
	"红色": "red", "红": "red", "red": "red",
	"蓝色": "blue", "蓝": "blue", "blue": "blue",
	"黄色": "yellow", "黄": "yellow", "yellow": "yellow",
	"绿色": "green", "绿": "green", "green": "green",
	"灰色": "gray", "灰": "gray", "gray": "gray", "grey": "gray",
	"白色": "white", "白": "white", "white": "white",
	"黑色": "black", "黑": "black", "black": "black",
}

var attrKeyAliases = map[string]string{
	"颜色": "color", "color": "color", "colour": "color",
	"车牌": "plate", "车牌号": "plate", "plate": "plate",
	"品牌": "brand", "brand": "brand", "类型": "vehicle_type", "vehicle_type": "vehicle_type",
	"区域": "zone", "zone": "zone", "朝向": "direction", "direction": "direction",
}

func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}

func startOfLocalDay(at time.Time) time.Time {
	local := at.In(time.Local)
	return time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)
}

// ParseSearchIntent implements Provider with rule-based extraction of Chinese/
// English search phrases: event type, severity, status, camera (code or name),
// relative time windows (最近N分钟/小时/天, 今天, 昨天, 近7天), colors, plates,
// attr.key=value and quoted keywords.
func (m *Mock) ParseSearchIntent(_ context.Context, req IntentRequest) (SearchIntent, error) {
	query := strings.TrimSpace(req.Query)
	now := req.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	lower := strings.ToLower(query)
	intent := SearchIntent{Sort: "occurred_desc"}
	parts := make([]string, 0, 8)

	// Event type (longest/most specific first).
	typePatterns := []struct {
		value string
		words []string
	}{
		{"no_helmet", []string{"未戴安全帽", "没戴安全帽", "安全帽", "helmet", "no_helmet"}},
		{"smoke", []string{"烟雾", "浓烟", "烟", "smoke"}},
		{"intrusion", []string{"入侵", "闯入", "翻越", "越界", "intrusion"}},
		{"vehicle", []string{"车辆", "车", "vehicle", "car", "truck"}},
		{"person", []string{"人员", "行人", "person", "people", "人"}},
		{"other", []string{"其他", "other"}},
	}
	for _, candidate := range typePatterns {
		if containsAny(lower, candidate.words...) {
			intent.Type = candidate.value
			break
		}
	}
	if intent.Type != "" {
		parts = append(parts, "类型="+typeLabel(intent.Type))
	}

	// Severity.
	switch {
	case containsAny(lower, "严重", "紧急", "critical"):
		intent.Severity = "critical"
	case containsAny(lower, "警告", "告警", "warn", "warning"):
		intent.Severity = "warn"
	case containsAny(lower, "提示", "一般", "info"):
		intent.Severity = "info"
	}
	if intent.Severity != "" {
		parts = append(parts, "等级="+intent.Severity)
	}

	// Status.
	switch {
	case containsAny(lower, "误报", "false positive", "false_positive"):
		intent.Status = "false_positive"
	case containsAny(lower, "待复核", "复核", "review"):
		intent.Status = "review"
	case containsAny(lower, "已关闭", "关闭", "closed"):
		intent.Status = "closed"
	case containsAny(lower, "已确认", "确认", "acked", "acknowledged"):
		intent.Status = "acked"
	case containsAny(lower, "待处置", "未处理", "未确认", "new", "pending"):
		intent.Status = "new"
	}
	if intent.Status != "" {
		parts = append(parts, "状态="+intent.Status)
	}

	// Camera: explicit CAM-xxx code, else camera name/code substring.
	cameraMatched := false
	if code := reCamCode.FindString(lower); code != "" {
		for _, cam := range req.Cameras {
			if strings.EqualFold(cam.Code, code) {
				intent.CameraID, intent.CameraCode, cameraMatched = cam.ID, cam.Code, true
				break
			}
		}
		if !cameraMatched {
			intent.CameraCode = strings.ToUpper(code)
		}
	}
	if !cameraMatched {
		for _, cam := range req.Cameras {
			if cam.Name != "" && strings.Contains(query, cam.Name) {
				intent.CameraID, intent.CameraCode = cam.ID, cam.Code
				break
			}
		}
	}
	if intent.CameraCode != "" {
		parts = append(parts, "相机="+intent.CameraCode)
	}

	// Time window.
	from, to := time.Time{}, time.Time{}
	lastMatch := reLastNum.FindStringSubmatch(lower)
	switch {
	case lastMatch != nil:
		count, _ := strconv.Atoi(lastMatch[1])
		unit := lastMatch[2]
		var duration time.Duration
		switch {
		case strings.HasPrefix(unit, "分") || strings.HasPrefix(unit, "min") || unit == "m":
			duration = time.Duration(count) * time.Minute
		case strings.HasPrefix(unit, "小时") || strings.HasPrefix(unit, "时") || strings.HasPrefix(unit, "h"):
			duration = time.Duration(count) * time.Hour
		default:
			duration = time.Duration(count) * 24 * time.Hour
		}
		if duration > 0 {
			from, to = now.Add(-duration), now
		}
	case strings.Contains(lower, "昨天") || strings.Contains(lower, "yesterday"):
		today := startOfLocalDay(now)
		from = today.AddDate(0, 0, -1)
		to = today.Add(-time.Second)
	case strings.Contains(lower, "今天") || strings.Contains(lower, "today"):
		from, to = startOfLocalDay(now), now
	case containsAny(lower, "最近一周", "近一周", "近7天", "最近7天", "last week", "last 7 days"):
		from, to = now.Add(-7*24*time.Hour), now
	case strings.Contains(lower, "最近") || strings.Contains(lower, "recent"):
		from, to = now.Add(-24*time.Hour), now
	}
	if !from.IsZero() {
		intent.From = from.UTC().Format(time.RFC3339)
	}
	if !to.IsZero() {
		intent.To = to.UTC().Format(time.RFC3339)
		if !from.IsZero() {
			parts = append(parts, fmt.Sprintf("时间=%s ~ %s", from.In(time.Local).Format("01-02 15:04"), to.In(time.Local).Format("01-02 15:04")))
		}
	}

	// Attributes: attr.key=value, key=value (Chinese aliases), plates and colors.
	attrs := map[string]string{}
	if match := rePlate.FindStringSubmatch(query); match != nil && len(match) > 1 && match[1] != "" {
		attrs["plate"] = strings.TrimSpace(match[1])
	}
	for _, match := range reAttrKV.FindAllStringSubmatch(query, -1) {
		key := strings.ToLower(match[1])
		if key != "" && match[2] != "" {
			attrs[key] = strings.TrimSpace(match[2])
		}
	}
	for _, match := range reGenericKV.FindAllStringSubmatch(query, -1) {
		rawKey := strings.ToLower(match[1])
		key := rawKey
		if alias, ok := attrKeyAliases[rawKey]; ok {
			key = alias
		}
		value := strings.TrimSpace(match[2])
		if key == "color" {
			if mapped, ok := colorMap[strings.ToLower(value)]; ok {
				value = mapped
			}
		}
		if key != "" && value != "" && len(attrs) < 12 {
			if _, exists := attrs[key]; !exists {
				attrs[key] = value
			}
		}
	}
	if _, hasColor := attrs["color"]; !hasColor {
		if match := reColor.FindString(query); match != "" {
			if mapped, ok := colorMap[strings.ToLower(match)]; ok {
				attrs["color"] = mapped
			}
		}
	}
	if len(attrs) > 0 {
		intent.Attrs = attrs
		for key, value := range attrs {
			parts = append(parts, key+"="+value)
		}
	}

	// Quoted keyword → q. If nothing structured matched, use the raw query as q.
	if match := reQ.FindStringSubmatch(query); match != nil && len(match) > 1 {
		intent.Query = strings.TrimSpace(match[1])
	} else if intent.Type == "" && intent.Severity == "" && intent.Status == "" && intent.CameraID == "" && len(attrs) == 0 && intent.From == "" {
		intent.Query = query
	}
	if intent.Query != "" {
		parts = append(parts, "关键词="+intent.Query)
	}
	if len(parts) == 0 {
		intent.Explanation = "mock 规则解析：未识别到结构化条件"
	} else {
		intent.Explanation = "mock 规则解析：" + strings.Join(parts, "；")
	}
	SanitizeIntent(&intent, req.Cameras)
	return intent, nil
}
