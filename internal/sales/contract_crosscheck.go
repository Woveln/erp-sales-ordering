package sales

import (
	"context"
	"strings"
)

type contractLookupProof struct {
	Ord, Customer                   int64
	Number, Global, Scoped, Request string
}

func (intent FrozenIntent) ordinaryDetail() bool {
	return intent.CrossCheck && intent.DetailProductOrd && intent.Creation == nil && !intent.Shipping.Selected && intent.Customer.RemoteCustomerIDVerified && intent.Customer.TrustedRemoteCustomerID > 0
}

func rowTargetsConfirmed(row ObservedRow, line FrozenLineIntent, table EndpointFieldTable) bool {
	for _, field := range patchableDetailFields(table) {
		target := lineTargetForCustomField(line, field)
		if target == "" {
			continue
		}
		cell, present := row.CustomCells[customFieldWireKey(field)]
		if !present || cell.State != FieldStateValid && cell.State != FieldStateZero || !customValuesMatch(field, cell.Value, target) {
			return false
		}
	}
	return true
}

func readOnlyRowsEquivalent(intent FrozenIntent, first FrozenLineIntent, second FrozenLineIntent, firstRow ObservedRow, secondRow ObservedRow) bool {
	if !intent.CrossCheck || !rowTargetsConfirmed(firstRow, first, intent.FieldTable) || !rowTargetsConfirmed(secondRow, second, intent.FieldTable) {
		return false
	}
	first.RuleSource, second.RuleSource = "", ""
	first.LineOrigin, second.LineOrigin = "", ""
	first.IsSplit, second.IsSplit = false, false
	return linesInterchangeable(first, second)
}

func (proof *contractLookupProof) valid(intent FrozenIntent) bool {
	return proof != nil && proof.Ord > 0 && proof.Customer == intent.Customer.TrustedRemoteCustomerID && proof.Customer > 0 && proof.Number == intent.OrderNumber && proof.Request == intent.AddRequestDigest && storeDigestValid(proof.Global) && storeDigestValid(proof.Scoped) && (intent.ExpectedRemoteOrd == 0 || intent.ExpectedRemoteOrd == proof.Ord)
}

func resolvedOrd(obs Observation) int64 {
	if obs.Identity.LookupProof != nil {
		return obs.Identity.LookupProof.Ord
	}
	return obs.Identity.RemoteOrd
}

func (service *contractService) canCrossCheck(customer FrozenCustomerIdentity) bool {
	if service.app == nil || service.app.Mode != "zhibang" || service.simulatedCapabilities != nil || service.negotiate != nil || !customer.RemoteCustomerIDVerified || customer.TrustedRemoteCustomerID <= 0 || service.columns == nil {
		return false
	}
	catalog, ok := service.app.Catalog.(*catalogService)
	return ok && catalog.ContractOriginOK() && service.claimInstance() != "unknown"
}

func explicitCreateSuccess(wire Wire, intent FrozenIntent) bool {
	doc, err := decodeStrictEnvelopeJSONObject(wire.Raw)
	message, valid := doc["Msg"].(string)
	return err == nil && valid && strings.TrimSpace(message) != "" && wire.TransportOutcome == TransportOutcomeOK && wire.Endpoint == ContractEndpointAdd && wire.Method == "POST" && wire.HTTP == 200 && !wire.Truncated && wire.RequestDigest == intent.AddRequestDigest && contractSHA256Hex(wire.Raw) == wire.RawDigest && exactContractNumber(doc["Code"], 200) && doc["Data"] == nil && (exactKeys(doc, "Code", "Msg") || exactKeys(doc, "Code", "Msg", "Data"))
}

func (service *contractService) crossCheck(ctx context.Context, intent FrozenIntent, want int64) (*contractLookupProof, error) {
	customer := intent.Customer
	reject := Conflict("合同编号或客户归属无法交叉核实，请人工核对原单")
	if !service.canCrossCheck(customer) || intent.Instance != service.claimInstance() {
		return nil, reject
	}
	record, err := service.app.Catalog.Customer(ctx, customer.LocalCustomerID, true)
	if err != nil || record["name"] != customer.CustomerName || record["zhibang_customer_id"] != formatPositiveOrd(customer.TrustedRemoteCustomerID) {
		return nil, reject
	}
	var verified *contractLookupProof
	for round := 0; round < 2; round++ {
		global, _, problem := service.lookupContractPages(ctx, "", intent.OrderID, intent.OrderNumber, customer.CustomerName, -1)
		if problem != nil {
			return nil, problem
		}
		scoped, _, problem := service.lookupContractPages(ctx, "", intent.OrderID, intent.OrderNumber, customer.CustomerName, customer.TrustedRemoteCustomerID)
		if problem != nil {
			return nil, problem
		}
		if want == 0 {
			if global.Status != LookupNotFound || scoped.Status != LookupNotFound {
				return nil, reject
			}
		} else if global.Status != LookupUniqueMatch || scoped.Status != LookupUniqueMatch || global.RemoteOrd != scoped.RemoteOrd || want > 0 && global.RemoteOrd != want {
			return nil, reject
		}
		proof := contractLookupProof{Ord: global.RemoteOrd, Customer: customer.TrustedRemoteCustomerID, Number: intent.OrderNumber, Request: intent.AddRequestDigest, Global: global.RawDigest, Scoped: scoped.RawDigest}
		if verified != nil && *verified != proof {
			return nil, reject
		}
		verified = &proof
	}
	return verified, nil
}
