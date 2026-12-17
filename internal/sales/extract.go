package sales

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const deserializePrefix = "Failed to deserialize the JSON body into the target type: "

type missingJSONField struct{ parent, field string }

func (missing *missingJSONField) Error() string {
	return missing.parent + ": missing field `" + missing.field + "`"
}

type extractionError struct{ *APIError }

func (failure *extractionError) Unwrap() error { return failure.APIError }
func extraction(status int, text string) error { return &extractionError{Fail(status, text)} }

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

func expectedNames(names []string) string {
	if len(names) == 2 {
		return "`" + names[0] + "` or `" + names[1] + "`"
	}
	return "one of `" + strings.Join(names, "`, `") + "`"
}

func variantError(value string, names []string) string {
	return "unknown variant `" + value + "`, expected " + expectedNames(names)
}

type bodyCursor struct {
	data    []byte
	decoder *json.Decoder
	clean   bytes.Buffer
}

func extractBody(data []byte, schema *wireType, dest any) error {
	cursor := bodyCursor{data: data, decoder: json.NewDecoder(bytes.NewReader(data))}
	cursor.decoder.UseNumber()
	if err := cursor.value(wireField{kind: schema}, ""); err != nil {
		return err
	}
	if pos := cursor.next(); pos < len(data) {
		return cursor.reject(400, "", "trailing characters", pos+1)
	}
	if err := Decode(cursor.clean.Bytes(), dest); err != nil {
		return extraction(422, deserializePrefix+"invalid request body")
	}
	switch input := dest.(type) {
	case *orderInput:
		return expectedDefaults(input.Expected)
	case *resubmission:
		return expectedDefaults(input.Input.Expected)
	}
	return nil
}

func expectedDefaults(snapshot Object) error {
	if snapshot == nil {
		return nil
	}
	if err := snapshotDefaults(snapshot); err != nil {
		return err
	}
	if snapshot["manual_terms"] != nil {
		var terms manualTerms
		if err := Decode([]byte(jsonText(snapshot["manual_terms"])), &terms); err != nil {
			return extraction(422, deserializePrefix+"invalid request body")
		}
		snapshot["manual_terms"] = toObject(terms)
	}
	for _, field := range wireSnapshot.fields {
		if field.nullable && field.name != "rebate_cents" && snapshot[field.name] == nil || field.kind == wireAmounts && len(Obj(snapshot[field.name])) == 0 {
			delete(snapshot, field.name)
		}
	}
	if len(Objects(snapshot["line_errors"])) == 0 {
		delete(snapshot, "line_errors")
	}
	for _, line := range Objects(snapshot["lines"]) {
		for _, field := range wireLine.fields {
			if field.nullable && field.name != "policy" && field.name != "source_product_id" && line[field.name] == nil {
				delete(line, field.name)
			}
		}
		if Int(line["unit_id"]) == 0 {
			delete(line, "unit_id")
		}
		for _, key := range []string{"legacy_gift", "purchase_main_quantity"} {
			if line[key] == false {
				delete(line, key)
			}
		}
	}
	return nil
}

func (cursor *bodyCursor) offset() int { return int(cursor.decoder.InputOffset()) }
func (cursor *bodyCursor) next() int {
	return cursor.skipSpace(cursor.offset())
}

func (cursor *bodyCursor) skipSpace(pos int) int {
	for pos < len(cursor.data) && strings.ContainsRune(" \r\t\n", rune(cursor.data[pos])) {
		pos++
	}
	return pos
}

func (cursor *bodyCursor) tokenStart() int {
	pos := cursor.next()
	if pos < len(cursor.data) && (cursor.data[pos] == ',' || cursor.data[pos] == ':') {
		pos = cursor.skipSpace(pos + 1)
	}
	return pos
}

func (cursor *bodyCursor) reject(status int, path, message string, pos int) error {
	prefix := deserializePrefix
	if status == 400 {
		prefix = syntaxPrefix
	}
	if path != "" {
		prefix += path + ": "
	}
	return extraction(status, prefix+message+jsonPosition(cursor.data[:max(0, min(len(cursor.data), pos))]))
}

