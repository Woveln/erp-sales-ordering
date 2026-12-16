package sales

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
)

var importPreviewKey = func() []byte {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return key
}()

type importWindow struct {
	Enabled bool
	Starts  *string
	Ends    *string
}
type importRuleState struct {
	Enabled bool    `json:"enabled"`
	Starts  *string `json:"starts_on"`
	Ends    *string `json:"ends_on"`
}

func (state importRuleState) object() Object {
	return Object{"enabled": state.Enabled, "starts_on": state.Starts, "ends_on": state.Ends}
}

type importFreightSave struct {
	CustomerID       int64
	ProductID        int64
	UnitID           int64
	UnitCents        int64
	PreviousRevision *int64
}

type importRule struct {
	Rebate  *policyRebateSave
	Gift    *policyGiftSave
	Freight *importFreightSave
}
type importPlanChange struct {
	Impact   Object
	Rule     importRule
	Revision any
}
type importExplicitSplit struct {
	Line         uint64
	Column       int
	BusinessType string
}
type importPlan struct {
	Issues         []importIssue
	RowCount       int
	Rows           []Object
	Counts         Object
	Changes        []importPlanChange
	ExplicitSplits []importExplicitSplit
	Kind           string
	Actor          string
	FileDigest     string
	Source         string
	Overwrite      bool
	Units          map[string]any
}

func importNewPlan(kind string, rows int) *importPlan {
	return &importPlan{Issues: []importIssue{}, RowCount: rows, Rows: []Object{}, Counts: Object{"count": 0, "created": 0, "overwritten": 0, "unchanged": 0}, Kind: kind, Units: map[string]any{}}
}
func (plan *importPlan) addIssue(line *uint64, field *string, code, message string) {
	plan.Issues = append(plan.Issues, importIssue{Line: line, Field: field, Code: code, Message: message})
}
func importPointer[T any](value T) *T { return &value }

func importRuleStateOf(rule importRule) importRuleState {
	if rule.Rebate != nil {
		return importRuleState{rule.Rebate.Enabled, rule.Rebate.StartsOn, rule.Rebate.EndsOn}
	}
	if rule.Gift != nil {
		return importRuleState{rule.Gift.Enabled, rule.Gift.StartsOn, rule.Gift.EndsOn}
	}
	return importRuleState{}
}

func importCurrentRebate(ctx context.Context, tx *sql.Tx, rule policyRebateSave) (Object, error) {
	coordinate := "scope='customer_product' AND customer_id=? AND product_id=?"
	args := []any{rule.CustomerID, rule.ProductID, rule.TypeID, int64(0)}
	if rule.Scope == "category" {
		coordinate = "scope='category' AND category=?"
		args = []any{rule.Category, rule.TypeID, int64(0)}
	} else if rule.Scope == "customer_all" {
		coordinate = "scope='customer_all' AND customer_id=?"
		args = []any{rule.CustomerID, rule.TypeID, int64(0)}
	}
	if rule.UnitID != nil {
		args[len(args)-1] = *rule.UnitID
	}
	row := tx.QueryRowContext(ctx, `SELECT id,version,updated_at,rate_bps,per_unit_cents,enabled,starts_on,ends_on
 FROM rebate_rules WHERE `+coordinate+` AND type_id=? AND COALESCE(unit_id,0)=?`, args...)
	var id, version, rate int64
	var updated string
	var perUnit *int64
	var enabled bool
	var starts, ends *string
	err := row.Scan(&id, &version, &updated, &rate, &perUnit, &enabled, &starts, &ends)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return Object{"id": id, "version": version, "updated_at": updated, "rate_bps": rate, "per_unit_cents": perUnit, "enabled": enabled, "starts_on": starts, "ends_on": ends}, nil
}

func importCurrentGift(ctx context.Context, tx *sql.Tx, scope string, customer *int64, productID int64) (Object, error) {
	statement := `SELECT id,version,updated_at,no_auto_gift,enabled,starts_on,ends_on,tiers_json FROM gift_rules_v2 WHERE product_id=?`
	args := []any{productID}
	if scope == "all" {
		statement += " AND scope='all'"
	} else {
		statement += " AND scope='customer' AND customer_id=?"
		args = append(args, customer)
	}
	var id, version int64
	var updated, tiers string
	var noAuto, enabled bool
	var starts, ends *string
	err := tx.QueryRowContext(ctx, statement, args...).Scan(&id, &version, &updated, &noAuto, &enabled, &starts, &ends, &tiers)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return Object{"id": id, "version": version, "updated_at": updated, "no_auto_gift": noAuto, "enabled": enabled, "starts_on": starts, "ends_on": ends, "tiers_json": tiers}, nil
}

