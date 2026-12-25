package sales

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/big"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

func contractText(value any) string {
	switch value.(type) {
	case string, json.Number, int, int64, float64:
		return fmt.Sprint(value)
	}
	return ""
}
func contractInteger(value any) (int64, bool) {
	number, err := strconv.ParseInt(contractText(value), 10, 64)
	return number, err == nil
}
func contractScale(value any, places int) (int64, bool) {
	scaled, state := parseExactFixed(value, places)
	return scaled, state == FieldStateValid || state == FieldStateZero
}
func contractEqualAmount(left, right any) bool {
	actual, ok := contractScale(left, 2)
	expected, valid := contractScale(right, 2)
	return ok && valid && actual == expected
}
func contractEquivalent(actual, expected any) bool {
	switch expected.(type) {
	case int, int64, float64, json.Number:
		want, wantState := parseExactFixed(expected, 6)
		got, gotState := parseExactFixed(actual, 6)
		return (wantState == FieldStateValid || wantState == FieldStateZero) &&
			(gotState == FieldStateValid || gotState == FieldStateZero) &&
			want == got
	}
	return reflect.DeepEqual(actual, expected)
}
func contractFirst(row Object, keys ...string) any {
	for _, key := range keys {
		if value, ok := row[key]; ok {
			return value
		}
	}
	return nil
}
func contractFirstText(row Object, keys ...string) (string, bool) {
	for _, key := range keys {
		if value, ok := row[key].(string); ok {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}

var contractAliases = map[string]string{"DeliveryAddress": "Intro4", "DeliveryWay": "Intro5", "Remark": "Intro2", "SeleManName": "CateName", "Points": "Jf", "Concessions": "concessions"}

func contractActual(row Object, key string) any {
	if alias, ok := contractAliases[key]; ok {
		return contractFirst(row, alias, key)
	}
	return row[key]
}
func contractBlank(value any) bool {
	text, ok := value.(string)
	return value == nil || ok && strings.TrimSpace(text) == ""
}
func contractAbsent(value any) bool {
	if _, text := value.(string); text {
		return contractBlank(value)
	}
	return value == nil || value == false || contractEquivalent(value, 0)
}

func contractIsArray(value any) bool {
	switch value.(type) {
	case []any, []Object:
		return true
	}
	return false
}

type contractWriteRow struct {
	ID       int64             `json:"row_id"`
	Business string            `json:"business_type,omitempty"`
	Fields   map[string]string `json:"fields,omitempty"`
	index    int
	before   Object
}

func contractPairError(message string) error {
	return Conflict(message + "，请按原订单号在智邦核查合同明细后再重试")
}

// CheckDuplicateJSONKeys validates UTF-8, single JSON document, and rejects duplicate
// keys recursively across all nested objects and arrays.
func CheckDuplicateJSONKeys(raw []byte) error {
	if !utf8.Valid(raw) {
		return fmt.Errorf("JSON 报文包含无效 UTF-8 字节")
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	if err := checkDuplicateJSONValue(decoder); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return fmt.Errorf("JSON 报文包含多个顶层文档或尾随内容")
		}
		return err
	}
	return nil
}

func checkDuplicateJSONValue(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		if err == io.EOF {
			return nil
		}
		return err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key, ok := keyToken.(string)
			if !ok {
				return fmt.Errorf("JSON 对象键类型无效")
			}
			if seen[key] {
				return fmt.Errorf("JSON 对象存在重复键 %q", key)
			}
			seen[key] = true
			if err := checkDuplicateJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err := decoder.Token()
		return err
	case '[':
		for decoder.More() {
			if err := checkDuplicateJSONValue(decoder); err != nil {
				return err
			}
		}
		_, err := decoder.Token()
		return err
	}
	return nil
}

