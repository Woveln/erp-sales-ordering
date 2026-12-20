package sales

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var importParsers = make(chan struct{}, 2)

func importParseXLSX(writer http.ResponseWriter, req *http.Request, user Identity) error {
	data, err := io.ReadAll(io.LimitReader(req.Body, 2<<20+1))
	if err != nil || len(data) > 2<<20 {
		return Bad("Excel 文件最大 2 MiB，请上传原始 .xlsx 文件")
	}
	select {
	case importParsers <- struct{}{}:
		defer func() { <-importParsers }()
	default:
		return Fail(429, "Excel 解析繁忙，请稍后重试")
	}
	csv, err := importConvert(data)
	if err != nil {
		return err
	}
	return JSON(writer, 200, Object{"csv": csv})
}

func importInvalidExcel() error {
	return Bad("Excel 文件无效或不受支持，请使用模板保存为 .xlsx 后重试")
}

type importXMLNode struct {
	name     string
	attrs    map[string]string
	parent   *importXMLNode
	children []*importXMLNode
	text     strings.Builder
}

func (node *importXMLNode) all(name string) []*importXMLNode {
	var nodes []*importXMLNode
	var visit func(*importXMLNode)
	visit = func(current *importXMLNode) {
		if current.name == name {
			nodes = append(nodes, current)
		}
		for _, child := range current.children {
			visit(child)
		}
	}
	visit(node)
	return nodes
}
func (node *importXMLNode) direct(name string) []*importXMLNode {
	var nodes []*importXMLNode
	for _, child := range node.children {
		if child.name == name {
			nodes = append(nodes, child)
		}
	}
	return nodes
}
func (node *importXMLNode) value(tag string) string {
	var result strings.Builder
	for _, child := range node.all(tag) {
		result.WriteString(child.text.String())
	}
	return result.String()
}

type importWorkbook map[string]*zip.File

func (book importWorkbook) read(name string) (*importXMLNode, error) {
	file := book[name]
	if file == nil {
		return nil, importInvalidExcel()
	}
	reader, err := file.Open()
	if err != nil {
		return nil, importInvalidExcel()
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, 8<<20+1))
	if err != nil || len(data) > 8<<20 || !utf8.Valid(data) {
		return nil, importInvalidExcel()
	}
	decoder := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\ufeff"))))
	root := &importXMLNode{}
	current := root
	nodes, depth := 0, 0
	for {
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, importInvalidExcel()
		}
		switch item := token.(type) {
		case xml.Directive:
			return nil, importInvalidExcel()
		case xml.StartElement:
			nodes++
			depth++
			if depth > 128 || nodes > 200000 {
				return nil, importInvalidExcel()
			}
			child := &importXMLNode{name: item.Name.Local, parent: current}
			if len(item.Attr) > 0 {
				child.attrs = map[string]string{}
				for _, attr := range item.Attr {
					key := attr.Name.Local
					if attr.Name.Space == "xmlns" {
						continue
					}
					if _, exists := child.attrs[key]; exists {
						return nil, importInvalidExcel()
					}
					child.attrs[key] = attr.Value
				}
			}
			current.children = append(current.children, child)
			current = child
		case xml.EndElement:
			depth--
			current = current.parent
		case xml.CharData:
			nodes++
			if nodes > 200000 || current == root && len(bytes.TrimSpace(item)) != 0 {
				return nil, importInvalidExcel()
			}
			if current.name == "t" || current.name == "v" {
				current.text.Write(item)
			}
		}
	}
	if len(root.children) != 1 || current != root {
		return nil, importInvalidExcel()
	}
	return root.children[0], nil
}

func importExcelTrue(value string) bool { return value == "1" || value == "true" }

