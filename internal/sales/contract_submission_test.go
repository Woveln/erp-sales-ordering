package sales

import (
	"context"
	"encoding/json"
	"testing"
)

func TestDetailSubmissionEvidence(test *testing.T) {
	raw := []byte(`{"request_id":"123e4567-e89b-42d3-a456-426614174000","rows":[{"row_id":97,"business_type":"赠送"}]}`)
	key := detailSubmissionIntent{ID: "123e4567-e89b-42d3-a456-426614174000", Digest: submissionDigest(65, raw), BodyDigest: contractSHA256Hex(raw), Tenant: "loopback", Instance: UUID(), Source: "fixture", OrderID: UUID(), Revision: 2, Ord: 65}
	if key.Digest != "e50a710ada68aac036393041341f4cec58dbae4eec6a45b7da3de3f916a3cddc" || submissionDigest(65, append(raw, '\n')) == key.Digest {
		test.Fatal("digest")
	}
	intent := FrozenIntent{Instance: key.Source, OrderID: key.OrderID, ReturnRevision: key.Revision, Creation: &contractProof{DetailSubmissionSchema: detailSubmissionSchema, Tenant: key.Tenant, Instance: key.Instance}}
	event := storeEvent{Kind: WriteKindDetailPost, Request: key.BodyDigest, DetailSubmission: &key}
	var restored storeEvent
	if json.Unmarshal([]byte(jsonText(event)), &restored) != nil || restored.DetailSubmission == nil || !restored.DetailSubmission.valid(intent, 65, key.BodyDigest) {
		test.Fatal("operation binding")
	}
	doc := Object{"schema": detailSubmissionSchema, "tenant": key.Tenant, "ord": json.Number("65"), "request_id": key.ID, "request_digest": key.Digest, "state": "confirmed", "ok": true, "attempted": true, "upstream_report": "saved", "readback_matches": true, "independently_verified": true, "actual_save_count": nil, "retry_allowed": false}
	if !key.confirmed(200, doc) {
		test.Fatal("positive evidence")
	}
	for field, bad := range (Object{"schema": "v2", "tenant": "other", "ord": "65", "request_id": UUID(), "request_digest": key.BodyDigest, "state": "pending", "ok": false, "attempted": nil, "upstream_report": "unknown", "readback_matches": false, "independently_verified": false, "actual_save_count": 1, "retry_allowed": true}) {
		original := doc[field]
		doc[field] = bad
		if key.confirmed(200, doc) {
			test.Fatal(field)
		}
		doc[field] = original
	}
	doc["state"], doc["ok"], doc["upstream_report"] = "pending", false, "unknown"
	calls := 0
	service := contractService{querySubmission: func(_ context.Context, actual detailSubmissionIntent) bool {
		calls++
		if key != actual {
			test.Fatal("changed request")
		}
		return actual.confirmed(202, doc)
	}}
	journal := storeJournal{Intent: intent, Writes: []storeEvent{restored}}
	for round := 0; round < 3; round++ {
		out := Object{}
		service.inspectSubmission(test.Context(), &journal, 65, out)
		if out["detail_submission"] != "unconfirmed" {
			test.Fatal(out)
		}
	}
	journal.Intent.ReturnRevision++
	service.inspectSubmission(test.Context(), &journal, 65, Object{})
	if calls != 3 {
		test.Fatal(calls)
	}
}