func (cursor *bodyCursor) syntax(path string, err error) error {
	start := cursor.tokenStart()
	pos := start + 1
	message := "expected value"
	if start < len(cursor.data) && cursor.data[start] == '"' {
		return cursor.stringError(path, start, len(cursor.data))
	}
	if err == io.EOF || err == io.ErrUnexpectedEOF {
		pos = len(cursor.data)
		message = "EOF while parsing a value"
	} else if start < len(cursor.data) {
		for _, literal := range []string{"true", "false", "null"} {
			if cursor.data[start] == literal[0] {
				for pos < len(cursor.data) && pos-start < len(literal) && cursor.data[pos] == literal[pos-start] {
					pos++
				}
				return cursor.reject(400, path, "expected ident", pos+1)
			}
		}
		if strings.ContainsRune("-0123456789", rune(cursor.data[start])) {
			message = "invalid number"
			for pos < len(cursor.data) && strings.ContainsRune("-+0123456789.eE", rune(cursor.data[pos])) {
				pos++
			}
			pos++
		}
	}
	return cursor.reject(400, path, message, pos)
}

func (cursor *bodyCursor) stringError(path string, start, end int) error {
	for pos := start + 1; pos < end; pos++ {
		switch char := cursor.data[pos]; {
		case char == '"':
			return nil
		case char < 32:
			return cursor.reject(400, path, "control character (\\u0000-\\u001F) found while parsing a string", pos+1)
		case char == '\\':
			pos++
			if pos == end || bytes.IndexByte([]byte(`"\/bfnrt`), cursor.data[pos]) >= 0 {
				continue
			}
			if cursor.data[pos] != 'u' {
				return cursor.reject(400, path, "invalid escape", pos+1)
			}
			for second := false; ; second = true {
				if pos+5 > end {
					return cursor.reject(400, path, "EOF while parsing a string", end)
				}
				code, err := strconv.ParseUint(string(cursor.data[pos+1:pos+5]), 16, 16)
				pos += 4
				if err != nil {
					return cursor.reject(400, path, "invalid escape", pos+1)
				}
				if second != (code >= 0xdc00 && code <= 0xdfff) {
					return cursor.reject(400, path, "lone leading surrogate in hex escape", pos+1)
				}
				if code < 0xd800 || code > 0xdbff {
					break
				}
				if pos+3 > end || string(cursor.data[pos+1:pos+3]) != `\u` {
					return cursor.reject(400, path, "unexpected end of hex escape", pos+2)
				}
				pos += 2
			}
		}
	}
	return cursor.reject(400, path, "EOF while parsing a string", end)
}

func (cursor *bodyCursor) variant(kind *wireType, token any, path string, start int) error {
	wrapped := token == json.Delim('{')
	if wrapped {
		pos := cursor.next()
		if pos >= len(cursor.data) || cursor.data[pos] != '"' {
			return cursor.reject(400, path, "expected value", pos+1)
		}
		var err error
		token, err = cursor.decoder.Token()
		if err != nil {
			return cursor.syntax(path, err)
		}
	}
	name, ok := token.(string)
	if !ok {
		return cursor.reject(400, path, "expected value", start+1)
	}
	if !slices.Contains(kind.variants, name) {
		return cursor.reject(422, path, variantError(name, kind.variants), cursor.offset())
	}
	if wrapped {
		if err := cursor.value(wireField{kind: &wireType{name: "unit"}}, fieldPath(path, name)); err != nil {
			return err
		}
		pos := cursor.next()
		if pos >= len(cursor.data) || cursor.data[pos] != '}' {
			return cursor.reject(400, path, "expected value", pos+1)
		}
		if _, err := cursor.decoder.Token(); err != nil {
			return cursor.syntax(path, err)
		}
	}
	cursor.clean.WriteString(jsonText(name))
	return nil
}

