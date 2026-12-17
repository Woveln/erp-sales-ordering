package sales

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (service *contractService) persistShippingStrict(progress *shippingProgress, leaseToken string, mutate func(*shippingProgress)) (*shippingProgress, error) {
	if progress == nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	updated, err := updateShippingProgress(ctx, service.app.DB, progress.OrderID, leaseToken, progress.LeaseGeneration, progress.Revision, mutate)
	if err != nil {
		if errors.Is(err, errShippingProgressBusy) || errors.Is(err, errShippingProgressChanged) || errors.Is(err, errContractClaimLost) {
			return nil, Conflict("订单核对进度已被其他操作更新，请刷新后只读核对")
		}
		return nil, Fail(503, "收货地址核对进度未能保存，请稍后只读核对")
	}
	return updated, nil
}

func shippingIdentityFailure(err error) bool {
	var failure *shippingBridgeError
	if errors.As(err, &failure) {
		return failure.Code == "contract_identity_mismatch" || failure.Code == "customer_mismatch"
	}
	return false
}

func (service *contractService) updateShippingAttempt(orderID string, attempt int64, state string, result Object) error {
	if state == "" && result == nil {
		return nil
	}
	var resultValue any
	if result != nil {
		resultValue = jsonText(result)
	}
	resultUpdate, err := service.app.DB.Exec(`UPDATE contract_shipping_attempts SET state=COALESCE(NULLIF(?,''),state),result_json=COALESCE(?,result_json),updated_at=? WHERE order_id=? AND attempt=?`,
		state, resultValue, Timestamp(), orderID, attempt)
	if err != nil {
		return err
	}
	if count, _ := resultUpdate.RowsAffected(); count != 1 {
		return errShippingProgressChanged
	}
	return nil
}

func (service *contractService) beginShippingAttempt(ctx context.Context, state *claimState, progress *shippingProgress, leaseToken, ord, customerText string, selection shippingSelection, frozen shippingFiveFields, operator string) (*shippingProgress, error) {
	return nil, storeInvalid()
}

