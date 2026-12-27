package vlm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSelectProvider(t *testing.T) {
	p, err := Select("", "", "", "", 0, 0, 0)
	if err != nil || p.Info().Mode != "mock" || !p.Info().Mock {
		t.Fatalf("auto empty should select mock: %+v err=%v", p, err)
	}
	p, err = Select("auto", "http://127.0.0.1:9999/v1", "k", "vision-model", time.Second, 100, 0.1)
	if err != nil || p.Info().Mode != "openai" || p.Info().Model != "vision-model" || !p.Info().APIKeyConfigured || p.Info().Mock {
		t.Fatalf("auto with base+model should select openai: %+v err=%v", p, err)
	}
	p, err = Select("mock", "http://x/v1", "k", "m", 0, 0, 0)
	if err != nil || p.Info().Mode != "mock" {
		t.Fatalf("explicit mock should win: %+v err=%v", p, err)
	}
	if _, err := Select("openai", "", "", "m", 0, 0, 0); err == nil {
		t.Fatal("explicit openai without base URL should error")
	}
	if _, err := Select("openai", "http://x/v1", "", "", 0, 0, 0); err == nil {
		t.Fatal("explicit openai without model should error")
	}
	if _, err := Select("bogus", "", "", "", 0, 0, 0); err == nil {
		t.Fatal("unknown provider should error")
	}
	if p, err := Select("auto", "http://x/v1", "", "", 0, 0, 0); err != nil || p.Info().Mode != "mock" {
		t.Fatalf("auto with base but no model should fall back to mock: %+v err=%v", p, err)
	}
}

