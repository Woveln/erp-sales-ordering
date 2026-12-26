package sales

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func (service *contractService) approved(req *http.Request, user Identity) (Object, error) {
	if err := Permitted(user.Staff()); err != nil {
		return nil, err
	}
	order, err := ReadOrder(req.Context(), service.app.DB, req.PathValue("id"), user)
	if err != nil {
		return nil, err
	}
	if order["state"] != "approved" {
		return nil, Conflict("请先审核订单")
	}
	return order, nil
}

func (service *contractService) lookupHandler(writer http.ResponseWriter, req *http.Request, user Identity) error {
	if err := Permitted(user.Staff()); err != nil {
		return err
	}
	order, err := ReadOrder(req.Context(), service.app.DB, req.PathValue("id"), user)
	if err != nil {
		return err
	}
	if order["state"] == "pending" {
		if err = Permitted(user.Finance() || order["created_by"] == user.Username); err != nil {
			return err
		}
	} else if order["state"] != "approved" {
		return Conflict("仅待审核或已审核订单可以核对合同")
	}
	number := Str(order["number"])
	claim, _ := order["contract_claim"].(*contractClaim)
	if claim != nil && claim.ContractNumber != "" {
		number = claim.ContractNumber
	}
	if order["zhibang_number"] != nil {
		number = Str(order["zhibang_number"])
	}
	lookup, _, err := service.LookupContractEnvelope(req.Context(), user.Token, Str(order["id"]), number, Str(Obj(order["snapshot"])["zhibang_name"]))
	if err != nil {
		return err
	}
	out := Object{
		"transport_outcome": string(lookup.TransportOutcome),
		"raw_digest":        lookup.RawDigest,
		"read_only":         true,
		"ownership":         "unconfirmed",
	}
	if claim != nil {
		out["claim_updated_at"] = claim.UpdatedAt
		out["reason"] = claim.ConflictReason
	}
	switch lookup.Status {
	case LookupUniqueMatch:
		out["status"] = "found"
		out["number"] = lookup.ContractNumber
		out["id"] = strconv.FormatInt(lookup.RemoteOrd, 10)
		if Str(order["zhibang_id"]) == out["id"] && Str(order["zhibang_number"]) == lookup.ContractNumber {
			out["ownership"] = "linked"
		} else if claim != nil && claim.ProtocolVersion == claimProtocolV2 && claim.AddEvidence == addEvidenceAcknowledged && claim.ConfirmedOrd == out["id"] {
			service.inspectBoundContract(req.Context(), user, order, claim, lookup.RemoteOrd, out)
		} else if user.Finance() && claim != nil && claim.ConflictReason == "unbound_receipt" && claim.ContractNumber == number && claim.ReturnRevision == Int(order["return_revision"]) && claim.CustomerID == Int(order["customer_id"]) && claim.SnapshotDigest == contractSnapshotDigest(Obj(order["snapshot"])) {
			out["requested_ord"] = out["id"]
			remote := parsePositiveOrd(Str(Obj(order["snapshot"])["zhibang_customer_id"]))
			if remote > 0 {
				scoped, _, scopeErr := service.lookupContractPages(req.Context(), "", Str(order["id"]), number, lookup.ObservedCustomer, remote)
				if scopeErr == nil {
					out["customer_filter_digest"] = scoped.RawDigest
					out["customer_filter_status"] = string(scoped.Status)
					out["customer_filter_same_candidate"] = scoped.Status == LookupUniqueMatch && scoped.RemoteOrd == lookup.RemoteOrd
				}
			}
			wire, problem := service.ReadContractDetailEnvelope(req.Context(), user.Token, Str(order["id"]), lookup.RemoteOrd)
			if problem == nil && wire.HTTP == 200 && wire.TransportOutcome == TransportOutcomeOK && !wire.Truncated && len(wire.Raw) > 0 && contractSHA256Hex(wire.Raw) == wire.RawDigest {
				root, decodeErr := decodeStrictEnvelopeJSONObject(wire.Raw)
				if decodeErr == nil && exactContractNumber(root["Code"], 200) {
					showCandidateIdentity(out, Obj(root["Data"]), number, lookup.RemoteOrd)
				}
			}
		}
	case LookupNotFound:
		out["status"] = "not_found"
	case LookupAmbiguous:
		out["status"] = "ambiguous"
	case LookupCustomerMismatch:
		out["status"] = "customer_mismatch"
	case LookupIncompletePagination:
		out["status"] = "incomplete"
	default:
		out["status"] = string(lookup.Status)
		if lookup.Detail != "" {
			out["detail"] = lookup.Detail
		}
	}
	out["last_checked"] = time.Now().UTC().Format(time.RFC3339Nano)
	return JSON(writer, 200, out)
}

func showCandidateIdentity(out, data Object, number string, requested int64) {
	if data["Htid"] != number {
		return
	}
	reported := protocolInteger(data["ord"])
	if reported == 0 {
		return
	}
	out["reported_ord"] = formatPositiveOrd(reported)
	if customer := protocolInteger(data["CompanyId"]); reported == requested && customer > 0 {
		out["reported_customer_id"] = formatPositiveOrd(customer)
	}
}

func (service *contractService) inspectBoundContract(ctx context.Context, user Identity, order Object, claim *contractClaim, ord int64, out Object) {
	if claim.ContractNumber != Str(order["number"]) || claim.ReturnRevision != Int(order["return_revision"]) || claim.SnapshotDigest != contractSnapshotDigest(Obj(order["snapshot"])) || claim.CustomerID != Int(order["customer_id"]) {
		return
	}
	ctx = withContractStoreContext(ctx, contractStoreContext{User: user, EntryMode: ContractEntryMode(claim.EntryMode), VerifyObservationTransition: verifyStoreTransition})
	tx, err := service.app.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return
	}
	journal, err := replayStoreChain(ctx, tx, claim, false)
	if closeErr := tx.Rollback(); err != nil || closeErr != nil {
		return
	}
	intent := journal.Intent
	if intent.Creation == nil || len(journal.Chain) == 0 || journal.Chain[0].Stage != StageReceipt || journal.Chain[0].Identity.RemoteOrd != ord || journal.Chain[0].Identity.CreationBinding != creationBinding(intent, journal.Chain[0]) {
		return
	}
	if service.revalidateCreation(ctx, intent) != nil {
		out["reason"] = "source_unconfirmed"
		return
	}
	wire, err := service.ReadContractDetailEnvelope(ctx, user.Token, intent.OrderID, ord)
	if err != nil || wire.TransportOutcome != TransportOutcomeOK {
		out["reason"] = "detail_unavailable"
		return
	}
	root, signals := extractApprovalSignals(wire, string(StageFinal))
	data := Obj(root["Data"])
	if !exactContractNumber(root["Code"], 200) || !exactContractNumber(data["ord"], ord) || !exactContractNumber(data["CompanyId"], intent.Customer.TrustedRemoteCustomerID) || data["Htid"] != intent.OrderNumber || !creationAliases(data, intent, ord) || !creationAliases(root, intent, ord) {
		out["reason"] = "contract_identity_mismatch"
		return
	}
	out["ownership"] = "receipt_bound"
	service.inspectSubmission(ctx, journal, ord, out)
	out["approval"] = "unconfirmed"
	if signals.Verdict == "pending" {
		out["approval"] = "pending"
	} else if !signals.veto() && data["SpStatus"] == "无需审批" && data["CurSp"] == "" {
		out["approval"] = "not_required"
	}
	if !atomicShipping(intent) {
		return
	}
	out["shipping"] = "unconfirmed"
	read, address, err := service.readContractShippingViaEnvelope(ctx, intent.OrderID, ord, formatPositiveOrd(intent.Customer.TrustedRemoteCustomerID))
	version, _ := data["contract_version"].(string)
	if err != nil || strings.TrimSpace(version) == "" || address.Parsed["contract_version"] != version {
		return
	}
	if buildShippingVerificationBinding(intent, ord, read, address.RawDigest).HasConflict {
		out["shipping"] = "readback_mismatch"
		return
	}
	out["shipping"] = "address_matches_only"
	result := journal.Results[WriteKindShippingPut]
	if result.State != "returned" || result.ContractVersion != version || !journal.validAtomicOutcome(WriteKindShippingPut, &result) || !validBillDigest(journal.Baseline) {
		return
	}
	proof := shippingReadProof{ContractOrd: ord, ContractVersion: version, Fields: map[string]shippingFieldEvidence{}}
	for key, value := range Obj(address.Parsed["shipping_address"]) {
		proof.Fields[key] = shippingFieldEvidence{Value: Str(value)}
	}
	if service.compareShippingObservation(ctx, intent, journal, &proof) == nil && proof.Baseline == journal.Baseline {
		out["shipping"] = "baseline_matches"
	}
}

func (service *contractService) storedPayload(ctx context.Context, order Object) (Object, bool, error) {
	var stored sql.NullString
	err := service.app.DB.QueryRowContext(ctx, "SELECT submitted_payload FROM contract_exports WHERE order_id=?", order["id"]).Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, false, err
	}
	if stored.Valid {
		var payload Object
		if Decode([]byte(stored.String), &payload) != nil || payload == nil {
			return nil, true, Fail(500, "订单数据无法读取")
		}
		return payload, true, nil
	}
	payload, err := service.payload(ctx, order)
	return payload, false, err
}

func (service *contractService) preview(writer http.ResponseWriter, req *http.Request, user Identity) error {
	order, err := service.approved(req, user)
	if err != nil {
		return err
	}
	if err := Permitted(service.app.canReadContractNotes(order, user)); err != nil {
		return err
	}
	snapshot := Obj(order["snapshot"])
	payload, _, err := service.storedPayload(req.Context(), order)
	if err != nil {
		return err
	}
	notes, err := service.app.contractNotes(req.Context(), req.PathValue("id"), false)
	if err != nil {
		return err
	}
	if service.Enabled() && service.warning != "" && !slices.Contains(notes, service.warning) {
		notes = append(notes, service.warning)
	}
	return JSON(writer, 200, Object{
		"contract":             payload,
		"local_policy_summary": contractSummary(snapshot),
		"detail_status":        service.detailStatus(snapshot, payload),
		"contract_write_notes": notes,
		"pending_verification": []string{"合同分类、状态、日期、收款与开票计划参数", "票据类型及 Discount 的值域", "零价搭赠对打印、发货与开票的影响"},
	})
}

