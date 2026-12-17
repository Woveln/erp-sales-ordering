package sales

import (
	"regexp"
	"strings"
)

const approvalVersion = 4

var approvalResult = regexp.MustCompile(`^(?:修改|已|被|正在|等待|待|未|请)?审批(?:已|被|已被|未|不|没有|无需|尚未|正在|需|待)*(?:拒绝|驳回|撤回|批准|同意|审核|通过|完成|失败|成功|结束|中|退回|取消|作废|否决|拒批|未通过|不通过)$`)

type approvalSignals struct {
	Version      int
	Endpoint     ContractEndpointKind
	Phase        string
	Digest       string
	Absent       bool   `json:",omitempty"`
	Malformed    bool   `json:",omitempty"`
	Pending      bool   `json:",omitempty"`
	Clear        bool   `json:",omitempty"`
	Reviewer     bool   `json:",omitempty"`
	Notes        bool   `json:",omitempty"`
	Paths        uint32 `json:",omitempty"`
	Verdict      string
	Primary      uint32 `json:",omitempty"`
	MainStatus   string `json:",omitempty"`
	MainReviewer string `json:",omitempty"`
	Negative     bool   `json:",omitempty"`
}

func (signals approvalSignals) verdict() string {
	switch {
	case signals.Malformed || signals.Negative || signals.Pending && signals.Clear || signals.Reviewer && !signals.Pending:
		return "invalid"
	case signals.Pending:
		return "pending"
	case signals.Notes:
		return "unconfirmed"
	case signals.Absent:
		return "absent"
	default:
		return "checked"
	}
}

func (signals *approvalSignals) valid(version int, endpoint ContractEndpointKind, phase, digest string) bool {
	if signals == nil || signals.Version != version || signals.Endpoint != endpoint || signals.Phase != phase || signals.Digest != digest || signals.Verdict != signals.verdict() {
		return false
	}
	if signals.Absent {
		return signals.Paths == 0 && !signals.Clear && !signals.Pending && !signals.Reviewer && !signals.Notes
	}
	if version == 3 {
		return true
	}
	if signals.Paths == 0 {
		return signals.Malformed
	}
	if signals.Paths&1 == 0 || signals.Paths > 255 || signals.Paths&160 != 0 && signals.Paths&8 == 0 || signals.Paths&64 != 0 && signals.Paths&6 == 0 {
		return false
	}
	if endpoint == ContractEndpointDetail || endpoint == ContractEndpointAdd {
		if signals.Primary != 1 && signals.Primary != 2 || signals.Paths&signals.Primary == 0 || signals.Paths & ^uint32(3) != 0 {
			return false
		}
		if signals.MainStatus == "clear" && !signals.Clear || signals.MainStatus == "pending" && !signals.Pending {
			return false
		}
	}
	return true
}

func (signals *approvalSignals) veto() bool {
	return signals != nil && signals.Verdict != "checked" && signals.Verdict != "absent"
}

func (signals *approvalSignals) message(value any) {
	text, ok := value.(string)
	if !ok {
		signals.Malformed = true
		return
	}
	for _, part := range strings.FieldsFunc(text, func(char rune) bool { return strings.ContainsRune("，,；;。！!\n", char) }) {
		switch strings.TrimSpace(part) {
		case "待审批", "修改待审批", "请手选审批人", "请选择审批人", "审批中", "等待审批", "等待审批中", "正在审批":
			signals.Pending = true
		case "无需审批":
			continue
		case "已通过", "已批准", "拒绝", "撤回", "审批拒绝", "审批未通过", "已审批", "审批通过", "未审核":
			signals.Malformed = true
		default:
			if approvalResult.MatchString(strings.TrimSpace(part)) {
				signals.Malformed = true
			}
		}
	}
}

func signalObject(value any) Object {
	if text, ok := value.(string); ok {
		parsed, err := decodeStrictNestedJSON(text, true, false)
		if err != nil {
			return nil
		}
		return Obj(parsed)
	}
	return Obj(value)
}

type signalWalk struct {
	proof     *approvalSignals
	remaining int
}

func (walk *signalWalk) extension(value any, depth int) {
	walk.remaining--
	if depth > 16 || walk.remaining < 0 {
		walk.proof.Malformed = true
		return
	}
	switch nested := value.(type) {
	case Object:
		for key, item := range nested {
			if strings.EqualFold(key, "ok") && item != true || strings.EqualFold(key, "error") && item != nil {
				walk.proof.Negative = true
			}
			if strings.EqualFold(key, "SpStatus") || strings.EqualFold(key, "CurSp") || strings.EqualFold(key, "saved") && item != true {
				walk.proof.Malformed = true
				return
			}
			walk.extension(item, depth+1)
		}
	case []any:
		for _, item := range nested {
			walk.extension(item, depth+1)
		}
	}
}