func importConvert(data []byte) (string, error) {
	if len(data) > 2<<20 {
		return "", Bad("Excel 文件最大 2 MiB")
	}
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", importInvalidExcel()
	}
	if len(archive.File) > 256 {
		return "", Bad("Excel 文件内部文件过多，最多256个")
	}
	book := importWorkbook{}
	var total uint64
	for _, file := range archive.File {
		if file.UncompressedSize64 > 8<<20 || total+file.UncompressedSize64 > 32<<20 {
			return "", Bad("Excel 解压内容过大，单个文件最大8 MiB，合计最大32 MiB")
		}
		total += file.UncompressedSize64
		name := file.Name
		if book[name] != nil || !utf8.ValidString(name) || strings.HasPrefix(name, "/") || strings.Contains(name, "..") || strings.Contains(name, `\`) || strings.HasSuffix(name, "vbaProject.bin") {
			return "", importInvalidExcel()
		}
		book[name] = file
	}
	content, err := book.read("[Content_Types].xml")
	if err != nil {
		return "", err
	}
	valid := false
	for _, node := range content.children {
		if node.attrs["ContentType"] == "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml" {
			valid = true
		}
	}
	if !valid {
		return "", importInvalidExcel()
	}
	workbook, err := book.read("xl/workbook.xml")
	if err != nil {
		return "", err
	}
	date1904 := false
	for _, node := range workbook.all("workbookPr") {
		date1904 = date1904 || importExcelTrue(node.attrs["date1904"])
	}
	count, id := 0, ""
	for _, node := range workbook.all("sheet") {
		if node.attrs["name"] == "导入表" {
			count++
			id = node.attrs["id"]
		}
	}
	if count != 1 {
		return "", Bad("Excel 必须包含唯一的「导入表」工作表，第1行须为完整模板表头")
	}
	if id == "" {
		return "", importInvalidExcel()
	}
	rels, err := book.read("xl/_rels/workbook.xml.rels")
	if err != nil {
		return "", err
	}
	path := ""
	for _, node := range rels.all("Relationship") {
		if node.attrs["Id"] != id {
			continue
		}
		if _, external := node.attrs["TargetMode"]; external || !strings.HasSuffix(node.attrs["Type"], "/worksheet") || path != "" {
			return "", importInvalidExcel()
		}
		path = "xl/" + strings.TrimPrefix(node.attrs["Target"], "/xl/")
	}
	var shared []string
	if book["xl/sharedStrings.xml"] != nil {
		doc, err := book.read("xl/sharedStrings.xml")
		if err != nil {
			return "", err
		}
		for _, node := range doc.all("si") {
			shared = append(shared, node.value("t"))
		}
	}
	var styles *importXMLNode
	if book["xl/styles.xml"] != nil {
		styles, err = book.read("xl/styles.xml")
		if err != nil {
			return "", err
		}
	}
	sheet, err := book.read(path)
	if err != nil {
		return "", err
	}
	if len(sheet.all("mergeCell")) > 0 {
		return "", Bad("Excel 导入表不支持合并单元格，请取消合并")
	}
	return importExcelRows(sheet, importStyles(styles, sheet), shared, date1904)
}

func importCoordinate(ref string) (int, int, bool) {
	index, column := 0, 0
	for index < len(ref) && ref[index] >= 'A' && ref[index] <= 'Z' {
		if index >= 12 {
			return 0, 0, false
		}
		column = column*26 + int(ref[index]-'A') + 1
		index++
	}
	if index == 0 || !importDigits(ref[index:]) {
		return 0, 0, false
	}
	row, err := strconv.Atoi(ref[index:])
	return row, column - 1, err == nil && row > 0
}

func importCellValue(cell *importXMLNode, column, sourceColumn int, formats *importExcelStyles, shared []string, date1904 bool) (string, string) {
	raw := cell.value("v")
	switch cell.attrs["t"] {
	case "s":
		index, err := strconv.Atoi(raw)
		if err != nil || index < 0 {
			return "", "文本索引无效"
		}
		if index >= len(shared) {
			return "", "invalid"
		}
		return shared[index], ""
	case "inlineStr":
		return cell.value("t"), ""
	case "str":
		return raw, ""
	case "d":
		if importDateColumn(column) {
			day := strings.TrimSuffix(strings.TrimSuffix(raw, "T00:00:00Z"), "T00:00:00")
			if len(day) != 10 || day[0] == '-' {
				return "", "日期须为YYYY-MM-DD且不含时间，请改用文本填写"
			}
			if _, err := time.Parse(time.DateOnly, day); err != nil {
				return "", "日期须为YYYY-MM-DD且不含时间"
			}
			return day, ""
		}
	case "n", "":
		if raw == "" {
			return "", ""
		}
		return importNumeric(raw, column, formats.effective(cell, sourceColumn), date1904)
	}
	return "", "不支持错误值或布尔单元格，请按模板填写文本或数字"
}

func importExcelRows(sheet *importXMLNode, formats *importExcelStyles, shared []string, date1904 bool) (string, error) {
	rows := make([][47]string, importMaxRows+1)
	cells := sheet.all("c")
	columns := importCombined
	seen := map[[2]int]bool{}
	last, size := 1, 0
	large := Bad("Excel 转换后的 CSV 最大 512 KiB，请分批导入")
	cellError := func(row, column int, message string) error {
		name := "模板之外"
		if column < len(columns) {
			name = columns[column]
		}
		return Bad(fmt.Sprintf("Excel 第 %d 行第 %d 列（%s）：%s", row, column+1, name, message))
	}
	for _, header := range []bool{true, false} {
		for _, cell := range cells {
			row, column, ok := importCoordinate(cell.attrs["r"])
			if !ok || cell.parent.name != "row" {
				return "", importInvalidExcel()
			}
			if (row == 1) != header {
				continue
			}
			parent, _ := strconv.Atoi(cell.parent.attrs["r"])
			if row != parent {
				return "", cellError(row, column, "单元格行号与所在行不一致，请重新保存文件")
			}
			key := [2]int{row, column}
			if seen[key] {
				return "", cellError(row, column, "重复的单元格")
			}
			seen[key] = true
			if len(cell.direct("f")) > 0 {
				return "", cellError(row, column, "不支持公式，请复制并粘贴为值")
			}
			logical := column
			if !header && column < len(columns) {
				logical = slices.Index(importCombined, columns[column])
				if columns[column] == "搭赠赠送量" {
					logical = importColSplit1Quantity
				}
			}
			value, problem := importCellValue(cell, logical, column, formats, shared, date1904)
			if problem == "invalid" {
				return "", importInvalidExcel()
			}
			if problem != "" {
				return "", cellError(row, column, problem)
			}
			if logical == importColRebatePercent && strings.HasSuffix(value, "%") {
				value, ok = importExcelDecimal(strings.TrimSuffix(value, "%"), 0)
				if !ok {
					return "", cellError(row, column, "百分比无效，请填写2.5或2.5%")
				}
			}
			if value == "" {
				continue
			}
			size += len(value)
			if size > importMaxCSV {
				return "", large
			}
			if row > len(rows) {
				return "", cellError(row, column, "每次最多导入1000数据行，请移至第2至1001行")
			}
			if column >= len(rows[0]) || !header && column >= len(columns) {
				return "", cellError(row, column, fmt.Sprintf("超出模板%d列，请删除多余内容并重新下载模板", len(columns)))
			}
			if strings.IndexFunc(value, unicode.IsControl) >= 0 {
				return "", cellError(row, column, "不支持换行或控制字符，请在单个单元格内填写")
			}
			rows[row-1][column] = value
			last = max(last, row)
		}
		if !header {
			break
		}
		width := 0
		for index, value := range rows[0] {
			if value != "" {
				width = index + 1
			}
		}
		columns = importPolicyColumns(width)
		if columns == nil && width == len(importLegacy45Columns) && slices.Equal(rows[0][:width], importLegacy45Columns) {
			columns = importLegacy45Columns
		}
		if columns == nil {
			return "", cellError(1, max(width, 44)-1, "表头必须是44列或完整的旧版27、31、45、47列")
		}
		for column, title := range columns {
			if rows[0][column] != title {
				return "", cellError(1, column, "列名或顺序与模板不一致，表头必须是44列或完整的旧版27、31、45、47列")
			}
		}
	}
	width := len(columns)
	var output strings.Builder
	for _, row := range rows[:last] {
		for index := 0; index < width; index++ {
			value := row[index]
			if index != 0 {
				output.WriteByte(',')
			}
			if strings.ContainsAny(value, `,"`) {
				value = `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
			}
			output.WriteString(value)
		}
		output.WriteByte('\n')
	}
	if output.Len() > importMaxCSV {
		return "", large
	}
	return output.String(), nil
}
