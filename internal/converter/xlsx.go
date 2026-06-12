package converter

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// Hard caps on XLSX XML reads prevent unbounded zip entry expansion.
const (
	// maxSharedStringsXMLBytes caps sharedStrings.xml to 50 MB.
	maxSharedStringsXMLBytes = 50 << 20
	// maxSheetXMLBytes caps a single sheet XML to 100 MB.
	maxSheetXMLBytes = 100 << 20
	// maxWorkbookXMLBytes caps workbook.xml to 1 MB.
	maxWorkbookXMLBytes = 1 << 20
)

// XLSXToCSV reads an XLSX file from data and returns its first sheet as CSV.
func XLSXToCSV(data []byte) (string, error) {
	return xlsxToCSV(bytes.NewReader(data), int64(len(data)))
}

// xlsxToCSV reads an XLSX file from r and returns its first sheet as CSV text.
func xlsxToCSV(r io.ReaderAt, size int64) (string, error) {
	zr, err := zip.NewReader(r, size)
	if err != nil {
		return "", fmt.Errorf("xlsx: cannot open zip: %w", err)
	}

	sharedStrings, err := readSharedStrings(zr)
	if err != nil {
		return "", fmt.Errorf("xlsx: shared strings: %w", err)
	}

	sheetData, err := readSheetData(zr)
	if err != nil {
		return "", fmt.Errorf("xlsx: sheet data: %w", err)
	}

	return sheetToCSV(sheetData, sharedStrings), nil
}

type xlsxSST struct {
	XMLName xml.Name     `xml:"sst"`
	Strings []xlsxString `xml:"si"`
}

type xlsxString struct {
	T    string `xml:"t"`
	Runs []struct {
		T string `xml:",chardata"`
	} `xml:"r>t"`
}

type xlsxWorksheet struct {
	XMLName xml.Name  `xml:"worksheet"`
	Rows    []xlsxRow `xml:"sheetData>row"`
}

type xlsxRow struct {
	Cells []xlsxCell `xml:"c"`
}

type xlsxCell struct {
	Ref string `xml:"r,attr"`
	T   string `xml:"t,attr"`
	V   string `xml:"v"`
}

func readSharedStrings(zr *zip.Reader) ([]string, error) {
	f, err := zr.Open("xl/sharedStrings.xml")
	if err != nil {
		return nil, nil
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxSharedStringsXMLBytes))
	if err != nil {
		return nil, err
	}

	var sst xlsxSST
	if err := xml.Unmarshal(data, &sst); err != nil {
		return nil, err
	}

	result := make([]string, len(sst.Strings))
	for i, si := range sst.Strings {
		if len(si.Runs) > 0 {
			var parts []string
			for _, r := range si.Runs {
				parts = append(parts, r.T)
			}
			result[i] = strings.Join(parts, "")
		} else {
			result[i] = si.T
		}
	}
	return result, nil
}

func readSheetData(zr *zip.Reader) (*xlsxWorksheet, error) {
	f, err := zr.Open("xl/worksheets/sheet1.xml")
	if err != nil {
		sheetName, err := firstSheetName(zr)
		if err != nil {
			return nil, err
		}
		f, err = zr.Open(sheetName)
		if err != nil {
			return nil, fmt.Errorf("xlsx: cannot open sheet: %w", err)
		}
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxSheetXMLBytes))
	if err != nil {
		return nil, err
	}

	var ws xlsxWorksheet
	if err := xml.Unmarshal(data, &ws); err != nil {
		return nil, err
	}
	return &ws, nil
}

func firstSheetName(zr *zip.Reader) (string, error) {
	f, err := zr.Open("xl/workbook.xml")
	if err != nil {
		return "", err
	}
	defer f.Close()

	data, err := io.ReadAll(io.LimitReader(f, maxWorkbookXMLBytes))
	if err != nil {
		return "", err
	}

	type workbookXML struct {
		Sheets []struct {
			Name    string `xml:"name,attr"`
			SheetID string `xml:"sheetId,attr"`
			RID     string `xml:"http://schemas.openxmlformats.org/officeDocument/2006/relationships id,attr"`
		} `xml:"sheets>sheet"`
	}
	var wb workbookXML
	if err := xml.Unmarshal(data, &wb); err != nil {
		return "", err
	}
	if len(wb.Sheets) == 0 {
		return "", fmt.Errorf("xlsx: no sheets found")
	}
	rid := strings.TrimPrefix(wb.Sheets[0].RID, "rId")
	if rid == "" {
		return "xl/worksheets/sheet1.xml", nil
	}
	return "xl/worksheets/sheet" + rid + ".xml", nil
}

func sheetToCSV(ws *xlsxWorksheet, sharedStrings []string) string {
	if ws == nil || len(ws.Rows) == 0 {
		return ""
	}

	var sb strings.Builder
	for _, row := range ws.Rows {
		if len(row.Cells) == 0 {
			sb.WriteString("\n")
			continue
		}
		for i, cell := range row.Cells {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString(cellValue(cell, sharedStrings))
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func cellValue(cell xlsxCell, sharedStrings []string) string {
	v := cell.V
	switch cell.T {
	case "s":
		idx, err := strconv.Atoi(v)
		if err != nil || idx < 0 || idx >= len(sharedStrings) {
			return ""
		}
		val := sharedStrings[idx]
		return csvEscape(val)
	case "str":
		return csvEscape(v)
	default:
		return v
	}
}

func csvEscape(s string) string {
	if strings.ContainsAny(s, ",\"\n") {
		s = strings.ReplaceAll(s, "\"", "\"\"")
		return "\"" + s + "\""
	}
	return s
}
