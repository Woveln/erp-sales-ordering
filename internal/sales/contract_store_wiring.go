package sales

import (
	"context"
	"encoding/base64"
	"net/http"
	"strings"
)

func validBillDigest(value string) bool {
	if len(value) != 49 || !strings.HasPrefix(value, "bill1_") {
		return false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(value[6:])
	return err == nil && len(raw) == 32 && base64.RawURLEncoding.EncodeToString(raw) == value[6:]
}

func atomicShipping(intent FrozenIntent) bool {
	return intent.Shipping.Selected && intent.Creation != nil && intent.Creation.ShippingGuard == "loopback/shipping/atomic/v1"
}

func (service *contractService) checkShippingVersion(ctx context.Context, intent FrozenIntent, proof *shippingReadProof) error {
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	claim, err := readContractClaimTx(ctx, tx, intent.OrderID)
	if err != nil || claim == nil {
		return storeInvalid()
	}
	journal, err := replayStore(ctx, tx, claim)
	if err != nil {
		return err
	}
	if journal.latest().Identity.Approval == nil {
		return storeInvalid()
	}
	if err = tx.Rollback(); err != nil {
		return err
	}
	return service.compareShippingObservation(ctx, intent, journal, proof)
}

func (service *contractService) compareShippingObservation(ctx context.Context, intent FrozenIntent, journal *storeJournal, proof *shippingReadProof) error {
	if journal.latest().Identity.Approval == nil {
		return storeInvalid()
	}
	version := journal.latest().Identity.Approval.ContractVersion
	baseline := journal.Baseline
	if result := journal.completionResult(); result != nil {
		version, baseline = result.ContractVersion, journal.CompletionBaseline
	}
	params := Object{"expected_number": intent.OrderNumber}
	if result, found := journal.Results[WriteKindShippingPut]; found {
		if result.State != "returned" || result.HTTPStatus != 200 || result.TransportOutcome != TransportOutcomeOK {
			return storeInvalid()
		}
		version = result.ContractVersion
		if journal.Baseline == "" {
			return storeInvalid()
		}
	}
	if baseline != "" {
		params["expected_non_address_digest"] = baseline
		params["expected_contract_version"] = version
	}
	if strings.TrimSpace(version) == "" || version != proof.ContractVersion {
		return storeInvalid()
	}
	wire, err := service.ReadShippingEnvelope(ctx, ContractEndpoint{Kind: ContractEndpointShippingRead, Method: http.MethodPost, Path: "/v1/contracts/" + formatPositiveOrd(proof.ContractOrd) + "/shipping-observation", OrderID: intent.OrderID}, ContractEnvelopeRequest{Body: params})
	doc := wire.Parsed
	if err != nil || wire.HTTP != 200 || wire.TransportOutcome != TransportOutcomeOK || len(wire.Raw) == 0 || contractSHA256Hex(wire.Raw) != wire.RawDigest || !observationMatches(doc, proof) || doc["ok"] != true || doc["contract_version"] != version || doc["number"] != intent.OrderNumber || !exactContractNumber(doc["reported_ord"], proof.ContractOrd) || !exactContractNumber(doc["reported_customer_id"], intent.Customer.TrustedRemoteCustomerID) {
		return storeInvalid()
	}
	observedBaseline, _ := doc["non_address_digest"].(string)
	match, present := doc["non_address_matches"]
	if !validBillDigest(observedBaseline) || !present || baseline == "" && match != nil || baseline != "" && (observedBaseline != baseline || match != true) {
		return storeInvalid()
	}
	proof.Baseline = observedBaseline
	proof.MatchEvidence = "v1:null"
	if baseline != "" {
		proof.MatchEvidence = "v1:true"
	}
	proof.ObservationDigest = wire.RawDigest
	proof.ObservationBinding = observationBinding(proof)
	return nil
}

func verifyStoreTransition(intent FrozenIntent, history []Observation, current *Observation) error {
	return verifyStoredObservation(intent, history, current, false)
}

func verifyLegacyAttachedTransition(intent FrozenIntent, history []Observation, current *Observation) error {
	return verifyStoredObservation(intent, history, current, true)
}

func verifyStoredObservation(intent FrozenIntent, history []Observation, current *Observation, legacyAttached bool) error {
	if current == nil || current.Digest != ComputeObservationDigest(*current) {
		return storeInvalid()
	}
	var prior *contractHistoryState
	for _, obs := range history {
		if isTransientReadOnlyObservation(obs) {
			continue
		}
		if intent.CrossCheck && len(obs.Blockers) == 0 && !obs.Identity.LookupProof.valid(intent) {
			return storeInvalid()
		}
		_, next := transitionWithFreightEvidence(intent, prior, obs, nil, legacyAttached)
		if next.Frozen {
			return storeInvalid()
		}
		prior = &next
		if obs.Stage == StageReceipt {
			intent.ExpectedRemoteOrd, intent.CandidateOrd = resolvedOrd(obs), resolvedOrd(obs)
		}
	}
	if current.Binding != nil && VerifyBinding(current.Binding, intent) != nil {
		return storeInvalid()
	}
	if intent.CrossCheck && current.TransportOutcome == TransportOutcomeOK && len(current.Blockers) == 0 && !current.Identity.LookupProof.valid(intent) {
		return storeInvalid()
	}
	if !isTransientReadOnlyObservation(*current) {
		checked, _ := transitionWithFreightEvidence(intent, prior, *current, nil, legacyAttached)
		if checked.Digest != current.Digest {
			return storeInvalid()
		}
	}
	return nil
}

func (service *contractService) closeExpiredUnsent(ctx context.Context, user Identity, claim *contractClaim) error {
	intent := FrozenIntent{Instance: claim.Instance, EntryMode: ContractEntryMode(claim.EntryMode)}
	profile := service.capabilityProfileFor(ctx, intent)
	ctx = contractSubmitContext(ctx, user, intent, profile, ContractPreflightDecision{})
	return service.CloseUnsent(ctx, LeaseBoundary{OrderID: claim.OrderID, ReturnRevision: claim.ReturnRevision})
}

func contractSubmitContext(ctx context.Context, user Identity, intent FrozenIntent, profile ContractCapabilityProfile, decision ContractPreflightDecision) context.Context {
	var verifiedMapping string
	if decision.Allowed && profile.ApprovalReadVerified && profile.Instance == intent.Instance && profile.ProtocolVersion == intent.ProtocolVersion {
		verifiedMapping = profile.ProtectedReadMapping
	}
	return withContractStoreContext(ctx, contractStoreContext{
		User: user, EntryMode: intent.EntryMode,
		Capabilities: contractStoreCapabilities{
			VerifiedReadMapping: verifiedMapping,
			AttributionProof:    string(profile.EffectiveAttributionMode()), AttributionProofRef: profile.AttributionProofRef,
			AllowDetailWrite: decision.AllowDetailWrite, DetailWriteProofRef: profile.EvidenceSource,
			AllowShippingWrite: decision.AllowShippingWrite, ShippingWriteProofRef: profile.EvidenceSource,
		},
		ValidateIntent:              ValidateFrozenIntentInvariants,
		VerifyObservationTransition: verifyStoreTransition,
		VerifyRequestDigest:         func(WriteKind, FrozenIntent, ConsumeWriteRequest) error { return storeInvalid() },
	})
}

func (service *contractService) consumePrepared(ctx context.Context, intent FrozenIntent, raw []byte, req ConsumeWriteRequest) (ConsumeWriteReceipt, error) {
	if err := service.revalidateCreation(ctx, intent); err != nil {
		return ConsumeWriteReceipt{}, err
	}
	sc, ok := contractStoreContextFrom(ctx)
	if !ok || len(raw) == 0 {
		return ConsumeWriteReceipt{}, storeInvalid()
	}
	intent.CandidateOrd, intent.ExpectedRemoteOrd = 0, 0
	if req.Kind == WriteKindDetailPost && intent.Creation != nil && (intent.Creation.DetailSubmissionSchema != "" || completionEnabled(intent)) {
		key := sc.DetailSubmission
		body, err := decodeStrictEnvelopeJSONObject(raw)
		if err != nil || key == nil || body["request_id"] != key.ID || submissionSchemaDigest(key.schema(), key.Ord, raw) != key.Digest {
			return ConsumeWriteReceipt{}, storeInvalid()
		}
	}
	sc.VerifyRequestDigest = func(kind WriteKind, frozen FrozenIntent, actual ConsumeWriteRequest) error {
		if kind != req.Kind || storeHash(intent) != storeHash(frozen) || actual.RequestDigest != contractSHA256Hex(raw) {
			return storeInvalid()
		}
		return nil
	}
	receipt, err := service.ConsumeWrite(withContractStoreContext(ctx, sc), req)
	if err != nil {
		return ConsumeWriteReceipt{}, err
	}
	if !receipt.Granted || receipt.Attempt != 1 || receipt.Kind != req.Kind {
		return ConsumeWriteReceipt{}, storeInvalid()
	}
	next, err := service.renewContractClaimV2(ctx, receipt.Boundary)
	if err != nil {
		return ConsumeWriteReceipt{}, err
	}
	receipt.Boundary = next
	return receipt, nil
}

func (service *contractService) saveWriteWire(ctx context.Context, boundary *LeaseBoundary, kind WriteKind, wire Wire) error {
	state := "returned"
	phase := string(kind)
	if kind == WriteKindAdd {
		phase = string(StageReceipt)
	}
	_, signals := extractApprovalSignals(wire, phase)
	switch {
	case kind == WriteKindShippingPut && wire.ErrCode == "readback_mismatch":
		state = "readback_mismatch"
	case kind == WriteKindShippingPut && (wire.TransportOutcome == TransportOutcomeOK || wire.HTTP == 504) && signals.veto():
		state = "uncertain"
	case wire.HTTP == http.StatusConflict:
		state = "conflict"
	case wire.ErrCode == "config_error":
		state = "config_error"
	case kind == WriteKindShippingPut && wire.HTTP == http.StatusGatewayTimeout && wire.ErrCode == "upstream_timeout":
		state, wire.TransportOutcome = "uncertain", TransportOutcomeTimeout
	case kind == WriteKindShippingPut && (wire.HTTP == 401 || wire.HTTP == 403 || wire.ErrCode == "upstream_rejected" || wire.ErrCode == "bad_request" || wire.ErrCode == "invalid"):
		state = "rejected"
	case wire.HTTP == http.StatusBadRequest || wire.HTTP == http.StatusUnprocessableEntity:
		state = "rejected"
	case wire.TransportOutcome != TransportOutcomeOK:
		state = "uncertain"
	}
	version, _ := wire.Parsed["contract_version"].(string)
	if kind != WriteKindShippingPut || state != "returned" || wire.HTTP != 200 || wire.TransportOutcome != TransportOutcomeOK || wire.Parsed["ok"] != true {
		version = ""
	}
	next, err := service.recordWriteOutcome(ctx, *boundary, kind, writeOutcomeRecord{
		ContractVersion: version,
		Signals:         signals, State: state, HTTPStatus: wire.HTTP, TransportOutcome: wire.TransportOutcome,
		RequestDigest: wire.RequestDigest, ResponseDigest: wire.RawDigest,
	})
	if err == nil {
		*boundary = next
	}
	return err
}

func (service *contractService) observeAddress(ctx context.Context, intent FrozenIntent, ord int64, purpose string, boundary *LeaseBoundary) (contractShippingRead, Wire, error) {
	ticket, err := service.BeginShippingRead(ctx, *boundary, purpose, ord)
	if err != nil {
		return contractShippingRead{}, Wire{}, err
	}
	*boundary = ticket.Boundary
	customer := formatPositiveOrd(intent.Customer.TrustedRemoteCustomerID)
	read, wire, readErr := service.readContractShippingViaEnvelope(ctx, intent.OrderID, ord, customer)
	if readErr != nil {
		read.CustomerID, _ = shippingExactUintText(wire.Parsed["customer_id"])
		read.Ord, _ = shippingExactUintText(wire.Parsed["ord"])
		if wire.TransportOutcome == TransportOutcomeOK {
			wire.TransportOutcome = TransportOutcomeInvalidJSON
		}
	}
	target := intent.Shipping
	proof := shippingReadProof{
		Phase: ticket.Purpose, ContractOrd: ticket.Ord, LocalCustomerID: intent.Customer.LocalCustomerID,
		RemoteCustomerID: read.CustomerID, NullAddress: read.Null,
		TransportOutcome: wire.TransportOutcome, HTTPStatus: wire.HTTP, ResponseDigest: wire.RawDigest,
	}
	_, proof.Signals = extractApprovalSignals(wire, purpose)
	proof.ContractVersion, _ = wire.Parsed["contract_version"].(string)
	if read.Ord != "" {
		proof.ContractOrd = parsePositiveOrd(read.Ord)
	}
	if readErr == nil && !read.Null {
		proof.AddressID, proof.AddressVersion = target.AddressID, target.AddressVersion
		binding := buildShippingVerificationBinding(intent, ord, read, wire.RawDigest)
		proof.Fields = make(map[string]shippingFieldEvidence)
		for _, field := range []ShippingFieldVerification{binding.Recipient, binding.Mobile, binding.Phone, binding.Address, binding.PostalCode} {
			proof.Fields[field.Field] = shippingFieldEvidence{State: field.State, Value: field.Observed}
		}
	}
	if atomicShipping(intent) && readErr == nil {
		if readErr = service.checkShippingVersion(ctx, intent, &proof); readErr != nil {
			proof.TransportOutcome = TransportOutcomeInvalidJSON
		}
	}
	next, err := service.CommitShippingRead(ctx, ticket, proof)
	if err != nil {
		return read, wire, err
	}
	*boundary = next
	return read, wire, readErr
}

func (service *contractService) executeShippingV2(ctx context.Context, intent FrozenIntent, ord int64, allowWrite, attempted bool, boundary *LeaseBoundary) (*ShippingVerificationBinding, error) {
	customer := formatPositiveOrd(intent.Customer.TrustedRemoteCustomerID)
	purpose := "pre_address"
	if attempted {
		caps, err := service.app.shippingClient().capabilities(ctx)
		if err != nil || !caps.ReadEnabled {
			return nil, FailCode(503, "shipping_read_unavailable", "收货地址读取能力不可用，保留待核状态")
		}
		purpose = "post_address"
	}
	read, addressWire, err := service.observeAddress(ctx, intent, ord, purpose, boundary)
	if err != nil {
		return nil, err
	}
	if read.Null && !attempted && boundary.LeaseGeneration == 1 && allowWrite && (atomicShipping(intent) || service.allowsShippingWrite()) {
		caps, capErr := service.app.shippingClient().capabilities(ctx)
		if capErr != nil || !caps.ReadEnabled || !caps.WriteEnabled {
			return nil, FailCode(503, "shipping_write_unavailable", "收货地址读写能力已停用，禁止设址和审批")
		}
		target := intent.Shipping
		body := shippingWriteBody(customer, shippingSelection{AddressID: target.AddressID, AddressVersion: target.AddressVersion})
		if atomicShipping(intent) {
			body["expected_contract_version"] = addressWire.Parsed["contract_version"]
		}
		raw, marshalErr := marshalContractRequestOnce(ContractEndpointShippingWrite, ContractEnvelopeRequest{Body: body})
		if marshalErr != nil {
			return nil, marshalErr
		}
		claim, readErr := readContractClaim(ctx, service.app.DB, intent.OrderID)
		if readErr != nil || claim == nil {
			return nil, storeInvalid()
		}
		receipt, consumeErr := service.consumePrepared(ctx, intent, raw, ConsumeWriteRequest{
			Boundary: *boundary, Kind: WriteKindShippingPut, ObservationID: claim.ObservationID, ObservationSeq: claim.LastObservationSeq,
			PlanDigest: claim.PlanDigest, PlanGeneration: claim.PlanGeneration, RequestDigest: contractSHA256Hex(raw),
			ShippingTarget: &target, RequireExclusiveOrConditional: true,
		})
		if consumeErr != nil {
			return nil, consumeErr
		}
		*boundary = receipt.Boundary
		result, wire, writeErr := service.writeContractShippingViaEnvelope(ctx, intent.OrderID, ord, raw, customer)
		if atomicShipping(intent) && wire.TransportOutcome == TransportOutcomeOK {
			version, _ := wire.Parsed["contract_version"].(string)
			if strings.TrimSpace(version) == "" || version == body["expected_contract_version"] || wire.Parsed["ok"] != true {
				wire.TransportOutcome = TransportOutcomeInvalidJSON
			}
		}
		if wire.TransportOutcome == TransportOutcomeOK && (writeErr != nil || buildShippingVerificationBinding(intent, ord, result, wire.RawDigest).HasConflict) {
			wire.TransportOutcome = TransportOutcomeInvalidJSON
		}
		recordErr := service.saveWriteWire(ctx, boundary, WriteKindShippingPut, wire)
		if recordErr != nil {
			if contractStatus(recordErr) != http.StatusConflict {
				return nil, recordErr
			}
			switch wire.HTTP {
			case 400:
				return nil, FailCode(400, "bad_request", "收货地址保存请求被拒绝，请核对客户和地址信息")
			case 422:
				return nil, FailCode(422, "invalid", "收货地址保存请求无效，请核对来源地址")
			case 401, 403:
				return nil, Fail(wire.HTTP, "智邦拒绝设址，请核对账号权限")
			}
			if wire.ErrCode == "config_error" {
				return nil, FailCode(503, "config_error", "收货地址服务配置不可用，请联系管理员核对")
			}
			return nil, recordErr
		}
		if atomicShipping(intent) && wire.HTTP == 504 {
			return nil, Conflict("设址结果未知，请人工核对原合同，禁止重发")
		}
		read, _, err = service.observeAddress(ctx, intent, ord, "post_address", boundary)
		if err != nil {
			return nil, err
		}
	}
	if read.Null {
		return nil, Conflict("合同收货地址仍为空，禁止重复设址和审批")
	}
	final, wire, err := service.observeAddress(ctx, intent, ord, "final", boundary)
	if err != nil {
		return nil, err
	}
	return buildShippingVerificationBinding(intent, ord, final, wire.RawDigest), nil
}
