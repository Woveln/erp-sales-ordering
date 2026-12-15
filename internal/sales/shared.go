package sales

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

type Object = map[string]any

type App struct {
	DB                *sql.DB
	Mode, Web, Prefix string
	Settings          map[string]string
	Catalog           CatalogService
	Contract          ContractService
	Policy            PolicyService
	Auth              Auth
}

type Identity struct {
	Username, Token      string
	Admin, ReviewFinance bool
	CustomerID           int64
}

func (user Identity) Staff() bool   { return user.CustomerID == 0 }
func (user Identity) Finance() bool { return user.Admin || user.ReviewFinance }
func (user Identity) CheckCustomer(id int64) error {
	if !user.Staff() && user.CustomerID != id {
		return Missing("客户不存在")
	}
	return nil
}
func Permitted(ok bool) error {
	if !ok {
		return Fail(403, "当前账号无权执行此操作")
	}
	return nil
}
func (user Identity) RequireFinance() error {
	if !user.Finance() {
		return Fail(403, "需要审核或财务权限")
	}
	return nil
}

type APIError struct {
	Status     int      `json:"-"`
	Message    string   `json:"error"`
	Path       string   `json:"path,omitempty"`
	LineErrors []Object `json:"line_errors,omitempty"`
}

func (err *APIError) Error() string             { return err.Message }
func Fail(status int, message string) *APIError { return &APIError{Status: status, Message: message} }
func Bad(message string) *APIError              { return Fail(400, message) }
func Conflict(message string) *APIError         { return Fail(409, message) }
func Missing(message string) *APIError          { return Fail(404, message) }
func ValidID(id int64) bool                     { return id > 0 && id <= 9007199254740991 }

var beijing = time.FixedZone("UTC+8", 8*3600)

func LocalTime() time.Time { return time.Now().In(beijing) }
func Timestamp() string    { return LocalTime().Format(time.RFC3339Nano) }

func Decode(data []byte, dest any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	if err := decoder.Decode(dest); err != nil {
		return err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return errors.New("invalid trailing JSON")
	}
	return nil
}
func Int(value any) int64 {
	switch number := value.(type) {
	case int64:
		return number
	case int:
		return int64(number)
	case json.Number:
		result, err := number.Int64()
		if err == nil {
			return result
		}
	}
	return 0
}
func Str(value any) string { text, _ := value.(string); return text }
func Obj(value any) Object { obj, _ := value.(Object); return obj }
func Objects(value any) []Object {
	if list, ok := value.([]Object); ok {
		return list
	}
	items, _ := value.([]any)
	list := make([]Object, len(items))
	for index, item := range items {
		list[index] = Obj(item)
	}
	return list
}
func PathID(req *http.Request, name string) (int64, error) {
	id, err := strconv.ParseInt(req.PathValue(name), 10, 64)
	if err != nil {
		return 0, Bad("编号无效")
	}
	return id, nil
}

type Handler func(http.ResponseWriter, *http.Request, Identity) error
type Routes map[string]Handler

func UUID() string {
	var value [16]byte
	rand.Read(value[:])
	value[6] = value[6]&15 | 64
	value[8] = value[8]&63 | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", value[:4], value[4:6], value[6:8], value[8:10], value[10:])
}
func Body(req *http.Request, dest any) error {
	if err := jsonContent(req); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(req.Body, 2<<20+1))
	if err != nil || len(data) > 2<<20 {
		return Fail(413, "Failed to buffer the request body: length limit exceeded")
	}
	if err := Decode(data, dest); err != nil {
		if !json.Valid(data) {
			return malformedJSON(data, err)
		}
		var missing *missingJSONField
		if errors.As(err, &missing) {
			path := missing.parent
			if req.Pattern == "PUT /api/order-drafts/{id}" && path != "draft" {
				path = "draft." + path
			} else if req.Pattern == "POST /api/orders/{id}/resubmit" {
				path = "input." + path
			}
			_, end := jsonField(data, path)
			return Fail(422, deserializePrefix+path+": missing field `"+missing.field+"`"+jsonPosition(data[:end]))
		}
		var mismatch *json.UnmarshalTypeError
		if errors.As(err, &mismatch) {
			expected := map[string]string{"int64": "i64", "uint8": "u8", "bool": "a boolean", "string": "a string"}[mismatch.Type.String()]
			if mismatch.Field == "request_id" {
				expected = "a formatted UUID string"
			}
			if expected != "" {
				if reason := invalidType(data, mismatch.Field, expected); reason != nil {
					return reason
				}
			}
		}
		return Fail(422, deserializePrefix+err.Error())
	}
	switch input := dest.(type) {
	case *orderInput:
		if err := validateOrderJSON(data, "", input); err != nil {
			return err
		}
	case *resubmission:
		if err := validateOrderJSON(data, "input.", &input.Input); err != nil {
			return err
		}
	}
	return requiredJSON(req, data)
}

