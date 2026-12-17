package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

var configureContractNegotiation func(*contractService) error

type creationPreviewKey struct{}

func creationAliases(doc Object, intent FrozenIntent, ord int64) bool {
	for key, value := range doc {
		switch strings.ToLower(key) {
		case "htid":
			if value != intent.OrderNumber {
				return false
			}
		case "companyid", "customerid", "customer_id", "company_id":
			if !exactContractNumber(value, intent.Customer.TrustedRemoteCustomerID) {
				return false
			}
		case "companyname":
			if value != intent.Customer.CustomerName {
				return false
			}
		case "ord":
			if !exactContractNumber(value, ord) {
				return false
			}
		}
	}
	return true
}

type contractProof struct {
	CompletionSchema       string `json:",omitempty"`
	DetailSubmissionSchema string `json:",omitempty"`
	ShippingGuard          string `json:",omitempty"`
	CreateRequestID        string
	Instance               string
	Tenant                 string
	Namespace              string
	Reference              string
	SemanticDigest         string
}

func exactContractNumber(value any, expected int64) bool {
	number, ok := value.(json.Number)
	return ok && expected > 0 && number.String() == formatPositiveOrd(expected)
}

func creationBinding(intent FrozenIntent, obs Observation) string {
	return storeHash([]any{intent.Creation, intent.Instance, intent.OrderID, intent.ReturnRevision, intent.Attempt, intent.OrderNumber, intent.Customer, intent.AddRequestDigest, obs.RawDigest, obs.Identity.RemoteOrd})
}

func matchesCreationReceipt(wire Wire, intent FrozenIntent, ord int64) bool {
	root, err := decodeStrictJSONObject(wire.Raw)
	data := Obj(root["Data"])
	return err == nil && creationAliases(data, intent, ord) && creationAliases(root, intent, ord) && exactContractNumber(root["Code"], 200) && exactContractNumber(data["Ord"], ord) &&
		data["HTId"] == intent.OrderNumber && data["HTID"] == intent.OrderNumber &&
		exactContractNumber(data["CompanyId"], intent.Customer.TrustedRemoteCustomerID) && data["CompanyName"] == intent.Customer.CustomerName
}

func (service *contractService) creationProof(ctx context.Context, order Object, customer FrozenCustomerIdentity) (*contractProof, error) {
	if service.negotiate == nil {
		return nil, nil
	}
	if service.creationSource == "" || Obj(order["snapshot"])["contract_customer_source"] != service.creationSource {
		return nil, Conflict("原订单客户来源未核实，请人工核对")
	}
	proof, err := service.negotiate(ctx)
	if err != nil {
		return nil, err
	}
	if !customer.RemoteCustomerIDVerified || customer.TrustedRemoteCustomerID <= 0 {
		return nil, Conflict("未核实合同客户档案编号")
	}
	record, err := service.app.Catalog.Customer(ctx, customer.LocalCustomerID, true)
	if err != nil {
		return nil, err
	}
	if Int(record["id"]) != customer.LocalCustomerID || record["zhibang_customer_id"] != formatPositiveOrd(customer.TrustedRemoteCustomerID) || record["name"] != customer.CustomerName {
		return nil, Conflict("合同客户与原档案不一致")
	}
	if preview, ok := ctx.Value(creationPreviewKey{}).(*contractProof); ok {
		if order["id"] == "preflight" {
			*preview = proof
			return &proof, nil
		}
		if *preview != proof {
			return nil, Conflict("合同创建能力已变化，请重新核对")
		}
	}
	var raw string
	err = service.app.DB.QueryRowContext(ctx, `SELECT detail_json FROM contract_claim_history WHERE order_id=? AND reason='claim_started' ORDER BY revision DESC LIMIT 1`, order["id"]).Scan(&raw)
	if err == nil {
		var root storeEvent
		if json.Unmarshal([]byte(raw), &root) != nil || root.Intent == nil {
			return nil, storeInvalid()
		}
		if root.Intent.ReturnRevision == Int(order["return_revision"]) {
			stored := root.Intent.Creation
			if stored == nil || stored.CreateRequestID == "" {
				return nil, storeInvalid()
			}
			proof.CreateRequestID = stored.CreateRequestID
			if proof != *stored {
				return nil, Conflict("合同创建凭证已变化，请人工核对原合同")
			}
			return &proof, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	proof.CreateRequestID = UUID()
	return &proof, nil
}

func (service *contractService) revalidateCreation(ctx context.Context, intent FrozenIntent) error {
	if service.negotiate == nil && intent.Creation == nil {
		return nil
	}
	if service.negotiate == nil || intent.Creation == nil || intent.Creation.CreateRequestID == "" || !service.originOK() || service.claimInstance() != intent.Instance {
		return storeInvalid()
	}
	current, err := service.negotiate(ctx)
	if err != nil {
		return err
	}
	current.CreateRequestID = intent.Creation.CreateRequestID
	if current != *intent.Creation {
		return Conflict("合同创建凭证已变化，请人工核对原合同")
	}
	return nil
}