func (service *contractService) link(writer http.ResponseWriter, req *http.Request, user Identity) error {
	var input struct {
		Number string `json:"number"`
	}
	if err := Body(req, &input); err != nil {
		return err
	}
	if err := Permitted(user.Staff()); err != nil {
		return err
	}
	number := strings.TrimSpace(input.Number)
	if number == "" || utf8.RuneCountInString(number) > 50 {
		return Bad("请输入 50 字以内的智邦合同编号")
	}
	ctx, id := req.Context(), req.PathValue("id")
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	order, err := ReadOrder(ctx, tx, id, user)
	if err != nil {
		return err
	}
	if order["state"] != "approved" {
		return Conflict("只有已审核订单可关联合同")
	}
	if claim, claimErr := readContractClaimTx(ctx, tx, id); claimErr != nil {
		return claimErr
	} else if claim != nil {
		if claim.Stage == "conflict" || claim.Sticky {
			return claimConflictError(claim)
		}
		if claim.SendAttempt > 0 || claim.LastObservationSeq > 0 {
			return Conflict("该订单已进入合同观察或写入流程，请通过只读核对完成关联，禁止手工覆盖")
		}
	}
	if current := order["zhibang_number"]; current != nil {
		if current != number {
			return Conflict("订单已关联其他合同")
		}
	} else {
		if order["contract_submitted"] == true {
			return Conflict("该订单已发起合同写入，请通过回查核对结果")
		}
		var duplicate bool
		if err = tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM contract_exports WHERE zhibang_number=?)", number).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return Conflict("该智邦合同已关联其他订单")
		}
		if occupied, occErr := contractNumberOccupiedTx(ctx, tx, id, service.claimInstance(), number); occErr != nil {
			return occErr
		} else if occupied {
			return Conflict("该智邦合同编号已被其他订单占用")
		}
		if _, err = tx.ExecContext(ctx, "INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)", id, order["number"]); err != nil {
			return err
		}
		if _, err = tx.ExecContext(ctx, "UPDATE contract_exports SET zhibang_number=?,linked_at=? WHERE order_id=?", number, Timestamp(), id); err != nil {
			return err
		}
	}
	current, err := ReadOrder(ctx, tx, id, user)
	if err != nil {
		return err
	}
	view, err := service.app.visibleOrder(current, user)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	return JSON(writer, 200, view)
}

func (service *contractService) submitHandler(writer http.ResponseWriter, req *http.Request, user Identity) error {
	id := req.PathValue("id")
	started := time.Now()
	data := Object{"operation": "contract_submit", "order_id": id}
	Audit("order.start", data)
	order, err := service.submitWithEntry(context.WithValue(req.Context(), auditOrderKey{}, id), user, id, nil, ContractEntryApprovedSubmit)
	data["elapsed_ms"] = time.Since(started).Milliseconds()
	if err != nil {
		data["status"] = contractStatus(err)
		Audit("order.result", data)
		return err
	}
	result := Obj(order["order"])
	data["status"], data["order_number"], data["state"], data["contract_number"] = 200, result["number"], result["state"], result["zhibang_number"]
	Audit("order.result", data)
	return JSON(writer, 200, order)
}

func (service *contractService) Submit(ctx context.Context, user Identity, id string, revision *int64) (Object, error) {
	entryMode := ContractEntryApprovedSubmit
	if revision != nil {
		entryMode = ContractEntryFinanceApprove
	}
	return service.submitWithEntry(ctx, user, id, revision, entryMode)
}

func contractRevision(order Object, revision *int64) error {
	if order["state"] == "approved" && (revision == nil || order["zhibang_id"] != nil) {
		return nil
	}
	if order["state"] == "pending" && revision != nil && *revision == Int(order["return_revision"]) {
		return nil
	}
	return Conflict("订单状态已变化，请刷新后重新操作")
}

func preflightErrorCode(decision ContractPreflightDecision) string {
	if len(decision.BlockerCodes) > 0 && decision.BlockerCodes[0] != "" {
		return decision.BlockerCodes[0]
	}
	return "contract_preflight_blocked"
}

func (service *contractService) splitMappingsReady() bool {
	return service != nil && service.fields != nil &&
		service.fields["business_type"] == contractBusiness &&
		service.fields["discount_policy"] == contractDiscount
}

func (service *contractService) capabilityProfileFor(ctx context.Context, intent FrozenIntent) ContractCapabilityProfile {
	profile, _ := service.capabilityProfileAndShippingCapabilities(ctx, intent)
	return profile
}

func (service *contractService) capabilityProfileAndShippingCapabilities(ctx context.Context, intent FrozenIntent) (ContractCapabilityProfile, *shippingCapabilities) {
	profile := DefaultContractCapabilityProfile(intent.Instance)
	profile.Legacy4637Present = service.legacy4637Ignored
	profile.RequiredSplitMappingsReady = service.splitMappingsReady()
	if service.negotiate != nil && intent.Creation != nil {
		profile.AttributionMode = AttributionReceiptOrd
		profile.AttributionProofRef = intent.Creation.Reference
		profile.ApprovalReadVerified = true
		profile.AddCompanyIDSupported = true
		if atomicShipping(intent) {
			profile.ExclusiveShippingWriteProof = true
			profile.EvidenceSource = intent.Creation.ShippingGuard
		}
		profile.ProtectedReadMapping = intent.MappingVersion
		profile.ShippingProtocolAvailable = true
		return profile, nil
	}
	if service.simulatedCapabilities != nil {
		sim := *service.simulatedCapabilities
		sim.Instance = intent.Instance
		sim.ProtocolVersion = 2
		sim.Legacy4637Present = service.legacy4637Ignored
		sim.RequiredSplitMappingsReady = sim.RequiredSplitMappingsReady && service.splitMappingsReady()
		return sim, nil
	}
	profile.AttributionMode = AttributionNone
	if intent.CrossCheck {
		profile.AttributionMode = "success_cross_check"
		profile.EvidenceSource = "fresh-contract-double-read/v1"
		profile.AttributionProofRef = "mobile/tel/v1"
		profile.ApprovalReadVerified = true
		profile.ProtectedReadMapping = intent.MappingVersion
	}
	profile.UpstreamUniqueHTIDProof = service.allowsUpstreamUniqueHTID()
	profile.ExclusiveDetailWriteProof = service.allowsDetailWrite()
	profile.ExclusiveShippingWriteProof = service.allowsShippingWrite()
	var shippingCaps *shippingCapabilities
	if intent.Shipping.Selected && service.app != nil {
		if caps, err := service.app.shippingClient().capabilities(ctx); err == nil {
			shippingCaps = &caps
		}
		if shippingCaps != nil && shippingCaps.ReadEnabled && shippingCaps.WriteEnabled {
			profile.ShippingProtocolAvailable = true
		}
	}
	return profile, shippingCaps
}

func freightTarget(line Object) bool {
	return Int(line["freight_cents"]) != 0 || line["freight_source"] == "manual" || line["freight_source"] == "rule" || line["freight_source"] == "inherited" || line["freight_unit_cents"] != nil
}

const freightUnitKey = "sysIcusIInheritIdIidI4090"
const freightTotalKey = "sysIcusIInheritIdIidI4091"