func TestMockReviewRules(t *testing.T) {
	mock := NewMock()
	if info := mock.Info(); info.Name != "mock" || info.Model != "mock-heuristic-v1" || !info.Mock || len(info.Capabilities) != 2 {
		t.Fatalf("mock info wrong: %+v", info)
	}
	base := ReviewRequest{
		EventID: "evt_1", EventType: "vehicle", Severity: "info", Status: "new", Confidence: 0.7,
		CameraCode: "CAM-001", CameraName: "东门入口", OccurredAt: time.Now().UTC(),
	}
	cases := []struct {
		name   string
		mutate func(*ReviewRequest)
		want   string
	}{
		{"critical-confirm", func(r *ReviewRequest) { r.Severity = "critical"; r.Confidence = 0.95 }, "confirm"},
		{"high-confidence-confirm", func(r *ReviewRequest) { r.Confidence = 0.9 }, "confirm"},
		{"low-confidence-uncertain", func(r *ReviewRequest) { r.Confidence = 0.45 }, "uncertain"},
		{"medium-non-critical-uncertain", func(r *ReviewRequest) { r.Confidence = 0.7; r.Severity = "warn" }, "uncertain"},
		{"already-false-positive", func(r *ReviewRequest) { r.Status = "false_positive"; r.Confidence = 0.95 }, "false_positive"},
		{"override-false-positive", func(r *ReviewRequest) {
			r.Attributes = map[string]any{"mock_verdict": "false_positive"}
			r.Confidence = 0.95
			r.Severity = "critical"
		}, "false_positive"},
		{"override-confirm", func(r *ReviewRequest) { r.Attributes = map[string]any{"mock_verdict": "confirm"}; r.Confidence = 0.3 }, "confirm"},
		{"override-uncertain", func(r *ReviewRequest) {
			r.Attributes = map[string]any{"mock_verdict": "uncertain"}
			r.Confidence = 0.99
		}, "uncertain"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := base
			req.Attributes = nil
			tc.mutate(&req)
			res, err := mock.Review(context.Background(), req)
			if err != nil {
				t.Fatalf("review: %v", err)
			}
			if res.Verdict != tc.want {
				t.Fatalf("verdict = %s want %s (reason=%s)", res.Verdict, tc.want, res.Reason)
			}
			if res.Confidence < 0 || res.Confidence > 1 || res.Reason == "" || res.Description == "" || res.SuggestedAction == "" || len(res.Tags) == 0 {
				t.Fatalf("review result incomplete: %+v", res)
			}
			if res.UsedImage {
				t.Fatalf("UsedImage should be false without image: %+v", res)
			}
		})
	}

	// With snapshot bytes: used_image true, description/tags mention the snapshot.
	req := base
	req.Severity = "critical"
	req.Image = []byte{0xff, 0xd8, 0xff, 0xd9}
	req.ImageContentType = "image/jpeg"
	req.SnapshotWidth, req.SnapshotHeight = 1280, 720
	req.Attributes = map[string]any{"mock_note": "画面可见浓烟"}
	res, err := mock.Review(context.Background(), req)
	if err != nil {
		t.Fatalf("review with image: %v", err)
	}
	if res.Verdict != "confirm" || !res.UsedImage || !strings.Contains(res.Description, "1280×720") || !strings.Contains(res.Description, "画面可见浓烟") {
		t.Fatalf("image review wrong: %+v", res)
	}
	if !containsString(res.Tags, "with_snapshot") {
		t.Fatalf("tags should include with_snapshot: %v", res.Tags)
	}
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func TestMockParseSearchIntent(t *testing.T) {
	nowLocal := time.Date(2026, 12, 28, 10, 0, 0, 0, time.Local)
	now := nowLocal.UTC()
	cameras := []CameraRef{
		{ID: "cam_001", Code: "CAM-001", Name: "东门入口", AreaID: "area_gate"},
		{ID: "cam_002", Code: "CAM-002", Name: "1号楼北侧", AreaID: "area_building_a"},
		{ID: "cam_006", Code: "CAM-006", Name: "主干道", AreaID: "area_road"},
	}
	mock := NewMock()
	startToday := time.Date(2026, 12, 28, 0, 0, 0, 0, time.Local)

	cases := []struct {
		name     string
		query    string
		wantType string
		wantSev  string
		wantStat string
		wantCam  string
		wantFrom string
		wantTo   string
		check    func(t *testing.T, in SearchIntent)
	}{
		{"recent-critical-vehicle", "最近2小时的严重车辆告警", "vehicle", "critical", "", "", "", "", func(t *testing.T, in SearchIntent) {
			if in.From != now.Add(-2*time.Hour).Format(time.RFC3339) || in.To != now.Format(time.RFC3339) {
				t.Fatalf("time window wrong: %s ~ %s", in.From, in.To)
			}
		}},
		{"camera-yesterday-intrusion", "CAM-002 昨天 的入侵事件", "intrusion", "", "", "cam_002", "", "", func(t *testing.T, in SearchIntent) {
			wantFrom := startToday.AddDate(0, 0, -1).UTC().Format(time.RFC3339)
			wantTo := startToday.Add(-time.Second).UTC().Format(time.RFC3339)
			if in.From != wantFrom || in.To != wantTo {
				t.Fatalf("yesterday window wrong: got %s ~ %s want %s ~ %s", in.From, in.To, wantFrom, wantTo)
			}
			if in.CameraCode != "CAM-002" {
				t.Fatalf("camera code wrong: %+v", in)
			}
		}},
		{"last7d-closed-smoke", "最近7天 已关闭 的烟雾", "smoke", "", "closed", "", "", "", func(t *testing.T, in SearchIntent) {
			if in.From != now.Add(-7*24*time.Hour).Format(time.RFC3339) {
				t.Fatalf("last7d from wrong: %s", in.From)
			}
		}},
		{"red-vehicle-attr", "红色 车辆 颜色=红色", "vehicle", "", "", "", "", "", func(t *testing.T, in SearchIntent) {
			if in.Attrs["color"] != "red" {
				t.Fatalf("attrs wrong: %+v", in.Attrs)
			}
		}},
		{"helmet-recent-hour", "安全帽 违规 最近1小时", "no_helmet", "", "", "", "", "", func(t *testing.T, in SearchIntent) {
			if in.From != now.Add(-time.Hour).Format(time.RFC3339) || in.To != now.Format(time.RFC3339) {
				t.Fatalf("1h window wrong: %s ~ %s", in.From, in.To)
			}
		}},
		{"pending-person", "待处置 的人员 事件", "person", "", "new", "", "", "", nil},
		{"camera-by-name", "东门入口 的 车辆", "vehicle", "", "", "cam_001", "", "", nil},
		{"quoted-keyword", `"京A12345" 车辆`, "vehicle", "", "", "", "", "", func(t *testing.T, in SearchIntent) {
			if in.Query != "京A12345" {
				t.Fatalf("quoted keyword q wrong: %q", in.Query)
			}
			if _, hasPlate := in.Attrs["plate"]; hasPlate {
				t.Fatalf("quoted keyword should not set plate attr: %+v", in.Attrs)
			}
		}},
		{"plate-attr", "车牌=京B12345 的车辆", "vehicle", "", "", "", "", "", func(t *testing.T, in SearchIntent) {
			if in.Attrs["plate"] != "京B12345" {
				t.Fatalf("plate attr wrong: %+v", in.Attrs)
			}
		}},
		{"english-last30", "last 30 minutes critical vehicle", "vehicle", "critical", "", "", "", "", func(t *testing.T, in SearchIntent) {
			if in.From != now.Add(-30*time.Minute).Format(time.RFC3339) {
				t.Fatalf("english time wrong: %s", in.From)
			}
		}},
		{"unstructured-keyword", "莫名其妙", "", "", "", "", "", "", func(t *testing.T, in SearchIntent) {
			if in.Query != "莫名其妙" {
				t.Fatalf("unstructured should become keyword q: %+v", in)
			}
		}},
		{"unknown-camera-dropped", "CAM-099 的 车辆", "vehicle", "", "", "", "", "", func(t *testing.T, in SearchIntent) {
			if in.CameraID != "" || in.CameraCode != "" {
				t.Fatalf("unknown camera should be dropped: %+v", in)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in, err := mock.ParseSearchIntent(context.Background(), IntentRequest{Query: tc.query, Now: now, Cameras: cameras})
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if in.Type != tc.wantType || in.Severity != tc.wantSev || in.Status != tc.wantStat || in.CameraID != tc.wantCam {
				t.Fatalf("intent mismatch: got %+v want type=%s sev=%s status=%s cam=%s", in, tc.wantType, tc.wantSev, tc.wantStat, tc.wantCam)
			}
			if in.Sort != "occurred_desc" || in.Explanation == "" {
				t.Fatalf("sort/explanation missing: %+v", in)
			}
			if tc.check != nil {
				tc.check(t, in)
			}
		})
	}
}

func TestSanitizeIntent(t *testing.T) {
	cams := []CameraRef{{ID: "cam_001", Code: "CAM-001", Name: "东门入口"}}
	in := SearchIntent{
		Type: "ALIEN", Severity: "panic", Status: "weird", Sort: "random",
		CameraCode: "cam-001", Attrs: map[string]string{"Color": " red ", "": "x", "empty": " "},
		From: "2026-12-28T12:00:00Z", To: "2026-12-28T10:00:00Z", Query: strings.Repeat("长", 300),
	}
	SanitizeIntent(&in, cams)
	if in.Type != "" || in.Severity != "" || in.Status != "" || in.Sort != "" {
		t.Fatalf("invalid enums should be cleared: %+v", in)
	}
	if in.CameraID != "cam_001" || in.CameraCode != "CAM-001" {
		t.Fatalf("camera code should resolve: %+v", in)
	}
	if in.Attrs["color"] != "red" || len(in.Attrs) != 1 {
		t.Fatalf("attrs sanitize wrong: %+v", in.Attrs)
	}
	if in.From != "2026-12-28T10:00:00Z" || in.To != "2026-12-28T12:00:00Z" {
		t.Fatalf("reversed time range should swap: %+v", in)
	}
	if len([]rune(in.Query)) != 200 {
		t.Fatalf("query should be truncated to 200 runes: %d", len([]rune(in.Query)))
	}

	bad := SearchIntent{Type: "vehicle", From: "not-a-time", To: "2026-12-28T10:00:00Z", CameraID: "cam_999", CameraCode: "CAM-999", Attrs: map[string]string{}}
	SanitizeIntent(&bad, cams)
	// An invalid From is dropped while a valid To is kept (open-ended lower bound is valid).
	if bad.From != "" || bad.To != "2026-12-28T10:00:00Z" || bad.CameraID != "" || bad.CameraCode != "" || bad.Attrs != nil {
		t.Fatalf("bad fields should be cleared / valid To kept: %+v", bad)
	}
}

// ---- OpenAI-compatible adapter tests (httptest stub) ----------------------

func TestOpenAIReviewRequestAndParse(t *testing.T) {
	var gotPath, gotAuth, gotModel string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		gotModel, _ = gotBody["model"].(string)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + "```json\\n" + `{\"verdict\":\"false_positive\",\"confidence\":0.87,\"description\":\"画面为空场景，疑似反光\",\"reason\":\"未见车辆\",\"suggested_action\":\"标记误报\",\"tags\":[\"empty_scene\",\"reflection\"]}` + "\\n```" + `"}}]}`))
	}))
	defer server.Close()

	provider := NewOpenAI(OpenAIConfig{BaseURL: server.URL + "/v1", APIKey: "test-key", Model: "test-vision", Timeout: 5 * time.Second, MaxTokens: 300, Temperature: 0.1})
	req := ReviewRequest{
		EventID: "evt_openai_1", EventType: "vehicle", Severity: "warn", Status: "new", Confidence: 0.8,
		CameraCode: "CAM-001", CameraName: "东门入口", OccurredAt: time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC),
		Attributes: map[string]any{"color": "blue"}, Image: []byte{1, 2, 3, 4}, ImageContentType: "image/jpeg",
		SnapshotWidth: 1280, SnapshotHeight: 720,
	}
	res, err := provider.Review(context.Background(), req)
	if err != nil {
		t.Fatalf("review: %v", err)
	}
	if gotPath != "/v1/chat/completions" || gotAuth != "Bearer test-key" || gotModel != "test-vision" {
		t.Fatalf("request wrong: path=%s auth=%s model=%s", gotPath, gotAuth, gotModel)
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages wrong: %+v", gotBody["messages"])
	}
	userMsg, _ := msgs[1].(map[string]any)
	parts, _ := userMsg["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("user content should contain text + image_url: %+v", userMsg["content"])
	}
	imagePart, _ := parts[1].(map[string]any)
	imageURL, _ := imagePart["image_url"].(map[string]any)
	if !strings.HasPrefix(imageURL["url"].(string), "data:image/jpeg;base64,") {
		t.Fatalf("image data URL wrong: %v", imageURL["url"])
	}
	if gotBody["max_tokens"].(float64) != 300 || gotBody["temperature"].(float64) != 0.1 {
		t.Fatalf("generation params wrong: %+v", gotBody)
	}
	if res.Verdict != "false_positive" || res.Confidence != 0.87 || res.Description != "画面为空场景，疑似反光" ||
		res.Reason != "未见车辆" || res.SuggestedAction != "标记误报" || len(res.Tags) != 2 || !res.UsedImage ||
		res.LatencyMS < 0 || !strings.Contains(res.Raw, "false_positive") {
		t.Fatalf("parsed review wrong: %+v", res)
	}
	// Provider info must expose endpoint but never the key itself.
	info := provider.Info()
	if info.Mode != "openai" || info.Model != "test-vision" || !info.APIKeyConfigured || info.Mock || !strings.HasPrefix(info.BaseURL, "http") {
		t.Fatalf("info wrong: %+v", info)
	}

	// Text-only review (no image) → content is a plain string; content-parts responses supported too.
	textOnly := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		msgs, _ := body["messages"].([]any)
		userMsg, _ := msgs[1].(map[string]any)
		if _, isString := userMsg["content"].(string); !isString {
			t.Errorf("text-only content should be a string")
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":[{"type":"text","text":"{\"verdict\":\"uncertain\",\"confidence\":0.4,\"description\":\"证据不足\",\"reason\":\"无快照\",\"tags\":[\"no_image\"]}"}]}}]}`))
	}))
	defer textOnly.Close()
	p2 := NewOpenAI(OpenAIConfig{BaseURL: textOnly.URL, Model: "m"})
	res2, err := p2.Review(context.Background(), ReviewRequest{EventID: "evt2", EventType: "person", Confidence: 0.7, OccurredAt: time.Now().UTC()})
	if err != nil {
		t.Fatalf("text review: %v", err)
	}
	if res2.Verdict != "uncertain" || res2.UsedImage || res2.Confidence != 0.4 {
		t.Fatalf("text review wrong: %+v", res2)
	}
}

func TestOpenAIReviewErrors(t *testing.T) {
	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "upstream overloaded", http.StatusBadGateway)
	}))
	defer fail.Close()
	p := NewOpenAI(OpenAIConfig{BaseURL: fail.URL + "/v1", Model: "m", Timeout: 2 * time.Second})
	if _, err := p.Review(context.Background(), ReviewRequest{EventID: "e"}); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("HTTP error should surface: %v", err)
	}

	badJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"I think this is a vehicle, not JSON"}}]}`))
	}))
	defer badJSON.Close()
	p = NewOpenAI(OpenAIConfig{BaseURL: badJSON.URL, Model: "m"})
	if _, err := p.Review(context.Background(), ReviewRequest{EventID: "e"}); err == nil || !strings.Contains(err.Error(), "不是有效 JSON") {
		t.Fatalf("invalid JSON content should error: %v", err)
	}

	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[]}`))
	}))
	defer empty.Close()
	p = NewOpenAI(OpenAIConfig{BaseURL: empty.URL, Model: "m"})
	if _, err := p.Review(context.Background(), ReviewRequest{EventID: "e"}); err == nil || !strings.Contains(err.Error(), "choices") {
		t.Fatalf("missing choices should error: %v", err)
	}

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{}"}}]}`))
	}))
	defer slow.Close()
	p = NewOpenAI(OpenAIConfig{BaseURL: slow.URL, Model: "m", Timeout: 60 * time.Millisecond})
	if _, err := p.Review(context.Background(), ReviewRequest{EventID: "e"}); err == nil {
		t.Fatal("timeout should error")
	}
}

