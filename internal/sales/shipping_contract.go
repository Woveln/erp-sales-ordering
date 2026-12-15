package sales

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"time"
)

var (
	shippingLeaseDuration = 30 * time.Second
	shippingLeaseWait     = 8 * time.Second
)

func canonicalShippingOrdinal(raw string) (string, error) {
	if !shippingCanonicalUint(raw) {
		return "", errors.New("invalid shipping contract ordinal")
	}
	return raw, nil
}

func shippingFieldsOf(entry shippingAddressEntry) shippingFiveFields {
	return shippingFiveFields{Recipient: entry.Recipient, Mobile: entry.Mobile, Phone: entry.Phone, Address: entry.Address, PostalCode: entry.PostalCode}
}

func shippingCapabilityError(err error) *APIError {
	var failure *shippingBridgeError
	if errors.As(err, &failure) {
		switch failure.Kind {
		case "timeout":
			return FailCode(503, "shipping_address_unavailable", "暂时无法确认收货地址服务能力，请稍后重试或留空提交")
		case "unavailable":
			return FailCode(503, "shipping_address_unavailable", "收货地址服务暂不可用或尚未启用")
		}
	}
	return FailCode(503, "shipping_address_unavailable", "暂时无法确认收货地址服务能力，请稍后重试或留空提交")
}

func (service *contractService) revalidateShippingBeforeAdd(ctx context.Context, snapshot Object) error {
	_, frozen, _, present, err := decodeFrozenShipping(snapshot)
	if err != nil {
		return err
	}
	if !present {
		return nil
	}
	customerID, err := shippingFrozenCustomerID(snapshot)
	if err != nil {
		return err
	}
	client := service.app.shippingClient()
	caps, err := client.capabilities(ctx)
	if err != nil {
		return shippingCapabilityError(err)
	}
	if !caps.ReadEnabled {
		return FailCode(503, "shipping_address_unavailable", "收货地址服务暂不可用或尚未启用")
	}
	if !caps.WriteEnabled {
		return FailCode(503, "shipping_write_unavailable", "当前未启用收货地址自动设址，请清除收货地址并留空提交，或在智邦合同修改中补录")
	}
	addresses, err := client.addressesRaw(ctx, customerID)
	if err != nil {
		return service.app.shippingAPIError(err, "暂时无法读取客户收货地址")
	}
	selectedID := Str(Obj(snapshot["shipping_address"])["address_id"])
	selectedVersion := Str(Obj(snapshot["shipping_address"])["address_version"])
	matches := []shippingAddressEntry{}
	for _, entry := range addresses {
		if entry.AddressID == selectedID {
			matches = append(matches, entry)
		}
	}
	if len(matches) != 1 || matches[0].AddressVersion != selectedVersion || !shippingFiveEqual(shippingFieldsOf(matches[0]), frozen) {
		return FailCode(409, "address_changed", "收货地址已变化，请重新确认或清除收货地址")
	}
	return nil
}

