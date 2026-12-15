package sales

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type catalogSnapshot struct{ customers, products []Object }
type catalogDirectory struct {
	mu         sync.Mutex
	flight     chan struct{}
	cached     *catalogSnapshot
	at, failed time.Time
}

func (source *catalogSource) pages(ctx context.Context, path string) ([]Object, error) {
	var filters []Object
	if path == catalogProducts {
		filters = []Object{catalogDatum("company", ""), catalogDatum("ords", "")}
	}
	rows := []Object{}
	seen := map[int64]bool{}
	for page := 1; page <= 1000; page++ {
		table, err := source.list(ctx, path, page, filters...)
		if err != nil {
			return nil, err
		}
		if len(table.rows) == 0 {
			if table.total >= 0 && table.total != int64(len(seen)) {
				return nil, catalogUpstream("智邦档案分页提前结束")
			}
			return rows, nil
		}
		batch := table.rows
		if path == catalogCustomers {
			batch, err = catalogCustomerRows(table, source.fields, "")
			if err != nil {
				return nil, err
			}
		}
		for _, row := range batch {
			if path == catalogProducts {
				if _, ok := row["product_id"]; !ok {
					return nil, catalogMissing("product_id")
				}
				id, _ := catalogInteger(row["product_id"])
				if !ValidID(id) {
					return nil, catalogUpstream("智邦商品 ID 格式无效")
				}
				if !table.columns["product_code"] {
					return nil, catalogMissing("product_code")
				}
				row, err = source.productRow(row, id, true)
				if err != nil {
					return nil, err
				}
			}
			id := Int(row["id"])
			if seen[id] {
				return nil, catalogUpstream("智邦档案分页出现重复，请核对分页参数")
			}
			seen[id] = true
			if path == catalogProducts && row["code"] == "" {
				continue
			}
			rows = append(rows, row)
		}
		if table.total == int64(len(seen)) {
			return rows, nil
		}
		if table.total >= 0 && int64(len(seen)) > table.total {
			return nil, catalogUpstream("智邦档案分页总数不一致")
		}
	}
	return nil, catalogUpstream("智邦档案超过单次同步的分页上限")
}

func (source *catalogSource) rebuild(ctx context.Context) (*catalogSnapshot, error) {
	customers, err := source.pages(ctx, catalogCustomers)
	var products []Object
	if err == nil {
		products, err = source.pages(ctx, catalogProducts)
	}
	if ctx.Err() == context.DeadlineExceeded {
		return nil, source.timeoutError()
	}
	if source.current.Load() != source {
		return nil, catalogChanged()
	}
	if err != nil {
		return nil, err
	}
	return &catalogSnapshot{customers: customers, products: products}, nil
}

func (source *catalogSource) timeoutError() error {
	return Fail(503, fmt.Sprintf("智邦档案加载超时（%d 秒），请稍后重试", source.timeout/time.Second))
}

func (source *catalogSource) snapshot(ctx context.Context, fresh bool) (*catalogSnapshot, error) {
	if source.app.Mode == "demo" {
		customers, _ := source.customerList(ctx, "", "", false)
		products := catalogDemoProducts(1, nil, "")
		for index, row := range products {
			products[index] = Object{"id": row["id"], "code": row["code"], "name": row["name"], "unit": row["unit"], "default_unit_id": nil, "units": map[int64]string{}, "gift_units": map[int64]string{}}
		}
		return &catalogSnapshot{customers: customers, products: products}, nil
	}
	if source.base == "" {
		return nil, catalogUnavailable()
	}
	directory := &source.directory
	if fresh {
		ctx, cancel := context.WithTimeout(ctx, source.timeout)
		defer cancel()
		select {
		case directory.flight <- struct{}{}:
			defer func() { <-directory.flight }()
			return source.rebuild(ctx)
		case <-ctx.Done():
			return nil, source.timeoutError()
		}
	}
	directory.mu.Lock()
	stale := directory.cached
	if stale != nil && (time.Since(directory.at) < source.ttl || time.Since(directory.failed) < source.backoff) {
		directory.mu.Unlock()
		return stale, nil
	}
	select {
	case directory.flight <- struct{}{}:
		directory.mu.Unlock()
	default:
		directory.mu.Unlock()
		if stale != nil {
			return stale, nil
		}
		return nil, Fail(503, "智邦档案正在加载，请稍后重试")
	}
	done := make(chan struct{})
	var result *catalogSnapshot
	var failure error
	go func() {
		defer close(done)
		background, cancel := context.WithTimeout(context.Background(), source.timeout)
		defer cancel()
		result, failure = source.rebuild(background)
		directory.mu.Lock()
		defer directory.mu.Unlock()
		defer func() { <-directory.flight }()
		if source.current.Load() != source {
			result, failure = nil, catalogChanged()
			return
		}
		if failure == nil {
			directory.cached, directory.at, directory.failed = result, time.Now(), time.Time{}
		} else if stale != nil {
			directory.failed = time.Now()
		}
	}()
	if stale != nil {
		return stale, nil
	}
	timer := time.NewTimer(source.timeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, source.timeoutError()
		}
		return nil, ctx.Err()
	case <-timer.C:
		return nil, source.timeoutError()
	case <-done:
		return result, failure
	}
}

