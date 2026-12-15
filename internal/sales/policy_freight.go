package sales

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
)

func policyUpsertFreight(ctx context.Context, db policyDB, customerID, productID, unitCents int64) error {
	if !ValidID(customerID) || !ValidID(productID) {
		return Bad("请选择有效的智邦客户和商品")
	}
	if !policyCents(unitCents) {
		return Bad("每单位运费须为 0 至 10000 元")
	}
	_, err := db.ExecContext(ctx, `INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(?,?,?) ON CONFLICT(customer_id,product_id) DO UPDATE SET unit_cents=excluded.unit_cents`, customerID, productID, unitCents)
	return err
}

func policyCurrentFreight(ctx context.Context, db policyDB, customerID, productID int64) (*int64, error) {
	var cents int64
	err := db.QueryRowContext(ctx, `SELECT unit_cents FROM customer_product_freight WHERE customer_id=? AND product_id=?`, customerID, productID).Scan(&cents)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &cents, nil
}

func (service *policyService) freightNames(ctx context.Context, rows []Object) {
	catalog := service.app.Catalog
	if catalog == nil {
		return
	}
	groups := map[int64][]Object{}
	for _, row := range rows {
		id := Int(row["customer_id"])
		groups[id] = append(groups[id], row)
	}
	for customerID, group := range groups {
		customer, err := catalog.Customer(ctx, customerID, false)
		ids := make([]int64, len(group))
		for index, row := range group {
			if err == nil && customer["name"] != nil {
				policyOptional(row, "customer_name", customer["name"])
			}
			ids[index] = Int(row["product_id"])
		}
		slices.Sort(ids)
		products, err := catalog.Products(ctx, customerID, slices.Compact(ids), false)
		if err != nil {
			continue
		}
		byID := map[int64]Object{}
		for _, product := range products {
			byID[Int(product["id"])] = product
		}
		for _, row := range group {
			if product := byID[Int(row["product_id"])]; product != nil {
				policyOptional(row, "product_name", product["name"])
				policyOptional(row, "product_code", product["code"])
			}
		}
	}
}

func policyOptional(row Object, key string, value any) {
	if value != nil {
		row[key] = value
	}
}

func (service *policyService) freight(writer http.ResponseWriter, req *http.Request, user Identity) error {
	ctx := req.Context()
	var customerID, productID, unitCents int64
	if req.Method == "POST" {
		id, err := PathID(req, "id")
		if err != nil || id <= 0 {
			return Missing("手填运费记录不存在")
		}
		err = service.app.DB.QueryRowContext(ctx, "SELECT customer_id,product_id,unit_cents FROM freight_manual_entries WHERE id=?", id).Scan(&customerID, &productID, &unitCents)
		if errors.Is(err, sql.ErrNoRows) {
			return Missing("手填运费记录不存在")
		}
		if err != nil {
			return err
		}
	} else {
		var err error
		customerID, productID, err = policyIDs(req)
		if err != nil {
			return err
		}
		if req.Method == "DELETE" {
			if _, err = service.app.DB.ExecContext(ctx, "DELETE FROM customer_product_freight WHERE customer_id=? AND product_id=?", customerID, productID); err != nil {
				return err
			}
			return NoContent(writer)
		}
		var input struct {
			UnitCents int64 `json:"unit_cents"`
		}
		if err = policyBody(req, &input, policyStandard); err != nil {
			return err
		}
		unitCents = input.UnitCents
	}
	if err := policyUpsertFreight(ctx, service.app.DB, customerID, productID, unitCents); err != nil {
		return err
	}
	row := Object{"customer_id": customerID, "product_id": productID, "unit_cents": unitCents}
	service.freightNames(ctx, []Object{row})
	return JSON(writer, 200, row)
}

func (service *policyService) listFreight(manual bool) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		values := queryValues(req)
		filter := map[string]int64{}
		for _, name := range []string{"customer_id", "product_id", "offset"} {
			if !values.Has(name) {
				continue
			}
			if !manual && values.numbers != nil {
				filter[name] = values.integer(name)
				continue
			}
			raw := values.Get(name)
			if manual {
				raw = strings.TrimSpace(raw)
				if raw == "" {
					continue
				}
			}
			number, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return Bad(name + "须为整数")
			}
			filter[name] = number
		}
		const pageSize = 50
		offset := filter["offset"]
		label, key := "运费规则", "rates"
		const where = ` WHERE (?1 IS NULL OR customer_id=?1) AND (?2 IS NULL OR product_id=?2) `
		query := "SELECT customer_id,product_id,unit_cents FROM customer_product_freight" + where + "ORDER BY customer_id,product_id"
		if manual {
			label, key = "手填运费", "entries"
			query = "SELECT id,order_id,order_number,customer_id,product_id,unit_cents,quantity,created_at,created_by FROM freight_manual_entries" + where + "ORDER BY created_at DESC,id DESC"
		}
		if offset < 0 || offset > math.MaxInt64-pageSize {
			return Bad(label + "分页参数无效")
		}
		param := func(name string) any {
			if value, ok := filter[name]; ok {
				return value
			}
			return nil
		}
		rows, err := policyRows(req.Context(), service.app.DB, query+" LIMIT ?3 OFFSET ?4", param("customer_id"), param("product_id"), pageSize+1, offset)
		if err != nil {
			return err
		}
		page := Object{"previous_offset": nil, "next_offset": nil}
		if offset > 0 {
			page["previous_offset"] = max(0, offset-pageSize)
		}
		if len(rows) > pageSize {
			page["next_offset"] = offset + pageSize
			rows = rows[:pageSize]
		}
		for _, row := range rows {
			if row["created_by"] == nil {
				delete(row, "created_by")
			}
		}
		service.freightNames(req.Context(), rows)
		page[key] = rows
		return JSON(writer, 200, page)
	}
}
