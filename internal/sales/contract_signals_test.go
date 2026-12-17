package sales

import (
	"strings"
	"testing"
)

func TestContractControlProof(t *testing.T) {
	for _, text := range []string{"审批不通过", "审批已拒绝", "审批被拒绝", "等待审批中", "审批已被驳回"} {
		_, signals := extractApprovalSignals(Wire{Endpoint: ContractEndpointDetailPatch, Parsed: Object{"ok": true, "Msg": text, "report": Object{"saved": true}}}, "patch")
		if !signals.veto() {
			t.Fatal(text)
		}
	}
	for _, text := range []string{"无需审批", "操作成功", "审批流程说明"} {
		_, signals := extractApprovalSignals(Wire{Endpoint: ContractEndpointDetailPatch, Parsed: Object{"ok": true, "Msg": text, "report": Object{"saved": true}}}, "patch")
		if signals.veto() || signals.Clear {
			t.Fatal(text)
		}
	}
	_, proof := extractApprovalSignals(Wire{Endpoint: ContractEndpointDetail, Parsed: Object{"Code": 200, "Data": Object{"SpStatus": "无需审批", "CurSp": ""}}}, "final")
	valid := func() bool { return proof.valid(4, ContractEndpointDetail, "final", "") }
	if !valid() {
		t.Fatal(proof)
	}
	proof.Paths = 0
	if valid() {
		t.Fatal("missing paths")
	}
	proof.Paths = 3
	proof.Clear = false
	if valid() {
		t.Fatal("missing primary approval")
	}
}

func TestCanonicalBillDigest(t *testing.T) {
	canonical := "bill1_" + strings.Repeat("A", 43)
	if !validBillDigest(canonical) {
		t.Fatal("canonical digest rejected")
	}
	for _, value := range []string{"", "   ", canonical + "=", canonical[:48] + "B", strings.Repeat("a", 64)} {
		if validBillDigest(value) {
			t.Fatal("noncanonical digest accepted")
		}
	}
}
