package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"digital-twin-platform/api/internal/auth"
	"digital-twin-platform/api/internal/model"
	"digital-twin-platform/api/internal/store"
	"digital-twin-platform/api/internal/xlsx"
)

// ---- catalog ---------------------------------------------------------------

type reportTypeInfo struct {
	Type        string   `json:"type"`
	Label       string   `json:"label"`
	Description string   `json:"description"`
	Sheets      []string `json:"sheets"`
}

var reportTypeCatalog = []reportTypeInfo{
	{"all", "汇总工作簿", "事件明细+汇总、人流、车辆、违规、安全考核、设备考核全部工作表", []string{"说明", "事件明细", "事件汇总", "人流汇总", "人流日趋势", "人流分时", "车辆汇总", "车辆日趋势", "车辆分时", "违规汇总", "违规明细", "安全考核", "区域安全考核", "设备考核"}},
	{"events", "事件报表", "事件明细列表 + 按类型/等级/状态/相机/区域汇总", []string{"说明", "事件明细", "事件汇总"}},
	{"people", "人流报表", "人员事件数（代理指标）按相机汇总、日趋势、小时分布", []string{"说明", "人流汇总", "人流日趋势", "人流分时"}},
	{"vehicles", "车辆报表", "车辆事件数（代理指标）按相机汇总、日趋势、小时分布", []string{"说明", "车辆汇总", "车辆日趋势", "车辆分时"}},
	{"violations", "违规报表", "违规类事件（入侵/烟雾/未戴安全帽/其他）汇总 + 明细", []string{"说明", "违规汇总", "违规明细"}},
	{"safety", "安全考核", "按相机/区域的安全考核评分（严重、关闭率、处置时长、升级、误报率）", []string{"说明", "安全考核", "区域安全考核"}},
	{"devices", "设备考核", "按相机的设备健康评分（在线、质量、录像、工单、维保/保修）", []string{"说明", "设备考核"}},
}

func validReportType(value string) bool {
	for _, item := range reportTypeCatalog {
		if item.Type == value {
			return true
		}
	}
	return false
}

func reportLabel(reportType string) string {
	for _, item := range reportTypeCatalog {
		if item.Type == reportType {
			return item.Label
		}
	}
	return reportType
}

// handleReportCatalog is GET /api/reports/catalog.
func (s *Server) handleReportCatalog(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"types": reportTypeCatalog, "default_days": 7, "format": "xlsx",
		"content_type": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	})
}

// ---- report export ---------------------------------------------------------

func round1(value float64) float64 { return math.Round(value*10) / 10 }
func round2(value float64) float64 { return math.Round(value*100) / 100 }

func reportTime(t time.Time) string { return t.In(time.Local).Format("2006-01-02 15:04:05") }

func attrText(attrs map[string]any) string {
	if len(attrs) == 0 {
		return ""
	}
	keys := make([]string, 0, len(attrs))
	for key := range attrs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		value := attrs[key]
		switch typed := value.(type) {
		case string:
			parts = append(parts, key+"="+typed)
		case float64:
			parts = append(parts, key+"="+strconv.FormatFloat(typed, 'f', -1, 64))
		default:
			parts = append(parts, fmt.Sprintf("%s=%v", key, value))
		}
	}
	return strings.Join(parts, "; ")
}

// fetchReportEvents returns all events in [from,to] visible to the caller (up to 20000).
func (s *Server) fetchReportEvents(ctx context.Context, from, to time.Time, allowed map[string]bool) ([]model.Event, int, bool, error) {
	filter := store.EventSearchFilter{From: &from, To: &to, Sort: "occurred_asc", Limit: 5000}
	if allowed != nil {
		ids := make([]string, 0, len(allowed))
		for id := range allowed {
			ids = append(ids, id)
		}
		filter.CameraIDs = ids
		if len(ids) == 0 {
			return []model.Event{}, 0, false, nil
		}
	}
	const maxEvents = 20000
	collected := make([]model.Event, 0, 256)
	total := 0
	truncated := false
	for offset := 0; offset < maxEvents; offset += 5000 {
		filter.Offset = offset
		items, count, err := s.store.SearchEvents(ctx, filter)
		if err != nil {
			return nil, 0, false, err
		}
		total = count
		collected = append(collected, items...)
		if len(items) == 0 || len(collected) >= count {
			break
		}
		if len(collected) >= maxEvents {
			truncated = count > len(collected)
			break
		}
	}
	if total > len(collected) {
		truncated = true
	}
	return collected, total, truncated, nil
}

// reportContext holds everything the sheet builders need.
type reportContext struct {
	now        time.Time
	from       time.Time
	to         time.Time
	events     []model.Event
	total      int
	truncated  bool
	cameras    []model.Camera
	areaNames  map[string]string
	maintain   map[string]model.CameraMaintenance
	latestQ    map[string]model.QualityCheck
	failedQ    map[string]int
	openT      map[string]int
	verdictFP  map[string]int
	verdictOK  map[string]int
	recording  map[string]recordingCameraIntegrity
	scopedNote string
	watermark  string
}

func (c *reportContext) areaName(cameraID string) string {
	for _, camera := range c.cameras {
		if camera.ID == cameraID {
			if name := c.areaNames[camera.AreaID]; name != "" {
				return name
			}
			return camera.AreaID
		}
	}
	return ""
}