func (service *contractService) buildFrozenIntent(ctx context.Context, order, payload Object, entryMode ContractEntryMode, attempt, candidateOrd int64) (FrozenIntent, ContractEnvelopeRequest, error) {
	snapshot := Obj(order["snapshot"])
	if snapshot == nil {
		return FrozenIntent{}, ContractEnvelopeRequest{}, Fail(500, "订单冻结快照缺失")
	}
	if order["total_cents"] != nil && Int(order["total_cents"]) != Int(snapshot["total_cents"]) {
		return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict(fmt.Sprintf("订单应收总额（%d 分）与冻结快照商品合计（%d 分）不一致，已阻止提交", Int(order["total_cents"]), Int(snapshot["total_cents"])))
	}
	table := BuildEndpointFieldTable(service.write, service.headers, service.fields, service.policy)
	table.MappingVersion = table.MappingVersion + ":" + service.mappingVersion()

	contractListJSONText := service.write["contract_list_json_text"] == true
	htid := strings.TrimSpace(Str(payload["HTId"]))
	if htid == "" {
		htid = strings.TrimSpace(Str(order["number"]))
	}
	companyName := strings.TrimSpace(Str(payload["CompanyName"]))
	if companyName == "" {
		companyName = strings.TrimSpace(Str(snapshot["zhibang_name"]))
	}

	header := FrozenHeaderIntent{
		HTId:            htid,
		Title:           strings.TrimSpace(Str(payload["Title"])),
		CompanyName:     companyName,
		TotalCents:      Int(snapshot["total_cents"]),
		DiscountCents:   Int(snapshot["discount_cents"]),
		FreightCents:    Int(snapshot["freight_cents"]),
		DeliveryAddress: strings.TrimSpace(Str(payload["DeliveryAddress"])),
		DeliveryWay:     strings.TrimSpace(Str(payload["DeliveryWay"])),
		Remark:          strings.TrimSpace(Str(payload["Remark"])),
		HeaderFields:    map[string]string{},
		PolicyFields:    map[string]string{},
	}
	if rawExtras, ok := payload["Extras"]; ok && rawExtras != nil {
		if ex, st := parseExactFixed(rawExtras, 2); st == FieldStateValid || st == FieldStateZero {
			header.ExtrasCents = ex
		}
	}
	if rawMode, ok := payload["InvoiceMode"]; ok && rawMode != nil {
		header.InvoiceMode = strings.TrimSpace(contractText(rawMode))
	}
	for _, desc := range table.HeaderFields {
		if val, ok := payload[desc.SendKey]; ok && val != nil {
			if text := strings.TrimSpace(Str(val)); text != "" {
				header.HeaderFields[desc.LogicalKey] = text
			}
		}
	}
	for _, desc := range table.PolicyFields {
		if val, ok := payload[desc.SendKey]; ok && val != nil {
			if desc.LogicalKey == "freight_amount" && header.FreightCents == 0 {
				return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("零运费订单禁止覆盖合同运费参考值")
			}
			header.PolicyFields[desc.LogicalKey] = strings.TrimSpace(contractText(val))
		}
	}

	sentItems := extractSentContractItems(payload)
	snapLines := Objects(snapshot["lines"])
	if len(sentItems) == 0 || len(sentItems) != len(snapLines) {
		return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict(fmt.Sprintf("合同报文行数（%d）与订单冻结快照行数（%d）不一致", len(sentItems), len(snapLines)))
	}

	lines := make([]FrozenLineIntent, 0, len(sentItems))
	hasSplit := false
	for idx, item := range sentItems {
		qty, qtySt := parseExactFixed(item["Num"], 2)
		if qtySt != FieldStateValid && qtySt != FieldStateZero {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict(fmt.Sprintf("提交报文第 %d 行数量格式无效", idx+1))
		}
		price, priceSt := parseExactFixed(item["Price"], 2)
		if priceSt != FieldStateValid && priceSt != FieldStateZero {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict(fmt.Sprintf("提交报文第 %d 行单价格式无效", idx+1))
		}
		gross, ok := computeLineGrossCents(qty, price)
		if !ok {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict(fmt.Sprintf("提交报文第 %d 行金额溢出", idx+1))
		}
		var disc int64
		if rawDisc, exists := item["Concessions"]; exists && rawDisc != nil {
			parsedDisc, discSt := parseExactFixed(rawDisc, 2)
			if discSt != FieldStateValid && discSt != FieldStateZero {
				return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict(fmt.Sprintf("提交报文第 %d 行优惠金额格式无效", idx+1))
			}
			disc = parsedDisc
		}
		snapLine := snapLines[idx]
		lineIntent := FrozenLineIntent{
			SnapshotIndex:      idx,
			ProductID:          Int(snapLine["product_id"]),
			Code:               strings.TrimSpace(Str(item["ProductCode"])),
			Name:               strings.TrimSpace(Str(item["ProductName"])),
			Model:              strings.TrimSpace(Str(item["ProductType"])),
			UnitName:           strings.TrimSpace(Str(item["productUnitName"])),
			QuantityHundredths: qty,
			PriceCents:         price,
			GrossCents:         gross,
			DiscountCents:      disc,
			NetCents:           gross - disc,
			InvoiceType:        strings.TrimSpace(Str(item["InvoiceTypeName"])),
			Intro:              strings.TrimSpace(Str(item["Intro"])),
			LocalIsGift:        snapLine["gift"] == true,
			RuleSource:         strings.TrimSpace(Str(snapLine["rule_source"])),
			LineOrigin:         strings.TrimSpace(Str(snapLine["line_origin"])),
			IsSplit:            contractSplit(snapLine),
			TargetFields:       map[string]string{},
		}
		if lineIntent.IsSplit {
			hasSplit = true
		}
		if rawRate, exists := item["TaxRate"]; exists && rawRate != nil {
			if tr, st := parseExactFixed(rawRate, 0); st == FieldStateValid || st == FieldStateZero {
				lineIntent.HasTaxRate = true
				lineIntent.TaxRate = tr
			}
		}
		if rawIsTax, exists := item["IsTax"]; exists && rawIsTax != nil {
			if it, st := parseContractIsTax(rawIsTax); st == FieldStateValid {
				lineIntent.HasIsTax = true
				lineIntent.IsTax = it
			}
		}
		for _, desc := range table.RowNativeFields {
			raw, exists := item[desc.SendKey]
			if !exists || raw == nil {
				continue
			}
			switch desc.LogicalKey {
			case "warehouse":
				lineIntent.Warehouse = strings.TrimSpace(Str(raw))
			case "storage_location":
				lineIntent.StorageLocation = strings.TrimSpace(Str(raw))
			case "outbound_method":
				lineIntent.OutboundMethod = strings.TrimSpace(Str(raw))
			case "auxiliary_unit":
				if unitID, state := parseExactFixed(raw, 0); state == FieldStateValid {
					lineIntent.AuxiliaryUnit = strconv.FormatInt(unitID, 10)
				}
			case "auxiliary_quantity":
				lineIntent.AuxiliaryQuantity = strings.TrimSpace(contractText(raw))
			case "points":
				if pts, st := parseExactFixed(raw, 0); st == FieldStateValid || st == FieldStateZero {
					lineIntent.HasPoints = true
					lineIntent.Points = pts
				}
			}
		}
		if table.BusinessTypeKey != "" {
			lineIntent.NormalBusinessType, _ = service.BusinessTypes()
			lineIntent.TargetBusinessType = service.business(snapLine)
			lineIntent.TargetFields[table.BusinessTypeKey] = lineIntent.TargetBusinessType
		}
		if _, mapped := tableStrictDescriptor(table, "auxiliary_unit"); mapped {
			lineIntent.AuxiliaryUnitName = strings.TrimSpace(Str(snapLine["contract_auxiliary_unit"]))
		}
		for k, v := range service.bridgeValues(snapshot, snapLine, qty) {
			if k != "" && k != contractBase && v != "" {
				lineIntent.TargetFields[k] = v
			}
		}
		lines = append(lines, lineIntent)
	}

	// Strictly freeze server-side customer identity without guessing local customer_id.
	localCustID := Int(order["customer_id"])
	customer := FrozenCustomerIdentity{
		LocalCustomerID: localCustID,
		CustomerName:    companyName,
	}
	if rawRemoteCust := strings.TrimSpace(Str(snapshot["zhibang_customer_id"])); rawRemoteCust != "" {
		if parsedID, st := parseExactPositiveID(rawRemoteCust); st == FieldStateValid && parsedID > 0 {
			customer.TrustedRemoteCustomerID = parsedID
			customer.RemoteCustomerIDVerified = true
		}
	}

	if _, exists := payload["CompanyId"]; exists {
		return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("合同新增报文包含未经核实的客户编号")
	}
	creation, err := service.creationProof(ctx, order, customer)
	if err != nil {
		return FrozenIntent{}, ContractEnvelopeRequest{}, err
	}
	if creation != nil || service.simulatedCapabilities != nil && service.simulatedCapabilities.AddCompanyIDSupported {
		if !customer.RemoteCustomerIDVerified {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("缺少可信远端客户 ID 证明，已阻止新增")
		}
		payload = maps.Clone(payload)
		payload["CompanyId"] = customer.TrustedRemoteCustomerID
	}
	if creation != nil && creation.CompletionSchema == completionSubmissionSchema {
		for index, line := range lines {
			for key, value := range line.TargetFields {
				if strings.HasPrefix(key, "sysIcusIInheritIdIidI") && key != contractBase {
					sentItems[index][key] = value
				}
			}
		}
		payload["contractList"] = sentItems
	}
	var freightSum int64
	for index, line := range snapLines {
		if !freightTarget(line) {
			continue
		}
		total := Int(line["freight_cents"])
		price, valid := exactUnitPrice(total, lines[index].QuantityHundredths)
		if !valid || total > header.FreightCents-freightSum {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("采购主单位运费单价无法还原行运费或订单总运费")
		}
		freightSum += total
		if total != 0 && service.policy["freight_amount"] == nil {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("智邦合同尚未映射运费自定义字段")
		}
		targets := map[string]string{}
		if service.fields["freight_unit"] == freightUnitKey {
			targets[freightUnitKey] = contractCents(price)
		}
		if service.fields["freight_total"] == freightTotalKey {
			targets[freightTotalKey] = contractCents(total)
		}
		if len(targets) > 0 && !service.canCrossCheck(customer) && (creation == nil || creation.Tenant != "loopback") && (service.simulatedCapabilities == nil || !service.simulatedCapabilities.FreightAddVerified) {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("当前实例未验证新增合同行运费写入能力，已暂停新增")
		}
		for key, value := range targets {
			if !service.canCrossCheck(customer) {
				sentItems[index][key] = value
			}
			lines[index].TargetFields[key] = value
		}
		payload["contractList"] = sentItems
		if header.FreightCents == 0 && service.policy["freight_amount"] != nil {
			payload[Str(service.policy["freight_amount"])] = contractYuan(0)
			header.PolicyFields["freight_amount"] = "0.00"
		}
	}
	if freightSum != header.FreightCents {
		return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("运费明细与订单总运费不一致")
	}
	if creation != nil && creation.ShippingGuard != "" && snapshotHasShipping(snapshot) && Str(snapshot["delivery_method"]) != "pickup" {
		company := contractTrim(snapshot["logistics_company"])
		if company == "" || service.fields["logistics_company"] != "sysIcusIInheritIdIidI4023" {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("请核对物流公司映射")
		}
		for _, item := range sentItems {
			item["sysIcusIInheritIdIidI4023"] = company
		}
		payload["contractList"] = sentItems
	}
	addReq, addReqDigest, err := service.PrepareContractAddRequest(payload, contractListJSONText)
	if err != nil {
		return FrozenIntent{}, ContractEnvelopeRequest{}, err
	}
	shippingIntent := ShippingTargetIntent{}
	if snapshotHasShipping(snapshot) && Str(snapshot["delivery_method"]) != "pickup" {
		sel, frozenShip, _, present, shipErr := decodeFrozenShipping(snapshot)
		if shipErr != nil {
			return FrozenIntent{}, ContractEnvelopeRequest{}, shipErr
		}
		if present {
			shippingIntent = ShippingTargetIntent{
				Selected:       true,
				AddressID:      sel.AddressID,
				AddressVersion: sel.AddressVersion,
				Recipient:      frozenShip.Recipient,
				Mobile:         frozenShip.Mobile,
				Phone:          frozenShip.Phone,
				Address:        frozenShip.Address,
				PostalCode:     frozenShip.PostalCode,
			}
		}
	}

	if shippingIntent.Selected {
		company := contractTrim(snapshot["logistics_company"])
		key := Str(service.fields["logistics_company"])
		if company == "" || company == "0" {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Bad("选择收货地址后，请先选择物流公司")
		}
		if (key != "!B__SysCusmf_4023" && key != "sysIcusIInheritIdIidI4023") || table.BusinessTypeKey != contractBusiness {
			return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("请核对智邦物流公司（4023）和业务类型明细映射")
		}
		for _, line := range lines {
			if line.TargetFields[key] != company {
				return FrozenIntent{}, ContractEnvelopeRequest{}, Conflict("合同明细缺少所选物流公司")
			}
		}
	}
	if attempt <= 0 {
		attempt = 1
	}
	crossCheck := service.canCrossCheck(customer) && !shippingIntent.Selected
	intent := FrozenIntent{
		CrossCheck:            crossCheck,
		DetailProductOrd:      crossCheck && creation == nil,
		Creation:              creation,
		ProtocolVersion:       2,
		Instance:              service.claimInstance(),
		OrderID:               Str(order["id"]),
		OrderNumber:           htid,
		ReturnRevision:        Int(order["return_revision"]),
		Attempt:               attempt,
		AddAttempt:            attempt,
		EntryMode:             entryMode,
		MappingVersion:        table.MappingVersion,
		SnapshotDigest:        contractSnapshotDigest(snapshot),
		PayloadDigest:         contractPayloadDigest(payload),
		AddRequestDigest:      addReqDigest,
		ContractListJSONText:  contractListJSONText,
		CandidateOrd:          candidateOrd,
		ExpectedRemoteOrd:     candidateOrd,
		Customer:              customer,
		Header:                header,
		Lines:                 lines,
		FieldTable:            table,
		HasSplitLines:         hasSplit,
		HasMappedDetailFields: hasPatchableDetailFields(table),
		Shipping:              shippingIntent,
	}
	return intent, addReq, nil
}

