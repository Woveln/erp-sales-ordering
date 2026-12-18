package sales

import (
	"strings"
)

const approvalVersion = 5

type approvalSignals struct {
	Version      int
	Endpoint     ContractEndpointKind
	Phase        string
	Digest       string
	Absent       bool   `json:",omitempty"`
	Malformed    bool   `json:",omitempty"`
	Issue        string `json:",omitempty"`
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
	BridgeShape  string `json:",omitempty"`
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

func (signals *approvalSignals) reject(issue string) {
	signals.Malformed = true
	if signals.Issue == "" || issue < signals.Issue {
		signals.Issue = issue
	}
}

func (signals *approvalSignals) message(value any, path string) {
	switch value {
	case "", "ok", "OK", "操作成功", "无需审批", "审批流程说明", "Mock contract stored":
	default:
		signals.reject(path + "Msg:unrecognized")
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

func (walk *signalWalk) control(doc Object, path string, bit uint32) {
	signals := walk.proof
	prefix := "root."
	if path != "" {
		prefix += path + "."
	}
	if doc == nil || walk.remaining <= 0 {
		signals.reject(prefix + "invalid_object")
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
			signals.reject(prefix + "SpStatus:unknown")
		}
	} else if path == "Data" && signals.Endpoint == ContractEndpointDetail {
		signals.reject(prefix + "SpStatus:missing")
	}
	if raw, ok := doc["CurSp"]; ok && raw != nil {
		text, valid := raw.(string)
		if !valid {
			signals.reject(prefix + "CurSp:type")
		} else if strings.TrimSpace(text) != "" {
			signals.Reviewer = true
			if doc["SpStatus"] != "待审批" {
				signals.reject(prefix + "CurSp:conflict")
			}
		}
	}
	for key := range doc {
		for _, reserved := range []string{"SpStatus", "CurSp", "Msg", "Code", "Data", "ok", "error", "saved", "report"} {
			if strings.EqualFold(strings.TrimSpace(key), reserved) && key != reserved {
				signals.reject(prefix + reserved + ":alias")
			}
		}
		switch key {
		case "error", "saved", "report", "ok":
			signals.reject(prefix + key + ":unexpected")
		case "Data":
			if path != "" {
				signals.reject(prefix + "Data:nested")
			} else if signals.Endpoint != ContractEndpointAdd || doc[key] != nil {
				walk.control(signalObject(doc[key]), key, 2)
			}
		case "Msg":
			signals.message(doc[key], prefix)
		}
	}
}

func extractApprovalSignals(wire Wire, phase string) (Object, *approvalSignals) {
	root := wire.Parsed
	signals := &approvalSignals{Version: approvalVersion, Endpoint: wire.Endpoint, Phase: phase, Digest: wire.RawDigest}
	if len(wire.Raw) > 0 {
		decoded, err := decodeStrictEnvelopeJSONObject(wire.Raw)
		if err != nil || wire.RawDigest != "" && contractSHA256Hex(wire.Raw) != wire.RawDigest || root != nil && storeHash(decoded) != storeHash(root) {
			signals.reject("envelope:decode_or_digest")
		}
		root = decoded
		if wire.NestedParsed != nil {
			nested, nestedErr := validateContractNestedJSON(wire.Endpoint, root)
			if nestedErr != nil || storeHash(nested) != storeHash(wire.NestedParsed) {
				signals.reject("nested:decode_or_digest")
			}
		}
	} else if root == nil {
		signals.Absent = true
	}
	if wire.Truncated {
		signals.reject("envelope:truncated")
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
		case ContractEndpointShippingRead, ContractEndpointShippingWrite, ContractEndpointDetailPatch:
			signals.Paths = 1
			switch {
			case wire.HTTP == 504 && apiTimeout(root):
				signals.BridgeShape = "timeout"
			case wire.Endpoint == ContractEndpointDetailPatch && strings.HasSuffix(wire.Path, "/detail-submissions") && root["schema"] == detailSubmissionSchema:
				signals.BridgeShape = detailSubmissionSchema
			case wire.Endpoint == ContractEndpointDetailPatch && strings.HasSuffix(wire.Path, "/completion-submissions") && root["schema"] == completionSubmissionSchema:
				signals.BridgeShape = completionSubmissionSchema
			case wire.Endpoint == ContractEndpointDetailPatch && exactKeys(root, "ok", "report") && root["ok"] == true:
				signals.BridgeShape = "report"
			case wire.Endpoint != ContractEndpointDetailPatch && validShippingDocument(root, wire.Endpoint == ContractEndpointShippingWrite):
				signals.BridgeShape = "address"
			default:
				signals.Malformed = true
			}
		case ContractEndpointAdd, ContractEndpointDetail:
			if wire.Endpoint == ContractEndpointAdd && wire.Method == "POST" && wire.HTTP == 200 && wire.TransportOutcome == TransportOutcomeOK &&
				len(wire.Raw) > 0 && wire.RawDigest != "" && !signals.Malformed && exactKeys(root, "Code", "Msg", "Data") &&
				exactContractNumber(root["Code"], 200) && root["Data"] == nil && (root["Msg"] == "保存成功" || root["Msg"] == "成功") {
				walk.control(Object{"Code": root["Code"], "Data": nil}, "", 1)
			} else if data, object := root["Data"].(Object); object && phase != string(StageReceipt) && wire.Endpoint == ContractEndpointDetail && wire.Method == "POST" && wire.HTTP == 200 && wire.TransportOutcome == TransportOutcomeOK &&
				len(wire.Raw) > 0 && wire.RawDigest != "" && !wire.Truncated && !signals.Malformed && exactKeys(root, "Code", "Msg", "Data") &&
				exactContractNumber(root["Code"], 200) && (root["Msg"] == "成功" || (root["Msg"] == nil || isText(root["Msg"])) && data["SpStatus"] == "无需审批" && detailCurSpEmpty(data)) {
				walk.control(Object{"Code": root["Code"], "Data": data}, "", 1)
			} else {
				walk.control(root, "", 1)
			}
		default:
			signals.Malformed = true
		}
	}
	signals.Verdict = signals.verdict()
	return root, signals
}

func detailCurSpEmpty(data Object) bool {
	value, exists := data["CurSp"]
	if !exists || value == nil {
		return true
	}
	text, ok := value.(string)
	return ok && strings.TrimSpace(text) == ""
}

func isText(value any) bool {
	_, ok := value.(string)
	return ok
}