func (service *contractService) acquireShippingLeaseWait(ctx context.Context, orderID string, stopOnAttached bool) (*shippingProgress, func(), error) {
	token := shippingLeaseToken()
	deadline := time.Now().Add(shippingLeaseWait)
	release := func() {
		releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer cancel()
		releaseShippingLease(releaseCtx, service.app.DB, orderID, token)
	}
	attached := func() (bool, error) {
		var value sql.NullString
		err := service.app.DB.QueryRowContext(ctx, "SELECT zhibang_id FROM contract_exports WHERE order_id=?", orderID).Scan(&value)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		return value.Valid && value.String != "", nil
	}
	for {
		if stopOnAttached {
			if done, err := attached(); err != nil {
				return nil, nil, err
			} else if done {
				return nil, func() {}, nil
			}
		}
		progress, err := acquireShippingLease(ctx, service.app.DB, orderID, token, shippingLeaseDuration, nil)
		if err == nil {
			if progress == nil {
				return nil, func() {}, nil
			}
			if stopOnAttached {
				if done, checkErr := attached(); checkErr != nil {
					release()
					return nil, nil, checkErr
				} else if done {
					release()
					return nil, func() {}, nil
				}
			}
			return progress, release, nil
		}
		if !errors.Is(err, errShippingProgressBusy) {
			return nil, nil, err
		}
		if time.Now().After(deadline) {
			return nil, nil, Conflict("收货地址正在核对，请稍后刷新订单查看结果")
		}
		timer := time.NewTimer(60 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func (service *contractService) persistShipping(progress *shippingProgress, leaseToken string, mutate func(*shippingProgress)) *shippingProgress {
	if progress == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	updated, err := updateShippingProgress(ctx, service.app.DB, progress.OrderID, leaseToken, mutate)
	if err != nil {
		return progress
	}
	return updated
}

func shippingWriteFailureState(err error) (status, reason string, sticky bool) {
	var failure *shippingBridgeError
	if !errors.As(err, &failure) {
		return "pending_verification", "set_unknown", false
	}
	switch failure.Code {
	case "address_changed":
		return "conflict", "address_changed", true
	case "address_conflict":
		return "conflict", "contract_modified", true
	case "customer_mismatch", "contract_identity_mismatch":
		return "conflict", "contract_identity_mismatch", true
	case "state_conflict":
		return "conflict", "contract_locked", true
	case "incomplete_snapshot":
		if failure.Shape {
			return "pending_verification", "set_unknown", false
		}
		return "conflict", "incomplete_snapshot", true
	case "upstream_rejected", "upstream_duplicate", "upstream_uncertain", "upstream_timeout":
		return "pending_verification", "set_unknown", false
	case "readback_mismatch":
		return "pending_verification", "content_mismatch", false
	case "upstream_error", "config_error", "shipping_write_unavailable", "shipping_address_unavailable", "not_found", "invalid", "bad_request":
		return "pending_verification", "set_failed", false
	}
	if failure.Shape {
		return "pending_verification", "set_unknown", false
	}
	switch failure.Kind {
	case "changed":
		return "conflict", "address_changed", true
	case "conflict":
		return "conflict", "contract_modified", true
	case "timeout", "attempted":
		return "pending_verification", "set_unknown", false
	case "unavailable", "rejected":
		return "pending_verification", "set_failed", false
	case "incomplete":
		return "pending_verification", "set_unknown", false
	}
	return "pending_verification", "set_unknown", false
}

func shippingReadFailureState(progress *shippingProgress, err error) (status, reason string, sticky bool) {
	var failure *shippingBridgeError
	if errors.As(err, &failure) && failure.Shape {
		if failure.Code == "contract_identity_mismatch" || failure.Code == "customer_mismatch" {
			return "conflict", "contract_identity_mismatch", true
		}
	}
	if progress != nil && progress.Status == "conflict" {
		return "conflict", progress.Reason, progress.Sticky
	}
	if errors.As(err, &failure) && failure.Shape && failure.Code == "incomplete_snapshot" {
		return "pending_verification", "incomplete_snapshot", false
	}
	return "pending_verification", "read_failed", false
}

func shippingReadMatches(frozen shippingFiveFields, read contractShippingRead) bool {
	return !read.Null && shippingFiveEqual(frozen, read.Fields)
}

func applyShippingReadOutcome(progress *shippingProgress, frozen shippingFiveFields, read contractShippingRead) (status, reason string, lastRead Object) {
	sticky := progress != nil && progress.Status == "conflict" && progress.Sticky
	priorConflict := progress != nil && progress.Status == "conflict"
	conflictReason := func() string {
		if progress != nil && progress.Reason != "" {
			return progress.Reason
		}
		return "content_mismatch"
	}
	if read.Null {
		if sticky {
			return "conflict", progress.Reason, nil
		}
		if priorConflict {
			return "conflict", conflictReason(), nil
		}
		if progress != nil && progress.Status == "verified" {
			return "conflict", "contract_modified", nil
		}
		if progress != nil && progress.Attempt > 0 {
			return "pending_verification", "set_unknown", nil
		}
		return "pending_verification", "not_set", nil
	}
	lastRead = read.Fields.object()
	if shippingReadMatches(frozen, read) {
		if sticky {
			return "conflict", progress.Reason, lastRead
		}
		return "verified", "verified", lastRead
	}
	if sticky {
		return "conflict", progress.Reason, lastRead
	}
	if priorConflict {
		return "conflict", conflictReason(), lastRead
	}
	if progress != nil && progress.Status == "verified" {
		return "conflict", "contract_modified", lastRead
	}
	return "conflict", "content_mismatch", lastRead
}

func (service *contractService) syncShippingAddress(ctx context.Context, user Identity, snapshot Object, ord string, progress *shippingProgress, allowWrite bool) *shippingProgress {
	if progress == nil {
		return nil
	}
	if progress.Status == "verified" || progress.Status == "conflict" {
		return progress
	}
	selection, frozen, _, present, err := decodeFrozenShipping(snapshot)
	if err != nil || !present {
		return progress
	}
	customerID, err := shippingFrozenCustomerID(snapshot)
	if err != nil {
		return progress
	}
	leaseToken := ""
	if progress.LeaseToken.Valid {
		leaseToken = progress.LeaseToken.String
	}
	if !shippingCanonicalUint(ord) {
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
	}
	instance, err := service.app.shippingInstanceID()
	if err != nil {
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "pending_verification", "set_failed", false
		})
	}
	if progress.Instance != instance {
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
	}
	client := service.app.shippingClient()
	read, err := client.contractShipping(ctx, ord, customerID)
	if err != nil {
		status, reason, sticky := shippingReadFailureState(progress, err)
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
			if status == "pending_verification" {
				item.Sticky = false
			}
		})
	}
	if shippingReadMatches(frozen, read) {
		status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.LastRead = status, reason, lastRead
			item.Sticky = status == "conflict" && progress.Sticky
		})
	}
	if !read.Null || progress.Attempt > 0 || !allowWrite || progress.Status != "pending_verification" || progress.Sticky {
		status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.LastRead = status, reason, lastRead
			item.Sticky = status == "conflict" && progress.Sticky
		})
	}
	var updated *shippingProgress
	var beforeSendErr error
	read, err = client.setContractShipping(ctx, ord, customerID, selection, func() error {
		sent := service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Attempt++
			item.Status, item.Reason, item.LastRead = "pending_verification", "set_in_progress", nil
			item.Operator = sql.NullString{String: user.Username, Valid: true}
			item.Sticky = false
		})
		if sent == nil || sent == progress || sent.Reason != "set_in_progress" || sent.Attempt != progress.Attempt+1 {
			beforeSendErr = errShippingProgressChanged
			return beforeSendErr
		}
		updated = sent
		return nil
	})
	if err != nil {
		if beforeSendErr != nil {
			return progress
		}
		base := progress
		if updated != nil {
			base = updated
		}
		status, reason, sticky := shippingWriteFailureState(err)
		return service.persistShipping(base, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
		})
	}
	if updated == nil {
		updated = progress
	}
	status, reason, lastRead := applyShippingReadOutcome(updated, frozen, read)
	return service.persistShipping(updated, leaseToken, func(item *shippingProgress) {
		item.Status, item.Reason, item.LastRead = status, reason, lastRead
		item.Sticky = false
	})
}

