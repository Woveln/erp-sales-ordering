package sales

import (
	"fmt"
	"net/http"
	"strings"
)

const importSheetStart = `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`
const importPlainSheet = importSheetStart + `<sheetViews><sheetView workbookViewId="0"/></sheetViews><sheetFormatPr defaultRowHeight="15"/>`

func importTemplateRow(row int, values []string, headers bool) string {
	var body strings.Builder
	height := ""
	if headers {
		height = ` ht="42" customHeight="1"`
	}
	fmt.Fprintf(&body, `<row r="%d"%s>`, row, height)
	for column, value := range values {
		if value == "" {
			continue
		}
		style := 0
		if headers {
			switch {
			case column == 3 || column == 4 || column >= 13 && column <= 18:
				style = 3
			case column >= 5 && column <= 7 || column == 11 || column == 12 || column >= 19:
				style = 4
			case column == 8:
				style = 5
			default:
				style = 1
			}
		}
		fmt.Fprintf(&body, `<c r="%s%d" t="inlineStr" s="%d"><is><t>%s</t></is></c>`, reportLetter(column), row, style, reportEscape(value))
	}
	body.WriteString(`</row>`)
	return body.String()
}

func importTemplateBook(types []string) *reportBook {
	return importTemplateBookWithBusinessTypes(types, []string{"赠送", "促销"}, false)
}