func decodeStrictJSONObject(raw []byte) (Object, error) {
	if err := CheckDuplicateJSONKeys(raw); err != nil {
		return nil, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("JSON 报文为空")
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var doc Object
	if err := decoder.Decode(&doc); err != nil {
		return nil, err
	}
	if doc == nil {
		return nil, fmt.Errorf("JSON 顶层不是对象")
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, fmt.Errorf("JSON 报文包含尾随内容")
	}
	return doc, nil
}

func parseExactFixed(value any, places int) (int64, FieldValueState) {
	if value == nil {
		return 0, FieldStateNull
	}
	var text string
	switch typed := value.(type) {
	case bool:
		return 0, FieldStateInvalid
	case int:
		if typed < 0 {
			return 0, FieldStateInvalid
		}
		text = strconv.Itoa(typed)
	case int64:
		if typed < 0 {
			return 0, FieldStateInvalid
		}
		text = strconv.FormatInt(typed, 10)
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || typed < 0 {
			return 0, FieldStateInvalid
		}
		text = strconv.FormatFloat(typed, 'f', -1, 64)
	case json.Number:
		text = strings.TrimSpace(string(typed))
		if text == "" {
			return 0, FieldStateInvalid
		}
	case string:
		text = strings.TrimSpace(typed)
		if text == "" {
			return 0, FieldStateBlank
		}
	default:
		return 0, FieldStateInvalid
	}
	whole, rawFraction, hasDot := strings.Cut(text, ".")
	if strings.Contains(rawFraction, ".") || !contractDigits(whole) {
		return 0, FieldStateInvalid
	}
	if hasDot && (rawFraction == "" || !contractDigits(rawFraction)) {
		return 0, FieldStateInvalid
	}
	fraction := strings.TrimRight(rawFraction, "0")
	if len(fraction) > places {
		return 0, FieldStateInvalid
	}
	combined := strings.TrimLeft(whole, "0")
	if combined == "" {
		combined = "0"
	}
	digits := combined + fraction + strings.Repeat("0", places-len(fraction))
	scaled, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, FieldStateInvalid
	}
	if scaled == 0 {
		return 0, FieldStateZero
	}
	return scaled, FieldStateValid
}

func parseExactPositiveID(value any) (int64, FieldValueState) {
	if value == nil {
		return 0, FieldStateNull
	}
	switch typed := value.(type) {
	case bool:
		return 0, FieldStateInvalid
	case int:
		if typed == 0 {
			return 0, FieldStateZero
		}
		if typed < 0 {
			return 0, FieldStateInvalid
		}
		return int64(typed), FieldStateValid
	case int64:
		if typed == 0 {
			return 0, FieldStateZero
		}
		if typed < 0 {
			return 0, FieldStateInvalid
		}
		return typed, FieldStateValid
	case float64:
		if math.IsNaN(typed) || math.IsInf(typed, 0) || math.Trunc(typed) != typed {
			return 0, FieldStateInvalid
		}
		if typed == 0 {
			return 0, FieldStateZero
		}
		if typed < 0 || typed >= float64(int64(1)<<53) {
			return 0, FieldStateInvalid
		}
		return int64(typed), FieldStateValid
	case json.Number:
		text := strings.TrimSpace(string(typed))
		if text == "" || !contractDigits(text) {
			return 0, FieldStateInvalid
		}
		parsed, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return 0, FieldStateInvalid
		}
		if parsed == 0 {
			return 0, FieldStateZero
		}
		return parsed, FieldStateValid
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return 0, FieldStateBlank
		}
		if !contractDigits(text) {
			return 0, FieldStateInvalid
		}
		parsed, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return 0, FieldStateInvalid
		}
		if parsed == 0 {
			return 0, FieldStateZero
		}
		return parsed, FieldStateValid
	default:
		return 0, FieldStateInvalid
	}
}

func parseContractIsTax(value any) (bool, FieldValueState) {
	if value == nil {
		return false, FieldStateNull
	}
	switch typed := value.(type) {
	case bool:
		return typed, FieldStateValid
	case string:
		text := strings.TrimSpace(typed)
		if text == "" {
			return false, FieldStateBlank
		}
		switch text {
		case "是", "含税", "1", "true":
			return true, FieldStateValid
		case "否", "不含税", "0", "false":
			return false, FieldStateValid
		default:
			return false, FieldStateInvalid
		}
	case int, int64, float64, json.Number:
		num, st := parseExactPositiveID(typed)
		if st == FieldStateZero {
			return false, FieldStateValid
		}
		if st == FieldStateValid && num == 1 {
			return true, FieldStateValid
		}
		return false, FieldStateInvalid
	default:
		return false, FieldStateInvalid
	}
}

func readAliasPositiveID(row Object, keys ...string) (int64, FieldValueState, string) {
	var found bool
	var result int64
	state := FieldStateMissing
	for _, key := range keys {
		raw, exists := row[key]
		if !exists {
			continue
		}
		val, st := parseExactPositiveID(raw)
		if st != FieldStateValid {
			return 0, st, fmt.Sprintf("字段 %s 的 ID 值非法或非正整数", key)
		}
		if !found {
			found = true
			result = val
			state = FieldStateValid
		} else if val != result {
			return 0, FieldStateInvalid, fmt.Sprintf("字段别名 %s 存在冲突值", strings.Join(keys, "/"))
		}
	}
	return result, state, ""
}