func (service *contractService) persistShippingDetail(progress *shippingProgress, notes []contractNote) *shippingProgress {
	if progress == nil {
		return nil
	}
	leaseToken := ""
	if progress.LeaseToken.Valid {
		leaseToken = progress.LeaseToken.String
	}
	serialized := make([]shippingNote, 0, len(notes))
	for _, note := range notes {
		serialized = append(serialized, shippingNote{Kind: note.kind, Text: note.text})
	}
	return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
		item.DetailStatus = "completed"
		item.Notes = serialized
	})
}

func shippingContractNotes(notes []shippingNote) []contractNote {
	result := make([]contractNote, 0, len(notes))
	for _, note := range notes {
		result = append(result, contractNote{kind: note.Kind, text: note.Text})
	}
	return result
}

func (service *contractService) recheckShippingAfterPatch(ctx context.Context, snapshot Object, ord string, progress *shippingProgress) *shippingProgress {
	if progress == nil {
		return nil
	}
	_, frozen, _, present, err := decodeFrozenShipping(snapshot)
	if err != nil || !present {
		return progress
	}
	customerID, err := shippingFrozenCustomerID(snapshot)
	if err != nil {
		return progress
	}
	leaseToken := ""
	if progress.LeaseToken.Valid {
		leaseToken = progress.LeaseToken.String
	}
	if !shippingCanonicalUint(ord) {
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
	}
	instance, err := service.app.shippingInstanceID()
	if err != nil {
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			if !item.Sticky {
				item.Status, item.Reason, item.Sticky = "pending_verification", "read_failed", false
			}
		})
	}
	if progress.Instance != instance {
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
	}
	read, err := service.app.shippingClient().contractShipping(ctx, ord, customerID)
	if err != nil {
		status, reason, sticky := shippingReadFailureState(progress, err)
		return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
			if status == "pending_verification" {
				item.Sticky = false
			}
		})
	}
	status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
	return service.persistShipping(progress, leaseToken, func(item *shippingProgress) {
		item.Status, item.Reason, item.LastRead = status, reason, lastRead
		item.Sticky = status == "conflict" && progress.Sticky
	})
}

