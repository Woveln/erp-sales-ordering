package sales

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

type contractNote struct{ kind, text string }

func (service *contractService) patch(ctx context.Context, token string, remote int64, snapshot, sent, detail Object, quantityWarning string, progress func(string, string)) ([]contractNote, error) {
	advisory := service.advisory(detail, sent, false)
	var warnings []contractNote
	for _, message := range []string{service.warning, quantityWarning} {
		if message != "" {
			warnings = append(warnings, contractWarning(message))
		}
	}
	warnings = append(warnings, service.unmapped(snapshot)...)
	rows, err := service.pair(detail, sent, snapshot)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return append(advisory, warnings...), nil
	}
	if err = service.validateBusiness(ctx, snapshot); err != nil {
		return nil, err
	}
	lines := Objects(snapshot["lines"])
	split := slices.ContainsFunc(lines, contractSplit)
	checkQuantity := service.fields["base_quantity"] != nil && quantityWarning == ""
	if !service.originOK() {
		return nil, Conflict("智邦连接地址已变更，请重启开单服务后再提交合同")
	}
	doc, err := service.app.Catalog.Bridge(ctx, "POST", fmt.Sprintf("/v1/contracts/%d/detail-fields", remote), "", Object{"rows": rows})
	report := Obj(doc["report"])
	if err == nil && (doc["ok"] != true || report["saved"] != true) {
		err = Fail(502, "Bridge 未确认合同明细保存结果")
	}
	if err != nil {
		progress("detail_business_type", "failed")
		if contractStatus(err) == 401 || contractStatus(err) == 403 {
			err = Fail(502, "Bridge 鉴权失败，请核对 ZHIBANG_BRIDGE_TOKEN")
		}
		if checkQuantity {
			return nil, contractQuantityError("补写失败（" + err.Error() + "）")
		}
		if split {
			return nil, Conflict("智邦合同明细自定义列写入失败：" + err.Error() + "；拆分搭赠行无法确认，暂不自动关联，请按原订单号在智邦核查合同明细后再重试")
		}
		warnings = append(warnings, contractWarning("智邦合同明细自定义列写入失败："+err.Error()+"；请在智邦合同详情手工补填"))
		return append(advisory, warnings...), nil
	}
	var skipped []string
	notes, _ := report["notes"].([]any)
	for _, item := range notes {
		if note, ok := item.(string); ok {
			skipped = append(skipped, note)
			prefix, _, found := strings.Cut(note, " 不在合同明细可保存列中，已跳过（行 Id=")
			parts := strings.Fields(prefix)
			if checkQuantity && found && len(parts) > 0 && parts[len(parts)-1] == contractBase {
				return nil, contractQuantityError("被 Bridge 跳过")
			}
		}
	}
	if len(skipped) > 0 {
		warnings = append(warnings, contractWarning("智邦合同明细列有跳过项（"+strings.Join(skipped, "；")+"）；请核对配置的明细列名"))
	}
	refreshed, err := service.document(ctx, token, contractDetailPath, Object{"ord": remote})
	if err != nil {
		if checkQuantity {
			return nil, contractQuantityError("回读失败（" + err.Error() + "）")
		}
		if split {
			progress("detail_split", "re_read_failed")
			return nil, Conflict("拆分搭赠行已提交但回读合同详情失败（" + err.Error() + "）；暂不自动关联，请按原订单号在智邦核查合同明细后再重试")
		}
		return nil, err
	}
	if !contractIsArray(refreshed["contractlist"]) {
		return nil, contractPairError("智邦合同明细无法读取，无法核对补写结果")
	}
	index, err := contractIndex(Objects(refreshed["contractlist"]), true)
	if err != nil {
		return nil, err
	}
	if checkQuantity {
		if err = service.verifyQuantities(rows, index); err != nil {
			return nil, err
		}
	}
	advisory = service.advisory(refreshed, sent, true)
	var mismatches []string
	for _, row := range rows {
		actual := index[row.ID]
		if contractSplit(lines[row.index]) {
			if err = contractCheckSplit(row, actual); err != nil {
				progress("detail_split", "mismatch")
				return nil, err
			}
		}
		if contractTrim(actual[contractBusiness]) != row.Business {
			mismatches = append(mismatches, fmt.Sprintf("行 %d 应为「%s」", row.ID, row.Business))
		}
		if actual == nil {
			continue
		}
		for _, field := range contractAdvisory {
			key := Str(service.fields[field.key])
			if expected, ok := row.Fields[key]; ok && key != contractBase {
				if issue := contractIssue(actual, key, field.label, expected); issue != nil {
					advisory = append(advisory, *issue)
				}
			}
		}
	}
	if len(mismatches) > 0 {
		progress("detail_business_type", "mismatch")
		warnings = append(warnings, contractWarning("智邦合同明细业务类型回读不一致（"+strings.Join(mismatches, "、")+"）；请在智邦合同详情手工核对"))
	} else {
		progress("detail_business_type", "saved")
	}
	return append(advisory, warnings...), nil
}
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