// preflightDirectCreate executes the fail-closed capability, intent, business-type,
// and shipping preflight BEFORE local order insertion or approval so blocked
// direct-create attempts leave zero orders, zero approved events, and zero remote adds.
func (service *contractService) preflightDirectCreate(ctx context.Context, user Identity, customerID int64, snapshot Object) error {
	if err := Permitted(user.Staff()); err != nil {
		return err
	}
	if !service.Enabled() {
		return Fail(503, "智邦合同写入尚未启用")
	}
	if user.Token == "" {
		return Fail(403, "请用有合同写入权限的智邦账号登录")
	}
	for _, line := range Objects(snapshot["lines"]) {
		if line["base_quantity"] != nil && line["purchase_main_quantity"] != true {
			return Conflict("旧订单按基本单位计算，已暂停提交，请核对原单及智邦合同明细 4637")
		}
	}
	previewOrder := Object{
		"id":              "preflight",
		"number":          "PREFLIGHT",
		"customer_id":     customerID,
		"return_revision": int64(0),
		"total_cents":     Int(snapshot["total_cents"]),
		"snapshot":        snapshot,
	}
	payload, err := service.payload(ctx, previewOrder)
	if err != nil {
		return err
	}
	intent, _, err := service.buildFrozenIntent(ctx, previewOrder, payload, ContractEntryDirectCreate, 1, 0)
	if err != nil {
		return err
	}
	if err = ValidateFrozenIntentInvariants(intent); err != nil {
		return err
	}
	profile := service.capabilityProfileFor(ctx, intent)
	decision := EvaluateContractPreflight(profile, intent)
	if !decision.Allowed {
		return FailCode(409, preflightErrorCode(decision), decision.Reason)
	}
	if err = service.validateBusiness(ctx, snapshot); err != nil {
		return err
	}
	if intent.Shipping.Selected {
		_, caps := service.capabilityProfileAndShippingCapabilities(ctx, intent)
		if err = service.revalidateShippingBeforeAdd(ctx, snapshot, intent, caps); err != nil {
			return err
		}
	}
	return nil
}

type verifiedContractState struct {
	Claim             *contractClaim
	History           *contractHistoryState
	LastCleanStage    EvaluateStage
	HasAddLedger      bool
	HasDetailLedger   bool
	HasShippingLedger bool
}

func (service *contractService) loadVerifiedContractState(ctx context.Context, intent FrozenIntent) (*verifiedContractState, error) {
	tx, err := service.app.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	claim, err := readContractClaimTx(ctx, tx, intent.OrderID)
	if err != nil {
		return nil, err
	}
	if claim == nil {
		return nil, Conflict("合同观察凭证缺失，请刷新后重试")
	}
	journal, err := replayStore(ctx, tx, claim)
	if err != nil {
		return nil, err
	}
	if journal.Pending != "" {
		return nil, storeInvalid()
	}
	if claim.Stage == "conflict" || claim.Sticky {
		return nil, claimConflictError(claim)
	}
	if claim.OrderID != intent.OrderID || claim.Instance != intent.Instance ||
		claim.ReturnRevision != intent.ReturnRevision || claim.MappingVersion != intent.MappingVersion ||
		claim.SnapshotDigest != intent.SnapshotDigest || claim.PayloadDigest != intent.PayloadDigest {
		return nil, Conflict("合同持久化凭证与冻结订单边界不一致，已按只读安全策略拦截")
	}

	state := &verifiedContractState{Claim: claim}
	var detailSeq int64
	var subset map[int64]map[string]string
	for _, event := range journal.Writes {
		switch event.Kind {
		case WriteKindAdd:
			state.HasAddLedger = true
		case WriteKindShippingPut:
			state.HasShippingLedger = true
			if atomicShipping(intent) {
				result := journal.Results[event.Kind]
				if result.State != "returned" || !journal.validAtomicOutcome(event.Kind, &result) {
					return nil, Conflict("收货地址保存结果待核，缺少提交版本，请核对原合同，不要重复提交")
				}
			}
		case WriteKindDetailPost:
			state.HasDetailLedger = true
			detailSeq = event.ObservationSeq
			var raw string
			if err = tx.QueryRowContext(ctx, `SELECT effective_subset_json FROM contract_write_ledger WHERE order_id=? AND kind=? AND attempt=1`, intent.OrderID, event.Kind).Scan(&raw); err != nil {
				return nil, err
			}
			if json.Unmarshal([]byte(raw), &subset) != nil || len(subset) == 0 {
				return nil, storeInvalid()
			}
		}
	}
	var chain []Observation
	var sentSubsets []map[int64]map[string]string
	for index, obs := range journal.Chain {
		if isTransientReadOnlyObservation(obs) {
			continue
		}
		chain = append(chain, obs)
		var sent map[int64]map[string]string
		if detailSeq == int64(index+1) {
			sent = subset
		}
		sentSubsets = append(sentSubsets, sent)
		if obs.TransportOutcome == TransportOutcomeOK {
			state.LastCleanStage = obs.Stage
		}
	}
	if len(chain) > 0 {
		replayedHist, replayBlockers := replayContractHistory(intent, chain, sentSubsets, journal.PureDigest)
		if len(replayBlockers) > 0 || replayedHist.Frozen {
			msg := "合同持久化历史重放存在冲突或篡改，已永久阻止写入与关联"
			if len(replayBlockers) > 0 && replayBlockers[0].Message != "" {
				msg = replayBlockers[0].Message
			}
			return nil, Conflict(msg)
		}
		state.History = &replayedHist
	}
	return state, nil
}