// buildReportWorkbook generates the xlsx bytes and delivery summary.
func (s *Server) buildReportWorkbook(ctx context.Context, reportType string, from, to, now time.Time, cameras []model.Camera, allowed map[string]bool, watermark string, masking *model.MaskingSettings, maskRole string) ([]byte, map[string]any, error) {
	events, total, truncated, err := s.fetchReportEvents(ctx, from, to, allowed)
	if err != nil {
		return nil, nil, err
	}
	if masking != nil && maskingApplies(*masking, maskRole) {
		for i := range events {
			events[i] = maskEvent(events[i], *masking)
		}
	}
	areas, _ := s.store.ListAreas(ctx)
	areaNames := make(map[string]string, len(areas))
	for _, area := range areas {
		areaNames[area.ID] = area.Name
	}
	profiles, _ := s.store.ListCameraMaintenance(ctx)
	maintain := make(map[string]model.CameraMaintenance, len(profiles))
	for _, profile := range profiles {
		maintain[profile.CameraID] = profile
	}
	checks, _ := s.store.ListQualityChecks(ctx, store.QualityCheckFilter{Limit: 500})
	latestQ := make(map[string]model.QualityCheck)
	failedQ := make(map[string]int)
	for _, check := range checks {
		if _, seen := latestQ[check.CameraID]; !seen {
			latestQ[check.CameraID] = check
		}
		if check.Status == "failed" && !check.CreatedAt.Before(from) && !check.CreatedAt.After(to) {
			failedQ[check.CameraID]++
		}
	}
	openT := make(map[string]int)
	tickets, _ := s.store.ListDeviceTickets(ctx, store.DeviceTicketFilter{Limit: 500})
	for _, ticket := range tickets {
		if ticket.Status == "open" || ticket.Status == "in_progress" {
			openT[ticket.CameraID]++
		}
	}
	verdictFP := make(map[string]int)
	verdictOK := make(map[string]int)
	if verdicts, vErr := s.store.EventVerdictStats(ctx, from, to); vErr == nil {
		for _, stat := range verdicts {
			verdictFP[stat.CameraID] += stat.FalsePositives
			verdictOK[stat.CameraID] += stat.Confirmed
		}
	}
	recording := make(map[string]recordingCameraIntegrity)
	recHours := int(to.Sub(from).Hours())
	if recHours < 1 {
		recHours = 1
	}
	if recHours > 720 {
		recHours = 720
	}
	if recResp, _, recErr := s.computeRecordingIntegrity(ctx, cameras, recHours, 90); recErr == nil {
		if list, ok := recResp["cameras"].([]recordingCameraIntegrity); ok {
			for _, item := range list {
				recording[item.CameraID] = item
			}
		}
	}
	scopeText := "全部可见相机"
	if allowed != nil {
		scopeText = "按调用者区域权限过滤的可见相机"
	}
	rc := &reportContext{
		now: now, from: from, to: to, events: events, total: total, truncated: truncated,
		cameras: cameras, areaNames: areaNames, maintain: maintain, latestQ: latestQ, failedQ: failedQ,
		openT: openT, verdictFP: verdictFP, verdictOK: verdictOK, recording: recording, scopedNote: scopeText,
		watermark: watermark,
	}

	sheets := []xlsx.Sheet{rc.notesSheet(reportType)}
	switch reportType {
	case "events":
		sheets = append(sheets, rc.eventsSheets()...)
	case "people":
		sheets = append(sheets, rc.flowSheets("person")...)
	case "vehicles":
		sheets = append(sheets, rc.flowSheets("vehicle")...)
	case "violations":
		sheets = append(sheets, rc.violationSheets()...)
	case "safety":
		sheets = append(sheets, rc.safetySheets()...)
	case "devices":
		sheets = append(sheets, rc.deviceSheets()...)
	case "all":
		sheets = append(sheets, rc.eventsSheets()...)
		sheets = append(sheets, rc.flowSheets("person")...)
		sheets = append(sheets, rc.flowSheets("vehicle")...)
		sheets = append(sheets, rc.violationSheets()...)
		sheets = append(sheets, rc.safetySheets()...)
		sheets = append(sheets, rc.deviceSheets()...)
	default:
		return nil, nil, fmt.Errorf("unsupported report type %q", reportType)
	}
	if watermark != "" {
		for i := range sheets {
			sheets[i].Footer = watermark
		}
	}
	data, err := xlsx.Build(xlsx.Workbook{Title: "数字孪生安防平台 · " + reportLabel(reportType), Created: now, Sheets: sheets})
	if err != nil {
		return nil, nil, err
	}
	summary := rc.summary(reportType, len(sheets))
	return data, summary, nil
}

// notesSheet is the first sheet of every report: method notes + scope.
func (rc *reportContext) notesSheet(reportType string) xlsx.Sheet {
	notes := []string{
		"统计窗口：按事件发生时间 [from, to] 闭区间；表格时间显示为服务器本地时间；窗口天数 = " + strconv.Itoa(int(math.Round(rc.to.Sub(rc.from).Hours()/24*10)/10)) + " 天。",
		"数据范围：" + strconv.Itoa(len(rc.cameras)) + " 台相机（" + rc.scopedNote + "）；事件明细最多导出 20000 条（超出时按发生时间升序截断）。",
		"事件属性列：检测上报/推理生成的结构化属性，格式 key=value，多条以分号分隔。",
		"口径：人流/车辆以人员/车辆类事件计数为代理指标（非去重人数/车次）；违规 = 入侵/烟雾/未戴安全帽/其他 类事件。",
		"安全考核：得分 = 100 − 6×严重 − 2×警告 − 0.5×提示 − 20×未关闭率 − 1×升级数 − 15×误报率，限制在 [0,100]；未关闭率 = 1 − 已关闭(closed)/事件数；误报率 = 误报/(误报+确认有效)。",
		"设备考核：得分 = 100 − 在线扣分(在线0/异常10/离线25) − 质量扣分(最新failed20/warning8/未检5，窗口内额外failed每条3、最多9) − 录像扣分(启用且gap15/no_data20) − 未关闭工单每条3(最多15) − 维保(逾期10/临近5) − 保修(过期5)，限制在 [0,100]。",
		"无事件相机按 100 分计；质量/录像/工单/维保数据为当前最新状态（录像覆盖按窗口小时计算，最多 720 小时）。",
		"生成系统：digital-twin-platform · 生成时间 " + rc.now.UTC().Format(time.RFC3339) + "。",
	}
	rows := [][]any{
		{"报表类型", reportLabel(reportType) + "（" + reportType + "）"},
		{"统计窗口", rc.from.UTC().Format(time.RFC3339) + " ~ " + rc.to.UTC().Format(time.RFC3339)},
		{"生成时间", rc.now.UTC().Format(time.RFC3339)},
		{"数据范围", strconv.Itoa(len(rc.cameras)) + " 台相机 · " + rc.scopedNote},
		{"事件总数", rc.total},
		{"导出事件数", len(rc.events)},
		{"是否截断", fmt.Sprintf("%v", rc.truncated)},
	}
	for i, note := range notes {
		rows = append(rows, []any{"口径说明 " + strconv.Itoa(i+1), note})
	}
	if rc.watermark != "" {
		rows = append(rows, []any{"导出水印", rc.watermark})
	}
	return xlsx.Sheet{Name: "说明", Header: []string{"项目", "内容"}, Rows: rows, Widths: []float64{18, 110}}
}

