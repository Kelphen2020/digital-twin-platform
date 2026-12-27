// Package xlsx is a tiny dependency-free Office Open XML spreadsheet writer
// (P62.0). It supports multiple worksheets, inline strings, numbers, a bold
// header row with frozen pane / auto-filter and column widths — enough for
// operational reports that open in Excel, LibreOffice and openpyxl.
package xlsx

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Sheet is one worksheet: a header row plus data rows. Cell values may be
// string, int/int64, float32/float64, bool or time.Time (formatted).
type Sheet struct {
	Name   string
	Header []string
	Rows   [][]any
	Widths []float64 // optional explicit column widths (characters)
	Footer string    // optional print footer (used for export watermarks)
}

// Workbook describes a workbook to build.
type Workbook struct {
	Title   string
	Creator string
	Created time.Time
	Sheets  []Sheet
}

const (
	nsMain    = "http://schemas.openxmlformats.org/spreadsheetml/2006/main"
	nsRel     = "http://schemas.openxmlformats.org/officeDocument/2006/relationships"
	nsPkgRel  = "http://schemas.openxmlformats.org/package/2006/relationships"
	nsContent = "http://schemas.openxmlformats.org/package/2006/content-types"
)

// ColumnName converts a zero-based column index to A, B, …, Z, AA, AB, …
func ColumnName(index int) string {
	name := ""
	for index >= 0 {
		name = string(rune('A'+index%26)) + name
		index = index/26 - 1
	}
	return name
}

// SafeSheetName sanitises a sheet name: max 31 characters, no []:*?/\ and
// unique against the names already used.
func SafeSheetName(name string, used map[string]bool) string {
	cleaned := strings.TrimSpace(name)
	replacer := strings.NewReplacer("[", "(", "]", ")", ":", "：", "*", "×", "?", "？", "/", "-", "\\", "-")
	cleaned = replacer.Replace(cleaned)
	if cleaned == "" {
		cleaned = "Sheet"
	}
	runes := []rune(cleaned)
	if len(runes) > 31 {
		cleaned = string(runes[:31])
	}
	if used == nil {
		return cleaned
	}
	candidate := cleaned
	for n := 2; used[candidate]; n++ {
		suffix := fmt.Sprintf(" (%d)", n)
		base := cleaned
		if len([]rune(base))+len(suffix) > 31 {
			base = string([]rune(base)[:31-len(suffix)])
		}
		candidate = base + suffix
	}
	return candidate
}

func xmlEscape(value string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(value))
	return buf.String()
}

func normalizeCell(value any) (kind string, text string) {
	switch typed := value.(type) {
	case nil:
		return "", ""
	case string:
		return "s", typed
	case int:
		return "n", strconv.Itoa(typed)
	case int32:
		return "n", strconv.FormatInt(int64(typed), 10)
	case int64:
		return "n", strconv.FormatInt(typed, 10)
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) {
			return "s", ""
		}
		return "n", strconv.FormatFloat(typed, 'f', -1, 64)
	case float32:
		return "n", strconv.FormatFloat(float64(typed), 'f', -1, 32)
	case bool:
		if typed {
			return "s", "是"
		}
		return "s", "否"
	case time.Time:
		return "s", typed.Local().Format("2006-01-02 15:04:05")
	default:
		return "s", fmt.Sprint(typed)
	}
}

func columnWidths(sheet Sheet) []float64 {
	cols := len(sheet.Header)
	if cols == 0 {
		for _, row := range sheet.Rows {
			if len(row) > cols {
				cols = len(row)
			}
		}
	}
	widths := make([]float64, cols)
	for i := 0; i < cols; i++ {
		var width float64
		if i < len(sheet.Widths) && sheet.Widths[i] > 0 {
			width = sheet.Widths[i]
		} else {
			runes := 0
			if i < len(sheet.Header) {
				runes = utf8.RuneCountInString(sheet.Header[i])
			}
			for r, row := range sheet.Rows {
				if r >= 200 {
					break
				}
				if i < len(row) {
					if s, ok := row[i].(string); ok {
						if n := utf8.RuneCountInString(s); n > runes {
							runes = n
						}
					}
				}
			}
			width = float64(runes)*1.7 + 3
		}
		if width < 8 {
			width = 8
		}
		if width > 52 {
			width = 52
		}
		widths[i] = math.Round(width*10) / 10
	}
	return widths
}