func (service *contractService) releaseBoundaryLease(ctx context.Context, boundary *LeaseBoundary) {
	if service == nil || service.app == nil || service.app.DB == nil || boundary == nil || boundary.OrderID == "" || boundary.LeaseToken == "" {
		return
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = service.releaseContractClaimV2(releaseCtx, *boundary)
}

func (service *contractService) transportAPIError(wire Wire, fallbackErr error) error {
	switch wire.TransportOutcome {
	case TransportOutcomeUnauthorized:
		return Fail(401, "智邦会话失效，请重新登录")
	case TransportOutcomeForbidden:
		return Fail(403, "智邦拒绝该合同操作")
	case TransportOutcomeSourceChanged:
		return Conflict("智邦连接地址已变更，请重启开单服务后再提交合同")
	case TransportOutcomeTimeout:
		return Fail(504, "智邦接口响应超时，请稍后只读核对")
	case TransportOutcomeHTTPStatus:
		if wire.HTTP == 504 {
			return Fail(504, "智邦接口返回 504 超时，请稍后只读核对")
		}
	}
	if fallbackErr != nil {
		return fallbackErr
	}
	return Fail(502, "智邦合同接口返回异常，请稍后只读核对")
}

func parseZhibangAddValidationError(wire Wire) error {
	if wire.Parsed == nil {
		return nil
	}
	code, ok := contractInteger(wire.Parsed["Code"])
	if !ok {
		return nil
	}
	switch code {
	case 400:
		return Fail(401, "智邦会话失效，请重新登录")
	case 4001:
		message := []rune(strings.Map(func(char rune) rune {
			if unicode.IsControl(char) {
				return -1
			}
			return char
		}, Str(wire.Parsed["Msg"])))
		text := string(message[:min(200, len(message))])
		if strings.Contains(text, "产品不支持的票据类型") {
			text += "。请在智邦商品档案核对报错行的「可开票据类型」，销售商品和搭赠商品均须支持本单票据"
		} else if strings.Contains(text, "票据类型不存在或已停用") {
			text += "。请核对所选票据类型在智邦是否启用"
		}
		return Fail(422, "智邦校验拒绝新增合同："+text)
	}
	return nil
}

func (service *contractService) detailRequestDigest(remoteOrd int64) string {
	raw, err := marshalContractRequestOnce(ContractEndpointDetail, ContractEnvelopeRequest{Body: Object{"ord": remoteOrd}})
	if err != nil {
		return ""
	}
	return contractSHA256Hex(raw)
}

func (service *contractService) freezeClaimConflict(ctx context.Context, boundary *LeaseBoundary, reason, detail, actor string) {
	if service == nil || service.app == nil || service.app.DB == nil || boundary == nil || boundary.OrderID == "" {
		return
	}
	freezeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	tx, err := service.app.DB.BeginTx(freezeCtx, nil)
	if err != nil {
		return
	}
	defer tx.Rollback()
	claim, err := readContractClaimTx(freezeCtx, tx, boundary.OrderID)
	if err != nil || claim == nil || (claim.Stage == "conflict" && claim.Sticky) {
		return
	}
	_ = service.markClaimConflictAndCommit(freezeCtx, tx, claim, reason, detail, actor)
	if refreshed, readErr := readContractClaim(freezeCtx, service.app.DB, boundary.OrderID); readErr == nil && refreshed != nil {
		*boundary = boundaryFromClaim(refreshed, actor)
	}
}

func (service *contractService) readVerifiedDetail(ctx context.Context, token string, intent FrozenIntent, stage EvaluateStage, remoteOrd int64, history *contractHistoryState) (Wire, Observation, contractHistoryState, error) {
	wire, err := service.ReadContractDetailEnvelope(ctx, token, intent.OrderID, remoteOrd)
	intent.detailProof = nil
	check := intent.CrossCheck && err == nil && wire.TransportOutcome == TransportOutcomeOK
	if check {
		crossCheckCtx := ctx
		if stage == StageFinal {
			// The final attachment gate must observe the current contract list.
			// Earlier detail stages may reuse the request-scoped proof, but a
			// duplicate or ownership drift introduced during the write must not
			// be hidden by that cache.
			crossCheckCtx = context.WithValue(ctx, bypassCrossCheckCacheKey{}, true)
		}
		proof, problem := service.crossCheck(crossCheckCtx, intent, remoteOrd)
		doc := Obj(wire.Parsed["Data"])
		if problem == nil && proof.valid(intent) && proof.Ord == remoteOrd && doc["Htid"] == intent.OrderNumber && creationAliases(doc, intent, remoteOrd) && creationAliases(wire.Parsed, intent, remoteOrd) && wire.Endpoint == ContractEndpointDetail && wire.RequestDigest == service.detailRequestDigest(remoteOrd) {
			intent.detailProof = proof
		}
	}
	obs, next := EvaluateContractWithVerifiedHistory(intent, stage, wire, history)
	if check {
		if intent.detailProof == nil {
			obs.Blockers = append(obs.Blockers, ObservationBlocker{Code: "contract_identity_mismatch", FatalFreeze: true, Message: "合同查号与客户证据不一致"})
		} else {
			obs.Identity.LookupProof = intent.detailProof
		}
		obs.Digest = ComputeObservationDigest(obs)
		obs, next = applyContractHistoryTransition(intent, history, obs, nil)
	}
	return wire, obs, next, err
}

func (service *contractService) runDetailStage(
	ctx context.Context,
	user Identity,
	intent FrozenIntent,
	stage EvaluateStage,
	remoteOrd int64,
	boundary *LeaseBoundary,
	hist **contractHistoryState,
) (Observation, CommitObservationReceipt, error) {
	reqDigest := service.detailRequestDigest(remoteOrd)
	boundary.CandidateOrd = remoteOrd
	boundary.RemoteOrd = remoteOrd
	beginReceipt, err := service.BeginObservation(ctx, BeginObservationRequest{
		Boundary:      *boundary,
		Stage:         stage,
		Endpoint:      ContractEndpointDetail,
		RequestDigest: reqDigest,
	})
	if err != nil {
		return Observation{}, CommitObservationReceipt{}, err
	}
	*boundary = beginReceipt.Boundary

	wire, obs, nextHist, wireErr := service.readVerifiedDetail(ctx, user.Token, intent, stage, remoteOrd, *hist)
	freeze := RequiresFreezeForObservation(obs)
	conflictReason, conflictDetail := "", ""
	for _, blocker := range obs.Blockers {
		if blocker.FatalFreeze {
			if conflictReason == "" {
				conflictReason = blocker.Code
			}
			if conflictDetail == "" {
				conflictDetail = blocker.Message
			}
		}
	}
	commitReceipt, commitErr := service.CommitObservation(ctx, CommitObservationRequest{
		Boundary:       *boundary,
		ObservationID:  beginReceipt.ObservationID,
		ObservationSeq: beginReceipt.ObservationSeq,
		Observation:    obs,
		CandidateOrd:   remoteOrd,
		RemoteOrd:      remoteOrd,
		FreezeConflict: freeze,
		ConflictReason: conflictReason,
		ConflictDetail: conflictDetail,
	})
	if commitErr != nil {
		return obs, CommitObservationReceipt{}, commitErr
	}
	*boundary = commitReceipt.Boundary
	if !isTransientReadOnlyObservation(obs) {
		histCopy := nextHist
		*hist = &histCopy
	}
	if commitReceipt.Frozen || freeze {
		if claim, readErr := readContractClaim(ctx, service.app.DB, intent.OrderID); readErr == nil && claim != nil && claim.Sticky {
			return obs, commitReceipt, claimConflictError(claim)
		}
		if conflictDetail == "" {
			conflictDetail = "合同详情核对检测到冲突或漂移，已永久冻结后续写入与关联"
		}
		return obs, commitReceipt, Conflict(conflictDetail)
	}
	if wireErr != nil || wire.TransportOutcome != TransportOutcomeOK {
		return obs, commitReceipt, service.transportAPIError(wire, wireErr)
	}
	if len(obs.Blockers) > 0 {
		return obs, commitReceipt, Conflict(obs.Blockers[0].Message)
	}
	if message, _ := obs.Identity.Approval.decision(stage); message != "" {
		return obs, commitReceipt, Conflict(message)
	}
	return obs, commitReceipt, nil
}

func shippingNullableTextValue(ptr *string) string {
	if ptr == nil {
		return ""
	}
	return *ptr
}

func buildShippingVerificationBinding(intent FrozenIntent, remoteOrd int64, read contractShippingRead, rawDigest string) *ShippingVerificationBinding {
	checkField := func(name string, exp, obs *string) ShippingFieldVerification {
		expectedText := shippingNullableTextValue(exp)
		observedText := shippingNullableTextValue(obs)
		state := FieldStateValid
		if obs == nil {
			state = FieldStateNull
		} else if strings.TrimSpace(*obs) == "" {
			state = FieldStateBlank
		}
		matched := (exp == nil && obs == nil) || (exp != nil && obs != nil && *exp == *obs)
		return ShippingFieldVerification{
			Field:    name,
			Expected: expectedText,
			Observed: observedText,
			State:    state,
			Verified: matched,
			Conflict: !matched,
		}
	}
	binding := &ShippingVerificationBinding{
		OrderID:        intent.OrderID,
		RemoteOrd:      remoteOrd,
		AddressID:      intent.Shipping.AddressID,
		AddressVersion: intent.Shipping.AddressVersion,
		Status:         "verified",
		Recipient:      checkField("recipient", intent.Shipping.Recipient, read.Fields.Recipient),
		Mobile:         checkField("mobile", intent.Shipping.Mobile, read.Fields.Mobile),
		Phone:          checkField("phone", intent.Shipping.Phone, read.Fields.Phone),
		Address:        checkField("address", intent.Shipping.Address, read.Fields.Address),
		PostalCode:     checkField("postal_code", intent.Shipping.PostalCode, read.Fields.PostalCode),
		RawDigest:      rawDigest,
	}
	if read.Null || !binding.Recipient.Verified || !binding.Mobile.Verified || !binding.Phone.Verified || !binding.Address.Verified || !binding.PostalCode.Verified {
		binding.Status = "conflict"
		binding.HasConflict = true
	}
	return binding
}

func (service *contractService) readContractShippingViaEnvelope(ctx context.Context, orderID string, remoteOrd int64, customerText string) (contractShippingRead, Wire, error) {
	ordStr := formatPositiveOrd(remoteOrd)
	if !shippingCanonicalUint(ordStr) || !shippingCanonicalUint(customerText) {
		return contractShippingRead{}, Wire{Endpoint: ContractEndpointShippingRead, TransportOutcome: TransportOutcomeBadRequest}, &shippingBridgeError{Kind: "rejected", Code: "bad_request"}
	}
	path := "/v1/contracts/" + url.PathEscape(ordStr) + "/shipping-address"
	wire, err := service.ReadShippingEnvelope(ctx, ContractEndpoint{
		Kind:    ContractEndpointShippingRead,
		Method:  http.MethodGet,
		Path:    path,
		OrderID: orderID,
	}, ContractEnvelopeRequest{})
	if err != nil {
		if wire.TransportOutcome == TransportOutcomeUnauthorized {
			return contractShippingRead{}, wire, Fail(401, "智邦会话失效，请重新登录")
		}
		if wire.TransportOutcome == TransportOutcomeForbidden {
			return contractShippingRead{}, wire, Fail(403, "智邦拒绝读取合同收货地址")
		}
		if wire.TransportOutcome == TransportOutcomeDuplicateKey {
			return contractShippingRead{}, wire, shippingShapeError("contract_identity_mismatch", wire.HTTP)
		}
		if wire.TransportOutcome == TransportOutcomeTimeout || wire.HTTP == 504 {
			return contractShippingRead{}, wire, &shippingBridgeError{Kind: "timeout", Code: "upstream_timeout", HTTPStatus: wire.HTTP}
		}
		if wire.Parsed != nil {
			code := shippingErrorCode(wire.HTTP, wire.Parsed)
			kind := "upstream_error"
			switch code {
			case "config_error", "bad_request", "invalid":
				kind = "unavailable"
			case "upstream_timeout":
				kind = "timeout"
			case "not_found":
				return contractShippingRead{}, wire, shippingShapeError("not_found", wire.HTTP)
			}
			return contractShippingRead{}, wire, &shippingBridgeError{Kind: kind, Code: code, HTTPStatus: wire.HTTP}
		}
		return contractShippingRead{}, wire, &shippingBridgeError{Kind: "upstream_error", Code: "upstream_error", HTTPStatus: wire.HTTP}
	}
	read, parseErr := parseContractShipping(wire.Parsed, ordStr, customerText, wire.HTTP)
	return read, wire, parseErr
}

func (service *contractService) writeContractShippingViaEnvelope(ctx context.Context, orderID string, remoteOrd int64, rawBody []byte, customerText string) (contractShippingRead, Wire, error) {
	ordStr := formatPositiveOrd(remoteOrd)
	path := "/v1/contracts/" + url.PathEscape(ordStr) + "/shipping-address"
	wire, err := service.ReadShippingEnvelope(ctx, ContractEndpoint{
		Kind:    ContractEndpointShippingWrite,
		Method:  http.MethodPut,
		Path:    path,
		OrderID: orderID,
	}, ContractEnvelopeRequest{RawBody: rawBody})
	read, parseErr := interpretShippingWrite(wire, err, ordStr, customerText)
	return read, wire, parseErr
}

func (app *App) verifiedAttachedOrder(ctx context.Context, user Identity, id string, requestBody *string) (Object, error) {
	tx, err := app.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var order Object
	if requestBody != nil {
		order, err = existingOrder(ctx, tx, id, *requestBody, user)
	} else {
		order, err = ReadOrder(ctx, tx, id, user)
	}
	if err != nil {
		return nil, err
	}
	if order == nil || !user.Staff() || !user.Finance() && Str(order["created_by"]) != user.Username {
		return nil, Missing("订单不存在")
	}
	snapshot := Obj(order["snapshot"])
	if order["state"] != "approved" || parsePositiveOrd(Str(order["zhibang_id"])) == 0 || Str(order["zhibang_number"]) == "" {
		return nil, Conflict("已关联订单的合同或审核状态异常，请人工核对")
	}
	var approvals, rebates, validAmounts int
	var amount sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM order_events WHERE order_id=o.id AND action='approved' AND id>COALESCE((SELECT max(id) FROM order_events WHERE order_id=o.id AND action='returned'),0)),
		(SELECT count(*) FROM rebate_entries WHERE order_id=o.id),
		(SELECT amount_cents FROM rebate_entries WHERE order_id=o.id AND typeof(amount_cents)='integer'),
		COALESCE(typeof(total_cents)='integer' AND json_type(snapshot,'$.total_cents')='integer'
		 AND total_cents=json_extract(snapshot,'$.total_cents')
		 AND COALESCE(json_type(snapshot,'$.rebate_cents'),'null') IN ('null','integer'),0)
		FROM orders o WHERE id=?`, id).Scan(&approvals, &rebates, &amount, &validAmounts)
	if err != nil {
		return nil, err
	}
	if approvals != 1 || rebates != 1 || !amount.Valid || validAmounts != 1 || amount.Int64 != contractRebate(snapshot) {
		return nil, Conflict("已关联订单的审核、应收或返利记录与快照不一致，请人工核对")
	}
	claim, err := readContractClaimTx(ctx, tx, id)
	if err != nil {
		return nil, err
	}
	if claim != nil && claim.ProtocolVersion == claimProtocolV2 {
		if claim.Sticky || claim.Stage != "confirmed" || claim.ConfirmedOrd != Str(order["zhibang_id"]) || claim.ContractNumber != Str(order["zhibang_number"]) || claim.ContractNumber != Str(order["number"]) || claim.SnapshotDigest != contractSnapshotDigest(snapshot) || claim.ReturnRevision != Int(order["return_revision"]) || claim.CustomerID != Int(order["customer_id"]) {
			return nil, storeInvalid()
		}
		transition := verifyStoreTransition
		var version int
		if err = tx.QueryRowContext(ctx, `SELECT COALESCE(json_extract(detail_json,'$.ReadVersion'),0) FROM contract_claim_history WHERE order_id=? AND reason='claim_started' ORDER BY revision DESC LIMIT 1`, id).Scan(&version); err != nil {
			return nil, storeInvalid()
		}
		if version == 0 {
			transition = verifyLegacyAttachedTransition
		}
		checkCtx := withContractStoreContext(ctx, contractStoreContext{User: user, EntryMode: ContractEntryMode(claim.EntryMode), VerifyObservationTransition: transition})
		if err = verifyAttachedStoreHistory(checkCtx, tx, claim); err != nil {
			return nil, err
		}
	} else {
		var traces int
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_claim_history WHERE order_id=?) OR EXISTS(SELECT 1 FROM contract_write_ledger WHERE order_id=?)`, id, id).Scan(&traces); err != nil || traces != 0 {
			return nil, storeInvalid()
		}
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	view, err := app.visibleOrder(order, user)
	if err != nil {
		return nil, err
	}
	if service, ok := app.Contract.(*contractService); ok {
		if items := service.persistedUnwrittenItems(ctx, id); len(items) > 0 {
			view["unwritten_items"] = unwrittenItemsObjects(items)
		}
	}
	return view, nil
}