func (cursor *bodyCursor) value(field wireField, path string) error {
	kind := field.kind
	if kind == nil {
		var ignored json.RawMessage
		if err := cursor.decoder.Decode(&ignored); err != nil {
			return cursor.syntax(path, err)
		}
		return nil
	}
	start := cursor.tokenStart()
	token, err := cursor.decoder.Token()
	if err != nil {
		return cursor.syntax(path, err)
	}
	end := cursor.offset()
	if token == nil && kind.name == "unit" {
		return nil
	}
	if text, ok := token.(string); ok && strings.ContainsRune(text, utf8.RuneError) {
		if !utf8.Valid(cursor.data[start:end]) {
			return cursor.reject(400, path, "invalid unicode code point", end)
		}
		if err := cursor.stringError(path, start, end); err != nil {
			return err
		}
	}
	if token == nil && field.nullable {
		cursor.clean.WriteString("null")
		return nil
	}
	if kind.variants != nil {
		return cursor.variant(kind, token, path, start)
	}
	if token == json.Delim('{') && (kind.fields != nil || kind == wireAmounts) {
		return cursor.object(kind, path)
	}
	if token == json.Delim('[') && (kind.element != nil || kind.fields != nil) {
		return cursor.array(kind, path)
	}
	actual, category := "null", "type"
	switch value := token.(type) {
	case string:
		if kind == wireUUID {
			canonical, reason := canonicalUUID(value)
			if reason != "" {
				return cursor.reject(422, path, "UUID parsing failed: "+reason, end)
			}
			value = canonical
		}
		if kind == wireString || kind == wireCents || kind == wireUUID {
			cursor.clean.WriteString(jsonText(value))
			return nil
		}
		actual = `string "` + value + `"`
	case bool:
		if kind == wireBool {
			cursor.clean.WriteString(strconv.FormatBool(value))
			return nil
		}
		actual = "boolean `" + strconv.FormatBool(value) + "`"
	case json.Number:
		text := value.String()
		if end < len(cursor.data) && (text == "0" || text == "-0") && cursor.data[end] >= '0' && cursor.data[end] <= '9' {
			return cursor.reject(400, path, "invalid number", end+1)
		}
		_, signed := strconv.ParseInt(text, 10, 64)
		unsigned, positive := strconv.ParseUint(text, 10, 64)
		if text == "-0" || signed != nil && positive != nil {
			number, err := strconv.ParseFloat(text, 64)
			if err != nil {
				return cursor.reject(400, path, "number out of range", end)
			}
			actual = "floating point `" + rustFloat(number) + "`"
		} else {
			if kind == wireInt && signed == nil || kind == wireSize && positive == nil || kind == wireByte && positive == nil && unsigned <= 255 {
				cursor.clean.WriteString(text)
				return nil
			}
			if kind == wireInt || kind == wireSize || kind == wireByte {
				category = "value"
			}
			actual = "integer `" + text + "`"
		}
		if kind == wireCents {
			cursor.clean.WriteString(text)
			return nil
		}
	case json.Delim:
		end--
		actual = "sequence"
		if value == '{' {
			actual = "map"
		}
	}
	if kind == wireCents {
		if _, ok := token.(json.Delim); ok {
			for depth := 1; depth > 0; {
				next, err := cursor.decoder.Token()
				if err != nil {
					return cursor.syntax(path, err)
				}
				switch next {
				case json.Delim('['), json.Delim('{'):
					depth++
				case json.Delim(']'), json.Delim('}'):
					depth--
				}
			}
		}
		return cursor.reject(422, path, "data did not match any variant of untagged enum ManualCents", cursor.offset())
	}
	return cursor.reject(422, path, "invalid "+category+": "+actual+", expected "+kind.name, end)
}

