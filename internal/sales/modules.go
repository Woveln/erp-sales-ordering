package sales

import (
	"context"
	"database/sql"
	"math/big"
	"sync"
	"time"
)

type Auth struct {
	mu       sync.Mutex
	sessions map[string]session
	attempts []time.Time
	hash     string
	secure   bool
}
type session struct {
	user    Identity
	expires time.Time
}

type CatalogService interface {
	Login(ctx context.Context, username, password string) (string, error)
	Customer(ctx context.Context, id int64, fresh bool) (Object, error)
	Products(ctx context.Context, customerID int64, ids []int64, fresh bool) ([]Object, error)
	UnitScheme(ctx context.Context, customerID, productID, unitID int64) (Object, error)
	BusinessTypes(ctx context.Context, refresh bool) Object
	Logistics(ctx context.Context, refresh bool) Object
	Bridge(ctx context.Context, method, path, token string, body Object) (Object, error)
}

type ContractService interface {
	BusinessTypes() (normal, gift string)
	FillBase(ctx context.Context, products map[int64]Object, lines []Object) error
	AttachDetail(snapshot Object)
	Validate(ctx context.Context, snapshot Object, remark string) error
	Submit(ctx context.Context, user Identity, id string, approveRevision *int64) (Object, error)
}

type PolicyRef struct {
	ProductID, UnitID, Quantity int64
	Eligible                    bool
	MainQuantity                *big.Rat
}
type RebateHit struct {
	RateBPS              int64
	PerUnitCents, UnitID *int64
	Source               string
}
type GiftSplit struct {
	Quantity     int64  `json:"quantity"`
	BusinessType string `json:"business_type"`
}
type GiftHit struct {
	RuleID, BuyQuantity, GiftProductID, GiftQuantity int64
	Label, Source                                    string
	Repeat                                           bool
	MaxUses, GiftUnitID                              *int64
	Split                                            []GiftSplit
	Uses                                             int64
}
type Policies struct {
	FallbackBPS          int64
	Rebates              []map[int64]RebateHit
	Gifts                [][]GiftHit
	RebateNames, Remarks map[int64]string
	Freight              map[freightUnit]int64
}
type PolicyService interface {
	Resolve(ctx context.Context, tx *sql.Tx, customerID int64, category string, refs []PolicyRef, day string) (Policies, error)
	RecordFreight(ctx context.Context, tx *sql.Tx, orderID string, customerID int64, snapshot Object, actor string) error
}