func (service *contractService) submitWithEntry(ctx context.Context, user Identity, id string, revision *int64, entryMode ContractEntryMode) (Object, error) {
	if err := Permitted(user.Staff()); err != nil {
		return nil, err
	}
	if !service.Enabled() {
		return nil, Fail(503, "智邦合同写入尚未启用")
	}
	if user.Token == "" {
		return nil, Fail(403, "请用有合同写入权限的智邦账号登录")
	}
	order, err := ReadOrder(ctx, service.app.DB, id, user)
	if err != nil {
		return nil, err
	}
	if !user.Finance() {
		if entryMode == ContractEntryFinanceApprove {
			return nil, Fail(403, "当前账号无权执行此操作")
		}
		if user.Username != order["created_by"] {
			return nil, Fail(403, "当前账号无权执行此操作")
		}
	}
	if err = contractRevision(order, revision); err != nil {
		return nil, err
	}
	if err = checkOrderShippingPermission(order); err != nil {
		return nil, err
	}

	progressAt := time.Now()
	progressIndex := 0
	previousProgress := "handler"
	progressAudit := func(stage, outcome string) {
		now := time.Now()
		Audit("contract.progress", Object{
			"order_id":         id,
			"order_number":     order["number"],
			"stage":            stage,
			"outcome":          outcome,
			"sequence":         progressIndex,
			"previous_stage":   previousProgress,
			"stage_elapsed_ms": now.Sub(progressAt).Milliseconds(),
		})
		progressAt = now
		previousProgress = stage
		progressIndex++
	}
	progressAudit("submit", "started")

	snapshot := Obj(order["snapshot"])
	if snapshot == nil {
		return nil, Fail(500, "订单快照缺失")
	}
	if Int(order["total_cents"]) != Int(snapshot["total_cents"]) {
		return nil, Conflict("订单应收与快照金额不一致")
	}

	if order["zhibang_id"] != nil {
		return service.app.verifiedAttachedOrder(ctx, user, id, nil)
	}
	if order["zhibang_number"] != nil {
		return nil, Conflict("订单已有人工登记的合同号码")
	}
	for _, line := range Objects(snapshot["lines"]) {
		if line["base_quantity"] != nil && line["purchase_main_quantity"] != true {
			return nil, Conflict("旧订单按基本单位计算，已暂停提交，请核对原单及智邦合同明细 4637")
		}
	}
	if Int(order["total_cents"]) != Int(snapshot["total_cents"]) {
		return nil, Conflict(fmt.Sprintf("订单应收总额（%d 分）与冻结快照合计（%d 分）不一致，已阻止提交", Int(order["total_cents"]), Int(snapshot["total_cents"])))
	}

	prepared, _ := ctx.Value(preparedDirectKey{}).(*preparedDirect)
	existingClaim, err := readContractClaim(ctx, service.app.DB, id)
	if err != nil {
		return nil, err
	}
	if existingClaim != nil && (existingClaim.Stage == "conflict" || existingClaim.Sticky) {
		if progress, progressErr := readShippingProgress(ctx, service.app.DB, id); progressErr == nil && shippingSetRejected(progress) {
			return nil, shippingSetRejectedError()
		}
		return nil, claimConflictError(existingClaim)
	}
	if existingClaim != nil && existingClaim.Stage == "rejected" && existingClaim.ConflictReason == "unsent" {
		if Int(order["return_revision"]) <= existingClaim.ReturnRevision {
			return nil, Conflict("本次合同未发送，请退回订单后重新提交")
		}
		existingClaim = nil
	}
	if existingClaim != nil && existingClaim.Stage == "checking" && existingClaim.SendAttempt == 0 && entryMode != ContractEntryDirectCreate {
		if err = service.closeExpiredUnsent(ctx, user, existingClaim); err != nil {
			return nil, err
		}
		return nil, Conflict("本次合同未发送，请退回订单后重新提交")
	}

	initialOrd := int64(0)
	if existingClaim != nil {
		initialOrd = parsePositiveOrd(existingClaim.ConfirmedOrd)
		if initialOrd <= 0 {
			initialOrd = parsePositiveOrd(existingClaim.CandidateOrd)
		}
	}
	var intent FrozenIntent
	var addReq ContractEnvelopeRequest
	if prepared != nil {
		intent, addReq = prepared.intent, prepared.request
		if existingClaim == nil || intent.OrderID != id || intent.EntryMode != entryMode {
			return nil, storeInvalid()
		}
	} else {
		payload, _, payloadErr := service.storedPayload(ctx, order)
		if payloadErr != nil {
			return nil, payloadErr
		}
		intent, addReq, err = service.buildFrozenIntent(ctx, order, payload, entryMode, 1, 0)
	}
	if err != nil {
		return nil, err
	}
	if err = ValidateFrozenIntentInvariants(intent); err != nil {
		return nil, err
	}
	if err = verifyContractOrderAmountConsistency(order, snapshot, &intent); err != nil {
		return nil, err
	}

	var capProfile ContractCapabilityProfile
	var shippingCaps *shippingCapabilities
	if prepared != nil {
		capProfile, shippingCaps = prepared.profile, prepared.caps
	} else {
		capProfile, shippingCaps = service.capabilityProfileAndShippingCapabilities(ctx, intent)
	}
	preflight := EvaluateContractPreflight(capProfile, intent)
	if !preflight.Allowed && (existingClaim == nil || existingClaim.SendAttempt == 0) {
		return nil, FailCode(409, preflightErrorCode(preflight), preflight.Reason)
	}
	if prepared == nil && (existingClaim == nil || existingClaim.SendAttempt == 0) {
		if err = service.validateBusiness(ctx, snapshot); err != nil {
			return nil, err
		}
		if intent.Shipping.Selected {
			if err = service.revalidateShippingBeforeAdd(ctx, snapshot, intent, shippingCaps); err != nil {
				return nil, err
			}
		}
	}

	ctx = contractSubmitContext(ctx, user, intent, capProfile, preflight)
	// Contract list proofs are scoped to this submit request. Detail reads still
	// run at every observation stage, while repeated global/scoped list checks
	// reuse the proof for the same frozen intent and expected Ord.
	ctx = withCrossCheckCache(ctx)
	var boundary LeaseBoundary
	if prepared != nil {
		boundary = prepared.boundary
	} else {
		boundary, err = service.BeginContractClaimFromIntent(ctx, user, intent, revision)
	}
	if err != nil {
		return nil, err
	}
	mayClose := existingClaim == nil
	defer func() {
		if mayClose {
			closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			if service.CloseUnsent(closeCtx, boundary) == nil {
				return
			}
		}
		service.releaseBoundaryLease(ctx, &boundary)
	}()
	intent.CandidateOrd, intent.ExpectedRemoteOrd = initialOrd, initialOrd

	verifiedState, err := service.loadVerifiedContractState(ctx, intent)
	if err != nil {
		return nil, err
	}
	hist := verifiedState.History
	claim := verifiedState.Claim

	// Phase A: Pre-add lookup, one-shot ConsumeWrite(add), POST /add, and StageReceipt.
	if claim.AddEvidence != addEvidenceAcknowledged {
		if claim.SendAttempt > 0 || verifiedState.HasAddLedger {
			return nil, Conflict("合同新增回执未确认请求归属，禁止重复新增或凭列表回查自动关联，请人工核对")
		}
		started, beginErr := service.BeginContractListRead(ctx, boundary)
		if beginErr != nil {
			return nil, beginErr
		}
		boundary = started
		lookup, listWire, lookupErr := service.LookupContractEnvelope(ctx, user.Token, id, intent.OrderNumber, intent.Header.CompanyName)
		if intent.CrossCheck && lookupErr == nil && lookup.Status == LookupNotFound {
			proof, problem := service.crossCheck(ctx, intent, 0)
			if problem != nil {
				lookup.Status = LookupInvalidEnvelope
				lookupErr = problem
			} else {
				lookup.RawDigest = storeHash(proof)
			}
		}
		lookup.ContractNumber = intent.OrderNumber
		timeoutWithoutBody := listWire.HTTP == http.StatusGatewayTimeout && listWire.TransportOutcome == TransportOutcomeTimeout
		if lookup.Status == LookupTransportFailed && (listWire.HTTP != 0 && !timeoutWithoutBody || len(listWire.Raw) != 0 || listWire.Parsed != nil || listWire.Truncated) {
			lookup.Status = LookupInvalidEnvelope
		}
		listBoundary, err := service.recordContractListProof(ctx, boundary, lookup)
		if err != nil {
			return nil, err
		}
		boundary = listBoundary
		if lookupErr != nil {
			return nil, lookupErr
		}
		if lookup.Status != LookupNotFound {
			progressAudit("lookup", string(lookup.Status))
			switch lookup.Status {
			case LookupUniqueMatch:
				return nil, Conflict("智邦已存在同编号合同且缺少本次创建归属凭证，禁止自动认领或写入，请人工核对")
			case LookupAmbiguous:
				return nil, Conflict("智邦存在多个同编号合同，请人工核对")
			case LookupCustomerMismatch:
				return nil, Conflict("智邦同编号合同的客户与订单不一致")
			case LookupIncompletePagination:
				return nil, Conflict("智邦合同列表分页不完整，无法确认是否已存在同号合同")
			default:
				return nil, Conflict("智邦合同查询结果不完整，无法确认唯一合同")
			}
		}
		// Re-check order total, snapshot digest, and frozen intent amount immediately
		// before consuming the one-shot add write authorization (prevents TOCTOU after
		// list lookup).
		freshOrder, freshErr := ReadOrder(ctx, service.app.DB, id, user)
		if freshErr != nil {
			return nil, freshErr
		}
		if err = verifyContractOrderAmountConsistency(freshOrder, Obj(freshOrder["snapshot"]), &intent); err != nil {
			return nil, err
		}

		writeReceipt, consumeErr := service.consumePrepared(ctx, intent, addReq.RawBody, ConsumeWriteRequest{
			Boundary:      boundary,
			Kind:          WriteKindAdd,
			RequestDigest: intent.AddRequestDigest,
		})
		if consumeErr != nil {
			return nil, consumeErr
		}
		boundary = writeReceipt.Boundary
		mayClose = false
		progressAudit("add", "claimed")
		addWire, addErr := service.AddContractEnvelope(ctx, user.Token, id, addReq)
		if err = service.saveWriteWire(ctx, &boundary, WriteKindAdd, addWire); err != nil {
			return nil, err
		}

		beginReceipt, beginErr := service.BeginObservation(ctx, BeginObservationRequest{
			Boundary:      boundary,
			Stage:         StageReceipt,
			Endpoint:      ContractEndpointAdd,
			RequestDigest: intent.AddRequestDigest,
		})
		if beginErr != nil {
			return nil, beginErr
		}
		boundary = beginReceipt.Boundary

		receiptObs, nextHist := EvaluateContractWithVerifiedHistory(intent, StageReceipt, addWire, hist)

		addEvidence := addEvidenceUnknown
		candidateOrd := int64(0)
		freezeReceipt := RequiresFreezeForObservation(receiptObs)
		conflictReason, conflictDetail := "", ""
		if intent.Creation != nil && receiptObs.Identity.RemoteOrdState == FieldStateValid && receiptObs.Identity.CreationBinding == "" {
			freezeReceipt = true
			conflictReason, conflictDetail = "receipt_unverified", "新增回执未核实本次合同和客户，请人工核对原合同"
		}
		if capProfile.AddCompanyIDSupported && receiptObs.Identity.RemoteOrdState == FieldStateValid &&
			(receiptObs.Identity.CompanyIDState != FieldStateValid || receiptObs.Identity.CompanyID != intent.Customer.TrustedRemoteCustomerID) {
			freezeReceipt = true
			conflictReason, conflictDetail = "receipt_customer_unverified", "新增回执未核实同一客户，已暂停关联"
		}
		for _, blocker := range receiptObs.Blockers {
			if blocker.FatalFreeze {
				if conflictReason == "" {
					conflictReason = blocker.Code
				}
				if conflictDetail == "" {
					conflictDetail = blocker.Message
				}
			}
		}

		validationErr := parseZhibangAddValidationError(addWire)
		if intent.CrossCheck && addErr == nil && validationErr == nil && !freezeReceipt && len(receiptObs.Blockers) == 0 && explicitCreateSuccess(addWire, intent) {
			proof, problem := service.crossCheck(ctx, intent, -1)
			if problem == nil && (receiptObs.Identity.RemoteOrd == 0 || receiptObs.Identity.RemoteOrd == proof.Ord) {
				receiptObs.Identity.LookupProof = proof
				receiptObs.Digest = ComputeObservationDigest(receiptObs)
				receiptObs, nextHist = applyContractHistoryTransition(intent, hist, receiptObs, nil)
				candidateOrd = proof.Ord
			}
		}
		if intent.CrossCheck && candidateOrd > 0 && !nextHist.Frozen {
			addEvidence = addEvidenceAcknowledged
		} else if validationErr != nil && contractStatus(validationErr) == 422 {
			addEvidence = addEvidenceRejected
			freezeReceipt = false
		} else if addErr == nil && addWire.TransportOutcome == TransportOutcomeOK && !freezeReceipt &&
			receiptObs.Identity.RemoteOrdState == FieldStateValid && receiptObs.Identity.RemoteOrd > 0 &&
			capProfile.EffectiveAttributionMode() == AttributionReceiptOrd {
			addEvidence = addEvidenceAcknowledged
			candidateOrd = receiptObs.Identity.RemoteOrd
		} else if addErr == nil && addWire.TransportOutcome == TransportOutcomeOK && !freezeReceipt &&
			receiptObs.Identity.RemoteOrdState != FieldStateValid {
			addEvidence = addEvidenceCode200Unbound
			conflictReason, conflictDetail = "unbound_receipt", "新增回执未确认合同归属，已保留原单，请人工核对，不要重新开单"
		}

		commitReceipt, commitErr := service.CommitObservation(ctx, CommitObservationRequest{
			Boundary:       boundary,
			ObservationID:  beginReceipt.ObservationID,
			ObservationSeq: beginReceipt.ObservationSeq,
			Observation:    receiptObs,
			AddEvidence:    addEvidence,
			CandidateOrd:   candidateOrd,
			RemoteOrd:      candidateOrd,
			FreezeConflict: freezeReceipt,
			ConflictReason: conflictReason,
			ConflictDetail: conflictDetail,
		})
		if commitErr != nil {
			return nil, commitErr
		}
		boundary = commitReceipt.Boundary
		if !isTransientContractTransport(addWire) {
			histCopy := nextHist
			hist = &histCopy
		}

		if validationErr != nil {
			return nil, validationErr
		}
		if commitReceipt.Frozen || freezeReceipt {
			if conflictReason == "unbound_receipt" {
				return nil, FailCode(409, "unbound_receipt", conflictDetail)
			}
			if conflictDetail == "" {
				conflictDetail = "合同新增回执检测到矛盾或损坏，已永久冻结后续写入与关联"
			}
			return nil, Conflict(conflictDetail)
		}
		if addErr != nil || addWire.TransportOutcome != TransportOutcomeOK {
			return nil, service.transportAPIError(addWire, addErr)
		}
		if addEvidence != addEvidenceAcknowledged || candidateOrd <= 0 {
			return nil, Conflict("智邦新增回执未返回可验证的合同 Ord，状态未知且已阻止重复新增与关联，请人工核对")
		}
		if message, _ := receiptObs.Identity.Approval.decision(StageReceipt); message != "" {
			return nil, Conflict(message)
		}

		intent.CandidateOrd = candidateOrd
		intent.ExpectedRemoteOrd = candidateOrd
		verifiedState, err = service.loadVerifiedContractState(ctx, intent)
		if err != nil {
			return nil, err
		}
		hist = verifiedState.History
		claim = verifiedState.Claim
	}

	remoteOrd := parsePositiveOrd(claim.ConfirmedOrd)
	if remoteOrd <= 0 {
		remoteOrd = parsePositiveOrd(claim.CandidateOrd)
	}
	if remoteOrd <= 0 {
		remoteOrd = intent.CandidateOrd
	}
	if remoteOrd <= 0 {
		return nil, Conflict("合同归属凭证缺少有效远端合同 Ord，禁止继续核对与写入")
	}
	intent.CandidateOrd = remoteOrd
	intent.ExpectedRemoteOrd = remoteOrd

	// Phase B: StageFirst full detail read & immutable first-read plan.
	if claim.Observation != obsPlanned || claim.PlanGeneration <= 0 {
		if claim.Observation != obsUnread {
			return nil, Conflict("合同首读状态未完成或已受损，禁止重建首读计划，请人工核对")
		}
		firstObs, _, firstErr := service.runDetailStage(ctx, user, intent, StageFirst, remoteOrd, &boundary, &hist)
		if firstErr != nil {
			progressAudit("verify", "mismatch")
			return nil, firstErr
		}
		if firstObs.Binding == nil {
			return nil, Conflict("首读详情未建立有效行绑定，已阻止继续处理")
		}
		progressAudit("verify", "matched")
		if intent.Shipping.Selected {
			if _, _, err = service.observeAddress(ctx, intent, remoteOrd, "protect", &boundary); err != nil {
				return nil, err
			}
		}
		verifiedState, err = service.loadVerifiedContractState(ctx, intent)
		if err != nil {
			return nil, err
		}
		hist = verifiedState.History
		claim = verifiedState.Claim
	}

	// Phase C: Detail patch (StagePrePatch -> BuildDetailPatchRequest -> ConsumeWrite -> POST -> InterpretDetailPatchReceipt -> StagePostPatch).
	var extraWarnings []ObservationWarning
	if service.warning != "" {
		extraWarnings = append(extraWarnings, ObservationWarning{
			Code:          "config_warning",
			SnapshotIndex: -1,
			Message:       service.warning,
		})
	}
	extraWarnings = append(extraWarnings, service.unmappedWarnings(snapshot)...)

	if claim.DetailAttempt == 0 && !verifiedState.HasDetailLedger {
		shouldAttemptDetailWrite := boundary.LeaseGeneration == 1 && preflight.AllowDetailWrite && (service.allowsDetailWrite() || completionEnabled(intent) || intent.CrossCheck) && service.warning == "" &&
			(hist == nil || !hist.Prior.Deny.BlockAllWrites)
		if shouldAttemptDetailWrite && stageRank(verifiedState.LastCleanStage) < stageRank(StagePostPatch) {
			prePatchObs, prePatchCommit, preErr := service.runDetailStage(ctx, user, intent, StagePrePatch, remoteOrd, &boundary, &hist)
			if preErr != nil {
				return nil, preErr
			}
			var priorPtr *PriorObservation
			if hist != nil {
				priorCopy := clonePriorObservation(hist.Prior)
				priorPtr = &priorCopy
			}
			plan := BuildDetailPatchRequest(intent, prePatchObs, priorPtr)
			if len(plan.Blockers) > 0 {
				service.freezeClaimConflict(ctx, &boundary, plan.Blockers[0].Code, plan.Blockers[0].Message, user.Username)
				return nil, Conflict(plan.Blockers[0].Message)
			}
			extraWarnings = append(extraWarnings, plan.Warnings...)

			if !plan.Skip && len(plan.EffectiveSubset) > 0 {
				prepare := prepareDetailSubmission
				if completionEnabled(intent) {
					body, bodyErr := service.completionBody(ctx, intent, prePatchObs, plan.EffectiveSubset)
					if bodyErr != nil {
						return nil, bodyErr
					}
					plan.RequestBody, prepare = body, prepareCompletionSubmission
				}
				patchRaw, submission, marshalErr := prepare(intent, remoteOrd, plan.RequestBody)
				if marshalErr != nil {
					return nil, marshalErr
				}
				patchDigest := contractSHA256Hex(patchRaw)
				if hist != nil {
					_ = computeContractPlanDigest(intent, *hist, plan)
				}
				latest, readErr := readContractClaim(ctx, service.app.DB, id)
				if readErr != nil || latest == nil {
					return nil, storeInvalid()
				}
				patchCtx := ctx
				path := fmt.Sprintf("/v1/contracts/%d/detail-fields", remoteOrd)
				if submission != nil {
					store, found := contractStoreContextFrom(ctx)
					if !found || !store.Capabilities.AllowDetailWrite || service.querySubmission == nil {
						return nil, storeInvalid()
					}
					store.DetailSubmission = submission
					patchCtx = withContractStoreContext(ctx, store)
					path = submission.path()
				}
				detailWriteReceipt, consumeErr := service.consumePrepared(patchCtx, intent, patchRaw, ConsumeWriteRequest{
					Boundary:                      boundary,
					Kind:                          WriteKindDetailPost,
					ObservationID:                 latest.ObservationID,
					ObservationSeq:                prePatchCommit.ObservationSeq,
					PlanGeneration:                claim.PlanGeneration,
					PlanDigest:                    claim.PlanDigest,
					RequestDigest:                 patchDigest,
					EffectiveSubset:               plan.EffectiveSubset,
					RequireExclusiveOrConditional: true,
				})
				if consumeErr != nil {
					return nil, consumeErr
				}
				boundary = detailWriteReceipt.Boundary
				progressAudit("patch", "claimed")

				patchWire, patchErr := service.ReadEnvelope(ctx, ContractEndpoint{
					Kind:    ContractEndpointDetailPatch,
					Method:  http.MethodPost,
					Path:    path,
					OrderID: intent.OrderID,
				}, ContractEnvelopeRequest{RawBody: patchRaw})

				result := detailOutcome(patchWire, remoteOrd, plan.EffectiveSubset)
				if submission != nil {
					result = submission.outcome(patchWire, plan.EffectiveSubset)
				}
				next, recordErr := service.recordWriteOutcome(ctx, boundary, WriteKindDetailPost, result)
				if recordErr != nil {
					return nil, recordErr
				}
				boundary = next
				if result.State != "returned" {
					return nil, service.transportAPIError(patchWire, patchErr)
				}
				// Reload verified state so SentSubset from contract_write_ledger enters history replay.
				verifiedState, err = service.loadVerifiedContractState(ctx, intent)
				if err != nil {
					return nil, err
				}
				hist = verifiedState.History
				claim = verifiedState.Claim

				_, _, postErr := service.runDetailStage(ctx, user, intent, StagePostPatch, remoteOrd, &boundary, &hist)
				if postErr != nil {
					return nil, postErr
				}
				verifiedState, err = service.loadVerifiedContractState(ctx, intent)
				if err != nil {
					return nil, err
				}
				hist = verifiedState.History
				claim = verifiedState.Claim
			}
		}
	} else {
		// Detail write already consumed previously: read-only recovery only, NEVER send a second POST.
		if stageRank(verifiedState.LastCleanStage) < stageRank(StagePostPatch) {
			_, _, postErr := service.runDetailStage(ctx, user, intent, StagePostPatch, remoteOrd, &boundary, &hist)
			if postErr != nil {
				return nil, postErr
			}
			verifiedState, err = service.loadVerifiedContractState(ctx, intent)
			if err != nil {
				return nil, err
			}
			hist = verifiedState.History
			claim = verifiedState.Claim
		}
	}

	var addressBinding *ShippingVerificationBinding
	if intent.Shipping.Selected {
		if verifiedState.LastCleanStage != StageFinal && (verifiedState.LastCleanStage != StagePreAddress || boundary.LeaseGeneration > 1) {
			if _, _, err = service.runDetailStage(ctx, user, intent, StagePreAddress, remoteOrd, &boundary, &hist); err != nil {
				return nil, err
			}
		}
		addressBinding, err = service.executeShippingV2(ctx, intent, remoteOrd, preflight.AllowShippingWrite, verifiedState.HasShippingLedger || completionEnabled(intent) && verifiedState.HasDetailLedger, &boundary)
		if err != nil {
			return nil, err
		}
	}
	// Phase E: UNCONDITIONAL complete StageFinal read (even for unmapped empty plans).
	finalObs, finalCommit, finalErr := service.runDetailStage(ctx, user, intent, StageFinal, remoteOrd, &boundary, &hist)
	if finalErr != nil {
		return nil, finalErr
	}
	if !finalObs.CanAttach || finalObs.Binding == nil || len(finalObs.Blockers) > 0 || finalObs.Delta.HasConflicts {
		return nil, Conflict("合同最终只读核对未通过，禁止关联和审批")
	}

	if addressBinding != nil {
		addressBinding.FinalObservationSeq = finalCommit.ObservationSeq
		addressBinding.FinalObservationDigest = finalCommit.ObservationDigest
	}
	if err = ValidateShippingVerificationForAttach(intent, remoteOrd, addressBinding); err != nil {
		return nil, err
	}

	// Re-check order.total_cents == snapshot.total_cents == frozen intent total
	// immediately before final atomic attach.
	latestOrder, err := ReadOrder(ctx, service.app.DB, id, user)
	if err != nil {
		return nil, err
	}
	if err = verifyContractOrderAmountConsistency(latestOrder, Obj(latestOrder["snapshot"]), &intent); err != nil {
		return nil, err
	}

	allNotes := make([]ObservationWarning, 0, len(extraWarnings)+len(finalObs.Warnings))
	allNotes = append(allNotes, extraWarnings...)
	allNotes = append(allNotes, finalObs.Warnings...)

	if err = service.revalidateCreation(ctx, intent); err != nil {
		return nil, err
	}
	attachRes, err := service.AttachVerified(ctx, AttachVerifiedRequest{
		Boundary:               boundary,
		User:                   user,
		ApproveRevision:        revision,
		ContractNumber:         intent.OrderNumber,
		RemoteOrd:              remoteOrd,
		FinalObservationSeq:    finalCommit.ObservationSeq,
		FinalObservationDigest: finalCommit.ObservationDigest,
		BindingDigest:          finalObs.Binding.Digest,
		ShippingVerified:       intent.Shipping.Selected,
		ExpectedRebateCents:    contractRebate(snapshot),
		Notes:                  allNotes,
		DirectCreate:           entryMode == ContractEntryDirectCreate,
	})
	if err != nil {
		return nil, err
	}
	if unwritten := ExtractUnwrittenItems(finalObs); len(unwritten) > 0 {
		attachRes.Order["unwritten_items"] = unwrittenItemsObjects(unwritten)
	}
	progressAudit("attach", "verified")
	if snapshot["after_add_shipping"] != nil {
		if err := service.updateAttachedShipping(ctx, user, id, nil, true, Object{}); err != nil {
			shippingFailure := Object{"order_id": id, "ord": remoteOrd, "stage": "after_add_shipping", "result": "check_required"}
			var apiErr *APIError
			if errors.As(err, &apiErr) {
				shippingFailure["http_status"] = apiErr.Status
				shippingFailure["error_code"] = apiErr.Code
			} else {
				shippingFailure["error_code"] = "internal_error"
			}
			Audit("contract.shipping_after_add", shippingFailure)
			attachRes.Order["shipping_after_add"] = "check_required"
		} else {
			Audit("contract.shipping_after_add", Object{"order_id": id, "ord": remoteOrd, "stage": "after_add_shipping", "result": "verified"})
			attachRes.Order["shipping_after_add"] = "verified"
		}
		var status string
		if err := service.app.DB.QueryRowContext(ctx, `SELECT COALESCE(`+manualStatusSQL+`,'pending_verification') FROM orders o WHERE o.id=?`, id).Scan(&status); err == nil {
			if status == "drifted" {
				status = "conflict"
				Obj(attachRes.Order["order"])["shipping_reason"] = "manual_drift"
			}
			Obj(attachRes.Order["order"])["shipping_status"] = status
		}
	}
	return attachRes.Order, nil
}