func importCurrentState(current Object) importRuleState {
	if current == nil {
		return importRuleState{}
	}
	return importRuleState{Enabled: current["enabled"] == true, Starts: importStringPtr(current["starts_on"]), Ends: importStringPtr(current["ends_on"])}
}
func importStringPtr(value any) *string {
	switch item := value.(type) {
	case string:
		return &item
	case *string:
		return item
	}
	return nil
}
func importCurrentTiers(current Object) ([]policyTier, error) {
	if current == nil {
		return nil, nil
	}
	var tiers []policyTier
	if err := json.Unmarshal([]byte(Str(current["tiers_json"])), &tiers); err != nil {
		return nil, err
	}
	sort.SliceStable(tiers, func(i, j int) bool {
		left, right := int64(0), int64(0)
		if tiers[i].BuyUnitID != nil {
			left = *tiers[i].BuyUnitID
		}
		if tiers[j].BuyUnitID != nil {
			right = *tiers[j].BuyUnitID
		}
		if left != right {
			return left < right
		}
		return tiers[i].BuyQuantity < tiers[j].BuyQuantity
	})
	return tiers, nil
}
func importTierHasSplit(tier policyTier) bool { return len(tier.Split) > 0 }

func importTierPreview(tier policyTier, productID int64, directory *importDirectory, unified bool) Object {
	object := Object{
		"buy_quantity": tier.BuyQuantity, "gift_product_id": tier.GiftProductID, "gift_quantity": tier.GiftQuantity,
		"label": tier.Label, "repeat": tier.Repeat, "max_uses": tier.MaxUses, "buy_unit_id": tier.BuyUnitID, "gift_unit_id": tier.GiftUnitID,
		"gift_product": directory.productMatched(tier.GiftProductID),
	}
	if len(tier.Split) > 0 {
		object["split"] = tier.Split
	}
	if unified {
		if tier.BuyUnitID != nil {
			if product := directory.productByID[productID]; product != nil {
				units, _ := importProductUnits(product, false)
				if name, ok := units[*tier.BuyUnitID]; ok {
					object["buy_unit_name"] = name
				}
			}
		}
		if tier.GiftUnitID != nil {
			if product := directory.productByID[tier.GiftProductID]; product != nil {
				units, ok := importProductUnits(product, true)
				if ok {
					if name, found := units[*tier.GiftUnitID]; found {
						object["gift_unit_name"] = name
					}
				}
			}
		}
	}
	return object
}

func importStateWithDetails(state importRuleState, details Object) Object {
	object := state.object()
	for key, value := range details {
		object[key] = value
	}
	return object
}

