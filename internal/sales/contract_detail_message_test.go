package sales

import (
	"testing"
)

func TestDetailSuccessMessage(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*Wire, Object, Object)
		phase  string
		want   string
	}{
		{name: "success", want: "checked"},
		{name: "unknownMessage", mutate: func(_ *Wire, root, _ Object) { root["Msg"] = "单据无需审批" }, want: "checked"},
		{name: "nilMessage", mutate: func(_ *Wire, root, _ Object) { root["Msg"] = nil }, want: "checked"},
		{name: "blankCurSp", mutate: func(_ *Wire, root, data Object) { root["Msg"] = "提示"; data["CurSp"] = "  " }, want: "checked"},
		{name: "near", mutate: func(_ *Wire, root, _ Object) { root["Msg"] = "成功 " }, want: "checked"},
		{name: "numberMessage", mutate: func(_ *Wire, root, _ Object) { root["Msg"] = 3 }, want: "invalid"},
		{name: "booleanMessage", mutate: func(_ *Wire, root, _ Object) { root["Msg"] = false }, want: "invalid"},
		{name: "objectMessage", mutate: func(_ *Wire, root, _ Object) { root["Msg"] = Object{} }, want: "invalid"},
		{name: "arrayMessage", mutate: func(_ *Wire, root, _ Object) { root["Msg"] = []any{} }, want: "invalid"},
		{name: "dataMessage", mutate: func(_ *Wire, _, data Object) { data["Msg"] = "未知" }, want: "invalid"},
		{name: "missingStatus", mutate: func(_ *Wire, root, data Object) { root["Msg"] = "提示"; delete(data, "SpStatus") }, want: "invalid"},
		{name: "unknownStatus", mutate: func(_ *Wire, root, data Object) { root["Msg"] = "提示"; data["SpStatus"] = "已完成" }, want: "invalid"},
		{name: "pending", mutate: func(_ *Wire, root, data Object) { root["Msg"], data["SpStatus"] = "提示", "待审批" }, want: "invalid"},
		{name: "missingStatusSuccessMessage", mutate: func(_ *Wire, _, data Object) { delete(data, "SpStatus") }, want: "invalid"},
		{name: "unknownStatusSuccessMessage", mutate: func(_ *Wire, _, data Object) { data["SpStatus"] = "已完成" }, want: "invalid"},
		{name: "pendingSuccessMessage", mutate: func(_ *Wire, root, data Object) { root["Msg"], data["SpStatus"] = "成功", "待审批" }, want: "pending"},
		{name: "conflict", mutate: func(_ *Wire, root, data Object) { root["Msg"] = "提示"; data["CurSp"] = "审核人" }, want: "invalid"},
		{name: "nonStringReviewer", mutate: func(_ *Wire, root, data Object) { root["Msg"] = "提示"; data["CurSp"] = true }, want: "invalid"},
		{name: "dataAlias", mutate: func(_ *Wire, _, data Object) { data["spstatus"] = "无需审批" }, want: "invalid"},
		{name: "nestedData", mutate: func(_ *Wire, _, data Object) { data["Data"] = Object{} }, want: "invalid"},
		{name: "negative", mutate: func(_ *Wire, _, data Object) { data["error"] = "失败" }, want: "invalid"},
		{name: "extra", mutate: func(_ *Wire, root, _ Object) { root["extra"] = true }, want: "invalid"},
		{name: "code", mutate: func(_ *Wire, root, _ Object) { root["Code"] = 201 }, want: "invalid"},
		{name: "textCode", mutate: func(_ *Wire, root, _ Object) { root["Code"] = "200" }, want: "invalid"},
		{name: "get", mutate: func(wire *Wire, _, _ Object) { wire.Method = "GET" }, want: "invalid"},
		{name: "http", mutate: func(wire *Wire, _, _ Object) { wire.HTTP = 201 }, want: "invalid"},
		{name: "transport", mutate: func(wire *Wire, _, _ Object) { wire.TransportOutcome = TransportOutcomeTimeout }, want: "invalid"},
		{name: "truncated", mutate: func(wire *Wire, _, _ Object) { wire.Truncated = true }, want: "invalid"},
		{name: "missingDigest", mutate: func(wire *Wire, _, _ Object) { wire.RawDigest = "" }, want: "invalid"},
		{name: "wrongDigest", mutate: func(wire *Wire, _, _ Object) { wire.RawDigest = storeHash("wrong") }, want: "invalid"},
		{name: "add", mutate: func(wire *Wire, _, _ Object) { wire.Endpoint = ContractEndpointAdd }, want: "invalid"},
		{name: "receipt", phase: string(StageReceipt), want: "invalid"},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := Object{"SpStatus": "无需审批", "CurSp": nil}
			root := Object{"Code": 200, "Msg": "成功", "Data": data}
			wire := Wire{Endpoint: ContractEndpointDetail, Method: "POST", HTTP: 200, TransportOutcome: TransportOutcomeOK}
			if test.mutate != nil {
				test.mutate(&wire, root, data)
			}
			wire.Raw = []byte(jsonText(root))
			wire.RawDigest = contractSHA256Hex(wire.Raw)
			if test.name == "missingDigest" {
				wire.RawDigest = ""
			} else if test.name == "wrongDigest" {
				wire.RawDigest = storeHash("wrong")
			}
			phase := test.phase
			if phase == "" {
				phase = string(StageFirst)
			}
			original, signals := extractApprovalSignals(wire, phase)
			if signals.Verdict != test.want || jsonText(original["Msg"]) != jsonText(root["Msg"]) || signals.Digest != wire.RawDigest {
				t.Fatalf("got %#v, want %s", signals, test.want)
			}
			if test.name == "success" && (!signals.Clear || signals.Paths != 3 || signals.MainReviewer != "null") {
				t.Fatal(signals)
			}
		})
	}
}