func (rc *reportContext) summary(reportType string, sheetCount int) map[string]any {
	critical, warn, info, closed, escalated := 0, 0, 0, 0, 0
	for _, event := range rc.events {
		switch event.Severity {
		case "critical":
			critical++
		case "warn":
			warn++
		default:
			info++
		}
		if event.Status == "closed" {
			closed++
		}
		if event.EscalatedAt != nil {
			escalated++
		}
	}
	closedRate := 0.0
	if len(rc.events) > 0 {
		closedRate = round4(float64(closed) / float64(len(rc.events)))
	}
	online, qualityFailed, ticketsOpen := 0, 0, 0
	for _, camera := range rc.cameras {
		if camera.Status == "online" {
			online++
		}
		if check, ok := rc.latestQ[camera.ID]; ok && check.Status == "failed" {
			qualityFailed++
		}
		ticketsOpen += rc.openT[camera.ID]
	}
	return map[string]any{
		"report_type": reportType, "period_from": rc.from, "period_to": rc.to, "generated_at": rc.now,
		"cameras_total": len(rc.cameras), "cameras_online": online, "events_total": rc.total,
		"critical": critical, "warn": warn, "info": info, "closed": closed, "closed_rate": closedRate,
		"escalated": escalated, "quality_failed": qualityFailed, "tickets_open": ticketsOpen,
		"truncated": rc.truncated, "sheet_count": sheetCount,
	}
}

// ---- sheet builders --------------------------------------------------------

type countPair struct {
	name  string
	count int
}

func sortedCounts(counts map[string]int) []countPair {
	out := make([]countPair, 0, len(counts))
	for name, count := range counts {
		out = append(out, countPair{name, count})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].count == out[j].count {
			return out[i].name < out[j].name
		}
		return out[i].count > out[j].count
	})
	return out
}

func (rc *reportContext) eventsSheets() []xlsx.Sheet {
	detailRows := make([][]any, 0, len(rc.events))
	for _, event := range rc.events {
		var closedAt any = ""
		var responseMinutes any = ""
		if event.ClosedAt != nil {
			closedAt = reportTime(*event.ClosedAt)
			responseMinutes = round2(event.ClosedAt.Sub(event.OccurredAt).Minutes())
		}
		escalated := "否"
		if event.EscalatedAt != nil {
			escalated = "是"
		}
		detailRows = append(detailRows, []any{
			event.ID, reportTime(event.OccurredAt), event.CameraCode, event.CameraName, event.Type, event.Severity,
			round2(event.Confidence), event.Status, closedAt, responseMinutes, escalated, attrText(event.Attributes),
		})
	}
	detail := xlsx.Sheet{
		Name:   "事件明细",
		Header: []string{"事件ID", "发生时间", "相机编码", "相机名称", "事件类型", "等级", "置信度", "状态", "关闭时间", "处置时长(分钟)", "是否升级", "属性"},
		Rows:   detailRows,
		Widths: []float64{24, 20, 12, 16, 12, 9, 9, 14, 20, 13, 10, 46},
	}
	byType, bySeverity, byStatus, byCamera, byArea := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	cameraCode := make(map[string]string, len(rc.cameras))
	for _, camera := range rc.cameras {
		cameraCode[camera.ID] = camera.Code
	}
	for _, event := range rc.events {
		byType[event.Type]++
		bySeverity[event.Severity]++
		byStatus[event.Status]++
		byCamera[event.CameraCode]++
		byArea[rc.areaName(event.CameraID)]++
	}
	summaryRows := make([][]any, 0, 32)
	for _, dim := range []struct {
		name   string
		counts map[string]int
	}{{"按事件类型", byType}, {"按等级", bySeverity}, {"按状态", byStatus}, {"按相机", byCamera}, {"按区域", byArea}} {
		for _, pair := range sortedCounts(dim.counts) {
			summaryRows = append(summaryRows, []any{dim.name, pair.name, pair.count})
		}
	}
	summaryRows = append(summaryRows, []any{"合计", "全部", len(rc.events)})
	summary := xlsx.Sheet{Name: "事件汇总", Header: []string{"维度", "取值", "数量"}, Rows: summaryRows, Widths: []float64{16, 24, 12}}
	return []xlsx.Sheet{detail, summary}
}

// flowSheets builds "人流"/"车辆" sheets for one event type.
func (rc *reportContext) flowSheets(eventType string) []xlsx.Sheet {
	label, code := "人流", "people"
	typeName := "人员"
	if eventType == "vehicle" {
		label, code = "车辆", "vehicles"
		typeName = "车辆"
	}
	matches := make([]model.Event, 0, 64)
	for _, event := range rc.events {
		if event.Type == eventType {
			matches = append(matches, event)
		}
	}
	_ = code
	byCamera := map[string]int{}
	byDate := map[string]int{}
	byDateHour := map[string]map[int]int{}
	byHour := make([]int, 24)
	for _, event := range matches {
		byCamera[event.CameraCode]++
		local := event.OccurredAt.In(time.Local)
		day := local.Format("2006-01-02")
		byDate[day]++
		if byDateHour[day] == nil {
			byDateHour[day] = map[int]int{}
		}
		byDateHour[day][local.Hour()]++
		byHour[local.Hour()]++
	}
	total := len(matches)
	cameraRows := make([][]any, 0, len(byCamera))
	for _, camera := range rc.cameras {
		count := byCamera[camera.Code]
		if count == 0 {
			continue
		}
		share := 0.0
		if total > 0 {
			share = round2(float64(count) / float64(total) * 100)
		}
		cameraRows = append(cameraRows, []any{camera.Code, camera.Name, rc.areaName(camera.ID), count, share})
	}
	sort.Slice(cameraRows, func(i, j int) bool { return cameraRows[i][3].(int) > cameraRows[j][3].(int) })
	cameraRows = append(cameraRows, []any{"合计", "", "", total, 100.0})
	summarySheet := xlsx.Sheet{Name: label + "汇总", Header: []string{"相机编码", "相机名称", "区域", "事件数", "占比(%)"}, Rows: cameraRows, Widths: []float64{12, 18, 14, 10, 10}}

	days := make([]string, 0, len(byDate))
	for day := range byDate {
		days = append(days, day)
	}
	sort.Strings(days)
	dailyRows := make([][]any, 0, len(days))
	for _, day := range days {
		peak, peakCount := 0, -1
		for hour, count := range byDateHour[day] {
			if count > peakCount || (count == peakCount && hour < peak) {
				peak, peakCount = hour, count
			}
		}
		dailyRows = append(dailyRows, []any{day, byDate[day], fmt.Sprintf("%02d:00–%02d:00", peak, peak+1)})
	}
	dailySheet := xlsx.Sheet{Name: label + "日趋势", Header: []string{"日期", "事件数", "高峰时段"}, Rows: dailyRows, Widths: []float64{14, 10, 16}}

	hourRows := make([][]any, 0, 24)
	for hour := 0; hour < 24; hour++ {
		hourRows = append(hourRows, []any{fmt.Sprintf("%02d:00–%02d:00", hour, hour+1), byHour[hour]})
	}
	hourSheet := xlsx.Sheet{Name: label + "分时", Header: []string{"时段", "事件数"}, Rows: hourRows, Widths: []float64{16, 10}}
	_ = typeName
	return []xlsx.Sheet{summarySheet, dailySheet, hourSheet}
}