func readAliasAuxiliaryID(row Object, keys ...string) (int64, FieldValueState, string) {
	var found bool
	var result int64
	for _, key := range keys {
		raw, exists := row[key]
		if !exists || raw == nil {
			continue
		}
		value, state := parseExactFixed(raw, 0)
		if state == FieldStateBlank || state == FieldStateZero {
			value = 0
		} else if state != FieldStateValid || value <= 0 {
			return 0, FieldStateInvalid, fmt.Sprintf("字段 %s 的辅助单位 ID 值非法", key)
		}
		if !found {
			found, result = true, value
		} else if value != result {
			return 0, FieldStateInvalid, fmt.Sprintf("字段别名 %s 存在冲突值", strings.Join(keys, "/"))
		}
	}
	if !found {
		return 0, FieldStateMissing, ""
	}
	if result == 0 {
		return 0, FieldStateZero, ""
	}
	return result, FieldStateValid, ""
}

func readAliasFixed(row Object, places int, keys ...string) (int64, FieldValueState, string) {
	var found bool
	var result int64
	state := FieldStateMissing
	for _, key := range keys {
		raw, exists := row[key]
		if !exists {
			continue
		}
		val, st := parseExactFixed(raw, places)
		if st != FieldStateValid && st != FieldStateZero {
			return 0, st, fmt.Sprintf("字段 %s 的数值非法或超出精度", key)
		}
		if !found {
			found = true
			result = val
			state = st
		} else if val != result {
			return 0, FieldStateInvalid, fmt.Sprintf("字段别名 %s 存在冲突值", strings.Join(keys, "/"))
		}
	}
	return result, state, ""
}

func readAliasIsTax(row Object, keys ...string) (bool, FieldValueState, string) {
	if len(keys) == 0 {
		keys = []string{"isTax", "IsTax"}
	}
	var found bool
	var result bool
	state := FieldStateMissing
	for _, key := range keys {
		raw, exists := row[key]
		if !exists {
			continue
		}
		val, st := parseContractIsTax(raw)
		if st != FieldStateValid {
			return false, st, fmt.Sprintf("字段 %s 的含税标记非法", key)
		}
		if !found {
			found = true
			result = val
			state = FieldStateValid
		} else if val != result {
			return false, FieldStateInvalid, fmt.Sprintf("字段别名 %s 存在冲突值", strings.Join(keys, "/"))
		}
	}
	return result, state, ""
}

func readAliasTextStrict(row Object, keys ...string) (string, FieldValueState, string) {
	var found bool
	var result string
	state := FieldStateMissing
	for _, key := range keys {
		raw, exists := row[key]
		if !exists {
			continue
		}
		if raw == nil {
			return "", FieldStateNull, fmt.Sprintf("字段 %s 为 null", key)
		}
		text, ok := raw.(string)
		if !ok {
			return "", FieldStateInvalid, fmt.Sprintf("字段 %s 类型非字符串", key)
		}
		trimmed := strings.TrimSpace(text)
		st := FieldStateValid
		if trimmed == "" {
			st = FieldStateBlank
		}
		if !found {
			found = true
			result = trimmed
			state = st
		} else if trimmed != result {
			return "", FieldStateInvalid, fmt.Sprintf("字段别名 %s 存在冲突值", strings.Join(keys, "/"))
		}
	}
	return result, state, ""
}

func readOptionalAliasText(row Object, keys ...string) (string, FieldValueState, string) {
	var found bool
	var result string
	state := FieldStateMissing
	for _, key := range keys {
		raw, exists := row[key]
		if !exists {
			continue
		}
		if raw == nil {
			if !found {
				found = true
				result = ""
				state = FieldStateNull
			} else if result != "" {
				return "", FieldStateInvalid, fmt.Sprintf("字段别名 %s 存在冲突值", strings.Join(keys, "/"))
			}
			continue
		}
		text, ok := raw.(string)
		if !ok {
			return "", FieldStateInvalid, fmt.Sprintf("字段 %s 类型非字符串", key)
		}
		trimmed := strings.TrimSpace(text)
		st := FieldStateValid
		if trimmed == "" {
			st = FieldStateBlank
		}
		if !found {
			found = true
			result = trimmed
			state = st
		} else if trimmed != result {
			return "", FieldStateInvalid, fmt.Sprintf("字段别名 %s 存在冲突值", strings.Join(keys, "/"))
		}
	}
	return result, state, ""
}