func buildSheetXML(sheet Sheet) string {
	widths := columnWidths(sheet)
	cols := len(widths)
	rows := make([][]any, 0, len(sheet.Rows)+1)
	if len(sheet.Header) > 0 {
		header := make([]any, cols)
		for i := range header {
			if i < len(sheet.Header) {
				header[i] = sheet.Header[i]
			}
		}
		rows = append(rows, header)
	}
	for _, row := range sheet.Rows {
		padded := make([]any, cols)
		copy(padded, row)
		rows = append(rows, padded)
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	b.WriteString(`<worksheet xmlns="` + nsMain + `">`)
	lastRow := len(rows)
	if lastRow < 1 {
		lastRow = 1
	}
	if cols < 1 {
		cols = 1
	}
	b.WriteString(fmt.Sprintf(`<dimension ref="A1:%s%d"/>`, ColumnName(cols-1), lastRow))
	b.WriteString(`<sheetViews><sheetView workbookViewId="0">`)
	if len(sheet.Header) > 0 {
		b.WriteString(`<pane ySplit="1" topLeftCell="A2" activePane="bottomLeft" state="frozen"/>`)
		b.WriteString(`<selection pane="bottomLeft" activeCell="A2" sqref="A2"/>`)
	}
	b.WriteString(`</sheetView></sheetViews><sheetFormatPr defaultRowHeight="15"/>`)
	if len(widths) > 0 {
		b.WriteString(`<cols>`)
		for i, width := range widths {
			b.WriteString(fmt.Sprintf(`<col min="%d" max="%d" width="%.1f" customWidth="1"/>`, i+1, i+1, width))
		}
		b.WriteString(`</cols>`)
	}
	b.WriteString(`<sheetData>`)
	for rowIndex, row := range rows {
		r := rowIndex + 1
		b.WriteString(fmt.Sprintf(`<row r="%d">`, r))
		for colIndex, value := range row {
			kind, text := normalizeCell(value)
			if kind == "" || text == "" {
				continue
			}
			ref := fmt.Sprintf("%s%d", ColumnName(colIndex), r)
			style := ""
			if rowIndex == 0 && len(sheet.Header) > 0 {
				style = ` s="1"`
			}
			if kind == "n" {
				b.WriteString(fmt.Sprintf(`<c r="%s"%s><v>%s</v></c>`, ref, style, text))
			} else {
				b.WriteString(fmt.Sprintf(`<c r="%s"%s t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, ref, style, xmlEscape(text)))
			}
		}
		b.WriteString(`</row>`)
	}
	b.WriteString(`</sheetData>`)
	if len(sheet.Header) > 0 && len(rows) > 1 && cols > 0 {
		b.WriteString(fmt.Sprintf(`<autoFilter ref="A1:%s%d"/>`, ColumnName(cols-1), len(rows)))
	}
	if sheet.Footer != "" {
		// Excel limits footers to 255 characters; keep the watermark printable.
		footer := []rune(sheet.Footer)
		if len(footer) > 255 {
			footer = footer[:255]
		}
		// OOXML footer content uses formatting codes: "&C" = centered text.
		b.WriteString(`<headerFooter><oddFooter>&amp;C` + xmlEscape(string(footer)) + `</oddFooter></headerFooter>`)
	}
	b.WriteString(`</worksheet>`)
	return b.String()
}

const stylesXML = `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
	`<styleSheet xmlns="` + nsMain + `">
<fonts count="2"><font><sz val="11"/><color theme="1"/><name val="Calibri"/><family val="2"/></font><font><b/><sz val="11"/><color rgb="FFFFFFFF"/><name val="Calibri"/><family val="2"/></font></fonts>
<fills count="3"><fill><patternFill patternType="none"/></fill><fill><patternFill patternType="gray125"/></fill><fill><patternFill patternType="solid"><fgColor rgb="FF1F3A5F"/><bgColor indexed="64"/></patternFill></fill></fills>
<borders count="1"><border><left/><right/><top/><bottom/><diagonal/></border></borders>
<cellStyleXfs count="1"><xf numFmtId="0" fontId="0" fillId="0" borderId="0"/></cellStyleXfs>
<cellXfs count="2"><xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/><xf numFmtId="0" fontId="1" fillId="2" borderId="0" xfId="0" applyFont="1" applyFill="1" applyAlignment="1"><alignment vertical="center"/></xf></cellXfs>
<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles>
</styleSheet>`

// Build renders the workbook as xlsx bytes.
func Build(workbook Workbook) ([]byte, error) {
	if len(workbook.Sheets) == 0 {
		return nil, fmt.Errorf("workbook needs at least one sheet")
	}
	created := workbook.Created
	if created.IsZero() {
		created = time.Now().UTC()
	}
	creator := workbook.Creator
	if creator == "" {
		creator = "digital-twin-platform"
	}
	used := map[string]bool{}
	sheetNames := make([]string, len(workbook.Sheets))
	for i, sheet := range workbook.Sheets {
		name := SafeSheetName(sheet.Name, used)
		used[name] = true
		sheetNames[i] = name
	}

	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	writeEntry := func(name, content string) error {
		writer, err := archive.Create(name)
		if err != nil {
			return err
		}
		_, err = writer.Write([]byte(content))
		return err
	}

	// [Content_Types].xml
	var ct strings.Builder
	ct.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	ct.WriteString(`<Types xmlns="` + nsContent + `">`)
	ct.WriteString(`<Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>`)
	ct.WriteString(`<Default Extension="xml" ContentType="application/xml"/>`)
	ct.WriteString(`<Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>`)
	ct.WriteString(`<Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`)
	for i := range workbook.Sheets {
		ct.WriteString(fmt.Sprintf(`<Override PartName="/xl/worksheets/sheet%d.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, i+1))
	}
	ct.WriteString(`<Override PartName="/docProps/core.xml" ContentType="application/vnd.openxmlformats-package.core-properties+xml"/>`)
	ct.WriteString(`<Override PartName="/docProps/app.xml" ContentType="application/vnd.openxmlformats-officedocument.extended-properties+xml"/>`)
	ct.WriteString(`</Types>`)
	if err := writeEntry("[Content_Types].xml", ct.String()); err != nil {
		return nil, err
	}

	// _rels/.rels
	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<Relationships xmlns="` + nsPkgRel + `">` +
		`<Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>` +
		`<Relationship Id="rId2" Type="http://schemas.openxmlformats.org/package/2006/relationships/metadata/core-properties" Target="docProps/core.xml"/>` +
		`<Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/extended-properties" Target="docProps/app.xml"/>` +
		`</Relationships>`
	if err := writeEntry("_rels/.rels", rels); err != nil {
		return nil, err
	}

	// docProps
	title := workbook.Title
	if title == "" {
		title = "report"
	}
	createdText := created.UTC().Format(time.RFC3339)
	core := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<cp:coreProperties xmlns:cp="http://schemas.openxmlformats.org/package/2006/metadata/core-properties" xmlns:dc="http://purl.org/dc/elements/1.1/" xmlns:dcterms="http://purl.org/dc/terms/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance">` +
		`<dc:title>` + xmlEscape(title) + `</dc:title><dc:creator>` + xmlEscape(creator) + `</dc:creator>` +
		`<cp:lastModifiedBy>` + xmlEscape(creator) + `</cp:lastModifiedBy>` +
		`<dcterms:created xsi:type="dcterms:W3CDTF">` + createdText + `</dcterms:created>` +
		`<dcterms:modified xsi:type="dcterms:W3CDTF">` + createdText + `</dcterms:modified>` +
		`</cp:coreProperties>`
	if err := writeEntry("docProps/core.xml", core); err != nil {
		return nil, err
	}
	app := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n" +
		`<Properties xmlns="http://schemas.openxmlformats.org/officeDocument/2006/extended-properties"><Application>digital-twin-platform</Application></Properties>`
	if err := writeEntry("docProps/app.xml", app); err != nil {
		return nil, err
	}

	// xl/workbook.xml + rels
	var wb strings.Builder
	wb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	wb.WriteString(`<workbook xmlns="` + nsMain + `" xmlns:r="` + nsRel + `"><sheets>`)
	for i, name := range sheetNames {
		wb.WriteString(fmt.Sprintf(`<sheet name="%s" sheetId="%d" r:id="rId%d"/>`, xmlEscape(name), i+1, i+1))
	}
	wb.WriteString(`</sheets></workbook>`)
	if err := writeEntry("xl/workbook.xml", wb.String()); err != nil {
		return nil, err
	}
	var wbRels strings.Builder
	wbRels.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	wbRels.WriteString(`<Relationships xmlns="` + nsPkgRel + `">`)
	for i := range workbook.Sheets {
		wbRels.WriteString(fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet%d.xml"/>`, i+1, i+1))
	}
	styleRelID := len(workbook.Sheets) + 1
	wbRels.WriteString(fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`, styleRelID))
	wbRels.WriteString(`</Relationships>`)
	if err := writeEntry("xl/_rels/workbook.xml.rels", wbRels.String()); err != nil {
		return nil, err
	}
	if err := writeEntry("xl/styles.xml", stylesXML); err != nil {
		return nil, err
	}
	for i, sheet := range workbook.Sheets {
		if err := writeEntry(fmt.Sprintf("xl/worksheets/sheet%d.xml", i+1), buildSheetXML(sheet)); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