func isViolationType(eventType string) bool {
	switch eventType {
	case "intrusion", "smoke", "no_helmet", "other":
		return true
	}
	return false
}

func (rc *reportContext) violationSheets() []xlsx.Sheet {
	matches := make([]model.Event, 0, 64)
	for _, event := range rc.events {
		if isViolationType(event.Type) {
			matches = append(matches, event)
		}
	}
	typeAgg := map[string][2]int{} // count, closed
	cameraAgg := map[string][2]int{}
	detailRows := make([][]any, 0, len(matches))
	for _, event := range matches {
		closed := 0
		if event.Status == "closed" {
			closed = 1
		}
		agg := typeAgg[event.Type]
		agg[0]++
		agg[1] += closed
		typeAgg[event.Type] = agg
		cam := cameraAgg[event.CameraCode]
		cam[0]++
		cam[1] += closed
		cameraAgg[event.CameraCode] = cam
		detailRows = append(detailRows, []any{
			event.ID, reportTime(event.OccurredAt), event.CameraCode, event.CameraName, event.Type, event.Severity,
			event.Status, round2(event.Confidence), attrText(event.Attributes),
		})
	}
	summaryRows := make([][]any, 0, 16)
	addAgg := func(dim, name string, count, closed int) {
		rate := 0.0
		if count > 0 {
			rate = round2(float64(closed) / float64(count) * 100)
		}
		summaryRows = append(summaryRows, []any{dim, name, count, closed, rate})
	}
	typeNames := make([]string, 0, len(typeAgg))
	for name := range typeAgg {
		typeNames = append(typeNames, name)
	}
	sort.Strings(typeNames)
	for _, name := range typeNames {
		addAgg("按违规类型", name, typeAgg[name][0], typeAgg[name][1])
	}
	camNames := make([]string, 0, len(cameraAgg))
	for name := range cameraAgg {
		camNames = append(camNames, name)
	}
	sort.Slice(camNames, func(i, j int) bool { return cameraAgg[camNames[i]][0] > cameraAgg[camNames[j]][0] })
	for _, name := range camNames {
		addAgg("按相机", name, cameraAgg[name][0], cameraAgg[name][1])
	}
	addAgg("合计", "全部", len(matches), countClosed(matches))
	summary := xlsx.Sheet{Name: "违规汇总", Header: []string{"维度", "取值", "数量", "关闭数", "关闭率(%)"}, Rows: summaryRows, Widths: []float64{14, 16, 10, 10, 12}}
	detail := xlsx.Sheet{Name: "违规明细", Header: []string{"事件ID", "发生时间", "相机编码", "相机名称", "违规类型", "等级", "状态", "置信度", "属性"}, Rows: detailRows, Widths: []float64{24, 20, 12, 16, 12, 9, 14, 9, 40}}
	return []xlsx.Sheet{summary, detail}
}

func countClosed(events []model.Event) int {
	count := 0
	for _, event := range events {
		if event.Status == "closed" {
			count++
		}
	}
	return count
}

// safetyMetrics aggregates one group of events for the safety assessment.
type safetyMetrics struct {
	events, critical, warn, info, closed, escalated, fp, confirmed int
	closedRate, fpRate, score                                      float64
}

func (m *safetyMetrics) finalize() *safetyMetrics {
	if m.events > 0 {
		m.closedRate = float64(m.closed) / float64(m.events)
	}
	if m.fp+m.confirmed > 0 {
		m.fpRate = float64(m.fp) / float64(m.fp+m.confirmed)
	}
	m.score = 100 - 6*float64(m.critical) - 2*float64(m.warn) - 0.5*float64(m.info) - 20*(1-m.closedRate) - float64(m.escalated) - 15*m.fpRate
	if m.events == 0 {
		m.score = 100
	}
	if m.score < 0 {
		m.score = 0
	}
	if m.score > 100 {
		m.score = 100
	}
	m.score = round1(m.score)
	return m
}