func importDescribeChange(ctx context.Context, tx *sql.Tx, rule importRule, lines []uint64, directory *importDirectory, current Object, unified bool) (Object, any, error) {
	impact := Object{
		"lines": lines, "action": "create", "rule_id": nil, "version": nil, "old_state": nil, "new_state": nil,
		"replaces_entire_group": false, "old_tiers": []Object{}, "new_tiers": []Object{}, "category": nil,
		"customer_id": nil, "product_id": nil, "type_id": nil, "unit_id": nil,
	}
	if unified {
		impact["kind"] = nil
	}
	var kind string
	var revision any
	if rule.Rebate != nil {
		kind = "rebate"
		item := rule.Rebate
		impact["scope"], impact["category"], impact["customer_id"], impact["product_id"], impact["type_id"], impact["unit_id"] = item.Scope, item.Category, item.CustomerID, item.ProductID, item.TypeID, item.UnitID
		state := importRuleState{item.Enabled, item.StartsOn, item.EndsOn}
		details := Object{}
		if unified {
			details = Object{"rate_bps": item.RateBPS, "per_unit_cents": item.PerUnitCents}
		}
		impact["new_state"] = importStateWithDetails(state, details)
		if current != nil {
			impact["rule_id"], impact["version"] = current["id"], current["version"]
			old := importCurrentState(current)
			oldDetails := Object{}
			if unified {
				oldDetails = Object{"rate_bps": current["rate_bps"], "per_unit_cents": current["per_unit_cents"]}
			}
			impact["old_state"] = importStateWithDetails(old, oldDetails)
			equal := current["rate_bps"] == item.RateBPS && reflect.DeepEqual(current["per_unit_cents"], item.PerUnitCents) && reflect.DeepEqual(old, state)
			if equal {
				impact["action"] = "unchanged"
			} else {
				impact["action"] = "overwrite"
			}
		}
		revision = current
	} else if rule.Gift != nil {
		kind = "gift"
		item := rule.Gift
		impact["scope"], impact["customer_id"], impact["product_id"] = item.Scope, item.CustomerID, item.ProductID
		state := importRuleState{item.Enabled, item.StartsOn, item.EndsOn}
		details := Object{}
		if unified {
			details = Object{"no_auto_gift": item.NoAutoGift}
		}
		impact["new_state"] = importStateWithDetails(state, details)
		preview := make([]Object, 0, len(item.Tiers))
		for _, tier := range item.Tiers {
			preview = append(preview, importTierPreview(tier, item.ProductID, directory, unified))
		}
		impact["new_tiers"] = preview
		if current != nil {
			oldTiers, err := importCurrentTiers(current)
			if err != nil {
				return nil, nil, err
			}
			impact["rule_id"], impact["version"] = current["id"], current["version"]
			old := importCurrentState(current)
			oldDetails := Object{}
			if unified {
				oldDetails = Object{"no_auto_gift": current["no_auto_gift"]}
			}
			impact["old_state"] = importStateWithDetails(old, oldDetails)
			oldPreview := make([]Object, 0, len(oldTiers))
			for _, tier := range oldTiers {
				oldPreview = append(oldPreview, importTierPreview(tier, item.ProductID, directory, unified))
			}
			impact["old_tiers"] = oldPreview
			equal := current["no_auto_gift"] == item.NoAutoGift && reflect.DeepEqual(old, state) && reflect.DeepEqual(oldTiers, item.Tiers)
			if equal {
				impact["action"] = "unchanged"
			} else {
				impact["action"] = "overwrite"
			}
		}
		revision = current
	} else if rule.Freight != nil {
		kind = "freight"
		item := rule.Freight
		impact["scope"], impact["customer_id"], impact["product_id"], impact["unit_id"] = "customer_product", item.CustomerID, item.ProductID, item.UnitID
		impact["new_state"] = Object{"unit_id": item.UnitID, "unit_cents": item.UnitCents}
		if current != nil {
			impact["version"] = current["revision"]
			if current["unit_cents"] != nil {
				impact["old_state"] = Object{"unit_id": item.UnitID, "unit_cents": current["unit_cents"]}
				if Int(current["unit_cents"]) == item.UnitCents {
					impact["action"] = "unchanged"
				} else {
					impact["action"] = "overwrite"
				}
			}
		}
		revision = current
	}
	if unified {
		impact["kind"] = kind
	}
	auditID := any(nil)
	if impact["rule_id"] != nil {
		var maxID *int64
		if err := tx.QueryRowContext(ctx, "SELECT MAX(id) FROM rule_audit WHERE kind=? AND rule_id=?", kind, impact["rule_id"]).Scan(&maxID); err != nil {
			return nil, nil, err
		}
		if maxID != nil {
			auditID = *maxID
		}
	}
	impact["replaces_entire_group"] = false
	if rule.Gift != nil && !unified && impact["action"] == "overwrite" {
		impact["replaces_entire_group"] = true
	}
	return impact, []any{revision, auditID}, nil
}

func (plan *importPlan) recordChange(impact Object, rule importRule, revision any) {
	plan.Counts["count"] = Int(plan.Counts["count"]) + 1
	switch impact["action"] {
	case "create":
		plan.Counts["created"] = Int(plan.Counts["created"]) + 1
	case "overwrite":
		plan.Counts["overwritten"] = Int(plan.Counts["overwritten"]) + 1
	case "unchanged":
		plan.Counts["unchanged"] = Int(plan.Counts["unchanged"]) + 1
	}
	plan.Changes = append(plan.Changes, importPlanChange{Impact: impact, Rule: rule, Revision: revision})
}

