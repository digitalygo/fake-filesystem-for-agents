package converter

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"strings"
	"testing"
)

// ── helpers to build valid XLSX in-memory ───────────────────────────────────

// buildXLSX creates a minimal .xlsx file in memory with optional shared strings
// and sheet data. Returns the raw bytes of the ZIP file.
func buildXLSX(t *testing.T, sharedStrings []string, rows [][]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	// [Content_Types].xml
	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	// _rels/.rels
	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	// xl/_rels/workbook.xml.rels
	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	// xl/workbook.xml
	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Sheet1" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// xl/sharedStrings.xml
	if len(sharedStrings) > 0 {
		ssXML := buildSharedStringsXML(sharedStrings)
		writeZipEntry(t, w, "xl/sharedStrings.xml", ssXML)
	}

	// xl/worksheets/sheet1.xml
	sheetXML := buildSheetXML(rows)
	writeZipEntry(t, w, "xl/worksheets/sheet1.xml", sheetXML)

	if err := w.Close(); err != nil {
		t.Fatalf("close zip writer: %v", err)
	}
	return buf.Bytes()
}

func writeZipEntry(t *testing.T, w *zip.Writer, name string, data []byte) {
	t.Helper()
	f, err := w.Create(name)
	if err != nil {
		t.Fatalf("create zip entry %s: %v", name, err)
	}
	if _, err := f.Write(data); err != nil {
		t.Fatalf("write zip entry %s: %v", name, err)
	}
}

func buildSharedStringsXML(strings []string) []byte {
	var sb bytes.Buffer
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sb.WriteString(`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" count="`)
	sb.WriteString(xmlEscapeInt(len(strings)))
	sb.WriteString(`" uniqueCount="`)
	sb.WriteString(xmlEscapeInt(len(strings)))
	sb.WriteString(`">`)
	for _, s := range strings {
		sb.WriteString(`<si><t>`)
		sb.WriteString(xmlEscape(s))
		sb.WriteString(`</t></si>`)
	}
	sb.WriteString(`</sst>`)
	return sb.Bytes()
}

func buildSheetXML(rows [][]string) []byte {
	var sb bytes.Buffer
	sb.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sb.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	sb.WriteString(`<sheetData>`)
	for ri, row := range rows {
		sb.WriteString(`<row r="`)
		sb.WriteString(xmlEscapeInt(ri + 1))
		sb.WriteString(`">`)
		for ci, cell := range row {
			colLetter := colIndexToLetter(ci)
			ref := colLetter + xmlEscapeInt(ri+1)
			sb.WriteString(`<c r="`)
			sb.WriteString(ref)
			sb.WriteString(`" t="str"><v>`)
			sb.WriteString(xmlEscape(cell))
			sb.WriteString(`</v></c>`)
		}
		sb.WriteString(`</row>`)
	}
	sb.WriteString(`</sheetData></worksheet>`)
	return sb.Bytes()
}

func colIndexToLetter(idx int) string {
	return string(rune('A' + idx))
}

func xmlEscape(s string) string {
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return s
	}
	return buf.String()
}

func xmlEscapeInt(n int) string {
	var buf bytes.Buffer
	for _, r := range strings.Split(fmtInt(n), "") {
		buf.WriteString(r)
	}
	return fmtInt(n)
}

func fmtInt(n int) string {
	if n == 0 {
		return "0"
	}
	result := ""
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		result = string(rune('0'+n%10)) + result
		n /= 10
	}
	if neg {
		result = "-" + result
	}
	return result
}

