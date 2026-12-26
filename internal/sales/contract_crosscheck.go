package sales

import (
	"context"
	"strings"
)

// crossCheckCache is scoped to one submit request. The contract list proof is
// bound to the source, frozen customer, request digest and remote order.
// Detail reads still run at every observation stage. The final stage bypasses
// this cache and refreshes customer and contract-list evidence.
type crossCheckCache struct {
	proofs map[crossCheckProofKey]*contractLookupProof
}

type crossCheckCacheKey struct{}
type bypassCrossCheckCacheKey struct{}

func withCrossCheckCache(ctx context.Context) context.Context {
	return context.WithValue(ctx, crossCheckCacheKey{}, &crossCheckCache{proofs: make(map[crossCheckProofKey]*contractLookupProof)})
}

func crossCheckCacheFor(ctx context.Context) *crossCheckCache {
	if bypass, _ := ctx.Value(bypassCrossCheckCacheKey{}).(bool); bypass {
		return nil
	}
	cache, _ := ctx.Value(crossCheckCacheKey{}).(*crossCheckCache)
	return cache
}

type crossCheckProofKey struct {
	instance, orderID, number, request string
	customer                           FrozenCustomerIdentity
	want                               int64
}

func crossCheckCacheKeyFor(intent FrozenIntent, want int64) crossCheckProofKey {
	return crossCheckProofKey{instance: intent.Instance, orderID: intent.OrderID, number: intent.OrderNumber, request: intent.AddRequestDigest, customer: intent.Customer, want: want}
}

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
	if cache := crossCheckCacheFor(ctx); cache != nil {
		if proof, ok := cache.proofs[crossCheckCacheKeyFor(intent, want)]; ok {
			copy := *proof
			return &copy, nil
		}
	}
	catalog := service.app.Catalog.(*catalogService)
	source := catalog.current.Load()
	// Attribution needs identity only. Full Customer also downloads address and
	// code fields from the customer edit page.
	records, err := source.customerList(ctx, formatPositiveOrd(customer.LocalCustomerID), "", true)
	if err != nil || catalog.current.Load() != source || len(records) != 1 || records[0]["name"] != customer.CustomerName || records[0]["zhibang_customer_id"] != formatPositiveOrd(customer.TrustedRemoteCustomerID) {
		return nil, reject
	}
	var verified *contractLookupProof
	for round := 0; round < 2; round++ {
		// Both scopes query the same frozen number independently. Wait for both
		// before starting the next round so the second pair still detects drift.
		type lookupResult struct {
			lookup ContractLookupResult
			err    error
		}
		globalResult := make(chan lookupResult, 1)
		go func() {
			lookup, _, err := service.lookupContractPages(ctx, "", intent.OrderID, intent.OrderNumber, customer.CustomerName, -1)
			globalResult <- lookupResult{lookup: lookup, err: err}
		}()
		scoped, _, scopedErr := service.lookupContractPages(ctx, "", intent.OrderID, intent.OrderNumber, customer.CustomerName, customer.TrustedRemoteCustomerID)
		result := <-globalResult
		if result.err != nil {
			return nil, result.err
		}
		if scopedErr != nil {
			return nil, scopedErr
		}
		global := result.lookup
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
	if cache := crossCheckCacheFor(ctx); cache != nil && verified != nil {
		copy := *verified
		cache.proofs[crossCheckCacheKeyFor(intent, want)] = &copy
		// The create receipt lookup resolves an initially unknown Ord. Reuse
		// that proof in the following detail observations for the resolved Ord.
		if want == -1 && copy.valid(intent) {
			cache.proofs[crossCheckCacheKeyFor(intent, copy.Ord)] = &copy
		}
	}
	return verified, nil
}