func verifyContractOrderAmountConsistency(order Object, snapshot Object, intent *FrozenIntent) error {
	if snapshot == nil {
		return Conflict("订单冻结快照缺失，禁止提交合同")
	}
	if Int(order["total_cents"]) != Int(snapshot["total_cents"]) {
		return Conflict(fmt.Sprintf("订单应收总额（%d 分）与冻结快照合计（%d 分）不一致，已阻止提交", Int(order["total_cents"]), Int(snapshot["total_cents"])))
	}
	if intent != nil {
		if intent.Header.TotalCents != Int(snapshot["total_cents"]) {
			return Conflict("合同意图头应收总额与冻结快照合计不一致，已阻止提交")
		}
		if intent.SnapshotDigest != "" && contractSnapshotDigest(snapshot) != intent.SnapshotDigest {
			return Conflict("订单冻结快照摘要已变化，禁止继续写入或关联")
		}
	}
	return nil
}

// persistedUnwrittenItems restores the structured unwritten-items list from
// the persisted final observation evidence so already-attached replays and
// order detail views do not silently lose the first response's warnings.
func (service *contractService) persistedUnwrittenItems(ctx context.Context, orderID string) []UnwrittenItem {
	if service == nil || service.app == nil || service.app.DB == nil || orderID == "" {
		return nil
	}
	var evidenceJSON string
	err := service.app.DB.QueryRowContext(ctx, `SELECT o.evidence_json
		FROM contract_observations o
		JOIN contract_claims c ON c.order_id=o.order_id AND c.last_observation_seq=o.observation_seq
		WHERE o.order_id=?
		ORDER BY o.observation_seq DESC LIMIT 1`, orderID).Scan(&evidenceJSON)
	if err != nil || strings.TrimSpace(evidenceJSON) == "" {
		return nil
	}
	var evidence persistedObservationEvidence
	if err := json.Unmarshal([]byte(evidenceJSON), &evidence); err != nil || evidence.Stage != StageFinal {
		return nil
	}
	return ExtractUnwrittenItems(Observation{
		Stage:    evidence.Stage,
		Warnings: evidence.Warnings,
		Blockers: evidence.Blockers,
		Delta:    evidence.Delta,
	})
}

func unwrittenItemsObjects(items []UnwrittenItem) []Object {
	if len(items) == 0 {
		return nil
	}
	out := make([]Object, 0, len(items))
	for _, item := range items {
		row := Object{
			"scope":          item.Scope,
			"snapshot_index": item.SnapshotIndex,
			"field_key":      item.FieldKey,
			"category":       item.Category,
			"code":           item.Code,
			"message":        item.Message,
		}
		if item.RowID != 0 {
			row["row_id"] = item.RowID
		}
		out = append(out, row)
	}
	return out
}