// buildXLSXWithSharedStrings creates an XLSX file with proper shared string references.
func buildXLSXWithSharedStrings(t *testing.T, rows [][]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	// Collect unique strings
	ssMap := make(map[string]int)
	var ssList []string
	for _, row := range rows {
		for _, cell := range row {
			if _, ok := ssMap[cell]; !ok {
				ssMap[cell] = len(ssList)
				ssList = append(ssList, cell)
			}
		}
	}

	// [Content_Types].xml
	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Sheet1" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// Shared strings
	if len(ssList) > 0 {
		ssXML := buildSharedStringsXMLWithCount(ssList)
		writeZipEntry(t, w, "xl/sharedStrings.xml", ssXML)
	}

	// Sheet with shared string references
	sheetXML := buildSheetXMLWithSharedStrings(rows, ssMap)
	writeZipEntry(t, w, "xl/worksheets/sheet1.xml", sheetXML)

	if err := w.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func buildSharedStringsXMLWithCount(ss []string) []byte {
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	buf.WriteString(`<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	for _, s := range ss {
		buf.WriteString(`<si><t>`)
		xml.EscapeText(&buf, []byte(s))
		buf.WriteString(`</t></si>`)
	}
	buf.WriteString(`</sst>`)
	return buf.Bytes()
}

func buildSheetXMLWithSharedStrings(rows [][]string, ssMap map[string]int) []byte {
	var buf bytes.Buffer
	buf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	buf.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for ri, row := range rows {
		buf.WriteString(`<row>`)
		for ci, cell := range row {
			colLetter := colIndexToLetter(ci)
			ref := colLetter + fmtInt(ri+1)
			buf.WriteString(`<c r="`)
			buf.WriteString(ref)
			buf.WriteString(`" t="s"><v>`)
			buf.WriteString(fmtInt(ssMap[cell]))
			buf.WriteString(`</v></c>`)
		}
		buf.WriteString(`</row>`)
	}
	buf.WriteString(`</sheetData></worksheet>`)
	return buf.Bytes()
}

// ── XLSXToCSV tests ─────────────────────────────────────────────────────────

func TestXLSXToCSV_SimpleGrid(t *testing.T) {
	t.Parallel()

	rows := [][]string{
		{"Name", "Age", "City"},
		{"Alice", "30", "NYC"},
		{"Bob", "25", "LA"},
	}
	data := buildXLSXWithSharedStrings(t, rows)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines, got %d:\n%s", len(lines), result)
	}
	if lines[0] != "Name,Age,City" {
		t.Errorf("line 0 = %q, want \"Name,Age,City\"", lines[0])
	}
	if lines[1] != "Alice,30,NYC" {
		t.Errorf("line 1 = %q, want \"Alice,30,NYC\"", lines[1])
	}
	if lines[2] != "Bob,25,LA" {
		t.Errorf("line 2 = %q, want \"Bob,25,LA\"", lines[2])
	}
}

func TestXLSXToCSV_SingleCell(t *testing.T) {
	t.Parallel()

	rows := [][]string{
		{"hello"},
	}
	data := buildXLSXWithSharedStrings(t, rows)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if strings.TrimSpace(result) != "hello" {
		t.Errorf("expected 'hello', got %q", result)
	}
}

func TestXLSXToCSV_EmptySheet(t *testing.T) {
	t.Parallel()

	data := buildXLSXWithSharedStrings(t, nil)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result != "" {
		t.Errorf("expected empty string, got %q", result)
	}
}

func TestXLSXToCSV_EmptyRows(t *testing.T) {
	t.Parallel()

	rows := [][]string{
		{}, // empty row
		{"a", "b"},
	}
	data := buildXLSXWithSharedStrings(t, rows)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// sheetToCSV produces "\na,b\n" — TrimSpace strips leading newline.
	// Split without TrimSpace: ["", "a,b", ""]
	lines := strings.Split(result, "\n")
	nonEmpty := 0
	hasAB := false
	for _, l := range lines {
		if l != "" {
			nonEmpty++
			if l == "a,b" {
				hasAB = true
			}
		}
	}
	if nonEmpty != 1 || !hasAB {
		t.Fatalf("expected 1 non-empty line 'a,b', got %d non-empty: %q", nonEmpty, result)
	}
}

func TestXLSXToCSV_NumericStrings(t *testing.T) {
	t.Parallel()

	rows := [][]string{
		{"ID", "Value"},
		{"1", "100"},
		{"2", "200"},
	}
	data := buildXLSXWithSharedStrings(t, rows)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 lines, got %d", len(lines))
	}
	if lines[0] != "ID,Value" {
		t.Errorf("line 0 = %q", lines[0])
	}
}

func TestXLSXToCSV_SpecialCharacters(t *testing.T) {
	t.Parallel()

	rows := [][]string{
		{"text with comma, here", "normal"},
		{`text with "quotes"`, "ok"},
		{"line\nbreak", "test"},
	}
	data := buildXLSXWithSharedStrings(t, rows)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// CSV output: quoted fields with embedded newlines produce more raw lines.
	// Just verify key content patterns are present.
	if !strings.Contains(result, `"text with comma, here"`) {
		t.Errorf("expected quoted comma cell, got %q", result)
	}
	if !strings.Contains(result, `"text with ""quotes"""`) {
		t.Errorf("expected escaped quotes, got %q", result)
	}
	if !strings.Contains(result, "\"line\nbreak\"") {
		t.Errorf("expected quoted newline cell, got %q", result)
	}
}

