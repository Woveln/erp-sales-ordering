package sales

import (
	"strings"
	"testing"
)

func TestDetailSuccessMessage(t *testing.T) {
	for _, name := range strings.Fields("success near nested extra code textCode pending conflict encoded null get http transport truncated missingDigest wrongDigest add") {
		t.Run(name, func(t *testing.T) {
			data := Object{"SpStatus": "无需审批", "CurSp": nil}
			root := Object{"Code": 200, "Msg": "成功", "Data": data}
			wire := Wire{Endpoint: ContractEndpointDetail, Method: "POST", HTTP: 200, TransportOutcome: TransportOutcomeOK}
			want := "invalid"
			switch name {
			case "success":
				want = "checked"
			case "near":
				root["Msg"] = "成功 "
			case "nested":
				data["Msg"] = "成功"
			case "extra":
				root["extra"] = true
			case "code":
				root["Code"] = 201
			case "textCode":
				root["Code"] = "200"
			case "pending":
				data["SpStatus"] = "待审批"
				want = "pending"
			case "conflict":
				data["CurSp"] = "审核人"
			case "encoded":
				root["Data"] = jsonText(data)
			case "null":
				root["Data"] = nil
			case "get":
				wire.Method = "GET"
			case "http":
				wire.HTTP = 201
			case "transport":
				wire.TransportOutcome = TransportOutcomeTimeout
			case "truncated":
				wire.Truncated = true
			case "add":
				wire.Endpoint = ContractEndpointAdd
			}
			wire.Raw = []byte(jsonText(root))
			wire.RawDigest = contractSHA256Hex(wire.Raw)
			if name == "missingDigest" {
				wire.RawDigest = ""
			}
			if name == "wrongDigest" {
				wire.RawDigest = storeHash("wrong")
			}
			original, signals := extractApprovalSignals(wire, string(StageFirst))
			if signals.Verdict != want || original["Msg"] != root["Msg"] || signals.Digest != wire.RawDigest || name == "nested" && signals.Issue != "root.Data.Msg:unrecognized" || name == "success" && (!signals.Clear || signals.Paths != 3 || signals.MainReviewer != "null") {
				t.Fatal(signals)
			}
		})
	}
}