func (walk *signalWalk) control(doc Object, path string, bit uint32) {
	signals := walk.proof
	if doc == nil || walk.remaining <= 0 {
		signals.Malformed = true
		return
	}
	walk.remaining--
	signals.Paths |= bit
	if bit == signals.Primary {
		primary := observeApproval(doc, StageReceipt)
		signals.MainReviewer = primary.ReviewerState
		switch primary.Status {
		case "":
			signals.MainStatus = "missing"
		case `"无需审批"`:
			signals.MainStatus = "clear"
		case `"待审批"`:
			signals.MainStatus = "pending"
		default:
			signals.MainStatus = "invalid"
		}
	}
	if value, ok := doc["ok"]; ok && value != true && (path != "" || doc["error"] == nil) {
		signals.Negative = true
	}
	if value, ok := doc["error"]; ok && value != nil && (path != "" || doc["ok"] != false) {
		signals.Negative = true
	}
	if raw, ok := doc["SpStatus"]; ok {
		switch raw {
		case "无需审批":
			signals.Clear = true
		case "待审批":
			signals.Pending = true
		default:
			signals.Malformed = true
		}
	}
	if raw, ok := doc["CurSp"]; ok && raw != nil {
		text, valid := raw.(string)
		if !valid {
			signals.Malformed = true
		} else if strings.TrimSpace(text) != "" {
			signals.Reviewer = true
			if doc["SpStatus"] != "待审批" {
				signals.Malformed = true
			}
		}
	}
	for key := range doc {
		for _, reserved := range []string{"SpStatus", "CurSp", "Msg", "report", "detail", "notes", "saved", "rows"} {
			if key != reserved && strings.EqualFold(key, reserved) {
				signals.Malformed = true
			}
		}
		if strings.EqualFold(key, "Data") && key != "data" && key != "Data" {
			signals.Malformed = true
		}
	}
	if path == "report.rows" {
		return
	}
	if msg, ok := doc["Msg"]; ok {
		signals.message(msg)
	}
	if raw, ok := doc["notes"]; ok {
		notes, valid := raw.([]any)
		if !valid {
			signals.Malformed = true
		}
		if len(notes) > 0 {
			signals.Notes = true
		}
		for _, item := range notes {
			walk.proof.message(item)
		}
	}
	if _, lower := doc["data"]; lower {
		if _, upper := doc["Data"]; upper {
			signals.Malformed = true
		}
	}
	for key, value := range doc {
		patch := signals.Endpoint == ContractEndpointDetailPatch
		shipping := signals.Endpoint == ContractEndpointShippingRead || signals.Endpoint == ContractEndpointShippingWrite
		switch {
		case path == "" && key == "Data":
			if signals.Endpoint == ContractEndpointAdd && value == nil {
				continue
			}
			walk.control(signalObject(value), key, 2)
			continue
		case path == "" && (patch || shipping) && key == "data":
			walk.control(signalObject(value), key, 4)
			continue
		case path == "" && (patch || shipping) && key == "report":
			walk.control(signalObject(value), key, 8)
			continue
		case patch && key == "detail" && (path == "" || path == "report"):
			mask := uint32(16)
			if path != "" {
				mask = 32
			}
			walk.control(signalObject(value), "detail", mask)
			continue
		case shipping && key == "report" && (path == "Data" || path == "data"):
			walk.control(signalObject(value), "nestedReport", 64)
			continue
		}
		switch key {
		case "SpStatus", "CurSp", "Msg", "notes", "Intro", "Intro2", "Remark", "ProductName", "CompanyName", "customer", "shipping_address", "request", "request_body", "contractlist", "contractList":
			continue
		case "saved":
			if (patch || shipping) && value != true {
				signals.Notes = true
			}
			continue
		case "rows":
			if path == "report" && signals.Endpoint == ContractEndpointDetailPatch {
				if text, ok := value.(string); ok {
					value, _ = decodeStrictNestedJSON(text, false, true)
				}
				rows, ok := value.([]any)
				if !ok {
					signals.Malformed = true
				}
				for _, row := range rows {
					walk.control(Obj(row), "report.rows", 128)
				}
				continue
			}
		}
		walk.extension(value, 1)
	}
}

func extractApprovalSignals(wire Wire, phase string) (Object, *approvalSignals) {
	root := wire.Parsed
	signals := &approvalSignals{Version: approvalVersion, Endpoint: wire.Endpoint, Phase: phase, Digest: wire.RawDigest}
	if len(wire.Raw) > 0 {
		decoded, err := decodeStrictEnvelopeJSONObject(wire.Raw)
		if err != nil || wire.RawDigest != "" && contractSHA256Hex(wire.Raw) != wire.RawDigest || root != nil && storeHash(decoded) != storeHash(root) {
			signals.Malformed = true
		}
		root = decoded
		if wire.NestedParsed != nil {
			nested, nestedErr := validateContractNestedJSON(wire.Endpoint, root)
			if nestedErr != nil || storeHash(nested) != storeHash(wire.NestedParsed) {
				signals.Malformed = true
			}
		}
	} else if root == nil {
		signals.Absent = true
	}
	if wire.Truncated {
		signals.Malformed = true
	}
	walk := signalWalk{signals, 4096}
	if root != nil {
		if wire.Endpoint == ContractEndpointAdd || wire.Endpoint == ContractEndpointDetail {
			signals.Primary = 1
			if _, wrapped := root["Code"]; wrapped && root["Data"] != nil {
				signals.Primary = 2
			}
		}
		switch wire.Endpoint {
		case ContractEndpointList, ContractEndpointShippingHealth, ContractEndpointShippingList:
		case ContractEndpointAdd, ContractEndpointDetail, ContractEndpointDetailPatch, ContractEndpointShippingRead, ContractEndpointShippingWrite:
			walk.control(root, "", 1)
		default:
			signals.Malformed = true
		}
	}
	signals.Verdict = signals.verdict()
	return root, signals
}
