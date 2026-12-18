package sales

import "math/big"

func policyAdoption(row Object) {
	row["adoption_unit_cents"], row["main_unit_name"] = nil, nil
	row["adoption_reason"] = "缺少冻结倍率，请手动填写每主单位运费"
	var evidence Object
	if Decode([]byte(Str(row["policy_quantity"])), &evidence) != nil {
		delete(row, "policy_quantity")
		return
	}
	delete(row, "policy_quantity")
	count := int64(1)
	if evidence["freight_basis"] == "line_total" {
		row["freight_total_cents"] = row["unit_cents"]
		count = Int(row["quantity"])
		if count <= 0 {
			return
		}
	}
	if !ValidID(Int(evidence["unit_id"])) || Str(evidence["unit_name"]) == "" {
		return
	}
	quantity, err := PurchaseMainQuantity(count, Str(evidence["source_factor"]), Str(evidence["target_factor"]))
	if err != nil {
		return
	}
	row["main_unit_name"] = evidence["unit_name"]
	amount := new(big.Rat).Quo(new(big.Rat).SetInt64(Int(row["unit_cents"])), quantity)
	if !amount.IsInt() || !amount.Num().IsInt64() || !policyCents(amount.Num().Int64()) {
		row["adoption_reason"] = "冻结倍率换算无法精确到分或超出金额范围，请手动填写每主单位运费"
		return
	}
	row["adoption_unit_cents"], row["adoption_reason"] = amount.Num().Int64(), "按订单冻结倍率换算为每主单位运费"
}