func (plan *importPlan) addLegacyChange(ctx context.Context, tx *sql.Tx, lines []uint64, rule importRule, directory *importDirectory, unified bool, overwrite bool, column int) error {
	var current Object
	var err error
	if rule.Rebate != nil {
		current, err = importCurrentRebate(ctx, tx, *rule.Rebate)
	} else if rule.Gift != nil {
		current, err = importCurrentGift(ctx, tx, rule.Gift.Scope, rule.Gift.CustomerID, rule.Gift.ProductID)
	} else if rule.Freight != nil {
		key := freightKey{rule.Freight.CustomerID, rule.Freight.ProductID, rule.Freight.UnitID}
		cents, revision, currentErr := key.baseline(ctx, tx)
		if currentErr != nil {
			return currentErr
		}
		var value any
		if cents != nil {
			value = *cents
		}
		current = Object{"unit_cents": value, "revision": revision}
		rule.Freight.PreviousRevision = revision
	}
	if err != nil {
		return err
	}
	impact, revision, err := importDescribeChange(ctx, tx, rule, lines, directory, current, unified)
	if err != nil {
		return err
	}
	if rule.Gift != nil && !unified {
		if oldTiers := Objects(impact["old_tiers"]); len(oldTiers) > 0 {
			old, err := importCurrentTiers(current)
			if err != nil {
				return err
			}
			for _, tier := range old {
				if importTierHasSplit(tier) {
					for _, line := range lines {
						l := line
						field := importTextColumn("gift-rules", 5)
						plan.addIssue(&l, &field, "split_protected", "该商品已有拆分搭赠规则，请到「优惠与规则」中操作")
					}
					return nil
				}
			}
		}
	}
	if unified && impact["action"] == "overwrite" && !overwrite {
		for _, line := range lines {
			l := line
			field := importTextColumn("customer-policies", column)
			plan.addIssue(&l, &field, "overwrite_required", "已有规则会改变，请检查新旧值并允许覆盖后重新预检")
		}
	}
	plan.recordChange(impact, rule, revision)
	return nil
}

func importSortIssues(issues []importIssue) {
	sort.SliceStable(issues, func(i, j int) bool {
		if issues[i].Line == nil {
			return issues[j].Line != nil
		}
		if issues[j].Line == nil {
			return false
		}
		return *issues[i].Line < *issues[j].Line
	})
}

func importDigestHex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (plan *importPlan) tokenPayload() ([]byte, error) {
	if len(plan.Issues) > 0 {
		return nil, nil
	}
	changes := make([]any, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		changes = append(changes, []any{change.Impact, change.Rule, change.Revision})
	}
	return json.Marshal([]any{"policy-import-v1", plan.Actor, plan.Kind, plan.FileDigest, plan.Source, plan.Rows, changes, plan.Units, plan.Overwrite})
}
func (plan *importPlan) signToken() (string, error) {
	payload, err := plan.tokenPayload()
	if err != nil || payload == nil {
		return "", err
	}
	mac := hmac.New(sha256.New, importPreviewKey)
	mac.Write(payload)
	return hex.EncodeToString(mac.Sum(nil)), nil
}
func (plan *importPlan) verifyToken(token string) bool {
	if len(token) != 64 {
		return false
	}
	expected, err := hex.DecodeString(token)
	if err != nil {
		return false
	}
	payload, err := plan.tokenPayload()
	if err != nil || payload == nil {
		return false
	}
	mac := hmac.New(sha256.New, importPreviewKey)
	mac.Write(payload)
	return hmac.Equal(expected, mac.Sum(nil))
}

func (plan *importPlan) previewResponse() Object {
	object := Object{"issues": plan.Issues, "row_count": plan.RowCount, "rows": plan.Rows, "impacts": []Object{}}
	for key, value := range plan.Counts {
		object[key] = value
	}
	impacts := make([]Object, 0, len(plan.Changes))
	for _, change := range plan.Changes {
		impacts = append(impacts, change.Impact)
	}
	object["impacts"] = impacts
	object["actor"], object["kind"] = plan.Actor, plan.Kind
	token, _ := plan.signToken()
	if token != "" {
		object["preview_token"] = token
	} else {
		object["preview_token"] = nil
	}
	return object
}