func TestOpenAIParseSearchIntent(t *testing.T) {
	now := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	cams := []CameraRef{{ID: "cam_001", Code: "CAM-001", Name: "东门入口"}, {ID: "cam_006", Code: "CAM-006", Name: "主干道"}}
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		content := `{"type":"vehicle","severity":"critical","status":"","camera_code":"CAM-001","attrs":{"color":"blue","n":3},"q":"","from":"2026-12-28T00:00:00Z","to":"2026-12-28T02:00:00Z","sort":"occurred_desc","explanation":"最近2小时的严重车辆，限东门入口"}`
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": "```json\n" + content + "\n```"}}}})
	}))
	defer server.Close()
	p := NewOpenAI(OpenAIConfig{BaseURL: server.URL + "/v1", APIKey: "k", Model: "m"})
	intent, err := p.ParseSearchIntent(context.Background(), IntentRequest{Query: "最近2小时 严重 蓝色车辆 CAM-001", Now: now, Cameras: cams})
	if err != nil {
		t.Fatalf("parse intent: %v", err)
	}
	if intent.Type != "vehicle" || intent.Severity != "critical" || intent.CameraID != "cam_001" || intent.CameraCode != "CAM-001" ||
		intent.Attrs["color"] != "blue" || intent.Attrs["n"] != "3" || intent.From != "2026-12-28T00:00:00Z" ||
		intent.To != "2026-12-28T02:00:00Z" || intent.Sort != "occurred_desc" || intent.Explanation == "" {
		t.Fatalf("intent wrong: %+v", intent)
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages wrong: %+v", gotBody)
	}
	system, _ := msgs[0].(map[string]any)
	user, _ := msgs[1].(map[string]any)
	if !strings.Contains(system["content"].(string), "自然语言检索意图解析器") || !strings.Contains(user["content"].(string), "CAM-001") || !strings.Contains(user["content"].(string), "最近2小时 严重 蓝色车辆 CAM-001") {
		t.Fatalf("prompt content missing context: %v / %v", system["content"], user["content"])
	}

	// Model returning invalid enums/unknown camera must be sanitized.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"type\":\"ufo\",\"severity\":\"panic\",\"status\":\"weird\",\"camera_id\":\"cam_unknown\",\"from\":\"garbage\",\"sort\":\"weird\",\"attrs\":{\"bad\":\"\"}}"}}]}`))
	}))
	defer bad.Close()
	p = NewOpenAI(OpenAIConfig{BaseURL: bad.URL, Model: "m"})
	intent, err = p.ParseSearchIntent(context.Background(), IntentRequest{Query: "x", Now: now, Cameras: cams})
	if err != nil {
		t.Fatalf("bad-enum intent should not error: %v", err)
	}
	if intent.Type != "" || intent.Severity != "" || intent.Status != "" || intent.CameraID != "" || intent.From != "" || intent.Sort != "" || len(intent.Attrs) != 0 {
		t.Fatalf("bad enum intent not sanitized: %+v", intent)
	}
}
