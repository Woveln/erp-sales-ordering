package sales

import (
	"context"
	"strings"
)

const detailSubmissionSchema = "detail-submission/v1"

type detailSubmissionIntent struct {
	ID, Digest, BodyDigest, Instance, Tenant, OrderID, Source string
	Ord, Revision                                             int64
}

func submissionDigest(ord int64, raw []byte) string {
	return contractSHA256Hex(append([]byte(detailSubmissionSchema+"\n"+formatPositiveOrd(ord)+"\n"), raw...))
}

func (key detailSubmissionIntent) valid(intent FrozenIntent, ord int64, bodyDigest string) bool {
	proof := intent.Creation
	canonical, problem := canonicalUUID(key.ID)
	return proof != nil && proof.DetailSubmissionSchema == detailSubmissionSchema && proof.Tenant == "loopback" && key.Tenant == proof.Tenant && key.Instance == proof.Instance && key.Instance != "" && key.Source == intent.Instance && key.Source != "" && key.OrderID == intent.OrderID && key.OrderID != "" && key.Revision == intent.ReturnRevision && key.Ord == ord && ord > 0 && problem == "" && canonical == key.ID && len(key.ID) == 36 && key.ID[14] == '4' && strings.ContainsRune("89ab", rune(key.ID[19])) && storeDigestValid(key.Digest) && key.BodyDigest == bodyDigest && storeDigestValid(bodyDigest)
}

func (key detailSubmissionIntent) confirmed(status int, doc Object) bool {
	return status == 200 && exactKeys(doc, "schema", "tenant", "ord", "request_id", "request_digest", "ok", "state", "attempted", "upstream_report", "independently_verified", "readback_matches", "actual_save_count", "retry_allowed") && doc["schema"] == detailSubmissionSchema && doc["tenant"] == key.Tenant && exactContractNumber(doc["ord"], key.Ord) && doc["request_id"] == key.ID && doc["request_digest"] == key.Digest && doc["state"] == "confirmed" && doc["ok"] == true && doc["attempted"] == true && doc["upstream_report"] == "saved" && doc["independently_verified"] == true && doc["readback_matches"] == true && doc["actual_save_count"] == nil && doc["retry_allowed"] == false
}

func (service *contractService) inspectSubmission(ctx context.Context, journal *storeJournal, ord int64, out Object) {
	for _, event := range journal.Writes {
		key := event.DetailSubmission
		if event.Kind != WriteKindDetailPost || key == nil {
			continue
		}
		out["detail_submission"] = "unconfirmed"
		if service.querySubmission != nil && key.valid(journal.Intent, ord, event.Request) && service.querySubmission(ctx, *key) {
			out["detail_submission"] = "confirmed"
		}
		return
	}
}
