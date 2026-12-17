package sales

import (
	"strconv"
	"strings"
	"time"
)

func importExcelDecimal(raw string, shift int) (string, bool) {
	exponent := shift
	if index := strings.IndexAny(raw, "eE"); index >= 0 {
		value, err := strconv.ParseInt(raw[index+1:], 10, 32)
		if err != nil {
			return "", false
		}
		raw = raw[:index]
		exponent += int(value)
	}
	negative := strings.HasPrefix(raw, "-")
	if negative || strings.HasPrefix(raw, "+") {
		raw = raw[1:]
	}
	whole, fraction, _ := strings.Cut(raw, ".")
	digits := whole + fraction
	if !importDigits(digits) || exponent < -100 || exponent > 100 {
		return "", false
	}
	position := len(whole) + exponent
	var value string
	switch {
	case position <= 0:
		value = "0." + strings.Repeat("0", -position) + digits
	case position >= len(digits):
		value = digits + strings.Repeat("0", position-len(digits))
	default:
		value = digits[:position] + "." + digits[position:]
	}
	if strings.Contains(value, ".") {
		value = strings.TrimSuffix(strings.TrimRight(value, "0"), ".")
	}
	value = strings.TrimLeft(value, "0")
	if value == "" {
		return "0", true
	}
	if value[0] == '.' {
		value = "0" + value
	}
	if negative {
		value = "-" + value
	}
	return value, true
}

type importNumberFormat struct {
	kind    string
	width   int
	problem string
}

func importFormatError(message string) importNumberFormat {
	return importNumberFormat{problem: message + "，请改用文本填写"}
}

func importBuiltin(id int) importNumberFormat {
	switch id {
	case 0, 49:
		return importNumberFormat{kind: "text"}
	case 1:
		return importNumberFormat{kind: "zeros", width: 1}
	case 2, 3, 4:
		return importNumberFormat{kind: "number"}
	case 9, 10:
		return importNumberFormat{kind: "percent"}
	case 14, 15, 16, 17, 22:
		return importNumberFormat{kind: "date"}
	case 18, 19, 20, 21, 45, 46, 47:
		return importNumberFormat{kind: "time"}
	}
	return importFormatError("未知或地区相关数字格式")
}

func importFormatSections(code string) []importNumberFormat {
	fail := func(message string) []importNumberFormat { return []importNumberFormat{importFormatError(message)} }
	if len(code) > 1024 {
		return fail("数字格式过长")
	}
	var sections []importNumberFormat
	var semantic, literals, directive strings.Builder
	quoted, bracket := false, false
	var escape rune
	problem := ""
	start := 0
	finish := func(end int) {
		format := importClassify(semantic.String(), literals.String())
		if problem != "" {
			format = importFormatError(problem)
		} else if strings.TrimSpace(code[start:end]) == "" {
			format = importFormatError("数字格式命中隐藏段")
		}
		sections = append(sections, format)
		semantic.Reset()
		literals.Reset()
		problem = ""
		start = end + 1
	}
	for index, char := range code {
		switch {
		case escape != 0:
			if escape == '\\' {
				if strings.ContainsRune("-+()", char) {
					semantic.WriteRune(char)
				} else {
					literals.WriteRune(char)
				}
			}
			escape = 0
		case char == '"' && !bracket:
			quoted = !quoted
		case quoted:
			literals.WriteRune(char)
		case char == '[':
			if bracket {
				return fail("数字格式方括号不完整")
			}
			bracket = true
		case char == ']':
			if !bracket {
				return fail("数字格式方括号不完整")
			}
			bracket = false
			value := strings.ToLower(directive.String())
			directive.Reset()
			if strings.ContainsAny(value, "<>=") {
				return fail("不支持条件数字格式")
			}
			switch value {
			case "h", "hh", "m", "mm", "s", "ss":
				semantic.WriteByte('h')
			case "black", "blue", "cyan", "green", "magenta", "red", "white", "yellow":
			default:
				problem = "未知数字格式指令"
			}
		case bracket:
			directive.WriteRune(char)
		case char == '\\' || char == '_' || char == '*':
			escape = char
		case char == ';':
			if len(sections) == 3 {
				return fail("数字格式超过四段")
			}
			finish(index)
		default:
			semantic.WriteRune(char)
		}
	}
	if quoted || bracket || escape != 0 {
		return fail("数字格式结构不完整")
	}
	finish(len(code))
	return sections
}