func (service *contractService) shippingIdentityPersist(progress *shippingProgress, leaseToken string) (*shippingProgress, error) {
	updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
		item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func (service *contractService) persistShippingBeforeDetail(progress *shippingProgress, fields Object) (*shippingProgress, error) {
	return service.persistShippingStrict(progress, progressLeaseToken(progress), func(item *shippingProgress) {
		item.LastRead = fields
	})
}

// syncShippingAddressStrict reads the contract before detail reconciliation.
// It never marks verified from a PUT response: finalizeShippingAddressStrict
// performs the authoritative final read.
func (service *contractService) syncShippingAddressStrict(ctx context.Context, user Identity, state *claimState, snapshot Object, ord string, progress *shippingProgress, allowWrite bool, renewal func() error) (*shippingProgress, error) {
	if progress == nil {
		return nil, nil
	}
	selection, frozen, _, present, err := decodeFrozenShipping(snapshot)
	if err != nil {
		return nil, err
	}
	if !present {
		return progress, nil
	}
	customerText, err := shippingFrozenCustomerID(snapshot)
	if err != nil {
		conflict, persistErr := service.shippingIdentityPersist(progress, progressLeaseToken(progress))
		if persistErr != nil {
			return nil, persistErr
		}
		return conflict, nil
	}
	leaseToken := progressLeaseToken(progress)
	if shippingSetRejected(progress) {
		return progress, nil
	}
	if progress.Status == "conflict" && progress.Reason == "contract_identity_mismatch" && progress.Sticky {
		return progress, nil
	}
	if !shippingCanonicalUint(ord) {
		return service.shippingIdentityPersist(progress, leaseToken)
	}
	instance, err := service.app.shippingInstanceID()
	if err != nil {
		updated, persistErr := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			if !item.Sticky {
				item.Status, item.Reason, item.Sticky = "pending_verification", "set_failed", false
			}
		})
		if persistErr != nil {
			return nil, persistErr
		}
		return updated, nil
	}
	if progress.Instance != instance {
		return service.shippingIdentityPersist(progress, leaseToken)
	}
	setClaimPhase := func(phase string) error {
		if state == nil || state.Claim == nil || state.LeaseToken == "" {
			return nil
		}
		updatedState, phaseErr := service.setInflightPhase(ctx, *state, phase, user.Username)
		if phaseErr != nil {
			return phaseErr
		}
		*state = updatedState
		return nil
	}
	if err = setClaimPhase("shipping_read_inflight"); err != nil {
		return nil, Conflict("合同归属凭证已被其他操作更新，请刷新后只读核对")
	}
	client := service.app.shippingClient()
	read, readErr := client.contractShipping(ctx, ord, customerText)
	if readErr != nil {
		if shippingIdentityFailure(readErr) {
			return service.shippingIdentityPersist(progress, leaseToken)
		}
		_ = setClaimPhase("")
		status, reason, sticky := shippingReadFailureState(progress, readErr)
		if status == "pending_verification" {
			sticky = false
		}
		updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
		})
		if err != nil {
			return nil, err
		}
		return updated, nil
	}
	if err = setClaimPhase(""); err != nil {
		return nil, Conflict("合同归属凭证已被其他操作更新，请刷新后只读核对")
	}
	if shippingReadMatches(frozen, read) {
		if progress.Status == "conflict" && progress.Sticky {
			return progress, nil
		}
		reason := "set_pending"
		if progress.Attempt > 0 {
			reason = "set_in_progress"
		}
		updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "pending_verification", reason, false
			item.LastRead = read.Fields.object()
		})
		if err != nil {
			return nil, err
		}
		return updated, nil
	}
	if !read.Null {
		status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
		updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.LastRead = status, reason, lastRead
			item.Sticky = status == "conflict" && progress.Sticky
		})
		if err != nil {
			return nil, err
		}
		return updated, nil
	}
	// Target contract currently has no shipping address.
	if progress.Status == "conflict" && progress.Sticky {
		return progress, nil
	}
	if progress.Status == "conflict" && !progress.Sticky {
		status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
		updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.LastRead = status, reason, lastRead
			item.Sticky = false
		})
		if err != nil {
			return nil, err
		}
		return updated, nil
	}
	previousObserved := progress.Status == "verified" || progress.LastRead != nil
	if previousObserved {
		updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky, item.LastRead = "conflict", "contract_modified", false, nil
		})
		if err != nil {
			return nil, err
		}
		return updated, nil
	}
	canWrite := allowWrite && service.allowsShippingWrite() && progress.Attempt == 0 && !progress.Sticky && progress.LastRead == nil &&
		progress.Status == "pending_verification" && (progress.Reason == "set_pending" || progress.Reason == "awaiting_final_check" || progress.Reason == "")
	if !canWrite {
		status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
		updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.LastRead = status, reason, lastRead
			item.Sticky = status == "conflict" && progress.Sticky
		})
		if err != nil {
			return nil, err
		}
		return updated, nil
	}
	caps, capErr := client.capabilities(ctx)
	if capErr != nil || !caps.ReadEnabled || !caps.WriteEnabled || read.ContractVersion == "" {
		status, reason, sticky := "pending_verification", "set_failed", false
		if capErr != nil {
			status, reason, sticky = shippingWriteFailureState(capErr)
			if status == "pending_verification" {
				sticky = false
			}
		}
		updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
		})
		if err != nil {
			return nil, err
		}
		return updated, nil
	}
	updated, err := service.beginShippingAttempt(ctx, state, progress, leaseToken, ord, customerText, selection, frozen, user.Username)
	if err != nil {
		return nil, Conflict("收货地址写入尝试未能落库，请稍后只读核对")
	}
	beforeSend := func() error {
		if renewal != nil {
			if err := renewal(); err != nil {
				return err
			}
		}
		revision, err := renewShippingLease(ctx, service.app.DB, updated.OrderID, leaseToken, updated.LeaseGeneration, updated.Revision, shippingLeaseDuration)
		if err != nil {
			return err
		}
		updated.Revision = revision
		return nil
	}
	writeRead, putErr := client.setContractShipping(ctx, ord, customerText, read.ContractVersion, selection, beforeSend)
	if putErr != nil {
		status, reason, sticky := shippingWriteFailureState(putErr)
		if shippingIdentityFailure(putErr) {
			status, reason, sticky = "conflict", "contract_identity_mismatch", true
		}
		result, persistErr := service.persistShippingStrict(updated, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
		})
		if persistErr != nil {
			return nil, persistErr
		}
		if attemptErr := service.updateShippingAttempt(updated.OrderID, updated.Attempt, "pending", nil); attemptErr != nil {
			return nil, Fail(503, "收货地址写入记录未能保存，请稍后只读核对")
		}
		if !shippingIdentityFailure(putErr) {
			if err = setClaimPhase(""); err != nil {
				return nil, Conflict("合同归属凭证已被其他操作更新，请刷新后只读核对")
			}
		}
		return result, nil
	}
	if !shippingReadMatches(frozen, writeRead) {
		result, persistErr := service.persistShippingStrict(updated, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky, item.LastRead = "conflict", "content_mismatch", false, writeRead.Fields.object()
		})
		if persistErr != nil {
			return nil, persistErr
		}
		if attemptErr := service.updateShippingAttempt(updated.OrderID, updated.Attempt, "conflict", writeRead.Fields.object()); attemptErr != nil {
			return nil, Fail(503, "收货地址回读结果未能保存，请稍后只读核对")
		}
		if err = setClaimPhase(""); err != nil {
			return nil, Conflict("合同归属凭证已被其他操作更新，请刷新后只读核对")
		}
		return result, nil
	}
	result, err := service.persistShippingStrict(updated, leaseToken, func(item *shippingProgress) {
		item.Status, item.Reason, item.Sticky = "pending_verification", "set_in_progress", false
		item.LastRead = writeRead.Fields.object()
	})
	if err != nil {
		return nil, err
	}
	if attemptErr := service.updateShippingAttempt(updated.OrderID, updated.Attempt, "pending", writeRead.Fields.object()); attemptErr != nil {
		return nil, Fail(503, "收货地址写入记录未能保存，请稍后只读核对")
	}
	if err = setClaimPhase(""); err != nil {
		return nil, Conflict("合同归属凭证已被其他操作更新，请刷新后只读核对")
	}
	return result, nil
}

