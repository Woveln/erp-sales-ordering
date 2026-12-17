package sales

import (
	"encoding/json"
	"testing"
)

func TestExplicitCreateSuccessBoundary(test *testing.T) {
	intent := FrozenIntent{AddRequestDigest: storeHash("request")}
	for _, scenario := range []string{"success", "null", "missingMessage", "blankMessage", "data", "error", "transport", "digest", "request", "duplicate"} {
		test.Run(scenario, func(test *testing.T) {
			doc := Object{"Code": json.Number("200"), "Msg": "新增成功"}
			switch scenario {
			case "null":
				doc["Data"] = nil
			case "missingMessage":
				delete(doc, "Msg")
			case "blankMessage":
				doc["Msg"] = " "
			case "data":
				doc["Data"] = Object{"Ord": 48}
			case "error":
				doc["error"] = "rejected"
			}
			raw := []byte(jsonText(doc))
			if scenario == "duplicate" {
				raw = []byte(`{"Code":200,"Code":200,"Msg":"成功"}`)
			}
			wire := Wire{Endpoint: ContractEndpointAdd, Method: "POST", HTTP: 200, TransportOutcome: TransportOutcomeOK, RequestDigest: intent.AddRequestDigest, Raw: raw, RawDigest: contractSHA256Hex(raw)}
			switch scenario {
			case "transport":
				wire.TransportOutcome = TransportOutcomeTimeout
			case "digest":
				wire.RawDigest = storeHash("other")
			case "request":
				wire.RequestDigest = storeHash("other")
			}
			if explicitCreateSuccess(wire, intent) != (scenario == "success" || scenario == "null") {
				test.Fatal(scenario)
			}
		})
	}
}

func TestLookupProofFrozenBoundary(test *testing.T) {
	intent := FrozenIntent{OrderNumber: "S1", AddRequestDigest: storeHash("request"), ExpectedRemoteOrd: 48, Customer: FrozenCustomerIdentity{TrustedRemoteCustomerID: 7}}
	proof := contractLookupProof{Ord: 48, Customer: 7, Number: "S1", Request: intent.AddRequestDigest, Global: storeHash("global"), Scoped: storeHash("scoped")}
	if !proof.valid(intent) {
		test.Fatal("valid proof")
	}
	for _, scenario := range []string{"customer", "ord", "number", "request", "global", "scoped"} {
		other := proof
		switch scenario {
		case "customer":
			other.Customer = 8
		case "ord":
			other.Ord = 49
		case "number":
			other.Number = "S2"
		case "request":
			other.Request = storeHash("other")
		case "global":
			other.Global = ""
		case "scoped":
			other.Scoped = ""
		}
		if other.valid(intent) {
			test.Fatal(scenario)
		}
	}
}