func (rc *reportContext) safetySheets() []xlsx.Sheet {
	cameraMetrics := make(map[string]*safetyMetrics, len(rc.cameras))
	areaMetrics := map[string]*safetyMetrics{}
	responseSum := map[string]float64{}
	responseCount := map[string]int{}
	areaResponseSum := map[string]float64{}
	areaResponseCount := map[string]int{}
	for _, camera := range rc.cameras {
		cameraMetrics[camera.ID] = &safetyMetrics{}
		area := rc.areaName(camera.ID)
		if areaMetrics[area] == nil {
			areaMetrics[area] = &safetyMetrics{}
		}
		areaMetrics[area].fp += rc.verdictFP[camera.ID]
		areaMetrics[area].confirmed += rc.verdictOK[camera.ID]
		cameraMetrics[camera.ID].fp = rc.verdictFP[camera.ID]
		cameraMetrics[camera.ID].confirmed = rc.verdictOK[camera.ID]
	}
	for _, event := range rc.events {
		metric := cameraMetrics[event.CameraID]
		if metric == nil {
			metric = &safetyMetrics{}
			cameraMetrics[event.CameraID] = metric
		}
		area := rc.areaName(event.CameraID)
		if areaMetrics[area] == nil {
			areaMetrics[area] = &safetyMetrics{}
		}
		for _, target := range []*safetyMetrics{metric, areaMetrics[area]} {
			target.events++
			switch event.Severity {
			case "critical":
				target.critical++
			case "warn":
				target.warn++
			default:
				target.info++
			}
			if event.Status == "closed" {
				target.closed++
			}
			if event.EscalatedAt != nil {
				target.escalated++
			}
		}
		if event.ClosedAt != nil {
			minutes := event.ClosedAt.Sub(event.OccurredAt).Minutes()
			if minutes >= 0 {
				responseSum[event.CameraID] += minutes
				responseCount[event.CameraID]++
				areaResponseSum[area] += minutes
				areaResponseCount[area]++
			}
		}
	}
	type row struct {
		key  string
		name string
		area string
		m    *safetyMetrics
	}
	cameraRows := make([]row, 0, len(cameraMetrics))
	for _, camera := range rc.cameras {
		cameraRows = append(cameraRows, row{camera.ID, camera.Name, rc.areaName(camera.ID), cameraMetrics[camera.ID].finalize()})
	}
	sort.SliceStable(cameraRows, func(i, j int) bool {
		if cameraRows[i].m.score == cameraRows[j].m.score {
			return cameraRows[i].key < cameraRows[j].key
		}
		return cameraRows[i].m.score > cameraRows[j].m.score
	})
	sheetRows := make([][]any, 0, len(cameraRows))
	for i, item := range cameraRows {
		m := item.m
		avg := 0.0
		if responseCount[item.key] > 0 {
			avg = round2(responseSum[item.key] / float64(responseCount[item.key]))
		}
		sheetRows = append(sheetRows, []any{
			i + 1, item.key, item.name, item.area, m.score, m.events, m.critical, m.warn, m.info, m.closed,
			round2(m.closedRate * 100), avg, m.escalated, m.fp, m.fp + m.confirmed, round2(m.fpRate * 100),
		})
	}
	cameraSheet := xlsx.Sheet{
		Name:   "安全考核",
		Header: []string{"排名", "相机ID", "相机名称", "区域", "安全得分", "事件数", "严重", "警告", "提示", "已关闭", "关闭率(%)", "平均处置(分钟)", "升级数", "误报数", "复核数", "误报率(%)"},
		Rows:   sheetRows,
		Widths: []float64{6, 10, 16, 14, 9, 8, 7, 7, 7, 8, 10, 12, 8, 8, 8, 10},
	}

	areas := make([]string, 0, len(areaMetrics))
	for area := range areaMetrics {
		areas = append(areas, area)
	}
	sort.Strings(areas)
	type areaRow struct {
		name string
		m    *safetyMetrics
	}
	areaRows := make([]areaRow, 0, len(areas))
	for _, area := range areas {
		areaRows = append(areaRows, areaRow{area, areaMetrics[area].finalize()})
	}
	sort.SliceStable(areaRows, func(i, j int) bool {
		if areaRows[i].m.score == areaRows[j].m.score {
			return areaRows[i].name < areaRows[j].name
		}
		return areaRows[i].m.score > areaRows[j].m.score
	})
	areaSheetRows := make([][]any, 0, len(areaRows))
	for i, item := range areaRows {
		m := item.m
		avg := 0.0
		if areaResponseCount[item.name] > 0 {
			avg = round2(areaResponseSum[item.name] / float64(areaResponseCount[item.name]))
		}
		areaSheetRows = append(areaSheetRows, []any{
			i + 1, item.name, m.score, m.events, m.critical, m.warn, m.info, m.closed,
			round2(m.closedRate * 100), avg, m.escalated, m.fp, m.fp + m.confirmed, round2(m.fpRate * 100),
		})
	}
	areaSheet := xlsx.Sheet{
		Name:   "区域安全考核",
		Header: []string{"排名", "区域", "安全得分", "事件数", "严重", "警告", "提示", "已关闭", "关闭率(%)", "平均处置(分钟)", "升级数", "误报数", "复核数", "误报率(%)"},
		Rows:   areaSheetRows,
		Widths: []float64{6, 16, 9, 8, 7, 7, 7, 8, 10, 12, 8, 8, 8, 10},
	}
	return []xlsx.Sheet{cameraSheet, areaSheet}
}

func deviceScore(camera model.Camera, latest *model.QualityCheck, failedInWindow int, openTickets int, rec recordingCameraIntegrity, computed maintenanceComputed) float64 {
	score := 100.0
	switch camera.Status {
	case "online":
	case "degraded":
		score -= 10
	case "offline":
		score -= 25
	default:
		score -= 5
	}
	if latest == nil {
		score -= 5
	} else {
		switch latest.Status {
		case "failed":
			score -= 20
		case "warning":
			score -= 8
		}
	}
	if failedInWindow > 1 {
		extra := failedInWindow - 1
		if extra > 3 {
			extra = 3
		}
		score -= 3 * float64(extra)
	}
	if camera.RecordEnabled {
		switch rec.Status {
		case "gap":
			score -= 15
		case "no_data":
			score -= 20
		}
	}
	open := openTickets
	if open > 5 {
		open = 5
	}
	score -= 3 * float64(open)
	switch computed.MaintenanceStatus {
	case "overdue":
		score -= 10
	case "due_soon":
		score -= 5
	}
	if computed.WarrantyStatus == "expired" {
		score -= 5
	}
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	return round1(score)
}

func (rc *reportContext) deviceSheets() []xlsx.Sheet {
	type row struct {
		cam      model.Camera
		score    float64
		latest   *model.QualityCheck
		rec      recordingCameraIntegrity
		computed maintenanceComputed
	}
	rows := make([]row, 0, len(rc.cameras))
	for _, camera := range rc.cameras {
		var latestPtr *model.QualityCheck
		if check, ok := rc.latestQ[camera.ID]; ok {
			copyCheck := check
			latestPtr = &copyCheck
		}
		profile, ok := rc.maintain[camera.ID]
		if !ok {
			profile = defaultMaintenance(camera.ID)
		}
		computed := computeMaintenance(profile, rc.now)
		score := deviceScore(camera, latestPtr, rc.failedQ[camera.ID], rc.openT[camera.ID], rc.recording[camera.ID], computed)
		rows = append(rows, row{camera, score, latestPtr, rc.recording[camera.ID], computed})
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].score == rows[j].score {
			return rows[i].cam.ID < rows[j].cam.ID
		}
		return rows[i].score > rows[j].score
	})
	out := make([][]any, 0, len(rows))
	for i, item := range rows {
		qualityStatus := "未检"
		var qualityScore any = ""
		if item.latest != nil {
			qualityStatus = item.latest.Status
			qualityScore = item.latest.Score
		}
		recordStatus := item.rec.Status
		if recordStatus == "" {
			if item.cam.RecordEnabled {
				recordStatus = "no_data"
			} else {
				recordStatus = "disabled"
			}
		}
		cameraType := "fixed"
		if profile, ok := rc.maintain[item.cam.ID]; ok && profile.CameraType != "" {
			cameraType = profile.CameraType
		}
		out = append(out, []any{
			i + 1, item.cam.Code, item.cam.Name, rc.areaName(item.cam.ID), cameraType, item.cam.Status, item.score,
			qualityStatus, qualityScore, rc.failedQ[item.cam.ID], recordStatus, round2(item.rec.CoverageRate * 100),
			rc.openT[item.cam.ID], item.computed.MaintenanceStatus, item.computed.WarrantyStatus,
		})
	}
	sheet := xlsx.Sheet{
		Name:   "设备考核",
		Header: []string{"排名", "相机编码", "相机名称", "区域", "相机类型", "在线状态", "设备得分", "质量状态", "质量得分", "窗口异常次数", "录像状态", "录像覆盖率(%)", "未关闭工单", "维保状态", "保修状态"},
		Rows:   out,
		Widths: []float64{6, 12, 18, 14, 10, 10, 9, 10, 9, 12, 10, 12, 11, 11, 11},
	}
	return []xlsx.Sheet{sheet}
}