func (service *catalogService) ImportDirectory(ctx context.Context, fresh bool) (customers, products []Object, source string, err error) {
	current := service.current.Load()
	snapshot, err := current.snapshot(ctx, fresh)
	if err != nil {
		return nil, nil, "", err
	}
	source = current.base
	if service.app.Mode == "demo" {
		source = "demo"
	}
	customers, products = catalogCopy(snapshot.customers), catalogCopy(snapshot.products)
	if service.current.Load() != current {
		return nil, nil, "", catalogChanged()
	}
	return customers, products, source, nil
}

func catalogSearch(req *http.Request) (string, error) {
	value := strings.TrimSpace(req.URL.Query().Get("search"))
	if utf8.RuneCountInString(value) > 80 {
		return "", Bad("检索长度最多 80 字")
	}
	return value, nil
}

func (service *catalogService) handleCustomers(writer http.ResponseWriter, req *http.Request, user Identity) error {
	params := req.URL.Query()
	wanted := ""
	var id int64
	if params.Has("customer_id") {
		parsed, err := strconv.ParseInt(params.Get("customer_id"), 10, 64)
		if err != nil {
			return Bad("客户 ID 无效")
		}
		if err := user.CheckCustomer(parsed); err != nil {
			return err
		}
		id = parsed
		wanted = strconv.FormatInt(id, 10)
	}
	if !user.Staff() {
		id = user.CustomerID
		wanted = strconv.FormatInt(id, 10)
	}
	search, err := catalogSearch(req)
	if err != nil {
		return err
	}
	rows := []Object{}
	if wanted != "" && search == "" {
		row, err := service.Customer(req.Context(), id, false)
		if err != nil {
			return err
		}
		if row != nil {
			rows = append(rows, row)
		}
	} else {
		rows, err = service.current.Load().customerList(req.Context(), wanted, search, false)
		if err != nil {
			return err
		}
		rows = catalogCopy(rows)
	}
	if !user.Staff() {
		for _, row := range rows {
			row["category"] = nil
			delete(row, "code")
		}
	}
	return JSON(writer, 200, rows)
}

func (service *catalogService) visibleProducts(req *http.Request, user Identity, customer int64, ids []int64) ([]Object, error) {
	if customer <= 0 {
		return nil, Bad("请先选择客户")
	}
	if err := user.CheckCustomer(customer); err != nil {
		return nil, err
	}
	source := service.current.Load()
	customers, err := source.customerList(req.Context(), strconv.FormatInt(customer, 10), "", false)
	if err != nil {
		return nil, err
	}
	if len(customers) == 0 {
		return nil, Missing("智邦没有该客户或当前账号不可查看")
	}
	search, err := catalogSearch(req)
	if err != nil {
		return nil, err
	}
	rows, err := source.productList(req.Context(), customer, ids, search, false)
	if err != nil {
		return nil, err
	}
	if !user.Staff() {
		rows = slices.DeleteFunc(rows, func(row Object) bool { delete(row, "scheme"); return Int(row["price_cents"]) <= 0 })
	}
	return rows, nil
}

