package xlsx

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func readZip(t *testing.T, data []byte) map[string]string {
	t.Helper()
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("open zip: %v", err)
	}
	files := map[string]string{}
	for _, file := range reader.File {
		rc, err := file.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", file.Name, err)
		}
		content, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read zip entry %s: %v", file.Name, err)
		}
		files[file.Name] = string(content)
	}
	return files
}

func sampleWorkbook() Workbook {
	created := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	return Workbook{
		Title: "测试报表 & <demo>", Creator: "unit-test", Created: created,
		Sheets: []Sheet{
			{Name: "摘要", Header: []string{"项目", "内容"}, Rows: [][]any{
				{"报表名称", "周报 & <测试>"}, {"事件数", 42}, {"覆盖率", 83.33}, {"启用", true}, {"生成时间", created},
			}},
			{Name: "事件明细", Header: []string{"编号", "相机", "置信度"}, Rows: [][]any{
				{"evt_1", "CAM-001", 0.92}, {"evt_2", "CAM-002", 0.71}, {"empty", nil, ""},
			}, Widths: []float64{18, 20, 12}},
		},
	}
}

func TestBuildWorkbookStructure(t *testing.T) {
	data, err := Build(sampleWorkbook())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	files := readZip(t, data)
	required := []string{
		"[Content_Types].xml", "_rels/.rels", "docProps/core.xml", "docProps/app.xml",
		"xl/workbook.xml", "xl/_rels/workbook.xml.rels", "xl/styles.xml",
		"xl/worksheets/sheet1.xml", "xl/worksheets/sheet2.xml",
	}
	for _, name := range required {
		if _, ok := files[name]; !ok {
			t.Fatalf("missing zip entry %s (have %v)", name, keys(files))
		}
	}
	if !strings.Contains(files["xl/workbook.xml"], `name="摘要"`) || !strings.Contains(files["xl/workbook.xml"], `name="事件明细"`) {
		t.Fatalf("workbook sheet names missing: %s", files["xl/workbook.xml"])
	}
	if strings.Count(files["xl/workbook.xml"], `<sheet `) != 2 {
		t.Fatalf("expected 2 sheets: %s", files["xl/workbook.xml"])
	}
	ct := files["[Content_Types].xml"]
	for _, part := range []string{"/xl/workbook.xml", "/xl/styles.xml", "/xl/worksheets/sheet1.xml", "/xl/worksheets/sheet2.xml", "/docProps/core.xml"} {
		if !strings.Contains(ct, part) {
			t.Fatalf("content types missing %s", part)
		}
	}
	rels := files["xl/_rels/workbook.xml.rels"]
	if !strings.Contains(rels, "worksheets/sheet1.xml") || !strings.Contains(rels, "styles.xml") {
		t.Fatalf("workbook rels incomplete: %s", rels)
	}
	sheet1 := files["xl/worksheets/sheet1.xml"]
	if !strings.Contains(sheet1, `<pane ySplit="1"`) || !strings.Contains(sheet1, `state="frozen"`) {
		t.Fatalf("sheet1 header freeze pane missing: %s", sheet1)
	}
	if !strings.Contains(sheet1, `<autoFilter ref="A1:B6"/>`) {
		t.Fatalf("sheet1 autoFilter missing: %s", sheet1)
	}
	if !strings.Contains(sheet1, `t="inlineStr"`) || !strings.Contains(sheet1, `s="1"`) {
		t.Fatalf("sheet1 inline strings/header style missing")
	}
	if !strings.Contains(sheet1, "报表名称") || !strings.Contains(sheet1, "周报 &amp; &lt;测试&gt;") {
		t.Fatalf("sheet1 escaping/text wrong: %s", sheet1)
	}
	if !strings.Contains(sheet1, `<v>42</v>`) || !strings.Contains(sheet1, `<v>83.33</v>`) {
		t.Fatalf("sheet1 numeric cells missing: %s", sheet1)
	}
	if !strings.Contains(sheet1, ">是<") {
		t.Fatalf("boolean should render as 是: %s", sheet1)
	}
	if !strings.Contains(sheet1, `<col min="1" max="1" width=`) {
		t.Fatalf("column widths missing: %s", sheet1)
	}
	sheet2 := files["xl/worksheets/sheet2.xml"]
	if !strings.Contains(sheet2, `<autoFilter ref="A1:C4"/>`) || !strings.Contains(sheet2, `width="18.0"`) {
		t.Fatalf("sheet2 widths/filter wrong: %s", sheet2)
	}
	if !strings.Contains(files["docProps/core.xml"], "测试报表 &amp; &lt;demo&gt;") {
		t.Fatalf("core title not escaped/present: %s", files["docProps/core.xml"])
	}
	if !strings.Contains(files["xl/styles.xml"], `FF1F3A5F`) {
		t.Fatalf("header fill missing in styles")
	}
}

func keys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestColumnName(t *testing.T) {
	cases := map[int]string{0: "A", 1: "B", 25: "Z", 26: "AA", 27: "AB", 51: "AZ", 52: "BA", 701: "ZZ", 702: "AAA", 16383: "XFD"}
	for index, want := range cases {
		if got := ColumnName(index); got != want {
			t.Fatalf("ColumnName(%d)=%s want %s", index, got, want)
		}
	}
}

