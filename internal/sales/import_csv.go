package sales

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	importMaxCSV  = 512 * 1024
	importMaxRows = 1000
)

var (
	importCategory = []string{"category", "rate_percent", "enabled", "starts_on", "ends_on"}
	importProduct  = []string{"product_code", "product_name", "buy_quantity", "gift_product_code", "gift_product_name", "gift_quantity", "label", "repeat", "max_uses", "enabled", "starts_on", "ends_on"}
	importRebate   = []string{"customer_code", "customer_name", "product_code", "product_name", "rebate_type", "method", "value"}
	importRebates  = []string{"适用范围", "客户类别", "客户编号", "客户名称", "销售商品编号", "销售商品名称", "返利种类", "返利方式", "返利值", "启用规则", "生效日", "截止日"}
	importGifts    = []string{"适用范围", "客户编号", "客户名称", "销售商品编号", "销售商品名称", "自动搭赠安排", "买入门槛", "赠品商品编号", "赠品商品名称", "每档赠送数量", "规则名称", "赠送方式", "单订单最多触发次数", "启用规则", "生效日", "截止日"}
	importCombined = append([]string{"客户名称", "销售商品名称", "定额返利（元）", "返利比例（%）", "搭赠买入量", "每单位运费（元）", "客户编号", "销售商品编号", "赠品商品名称", "赠品商品编号", "返利种类", "返利适用范围", "客户类别", "返利启用", "返利生效日", "返利截止日", "搭赠适用范围", "自动搭赠安排", "搭赠规则名称", "赠送方式", "单订单最多触发次数", "搭赠启用", "搭赠生效日", "搭赠截止日"}, []string{"拆分1数量", "拆分1业务类型", "拆分2数量", "拆分2业务类型", "拆分3数量", "拆分3业务类型", "拆分4数量", "拆分4业务类型", "拆分5数量", "拆分5业务类型", "拆分6数量", "拆分6业务类型", "拆分7数量", "拆分7业务类型", "拆分8数量", "拆分8业务类型", "拆分9数量", "拆分9业务类型", "拆分10数量", "拆分10业务类型"}...)
)

type importIssue struct {
	Line    *uint64 `json:"line"`
	Field   *string `json:"field"`
	Code    string  `json:"code"`
	Message string  `json:"message"`
}
type importCSVRow struct {
	Line           uint64
	Fields         []string
	legacy         []string
	newCombined    bool
	legacyCombined bool
	legacyUnits    bool
}

var importLegacy45Columns = append(append([]string{}, importCombined[:5]...), append([]string{"搭赠赠送量"}, importCombined[5:]...)...)
var importOldColumns = slices.Concat(importCombined[:2], []string{"销售单位"}, importLegacy45Columns[2:6], []string{"赠品单位"}, importLegacy45Columns[6:])

func importPolicyColumns(width int) []string {
	switch width {
	case 44:
		return importCombined
	case 27, 31, 47:
		return importOldColumns[:width]
	}
	return nil
}

func importColumns(kind string) ([]string, error) {
	switch kind {
	case "category":
		return importCategory, nil
	case "product":
		return importProduct, nil
	case "rebate":
		return importRebate, nil
	case "rebate-rules":
		return importRebates, nil
	case "gift-rules":
		return importGifts, nil
	case "customer-policies":
		return importCombined, nil
	}
	return nil, Missing("未知的政策导入类型")
}

func importTextColumn(kind string, index int) string {
	columns, _ := importColumns(kind)
	if index >= 0 && index < len(columns) {
		return columns[index]
	}
	return "模板之外"
}

