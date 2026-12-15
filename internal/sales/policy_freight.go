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

func loadPolicyDirectory(ctx context.Context, app *App, customerID, productID int64) (*importDirectory, func(), error) {
	catalog, ok := app.Catalog.(importCatalog)
	if !ok {
		if app.Catalog == nil {
			return nil, nil, Fail(503, "请配置智邦档案接口或启动演示模式")
		}
		var customers, products []Object
		customer, err := app.Catalog.Customer(ctx, customerID, false)
		if err != nil {
			return nil, nil, err
		}
		if customer != nil {
			customers = append(customers, customer)
		}
		if productID > 0 {
			products, err = app.Catalog.Products(ctx, customerID, []int64{productID}, false)
			if err != nil {
				return nil, nil, err
			}
		}
		return importDirectoryIndex(customers, products), func() {}, nil
	}
	directory, _, unlock, err := importLoadDirectory(ctx, app, true, false)
	if err != nil && catalog != nil {
		return nil, nil, err
	}
	return directory, unlock, nil
}

func policyUpsertFreight(ctx context.Context, db policyDB, customerID, productID, unitCents int64) error {
	return errors.New("freight requires unit key")
}

type freightUnit struct{ product, unit int64 }
type freightKey struct{ customer, product, unit int64 }

func (key freightKey) validate(directory *importDirectory) error {
	if directory.customerByID[key.customer] == nil {
		return Bad("请选择有效客户")
	}
	units, _ := importProductUnits(directory.productByID[key.product], false)
	if _, ok := units[key.unit]; !ok || key.unit <= 0 {
		return Bad("请选择该商品有效的销售单位")
	}
	return nil
}

func (key freightKey) save(ctx context.Context, db policyDB, unitCents int64) (Object, error) {
	if !ValidID(key.customer) || !ValidID(key.product) || key.unit <= 0 {
		return nil, Bad("请选择有效的智邦客户和商品")
	}
	if !policyCents(unitCents) {
		return nil, Bad("每单位运费须为 0 至 10000 元")
	}
	_, err := db.ExecContext(ctx, `INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(?,?,?,?) ON CONFLICT(customer_id,product_id,unit_id) DO UPDATE SET unit_cents=excluded.unit_cents`, key.customer, key.product, key.unit, unitCents)
	if err != nil {
		return nil, err
	}
	cents, revision, err := key.current(ctx, db)
	if err != nil {
		return nil, err
	}
	if cents == nil || *cents != unitCents || revision == nil {
		return nil, Fail(500, "运费规则写入后读回不一致")
	}
	return Object{"customer_id": key.customer, "product_id": key.product, "unit_id": key.unit, "unit_name": nil, "revision": *revision, "unit_cents": *cents}, nil
}

