package sales

import (
	"fmt"
	"slices"
)

type contractNote struct{ kind, text string }

func contractQuantityError(reason string) error {
	return Conflict("常用单位数量（4637）" + reason + "，暂不自动关联，请按原订单号在智邦核查合同明细后再重试")
}
func (service *contractService) verifyQuantities(rows []contractWriteRow, saved map[int64]Object) error {
	for _, row := range rows {
		before, ok := service.signature(row.before, true)
		after, valid := service.signature(saved[row.ID], true)
		if !ok || !valid || before != after {
			return contractQuantityError(fmt.Sprintf("明细行 %d 回读的商品、单位、数量或其他原生字段与补写前不一致", row.ID))
		}
	}
	if len(saved) != len(rows) {
		return contractQuantityError("回读行数不一致")
	}
	for _, row := range rows {
		actual := contractReadback(saved[row.ID][contractBase])
		if actual == "" || actual != contractReadback(row.Fields[contractBase]) {
			return contractQuantityError(fmt.Sprintf("明细行 %d 回读缺失、为空或数值不一致", row.ID))
		}
	}
	return nil
}

func contractCheckSplit(row contractWriteRow, actual Object) error {
	message := ""
	if actual == nil {
		message = fmt.Sprintf("拆分搭赠行 %d 在智邦合同详情中丢失", row.ID)
	} else if business := contractTrim(actual[contractBusiness]); business != row.Business {
		message = fmt.Sprintf("拆分搭赠行 %d 业务类型回读不一致（应为「%s」，实际「%s」）", row.ID, row.Business, business)
	} else if policy := row.Fields[contractDiscount]; policy != "" && policy != contractTrim(actual[contractDiscount]) {
		message = fmt.Sprintf("拆分搭赠行 %d 优惠政策（4089）回读不一致（应为「%s」，实际「%s」）", row.ID, policy, contractTrim(actual[contractDiscount]))
	}
	if message != "" {
		return Conflict(message + "，暂不自动关联；请按原订单号在智邦核查合同明细后再重试")
	}
	return nil
}
func contractWarning(message string) contractNote { return contractNote{"detail_field", message} }
func contractIssue(row Object, key, label string, expected any) *contractNote {
	value, ok := row[key]
	name := label + "（" + key + "）"
	if !ok && !contractAbsent(expected) {
		return &contractNote{"detail_field_missing", "智邦合同明细回读缺键：" + name + "——该明细行里没有这一列，请核对键名是否属于该实例"}
	}
	if ok && contractBlank(value) && !contractAbsent(expected) {
		return &contractNote{"detail_field", "智邦合同明细回读为空串：" + name + "——键已存在但值为空（页面未填或保存未落库），不算缺键"}
	}
	if ok && !contractEquivalent(value, expected) {
		return &contractNote{"detail_field", "智邦已回写明细字段但值与提交不一致：" + name}
	}
	return nil
}
func (service *contractService) advisory(saved, sent Object, patched bool) []contractNote {
	var notes []contractNote
	expected, rows := Objects(sent["contractList"]), Objects(saved["contractlist"])
	if !contractIsArray(saved["contractlist"]) {
		return notes
	}
	for _, field := range contractAdvisory {
		key := Str(service.fields[field.key])
		if key == "" || patched && key == contractBusiness || !slices.ContainsFunc(expected, func(row Object) bool { return !contractAbsent(row[key]) }) {
			continue
		}
		if len(rows) != len(expected) {
			notes = append(notes, contractWarning("智邦已回写明细字段但值与提交不一致："+field.label+"（"+key+"）"))
			continue
		}
		for index, item := range expected {
			if value, ok := item[key]; ok {
				if issue := contractIssue(rows[index], key, field.label, value); issue != nil {
					notes = append(notes, *issue)
					break
				}
			}
		}
	}
	return notes
}

func (service *contractService) unmapped(snapshot Object) []contractNote {
	var notes []contractNote
	lines := Objects(snapshot["lines"])
	for _, kind := range []string{"rebate", "freight"} {
		label := "返利"
		header := service.policy != nil
		has := func(line Object) bool { return Int(contractLineRebate(snapshot, line)) != 0 }
		if kind == "freight" {
			label = "运费"
			header = service.policy["freight_amount"] != nil
			has = func(line Object) bool { return Int(line["freight_cents"]) > 0 }
		}
		if !slices.ContainsFunc(lines, has) {
			continue
		}
		recorded := "仅在本系统记录，合同头是否记录取决于合同策略字段配置"
		if header {
			recorded = "已写入智邦合同头并在本系统记录"
		}
		unit, total := kind+"_unit", kind+"_total"
		first, second := "单件"+label, "合计"+label
		if service.fields[unit] == nil && service.fields[total] == nil {
			notes = append(notes, contractWarning(fmt.Sprintf("智邦合同明细未映射%s与%s列：该明细列不会写入智邦明细，本单%s%s；如需写入明细请配置 %s/%s", first, second, label, recorded, unit, total)))
			continue
		}
		if service.fields[unit] != nil {
			unit = total
			first, second = second, first
		}
		if service.fields[unit] == nil {
			notes = append(notes, contractWarning(fmt.Sprintf("智邦合同明细未映射%s列：该列不会写入智邦明细；本单%s%s，%s列已映射但补写/落库结果以订单回读告警为准；如需写入该列请配置 %s", first, label, recorded, second, unit)))
		}
	}
	return notes
}
