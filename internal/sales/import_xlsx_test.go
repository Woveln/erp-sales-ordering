package sales

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func importExcelFixture(t *testing.T, body, styles string) []byte {
	t.Helper()
	book := importTemplateBook([]string{"正常返利", "特约&合作"})
	book.Sheets[0].XML = strings.Replace(book.Sheets[0].XML, "</sheetData>", body+"</sheetData>", 1)
	data, err := book.bytes()
	if err != nil {
		t.Fatal(err)
	}
	if styles == "" {
		return data
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	writer := zip.NewWriter(&out)
	for _, entry := range archive.File {
		if entry.Name != "xl/styles.xml" {
			if err := writer.Copy(entry); err != nil {
				t.Fatal(err)
			}
			continue
		}
		file, err := writer.Create(entry.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = io.WriteString(file, styles); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func TestImportExcelRoundtrip(t *testing.T) {
	data := importExcelFixture(t, "", "")
	text, err := importConvert(data)
	if err != nil || text != strings.Join(importCombined, ",")+"\n" {
		t.Fatal(text, err)
	}
	if binary := os.Getenv("XLSX83_SOFFICE"); binary != "" {
		root := t.TempDir()
		input := filepath.Join(root, "template.xlsx")
		out := filepath.Join(root, "out")
		if err := os.WriteFile(input, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(out, 0700); err != nil {
			t.Fatal(err)
		}
		command := exec.CommandContext(t.Context(), binary, "-env:UserInstallation=file://"+filepath.Join(root, "profile"), "--headless", "--convert-to", "xlsx", "--outdir", out, input)
		if message, err := command.CombinedOutput(); err != nil {
			t.Fatal(err, string(message))
		}
		converted, err := os.ReadFile(filepath.Join(out, "template.xlsx"))
		if err != nil {
			t.Fatal(err)
		}
		if result, err := importConvert(converted); err != nil || result != text {
			t.Fatal(result, err)
		}
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for name, expected := range map[string][]string{"xl/workbook.xml": {"导入表", "返利选项", "hidden", "填写说明", "虚构示例（不导入）"}, "xl/worksheets/sheet1.xml": {"D2", "L2:L1001", "$A$2", "AA2:AA1001", "AS2:AS1001"}} {
		file, err := archive.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(file)
		file.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, fragment := range expected {
			if !bytes.Contains(body, []byte(fragment)) {
				t.Error(name, fragment)
			}
		}
	}
	styles := `<styleSheet><numFmts><numFmt numFmtId="165" formatCode="00000"/></numFmts><cellStyleXfs><xf numFmtId="9"/></cellStyleXfs><cellXfs><xf numFmtId="0"/><xf numFmtId="14"/><xf numFmtId="165"/><xf xfId="0" applyNumberFormat="false"/></cellXfs></styleSheet>`
	data = importExcelFixture(t, `<row r="5" customFormat="1" s="3"><c r="A5" t="inlineStr"><is><t>示例,客户</t></is></c><c r="D5"><v>2.50E-2</v></c><c r="H5" s="2"><v>7</v></c><c r="P5" s="1"><v>61</v></c></row>`, styles)
	text, err = importConvert(data)
	if err != nil {
		t.Fatal(err)
	}
	records, err := csv.NewReader(strings.NewReader(text)).ReadAll()
	if err != nil || len(records) != 5 {
		t.Fatal(err, records)
	}
	row := records[4]
	if row[0] != "示例,客户" || row[importColRebatePercent] != "2.5" || row[importColCustomerCode] != "00007" || row[importColRebateStart] != "1900-03-01" {
		t.Fatal(row)
	}
}

func TestImportExcelInvalid(t *testing.T) {
	for body, expected := range map[string]string{
		`<row r="2"><c r="D2"><f>1+1</f><v>2</v></c></row>`:         "不支持公式",
		`<row r="2"><c r="B2"/><c r="B2"/></row>`:                   "重复的单元格",
		`<row r="2"><c r="A3"/></row>`:                              "行号与所在行不一致",
		`<row r="1002"><c r="D1002"><v>0</v></c></row>`:             "1000数据行",
		`<row r="2"><c r="AT2" t="str"><v>1</v></c></row>`:          "超出模板45列",
		`<row r="2"><c r="A2" t="str"><v>abc&#10;def</v></c></row>`: "控制字符",
		`<row r="2"><c r="E2" s="999"><v>1</v></c></row>`:           "样式引用不存在",
		`<mergeCell ref="A2:B2"/>`:                                  "合并单元格",
	} {
		if _, err := importConvert(importExcelFixture(t, body, "")); err == nil || !strings.Contains(err.Error(), expected) {
			t.Error(expected, err)
		}
	}
	for _, bad := range [][]byte{nil, []byte("invalid"), make([]byte, 2<<20+1)} {
		if _, err := importConvert(bad); err == nil {
			t.Fatal("invalid data accepted")
		}
	}
}

func TestImportExcelNumbers(t *testing.T) {
	for _, test := range []struct {
		column          int
		code, raw, want string
		date1904        bool
	}{
		{importColRebatePercent, "0.0%;0.00;0.0", "0.025", "2.5", false}, {importColRebatePercent, "0.00;0%", "-0.025", "-2.5", false}, {importColRebatePercent, "0.0%;0.0%;", "0", "", false}, {importColRebatePercent, "0.00%", "0.000000001", "0.0000001", false}, {importColRebatePercent, `0"%"`, "1", "", false}, {importColRebatePercent, "[Red][>1]0%;0", "1", "", false}, {importColRebateAmount, "[h]:mm", "1", "", false}, {importColRebateStart, "yyyy-mm-dd", "60", "", false}, {importColRebateStart, "yyyy-mm-dd", "59", "1900-02-28", false}, {importColRebateStart, "yyyy-mm-dd", "0", "1904-01-01", true}, {importColRebateStart, "yyyy-mm-dd hh:mm:ss", "2957003", "9999-12-31", true}, {importColRebateStart, "yyyy-mm-dd hh:mm:ss", "61.5", "", false}, {importColRebateStart, "General", "61", "", false}, {importColFreight, "0.0%", "0.01", "", false}, {importColCustomerCode, "000000", "12", "000012", false}, {importColCustomerCode, "General", "1234567890123456", "", false}, {importColBuyQuantity, "@", "1.5", "", false}, {importColGiftEnabled, "0", "2", "", false},
	} {
		got, problem := importNumeric(test.raw, test.column, importFormatSections(test.code), test.date1904)
		if got != test.want || (problem == "") != (test.want != "") {
			t.Error(test, got, problem)
		}
	}
}