type importReceipt struct {
	BatchID     string        `json:"batch_id"`
	Kind        string        `json:"kind"`
	Status      string        `json:"status"`
	Code        string        `json:"code"`
	Message     string        `json:"message"`
	Issues      []importIssue `json:"issues"`
	Count       int           `json:"count"`
	Created     int           `json:"created"`
	Overwritten int           `json:"overwritten"`
	Unchanged   int           `json:"unchanged"`
}

func importValidateBatchID(raw string) (string, error) {
	id := strings.ToLower(raw)
	if len(id) == 38 && id[0] == '{' && id[37] == '}' {
		id = id[1:37]
	} else if len(id) == 45 && strings.HasPrefix(raw, "urn:uuid:") {
		id = id[9:]
	} else if len(id) == 32 {
		id = id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
	}
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' || id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) {
		return "", Bad("批次号须为 UUID v4")
	}
	for index, char := range id {
		if index == 8 || index == 13 || index == 18 || index == 23 {
			continue
		}
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f') {
			return "", Bad("批次号须为 UUID v4")
		}
	}
	return id, nil
}

func importLoadReceipt(ctx context.Context, tx orderReader, actor, batchID string) (string, *importReceipt, error) {
	var digest, body string
	err := tx.QueryRowContext(ctx, "SELECT request_digest,receipt FROM policy_import_batches WHERE actor=? AND batch_id=?", actor, batchID).Scan(&digest, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	var receipt importReceipt
	if err := Decode([]byte(body), &receipt); err != nil {
		return "", nil, err
	}
	return digest, &receipt, nil
}
func importReplay(digest string, receipt *importReceipt, kind, requestDigest string) (*importReceipt, error) {
	if receipt == nil {
		return nil, nil
	}
	if receipt.Kind != kind || digest != requestDigest && receipt.Code != "batch_closed" {
		return nil, Conflict("批次号已用于其他请求，请核对原批次结果")
	}
	return receipt, nil
}
func importStoreReceipt(ctx context.Context, tx *sql.Tx, actor, batchID, digest string, receipt *importReceipt) error {
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO policy_import_batches(actor,batch_id,request_digest,receipt,created_at) VALUES(?,?,?,?,?)", actor, batchID, digest, string(data), Timestamp())
	return err
}

func (plan *importPlan) writeChanges(ctx context.Context, tx *sql.Tx, actor, batchID string) error {
	for _, change := range plan.Changes {
		impact := change.Impact
		if impact["action"] == "unchanged" && batchID != "" {
			continue
		}
		var err error
		if change.Rule.Rebate != nil {
			_, err = policyUpsertRebate(ctx, tx, *change.Rule.Rebate, actor, "import")
		} else if change.Rule.Gift != nil {
			_, err = policyUpsertGift(ctx, tx, *change.Rule.Gift, actor, "import")
		} else if change.Rule.Freight != nil {
			item := change.Rule.Freight
			key := freightKey{item.CustomerID, item.ProductID, item.UnitID}
			if _, saveErr := key.save(ctx, tx, item.UnitCents); saveErr == nil {
				var auditID int64
				previous := int64(0)
				if item.PreviousRevision != nil {
					previous = *item.PreviousRevision
				}
				err = tx.QueryRowContext(ctx, `UPDATE customer_product_freight_audit SET actor=?,batch_id=?
 WHERE id=(SELECT MAX(id) FROM customer_product_freight_audit WHERE customer_id=? AND product_id=? AND unit_id=?) AND id > ? RETURNING id`,
					actor, batchID, item.CustomerID, item.ProductID, item.UnitID, previous).Scan(&auditID)
			} else if saveErr != nil {
				err = saveErr
			}
		}
		if err != nil {
			if lines, ok := impact["lines"].([]uint64); ok && len(lines) > 0 {
				if api, ok := err.(*APIError); ok && api.Status < 500 {
					return importRowError(lines[0], api.Message)
				}
			}
			return err
		}
	}
	return nil
}

func importIssueError(issue importIssue) error {
	if issue.Line == nil {
		return Bad(issue.Message)
	}
	return importRowError(*issue.Line, issue.Message)
}