func jsonContent(req *http.Request) error {
	kind, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	if kind != "application/json" && !(strings.HasPrefix(kind, "application/") && strings.HasSuffix(kind, "+json")) {
		return Fail(415, "Expected request with `Content-Type: application/json`")
	}
	return nil
}

const syntaxPrefix = "Failed to parse the request body as JSON: "

func jsonPosition(data []byte) string {
	return fmt.Sprintf(" at line %d column %d", bytes.Count(data, []byte("\n"))+1, len(data)-bytes.LastIndexByte(data, '\n')-1)
}

func malformedJSON(data []byte, err error) error {
	message := "expected value"
	var syntax *json.SyntaxError
	if errors.As(err, &syntax) {
		data = data[:syntax.Offset]
		if strings.Contains(err.Error(), "beginning of object key string") {
			message = "key must be a string"
		}
	} else if err == io.ErrUnexpectedEOF || err == io.EOF {
		message = "EOF while parsing a value"
		if bytes.HasSuffix(bytes.TrimSpace(data), []byte("{")) {
			message = "EOF while parsing an object"
		}
	}
	return Fail(400, syntaxPrefix+message+jsonPosition(data))
}

func requiredJSON(req *http.Request, data []byte) error {
	var fields string
	switch req.Pattern {
	case "POST /api/orders/{id}/actions":
		var action string
		if json.Unmarshal(data, &action) != nil || action != "approve" && action != "return" && action != "cancel" {
			return Fail(422, deserializePrefix+"unknown variant `"+action+"`, expected one of `approve`, `return`, `cancel`"+jsonPosition(bytes.TrimRight(data, " \t\r\n")))
		}
		return nil
	case "POST /api/admin/zhibang-settings/test", "PUT /api/admin/zhibang-settings":
		fields = "url"
	case "POST /api/auth/login":
		fields = "username password"
	case "POST /api/quote", "POST /api/orders", "POST /api/sales-contracts":
		fields = "request_id customer_id items"
	case "POST /api/orders/{id}/resubmit":
		fields = "return_revision input"
	case "PUT /api/order-drafts/{id}":
		fields = "draft"
	case "POST /api/personnel/accounts":
		fields = "role username"
	case "POST /api/personnel/accounts/{username}/password":
		fields = "password"
	case "POST /api/admin/members", "DELETE /api/admin/members":
		fields = "username"
	default:
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(data, &obj); err != nil {
		return Fail(422, err.Error())
	}
	for _, field := range strings.Fields(fields) {
		if field == "role" && obj[field] != nil && string(obj[field]) != "null" {
			var role string
			if json.Unmarshal(obj[field], &role) != nil || role != "admin" && role != "review_finance" && role != "customer" {
				_, end := jsonField(data, field)
				return Fail(422, deserializePrefix+"role: unknown variant `"+role+"`, expected one of `admin`, `review_finance`, `customer`"+jsonPosition(data[:end]))
			}
		}
		if obj[field] == nil {
			return Fail(422, deserializePrefix+"missing field `"+field+"`"+jsonPosition(bytes.TrimRight(data, " \t\r\n")))
		}
		if string(obj[field]) == "null" {
			expected := "a string"
			switch field {
			case "items":
				expected = "a sequence"
			case "customer_id", "return_revision":
				expected = "i64"
			case "draft":
				expected = "struct Draft"
			case "input":
				expected = "struct OrderInput"
			}
			return invalidType(data, field, expected)
		}
	}
	return nil
}

func JSON(writer http.ResponseWriter, status int, value any) error {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return Fail(500, "订单数据无法读取")
	}
	writer.Header().Set("Content-Type", "application/json")
	writer.WriteHeader(status)
	writer.Write(bytes.TrimSuffix(buf.Bytes(), []byte("\n")))
	return nil
}
func NoContent(writer http.ResponseWriter) error { writer.WriteHeader(204); return nil }
func Audit(event string, data Object) {
	message, err := json.Marshal(Object{"time": Timestamp(), "event": event, "data": data})
	if err == nil {
		fmt.Fprintln(os.Stderr, string(message))
	}
}
