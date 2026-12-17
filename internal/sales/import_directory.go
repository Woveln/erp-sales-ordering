package sales

import (
	"context"
	"strconv"
	"strings"
)

type importCatalog interface {
	ImportDirectory(ctx context.Context, fresh bool) (customers, products []Object, source string, err error)
	LockSource(source string) (func(), error)
}

type importDirectory struct {
	mainGroups   map[int64]*purchaseMainGroup
	customers    []Object
	products     []Object
	customerByID map[int64]Object
	productByID  map[int64]Object
	customerName map[string][]int64
	customerCode map[string][]int64
	productName  map[string][]int64
	productCode  map[string][]int64
}

func importDirectoryIndex(customers, products []Object) *importDirectory {
	d := &importDirectory{
		customers: customers, products: products,
		customerByID: map[int64]Object{}, productByID: map[int64]Object{},
		customerName: map[string][]int64{}, customerCode: map[string][]int64{},
		productName: map[string][]int64{}, productCode: map[string][]int64{},
	}
	appendUnique := func(target map[string][]int64, key string, id int64) {
		if key == "" {
			return
		}
		for _, existing := range target[key] {
			if existing == id {
				return
			}
		}
		target[key] = append(target[key], id)
	}
	for _, customer := range customers {
		id := Int(customer["id"])
		if !ValidID(id) {
			continue
		}
		d.customerByID[id] = customer
		appendUnique(d.customerName, strings.TrimSpace(Str(customer["name"])), id)
		if code, ok := customer["code"].(string); ok {
			appendUnique(d.customerCode, strings.ToLower(strings.TrimSpace(code)), id)
		}
	}
	for _, product := range products {
		id := Int(product["id"])
		if !ValidID(id) {
			continue
		}
		d.productByID[id] = product
		appendUnique(d.productName, strings.TrimSpace(Str(product["name"])), id)
		appendUnique(d.productCode, strings.ToLower(strings.TrimSpace(Str(product["code"]))), id)
	}
	return d
}

func importLookupDirectory(code, name, label, kind string, names, codes map[string][]int64) (int64, string, string) {
	code, name = strings.TrimSpace(code), strings.TrimSpace(name)
	var byCode, byName []int64
	if code != "" {
		byCode = codes[strings.ToLower(code)]
	}
	if name != "" {
		byName = names[name]
	}
	if code == "" && name == "" {
		return 0, "directory_required", "请填写" + label + "或" + kind + "编号"
	}
	var codeID, nameID int64
	if code != "" {
		switch len(byCode) {
		case 0:
			return 0, "directory_not_found", "在智邦" + kind + "档案中找不到" + kind + "编号「" + code + "」，请核对编号"
		case 1:
			codeID = byCode[0]
		default:
			return 0, "directory_ambiguous", kind + "编号「" + code + "」对应多个" + kind + "，请在智邦档案中核对编号"
		}
	}
	if name != "" {
		switch len(byName) {
		case 0:
			return 0, "directory_not_found", "在智邦" + kind + "档案中找不到" + label + "「" + name + "」，请核对名称"
		case 1:
			nameID = byName[0]
		default:
			return 0, "directory_ambiguous", label + "「" + name + "」对应多个" + kind + "，请改填" + kind + "编号"
		}
	}
	if codeID != 0 && nameID != 0 && codeID != nameID {
		return 0, "directory_mismatch", label + "「" + name + "」与" + kind + "编号「" + code + "」指向不同" + kind + "，请核对档案"
	}
	if codeID != 0 {
		return codeID, "", ""
	}
	return nameID, "", ""
}

func (d *importDirectory) customerMatch(code, name string) (int64, string, string) {
	return importLookupDirectory(code, name, "客户名称", "客户", d.customerName, d.customerCode)
}
func (d *importDirectory) productMatch(code, name string) (int64, string, string) {
	return importLookupDirectory(code, name, "销售商品名称", "商品", d.productName, d.productCode)
}
func (d *importDirectory) customerMatched(id int64) Object {
	object := d.customerByID[id]
	if object == nil {
		return nil
	}
	return Object{"id": id, "code": object["code"], "name": Str(object["name"])}
}
func (d *importDirectory) productMatched(id int64) Object {
	object := d.productByID[id]
	if object == nil {
		return nil
	}
	return Object{"id": id, "code": Str(object["code"]), "name": Str(object["name"])}
}

func importFetchDirectory(ctx context.Context, app *App, needed, fresh bool) (*importDirectory, string, error) {
	if !needed {
		return importDirectoryIndex(nil, nil), "", nil
	}
	catalog, ok := app.Catalog.(importCatalog)
	if !ok || app.Catalog == nil {
		return nil, "", Fail(503, "请配置智邦档案接口或启动演示模式")
	}
	customers, products, source, err := catalog.ImportDirectory(ctx, fresh)
	if err != nil {
		return nil, "", err
	}
	return importDirectoryIndex(customers, products), source, nil
}

func importLockSource(app *App, needed bool, source string) (func(), error) {
	if !needed {
		return func() {}, nil
	}
	catalog, ok := app.Catalog.(importCatalog)
	if !ok || app.Catalog == nil {
		return nil, Fail(503, "请配置智邦档案接口或启动演示模式")
	}
	return catalog.LockSource(source)
}

func importLoadDirectory(ctx context.Context, app *App, needed, fresh bool) (*importDirectory, string, func(), error) {
	directory, source, err := importFetchDirectory(ctx, app, needed, fresh)
	if err != nil {
		return nil, "", nil, err
	}
	unlock, err := importLockSource(app, needed, source)
	if err != nil {
		return nil, "", nil, err
	}
	return directory, source, unlock, nil
}

func importProductUnits(product Object, gift bool) (map[int64]string, bool) {
	key := "units"
	if gift {
		key = "gift_units"
	}
	raw, ok := product[key]
	if !ok || raw == nil {
		if gift {
			return nil, false
		}
		return map[int64]string{}, true
	}
	result := map[int64]string{}
	switch units := raw.(type) {
	case []Object:
		for _, unit := range units {
			result[Int(unit["unit_id"])] = Str(unit["name"])
		}
		return result, true
	case []any:
		for _, value := range units {
			if unit := Obj(value); unit != nil {
				result[Int(unit["unit_id"])] = Str(unit["name"])
			}
		}
		return result, true
	case map[int64]string:
		return units, !gift || units != nil
	case map[string]any:
		for id, name := range units {
			key, err := strconv.ParseInt(id, 10, 64)
			if err == nil {
				result[key] = Str(name)
			}
		}
		return result, true
	case map[string]string:
		for id, name := range units {
			key, err := strconv.ParseInt(id, 10, 64)
			if err == nil {
				result[key] = name
			}
		}
		return result, true
	}
	return nil, false
}