// handleReportExport is GET /api/reports/xlsx?type=&from=&to=.
func (s *Server) handleReportExport(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermRead); !ok {
		return
	}
	query := r.URL.Query()
	reportType := strings.TrimSpace(query.Get("type"))
	if reportType == "" {
		reportType = "all"
	}
	if !validReportType(reportType) {
		writeError(w, http.StatusBadRequest, "bad_request", "type must be all, events, people, vehicles, violations, safety or devices")
		return
	}
	now := time.Now().UTC()
	from, fromErr := parseSearchTime(query.Get("from"), false)
	if fromErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "from must be RFC3339, YYYY-MM-DD or YYYY-MM-DDTHH:MM")
		return
	}
	to, toErr := parseSearchTime(query.Get("to"), true)
	if toErr != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "to must be RFC3339, YYYY-MM-DD or YYYY-MM-DDTHH:MM")
		return
	}
	if to == nil {
		to = &now
	}
	if from == nil {
		fallback := to.Add(-7 * 24 * time.Hour)
		from = &fallback
	}
	if from.After(*to) {
		writeError(w, http.StatusBadRequest, "bad_request", "from must not be after to")
		return
	}
	if to.Sub(*from) > 366*24*time.Hour {
		writeError(w, http.StatusBadRequest, "bad_request", "time range must not exceed 366 days")
		return
	}
	cameras, allowed, err := s.scopedCameras(r)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	watermarkText, watermarkTrace := s.issueExportWatermark(r, "report:"+reportType)
	masking := s.loadMaskingSettings(r.Context())
	role := userOf(r).Role
	data, summary, buildErr := s.buildReportWorkbook(r.Context(), reportType, *from, *to, now, cameras, allowed, watermarkText, &masking, role)
	if buildErr != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", buildErr.Error())
		return
	}
	filename := fmt.Sprintf("dtp-report-%s-%s-%s.xlsx", reportType, from.UTC().Format("20060102"), to.UTC().Format("20060102"))
	s.audit(r, "report.export", reportType, map[string]any{
		"from": from, "to": to, "size_bytes": len(data), "events": summary["events_total"], "cameras": len(cameras),
		"watermark_trace": watermarkTrace,
	})
	if watermarkTrace != "" {
		w.Header().Set("X-DTP-Trace", watermarkTrace)
		w.Header().Set("X-DTP-Watermark", url.QueryEscape(watermarkText))
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("Content-Disposition", `attachment; filename="`+filename+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// ---- schedule & delivery ---------------------------------------------------

const settingReportSchedule = "report_schedule"

func defaultReportSchedule() model.ReportSchedule {
	return model.ReportSchedule{
		Enabled: false, Frequency: "weekly", Weekday: 1, DayOfMonth: 1, Hour: 9, Minute: 0, Format: "generic",
	}
}

func (s *Server) loadReportSchedule(ctx context.Context) model.ReportSchedule {
	schedule := defaultReportSchedule()
	if raw, ok, err := s.store.GetSetting(ctx, settingReportSchedule); err == nil && ok && len(raw) > 0 {
		_ = json.Unmarshal(raw, &schedule)
	}
	if schedule.Frequency != "weekly" && schedule.Frequency != "monthly" {
		schedule.Frequency = "weekly"
	}
	if schedule.Format != "feishu" {
		schedule.Format = "generic"
	}
	return schedule
}

func (s *Server) saveReportSchedule(ctx context.Context, schedule model.ReportSchedule) error {
	raw, err := json.Marshal(schedule)
	if err != nil {
		return err
	}
	return s.store.SetSetting(ctx, settingReportSchedule, raw)
}

// nextReportRun computes the next scheduled run strictly after reference; the
// reference defaults to now (or last_run_at when set). Zero means disabled or
// no candidate in the next ~15 months.
func nextReportRun(schedule model.ReportSchedule, now time.Time) time.Time {
	if !schedule.Enabled {
		return time.Time{}
	}
	reference := now
	if schedule.LastRunAt != nil {
		reference = *schedule.LastRunAt
	}
	loc := time.Local
	hour, minute := schedule.Hour, schedule.Minute
	if hour < 0 || hour > 23 {
		hour = 9
	}
	if minute < 0 || minute > 59 {
		minute = 0
	}
	if schedule.Frequency == "monthly" {
		day := schedule.DayOfMonth
		if day < 1 || day > 28 {
			day = 1
		}
		refLocal := reference.In(loc)
		for i := 0; i < 15; i++ {
			candidate := time.Date(refLocal.Year(), refLocal.Month()+time.Month(i), day, hour, minute, 0, 0, loc)
			if candidate.After(reference) {
				return candidate.UTC()
			}
		}
		return time.Time{}
	}
	weekday := schedule.Weekday
	if weekday < 1 || weekday > 7 {
		weekday = 1
	}
	target := time.Weekday(weekday % 7) // ISO 7 (Sunday) → Weekday 0
	refLocal := reference.In(loc)
	for i := 0; i < 8; i++ {
		day := refLocal.AddDate(0, 0, i)
		candidate := time.Date(day.Year(), day.Month(), day.Day(), hour, minute, 0, 0, loc)
		if candidate.Weekday() == target && candidate.After(reference) {
			return candidate.UTC()
		}
	}
	return time.Time{}
}

func trailingReportWindow(frequency string, now time.Time) (time.Time, time.Time) {
	days := 7
	if frequency == "monthly" {
		days = 30
	}
	return now.Add(-time.Duration(days) * 24 * time.Hour), now
}

func validateReportSchedule(schedule *model.ReportSchedule) string {
	if schedule.Frequency == "" {
		schedule.Frequency = "weekly"
	}
	if schedule.Frequency != "weekly" && schedule.Frequency != "monthly" {
		return "frequency must be weekly or monthly"
	}
	if schedule.Frequency == "weekly" {
		if schedule.Weekday < 1 || schedule.Weekday > 7 {
			return "weekday must be between 1 (Monday) and 7 (Sunday)"
		}
	} else if schedule.DayOfMonth < 1 || schedule.DayOfMonth > 28 {
		return "day_of_month must be between 1 and 28"
	}
	if schedule.Hour < 0 || schedule.Hour > 23 {
		return "hour must be between 0 and 23"
	}
	if schedule.Minute < 0 || schedule.Minute > 59 {
		return "minute must be between 0 and 59"
	}
	if schedule.Format == "" {
		schedule.Format = "generic"
	}
	if schedule.Format != "generic" && schedule.Format != "feishu" {
		return "format must be generic or feishu"
	}
	schedule.WebhookURL = strings.TrimSpace(schedule.WebhookURL)
	if schedule.WebhookURL != "" && !strings.HasPrefix(schedule.WebhookURL, "http://") && !strings.HasPrefix(schedule.WebhookURL, "https://") {
		return "webhook_url must start with http:// or https://"
	}
	if len(schedule.WebhookURL) > 500 {
		return "webhook_url is too long"
	}
	return ""
}

// handleGetReportSchedule is GET /api/reports/schedule (admin).
func (s *Server) handleGetReportSchedule(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	schedule := s.loadReportSchedule(r.Context())
	now := time.Now().UTC()
	next := nextReportRun(schedule, now)
	schedule.NextRunAt = nil
	if !next.IsZero() {
		schedule.NextRunAt = &next
	}
	writeJSON(w, http.StatusOK, map[string]any{"item": schedule})
}

// handlePutReportSchedule is PUT /api/reports/schedule (admin).
func (s *Server) handlePutReportSchedule(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	var schedule model.ReportSchedule
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&schedule); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	if message := validateReportSchedule(&schedule); message != "" {
		writeError(w, http.StatusBadRequest, "bad_request", message)
		return
	}
	now := time.Now().UTC()
	schedule.LastRunAt = &now
	schedule.NextRunAt = nil
	schedule.UpdatedAt = &now
	schedule.UpdatedBy = userOf(r).Username
	if err := s.saveReportSchedule(r.Context(), schedule); err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	next := nextReportRun(schedule, now)
	if !next.IsZero() {
		schedule.NextRunAt = &next
	}
	s.audit(r, "report.schedule.update", "report_schedule", map[string]any{
		"enabled": schedule.Enabled, "frequency": schedule.Frequency, "weekday": schedule.Weekday,
		"day_of_month": schedule.DayOfMonth, "hour": schedule.Hour, "minute": schedule.Minute,
		"format": schedule.Format, "webhook_configured": schedule.WebhookURL != "",
	})
	writeJSON(w, http.StatusOK, map[string]any{"item": schedule})
}

// postReportWebhook delivers a JSON payload with up to 2 attempts.
func postReportWebhook(ctx context.Context, url string, payload []byte) (int, error) {
	var lastStatus int
	var lastErr error
	for attempt := 1; attempt <= 2; attempt++ {
		requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, url, strings.NewReader(string(payload)))
		if err != nil {
			cancel()
			return 0, err
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			lastStatus = resp.StatusCode
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				cancel()
				return resp.StatusCode, nil
			}
			lastErr = fmt.Errorf("webhook returned HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		} else {
			lastStatus = 0
			lastErr = err
		}
		cancel()
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return lastStatus, ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
	}
	return lastStatus, lastErr
}