func (service *contractService) finalizeShippingAddressStrict(ctx context.Context, user Identity, state *claimState, snapshot Object, ord string, progress *shippingProgress) (*shippingProgress, error) {
	if progress == nil {
		return nil, nil
	}
	_, frozen, _, present, err := decodeFrozenShipping(snapshot)
	if err != nil {
		return nil, err
	}
	if !present {
		return progress, nil
	}
	customerText, err := shippingFrozenCustomerID(snapshot)
	if err != nil {
		return service.shippingIdentityPersist(progress, progressLeaseToken(progress))
	}
	leaseToken := progressLeaseToken(progress)
	if shippingSetRejected(progress) {
		return progress, nil
	}
	if progress.Status == "conflict" && progress.Reason == "contract_identity_mismatch" && progress.Sticky {
		return progress, nil
	}
	if !shippingCanonicalUint(ord) {
		return service.shippingIdentityPersist(progress, leaseToken)
	}
	instance, err := service.app.shippingInstanceID()
	if err != nil {
		status, reason, sticky := shippingReadFailureState(progress, err)
		if status == "conflict" && !sticky {
			status, reason = "pending_verification", "read_failed"
		}
		updated, persistErr := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
		})
		if persistErr != nil {
			return nil, persistErr
		}
		return updated, nil
	}
	if progress.Instance != instance {
		return service.shippingIdentityPersist(progress, leaseToken)
	}
	setClaimPhase := func(phase string) error {
		if state == nil || state.Claim == nil || state.LeaseToken == "" {
			return nil
		}
		updatedState, phaseErr := service.setInflightPhase(ctx, *state, phase, user.Username)
		if phaseErr != nil {
			return phaseErr
		}
		*state = updatedState
		return nil
	}
	if err = setClaimPhase("shipping_read_inflight"); err != nil {
		return nil, Conflict("合同归属凭证已被其他操作更新，请刷新后只读核对")
	}
	read, readErr := service.app.shippingClient().contractShipping(ctx, ord, customerText)
	if readErr != nil {
		if shippingIdentityFailure(readErr) {
			return service.shippingIdentityPersist(progress, leaseToken)
		}
		_ = setClaimPhase("")
		status, reason, sticky := shippingReadFailureState(progress, readErr)
		if status == "pending_verification" {
			sticky = false
		}
		updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
		})
		if err != nil {
			return nil, err
		}
		return updated, nil
	}
	if err = setClaimPhase(""); err != nil {
		return nil, Conflict("合同归属凭证已被其他操作更新，请刷新后只读核对")
	}
	status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
	updated, err := service.persistShippingStrict(progress, leaseToken, func(item *shippingProgress) {
		item.Status, item.Reason, item.LastRead = status, reason, lastRead
		item.Sticky = status == "conflict" && progress.Sticky
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

func progressLeaseToken(progress *shippingProgress) string {
	if progress != nil && progress.LeaseToken.Valid {
		return progress.LeaseToken.String
	}
	return ""
}

func (service *contractService) persistShippingDetailStrict(progress *shippingProgress, notes []contractNote, detailStatus string) (*shippingProgress, error) {
	if progress == nil {
		return nil, nil
	}
	serialized := make([]shippingNote, 0, len(notes))
	for _, note := range notes {
		serialized = append(serialized, shippingNote{Kind: note.kind, Text: note.text})
	}
	return service.persistShippingStrict(progress, progressLeaseToken(progress), func(item *shippingProgress) {
		if detailStatus == "completed" {
			item.DetailStatus = "completed"
		} else {
			item.DetailStatus = "pending"
		}
		item.Notes = serialized
	})
}

func (service *contractService) recordShippingConflict(ctx context.Context, order Object, ordHint, number, reason, actor string) error {
	snapshot := Obj(order["snapshot"])
	frozenSelection, five, customerID, present, err := decodeFrozenShipping(snapshot)
	if err != nil || !present || Str(snapshot["delivery_method"]) == "pickup" {
		return err
	}
	orderID := Str(order["id"])
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	existing, err := readShippingProgressTx(ctx, tx, orderID)
	if err != nil {
		return err
	}
	now := Timestamp()
	if existing != nil {
		nextRevision := existing.Revision + 1
		updateResult, updateErr := tx.ExecContext(ctx, `UPDATE contract_shipping_progress SET status='conflict',reason=?,sticky=1,revision=?,lease_token=NULL,lease_until=NULL,updated_at=? WHERE order_id=? AND revision=?`,
			reason, nextRevision, now, orderID, existing.Revision)
		if updateErr != nil {
			return updateErr
		}
		if count, _ := updateResult.RowsAffected(); count != 1 {
			return errShippingProgressChanged
		}
		if err = tx.Commit(); err != nil {
			return err
		}
		return nil
	}
	instance := service.app.shippingProgressInstance()
	storageOrd := "invalid:" + orderID
	if shippingCanonicalUint(ordHint) {
		var occupied int
		if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_exports WHERE order_id<>? AND (zhibang_id=? OR zhibang_number=?))`, orderID, ordHint, number).Scan(&occupied); err != nil {
			return err
		}
		if occupied == 0 {
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM contract_shipping_progress WHERE order_id<>? AND instance=? AND contract_ord=?)`, orderID, instance, ordHint).Scan(&occupied); err != nil {
				return err
			}
		}
		if occupied == 0 {
			storageOrd = ordHint
		}
	}
	selection := shippingSelection{AddressID: Str(Obj(snapshot["shipping_address"])["address_id"]), AddressVersion: Str(Obj(snapshot["shipping_address"])["address_version"])}
	_ = frozenSelection
	_ = five
	zCustomer := ""
	if customerID > 0 {
		if text, err := shippingFrozenCustomerID(snapshot); err == nil {
			zCustomer = text
		}
	}
	selectionText := jsonText(Object{"address_id": selection.AddressID, "address_version": selection.AddressVersion})
	_, err = tx.ExecContext(ctx, `INSERT INTO contract_shipping_progress(order_id,return_revision,instance,contract_ord,contract_number,customer_id,zhibang_customer_id,selection_json,status,reason,detail_status,attempt,revision,sticky,operator,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,'conflict',?,'pending',0,1,1,?,?,?)`,
		orderID, Int(order["return_revision"]), instance, storageOrd, number, customerID, zCustomer, selectionText, reason, actor, now, now)
	if err != nil {
		return err
	}
	return tx.Commit()
}