func shippingReconcileView(ctx context.Context, service *contractService, user Identity, order Object) (Object, error) {
	current, err := ReadOrder(ctx, service.app.DB, Str(order["id"]), user)
	if err != nil {
		return nil, err
	}
	return VisibleOrder(current, user)
}

func writeShippingReconcile(writer http.ResponseWriter, ctx context.Context, service *contractService, user Identity, order Object) error {
	view, err := shippingReconcileView(ctx, service, user, order)
	if err != nil {
		return err
	}
	return JSON(writer, 200, view)
}

func strictCustomerPathID(req *http.Request) (int64, string, error) {
	raw := req.PathValue("customer_id")
	if raw == "" {
		return 0, "", FailCode(400, "bad_request", "客户编号无效")
	}
	for index := 0; index < len(raw); index++ {
		if raw[index] < '0' || raw[index] > '9' {
			return 0, "", FailCode(400, "bad_request", "客户编号无效")
		}
	}
	if raw == "0" {
		return 0, "", FailCode(422, "invalid", "客户编号无效")
	}
	if len(raw) > 1 && raw[0] == '0' {
		return 0, "", FailCode(400, "bad_request", "客户编号须为规范十进制正整数")
	}
	parsed, err := strconv.ParseUint(raw, 10, 64)
	if err != nil || parsed > 9007199254740991 {
		return 0, "", FailCode(422, "invalid", "客户编号超出可安全处理范围")
	}
	id := int64(parsed)
	return id, raw, nil
}

func shippingListError(err error) *APIError {
	var failure *shippingBridgeError
	if errors.As(err, &failure) {
		if failure.Code == "config_error" {
			return FailCode(503, "config_error", "收货地址服务配置不可用或功能尚未启用")
		}
		switch failure.Kind {
		case "timeout":
			return FailCode(504, "shipping_read_failed", "暂时无法读取客户收货地址")
		case "unavailable":
			return FailCode(503, "shipping_address_unavailable", "收货地址服务暂不可用或尚未启用")
		}
		if failure.Code == "not_found" {
			return Missing("客户不存在")
		}
		if failure.Code == "customer_mismatch" {
			return FailCode(502, "customer_mismatch", "收货地址列表与所选客户不一致，请重新选择客户")
		}
	}
	return FailCode(502, "shipping_read_failed", "暂时无法读取客户收货地址")
}

func (service *catalogService) shippingAddresses(writer http.ResponseWriter, req *http.Request, user Identity) error {
	writer.Header().Set("Cache-Control", "no-store")
	customerID, rawCustomerID, err := strictCustomerPathID(req)
	if err != nil {
		return err
	}
	if err := user.CheckCustomer(customerID); err != nil {
		return err
	}
	ctx := req.Context()
	client := service.app.shippingClient()
	caps, err := client.capabilities(ctx)
	if err != nil {
		return shippingListError(err)
	}
	if !caps.ReadEnabled {
		return FailCode(503, "shipping_address_unavailable", "收货地址服务暂不可用或尚未启用")
	}
	addresses, err := client.addressesRaw(ctx, rawCustomerID)
	if err != nil {
		return shippingListError(err)
	}
	if addresses == nil {
		addresses = []shippingAddressEntry{}
	}
	return JSON(writer, 200, Object{"ok": true, "customer_id": customerID, "addresses": addresses, "shipping_write_enabled": caps.ReadEnabled && caps.WriteEnabled})
}

