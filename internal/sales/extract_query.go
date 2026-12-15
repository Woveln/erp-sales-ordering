package sales

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

type queryKey struct{}
type requestQuery struct {
	url.Values
	numbers map[string]int64
}

func queryValues(req *http.Request) requestQuery {
	if parsed, ok := req.Context().Value(queryKey{}).(requestQuery); ok {
		return parsed
	}
	return requestQuery{Values: req.URL.Query()}
}

func (query requestQuery) integer(name string) int64 {
	if query.numbers != nil {
		return query.numbers[name]
	}
	value, _ := strconv.ParseInt(query.Get(name), 10, 64)
	return value
}

func queryFields(pattern string) []wireField {
	switch pattern {
	case "GET /api/customers", "GET /api/products":
		return []wireField{nullableField("customer_id", wireInt), nullableField("product_id", wireInt), nullableField("search", wireString)}
	case "GET /api/products/units":
		return []wireField{nullableField("product_id", wireInt)}
	case "GET /api/catalog":
		return []wireField{required("kind", variants("customers", "products", "categories")), nullableField("search", wireString), nullableField("selected", wireString)}
	case "GET /api/business-type-options", "GET /api/logistics-companies":
		return []wireField{nullableField("refresh", wireByte)}
	case "GET /api/orders", "GET /api/orders/export":
		return []wireField{nullableField("month", wireString), nullableField("date_from", wireString), nullableField("date_to", wireString), nullableField("customer_id", wireInt), nullableField("state", wireString), nullableField("search", wireString), nullableField("operator", wireString), nullableField("contract_status", variants("linked", "pending", "uncertain")), nullableField("has_gifts", wireBool)}
	case "GET /api/rebates", "GET /api/rebates/export", "GET /api/gifts", "GET /api/gifts/export", "GET /api/reports/gifts", "GET /api/reports/gifts/export":
		fields := []wireField{nullableField("customer_id", wireInt), nullableField("gift_origin", variants("automatic", "manual"))}
		for _, name := range strings.Fields("month date_from date_to customer order state search product source policy sort direction") {
			fields = append(fields, nullableField(name, wireString))
		}
		return fields
	case "GET /api/month-end/export":
		return []wireField{nullableField("month", wireString)}
	case "GET /api/price-schemes":
		return []wireField{nullableField("query", wireString), nullableField("page", wireString), nullableField("page_size", wireString), nullableField("only_active", wireString)}
	case "GET /api/admin/freight":
		return []wireField{nullableField("customer_id", wireInt), nullableField("product_id", wireInt), nullableField("unit_id", wireInt), nullableField("offset", wireInt)}
	case "DELETE /api/admin/freight/{customer_id}/{product_id}/{unit_id}":
		return []wireField{nullableField("expected_revision", wireInt)}
	case "GET /api/admin/rebate-rules", "GET /api/admin/gift-rules":
		return []wireField{nullableField("scope", wireString), nullableField("search", wireString), nullableField("enabled", wireBool)}
	}
	return nil
}

func unescapeQuery(raw string) string {
	value, err := url.QueryUnescape(raw)
	if err != nil {
		var result strings.Builder
		for len(raw) > 0 {
			if len(raw) >= 3 && raw[0] == '%' {
				if decoded, err := url.QueryUnescape(raw[:3]); err == nil {
					result.WriteString(decoded)
					raw = raw[3:]
					continue
				}
			}
			if raw[0] == '+' {
				result.WriteByte(' ')
			} else {
				result.WriteByte(raw[0])
			}
			raw = raw[1:]
		}
		value = result.String()
	}
	return strings.ToValidUTF8(value, "\ufffd")
}

func extractQuery(req *http.Request) error {
	fields := queryFields(req.Pattern)
	if fields == nil {
		return nil
	}
	query := requestQuery{Values: url.Values{}, numbers: map[string]int64{}}
	reject := func(message string) error { return extraction(400, "Failed to deserialize query string: "+message) }
	for pair := range strings.SplitSeq(req.URL.RawQuery, "&") {
		key, raw, _ := strings.Cut(pair, "=")
		name := unescapeQuery(key)
		var kind *wireType
		for _, field := range fields {
			if field.name == name {
				kind = field.kind
				break
			}
		}
		if kind == nil {
			continue
		}
		if query.Has(name) {
			return reject("duplicate field `" + name + "`")
		}
		value := unescapeQuery(raw)
		switch kind {
		case wireInt, wireByte:
			number, err := strconv.ParseInt(value, 10, 64)
			if kind == wireByte {
				text := value
				if len(text) > 1 {
					text = strings.TrimPrefix(text, "+")
				}
				parsed, parseErr := strconv.ParseUint(text, 10, 8)
				number, err = int64(parsed), parseErr
			}
			if err != nil {
				message := "invalid digit found in string"
				if value == "" {
					message = "cannot parse integer from empty string"
				} else if err.(*strconv.NumError).Err == strconv.ErrRange {
					message = "number too large to fit in target type"
					if strings.HasPrefix(value, "-") {
						message = "number too small to fit in target type"
					}
				}
				return reject(name + ": " + message)
			}
			query.numbers[name] = number
		case wireBool:
			if value != "true" && value != "false" {
				return reject(name + ": provided string was not `true` or `false`")
			}
		default:
			if kind.variants != nil && !slices.Contains(kind.variants, value) {
				return reject(name + ": " + variantError(value, kind.variants))
			}
		}
		query.Set(name, value)
	}
	for _, field := range fields {
		if field.requiredKey() && !query.Has(field.name) {
			return reject("missing field `" + field.name + "`")
		}
	}
	*req = *req.WithContext(context.WithValue(req.Context(), queryKey{}, query))
	return nil
}
