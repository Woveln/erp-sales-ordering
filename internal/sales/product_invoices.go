package sales

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

type invoiceIssue struct{ code, message string }

var errInvoiceRouteMissing = errors.New("旧桥缺少商品票据路由")

func (source *catalogSource) productInvoice(ctx context.Context, id int64, selected string) invoiceIssue {
	path := fmt.Sprintf("/v1/products/%d/invoice-types", id)
	status, doc, err := source.call(ctx, http.MethodGet, path, "", nil)
	if err == errInvoiceRouteMissing {
		return invoiceIssue{}
	}
	failed := invoiceIssue{"invoice_query_failed", "可开票据类型查询异常，请稍后重新试算"}
	names, ok := doc["invoice_types"].([]any)
	if err != nil || status != http.StatusOK || doc["ok"] != true || doc["product_id"] != json.Number(strconv.FormatInt(id, 10)) || !ok {
		return failed
	}
	if len(names) == 0 {
		return invoiceIssue{"invoice_types_empty", "智邦商品档案的「可开票据类型」为空，请联系管理员补全"}
	}
	matched := false
	for _, value := range names {
		name, valid := value.(string)
		if !valid || strings.TrimSpace(name) == "" {
			return failed
		}
		matched = matched || selected == name
	}
	if !matched {
		return invoiceIssue{"invoice_unsupported", "不支持「" + selected + "」，请改选本单票据类型"}
	}
	return invoiceIssue{}
}

func (service *catalogService) invoiceSource() *catalogSource { return service.current.Load() }

func (state *quoteState) checkProductInvoices(ctx context.Context) {
	selected := textOf(state.input.Header.InvoiceType)
	catalog, ok := state.app.Catalog.(interface{ invoiceSource() *catalogSource })
	if !ok || state.app.Mode == "demo" || strings.TrimSpace(selected) == "" {
		return
	}
	source := catalog.invoiceSource()
	checked := map[int64]invoiceIssue{}
	index := 0
	for position, line := range state.lines {
		kind := "商品"
		if row := state.lineSource[position]; row >= 0 {
			index = row
			if line["gift"] == true {
				kind = "手工赠送"
			}
		} else {
			kind = "自动搭赠"
		}
		id := Int(line["product_id"])
		issue, found := checked[id]
		if !found {
			issue = source.productInvoice(ctx, id, selected)
			checked[id] = issue
		}
		if issue.code == "" {
			continue
		}
		message := fmt.Sprintf("%s「%s」（ID %d）%s", kind, Str(line["name"]), id, issue.message)
		if prior := state.failed[index]; prior != nil {
			prior["message"] = Str(prior["message"]) + "。" + message
		} else {
			state.problem(index, issue.code, message)
		}
	}
}