func readIsGiftEvidence(row Object) (string, FieldValueState, string) {
	var found bool
	var result string
	state := FieldStateMissing
	for _, key := range []string{"IsGift", "isGift"} {
		raw, exists := row[key]
		if !exists {
			continue
		}
		if raw == nil {
			return "", FieldStateNull, fmt.Sprintf("原生字段 %s 为 null", key)
		}
		text, ok := raw.(string)
		if !ok {
			return "", FieldStateInvalid, fmt.Sprintf("原生字段 %s 类型非法", key)
		}
		trimmed := strings.TrimSpace(text)
		if trimmed != "是" && trimmed != "否" {
			return "", FieldStateInvalid, fmt.Sprintf("原生字段 %s 值 %q 非法", key, trimmed)
		}
		if !found {
			found = true
			result = trimmed
			state = FieldStateValid
		} else if trimmed != result {
			return "", FieldStateInvalid, "原生字段 IsGift/isGift 存在冲突值"
		}
	}
	return result, state, ""
}

func readUnitEvidenceWithTable(row Object, table EndpointFieldTable) (unitName, unitMode string, unitID int64, unitIDState FieldValueState, errMsg string) {
	configured := strings.TrimSpace(table.DetailUnitKey)
	if configured != "" && configured != "UnitName" {
		raw, exists := row[configured]
		if !exists {
			return "", "", 0, FieldStateMissing, fmt.Sprintf("明细缺少自定义单位名称字段 %s", configured)
		}
		text, ok := raw.(string)
		if !ok || strings.TrimSpace(text) == "" {
			return "", "", 0, FieldStateInvalid, fmt.Sprintf("明细自定义单位名称字段 %s 为空或类型非法", configured)
		}
		unitName = strings.TrimSpace(text)
	} else {
		rawName, hasName := row["UnitName"]
		if hasName {
			text, ok := rawName.(string)
			if !ok {
				return "", "", 0, FieldStateInvalid, "明细 UnitName 类型非法"
			}
			trimmed := strings.TrimSpace(text)
			if trimmed == "" {
				return "", "", 0, FieldStateBlank, "明细 UnitName 为空字符串，禁止回退 Unit"
			}
			unitName = trimmed
		} else {
			rawUnit, hasUnit := row["Unit"]
			if !hasUnit {
				return "", "", 0, FieldStateMissing, "明细缺少 UnitName 与 Unit 字段"
			}
			text, ok := rawUnit.(string)
			if !ok || strings.TrimSpace(text) == "" || contractDigits(strings.TrimSpace(text)) {
				return "", "", 0, FieldStateInvalid, "明细缺少 UnitName 且 Unit 非有效文本单位名称"
			}
			unitName = strings.TrimSpace(text)
		}
	}
	rawUnit, hasUnit := row["Unit"]
	if !hasUnit {
		return unitName, "absent", 0, FieldStateMissing, ""
	}
	if rawUnit == nil {
		return "", "", 0, FieldStateNull, "明细 Unit 字段为 null"
	}
	if id, st := parseExactPositiveID(rawUnit); st == FieldStateValid {
		return unitName, "id", id, FieldStateValid, ""
	} else if st == FieldStateZero || st == FieldStateBlank {
		return "", "", 0, st, "明细 Unit 字段为零或空字符串"
	}
	if text, ok := rawUnit.(string); ok {
		trimmed := strings.TrimSpace(text)
		if trimmed == "" {
			return "", "", 0, FieldStateBlank, "明细 Unit 字段为空字符串"
		}
		if trimmed == unitName {
			return unitName, "text", 0, FieldStateValid, ""
		}
		return "", "", 0, FieldStateInvalid, fmt.Sprintf("明细 Unit 文本值 %q 与单位名称 %q 不一致", trimmed, unitName)
	}
	return "", "", 0, FieldStateInvalid, "明细 Unit 字段类型非法"
}

func readCustomCellValue(row Object, desc EndpointFieldDescriptor) ObservedCell {
	aliases := desc.WireAliases
	if len(aliases) == 0 && desc.LogicalKey != "" {
		aliases = []string{desc.LogicalKey}
	}
	key := desc.LogicalKey
	if len(aliases) > 0 {
		key = aliases[0]
	}
	var found bool
	var result ObservedCell
	result.Key = key
	result.State = FieldStateMissing
	for _, alias := range aliases {
		raw, exists := row[alias]
		if !exists {
			continue
		}
		cell := classifyCustomCell(key, raw, desc)
		if !found {
			found = true
			result = cell
		} else if cell.State != result.State || cell.Value != result.Value {
			return ObservedCell{Key: key, State: FieldStateInvalid}
		}
	}
	return result
}

