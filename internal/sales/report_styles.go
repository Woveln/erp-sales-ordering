package sales

import (
	"fmt"
	"strings"
)

func reportStyles(template bool, formats []string) string {
	const defaultFont = `<sz val="11"/><color theme="1"/><name val="Calibri"/><family val="2"/><scheme val="minor"/>`
	fonts := []string{`<font>` + defaultFont + `</font>`}
	fills := []string{`<fill><patternFill patternType="none"/></fill>`, `<fill><patternFill patternType="gray125"/></fill>`}
	borders := []string{`<border><left/><right/><top/><bottom/><diagonal/></border>`}
	cells := []string{`<xf numFmtId="0" fontId="0" fillId="0" borderId="0" xfId="0"/>`}
	var numbers []string
	number := func(code string) int {
		id := 164 + len(numbers)
		numbers = append(numbers, fmt.Sprintf(`<numFmt numFmtId="%d" formatCode="%s"/>`, id, code))
		return id
	}
	fill := func(color string) {
		fills = append(fills, `<fill><patternFill patternType="solid"><fgColor rgb="FF`+color+`"/><bgColor indexed="64"/></patternFill></fill>`)
	}
	border := func(color string) {
		borders = append(borders, `<border><left/><right/><top/><bottom style="thin"><color rgb="FF`+color+`"/></bottom><diagonal/></border>`)
	}
	if template {
		fonts = append(fonts, `<font><b/>`+defaultFont+`</font>`)
		for index, color := range []string{"E7E6E6", "DDEBF7", "E2F0D9", "FFF2CC"} {
			fill(color)
			cells = append(cells, fmt.Sprintf(`<xf numFmtId="0" fontId="1" fillId="%d" borderId="0" xfId="0" applyFont="1" applyFill="1" applyAlignment="1"><alignment wrapText="1"/></xf>`, index+2))
			if index == 0 {
				cells = append(cells, fmt.Sprintf(`<xf numFmtId="%d" fontId="0" fillId="0" borderId="0" xfId="0" applyNumberFormat="1"/>`, number("@")))
			}
		}
	} else {
		const face = `<name val="Microsoft YaHei"/><family val="2"/></font>`
		fonts = append(fonts, `<font><b/><sz val="15"/><color rgb="FF1F6659"/>`+face, `<font><sz val="10"/><color rgb="FF55675E"/>`+face, `<font><b/><sz val="10"/><color rgb="FF214D3F"/>`+face)
		fill("E6F1EB")
		border("C7DBD2")
		cells = append(cells, `<xf numFmtId="0" fontId="1" fillId="0" borderId="0" xfId="0" applyFont="1"/>`, `<xf numFmtId="0" fontId="2" fillId="0" borderId="0" xfId="0" applyFont="1"/>`, `<xf numFmtId="0" fontId="3" fillId="2" borderId="1" xfId="0" applyFont="1" applyFill="1" applyBorder="1"/>`)
		if len(formats) > 0 {
			fonts = append(fonts, `<font><sz val="10"/><color theme="1"/>`+face)
			border("E6EBE8")
		}
		for _, kind := range formats {
			id, flag := 0, ""
			switch kind {
			case "money":
				id = number("#,##0.00;[Red]-#,##0.00;0.00")
			case "date":
				id = number("yyyy-mm-dd")
			}
			if id != 0 {
				flag = ` applyNumberFormat="1"`
			}
			cells = append(cells, fmt.Sprintf(`<xf numFmtId="%d" fontId="4" fillId="0" borderId="2" xfId="0"%s applyFont="1" applyBorder="1"/>`, id, flag))
		}
	}
	var body strings.Builder
	body.WriteString(`<styleSheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main">`)
	group := func(name string, items []string) {
		fmt.Fprintf(&body, `<%s count="%d">%s</%s>`, name, len(items), strings.Join(items, ""), name)
	}
	if len(numbers) > 0 {
		group("numFmts", numbers)
	}
	group("fonts", fonts)
	group("fills", fills)
	group("borders", borders)
	group("cellStyleXfs", []string{`<xf numFmtId="0" fontId="0" fillId="0" borderId="0"/>`})
	group("cellXfs", cells)
	body.WriteString(`<cellStyles count="1"><cellStyle name="Normal" xfId="0" builtinId="0"/></cellStyles><dxfs count="0"/><tableStyles count="0" defaultTableStyle="TableStyleMedium9" defaultPivotStyle="PivotStyleLight16"/></styleSheet>`)
	return body.String()
}
