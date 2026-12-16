package sales

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"
)

func importExcelWidthFixture(t *testing.T, width int, body string) []byte {
	t.Helper()
	book := importTemplateBook([]string{"正常返利"})
	headers := importCombined[:width]
	book.Sheets[0].XML = strings.Replace(book.Sheets[0].XML, importTemplateRow(1, importCombined, true), importTemplateRow(1, headers, true), 1)
	book.Sheets[0].XML = strings.Replace(book.Sheets[0].XML, "</sheetData>", body+"</sheetData>", 1)
	data, err := book.bytes()
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestImportExcelRejectsNonEmptyCellsOutsideHeaderWidth(t *testing.T) {
	tests := []struct {
		name  string
		width int
		body  string
		want  string
	}{
		{
			name:  "legacy 27 columns",
			width: 27,
			body:  `<row r="2"><c r="AB2" t="inlineStr"><is><t>1</t></is></c><c r="AC2" t="inlineStr"><is><t>赠送</t></is></c><c r="AD2" t="inlineStr"><is><t>1</t></is></c><c r="AE2" t="inlineStr"><is><t>促销</t></is></c></row>`,
			want:  "第 2 行第 28 列",
		},
		{
			name:  "split 1 columns",
			width: 31,
			body:  `<row r="2"><c r="AF2" t="inlineStr"><is><t>1</t></is></c><c r="AG2" t="inlineStr"><is><t>未知</t></is></c></row>`,
			want:  "第 2 行第 32 列",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := importConvert(importExcelWidthFixture(t, test.width, test.body)); err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("expected width rejection at %s, got %v", test.want, err)
			}
		})
	}
}

func TestImportExcelKeepsSparseCellsAndFormulaRejection(t *testing.T) {
	data := importExcelWidthFixture(t, 31, `<row r="5"><c r="A5" t="inlineStr"><is><t>客户</t></is></c><c r="AE5" t="inlineStr"><is><t>促销</t></is></c></row>`)
	text, err := importConvert(data)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	if len(lines) != 5 || !strings.HasSuffix(lines[4], ",促销") {
		t.Fatalf("sparse row was not preserved: %q", lines)
	}
	formula := importExcelWidthFixture(t, 31, `<row r="2"><c r="D2"><f>1+1</f><v>2</v></c></row>`)
	if _, err := importConvert(formula); err == nil || !strings.Contains(err.Error(), "不支持公式") {
		t.Fatalf("expected formula rejection, got %v", err)
	}
}

func TestImportTemplateBusinessTypeValidationUsesCurrentOptions(t *testing.T) {
	book := importTemplateBookWithBusinessTypes(nil, []string{"正常", "赠送", "促销"}, false)
	xlsx, err := book.bytes()
	if err != nil {
		t.Fatal(err)
	}
	archive, err := zip.NewReader(bytes.NewReader(xlsx), int64(len(xlsx)))
	if err != nil {
		t.Fatal(err)
	}
	file, err := archive.Open("xl/worksheets/sheet1.xml")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(file)
	file.Close()
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)
	if !strings.Contains(text, `<formula1>"件,包,全部单位"</formula1>`) || !strings.Contains(text, `<formula1>"件,包,默认单位"</formula1>`) {
		t.Fatalf("unit validations are not literal lists: %s", text)
	}
	if strings.Contains(text, `sqref="C2:C1001"><formula1>'业务类型选项'`) || strings.Contains(text, `sqref="H2:H1001"><formula1>'业务类型选项'`) {
		t.Fatalf("unit validation was bound to business options: %s", text)
	}
	if strings.Count(text, "'业务类型选项'!$A$1:$A$3") != 10 {
		t.Fatalf("expected ten dynamic split validations, got %d", strings.Count(text, "'业务类型选项'!$A$1:$A$3"))
	}
	if strings.Contains(text, `formula1="&quot;赠送,促销&quot;"`) {
		t.Fatalf("business type validation does not use current options: %s", text)
	}
	if !strings.Contains(text, "业务类型选项") {
		t.Fatal("missing business type option sheet")
	}
	offline := importTemplateBookWithBusinessTypes(nil, []string{"赠送", "促销"}, true)
	if len(offline.Sheets) != 3 {
		t.Fatalf("offline template unexpectedly includes business option sheet: %d", len(offline.Sheets))
	}
	offlineXML := offline.Sheets[0].XML
	if !strings.Contains(offlineXML, `<formula1>"件,包,全部单位"</formula1>`) || !strings.Contains(offlineXML, `<formula1>"件,包,默认单位"</formula1>`) {
		t.Fatal("offline unit validations changed")
	}
	if strings.Count(offlineXML, `<formula1>"赠送,促销"</formula1>`) != 10 {
		t.Fatalf("expected ten offline split validations, got %d", strings.Count(offlineXML, `<formula1>"赠送,促销"</formula1>`))
	}
}