func shippingReconcileReadError(err error) *APIError {
	var failure *shippingBridgeError
	if errors.As(err, &failure) {
		if failure.Code == "config_error" {
			return FailCode(503, "config_error", "当前暂不能自动核对智邦合同收货地址（功能未启用或配置不可用）")
		}
		if failure.Code == "not_found" {
			return FailCode(404, "not_found", "智邦合同不存在或当前不可见")
		}
		if failure.Kind == "timeout" {
			return FailCode(504, "shipping_read_failed", "暂时无法读取智邦合同收货地址")
		}
		if failure.Kind == "unavailable" {
			return FailCode(503, "shipping_read_failed", "暂时无法读取智邦合同收货地址")
		}
	}
	return FailCode(502, "shipping_read_failed", "暂时无法读取智邦合同收货地址")
}

func (service *contractService) reconcileShipping(writer http.ResponseWriter, req *http.Request, user Identity) error {
	if err := Permitted(user.Staff()); err != nil {
		return err
	}
	var input struct {
		ExpectedRevision *int64 `json:"expected_revision"`
	}
	if err := Body(req, &input); err != nil {
		return err
	}
	if input.ExpectedRevision == nil || *input.ExpectedRevision < 0 {
		return Bad("收货地址进度版本无效")
	}
	ctx := req.Context()
	id := req.PathValue("id")
	order, err := ReadOrder(ctx, service.app.DB, id, user)
	if err != nil {
		return err
	}
	if !user.Finance() && order["created_by"] != user.Username {
		return Permitted(false)
	}
	snapshot := Obj(order["snapshot"])
	if Str(snapshot["delivery_method"]) == "pickup" || !snapshotHasShipping(snapshot) {
		return FailCode(409, "no_shipping_progress", "该订单未选择收货地址，无需核对收货地址")
	}
	progress, err := readShippingProgress(ctx, service.app.DB, id)
	if err != nil {
		return err
	}
	instance, instanceErr := service.app.shippingInstanceID()
	if progress == nil {
		if Str(order["zhibang_id"]) == "" || order["zhibang_number"] == nil {
			return FailCode(409, "no_contract", "该订单尚未关联智邦合同，无法核对收货地址")
		}
		return FailCode(409, "no_shipping_progress", "该订单没有已建立的收货地址进度，不会自动初始化补址")
	}
	if progress.Revision != *input.ExpectedRevision || progress.ReturnRevision != Int(order["return_revision"]) {
		return FailCode(409, "shipping_progress_changed", "收货地址进度已变化，请刷新后重试")
	}
	token := shippingLeaseToken()
	leased, err := acquireShippingLease(ctx, service.app.DB, id, token, shippingLeaseDuration, input.ExpectedRevision)
	if errors.Is(err, errShippingProgressChanged) || errors.Is(err, errShippingProgressBusy) {
		return FailCode(409, "shipping_progress_changed", "收货地址进度已变化，请刷新后重试")
	}
	if err != nil {
		return err
	}
	if leased == nil {
		return FailCode(409, "no_shipping_progress", "该订单未选择收货地址，无需核对收货地址")
	}
	releaseCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	defer releaseShippingLease(releaseCtx, service.app.DB, id, token)
	if progress, err = readShippingProgress(ctx, service.app.DB, id); err != nil || progress == nil {
		if err == nil {
			return FailCode(409, "no_shipping_progress", "该订单未选择收货地址，无需核对收货地址")
		}
		return err
	}
	progress.LeaseToken = sql.NullString{String: token, Valid: true}
	if !shippingCanonicalUint(progress.ContractOrd) {
		progress = service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
		return writeShippingReconcile(writer, ctx, service, user, order)
	}
	if instanceErr != nil {
		status, reason, sticky := shippingReadFailureState(progress, instanceErr)
		if status == "conflict" && !sticky {
			status, reason, sticky = "pending_verification", "read_failed", false
		}
		progress = service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
		})
		return FailCode(503, "shipping_read_failed", "暂时无法读取智邦合同收货地址")
	}
	if progress.Instance != instance {
		progress = service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
		return writeShippingReconcile(writer, ctx, service, user, order)
	}
	_, frozen, customerID, present, err := decodeFrozenShipping(snapshot)
	if err != nil {
		return err
	}
	if !present {
		return FailCode(409, "no_shipping_progress", "该订单未选择收货地址，无需核对收货地址")
	}
	customerText, err := shippingFrozenCustomerID(snapshot)
	if err != nil {
		return err
	}
	if progress.CustomerID != customerID || progress.ZCustomerID != customerText {
		progress = service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
		return writeShippingReconcile(writer, ctx, service, user, order)
	}
	read, readErr := service.app.shippingClient().contractShipping(ctx, progress.ContractOrd, customerText)
	if readErr != nil {
		status, reason, sticky := shippingReadFailureState(progress, readErr)
		progress = service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
			if status == "pending_verification" {
				item.Sticky = false
			}
		})
		if sticky {
			return writeShippingReconcile(writer, ctx, service, user, order)
		}
		return shippingReconcileReadError(readErr)
	}
	status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
	progress = service.persistShipping(progress, token, func(item *shippingProgress) {
		item.Status, item.Reason, item.LastRead = status, reason, lastRead
		item.Sticky = status == "conflict" && progress.Sticky
	})
	return writeShippingReconcile(writer, ctx, service, user, order)
}