func classifyCustomCell(key string, raw any, desc EndpointFieldDescriptor) ObservedCell {
	if raw == nil {
		return ObservedCell{Key: key, State: FieldStateNull}
	}
	switch typed := raw.(type) {
	case string:
		if typed == "" {
			return ObservedCell{Key: key, State: FieldStateBlank}
		}
		trimmed := strings.TrimSpace(typed)
		if trimmed == "" {
			if desc.AllowWhitespaceBlank {
				return ObservedCell{Key: key, State: FieldStateBlank}
			}
			return ObservedCell{Key: key, State: FieldStateInvalid, Value: typed}
		}
		if desc.Kind == FieldKindNumericCol {
			val, st := parseExactFixed(trimmed, 6)
			if st == FieldStateZero {
				return ObservedCell{Key: key, State: FieldStateZero, Value: trimmed}
			}
			if st == FieldStateValid {
				_ = val
				return ObservedCell{Key: key, State: FieldStateValid, Value: trimmed}
			}
			return ObservedCell{Key: key, State: FieldStateInvalid, Value: trimmed}
		}
		if desc.Kind == FieldKindCategory {
			if _, st := parseExactFixed(trimmed, 6); st == FieldStateZero {
				return ObservedCell{Key: key, State: FieldStateZero, Value: trimmed}
			}
		}
		return ObservedCell{Key: key, State: FieldStateValid, Value: trimmed}
	case int, int64, float64, json.Number:
		scaled, st := parseExactFixed(typed, 6)
		if st == FieldStateZero {
			return ObservedCell{Key: key, State: FieldStateZero, Value: "0"}
		}
		if st == FieldStateValid {
			if desc.Kind == FieldKindCategory {
				return ObservedCell{Key: key, State: FieldStateInvalid, Value: fmt.Sprint(typed)}
			}
			_ = scaled
			return ObservedCell{Key: key, State: FieldStateValid, Value: strings.TrimSpace(fmt.Sprint(typed))}
		}
		return ObservedCell{Key: key, State: FieldStateInvalid}
	default:
		return ObservedCell{Key: key, State: FieldStateInvalid}
	}
}

func computeLineGrossCents(qtyScaled, priceCents int64) (int64, bool) {
	if qtyScaled < 0 || priceCents < 0 {
		return 0, false
	}
	gross := new(big.Int).Mul(big.NewInt(qtyScaled), big.NewInt(priceCents))
	gross.Add(gross, big.NewInt(50))
	gross.Quo(gross, big.NewInt(100))
	if !gross.IsInt64() {
		return 0, false
	}
	return gross.Int64(), true
}

// Internal header verification helpers retained from contract_verify.go per REVIEW.md:
// verifies header identity, customer, totals/extras, delivery/remark/invoice mode,
// policy fields, and configured header business fields using the single EndpointFieldTable.
type protectedFreightEvidence struct {
	Key     string          `json:"key"`
	Aliases []string        `json:"aliases"`
	State   FieldValueState `json:"state"`
	Cents   int64           `json:"cents"`
}

func readProtectedFreight(doc Object, desc EndpointFieldDescriptor) *protectedFreightEvidence {
	evidence := &protectedFreightEvidence{Key: desc.SendKey, Aliases: desc.WireAliases, State: FieldStateMissing}
	if len(evidence.Aliases) == 0 {
		evidence.Aliases = []string{desc.SendKey}
	}
	for _, alias := range evidence.Aliases {
		raw, exists := doc[alias]
		if !exists {
			continue
		}
		amount, state := parseExactFixed(raw, 2)
		if state == FieldStateInvalid || evidence.State != FieldStateMissing && (state != evidence.State || amount != evidence.Cents) {
			evidence.State = FieldStateInvalid
			return evidence
		}
		evidence.State, evidence.Cents = state, amount
	}
	return evidence
}