func (service *contractService) freezeClaimFromShipping(ctx context.Context, orderID, reason, detail, actor string) error {
	if service.app == nil || service.app.DB == nil {
		return nil
	}
	tx, err := service.app.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	claim, err := readContractClaimTx(ctx, tx, orderID)
	if err != nil {
		return err
	}
	if claim == nil || (claim.Stage == "conflict" && claim.Sticky) {
		return nil
	}
	nextRevision := claim.Revision + 1
	now := Timestamp()
	updateResult, updateErr := tx.ExecContext(ctx, `UPDATE contract_claims SET stage='conflict',sticky=1,conflict_reason=?,conflict_detail=?,inflight_phase='',lease_token=NULL,lease_until_ms=NULL,revision=?,updated_at=? WHERE order_id=? AND revision=?`,
		reason, detail, nextRevision, now, orderID, claim.Revision)
	if updateErr != nil {
		return Fail(503, "合同归属冲突状态未能保存，已停止后续写入与关联，请稍后只读核对")
	}
	if count, _ := updateResult.RowsAffected(); count != 1 {
		return Fail(503, "合同归属冲突状态未能保存，已停止后续写入与关联，请稍后只读核对")
	}
	if err = insertClaimHistoryTx(ctx, tx, orderID, nextRevision, "conflict", reason, claim.ConfirmedOrd, actor); err != nil {
		return Fail(503, "合同归属冲突状态未能保存，已停止后续写入与关联，请稍后只读核对")
	}
	if err = tx.Commit(); err != nil {
		return Fail(503, "合同归属冲突状态未能保存，已停止后续写入与关联，请稍后只读核对")
	}
	return nil
}