func importClassify(semantic, literals string) importNumberFormat {
	if strings.Contains(literals, "%") {
		return importFormatError("百分号为显示文字而非百分比")
	}
	semantic = strings.ToLower(strings.TrimSpace(semantic))
	simple := strings.TrimRight(strings.TrimLeft(strings.TrimLeft(semantic, "+-"), "("), ")")
	if (simple == "general" || simple == "@") && strings.TrimSpace(literals) == "" {
		return importBuiltin(0)
	}
	if strings.ContainsAny(semantic, "ydhs:") || strings.Contains(semantic, "mmm") || strings.Contains(semantic, "m/") || strings.Contains(semantic, "/m") {
		if strings.Trim(literals, "年月日时分秒-/: .T") != "" {
			return importFormatError("日期格式含不支持的文字")
		}
		clock := strings.ContainsAny(semantic, "hs:") || strings.Contains(semantic, "am/pm")
		calendar := strings.ContainsAny(semantic, "yd") || strings.Contains(semantic, "mmm") || !clock && strings.Contains(semantic, "m")
		stripped := strings.NewReplacer("am/pm", "", "a/p", "").Replace(semantic)
		if strings.Trim(stripped, "ymdhs-/: .0") != "" {
			return importFormatError("日期时间格式不受支持")
		}
		if calendar {
			return importBuiltin(14)
		}
		return importBuiltin(18)
	}
	if strings.TrimSpace(literals) != "" {
		return importFormatError("数字格式含不支持的单位或文字")
	}
	percent := strings.Count(simple, "%")
	if percent > 1 {
		return importFormatError("不支持多重百分比")
	}
	if percent == 1 && !strings.HasSuffix(simple, "%") {
		return importFormatError("百分比格式不受支持")
	}
	whole, fraction, point := strings.Cut(strings.TrimSuffix(simple, "%"), ".")
	if point && (fraction == "" || strings.Trim(fraction, "0#") != "") {
		return importFormatError("小数格式不受支持")
	}
	if whole != "#,##0" && (whole == "" || strings.Trim(whole, "0") != "") {
		return importFormatError("数字格式不受支持")
	}
	if percent == 1 {
		return importBuiltin(9)
	}
	if !point && strings.Trim(whole, "0") == "" {
		return importNumberFormat{kind: "zeros", width: len(whole)}
	}
	return importBuiltin(2)
}

func importDateColumn(column int) bool {
	return column == importColRebateStart || column == importColRebateEnd || column == importColGiftStart || column == importColGiftEnd
}

func importNumeric(raw string, column int, formats []importNumberFormat, date1904 bool) (string, string) {
	number, ok := importExcelDecimal(raw, 0)
	if !ok {
		return "", "数字无效，请改用文本填写"
	}
	negative := number[0] == '-'
	section := 0
	if negative && len(formats) > 1 {
		section = 1
	} else if number == "0" && len(formats) > 2 {
		section = 2
	}
	format := formats[section]
	if format.problem != "" {
		return "", format.problem
	}
	switch format.kind {
	case "time":
		return "", "不能填写时间或时长，请按本列用途改填文本或数字"
	case "date":
		if !importDateColumn(column) {
			return "", "本列不能填写日期，请改用文本或数字填写"
		}
		serial, err := strconv.Atoi(number)
		if err != nil {
			return "", "日期须为整日，不能包含非午夜时间，请改用YYYY-MM-DD文本填写"
		}
		if date1904 && (serial < 0 || serial > 2957003) || !date1904 && (serial < 1 || serial == 60 || serial > 2958465) {
			return "", "日期序列超出支持范围，请改用YYYY-MM-DD文本填写"
		}
		base := time.Date(1899, 12, 31, 0, 0, 0, 0, time.UTC)
		if date1904 {
			base = time.Date(1904, 1, 1, 0, 0, 0, 0, time.UTC)
		} else if serial > 60 {
			serial--
		}
		return base.AddDate(0, 0, serial).Format(time.DateOnly), ""
	case "percent":
		if column != importColRebatePercent {
			return "", "本列不能填写百分比，请按本列单位填写数字或文本"
		}
		value, ok := importExcelDecimal(raw, 2)
		if !ok {
			return "", "百分比无效，请改用文本填写"
		}
		return value, ""
	}
	if importDateColumn(column) {
		return "", "日期列不能填写普通数字，请改用YYYY-MM-DD文本填写"
	}
	switch column {
	case importColCustomerCode, importColProductCode, importColGiftCode:
		if format.kind != "text" && format.kind != "zeros" || negative || strings.Contains(number, ".") || len(number) > 15 {
			return "", "编号须为最多15位非负整数或文本，请按文本填写以保留前导零"
		}
		if format.width > 100 {
			return "", "编号补零格式最多100位，请改用文本填写"
		}
		number = strings.Repeat("0", max(0, format.width-len(number))) + number
	case importColBuyQuantity, importColGiftQuantity, importColGiftMaxUses:
		if strings.Contains(number, ".") {
			return "", "数量或次数须为整数，请按整数填写"
		}
	case importColRebateEnabled, importColGiftEnabled:
		if number != "0" && number != "1" {
			return "", "启用列只支持0或1，请改填是或否文本"
		}
	case importColRebateAmount, importColRebatePercent, importColFreight:
	default:
		if column >= importColSplit1Quantity && (column-importColSplit1Quantity)%2 == 0 {
			if strings.Contains(number, ".") {
				return "", "数量或次数须为整数，请按整数填写"
			}
			return number, ""
		}
		if column >= importColSplit1Business {
			return "", "名称、单位和选项须按文本填写，请将单元格改为文本"
		}
		return "", "名称、单位和选项须按文本填写，请将单元格改为文本"
	}
	return number, ""
}