func (service *catalogService) handleProducts(writer http.ResponseWriter, req *http.Request, user Identity) error {
	params := req.URL.Query()
	var ids []int64
	if params.Has("product_id") {
		id, _ := catalogInteger(params.Get("product_id"))
		if !ValidID(id) {
			return Bad("商品 ID 无效")
		}
		ids = []int64{id}
	}
	customer, _ := catalogInteger(params.Get("customer_id"))
	rows, err := service.visibleProducts(req, user, customer, ids)
	if err != nil {
		return err
	}
	return JSON(writer, 200, rows)
}

func (service *catalogService) handleUnits(writer http.ResponseWriter, req *http.Request, _ Identity) error {
	id, _ := catalogInteger(req.URL.Query().Get("product_id"))
	if !ValidID(id) {
		return Bad("商品 ID 无效")
	}
	rows, err := service.Products(req.Context(), 0, []int64{id}, false)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return Missing("智邦没有该商品或当前账号不可查看")
	}
	row := rows[0]
	units := Objects(row["units"])
	for _, unit := range units {
		delete(unit, "price_cents")
	}
	result := Object{"product_id": id, "units": units, "default_unit_id": nil}
	if Int(row["unit_id"]) > 0 {
		result["default_unit_id"] = row["unit_id"]
	}
	return JSON(writer, 200, result)
}

func (service *catalogService) search(writer http.ResponseWriter, req *http.Request, user Identity) error {
	params := req.URL.Query()
	kind := params.Get("kind")
	if !params.Has("kind") {
		return Bad("Failed to deserialize query string: missing field `kind`")
	}
	for _, field := range []string{"kind", "search", "selected"} {
		if len(params[field]) > 1 {
			return Bad("Failed to deserialize query string: duplicate field `" + field + "`")
		}
	}
	if kind != "customers" && kind != "products" && kind != "categories" {
		return Bad("Failed to deserialize query string: kind: unknown variant `" + kind + "`, expected one of `customers`, `products`, `categories`")
	}
	search, err := catalogSearch(req)
	if err != nil {
		return err
	}
	choices := []Object{}
	productChoice := func(row Object) Object {
		return Object{"id": catalogText(row["id"]), "label": row["name"], "detail": Str(row["code"]) + " · " + Str(row["unit"])}
	}
	if !user.Staff() {
		if kind != "products" {
			return Fail(403, "当前账号无权查询该档案")
		}
		rows, err := service.visibleProducts(req, user, user.CustomerID, nil)
		if err != nil {
			return err
		}
		for _, row := range rows {
			choices = append(choices, productChoice(row))
		}
		return JSON(writer, 200, choices)
	}
	if service.app.Mode != "demo" && service.app.Mode != "zhibang" {
		return Fail(503, "尚未配置智邦档案来源")
	}
	source := service.current.Load()
	snapshot, err := source.snapshot(req.Context(), false)
	if err != nil {
		return err
	}
	terms := strings.Fields(strings.ToLower(search))
	var selected Object
	add := func(choice Object) {
		matches := len(choices) < 50
		for _, term := range terms {
			if !matches || !(strings.Contains(Str(choice["id"]), term) || strings.Contains(strings.ToLower(Str(choice["label"])), term) || strings.Contains(strings.ToLower(Str(choice["detail"])), term)) {
				matches = false
				break
			}
		}
		if matches {
			choices = append(choices, choice)
		} else if choice["id"] == params.Get("selected") {
			selected = choice
		}
	}
	switch kind {
	case "customers":
		for _, row := range snapshot.customers {
			choice := Object{"id": catalogText(row["id"]), "label": row["name"], "address": row["address"]}
			parts := []string{}
			for _, key := range []string{"code", "category"} {
				if text := Str(row[key]); text != "" {
					parts = append(parts, text)
				}
			}
			if len(parts) > 0 {
				choice["detail"] = strings.Join(parts, " · ")
			}
			add(choice)
		}
	case "products":
		for _, row := range snapshot.products {
			add(productChoice(row))
		}
	case "categories":
		categories := map[string]bool{}
		for _, row := range snapshot.customers {
			if category := Str(row["category"]); category != "" {
				categories[category] = true
			}
		}
		for _, name := range slices.Sorted(maps.Keys(categories)) {
			add(Object{"id": name, "label": name})
		}
	}
	if source != service.current.Load() {
		return catalogChanged()
	}
	if selected != nil {
		choices = append(choices, selected)
	}
	return JSON(writer, 200, choices)
}
