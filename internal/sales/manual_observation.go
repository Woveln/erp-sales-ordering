package sales

import (
	"context"
	"database/sql"
	"errors"
	"hash/crc32"
	"sync"
)

var shippingWriters [256]sync.Mutex

type manualAttempt struct {
	confirmation, operator, target, state string
	requestID                             string
	verified                              sql.NullString
	conflict, drift                       bool
	rev                                   int64
}

func manualWriter(id string) *sync.Mutex {
	return &shippingWriters[crc32.ChecksumIEEE([]byte(id))%256]
}

func staleObservation() error {
	return FailCode(409, "shipping_observation_changed", "收货地址状态已更新，请重新读取")
}

func (app *App) manualAttempt(ctx context.Context, id string) (manualAttempt, error) {
	var row manualAttempt
	err := app.DB.QueryRowContext(ctx, `SELECT confirmation_id,operator,target_digest,state,verified_digest,conflicted,drifted,rev,request_id FROM manual_shipping_attempts WHERE order_id=?`, id).Scan(&row.confirmation, &row.operator, &row.target, &row.state, &row.verified, &row.conflict, &row.drift, &row.rev, &row.requestID)
	if errors.Is(err, sql.ErrNoRows) {
		return manualAttempt{}, nil
	}
	return row, err
}

func (app *App) advanceManual(ctx context.Context, id string, old, next manualAttempt) error {
	var result sql.Result
	var err error
	if old.state == "" {
		if next.state == "" {
			actual, err := app.manualAttempt(ctx, id)
			if err != nil {
				return err
			}
			if actual != old {
				return staleObservation()
			}
			return nil
		}
		result, err = app.DB.ExecContext(ctx, `INSERT INTO manual_shipping_attempts(order_id,confirmation_id,operator,target_digest,state,verified_digest,conflicted,drifted,rev,request_id) VALUES(?,?,?,?,?,?,?,?,1,?) ON CONFLICT(order_id) DO NOTHING`, id, next.confirmation, next.operator, next.target, next.state, next.verified, next.conflict, next.drift, next.requestID)
	} else {
		result, err = app.DB.ExecContext(ctx, `UPDATE manual_shipping_attempts SET confirmation_id=?,operator=?,target_digest=?,state=?,verified_digest=?,conflicted=?,drifted=?,rev=rev+1,created_at=CURRENT_TIMESTAMP,request_id=? WHERE order_id=? AND rev=? AND confirmation_id=? AND state=? AND target_digest=? AND operator=?`, next.confirmation, next.operator, next.target, next.state, next.verified, next.conflict, next.drift, next.requestID, id, old.rev, old.confirmation, old.state, old.target, old.operator)
	}
	if err != nil {
		return err
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return staleObservation()
	}
	return nil
}

func (row manualAttempt) confirmed() manualAttempt {
	row.state, row.conflict, row.drift = "verified", false, false
	row.verified = sql.NullString{String: row.target, Valid: true}
	return row
}