func importParse(input string, columns []string, strict bool) ([]importCSVRow, []importIssue) {
	var issues []importIssue
	add := func(issue importIssue) {
		issues = append(issues, issue)
	}
	lineIssue := func(line uint64, code, message string) {
		add(importIssue{Line: &line, Code: code, Message: message})
	}
	if len(input) > importMaxCSV {
		add(importIssue{Code: "csv_too_large", Message: "CSV 文件最大 512 KB"})
		return nil, issues
	}
	input = strings.TrimPrefix(input, "\ufeff")
	if strings.ContainsAny(input, "\r") {
		input = strings.ReplaceAll(strings.ReplaceAll(input, "\r\n", "\n"), "\r", "\n")
	}
	if strict {
		if line, ok := importCheckQuotes(input); !ok {
			lineIssue(line, "csv_format", "请成对填写字段引号，字段内的双引号请写成两个双引号")
			return nil, issues
		}
	}
	reader := csv.NewReader(strings.NewReader(input))
	reader.FieldsPerRecord = -1
	reader.TrimLeadingSpace = false
	reader.LazyQuotes = !strict
	header, err := reader.Read()
	if errors.Is(err, io.EOF) {
		return nil, []importIssue{{Code: "csv_header", Message: "CSV 列名或顺序与模板不一致，请重新下载模板"}}
	}
	if err != nil {
		line := uint64(1)
		if parseErr, ok := err.(*csv.ParseError); ok && parseErr.Line > 0 {
			line = uint64(parseErr.Line)
		}
		lineIssue(line, "csv_format", "请检查是否使用英文逗号分列、引号成对且每行列数一致")
		return nil, issues
	}
	for i := range header {
		header[i] = strings.TrimSpace(header[i])
	}
	combined := slices.Equal(columns, importCombined)
	legacyCombined := false
	if combined {
		if slices.Equal(header, importLegacy45Columns) {
			columns = importLegacy45Columns
			legacyCombined = true
		} else {
			columns = importPolicyColumns(len(header))
		}
	}
	width := len(columns)
	if width == 0 || !slices.Equal(header, columns) {
		add(importIssue{Code: "csv_header", Message: "CSV 列名或顺序与模板不一致，请重新下载模板"})
		return nil, issues
	}
	var rows []importCSVRow
	dataRecords := 0
	for {
		fields, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			line := uint64(1)
			if parseErr, ok := err.(*csv.ParseError); ok && parseErr.Line > 0 {
				line = uint64(parseErr.Line)
			}
			lineIssue(line, "csv_format", "请检查是否使用英文逗号分列、引号成对且每行列数一致")
			continue
		}
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		allEmpty := true
		for _, field := range fields {
			if field != "" {
				allEmpty = false
				break
			}
		}
		if allEmpty {
			continue
		}
		dataRecords++
		if dataRecords > importMaxRows {
			add(importIssue{Code: "csv_too_many_rows", Message: "每次最多导入 1000 行"})
			return nil, issues
		}
		line := uint64(2)
		if len(fields) > 0 {
			if posLine, _ := reader.FieldPos(0); posLine > 0 {
				line = uint64(posLine)
			}
		}
		if len(fields) != width {
			lineIssue(line, "csv_format", "请检查是否使用英文逗号分列、引号成对且每行列数一致")
			continue
		}
		row := importCSVRow{Line: line, Fields: fields}
		row.newCombined = combined && !legacyCombined && width == len(importCombined)
		row.legacyCombined = combined && legacyCombined
		if combined {
			row.legacy = fields
			if legacyCombined {
				row.Fields = slices.Concat(fields[:5], fields[6:])
			} else if width != len(importCombined) {
				row.legacyUnits = true
				row.Fields = slices.Concat(fields[:2], fields[3:6], fields[8:])
			} else {
				row.Fields = fields
			}
		}
		rows = append(rows, row)
	}
	if dataRecords == 0 && len(issues) == 0 {
		add(importIssue{Code: "csv_empty", Message: "CSV 没有待导入的数据"})
	}
	return rows, issues
}

func importCheckQuotes(input string) (uint64, bool) {
	const (
		start = iota
		plain
		quoted
		after
	)
	state := start
	var line, quoteLine uint64 = 1, 1
	for i := 0; i < len(input); i++ {
		b := input[i]
		switch state {
		case start:
			if b == '"' {
				quoteLine = line
				state = quoted
			} else if b == ',' || b == '\n' {
				state = start
			} else {
				state = plain
			}
		case plain:
			if b == '"' {
				return line, false
			} else if b == ',' || b == '\n' {
				state = start
			}
		case quoted:
			if b == '"' {
				state = after
			}
		case after:
			if b == '"' {
				state = quoted
			} else if b == ',' || b == '\n' {
				state = start
			} else {
				return line, false
			}
		}
		if b == '\n' {
			line++
		}
	}
	if state == quoted {
		return quoteLine, false
	}
	return 0, true
}

