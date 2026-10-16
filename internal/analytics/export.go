package analytics

import (
	"archive/zip"
	"encoding/csv"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// WriteCSV writes a report as CSV (headers are column keys; the admin
// translates them on screen, spreadsheets keep the keys stable).
func WriteCSV(w io.Writer, res Result, headers []string) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(headers); err != nil {
		return err
	}
	for _, r := range res.Rows {
		rec := make([]string, len(r))
		for i, v := range r {
			if v == nil {
				continue
			}
			rec[i] = fmt.Sprint(v)
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// WriteXLSX writes a minimal Office Open XML workbook: one sheet, inline
// strings, numbers as numbers (no dependency for one sheet).
func WriteXLSX(w io.Writer, res Result, headers []string, sheet string) error {
	z := zip.NewWriter(w)
	add := func(name, body string) error {
		f, err := z.Create(name)
		if err != nil {
			return err
		}
		_, err = io.WriteString(f, body)
		return err
	}
	if err := add("[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/worksheets/sheet1.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/></Types>`); err != nil {
		return err
	}
	if err := add("_rels/.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`); err != nil {
		return err
	}
	if err := add("xl/_rels/workbook.xml.rels", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/sheet1.xml"/></Relationships>`); err != nil {
		return err
	}
	if len(sheet) > 31 {
		sheet = sheet[:31]
	}
	if err := add("xl/workbook.xml", `<?xml version="1.0" encoding="UTF-8" standalone="yes"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="`+xmlEscape(sheet)+`" sheetId="1" r:id="rId1"/></sheets></workbook>`); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData>`)
	row := func(n int, vals []any) {
		b.WriteString(`<row r="` + strconv.Itoa(n) + `">`)
		for i, v := range vals {
			ref := colName(i) + strconv.Itoa(n)
			switch x := v.(type) {
			case nil:
			case int64, float64, int:
				b.WriteString(`<c r="` + ref + `"><v>` + fmt.Sprint(x) + `</v></c>`)
			default:
				b.WriteString(`<c r="` + ref + `" t="inlineStr"><is><t>` + xmlEscape(fmt.Sprint(x)) + `</t></is></c>`)
			}
		}
		b.WriteString(`</row>`)
	}
	hs := make([]any, len(headers))
	for i, h := range headers {
		hs[i] = h
	}
	row(1, hs)
	for i, r := range res.Rows {
		row(i+2, r)
	}
	b.WriteString(`</sheetData></worksheet>`)
	if err := add("xl/worksheets/sheet1.xml", b.String()); err != nil {
		return err
	}
	return z.Close()
}

func colName(i int) string {
	name := ""
	for i >= 0 {
		name = string(rune('A'+i%26)) + name
		i = i/26 - 1
	}
	return name
}

func xmlEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '&':
			b.WriteString("&amp;")
		case '"':
			b.WriteString("&quot;")
		default:
			if r < 0x20 && r != '\t' && r != '\n' && r != '\r' {
				continue // not allowed in XML
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}