func TestXLSXToCSV_LargeSheet(t *testing.T) {
	t.Parallel()

	rows := make([][]string, 100)
	for i := range rows {
		rows[i] = []string{fmtInt(i), fmtInt(i * 2), fmtInt(i * 3)}
	}
	data := buildXLSXWithSharedStrings(t, rows)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) != 100 {
		t.Errorf("expected 100 lines, got %d", len(lines))
	}
}

func TestXLSXToCSV_NoSharedStrings(t *testing.T) {
	t.Parallel()

	// Build XLSX with inline strings (t="str") — no shared strings file
	rows := [][]string{
		{"col1", "col2"},
		{"val1", "val2"},
	}
	data := buildXLSXWithInlineStrings(t, rows)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d:\n%s", len(lines), result)
	}
	if lines[0] != "col1,col2" {
		t.Errorf("line 0 = %q", lines[0])
	}
	if lines[1] != "val1,val2" {
		t.Errorf("line 1 = %q", lines[1])
	}
}

func buildXLSXWithInlineStrings(t *testing.T, rows [][]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Sheet1" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// Sheet with inline strings (t="str")
	var sheetBuf bytes.Buffer
	sheetBuf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sheetBuf.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for ri, row := range rows {
		sheetBuf.WriteString(`<row>`)
		for ci, cell := range row {
			colLetter := colIndexToLetter(ci)
			ref := colLetter + fmtInt(ri+1)
			sheetBuf.WriteString(`<c r="`)
			sheetBuf.WriteString(ref)
			sheetBuf.WriteString(`" t="str"><v>`)
			xml.EscapeText(&sheetBuf, []byte(cell))
			sheetBuf.WriteString(`</v></c>`)
		}
		sheetBuf.WriteString(`</row>`)
	}
	sheetBuf.WriteString(`</sheetData></worksheet>`)
	writeZipEntry(t, w, "xl/worksheets/sheet1.xml", sheetBuf.Bytes())

	if err := w.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestXLSXToCSV_InvalidZip(t *testing.T) {
	t.Parallel()

	_, err := XLSXToCSV([]byte("not a zip file at all"))
	if err == nil {
		t.Fatal("expected error for invalid zip")
	}
	if !strings.Contains(err.Error(), "xlsx") {
		t.Errorf("expected xlsx in error, got: %v", err)
	}
}

func TestXLSXToCSV_EmptyData(t *testing.T) {
	t.Parallel()

	_, err := XLSXToCSV([]byte{})
	if err == nil {
		t.Fatal("expected error for empty data")
	}
}

func TestXLSXToCSV_MultipleRows(t *testing.T) {
	t.Parallel()

	rows := [][]string{
		{"A", "B", "C", "D", "E"},
		{"1", "2", "3", "4", "5"},
		{"6", "7", "8", "9", "10"},
		{"11", "12", "13", "14", "15"},
	}
	data := buildXLSXWithSharedStrings(t, rows)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) != 4 {
		t.Fatalf("expected 4 lines, got %d", len(lines))
	}
	expectedLast := "11,12,13,14,15"
	if lines[3] != expectedLast {
		t.Errorf("last line = %q, want %q", lines[3], expectedLast)
	}
}

// ── CSV escaping tests ──────────────────────────────────────────────────────

func TestCSVEscape_NoSpecialChars(t *testing.T) {
	t.Parallel()
	if csvEscape("hello") != "hello" {
		t.Errorf("expected unchanged")
	}
}

func TestCSVEscape_WithComma(t *testing.T) {
	t.Parallel()
	result := csvEscape("hello,world")
	if result != `"hello,world"` {
		t.Errorf("expected quoted, got %q", result)
	}
}

func TestCSVEscape_WithQuotes(t *testing.T) {
	t.Parallel()
	result := csvEscape(`say "hello"`)
	if result != `"say ""hello"""` {
		t.Errorf("expected escaped quotes, got %q", result)
	}
}

func TestCSVEscape_WithNewline(t *testing.T) {
	t.Parallel()
	result := csvEscape("line1\nline2")
	if !strings.HasPrefix(result, `"`) || !strings.HasSuffix(result, `"`) {
		t.Errorf("expected quoted, got %q", result)
	}
}