func importDecimalHundredths(value string) (int64, bool) {
	whole, fraction, hasDot := strings.Cut(value, ".")
	if !importDigits(whole) || (hasDot && (len(fraction) > 2 || !importDigits(fraction))) {
		return 0, false
	}
	integer, err := strconv.ParseInt(whole, 10, 64)
	if err != nil || integer > 9_007_199_254_740 || (hasDot && len(fraction) > 2) {
		return 0, false
	}
	cents := integer * 100
	if len(fraction) == 1 {
		cents += int64(fraction[0]-'0') * 10
	} else if len(fraction) == 2 {
		cents += int64(fraction[0]-'0')*10 + int64(fraction[1]-'0')
	}
	return cents, true
}

func importDigits(value string) bool {
	if value == "" {
		return false
	}
	for i := 0; i < len(value); i++ {
		if value[i] < '0' || value[i] > '9' {
			return false
		}
	}
	return true
}

func importRowText(row importCSVRow, index int) string {
	if index < 0 || index >= len(row.Fields) {
		return ""
	}
	return row.Fields[index]
}

func importRowError(line uint64, message string) error {
	return Bad(fmt.Sprintf("CSV 第 %d 行：%s", line, message))
}

func importRowQuantity(row importCSVRow, index int, label string) (int64, error) {
	value := importRowText(row, index)
	amount, err := strconv.ParseInt(value, 10, 64)
	if err != nil || amount < 1 || amount > 100000 {
		return 0, importRowError(row.Line, label+"必须为 1 至 100000 的整数")
	}
	return amount, nil
}

func importRowAmount(row importCSVRow, index int, label string, max int64) (int64, error) {
	amount, ok := importDecimalHundredths(importRowText(row, index))
	if !ok || amount > max {
		return 0, importRowError(row.Line, fmt.Sprintf("%s必须为 0 至 %d，最多两位小数", label, max/100))
	}
	return amount, nil
}

func importRowBool(row importCSVRow, index int, label string, defaultValue bool) (bool, error) {
	switch importRowText(row, index) {
	case "":
		return defaultValue, nil
	case "1", "是":
		return true, nil
	case "0", "否":
		return false, nil
	}
	return false, importRowError(row.Line, label+"请填写 1 或 0")
}

func importRowDate(row importCSVRow, index int, label string) (*string, error) {
	value := importRowText(row, index)
	if value == "" {
		return nil, nil
	}
	if len(value) != 10 {
		return nil, importRowError(row.Line, label+"须使用 YYYY-MM-DD")
	}
	if _, err := time.Parse(time.DateOnly, value); err != nil {
		return nil, importRowError(row.Line, label+"须使用 YYYY-MM-DD")
	}
	return &value, nil
}

func importRowWindow(row importCSVRow, index int) (bool, *string, *string, error) {
	enabled, err := importRowBool(row, index, "启用状态", true)
	if err != nil {
		return false, nil, nil, err
	}
	start, err := importRowDate(row, index+1, "生效日")
	if err != nil {
		return false, nil, nil, err
	}
	end, err := importRowDate(row, index+2, "截止日")
	if err != nil {
		return false, nil, nil, err
	}
	if start != nil && end != nil && *start > *end {
		return false, nil, nil, importRowError(row.Line, "生效日期不能晚于截止日期")
	}
	return enabled, start, end, nil
}

func importTextLength(value string) int { return utf8.RuneCountInString(value) }

func importValidText(value string, max int) bool {
	if value == "" || importTextLength(value) > max {
		return false
	}
	for _, r := range value {
		if r < 32 || r == 127 {
			return false
		}
	}
	return true
}