func importTemplateBookWithBusinessTypes(types, businessTypes []string, businessTypesOffline bool) *reportBook {
	validations := []struct {
		column  string
		list    string
		custom  bool
		dynamic bool
		message string
	}{
		{"C", "件,包,全部单位", true, false, "销售单位：常用件、包，也可输入商品档案其他合法单位。全部单位表示不固定单位；请核对预检显示的适用范围。"},
		{"H", "件,包,默认单位", true, false, "赠品单位：可输入赠品档案其他合法单位；默认单位随赠品档案，不能填全部单位。"},
		{"O", "客户指定商品,客户全部商品,客户类别", false, false, "留空默认客户指定商品；客户全部商品和客户类别只支持正常返利比例。"},
		{"Q", "是,否", false, false, "可留空；空白沿用现有规则状态，新规则默认启用。"},
		{"T", "指定客户,所有客户", false, false, "可留空，默认指定客户。"},
		{"U", "按本页档位赠送,不自动搭赠", false, false, "可留空，默认按本页档位赠送；不自动搭赠时清空档位各列。"},
		{"W", "达标只赠一次,每满门槛赠一次", false, false, "可留空；修改现有档位请核对预检结果。"},
		{"Y", "是,否", false, false, "可留空；空白沿用现有规则状态，新规则默认启用。"},
	}
	for _, column := range []string{"AC", "AE", "AG", "AI", "AK", "AM", "AO", "AQ", "AS", "AU"} {
		validations = append(validations, struct {
			column, list string
			custom       bool
			dynamic      bool
			message      string
		}{column, strings.Join(businessTypes, ","), true, true, "拆分业务类型：须填写智邦当前有效业务类型，并与同段数量成对填写。"})
	}
	var sheet strings.Builder
	sheet.WriteString(importSheetStart + `<sheetViews><sheetView tabSelected="1" workbookViewId="0"><pane xSplit="3" ySplit="1" topLeftCell="D2" activePane="bottomRight" state="frozen"/><selection pane="topRight" activeCell="D1" sqref="D1"/><selection pane="bottomLeft" activeCell="A2" sqref="A2"/><selection pane="topRight"/><selection pane="bottomRight"/></sheetView></sheetViews><sheetFormatPr defaultRowHeight="15"/><cols><col min="1" max="2" width="24.7109375" customWidth="1" style="2"/><col min="3" max="47" width="19.7109375" customWidth="1" style="2"/></cols><sheetData>` + importTemplateRow(1, importCombined, true) + `</sheetData>`)
	count := len(validations)
	if len(types) > 0 {
		count++
	}
	fmt.Fprintf(&sheet, `<dataValidations count="%d">`, count)
	for _, validation := range validations {
		if validation.column == "O" && len(types) > 0 {
			fmt.Fprintf(&sheet, `<dataValidation type="list" allowBlank="1" showInputMessage="1" showErrorMessage="1" promptTitle="返利种类" prompt="按下载时的配置提供选项；留空为正常返利。配置变更后请重新下载，导入以预检时配置为准。" sqref="N2:N1001"><formula1>'返利选项'!$A$1:$A$%d</formula1></dataValidation>`, len(types))
		}
		flag := ` showErrorMessage="1"`
		if validation.custom {
			flag = ""
		}
		if validation.dynamic && businessTypesOffline {
			fmt.Fprintf(&sheet, `<dataValidation type="list" allowBlank="1" showInputMessage="1" promptTitle="填写说明（允许留空）" prompt="当前无法读取业务类型选项，离线时可手填；导入时服务端会按当前有效选项校验。" sqref="%s2:%s1001"><formula1>"%s"</formula1></dataValidation>`, validation.column, validation.column, validation.list)
			continue
		}
		if validation.dynamic && len(businessTypes) > 0 {
			fmt.Fprintf(&sheet, `<dataValidation type="list" allowBlank="1" showInputMessage="1" promptTitle="填写说明（允许留空）" prompt="%s" errorTitle="请选择下拉选项" error="请使用下拉选项或清空此格，详细规则见填写说明页。" sqref="%s2:%s1001"><formula1>'业务类型选项'!$A$1:$A$%d</formula1></dataValidation>`, validation.message, validation.column, validation.column, len(businessTypes))
			continue
		}
		fmt.Fprintf(&sheet, `<dataValidation type="list" allowBlank="1" showInputMessage="1"%s promptTitle="填写说明（允许留空）" prompt="%s" errorTitle="请选择下拉选项" error="请使用下拉选项或清空此格，详细规则见填写说明页。" sqref="%s2:%s1001"><formula1>"%s"</formula1></dataValidation>`, flag, validation.message, validation.column, validation.column, validation.list)
	}
	sheet.WriteString(`</dataValidations></worksheet>`)
	book := &reportBook{Sheets: []reportSheet{{Name: "导入表", XML: sheet.String()}}}
	add := func(name string, values []string, hidden bool) {
		var body strings.Builder
		body.WriteString(importPlainSheet)
		if !hidden {
			body.WriteString(`<cols><col min="1" max="1" width="110.7109375" customWidth="1"/></cols>`)
		}
		body.WriteString(`<sheetData>`)
		for index, value := range values {
			body.WriteString(importTemplateRow(index+1, []string{value}, false))
		}
		body.WriteString(`</sheetData></worksheet>`)
		book.Sheets = append(book.Sheets, reportSheet{Name: name, XML: body.String(), Hidden: hidden})
	}
	if len(types) > 0 {
		add("返利选项", types, true)
	}
	if !businessTypesOffline && len(businessTypes) > 0 {
		add("业务类型选项", businessTypes, true)
	}
	add("填写说明", []string{
		"仅导入名为「导入表」的工作表；第1行47列名称与顺序不可改。旧27列表格也可导入，拆分列按空白处理。拆分1、2列直接填写，拆分3至10列可留空。第2至1001行为数据区，中间空行保留原行号。",
		"蓝色为返利，绿色为搭赠，黄色为运费，灰色为档案标识。只填写需要的政策，空白与显式0不同；0运费/0返利均有效。",
		"客户和商品填名称或编号，两个都填时须指向同一档案。本模板不包含真实客户或完整客户资料。",
		"销售单位常用件、包，也可手填档案其他合法单位；全部单位表示不固定销售单位。赠品单位可选默认单位，不能选全部单位。请核对预检适用范围。",
		"返利比例填写2.5表示2.5%，也支持Excel百分比单元格2.5%；定额返利和比例每行只填一种，金额单位为元。",
		"返利种类来自下载时本系统配置，留空默认正常返利；客户全部商品、客户类别只支持正常返利比例。",
		"返利启用、搭赠启用可选是/否，空白沿用已有状态，新规则默认启用。日期填写YYYY-MM-DD，截止日含当天；填写不限以清除已有日期。",
		"自动搭赠安排：按本页档位赠送/不自动搭赠；赠送方式：达标只赠一次/每满门槛赠一次；次数上限填整数或不限。拆分2至10段数量与业务类型必须成对填写，数量合计等于搭赠赠送量；业务类型从有效选项选择。",
		"编号列已设文本以保留前导零；请勿先按数字输入长编号。不得包含公式、合并单元格或换行，公式请复制并粘贴为值。",
		"仅支持常规数字、单个实际百分号、明确日历日期和文本格式，分段格式按实际数值选段；条件格式、隐藏值、缩放、分数和未知地区格式请改为文本。",
		"时间和累计时长不可作为金额、比例或日期导入。日期时间只接受午夜整日；日期列普通数字会拒绝，请填写YYYY-MM-DD文本。",
		"名称、单位及选项请用文本；数量和次数须为整数，启用可填是/否或数字0/1。数字编号最多15位且非负，纯零补位最多100位。",
		"文件最大2 MiB，解压内容最大32 MiB、单个文件8 MiB，最多256个内部文件；转换CSV最大512 KiB，最多1000数据行。",
		"上传只转换，不保存规则。须继续预检并确认；覆盖范围、单位、档位和日期以原有CSV预检结果为准。",
		"虚构示例页仅说明填法，不会被导入。请勿将模拟名称当作真实档案。",
	}, false)
	example := importPlainSheet + `<cols><col min="1" max="47" width="19.7109375" customWidth="1"/></cols><sheetData>` + importTemplateRow(1, importCombined, false) + importTemplateRow(2, []string{"虚构甲商贸", "虚构点心", "包", "1.25", "", "10", "2", "默认单位", "0.50", "00001", "00002", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "1", "赠送", "1", "促销"}, false) + importTemplateRow(3, []string{"虚构乙商贸", "虚构点心", "件", "", "2.5", "", "", "", "0", "00003"}, false) + `</sheetData></worksheet>`
	book.Sheets = append(book.Sheets, reportSheet{Name: "虚构示例（不导入）", XML: example})
	return book
}

func (app *App) importTemplateXLSX(writer http.ResponseWriter, req *http.Request, user Identity) error {
	types, err := reportRebateTypes(req.Context(), app.DB)
	if err != nil {
		return err
	}
	names := make([]string, len(types))
	for index, kind := range types {
		names[index] = Str(kind["name"])
	}
	businessTypes := []string{"赠送", "促销"}
	businessTypesOffline := true
	if app.Catalog != nil {
		if options, optionsErr := importBusinessTypes(req.Context(), app.Catalog); optionsErr == nil && options["degraded"] != true && options["stale"] != true {
			businessTypes = businessTypeOptionValues(Objects(options["options"]))
			businessTypesOffline = len(businessTypes) == 0
		}
	}
	return reportDownload(writer, "customer-policies-import.xlsx", importTemplateBookWithBusinessTypes(names, businessTypes, businessTypesOffline))
}

func businessTypeOptionValues(options []Object) []string {
	values := make([]string, 0, len(options))
	seen := make(map[string]bool, len(options))
	for _, option := range options {
		value := strings.TrimSpace(Str(option["value"]))
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		values = append(values, value)
	}
	return values
}
