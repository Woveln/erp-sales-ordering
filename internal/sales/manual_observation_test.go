package sales

import (
	"database/sql"
	"testing"
	"time"
)

func TestManualShippingUpgrade(t *testing.T) {
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err = migrate(db, 30); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"ready", "pending", "verified", "conflict"} {
		if _, err = db.Exec(`INSERT INTO manual_shipping_attempts(confirmation_id,order_id,operator,target_digest,state) VALUES(?,?,'owner','digest',?)`, state, state, state); err != nil {
			t.Fatal(err)
		}
	}
	if err = migrate(db, 31); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE manual_shipping_attempts SET conflicted=1 WHERE state='verified'; INSERT INTO manual_shipping_attempts(confirmation_id,order_id,operator,target_digest,state,conflicted,verified_digest) VALUES('ambiguous','ambiguous','owner','binding','ready',1,'digest')`); err != nil {
		t.Fatal(err)
	}
	if err = migrate(db, 33); err != nil {
		t.Fatal(err)
	}
	app := App{DB: db}
	for id, want := range map[string]string{"ready": "", "pending": "pending_verification", "verified": "drifted", "conflict": "conflict", "ambiguous": "conflict"} {
		var status sql.NullString
		if err = db.QueryRow(`SELECT `+manualStatusSQL+` FROM (SELECT ? AS id) o`, id).Scan(&status); err != nil || status.String != want {
			t.Fatalf("%s: %v %v", id, status, err)
		}
		row, err := app.manualAttempt(t.Context(), id)
		if err != nil || row.rev != 0 || row.verified.Valid != (id == "verified" || id == "ambiguous") {
			t.Fatalf("invalid migration %s: %v", id, err)
		}
		wantRequestID := ""
		if id == "pending" {
			wantRequestID = id
		}
		if row.requestID != wantRequestID {
			t.Fatalf("%s request_id=%q, want %q", id, row.requestID, wantRequestID)
		}
	}
}

func TestManualShippingReverseOrder(t *testing.T) {
	env := newShippingTestEnv(t)
	env.ship.isolatedWriteProof = nil
	env.bridge.manualWrite = true
	owner := shippingOwner()
	prepared, err := env.preparedInput(owner, shippingOrderInput(nil, "delivery"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = env.app.createOrder(t.Context(), owner, prepared, true); err != nil {
		t.Fatal(err)
	}
	id := prepared.RequestID
	call := func(input *manualShippingInput) (Object, error) {
		view := Object{}
		err := env.contract.updateAttachedShipping(t.Context(), owner, id, input, false, view)
		return view, err
	}
	read := func() Object {
		t.Helper()
		view, err := call(nil)
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	delayList := false
	late := func() func() {
		started, release := make(chan struct{}), make(chan struct{})
		done := make(chan error, 1)
		env.bridge.mu.Lock()
		pause := func() { close(started); <-release }
		if delayList {
			env.bridge.afterList = pause
		} else {
			env.bridge.afterGet = pause
		}
		env.bridge.mu.Unlock()
		go func() {
			view, err := call(nil)
			if len(view) != 0 {
				err = nil
			}
			done <- err
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("no delayed GET")
		}
		env.bridge.mu.Lock()
		env.bridge.afterGet = nil
		env.bridge.afterList = nil
		env.bridge.mu.Unlock()
		return func() {
			close(release)
			err := <-done
			if api, ok := err.(*APIError); !ok || api.Status != 409 {
				t.Fatalf("late read: %v", err)
			}
		}
	}
	status := func(want string) {
		t.Helper()
		if got, _ := shippingOrderStatus(shippingViewOf(t, env, owner, id)); got != want {
			row, rowErr := env.app.manualAttempt(t.Context(), id)
			current, readErr := env.ship.contractShippingRaw(t.Context(), "48", "7")
			input := []any{"48", "7", current.Fields.object()}
			t.Fatalf("%s != %s: attempt=%+v attemptErr=%v readErr=%v null=%t fields=%s digestInput=%s digest=%s", got, want, row, rowErr, readErr, current.Null, canonicalMarshalString(current.Fields.object()), canonicalMarshalString(input), storeHash(input))
		}
	}
	entry := shippingAddressFixture()
	request := func(view Object) *manualShippingInput {
		existing := view["has_existing"] == true
		return &manualShippingInput{Confirmation: Str(view["confirmation_id"]), Revision: Str(view["address_revision"]), Replace: &existing, AddressID: entry.AddressID, AddressVersion: entry.AddressVersion, ContractVersion: Str(view["contract_version"])}
	}
	other := shippingBridgeState{Present: true, Fields: shippingFiveFields{Address: shippingText("C")}}
	target := shippingBridgeState{Present: true, Fields: shippingFieldsOf(entry)}
	env.bridge.setState(other)
	release := late()
	first := read()
	release()
	delayList = true
	release = late()
	second := read()
	release()
	delayList = false
	if _, err = call(request(first)); err == nil {
		t.Fatal("old token accepted")
	}
	release = late()
	_, err = call(request(second))
	release()
	if err != nil {
		t.Fatal(err)
	}
	status("verified")
	env = env.restart()
	status("verified")
	release = late()
	env.bridge.setState(other)
	read()
	release()
	status("conflict")
	release = late()
	env.bridge.setState(target)
	read()
	release()
	status("verified")
	env.bridge.setState(shippingBridgeState{Present: true, Fields: shippingFiveFields{Address: shippingText("别的地址")}})
	read()
	status("conflict")
	env.bridge.setState(target)
	read()
	status("verified")
	for _, field := range []string{"contract", "revision", "replace", "version"} {
		input := request(read())
		switch field {
		case "contract":
			input.ContractVersion += "x"
		case "revision":
			input.Revision += "x"
		case "replace":
			*input.Replace = false
		case "version":
			input.AddressVersion += "x"
		}
		if _, err = call(input); err == nil {
			t.Fatal(field)
		}
		read()
		status("conflict")
		if _, err = call(request(read())); err != nil {
			t.Fatal(err)
		}
		status("verified")
	}
	env.bridge.setState(other)
	input := request(read())
	release = late()
	env.bridge.setFail(&shippingPutFail{Status: 504, Code: "upstream_timeout"})
	_, err = call(input)
	release()
	if err == nil {
		t.Fatal("expected timeout")
	}
	status("pending_verification")
	env.bridge.setState(target)
	read()
	status("verified")
	env.bridge.mu.Lock()
	env.bridge.manualWrite = false
	env.bridge.mu.Unlock()
	release = late()
	read()
	release()
	status("verified")
	_, _, _, puts, saves := env.bridge.counts()
	approvals, rebates := shippingContractEvents(t, env, id)
	if puts != 0 || saves != 1 || approvals != 1 || rebates != 1 || len(shippingCatalogAdds(env)) != 1 {
		t.Fatalf("puts=%d saves=%d approvals=%d rebates=%d", puts, saves, approvals, rebates)
	}
}