func verifyHeaderAgainstIntent(stage EvaluateStage, intent FrozenIntent, doc Object) (ObservedIdentity, []ObservationBlocker) {
	var ident ObservedIdentity
	ident.HTIdState = FieldStateMissing
	ident.RemoteOrdState = FieldStateMissing
	ident.HeaderIDState = FieldStateMissing
	ident.CompanyNameState = FieldStateMissing
	ident.CompanyIDState = FieldStateMissing
	ident.TotalState = FieldStateMissing
	ident.ExtrasState = FieldStateMissing
	ident.HeaderFieldStates = map[string]FieldValueState{}
	ident.PolicyFieldStates = map[string]FieldValueState{}

	var blockers []ObservationBlocker
	addBlock := func(code, fieldKey, msg string) {
		blockers = append(blockers, ObservationBlocker{
			Code:          code,
			FatalFreeze:   true,
			SnapshotIndex: -1,
			FieldKey:      fieldKey,
			Message:       msg,
		})
	}

	expectedOrd := intent.ExpectedRemoteOrd
	if expectedOrd <= 0 {
		expectedOrd = intent.CandidateOrd
	}

	// Header Ord/ord and synonymous Id/id must agree and match remote positive integer ID.
	hdrOrd, ordSt, ordErr := readAliasPositiveID(doc, "Ord", "ord")
	ident.RemoteOrd = hdrOrd
	ident.RemoteOrdState = ordSt
	if ordErr != "" {
		addBlock("header_ord_invalid", "Ord", "智邦合同头 Ord 异常："+ordErr)
	} else if ordSt == FieldStateValid && expectedOrd > 0 && hdrOrd != expectedOrd {
		addBlock("header_ord_mismatch", "Ord", fmt.Sprintf("智邦合同头 Ord(%d) 与目标合同 ID(%d) 不一致", hdrOrd, expectedOrd))
	}

	hdrID, idSt, idErr := readAliasPositiveID(doc, "Id", "id")
	ident.HeaderID = hdrID
	ident.HeaderIDState = idSt
	if idErr != "" {
		addBlock("header_id_invalid", "Id", "智邦合同头 Id 异常："+idErr)
	} else if idSt == FieldStateValid {
		if expectedOrd > 0 && hdrID != expectedOrd {
			addBlock("header_id_mismatch", "Id", fmt.Sprintf("智邦合同头 Id(%d) 与目标合同 ID(%d) 不一致", hdrID, expectedOrd))
		}
		if ordSt == FieldStateValid && hdrID != hdrOrd {
			addBlock("header_id_ord_conflict", "Id", fmt.Sprintf("智邦合同头 Id(%d) 与 Ord(%d) 存在冲突", hdrID, hdrOrd))
		}
	}

	// Header Htid vs HTId business contract number.
	htidKeys := []string{"Htid", "HTId"}
	htid, htidSt, htidErr := readAliasTextStrict(doc, htidKeys...)
	ident.HTId = htid
	ident.HTIdState = htidSt
	if htidErr != "" {
		addBlock("header_htid_invalid", "Htid", "智邦合同编号异常："+htidErr)
	} else if stage == StageReceipt {
		if htidSt == FieldStateValid && intent.Header.HTId != "" && htid != intent.Header.HTId {
			addBlock("header_htid_mismatch", "Htid", "合同新增回执编号与订单不一致")
		}
	} else {
		if htidSt != FieldStateValid || htid != intent.Header.HTId {
			addBlock("header_htid_mismatch", "Htid", "智邦合同编号与订单不一致")
		}
	}

	wantCustomer := strings.TrimSpace(cmp.Or(intent.Customer.CustomerName, intent.Header.CompanyName))
	compName, compNameSt, compNameErr := readAliasTextStrict(doc, "CompanyName")
	ident.CompanyName = compName
	ident.CompanyNameState = compNameSt
	if compNameErr != "" {
		addBlock("header_customer_name_invalid", "CompanyName", "智邦合同客户名称异常："+compNameErr)
	} else if stage == StageReceipt {
		if compNameSt == FieldStateValid && wantCustomer != "" && compName != wantCustomer {
			addBlock("header_customer_name_mismatch", "CompanyName", "合同新增回执客户名称与订单不一致")
		}
	} else {
		verifiedMissing := compNameSt == FieldStateMissing && intent.DetailProductOrd && intent.Creation == nil && intent.CrossCheck && intent.Customer.RemoteCustomerIDVerified && intent.detailProof.valid(intent) && intent.detailProof.Ord == expectedOrd && storeDigestValid(intent.AddRequestDigest) && doc["Htid"] == intent.OrderNumber
		if !verifiedMissing && (compNameSt != FieldStateValid || compName != wantCustomer) {
			addBlock("header_customer_name_mismatch", "CompanyName", "智邦合同客户名称与订单不一致")
		}
	}

	// Customer ID: never guess when server-frozen trusted remote ID is unproven.
	compID, compIDSt, compIDErr := readAliasPositiveID(doc, "CompanyId", "CustomerId", "customer_id")
	ident.CompanyID = compID
	ident.CompanyIDState = compIDSt
	if compIDErr != "" {
		addBlock("header_customer_id_invalid", "CompanyId", "智邦合同客户 ID 异常："+compIDErr)
	} else if compIDSt == FieldStateValid {
		if !intent.Customer.RemoteCustomerIDVerified || intent.Customer.TrustedRemoteCustomerID <= 0 {
			addBlock("header_customer_id_unproven", "CompanyId", fmt.Sprintf("智邦合同返回客户 ID(%d)，但订单未冻结可信同命名空间远端客户 ID，禁止猜测", compID))
		} else if compID != intent.Customer.TrustedRemoteCustomerID {
			addBlock("header_customer_id_mismatch", "CompanyId", fmt.Sprintf("智邦合同客户 ID(%d) 与订单客户 ID(%d) 不一致", compID, intent.Customer.TrustedRemoteCustomerID))
		}
	} else if stage != StageReceipt && !intent.CrossCheck && !intent.Customer.AllowMissingRemoteID && intent.Customer.RemoteCustomerIDVerified && intent.Customer.TrustedRemoteCustomerID > 0 {
		addBlock("header_customer_id_missing", "CompanyId", "智邦合同缺少必需的远端客户 ID")
	}

	isReceipt := stage == StageReceipt

	// Header net total (detail_total) & Extras verification.
	// On StageReceipt, only verify declared totalKey if present in the receipt; never assume unknown semantics.
	declaredTotalKey := strings.TrimSpace(intent.FieldTable.DetailTotalKey)
	totalKey := cmp.Or(declaredTotalKey, "Money1")
	rawTotal, hasTotal := doc[totalKey]
	if !hasTotal {
		ident.TotalState = FieldStateMissing
		if !isReceipt {
			addBlock("header_total_missing", totalKey, "智邦合同缺少总额字段 "+totalKey)
		}
	} else if !isReceipt || declaredTotalKey != "" {
		totalVal, totalSt := parseExactFixed(rawTotal, 2)
		ident.TotalCents = totalVal
		ident.TotalState = totalSt
		if (totalSt != FieldStateValid && totalSt != FieldStateZero) || totalVal != intent.Header.TotalCents {
			code := "header_total_mismatch"
			if isReceipt {
				code = "receipt_header_total_mismatch"
			}
			addBlock(code, totalKey, "智邦合同总额与订单不一致")
		}
	}

	// Freight is strictly separated into policy custom field; Extras must never carry non-zero amount.
	exVal, exSt, exErr := readAliasFixed(doc, 2, "Extras", "extras")
	ident.ExtrasCents = exVal
	ident.ExtrasState = exSt
	if exErr != "" {
		addBlock("header_extras_invalid", "Extras", "智邦合同运杂费异常："+exErr)
	} else if exSt == FieldStateValid && exVal != 0 {
		addBlock("header_extras_unexpected", "Extras", "智邦合同返回非零运杂费与订单不一致")
	}

	// DeliveryAddress/Intro4, DeliveryWay/Intro5, Remark/Intro2 (strict text, preserves leading zeros).
	for _, spec := range []struct {
		key     string
		aliases []string
		want    string
	}{
		{"DeliveryAddress", []string{"Intro4", "DeliveryAddress"}, intent.Header.DeliveryAddress},
		{"DeliveryWay", []string{"Intro5", "DeliveryWay"}, intent.Header.DeliveryWay},
		{"Remark", []string{"Intro2", "Remark"}, intent.Header.Remark},
	} {
		got, st, errMsg := readOptionalAliasText(doc, spec.aliases...)
		ident.HeaderFieldStates[spec.key] = st
		if errMsg != "" {
			addBlock("header_field_conflict", spec.key, "智邦合同头字段别名冲突或非法："+errMsg)
			continue
		}
		if isReceipt && st == FieldStateMissing {
			continue
		}
		if spec.want != "" && got != spec.want {
			addBlock("header_field_mismatch", spec.key, "智邦合同地址、交付方式或备注与开单内容不一致")
		}
	}

	// InvoiceMode (exact integer enum).
	if intent.Header.InvoiceMode != "" {
		wantMode, wantSt := parseExactFixed(intent.Header.InvoiceMode, 0)
		gotMode, gotSt, modeErr := readAliasFixed(doc, 0, "InvoiceMode")
		ident.HeaderFieldStates["InvoiceMode"] = gotSt
		if !isReceipt || gotSt != FieldStateMissing || modeErr != "" {
			if modeErr != "" || (wantSt != FieldStateValid && wantSt != FieldStateZero) || (gotSt != FieldStateValid && gotSt != FieldStateZero) || gotMode != wantMode {
				addBlock("header_invoice_mode_mismatch", "InvoiceMode", "智邦合同开票计划与开单内容不一致")
			}
		}
	}

	// Policy fields (amounts as fixed2, summary/freight_mode as strict text).
	for _, desc := range intent.FieldTable.PolicyFields {
		want, hasWant := intent.Header.PolicyFields[desc.LogicalKey]
		if desc.LogicalKey == "freight_amount" && intent.Header.FreightCents == 0 && !hasWant {
			evidence := readProtectedFreight(doc, desc)
			ident.ProtectedFreight = evidence
			ident.PolicyFieldStates[desc.LogicalKey] = evidence.State
			if hasWant || evidence.State == FieldStateInvalid {
				addBlock("freight_protection_invalid", desc.LogicalKey, "合同运费参考值或字段映射异常，请人工核对")
			}
			continue
		}
		if !hasWant {
			continue
		}
		aliases := desc.WireAliases
		if len(aliases) == 0 && desc.SendKey != "" {
			aliases = []string{desc.SendKey}
		}
		if desc.Kind == FieldKindFixed2 {
			wantAmt, wantSt := parseExactFixed(want, 2)
			gotAmt, gotSt, errMsg := readAliasFixed(doc, 2, aliases...)
			ident.PolicyFieldStates[desc.LogicalKey] = gotSt
			if !isReceipt || gotSt != FieldStateMissing || errMsg != "" {
				if errMsg != "" || (wantSt != FieldStateValid && wantSt != FieldStateZero) || (gotSt != FieldStateValid && gotSt != FieldStateZero) || gotAmt != wantAmt {
					addBlock("header_policy_amount_mismatch", desc.LogicalKey, "智邦合同返利或运费金额字段与订单不一致")
				}
			}
		} else {
			gotText, gotSt, errMsg := readAliasTextStrict(doc, aliases...)
			ident.PolicyFieldStates[desc.LogicalKey] = gotSt
			if !isReceipt || gotSt != FieldStateMissing || errMsg != "" {
				if errMsg != "" || gotSt != FieldStateValid || gotText != strings.TrimSpace(want) {
					addBlock("header_policy_text_mismatch", desc.LogicalKey, "智邦合同搭赠摘要或运费承担方式与订单不一致")
				}
			}
		}
	}

	// Configured header business fields (strict text, preserves leading zeros, checks aliases).
	for _, desc := range intent.FieldTable.HeaderFields {
		want, hasWant := intent.Header.HeaderFields[desc.LogicalKey]
		if !hasWant || want == "" {
			continue
		}
		aliases := desc.WireAliases
		if len(aliases) == 0 && desc.SendKey != "" {
			aliases = []string{desc.SendKey}
		}
		gotText, gotSt, errMsg := readAliasTextStrict(doc, aliases...)
		ident.HeaderFieldStates[desc.LogicalKey] = gotSt
		if !isReceipt || gotSt != FieldStateMissing || errMsg != "" {
			if errMsg != "" || gotSt != FieldStateValid || gotText != strings.TrimSpace(want) {
				addBlock("header_business_field_mismatch", desc.LogicalKey, "智邦合同业务字段与开单内容不一致")
			}
		}
	}
	return ident, blockers
}