func TestSafeSheetName(t *testing.T) {
	used := map[string]bool{}
	if got := SafeSheetName("事件[明细]/A:B?*\\", used); strings.ContainsAny(got, "[]:*?/\\") || got == "" {
		t.Fatalf("invalid chars not sanitised: %q", got)
	}
	if got := SafeSheetName("  ", used); got != "Sheet" {
		t.Fatalf("empty name: %q", got)
	}
	long := SafeSheetName(strings.Repeat("长", 40), used)
	if len([]rune(long)) != 31 {
		t.Fatalf("long name not truncated to 31: %d", len([]rune(long)))
	}
	used[long] = true
	dup := SafeSheetName(strings.Repeat("长", 40), used)
	if dup == long || len([]rune(dup)) > 31 || !strings.Contains(dup, " (2)") {
		t.Fatalf("duplicate suffix wrong: %q", dup)
	}
}

func TestBuildEdgeCases(t *testing.T) {
	if _, err := Build(Workbook{}); err == nil {
		t.Fatal("empty workbook should error")
	}
	// Duplicate sheet names are made unique; empty rows/header still produce a valid sheet.
	wb := Workbook{Sheets: []Sheet{
		{Name: "Same", Header: []string{"A"}, Rows: [][]any{{"x"}}},
		{Name: "Same", Header: []string{"A", "B"}, Rows: [][]any{{1.5, nil}, {nil, "y"}}},
		{Name: "Empty"},
	}}
	data, err := Build(wb)
	if err != nil {
		t.Fatalf("edge build: %v", err)
	}
	files := readZip(t, data)
	if strings.Count(files["xl/workbook.xml"], `<sheet `) != 3 {
		t.Fatalf("expected 3 sheets: %s", files["xl/workbook.xml"])
	}
	if !strings.Contains(files["xl/workbook.xml"], `name="Same (2)"`) {
		t.Fatalf("duplicate sheet rename missing: %s", files["xl/workbook.xml"])
	}
	if strings.Contains(files["xl/workbook.xml"], `name="Empty"`) == false {
		t.Fatal("empty sheet missing")
	}
	// Negative / NaN numbers are stored as empty inline strings, not invalid XML.
	data, _ = Build(Workbook{Sheets: []Sheet{{Name: "N", Header: []string{"v"}, Rows: [][]any{{-12.5}}}}})
	files = readZip(t, data)
	if !strings.Contains(files["xl/worksheets/sheet1.xml"], `<v>-12.5</v>`) {
		t.Fatalf("negative number missing")
	}
}

func TestBuildOpensInOpenpyxl(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not available")
	}
	if err := exec.Command(python, "-c", "import openpyxl").Run(); err != nil {
		t.Skip("openpyxl not available")
	}
	data, err := Build(sampleWorkbook())
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	path := filepath.Join(t.TempDir(), "sample.xlsx")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write xlsx: %v", err)
	}
	script := `import sys, openpyxl
wb = openpyxl.load_workbook(sys.argv[1])
assert wb.sheetnames == ['摘要', '事件明细'], wb.sheetnames
a = wb['摘要']; b = wb['事件明细']
assert a['A2'].value == '报表名称', a['A2'].value
assert a['B2'].value == '周报 & <测试>', a['B2'].value
assert a['B3'].value == 42 and a['B4'].value == 83.33
assert a['A1'].font.bold is True
assert b['C2'].value == 0.92 and b['A3'].value == 'evt_2'
assert b.freeze_panes == 'A2'
print('openpyxl-ok', wb.sheetnames)`
	cmd := exec.Command(python, "-c", script, path)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("openpyxl validation failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "openpyxl-ok") {
		t.Fatalf("unexpected openpyxl output: %s", output)
	}
}

func TestSheetFooterWatermark(t *testing.T) {
	data, err := Build(Workbook{Title: "水印", Sheets: []Sheet{{
		Name: "说明", Header: []string{"项目", "内容"}, Rows: [][]any{{"水印", "默认园区 · operator · 2026-12-28 · trc_abc123"}},
		Footer: "默认园区 · operator · 2026-12-28 · trc_abc123",
	}}})
	if err != nil {
		t.Fatalf("build: %v", err)
	}
	ws := readZip(t, data)["xl/worksheets/sheet1.xml"]
	if !strings.Contains(ws, "<headerFooter><oddFooter>&amp;C") || !strings.Contains(ws, "trc_abc123") {
		t.Fatalf("footer watermark missing from sheet xml: %.400s", ws)
	}
	// XML special characters in the footer are escaped.
	data, err = Build(Workbook{Sheets: []Sheet{{Name: "S", Rows: [][]any{{"x"}}, Footer: `A&B <C> "D"`}}})
	if err != nil {
		t.Fatalf("build escaped footer: %v", err)
	}
	ws = readZip(t, data)["xl/worksheets/sheet1.xml"]
	if !strings.Contains(ws, "&amp;CA&amp;B &lt;C&gt;") || strings.Contains(ws, "<C>") || !strings.Contains(ws, "D") {
		t.Fatalf("footer not escaped: %.300s", ws)
	}
}
