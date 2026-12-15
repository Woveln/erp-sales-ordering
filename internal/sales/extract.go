package sales

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
)

const deserializePrefix = "Failed to deserialize the JSON body into the target type: "

type missingJSONField struct{ parent, field string }

func (missing *missingJSONField) Error() string {
	return missing.parent + ": missing field `" + missing.field + "`"
}

func canonicalUUID(raw string) (string, string) {
	if len(raw) == 0 || len(raw) > 45 {
		return "", fmt.Sprintf("invalid length: found %d", len(raw))
	}
	value, start := raw, 0
	switch {
	case strings.HasPrefix(raw, "{") && strings.HasSuffix(raw, "}"):
		value, start = raw[1:len(raw)-1], 1
	case len(raw) >= 9 && strings.EqualFold(raw[:9], "urn:uuid:"):
		value, start = raw[9:], 9
	}
	for pos, char := range value {
		if !strings.ContainsRune("abcdefABCDEF0123456789-", char) {
			return "", fmt.Sprintf("invalid character: found `%c` at %d", char, start+pos)
		}
	}
	groups := strings.Split(value, "-")
	if len(groups) == 1 && start == 0 {
		if len(value) != 32 {
			return "", fmt.Sprintf("invalid length: found %d", len(value))
		}
		value = value[:8] + "-" + value[8:12] + "-" + value[12:16] + "-" + value[16:20] + "-" + value[20:]
	} else {
		if len(groups) != 5 {
			return "", fmt.Sprintf("invalid group count: expected 5, found %d", len(groups))
		}
		for index, width := range []int{8, 4, 4, 4, 12} {
			if len(groups[index]) != width {
				return "", fmt.Sprintf("invalid group length in group %d: expected %d, found %d", index, width, len(groups[index]))
			}
		}
	}
	return strings.ToLower(value), ""
}

func jsonField(data []byte, path string) ([]byte, int) {
	var offset int
	for _, name := range strings.Split(path, ".") {
		decoder := json.NewDecoder(bytes.NewReader(data))
		opening, err := decoder.Token()
		if err != nil {
			return nil, 0
		}
		var field json.RawMessage
		found := false
		for index := 0; decoder.More(); index++ {
			var key any = strconv.Itoa(index)
			if opening == json.Delim('{') {
				key, err = decoder.Token()
			}
			if err != nil || decoder.Decode(&field) != nil {
				return nil, 0
			}
			if key == name {
				found = true
				break
			}
		}
		if !found {
			return nil, 0
		}
		offset += int(decoder.InputOffset()) - len(field)
		data = field
	}
	return data, offset + len(data)
}

func invalidType(data []byte, path, expected string) error {
	raw, end := jsonField(data, path)
	if end == 0 {
		return nil
	}
	var actual string
	switch raw[0] {
	case '"':
		actual = "string " + string(raw)
	case 't', 'f':
		actual = "boolean `" + string(raw) + "`"
	case 'n':
		actual = "null"
	case '[':
		actual = "sequence"
	case '{':
		actual = "map"
	default:
		actual = "integer `" + string(raw) + "`"
		if bytes.ContainsAny(raw, ".eE") {
			actual = "floating point `" + string(raw) + "`"
		}
	}
	var label string
	for _, key := range strings.Split(path, ".") {
		if _, err := strconv.Atoi(key); err == nil {
			label += "[" + key + "]"
		} else {
			if label != "" {
				label += "."
			}
			label += key
		}
	}
	return Fail(422, deserializePrefix+label+": invalid type: "+actual+", expected "+expected+jsonPosition(data[:end]))
}

func validateOrderJSON(data []byte, prefix string, input *orderInput) error {
	type uuidField struct {
		field string
		value *string
	}
	ids := []uuidField{{"request_id", &input.RequestID}}
	if input.Draft != nil {
		ids = append(ids, uuidField{"draft.id", &input.Draft.ID}, uuidField{"draft.revision", &input.Draft.Revision})
	}
	for _, entry := range ids {
		field := prefix + entry.field
		if value, reason := canonicalUUID(*entry.value); reason == "" {
			*entry.value = value
		} else if raw, end := jsonField(data, field); end != 0 {
			if string(raw) == "null" {
				return invalidType(data, field, "a formatted UUID string")
			}
			return Fail(422, deserializePrefix+field+": UUID parsing failed: "+reason+jsonPosition(data[:end]))
		}
	}
	for _, option := range []struct{ field, value, first, second string }{
		{"delivery_method", input.Delivery, "delivery", "pickup"},
		{"header.invoice_plan", input.Header.InvoicePlan, "immediate", "deferred"},
		{"header.discount_mode", input.Header.DiscountMode, "amount", "rate"},
	} {
		if option.value != "" && option.value != option.first && option.value != option.second {
			field := prefix + option.field
			_, end := jsonField(data, field)
			return Fail(422, fmt.Sprintf("%s%s: unknown variant `%s`, expected `%s` or `%s`%s", deserializePrefix, field, option.value, option.first, option.second, jsonPosition(data[:end])))
		}
	}
	return nil
}

func catalogQuery(req *http.Request) error {
	var names []string
	switch req.Pattern {
	case "GET /api/customers", "GET /api/products":
		names = []string{"customer_id", "product_id", "search"}
	case "GET /api/products/units":
		names = []string{"product_id"}
	default:
		return nil
	}
	params := req.URL.Query()
	const prefix = "Failed to deserialize query string: "
	for _, name := range names {
		if len(params[name]) > 1 {
			return Bad(prefix + "duplicate field `" + name + "`")
		}
		if !params.Has(name) || name == "search" {
			continue
		}
		value := params.Get(name)
		if _, err := strconv.ParseInt(value, 10, 64); err != nil {
			message := "invalid digit found in string"
			if value == "" {
				message = "cannot parse integer from empty string"
			} else if err.(*strconv.NumError).Err == strconv.ErrRange {
				message = "number too large to fit in target type"
				if strings.HasPrefix(value, "-") {
					message = "number too small to fit in target type"
				}
			}
			return Bad(prefix + name + ": " + message)
		}
	}
	return nil
}