func tarjanSCC(n int, adj [][]int) [][]int {
	index := 0
	indices := make([]int, n)
	lowlink := make([]int, n)
	onStack := make([]bool, n)
	for i := 0; i < n; i++ {
		indices[i] = -1
	}
	var stack []int
	var sccs [][]int
	var strongConnect func(v int)
	strongConnect = func(v int) {
		indices[v] = index
		lowlink[v] = index
		index++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range adj[v] {
			if indices[w] < 0 {
				strongConnect(w)
				if lowlink[w] < lowlink[v] {
					lowlink[v] = lowlink[w]
				}
			} else if onStack[w] {
				if indices[w] < lowlink[v] {
					lowlink[v] = indices[w]
				}
			}
		}
		if lowlink[v] == indices[v] {
			var comp []int
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			sccs = append(sccs, comp)
		}
	}
	for v := 0; v < n; v++ {
		if indices[v] < 0 {
			strongConnect(v)
		}
	}
	return sccs
}

// SINGLE-TREE ADAPTER (remove on integration): contract_submit.go still invokes service.verify before patch.
// Forwards strictly to the single unified EvaluateContract pure entry point without legacy dual-matching.
func (service *contractService) verify(saved, sent Object, total int64) error {
	if saved == nil || sent == nil {
		return Conflict("智邦返回报文或提交报文为空")
	}
	intent, err := service.buildSingleTreeFrozenIntent(0, 0, false, nil, sent, total)
	if err != nil {
		return err
	}
	obs := EvaluateContract(StageFirst, intent, Wire{
		Endpoint:         ContractEndpointDetail,
		TransportOutcome: TransportOutcomeOK,
		HTTP:             200,
		Parsed:           saved,
	}, nil)
	if len(obs.Blockers) > 0 {
		return Conflict(obs.Blockers[0].Message)
	}
	return nil
}