func rustFloat(number float64) string {
	text := strconv.FormatFloat(number, 'e', -1, 64)
	exponent, _ := strconv.Atoi(text[strings.IndexByte(text, 'e')+1:])
	if exponent < -5 || exponent >= 16 {
		return strings.Replace(text, "e-0", "e-", 1)
	}
	text = strconv.FormatFloat(number, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

func fieldPath(parent, name string) string {
	if parent == "" {
		return name
	}
	return parent + "." + name
}

func (cursor *bodyCursor) more(path string, closing byte, index int) (bool, error) {
	pos := cursor.next()
	kind := "a list"
	if closing == '}' {
		kind = "an object"
		if path != "" {
			path += ".?"
		}
	}
	if pos < len(cursor.data) && cursor.data[pos] == closing {
		_, err := cursor.decoder.Token()
		return false, err
	}
	if index > 0 && pos < len(cursor.data) {
		if cursor.data[pos] != ',' {
			return false, cursor.reject(400, path, "expected `,` or `"+string(closing)+"`", pos+1)
		}
		pos++
		for pos < len(cursor.data) && strings.ContainsRune(" \n\r\t", rune(cursor.data[pos])) {
			pos++
		}
		if pos < len(cursor.data) && cursor.data[pos] == closing {
			return false, cursor.reject(400, path, "trailing comma", pos+1)
		}
	}
	if pos == len(cursor.data) {
		return false, cursor.reject(400, path, "EOF while parsing "+kind, pos)
	}
	if closing == '}' && cursor.data[pos] != '"' {
		return false, cursor.reject(400, path, "key must be a string", pos+1)
	}
	return true, nil
}

func (cursor *bodyCursor) object(kind *wireType, path string) error {
	seen := map[string]bool{}
	cursor.clean.WriteByte('{')
	for index := 0; ; index++ {
		more, err := cursor.more(path, '}', index)
		if err != nil {
			return err
		}
		if !more {
			break
		}
		token, err := cursor.decoder.Token()
		if err != nil {
			return cursor.syntax(path, err)
		}
		name := token.(string)
		var field wireField
		if kind == wireAmounts {
			id, err := strconv.ParseInt(name, 10, 64)
			if err != nil {
				return cursor.reject(400, fieldPath(path, "?"), "invalid value: expected key to be a number in quotes", cursor.offset()-len(name))
			}
			field = required(strconv.FormatInt(id, 10), wireInt)
		} else {
			for _, candidate := range kind.fields {
				if candidate.name == name {
					field = candidate
					break
				}
			}
			if field.kind == nil && kind.strict {
				names := make([]string, len(kind.fields))
				for pos, entry := range kind.fields {
					names[pos] = entry.name
				}
				return cursor.reject(422, fieldPath(path, name), "unknown field `"+name+"`, expected "+expectedNames(names), cursor.offset())
			}
			if seen[name] {
				return cursor.reject(422, path, "duplicate field `"+name+"`", cursor.offset())
			}
		}
		if field.kind != nil {
			if len(seen) > 0 {
				cursor.clean.WriteByte(',')
			}
			seen[name] = true
			cursor.clean.WriteString(jsonText(field.name))
			cursor.clean.WriteByte(':')
		}
		pos := cursor.next()
		if pos == len(cursor.data) {
			return cursor.reject(400, path, "EOF while parsing an object", pos)
		}
		if cursor.data[pos] != ':' {
			return cursor.reject(400, path, "expected `:`", pos+1)
		}
		if err := cursor.value(field, fieldPath(path, name)); err != nil {
			return err
		}
	}
	for _, field := range kind.fields {
		if field.requiredKey() && !seen[field.name] {
			return cursor.reject(422, path, "missing field `"+field.name+"`", cursor.offset())
		}
	}
	cursor.clean.WriteByte('}')
	return nil
}

func (cursor *bodyCursor) array(kind *wireType, path string) error {
	if kind == wireLine {
		legacy := *kind
		legacy.fields = slices.DeleteFunc(slices.Clone(kind.fields), func(field wireField) bool {
			switch field.name {
			case "contract_unit", "policy_quantity", "source_row_keys", "requires_gift_assignment":
				return true
			}
			return false
		})
		kind = &legacy
	}
	structure := kind.fields != nil
	if structure {
		cursor.clean.WriteByte('{')
	} else {
		cursor.clean.WriteByte('[')
	}
	for index := 0; ; index++ {
		more, err := cursor.more(path, ']', index)
		if err != nil {
			return err
		}
		if !more {
			if structure {
				for position := index; position < len(kind.fields); position++ {
					if !kind.fields[position].hasDefault {
						return cursor.reject(422, path, fmt.Sprintf("invalid length %d, expected %s with %d elements", position, kind.name, len(kind.fields)), cursor.offset())
					}
				}
				cursor.clean.WriteByte('}')
			} else {
				cursor.clean.WriteByte(']')
			}
			return nil
		}
		if index > 0 {
			cursor.clean.WriteByte(',')
		}
		field := wireField{kind: kind.element}
		if structure {
			if index >= len(kind.fields) {
				return cursor.reject(400, path, "trailing characters", cursor.tokenStart()+1)
			}
			field = kind.fields[index]
			cursor.clean.WriteString(jsonText(field.name))
			cursor.clean.WriteByte(':')
		}
		if err := cursor.value(field, path+"["+strconv.Itoa(index)+"]"); err != nil {
			return err
		}
	}
}