func reportWebhookText(run model.ReportRun, summary map[string]any) string {
	label := "周报"
	if run.ReportType == "monthly" {
		label = "月报"
	}
	eventsTotal := summary["events_total"]
	critical := summary["critical"]
	warn := summary["warn"]
	closedRate := summary["closed_rate"]
	online := summary["cameras_online"]
	camerasTotal := summary["cameras_total"]
	qualityFailed := summary["quality_failed"]
	ticketsOpen := summary["tickets_open"]
	return fmt.Sprintf("[%s] %s ~ %s\n事件 %v 条（严重 %v / 警告 %v），关闭率 %.1f%%；设备在线 %v/%v，图像异常 %v，待处理工单 %v。\n完整报表：/api/reports/runs/%s/xlsx（管理员登录后下载）",
		label, run.PeriodFrom.In(time.Local).Format("2006-01-02"), run.PeriodTo.In(time.Local).Format("2006-01-02"),
		eventsTotal, critical, warn, toFloat(closedRate)*100, online, camerasTotal, qualityFailed, ticketsOpen, run.ID)
}

func toFloat(value any) float64 {
	switch typed := value.(type) {
	case float64:
		return typed
	case int:
		return float64(typed)
	case int64:
		return float64(typed)
	default:
		return 0
	}
}

// generateScheduledReport builds a full ("all") workbook for [from,to], delivers
// it to the configured webhook and persists the run (with xlsx bytes).
func (s *Server) generateScheduledReport(ctx context.Context, schedule model.ReportSchedule, frequency string, from, to time.Time, triggeredBy, actor string) (model.ReportRun, error) {
	now := time.Now().UTC()
	cameras, err := s.store.ListCameras(ctx)
	if err != nil {
		return model.ReportRun{}, err
	}
	watermarkText := ""
	if wm := s.loadWatermarkSettings(ctx); wm.Enabled {
		watermarkText = watermarkRender(wm.Text, store.TenantFrom(ctx), "system", "scheduled", now)
	}
	data, summary, buildErr := s.buildReportWorkbook(ctx, "all", from, to, now, cameras, nil, watermarkText, nil, "")
	if buildErr != nil {
		return model.ReportRun{}, buildErr
	}
	label := "周报"
	if frequency == "monthly" {
		label = "月报"
	}
	run := model.ReportRun{
		ID: newID("rpt"), ReportType: frequency, Title: label,
		PeriodFrom: from, PeriodTo: to, GeneratedAt: now, TriggeredBy: triggeredBy, Actor: actor,
		Format: schedule.Format, Filename: fmt.Sprintf("dtp-%s-report-%s.xlsx", frequency, now.UTC().Format("20060102-150405")),
		SizeBytes: len(data), Xlsx: data, HasFile: true, Summary: summary,
	}
	url := strings.TrimSpace(schedule.WebhookURL)
	format := schedule.Format
	if format == "" {
		format = "generic"
	}
	if url == "" {
		cfg := s.loadNotificationSettings(ctx)
		url = strings.TrimSpace(cfg.WebhookURL)
		if schedule.Format == "" && cfg.Format == "feishu" {
			format = "feishu"
		}
	}
	run.Format = format
	run.WebhookURL = url
	if url == "" {
		run.Status = "skipped"
		run.Error = "未配置 Webhook（schedule.webhook_url / 系统通知 webhook 均为空）"
	} else {
		var payload []byte
		if format == "feishu" {
			payload, _ = json.Marshal(map[string]any{
				"msg_type": "text",
				"content":  map[string]string{"text": reportWebhookText(run, summary)},
			})
		} else {
			payload, _ = json.Marshal(map[string]any{
				"kind": "report", "report_type": frequency, "title": label,
				"period": map[string]any{"from": from, "to": to}, "generated_at": now,
				"summary": summary, "filename": run.Filename, "size_bytes": len(data),
				"download_url":  "/api/reports/runs/" + run.ID + "/xlsx",
				"report_base64": base64.StdEncoding.EncodeToString(data),
			})
		}
		status, deliveryErr := postReportWebhook(ctx, url, payload)
		run.HTTPStatus = status
		if deliveryErr != nil {
			run.Status = "failed"
			run.Error = truncate(deliveryErr.Error(), 400)
		} else {
			run.Status = "sent"
		}
	}
	if err := s.store.CreateReportRun(ctx, run); err != nil {
		return model.ReportRun{}, err
	}
	return run, nil
}

