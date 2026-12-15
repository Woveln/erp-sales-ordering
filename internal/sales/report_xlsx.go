package sales

import (
	"archive/zip"
	"bytes"
	"fmt"
	"html"
	"io"
	"slices"
	"strconv"
	"strings"
)

type reportCell struct{ Value, Kind string }
type reportSheet struct {
	Name, Caption string
	Headers       []string
	Widths        []float64
	Rows          [][]reportCell
	Filter        bool
	XML           string
	Hidden        bool
}
type reportBook struct{ Sheets []reportSheet }

func (sheet *reportSheet) text(values ...string) {
	row := make([]reportCell, len(sheet.Headers))
	for i, value := range values {
		row[i] = reportCell{value, "text"}
	}
	sheet.Rows = append(sheet.Rows, row)
}
func (sheet *reportSheet) number(index int, value int64, money bool) {
	kind := "integer"
	if money {
		kind = "money"
	}
	sheet.Rows[len(sheet.Rows)-1][index] = reportCell{strconv.FormatInt(value, 10), kind}
}
func (sheet *reportSheet) decimal(index int, value int64) {
	sheet.Rows[len(sheet.Rows)-1][index] = reportCell{reportMoney(value), "money"}
}
func reportLetter(column int) string {
	out := ""
	for column++; column > 0; column = (column - 1) / 26 {
		out = string(rune('A'+(column-1)%26)) + out
	}
	return out
}
func reportEscape(text string) string { return html.EscapeString(text) }
func (book *reportBook) bytes() ([]byte, error) {
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	var failure error
	put := func(name, body string) error {
		if failure != nil {
			return failure
		}
		writer, err := archive.Create(name)
		if err != nil {
			failure = err
			return err
		}
		_, err = io.WriteString(writer, body)
		failure = err
		return err
	}
	sheets := ""
	rels := `<Relationship Id="styles" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="styles.xml"/>`
	types := ""
	var names []string
	var formats []string
	for i, sheet := range book.Sheets {
		sheetName := fmt.Sprintf("sheet%d.xml", i+1)
		state := ""
		if sheet.Hidden {
			state = ` state="hidden"`
		}
		sheets += fmt.Sprintf(`<sheet name="%s" sheetId="%d" r:id="rId%d"%s/>`, reportEscape(sheet.Name), i+1, i+1, state)
		rels += fmt.Sprintf(`<Relationship Id="rId%d" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/worksheet" Target="worksheets/%s"/>`, i+1, sheetName)
		types += fmt.Sprintf(`<Override PartName="/xl/worksheets/%s" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.worksheet+xml"/>`, sheetName)
		if sheet.XML != "" {
			put("xl/worksheets/"+sheetName, sheet.XML)
			continue
		}
		if len(sheet.Rows) > 1048573 || len(sheet.Headers) > 16384 {
			return nil, fmt.Errorf("sheet exceeds Excel limits")
		}
		widths := ""
		for start := 0; start < len(sheet.Widths); {
			end := start + 1
			for end < len(sheet.Widths) && sheet.Widths[end] == sheet.Widths[start] {
				end++
			}
			widths += fmt.Sprintf(`<col min="%d" max="%d" width="%g" customWidth="1"/>`, start+1, end, sheet.Widths[start]+0.7109375)
			start = end
		}
		selected := ""
		if i == 0 {
			selected = ` tabSelected="1"`
		}
		xmlBody := `<?xml version="1.0" encoding="UTF-8" standalone="yes"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetViews><sheetView workbookViewId="0"` + selected + `><pane ySplit="3" topLeftCell="A4" activePane="bottomLeft" state="frozen"/><selection pane="bottomLeft"/></sheetView></sheetViews><sheetFormatPr defaultRowHeight="15"/>`
		if widths != "" {
			xmlBody += `<cols>` + widths + `</cols>`
		}
		xmlBody += `<sheetData>`
		last := len(sheet.Headers) - 1
		if last < 0 {
			last = 0
		}
		var body strings.Builder
		body.WriteString(xmlBody)
		for index, value := range []string{sheet.Name, sheet.Caption} {
			row := index + 1
			height := ""
			if row == 1 {
				height = ` ht="26.25" customHeight="1"`
			}
			fmt.Fprintf(&body, `<row r="%d"%s><c r="A%d" s="%d" t="inlineStr"><is><t>%s</t></is></c>`, row, height, row, row, reportEscape(value))
			for col := 1; col <= last; col++ {
				fmt.Fprintf(&body, `<c r="%s%d" s="%d"/>`, reportLetter(col), row, row)
			}
			body.WriteString(`</row>`)
		}
		body.WriteString(`<row r="3" ht="21" customHeight="1">`)
		for col, header := range sheet.Headers {
			fmt.Fprintf(&body, `<c r="%s3" s="3" t="inlineStr"><is><t>%s</t></is></c>`, reportLetter(col), reportEscape(header))
		}
		body.WriteString(`</row>`)
		for rowIndex, row := range sheet.Rows {
			fmt.Fprintf(&body, `<row r="%d">`, rowIndex+4)
			for col, cell := range row {
				ref := reportLetter(col) + strconv.Itoa(rowIndex+4)
				kind := cell.Kind
				if kind != "money" && kind != "date" {
					kind = "plain"
				}
				index := slices.Index(formats, kind)
				if index < 0 {
					index = len(formats)
					formats = append(formats, kind)
				}
				style := index + 4
				if cell.Kind == "money" || cell.Kind == "date" || cell.Kind == "integer" {
					fmt.Fprintf(&body, `<c r="%s" s="%d"><v>%s</v></c>`, ref, style, cell.Value)
				} else if cell.Value == "" {
					fmt.Fprintf(&body, `<c r="%s" s="%d"/>`, ref, style)
				} else {
					fmt.Fprintf(&body, `<c r="%s" s="%d" t="inlineStr"><is><t xml:space="preserve">%s</t></is></c>`, ref, style, reportEscape(cell.Value))
				}
			}
			body.WriteString(`</row>`)
		}
		body.WriteString(`</sheetData>`)
		if sheet.Filter && len(sheet.Headers) > 0 {
			fmt.Fprintf(&body, `<autoFilter ref="A3:%s%d"/>`, reportLetter(last), len(sheet.Rows)+3)
			names = append(names, fmt.Sprintf(`<definedName name="_xlnm._FilterDatabase" localSheetId="%d" hidden="1">%s!$A$3:$%s$%d</definedName>`, i, reportEscape(sheet.Name), reportLetter(last), len(sheet.Rows)+3))
		}
		fmt.Fprintf(&body, `<mergeCells count="2"><mergeCell ref="A1:%s1"/><mergeCell ref="A2:%s2"/></mergeCells></worksheet>`, reportLetter(last), reportLetter(last))
		if err := put("xl/worksheets/"+sheetName, body.String()); err != nil {
			return nil, err
		}
	}
	_ = put("xl/styles.xml", reportStyles(len(book.Sheets) > 0 && book.Sheets[0].XML != "", formats))
	defined := ""
	if len(names) > 0 {
		slices.SortFunc(names, func(left, right string) int {
			return strings.Compare(strings.SplitN(left, ">", 2)[1], strings.SplitN(right, ">", 2)[1])
		})
		defined = `<definedNames>` + strings.Join(names, "") + `</definedNames>`
	}
	_ = put("[Content_Types].xml", `<?xml version="1.0" encoding="UTF-8"?><Types xmlns="http://schemas.openxmlformats.org/package/2006/content-types"><Default Extension="rels" ContentType="application/vnd.openxmlformats-package.relationships+xml"/><Default Extension="xml" ContentType="application/xml"/><Override PartName="/xl/workbook.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml"/><Override PartName="/xl/styles.xml" ContentType="application/vnd.openxmlformats-officedocument.spreadsheetml.styles+xml"/>`+types+`</Types>`)
	_ = put("_rels/.rels", `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships"><Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="xl/workbook.xml"/></Relationships>`)
	_ = put("xl/workbook.xml", `<?xml version="1.0" encoding="UTF-8"?><workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><workbookPr defaultThemeVersion="124226"/><sheets>`+sheets+`</sheets>`+defined+`</workbook>`)
	_ = put("xl/_rels/workbook.xml.rels", `<?xml version="1.0" encoding="UTF-8"?><Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">`+rels+`</Relationships>`)
	if failure != nil {
		return nil, failure
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
