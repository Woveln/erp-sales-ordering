package sales

import (
	"context"
	"net/http"
	"reflect"
	"strings"
)

type customerRuleRevision struct {
	Kind    string `json:"kind"`
	ID      int64  `json:"id"`
	Version int64  `json:"version"`
}

func (service *policyService) customerBulkRules(writer http.ResponseWriter, req *http.Request, user Identity, customers []int64, kinds []string, action string, expected []customerRuleRevision) error {
	if action != "preview" && action != "delete" {
		return Bad("批量操作无效")
	}
	if len(customers) == 0 || len(customers) > 500 {
		return Bad("请选择 1 至 500 个客户")
	}
	seen := map[int64]bool{}
	args := make([]any, len(customers))
	for i, id := range customers {
		if !ValidID(id) || seen[id] {
			return Bad("客户 ID 无效或重复")
		}
		seen[id] = true
		args[i] = id
	}
	if len(kinds) == 0 || len(kinds) > 2 {
		return Bad("请至少选择返利或搭赠")
	}
	selectedKinds := map[string]bool{}
	for _, kind := range kinds {
		if (kind != "rebate" && kind != "gift") || selectedKinds[kind] {
			return Bad("规则类型无效或重复")
		}
		selectedKinds[kind] = true
	}
	var rules []customerRuleRevision
	counts := Object{"rebate": 0, "gift": 0}
	err := service.write(req.Context(), func(db policyDB) error {
		var err error
		rules, err = customerBulkRevisions(req.Context(), db, args, selectedKinds)
		if err != nil {
			return err
		}
		if len(rules) > 5000 {
			return Bad("一次最多删除 5000 条规则，请减少客户数量")
		}
		if action == "delete" {
			if len(rules) == 0 || !reflect.DeepEqual(rules, expected) {
				return Conflict("所选客户规则已变化，请重新预览并确认，未执行删除")
			}
			for _, rule := range rules {
				if err := policyDelete(req.Context(), db, rule.Kind, rule.ID, user.Username); err != nil {
					return err
				}
			}
		}
		for _, rule := range rules {
			counts[rule.Kind] = Int(counts[rule.Kind]) + 1
		}
		return nil
	})
	if err != nil {
		return err
	}
	return JSON(writer, 200, Object{"rules": rules, "counts": counts, "customers": len(customers), "changed": len(rules)})
}

func customerBulkRevisions(ctx context.Context, db policyDB, args []any, kinds map[string]bool) ([]customerRuleRevision, error) {
	rules := make([]customerRuleRevision, 0)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(args)), ",")
	for _, kind := range []string{"rebate", "gift"} {
		if !kinds[kind] {
			continue
		}
		table, scope := "rebate_rules", "scope IN ('customer_all','customer_product')"
		if kind == "gift" {
			table, scope = "gift_rules_v2", "scope='customer'"
		}
		rows, err := db.QueryContext(ctx, "SELECT id,version FROM "+table+" WHERE "+scope+" AND customer_id IN ("+placeholders+") ORDER BY id", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			rule := customerRuleRevision{Kind: kind}
			if err := rows.Scan(&rule.ID, &rule.Version); err != nil {
				rows.Close()
				return nil, err
			}
			rules = append(rules, rule)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return rules, nil
}