// recoverAttachedShipping only reads an existing contract after a crash or
// interrupted address stage. It never creates a contract, never writes the
// address, and never initializes progress for legacy orders.
func (service *contractService) recoverAttachedShipping(ctx context.Context, user Identity, id string) {
	order, err := ReadOrder(ctx, service.app.DB, id, user)
	if err != nil {
		return
	}
	snapshot := Obj(order["snapshot"])
	if Str(snapshot["delivery_method"]) == "pickup" || !snapshotHasShipping(snapshot) {
		return
	}
	progress, _ := order["shipping_progress"].(*shippingProgress)
	if progress == nil || progress.Status != "pending_verification" {
		return
	}
	leased, release, err := service.acquireShippingLeaseWait(ctx, id, false)
	if err != nil || leased == nil {
		return
	}
	defer release()
	token := ""
	if leased.LeaseToken.Valid {
		token = leased.LeaseToken.String
	}
	order, err = ReadOrder(ctx, service.app.DB, id, user)
	if err != nil {
		return
	}
	progress, _ = order["shipping_progress"].(*shippingProgress)
	if progress == nil || progress.Status != "pending_verification" || token == "" {
		return
	}
	progress.LeaseToken = sql.NullString{String: token, Valid: true}
	if !shippingCanonicalUint(progress.ContractOrd) {
		service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
		return
	}
	instance, instanceErr := service.app.shippingInstanceID()
	if instanceErr != nil {
		status, reason, sticky := shippingReadFailureState(progress, instanceErr)
		service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
			if status == "pending_verification" {
				item.Sticky = false
			}
		})
		return
	}
	if progress.Instance != instance {
		service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
		return
	}
	_, frozen, customerID, present, err := decodeFrozenShipping(snapshot)
	if err != nil || !present {
		return
	}
	customerText, err := shippingFrozenCustomerID(snapshot)
	if err != nil {
		return
	}
	if progress.CustomerID != customerID || progress.ZCustomerID != customerText {
		service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = "conflict", "contract_identity_mismatch", true
		})
		return
	}
	read, readErr := service.app.shippingClient().contractShipping(ctx, progress.ContractOrd, customerText)
	if readErr != nil {
		status, reason, sticky := shippingReadFailureState(progress, readErr)
		service.persistShipping(progress, token, func(item *shippingProgress) {
			item.Status, item.Reason, item.Sticky = status, reason, sticky
			if status == "pending_verification" {
				item.Sticky = false
			}
		})
		return
	}
	status, reason, lastRead := applyShippingReadOutcome(progress, frozen, read)
	service.persistShipping(progress, token, func(item *shippingProgress) {
		item.Status, item.Reason, item.LastRead = status, reason, lastRead
		item.Sticky = status == "conflict" && progress.Sticky
	})
}