// handleRunReportNow is POST /api/reports/schedule/run (admin): generate and
// push a weekly/monthly report immediately. Optional {frequency, from, to}.
func (s *Server) handleRunReportNow(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	var body struct {
		Frequency string `json:"frequency"`
		From      string `json:"from"`
		To        string `json:"to"`
	}
	if !s.readJSONBody(w, r, &body, 1<<20) {
		return
	}
	schedule := s.loadReportSchedule(r.Context())
	frequency := strings.TrimSpace(body.Frequency)
	if frequency == "" {
		frequency = schedule.Frequency
	}
	if frequency != "weekly" && frequency != "monthly" {
		writeError(w, http.StatusBadRequest, "bad_request", "frequency must be weekly or monthly")
		return
	}
	now := time.Now().UTC()
	var from, to time.Time
	if strings.TrimSpace(body.From) != "" || strings.TrimSpace(body.To) != "" {
		if strings.TrimSpace(body.From) == "" || strings.TrimSpace(body.To) == "" {
			writeError(w, http.StatusBadRequest, "bad_request", "from and to must be supplied together")
			return
		}
		parsedFrom, fromErr := parseSearchTime(body.From, false)
		parsedTo, toErr := parseSearchTime(body.To, true)
		if fromErr != nil || toErr != nil || parsedFrom == nil || parsedTo == nil {
			writeError(w, http.StatusBadRequest, "bad_request", "from/to must be RFC3339, YYYY-MM-DD or YYYY-MM-DDTHH:MM")
			return
		}
		from, to = *parsedFrom, *parsedTo
		if from.After(to) {
			writeError(w, http.StatusBadRequest, "bad_request", "from must not be after to")
			return
		}
		if to.Sub(from) > 366*24*time.Hour {
			writeError(w, http.StatusBadRequest, "bad_request", "time range must not exceed 366 days")
			return
		}
	} else {
		from, to = trailingReportWindow(frequency, now)
	}
	run, err := s.generateScheduledReport(r.Context(), schedule, frequency, from, to, "manual", userOf(r).Username)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	s.audit(r, "report.run", run.ID, map[string]any{
		"report_type": run.ReportType, "from": run.PeriodFrom, "to": run.PeriodTo,
		"status": run.Status, "http_status": run.HTTPStatus, "size_bytes": run.SizeBytes, "manual": true,
	})
	writeJSON(w, http.StatusOK, map[string]any{"run": run, "item": run})
}

// handleListReportRuns is GET /api/reports/runs (admin).
func (s *Server) handleListReportRuns(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	limit := 50
	if raw := strings.TrimSpace(r.URL.Query().Get("limit")); raw != "" {
		parsed, err := parseIntBound(raw, 1, 200)
		if err != nil {
			writeError(w, http.StatusBadRequest, "bad_request", "limit must be between 1 and 200")
			return
		}
		limit = parsed
	}
	runs, err := s.store.ListReportRuns(r.Context(), limit)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": runs, "total": len(runs)})
}

// handleGetReportRun is GET /api/reports/runs/{id} (admin).
func (s *Server) handleGetReportRun(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	run, found, err := s.store.GetReportRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "report run not found")
		return
	}
	run.Xlsx = nil
	writeJSON(w, http.StatusOK, map[string]any{"item": run})
}

// handleReportRunXlsx is GET /api/reports/runs/{id}/xlsx (admin).
func (s *Server) handleReportRunXlsx(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.allow(w, r, auth.PermAdmin); !ok {
		return
	}
	run, found, err := s.store.GetReportRun(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusInternalServerError, "internal_error", err.Error())
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found", "report run not found")
		return
	}
	if len(run.Xlsx) == 0 {
		writeError(w, http.StatusNotFound, "not_found", "report file not available")
		return
	}
	filename := run.Filename
	if filename == "" {
		filename = "report-" + run.ID + ".xlsx"
	}
	w.Header().Set("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	w.Header().Set("Content-Length", strconv.Itoa(len(run.Xlsx)))
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(filename, `"`, "")+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(run.Xlsx)
}

// StartReportScheduler periodically checks all tenants for due weekly/monthly
// reports. It is started from cmd/server (default every 30 seconds).
func (s *Server) StartReportScheduler(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				s.RunDueReportSchedules(ctx, time.Now().UTC())
			}
		}
	}()
}

// RunDueReportSchedules runs every due scheduled report (called by the ticker
// and by tests). It returns the number of reports generated.
func (s *Server) RunDueReportSchedules(ctx context.Context, now time.Time) int {
	tenants, err := s.store.ListTenants(ctx)
	if err != nil {
		return 0
	}
	runs := 0
	for _, tenant := range tenants {
		tctx := store.WithTenant(ctx, tenant.ID)
		schedule := s.loadReportSchedule(tctx)
		if !schedule.Enabled {
			continue
		}
		next := nextReportRun(schedule, now)
		if next.IsZero() || now.Before(next) {
			continue
		}
		frequency := schedule.Frequency
		from, to := trailingReportWindow(frequency, now)
		run, runErr := s.generateScheduledReport(tctx, schedule, frequency, from, to, "schedule", "system")
		if runErr != nil {
			continue
		}
		s.auditSystem(tctx, "report.run", run.ID, map[string]any{
			"report_type": frequency, "from": from, "to": to, "status": run.Status,
			"http_status": run.HTTPStatus, "size_bytes": run.SizeBytes, "auto": true,
		})
		stamp := now
		schedule.LastRunAt = &stamp
		if err := s.saveReportSchedule(tctx, schedule); err != nil {
			continue
		}
		runs++
	}
	return runs
}