func TestCSVEscape_AlreadyQuoted(t *testing.T) {
	t.Parallel()
	// csvEscape doesn't check for existing quotes — it treats the content as-is
	result := csvEscape(`"already"`)
	// Contains quotes → will be escaped and wrapped
	if !strings.Contains(result, `""already""`) {
		t.Errorf("expected double-escaped, got %q", result)
	}
}

// ── xlsxToCSV with alternate sheet name tests ───────────────────────────────

func TestXLSXToCSV_AlternateSheetName(t *testing.T) {
	t.Parallel()

	data := buildXLSXWithAlternateSheet(t, "MyData", [][]string{
		{"Header"},
		{"Value"},
	})
	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d", len(lines))
	}
	if lines[0] != "Header" {
		t.Errorf("line 0 = %q", lines[0])
	}
}

func buildXLSXWithAlternateSheet(t *testing.T, sheetName string, rows [][]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet2.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet2.xml"/>
  <Relationship Id="rId3" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="` + sheetName + `" sheetId="1" r:id="rId2"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// Shared strings
	ssList := []string{}
	for _, row := range rows {
		ssList = append(ssList, row...)
	}
	if len(ssList) > 0 {
		ssXML := buildSharedStringsXMLWithCount(ssList)
		writeZipEntry(t, w, "xl/sharedStrings.xml", ssXML)
	}

	// Sheet as sheet2.xml (not sheet1.xml)
	ssMap := make(map[string]int)
	for i, s := range ssList {
		if _, ok := ssMap[s]; !ok {
			ssMap[s] = i
		}
	}
	sheetXML := buildSheetXMLWithSharedStrings(rows, ssMap)
	writeZipEntry(t, w, "xl/worksheets/sheet2.xml", sheetXML)

	if err := w.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestXLSXToCSV_NumericValues(t *testing.T) {
	t.Parallel()

	data := buildXLSXWithNumericValues(t, [][]string{
		{"1", "2", "3"},
		{"4", "5", "6"},
	})
	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d:\n%s", len(lines), result)
	}
	// Numeric cells without t="s" use V directly
	if !strings.Contains(lines[0], "1") {
		t.Errorf("line 0 = %q, expected to contain 1", lines[0])
	}
}

