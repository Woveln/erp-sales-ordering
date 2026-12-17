package sales

import "strings"

const ReturnedPrivilegeBlockedMessage = "原订单包含管理员或业务员设置的手工成交条件，请联系管理员或业务员处理"

func ReturnedOrderRequiresStaffPrivilege(user Identity, snapshot Object, normalBusinessType, giftBusinessType string) bool {
	if user.Staff() || snapshot == nil {
		return false
	}
	normal := strings.TrimSpace(normalBusinessType)
	if normal == "" {
		normal = "正常"
	}
	_ = giftBusinessType
	if terms := Obj(snapshot["manual_terms"]); terms != nil {
		if len(Objects(terms["prices"])) > 0 || len(Objects(terms["gifts"])) > 0 {
			return true
		}
	}
	for _, line := range Objects(snapshot["lines"]) {
		if line["catalog_price_cents"] != nil || Str(line["price_source"]) == "manual" {
			return true
		}
		if Str(line["freight_source"]) == "manual" {
			return true
		}
		origin := Str(line["line_origin"])
		ruleSource := Str(line["rule_source"])
		isGift := line["gift"] == true
		isRuleGift := origin == "rule_gift" || (isGift && ruleSource != "" && ruleSource != "manual" && line["legacy_gift"] != true)
		if isRuleGift {
			continue
		}
		if origin == "manual_gift" || line["legacy_gift"] == true || ruleSource == "manual" || isGift || Str(line["discount_policy"]) == "手工赠送" {
			return true
		}
		bt := strings.TrimSpace(Str(line["business_type"]))
		if bt == "" {
			bt = strings.TrimSpace(Str(line["business_type_verified"]))
		}
		if bt != "" && bt != normal {
			return true
		}
	}
	return false
}

func ReturnedPrivilegeBlocked(order Object, user Identity, normalBusinessType, giftBusinessType string) bool {
	if order == nil || Str(order["state"]) != "returned" {
		return false
	}
	canEdit := user.Admin || user.Username == order["created_by"]
	if !canEdit {
		return false
	}
	return ReturnedOrderRequiresStaffPrivilege(user, Obj(order["snapshot"]), normalBusinessType, giftBusinessType)
}
