package sales

import "strconv"

type importExcelStyles struct {
	present      bool
	conflict     bool
	cells        [][]importNumberFormat
	columns      map[int]string
	invalidRange bool
}

func importStyleIndex(value string) int {
	index, err := strconv.Atoi(value)
	if err != nil || index < 0 {
		return -1
	}
	return index
}
func importStyleID(node *importXMLNode) int {
	if value, ok := node.attrs["numFmtId"]; ok {
		return importStyleIndex(value)
	}
	return 0
}
func importBadStyle(message string) []importNumberFormat {
	return []importNumberFormat{importFormatError(message)}
}

func importStyles(doc, sheet *importXMLNode) *importExcelStyles {
	styles := &importExcelStyles{present: doc != nil, columns: map[int]string{}}
	if doc == nil {
		doc = &importXMLNode{}
	}
	group := func(parent *importXMLNode, name, child string) []*importXMLNode {
		nodes := parent.direct(name)
		if len(nodes) > 1 {
			styles.conflict = true
		}
		if len(nodes) == 0 {
			return nil
		}
		return nodes[0].direct(child)
	}
	formats := map[int][]importNumberFormat{}
	for _, node := range group(doc, "numFmts", "numFmt") {
		id := importStyleID(node)
		if id < 0 {
			continue
		}
		code, ok := node.attrs["formatCode"]
		switch {
		case formats[id] != nil:
			formats[id] = importBadStyle("数字格式编号重复")
		case !ok:
			formats[id] = importBadStyle("缺少自定义数字格式")
		default:
			formats[id] = importFormatSections(code)
		}
	}
	parents := group(doc, "cellStyleXfs", "xf")
	resolve := func(node *importXMLNode) []importNumberFormat {
		flag, hasFlag := node.attrs["applyNumberFormat"]
		if hasFlag && !importExcelTrue(flag) {
			if flag != "0" && flag != "false" {
				return importBadStyle("样式应用标志无效")
			}
			ref, ok := node.attrs["xfId"]
			if !ok {
				return importBadStyle("缺少样式引用")
			}
			index := importStyleIndex(ref)
			if index < 0 {
				return importBadStyle("样式索引无效")
			}
			if index >= len(parents) {
				return importBadStyle("父样式引用不存在")
			}
			node = parents[index]
		}
		id := importStyleID(node)
		if id < 0 {
			return importBadStyle("数字格式引用无效")
		}
		if formats[id] == nil {
			formats[id] = []importNumberFormat{importBuiltin(id)}
		}
		return formats[id]
	}
	for _, node := range group(doc, "cellXfs", "xf") {
		styles.cells = append(styles.cells, resolve(node))
	}
	for _, node := range group(sheet, "cols", "col") {
		style, ok := node.attrs["style"]
		if !ok {
			continue
		}
		start, end := importStyleIndex(node.attrs["min"]), importStyleIndex(node.attrs["max"])
		if start <= 0 || start > end || end > 16384 {
			styles.invalidRange = true
			continue
		}
		for index := start - 1; index < min(end, len(importOldColumns)); index++ {
			if previous, ok := styles.columns[index]; ok && importStyleIndex(previous) != importStyleIndex(style) {
				styles.columns[index] = "conflict"
			} else {
				styles.columns[index] = style
			}
		}
	}
	return styles
}

func (styles *importExcelStyles) effective(cell *importXMLNode, column int) []importNumberFormat {
	if styles.conflict {
		return importBadStyle("样式定义重复且有歧义")
	}
	value, found := cell.attrs["s"]
	if !found {
		if importExcelTrue(cell.parent.attrs["customFormat"]) {
			value, found = cell.parent.attrs["s"]
			if !found {
				return importBadStyle("缺少样式引用")
			}
		} else {
			if styles.invalidRange {
				return importBadStyle("列样式范围无效")
			}
			value, found = styles.columns[column]
			if value == "conflict" {
				return importBadStyle("列样式重叠且冲突")
			}
		}
	}
	index := 0
	if !found && !styles.present {
		return []importNumberFormat{importBuiltin(0)}
	}
	if found {
		index = importStyleIndex(value)
		if index < 0 {
			return importBadStyle("样式索引无效")
		}
	}
	if index >= len(styles.cells) {
		return importBadStyle("单元格样式引用不存在")
	}
	return styles.cells[index]
}