func (service *contractService) reconcileShippingReadOnly(ctx context.Context, user Identity, id string, expectedRevision int64) (Object, error) {
	claim, claimErr := readContractClaim(ctx, service.app.DB, id)
	if claimErr != nil {
		return nil, claimErr
	}
	if claim != nil && claim.ProtocolVersion == claimProtocolV2 {
		return nil, Conflict("请通过原合同入口只读核对收货地址")
	}
	order, err := ReadOrder(ctx, service.app.DB, id, user)
	if err != nil {
		return nil, err
	}
	snapshot := Obj(order["snapshot"])
	if Str(snapshot["delivery_method"]) == "pickup" || !snapshotHasShipping(snapshot) {
		return nil, FailCode(409, "no_shipping_progress", "该订单未选择收货地址，无需核对收货地址")
	}
	progress, err := readShippingProgress(ctx, service.app.DB, id)
	if err != nil {
		return nil, err
	}
	if progress == nil {
		if Str(order["zhibang_id"]) == "" || order["zhibang_number"] == nil {
			return nil, FailCode(409, "no_contract", "该订单尚未关联智邦合同，无法核对收货地址")
		}
		return nil, FailCode(409, "no_shipping_progress", "该订单没有已建立的收货地址进度，不会自动初始化补址")
	}
	if progress.Revision != expectedRevision || progress.ReturnRevision != Int(order["return_revision"]) {
		return nil, FailCode(409, "shipping_progress_changed", "收货地址进度已变化，请刷新后重试")
	}
	token := shippingLeaseToken()
	leased, err := acquireShippingLease(ctx, service.app.DB, id, token, shippingLeaseDuration, &expectedRevision)
	if errors.Is(err, errShippingProgressChanged) || errors.Is(err, errShippingProgressBusy) {
		return nil, FailCode(409, "shipping_progress_changed", "收货地址进度已变化，请刷新后重试")
	}
	if err != nil {
		return nil, err
	}
	if leased == nil {
		return nil, FailCode(409, "no_shipping_progress", "该订单未选择收货地址，无需核对收货地址")
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	defer releaseShippingLease(releaseCtx, service.app.DB, id, token, leased.LeaseGeneration)
	progress = leased
	progress.LeaseToken = sql.NullString{String: token, Valid: true}
	progress.LeaseUntil = leased.LeaseUntil
	if shippingSetRejected(progress) {
		return nil, shippingSetRejectedError()
	}
	if !shippingCanonicalUint(progress.ContractOrd) {
		if _, err = service.shippingIdentityPersist(progress, token); err != nil {
			return nil, err
		}
		if err = service.freezeClaimFromShipping(ctx, id, "contract_identity_mismatch", "合同内部标识无效", user.Username); err != nil {
			return nil, err
		}
		return shippingReconcileView(ctx, service, user, order)
	}
	instance, instanceErr := service.app.shippingInstanceID()
	if instanceErr != nil {
		status, reason, sticky := shippingReadFailureState(progress, instanceErr)
		if status == "conflict" && !sticky {
			status, reason, sticky = "pending_verification", "read_failed", false
		}
		if _, err = service.persistShippingStrict(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
		}); err != nil {
			return nil, err
		}
		return nil, FailCode(503, "shipping_read_failed", "暂时无法读取智邦合同收货地址")
	}
	if progress.Instance != instance {
		if _, err = service.shippingIdentityPersist(progress, token); err != nil {
			return nil, err
		}
		if err = service.freezeClaimFromShipping(ctx, id, "contract_identity_mismatch", "智邦实例已变化", user.Username); err != nil {
			return nil, err
		}
		return shippingReconcileView(ctx, service, user, order)
	}
	_, frozen, customerID, present, err := decodeFrozenShipping(snapshot)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, FailCode(409, "no_shipping_progress", "该订单未选择收货地址，无需核对收货地址")
	}
	customerText, err := shippingFrozenCustomerID(snapshot)
	if err != nil {
		return nil, err
	}
	if progress.CustomerID != customerID || progress.ZCustomerID != customerText {
		if _, err = service.shippingIdentityPersist(progress, token); err != nil {
			return nil, err
		}
		if err = service.freezeClaimFromShipping(ctx, id, "contract_identity_mismatch", "收货地址客户与合同进度不一致", user.Username); err != nil {
			return nil, err
		}
		return shippingReconcileView(ctx, service, user, order)
	}
	read, readErr := service.app.shippingClient().contractShipping(ctx, progress.ContractOrd, customerText)
	if readErr != nil {
		if shippingIdentityFailure(readErr) {
			if _, err = service.shippingIdentityPersist(progress, token); err != nil {
				return nil, err
			}
			if err = service.freezeClaimFromShipping(ctx, id, "contract_identity_mismatch", "智邦合同收货地址身份不一致", user.Username); err != nil {
				return nil, err
			}
			return shippingReconcileView(ctx, service, user, order)
		}
		status, reason, sticky := shippingReadFailureState(progress, readErr)
		if status == "pending_verification" {
			sticky = false
		}
		if _, err = service.persistShippingStrict(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
		}); err != nil {
			return nil, err
		}
		if sticky {
			return shippingReconcileView(ctx, service, user, order)
		}
		return nil, shippingReconcileReadError(readErr)
	}
	status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
	if _, err = service.persistShippingStrict(progress, token, func(item *shippingProgress) {
		item.Status, item.Reason, item.LastRead = status, reason, lastRead
		item.Sticky = status == "conflict" && progress.Sticky
	}); err != nil {
		return nil, err
	}
	return shippingReconcileView(ctx, service, user, order)
}