func (key freightKey) current(ctx context.Context, db policyDB) (*int64, *int64, error) {
	var cents, revision int64
	err := db.QueryRowContext(ctx, `SELECT unit_cents,revision FROM freight_rates WHERE customer_id=? AND product_id=? AND unit_id=?`, key.customer, key.product, key.unit).Scan(&cents, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	return &cents, &revision, err
}

func (key freightKey) baseline(ctx context.Context, db policyDB) (*int64, *int64, error) {
	cents, revision, err := key.current(ctx, db)
	if err == nil && cents == nil {
		err = db.QueryRowContext(ctx, `SELECT MAX(id) FROM customer_product_freight_audit WHERE customer_id=? AND product_id=? AND unit_id=?`, key.customer, key.product, key.unit).Scan(&revision)
	}
	return cents, revision, err
}

func (key freightKey) check(ctx context.Context, db policyDB, expected *int64) (*int64, error) {
	cents, revision, err := key.current(ctx, db)
	if err == nil && !policySame(revision, expected) {
		return nil, Conflict("运费规则已被其他操作修改，请重新读取后再保存")
	}
	return cents, err
}

func (service *policyService) freightNames(ctx context.Context, rows []Object) {
	for _, row := range rows {
		row["unit_name"] = nil
	}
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
				row["unit_name"] = productUnit(product, Int(row["unit_id"]))["name"]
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
	var key freightKey
	var id, unitCents int64
	var expected *int64
	var err error
	if req.Method == "POST" {
		id, err = PathID(req, "id")
		if err != nil || id <= 0 {
			return Missing("手填运费记录不存在")
		}
		var exists bool
		if err = service.app.DB.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM freight_manual_entries WHERE id=?)", id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return Missing("手填运费记录不存在")
		}
		var input struct {
			Expected *int64 `json:"expected_revision" policy:"required"`
		}
		if err := policyBody(req, &input, policyStandard); err != nil {
			return Bad("请求体格式不正确，请重新读取手填记录")
		}
		expected = input.Expected
	} else {
		key.customer, key.product, err = policyIDs(req)
		if err != nil {
			return err
		}
		key.unit, err = PathID(req, "unit_id")
		if err != nil {
			return err
		}
		if req.Method == "DELETE" {
			values := queryValues(req)
			if !values.Has("expected_revision") {
				return Bad("请提供当前运费规则版本")
			}
			revision := values.integer("expected_revision")
			err = service.write(ctx, func(db policyDB) error {
				if _, err := key.check(ctx, db, &revision); err != nil {
					return err
				}
				_, err := db.ExecContext(ctx, "DELETE FROM customer_product_freight WHERE customer_id=? AND product_id=? AND unit_id=?", key.customer, key.product, key.unit)
				return err
			})
			if err != nil {
				return err
			}
			return NoContent(writer)
		}
		var input struct {
			UnitCents int64  `json:"unit_cents"`
			Expected  *int64 `json:"expected_revision" policy:"required"`
		}
		if err = policyBody(req, &input, policyStandard); err != nil {
			return err
		}
		unitCents, expected = input.UnitCents, input.Expected
	}
	directory, unlock, err := loadPolicyDirectory(ctx, service.app, 0, 0)
	if err != nil {
		return err
	}
	defer unlock()
	var row Object
	err = service.write(ctx, func(db policyDB) error {
		if id > 0 {
			var unit *int64
			err := db.QueryRowContext(ctx, "SELECT customer_id,product_id,unit_id,unit_cents FROM freight_manual_entries WHERE id=?", id).Scan(&key.customer, &key.product, &unit, &unitCents)
			if errors.Is(err, sql.ErrNoRows) {
				return Missing("手填运费记录不存在")
			}
			if err != nil {
				return err
			}
			if unit == nil {
				return Bad("手填记录缺少销售单位，无法采纳")
			}
			key.unit = *unit
		}
		if err := key.validate(directory); err != nil {
			return err
		}
		if _, err := key.check(ctx, db, expected); err != nil {
			return err
		}
		var saveErr error
		row, saveErr = key.save(ctx, db, unitCents)
		return saveErr
	})
	if err != nil {
		return err
	}
	product := directory.productByID[key.product]
	units, _ := importProductUnits(product, false)
	row["customer_name"], row["product_name"], row["product_code"], row["unit_name"] = directory.customerByID[key.customer]["name"], product["name"], product["code"], units[key.unit]
	return JSON(writer, 200, row)
}

func (service *policyService) listFreight(manual bool) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		values := queryValues(req)
		filter := map[string]int64{}
		for _, name := range []string{"customer_id", "product_id", "unit_id", "offset"} {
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
		const where = ` WHERE (?1 IS NULL OR customer_id=?1) AND (?2 IS NULL OR product_id=?2) AND (?3 IS NULL OR unit_id=?3) `
		query := "SELECT customer_id,product_id,unit_id,revision,unit_cents FROM freight_rates" + where + "ORDER BY customer_id,product_id,unit_id"
		if manual {
			label, key = "手填运费", "entries"
			query = "SELECT manual.*,rate.revision AS current_revision FROM freight_manual_entries manual LEFT JOIN freight_rates rate USING(customer_id,product_id,unit_id)" + where + "ORDER BY created_at DESC,id DESC"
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
		rows, err := policyRows(req.Context(), service.app.DB, query+" LIMIT ?4 OFFSET ?5", param("customer_id"), param("product_id"), param("unit_id"), pageSize+1, offset)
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