func buildXLSXWithNumericValues(t *testing.T, rows [][]string) []byte {
	t.Helper()

	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Sheet1" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// Sheet with numeric cells (no t attribute)
	var sheetBuf bytes.Buffer
	sheetBuf.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`)
	sheetBuf.WriteString(`<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	for ri, row := range rows {
		sheetBuf.WriteString(`<row>`)
		for ci, cell := range row {
			colLetter := colIndexToLetter(ci)
			ref := colLetter + fmtInt(ri+1)
			sheetBuf.WriteString(`<c r="`)
			sheetBuf.WriteString(ref)
			sheetBuf.WriteString(`"><v>`)
			xml.EscapeText(&sheetBuf, []byte(cell))
			sheetBuf.WriteString(`</v></c>`)
		}
		sheetBuf.WriteString(`</row>`)
	}
	sheetBuf.WriteString(`</sheetData></worksheet>`)
	writeZipEntry(t, w, "xl/worksheets/sheet1.xml", sheetBuf.Bytes())

	if err := w.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

func TestXLSXToCSV_SharedStringOutOfBounds(t *testing.T) {
	t.Parallel()

	data := buildXLSXWithBadSharedStringRef(t)
	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Should still produce output, with empty cell for bad ref
	if result == "" {
		t.Error("expected non-empty result even with bad ref")
	}
}

func buildXLSXWithBadSharedStringRef(t *testing.T) []byte {
	t.Helper()

	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Sheet1" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// Only 1 shared string
	ssXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <si><t>only</t></si>
</sst>`
	writeZipEntry(t, w, "xl/sharedStrings.xml", []byte(ssXML))

	// Sheet with a shared string ref that is out of bounds (99)
	sheetXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row>
      <c r="A1" t="s"><v>99</v></c>
      <c r="B1" t="s"><v>0</v></c>
    </row>
  </sheetData>
</worksheet>`
	writeZipEntry(t, w, "xl/worksheets/sheet1.xml", []byte(sheetXML))

	if err := w.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

// ── cellValue edge cases ────────────────────────────────────────────────────

func TestCellValue_NegativeIndex(t *testing.T) {
	t.Parallel()
	result := cellValue(xlsxCell{T: "s", V: "-1"}, []string{"a", "b"})
	if result != "" {
		t.Errorf("expected empty for negative index, got %q", result)
	}
}

func TestCellValue_NonNumericSIndex(t *testing.T) {
	t.Parallel()
	result := cellValue(xlsxCell{T: "s", V: "abc"}, []string{"a", "b"})
	if result != "" {
		t.Errorf("expected empty for non-numeric index, got %q", result)
	}
}

func TestCellValue_InlineStringSpecialChars(t *testing.T) {
	t.Parallel()
	result := cellValue(xlsxCell{T: "str", V: `has,comma`}, nil)
	if result != `"has,comma"` {
		t.Errorf("expected escaped, got %q", result)
	}
}

func TestCellValue_InlineStringQuotes(t *testing.T) {
	t.Parallel()
	result := cellValue(xlsxCell{T: "str", V: `say "hi"`}, nil)
	if !strings.Contains(result, `""`) {
		t.Errorf("expected escaped quotes, got %q", result)
	}
}

func TestSheetToCSV_NilWorksheet(t *testing.T) {
	t.Parallel()
	result := sheetToCSV(nil, nil)
	if result != "" {
		t.Errorf("expected empty for nil worksheet, got %q", result)
	}
}

func TestSheetToCSV_NilRows(t *testing.T) {
	t.Parallel()
	result := sheetToCSV(&xlsxWorksheet{Rows: nil}, nil)
	if result != "" {
		t.Errorf("expected empty for nil rows, got %q", result)
	}
}

// ── firstSheetName edge cases ──────────────────────────────────────────────

func TestXLSXToCSV_NoSheets(t *testing.T) {
	t.Parallel()

	data := buildXLSXNoSheets(t)
	_, err := XLSXToCSV(data)
	if err == nil {
		t.Fatal("expected error for XLSX with no sheets")
	}
	if !strings.Contains(err.Error(), "no sheets") {
		t.Errorf("expected 'no sheets' in error, got: %v", err)
	}
}

func buildXLSXNoSheets(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	// Workbook with NO sheets
	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	w.Close()
	return buf.Bytes()
}

func TestXLSXToCSV_Sheet1NotDefault(t *testing.T) {
	t.Parallel()

	// Sheet with rId that doesn't have "rId" prefix → defaults to sheet1.xml
	data := buildXLSXWithNonStandardRID(t)
	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result, "hello") {
		t.Errorf("expected 'hello' in result, got: %q", result)
	}
}

func buildXLSXWithNonStandardRID(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="xyz" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	// Workbook with a sheet whose r:id doesn't start with "rId" → should fall through to default
	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Data" sheetId="1" r:id="xyz"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// sheet1.xml exists
	sheet := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row>
      <c r="A1" t="str"><v>hello</v></c>
    </row>
  </sheetData>
</worksheet>`
	writeZipEntry(t, w, "xl/worksheets/sheet1.xml", []byte(sheet))

	w.Close()
	return buf.Bytes()
}

func TestXLSXToCSV_NoSheet1AndNoWorkbook(t *testing.T) {
	t.Parallel()

	data := buildXLSXNoWorkbookRels(t)
	_, err := XLSXToCSV(data)
	if err == nil {
		t.Fatal("expected error for XLSX with no workbook rels")
	}
}

func buildXLSXNoWorkbookRels(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	// No workbook rels → sheet1.xml not registered in Content_Types → readSheetData tries xl/workbook.xml
	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Data" sheetId="1" r:id="rId99"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// No worksheet files at all — firstSheetName tries xl/workbook.xml, finds rId99,
	// tries xl/worksheets/sheet99.xml which doesn't exist
	w.Close()
	return buf.Bytes()
}

// ── sharedStrings with runs ─────────────────────────────────────────────────

func TestXLSXToCSV_SharedStringsWithRuns(t *testing.T) {
	t.Parallel()

	data := buildXLSXWithRichText(t, [][]string{
		{"bold text here", "normal"},
		{"another", "cell"},
	})
	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(result), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d: %q", len(lines), result)
	}
	if lines[0] != "bold text here,normal" {
		t.Errorf("line 0 = %q, want \"bold text here,normal\"", lines[0])
	}
}

func buildXLSXWithRichText(t *testing.T, rows [][]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Sheet1" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// Shared strings with runs (rich text)
	ssXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <si>
    <r><t>bold</t></r>
    <r><t> text</t></r>
    <r><t> here</t></r>
  </si>
  <si><t>normal</t></si>
  <si><t>another</t></si>
  <si><t>cell</t></si>
</sst>`
	writeZipEntry(t, w, "xl/sharedStrings.xml", []byte(ssXML))

	// Sheet referencing shared strings by index
	sheetXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row>
      <c r="A1" t="s"><v>0</v></c>
      <c r="B1" t="s"><v>1</v></c>
    </row>
    <row>
      <c r="A2" t="s"><v>2</v></c>
      <c r="B2" t="s"><v>3</v></c>
    </row>
  </sheetData>
</worksheet>`
	writeZipEntry(t, w, "xl/worksheets/sheet1.xml", []byte(sheetXML))

	w.Close()
	return buf.Bytes()
}

// ── corrupt XML tests ───────────────────────────────────────────────────────

func TestXLSXToCSV_CorruptSharedStrings(t *testing.T) {
	t.Parallel()

	data := buildXLSXWithCorruptSS(t)
	_, err := XLSXToCSV(data)
	if err == nil {
		t.Fatal("expected error for corrupt shared strings")
	}
	if !strings.Contains(err.Error(), "shared strings") {
		t.Errorf("expected 'shared strings' in error, got: %v", err)
	}
}

func buildXLSXWithCorruptSS(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
  <Override PartName="/xl/sharedStrings.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sharedStrings+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
  <Relationship Id="rId2" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/sharedStrings" Target="sharedStrings.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Sheet1" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// Corrupt shared strings XML
	writeZipEntry(t, w, "xl/sharedStrings.xml", []byte("this is not xml<<<"))

	sheetXML := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">
  <sheetData>
    <row><c r="A1" t="s"><v>0</v></c></row>
  </sheetData>
</worksheet>`
	writeZipEntry(t, w, "xl/worksheets/sheet1.xml", []byte(sheetXML))

	w.Close()
	return buf.Bytes()
}

func TestXLSXToCSV_CorruptSheetData(t *testing.T) {
	t.Parallel()

	data := buildXLSXWithCorruptSheet(t)
	_, err := XLSXToCSV(data)
	if err == nil {
		t.Fatal("expected error for corrupt sheet data")
	}
	// Error from readSheetData should include "sheet data" or "xlsx"
	if !strings.Contains(err.Error(), "sheet data") && !strings.Contains(err.Error(), "xlsx") {
		t.Errorf("expected 'sheet data' or 'xlsx' in error, got: %v", err)
	}
}

func buildXLSXWithCorruptSheet(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
  <Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/>
  <Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	wbRels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/>
</Relationships>`
	writeZipEntry(t, w, "xl/_rels/workbook.xml.rels", []byte(wbRels))

	wb := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"
          xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships">
  <sheets>
    <sheet name="Sheet1" sheetId="1" r:id="rId1"/>
  </sheets>
</workbook>`
	writeZipEntry(t, w, "xl/workbook.xml", []byte(wb))

	// Corrupt sheet XML
	writeZipEntry(t, w, "xl/worksheets/sheet1.xml", []byte("<<<bad xml>>>"))

	w.Close()
	return buf.Bytes()
}

func TestXLSXToCSV_MissingWorkbook(t *testing.T) {
	t.Parallel()

	data := buildXLSXMissingWorkbook(t)
	_, err := XLSXToCSV(data)
	if err == nil {
		t.Fatal("expected error for missing workbook")
	}
}

func buildXLSXMissingWorkbook(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)

	ct := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types">
  <Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/>
  <Default Extension="xml" ContentType="application/xml"/>
</Types>`
	writeZipEntry(t, w, "[Content_Types].xml", []byte(ct))

	rels := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
  <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/>
</Relationships>`
	writeZipEntry(t, w, "_rels/.rels", []byte(rels))

	// No workbook.xml at all

	w.Close()
	return buf.Bytes()
}

// ── convertDocument with xlsx ───────────────────────────────────────────────

func TestXLSXToCSV_ValidButNoContent(t *testing.T) {
	t.Parallel()

	// XLSX with a sheet that has no rows
	rows := [][]string{}
	data := buildXLSXWithSharedStrings(t, rows)

	result, err := XLSXToCSV(data)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result != "" {
		t.Errorf("expected empty, got %q", result)
	}
}