func (service *contractService) recoverAttachedShippingStrict(ctx context.Context, user Identity, id string) error {
	order, err := ReadOrder(ctx, service.app.DB, id, user)
	if err != nil {
		return err
	}
	snapshot := Obj(order["snapshot"])
	if Str(snapshot["delivery_method"]) == "pickup" || !snapshotHasShipping(snapshot) {
		return nil
	}
	progress, _ := order["shipping_progress"].(*shippingProgress)
	if progress == nil || progress.Status != "pending_verification" {
		return nil
	}
	leased, release, err := service.acquireShippingLeaseWait(ctx, id, false)
	if err != nil {
		return err
	}
	if leased == nil {
		return nil
	}
	defer release()
	token := progressLeaseToken(leased)
	if token == "" {
		return nil
	}
	order, err = ReadOrder(ctx, service.app.DB, id, user)
	if err != nil {
		return err
	}
	progress, _ = order["shipping_progress"].(*shippingProgress)
	if progress == nil || progress.Status != "pending_verification" {
		return nil
	}
	progress.LeaseToken = sql.NullString{String: token, Valid: true}
	updated, err := service.finalizeShippingAddressStrict(ctx, user, nil, snapshot, progress.ContractOrd, progress)
	if err != nil {
		return err
	}
	if updated != nil && updated.Status == "conflict" && updated.Reason == "contract_identity_mismatch" {
		if err = service.freezeClaimFromShipping(ctx, id, "contract_identity_mismatch", "已关联合同收货地址身份不一致", user.Username); err != nil {
			return err
		}
		return claimConflictError(&contractClaim{ConflictReason: "contract_identity_mismatch"})
	}
	return nil
}
