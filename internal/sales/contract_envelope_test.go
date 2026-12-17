package sales

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const (
	envelopeTestBearer = "bridge-secret-bearer-token-999"
	envelopeTestToken  = "zb-session-secret-token-777"
)

func envelopeSHA256(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func contractEnvelopeFixture(test *testing.T, handler http.HandlerFunc) (*catalogService, *contractService, *httptest.Server) {
	test.Helper()
	db, err := OpenDB(filepath.Join(test.TempDir(), "envelope.sqlite"))
	if err != nil {
		test.Fatal(err)
	}
	test.Cleanup(func() { db.Close() })
	server := httptest.NewServer(handler)
	test.Cleanup(server.Close)
	app := &App{
		Mode: "zhibang",
		DB:   db,
		Settings: map[string]string{
			"ZHIBANG_URL":            server.URL,
			"ZHIBANG_CATALOG_FIELDS": catalogTestFields,
			"ZHIBANG_BRIDGE_TOKEN":   envelopeTestBearer,
		},
	}
	routes := Routes{}
	if err := RegisterCatalog(app, routes); err != nil {
		test.Fatal(err)
	}
	catalog := app.Catalog.(*catalogService)
	contracts := &contractService{
		app: app,
		columns: Object{
			"number":   "htbh",
			"customer": "khmc",
			"id":       "ord",
		},
	}
	return catalog, contracts, server
}

func TestContractEnvelopeLoopbackDuplicateKeys(test *testing.T) {
	cases := []struct {
		name     string
		endpoint ContractEndpoint
		status   int
		rawBody  string
	}{
		{
			name:     "top_level_contract_add",
			endpoint: ContractEndpoint{Kind: ContractEndpointAdd, Method: http.MethodPost, Path: contractAddPath, Token: envelopeTestToken},
			status:   http.StatusOK,
			rawBody:  `{"Code":200,"Code":200,"Msg":"ok"}`,
		},
		{
			name:     "nested_object_contract_detail",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			status:   http.StatusOK,
			rawBody:  `{"Code":200,"Data":{"Ord":99,"Ord":7,"Htid":"SO-1"}}`,
		},
		{
			name:     "array_element_contract_detail",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			status:   http.StatusOK,
			rawBody:  `{"Code":200,"Data":{"Ord":7,"contractlist":[{"Id":101,"Id":102}]}}`,
		},
		{
			name:     "unicode_escape_key_contract_detail",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			status:   http.StatusOK,
			rawBody:  `{"Code":200,"Data":{"\u004frd":99,"Ord":7}}`,
		},
		{
			name:     "stringified_data_duplicate_key",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			status:   http.StatusOK,
			rawBody:  `{"Code":200,"Data":"{\"Ord\":99,\"Ord\":7}"}`,
		},
		{
			name:     "stringified_contractlist_row_duplicate_key",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			status:   http.StatusOK,
			rawBody:  `{"Code":200,"Data":{"Ord":7,"contractlist":"[{\"Id\":101,\"Id\":102}]"}}`,
		},
		{
			name:     "contract_list_duplicate_key",
			endpoint: ContractEndpoint{Kind: ContractEndpointList, Method: http.MethodPost, Path: contractListPath},
			status:   http.StatusOK,
			rawBody:  `{"header":{"status":0,"status":0},"body":{"source":{"table":{"cols":[],"rows":[]}}}}`,
		},
		{
			name:     "contract_detail_patch_duplicate_key",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetailPatch, Method: http.MethodPost, Path: "/v1/contracts/7/detail-fields"},
			status:   http.StatusOK,
			rawBody:  `{"ok":true,"saved":true,"saved":false}`,
		},
		{
			name:     "shipping_read_duplicate_key",
			endpoint: ContractEndpoint{Kind: ContractEndpointShippingRead, Method: http.MethodGet, Path: "/v1/contracts/7/shipping-address"},
			status:   http.StatusOK,
			rawBody:  `{"ok":true,"shipping_address":{"recipient":"张三","recipient":"李四"}}`,
		},
		{
			name:     "non_2xx_http_duplicate_key_checked_before_status",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			status:   http.StatusInternalServerError,
			rawBody:  `{"Ord":99,"Ord":7}`,
		},
	}

	for _, tc := range cases {
		test.Run(tc.name, func(sub *testing.T) {
			catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				writer.WriteHeader(tc.status)
				_, _ = io.WriteString(writer, tc.rawBody)
			})
			request := ContractEnvelopeRequest{}
			if tc.endpoint.Method != http.MethodGet {
				request.Body = Object{"ord": 7}
			}
			wire, err := catalog.ReadEnvelope(sub.Context(), tc.endpoint, request)
			if err == nil {
				sub.Fatalf("expected duplicate-key rejection, got nil err and wire=%+v", wire)
			}
			if wire.TransportOutcome != TransportOutcomeDuplicateKey {
				sub.Fatalf("expected %s, got %s (err=%v)", TransportOutcomeDuplicateKey, wire.TransportOutcome, err)
			}
			if wire.Parsed != nil {
				sub.Fatalf("expected nil Parsed on duplicate key, got %+v", wire.Parsed)
			}
			if string(wire.Raw) != tc.rawBody {
				sub.Fatalf("raw bytes mismatch: got %q want %q", string(wire.Raw), tc.rawBody)
			}
			if want := envelopeSHA256([]byte(tc.rawBody)); wire.RawDigest != want {
				sub.Fatalf("raw digest mismatch: got %s want %s", wire.RawDigest, want)
			}
		})
	}
}

func TestContractEnvelopeLoopbackNestedJSONAndNumbers(test *testing.T) {
	test.Run("detail_nested_strings_and_exact_json_numbers", func(sub *testing.T) {
		innerRows := `[{"Id":9007199254740993,"priceAfterTax":16.50,"concessions":0,"num1":2.50}]`
		innerDataBytes, _ := json.Marshal(Object{
			"Ord":          json.Number("9007199254740993"),
			"Money1":       json.Number("33.00"),
			"contractlist": innerRows,
		})
		outerBytes, _ := json.Marshal(Object{
			"Code": 200,
			"Msg":  "OK",
			"Data": string(innerDataBytes),
		})
		catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write(outerBytes)
		})
		wire, err := catalog.ReadEnvelope(sub.Context(), ContractEndpoint{
			Kind:   ContractEndpointDetail,
			Method: http.MethodPost,
			Path:   contractDetailPath,
			Token:  envelopeTestToken,
		}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
		if err != nil {
			sub.Fatalf("unexpected error: %v", err)
		}
		if wire.TransportOutcome != TransportOutcomeOK {
			sub.Fatalf("expected ok, got %s", wire.TransportOutcome)
		}
		dataObj := Obj(wire.NestedParsed["Data"])
		if dataObj == nil {
			sub.Fatalf("expected NestedParsed[Data], got %+v", wire.NestedParsed)
		}
		ordNum, ok := dataObj["Ord"].(json.Number)
		if !ok || ordNum.String() != "9007199254740993" {
			sub.Fatalf("expected exact json.Number 9007199254740993, got %T %v", dataObj["Ord"], dataObj["Ord"])
		}
		moneyNum, ok := dataObj["Money1"].(json.Number)
		if !ok || moneyNum.String() != "33.00" {
			sub.Fatalf("expected verbatim json.Number 33.00, got %T %v", dataObj["Money1"], dataObj["Money1"])
		}
		rows, ok := wire.NestedParsed["Data.contractlist"].([]any)
		if !ok || len(rows) != 1 {
			sub.Fatalf("expected NestedParsed[Data.contractlist] len 1, got %+v", wire.NestedParsed["Data.contractlist"])
		}
		rowObj := Obj(rows[0])
		if idNum, ok := rowObj["Id"].(json.Number); !ok || idNum.String() != "9007199254740993" {
			sub.Fatalf("expected exact row Id json.Number, got %T %v", rowObj["Id"], rowObj["Id"])
		}
		if priceNum, ok := rowObj["priceAfterTax"].(json.Number); !ok || priceNum.String() != "16.50" {
			sub.Fatalf("expected verbatim priceAfterTax 16.50, got %T %v", rowObj["priceAfterTax"], rowObj["priceAfterTax"])
		}
		if concNum, ok := rowObj["concessions"].(json.Number); !ok || concNum.String() != "0" {
			sub.Fatalf("expected verbatim concessions 0, got %T %v", rowObj["concessions"], rowObj["concessions"])
		}
	})

	invalidCases := []struct {
		name     string
		endpoint ContractEndpoint
		rawBody  string
	}{
		{
			name:     "detail_conflicting_contractlist_aliases",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			rawBody:  `{"Code":200,"Data":{"Ord":7,"contractlist":[],"contractList":[]}}`,
		},
		{
			name:     "detail_empty_string_data_on_code_200",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			rawBody:  `{"Code":200,"Data":""}`,
		},
		{
			name:     "detail_scalar_data_on_code_200",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			rawBody:  `{"Code":200,"Data":123}`,
		},
		{
			name:     "detail_malformed_nested_contractlist_json",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath, Token: envelopeTestToken},
			rawBody:  `{"Code":200,"Data":{"Ord":7,"contractlist":"{\"not\":\"an_array\"}"}}`,
		},
		{
			name:     "add_malformed_data_string",
			endpoint: ContractEndpoint{Kind: ContractEndpointAdd, Method: http.MethodPost, Path: contractAddPath, Token: envelopeTestToken},
			rawBody:  `{"Code":200,"Data":"[1,2]"}`,
		},
		{
			name:     "list_conflicting_body_and_data_tables",
			endpoint: ContractEndpoint{Kind: ContractEndpointList, Method: http.MethodPost, Path: contractListPath},
			rawBody:  `{"header":{"status":0},"body":{"source":{"table":{"cols":[],"rows":[]}}},"data":{"source":{"table":{"cols":[],"rows":[]}}}}`,
		},
		{
			name:     "list_malformed_nested_source",
			endpoint: ContractEndpoint{Kind: ContractEndpointList, Method: http.MethodPost, Path: contractListPath},
			rawBody:  `{"header":{"status":0},"body":{"source":"{broken"}}`,
		},
		{
			name:     "patch_malformed_report_string",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetailPatch, Method: http.MethodPost, Path: "/v1/contracts/7/detail-fields"},
			rawBody:  `{"ok":true,"saved":true,"report":"[1,2,3]"}`,
		},
		{
			name:     "shipping_structured_field_as_string",
			endpoint: ContractEndpoint{Kind: ContractEndpointShippingRead, Method: http.MethodGet, Path: "/v1/contracts/7/shipping-address"},
			rawBody:  `{"ok":true,"shipping_address":"{\"recipient\":\"张三\"}"}`,
		},
		{
			name:     "shipping_features_as_string",
			endpoint: ContractEndpoint{Kind: ContractEndpointShippingHealth, Method: http.MethodGet, Path: "/health"},
			rawBody:  `{"ok":true,"features":"{\"contract_shipping_address\":true}"}`,
		},
	}

	for _, tc := range invalidCases {
		test.Run(tc.name, func(sub *testing.T) {
			catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(writer, tc.rawBody)
			})
			request := ContractEnvelopeRequest{}
			if tc.endpoint.Method != http.MethodGet {
				request.Body = Object{"ord": 7}
			}
			wire, err := catalog.ReadEnvelope(sub.Context(), tc.endpoint, request)
			if err == nil || wire.TransportOutcome != TransportOutcomeNestedJSONInvalid {
				sub.Fatalf("expected nested_json_invalid, got outcome=%s err=%v", wire.TransportOutcome, err)
			}
		})
	}

	validCases := []struct {
		name     string
		endpoint ContractEndpoint
		rawBody  string
	}{
		{
			name:     "add_code200_empty_data",
			endpoint: ContractEndpoint{Kind: ContractEndpointAdd, Method: http.MethodPost, Path: contractAddPath, Token: envelopeTestToken},
			rawBody:  `{"Code":200,"Msg":"ok","Data":""}`,
		},
		{
			name:     "add_code200_no_data",
			endpoint: ContractEndpoint{Kind: ContractEndpointAdd, Method: http.MethodPost, Path: contractAddPath, Token: envelopeTestToken},
			rawBody:  `{"Code":200,"Msg":"ok"}`,
		},
		{
			name:     "add_code200_string_ord",
			endpoint: ContractEndpoint{Kind: ContractEndpointAdd, Method: http.MethodPost, Path: contractAddPath, Token: envelopeTestToken},
			rawBody:  `{"Code":200,"Msg":"ok","Data":"48"}`,
		},
		{
			name:     "add_code300_plain_error_text_data",
			endpoint: ContractEndpoint{Kind: ContractEndpointAdd, Method: http.MethodPost, Path: contractAddPath, Token: envelopeTestToken},
			rawBody:  `{"Code":300,"Msg":"Duplicate contract number","Data":"HTId already exists"}`,
		},
		{
			name:     "patch_nested_report_json_string",
			endpoint: ContractEndpoint{Kind: ContractEndpointDetailPatch, Method: http.MethodPost, Path: "/v1/contracts/7/detail-fields"},
			rawBody:  `{"ok":true,"saved":true,"report":"{\"detail\":\"{\\\"Ord\\\":7}\",\"rows\":\"[{\\\"Id\\\":101}]\"}"}`,
		},
	}

	for _, tc := range validCases {
		test.Run(tc.name, func(sub *testing.T) {
			catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
				writer.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(writer, tc.rawBody)
			})
			wire, err := catalog.ReadEnvelope(sub.Context(), tc.endpoint, ContractEnvelopeRequest{Body: Object{"ord": 7}})
			if err != nil || wire.TransportOutcome != TransportOutcomeOK {
				sub.Fatalf("expected ok, got outcome=%s err=%v", wire.TransportOutcome, err)
			}
		})
	}
}

func TestContractEnvelopeLoopbackRequestDigestAndOnceSerialization(test *testing.T) {
	for _, jsonTextMode := range []bool{false, true} {
		modeName := "array_mode"
		if jsonTextMode {
			modeName = "json_text_mode"
		}
		test.Run(modeName, func(sub *testing.T) {
			var capturedBody []byte
			var capturedAuth, capturedToken string
			var hits atomic.Int64
			_, contracts, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
				hits.Add(1)
				capturedAuth = req.Header.Get("Authorization")
				capturedToken = req.Header.Get("ZBAPI-Token")
				capturedBody, _ = io.ReadAll(req.Body)
				writer.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(writer, `{"Code":200,"Msg":"ok","Data":{"Ord":77}}`)
			})

			payload := Object{
				"HTId":        "SO-20261217-0001",
				"CompanyName": "模拟客户",
				"contractList": []Object{
					{"ProductCode": "P1", "Num": 2, "Price": 16.5, "Warehouse": "01"},
				},
			}
			prepared, preparedDigest, err := contracts.PrepareContractAddRequest(payload, jsonTextMode)
			if err != nil {
				sub.Fatalf("PrepareContractAddRequest failed: %v", err)
			}
			if preparedDigest == "" || len(prepared.RawBody) == 0 {
				sub.Fatal("expected non-empty RawBody and digest")
			}
			wire, err := contracts.AddContractEnvelope(sub.Context(), envelopeTestToken, "order-1", prepared)
			if err != nil {
				sub.Fatalf("AddContractEnvelope failed: %v", err)
			}
			if hits.Load() != 1 {
				sub.Fatalf("expected 1 HTTP hit, got %d", hits.Load())
			}
			if capturedAuth != "Bearer "+envelopeTestBearer || capturedToken != envelopeTestToken {
				sub.Fatalf("unexpected headers auth=%q token=%q", capturedAuth, capturedToken)
			}
			if !bytes.Equal(capturedBody, prepared.RawBody) {
				sub.Fatalf("HTTP sent bytes differ from once-serialized RawBody:\ngot:  %s\nwant: %s", string(capturedBody), string(prepared.RawBody))
			}
			serverDigest := envelopeSHA256(capturedBody)
			if preparedDigest != serverDigest || wire.RequestDigest != serverDigest {
				sub.Fatalf("digest mismatch: prepared=%s wire=%s server=%s", preparedDigest, wire.RequestDigest, serverDigest)
			}
			decoded, err := decodeStrictJSONObject(capturedBody)
			if err != nil {
				sub.Fatalf("captured request not strict JSON: %v", err)
			}
			if jsonTextMode {
				if textVal, ok := decoded["contractList"].(string); !ok || !strings.HasPrefix(textVal, "[") {
					sub.Fatalf("expected contractList JSON text string, got %T %v", decoded["contractList"], decoded["contractList"])
				}
			} else {
				if _, ok := decoded["contractList"].([]any); !ok {
					sub.Fatalf("expected contractList JSON array, got %T %v", decoded["contractList"], decoded["contractList"])
				}
			}
		})
	}

	test.Run("invalid_request_rejected_before_http", func(sub *testing.T) {
		var hits atomic.Int64
		catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
			hits.Add(1)
			_, _ = io.WriteString(writer, `{"Code":200}`)
		})
		badCases := []struct {
			endpoint ContractEndpoint
			request  ContractEnvelopeRequest
		}{
			{
				endpoint: ContractEndpoint{Kind: ContractEndpointAdd, Method: http.MethodPost, Path: contractAddPath},
				request:  ContractEnvelopeRequest{Body: Object{"contractList": `[{"Id":1,"Id":1}]`}},
			},
			{
				endpoint: ContractEndpoint{Kind: ContractEndpointAdd, Method: http.MethodPost, Path: contractAddPath},
				request:  ContractEnvelopeRequest{Body: Object{"contractList": `{"not":"array"}`}},
			},
			{
				endpoint: ContractEndpoint{Kind: ContractEndpointAdd, Method: http.MethodPost, Path: contractAddPath},
				request:  ContractEnvelopeRequest{RawBody: []byte(`{"HTId":"SO-1","HTId":"SO-2"}`)},
			},
			{
				endpoint: ContractEndpoint{Kind: ContractEndpointShippingRead, Method: http.MethodGet, Path: "/v1/contracts/7/shipping-address"},
				request:  ContractEnvelopeRequest{Body: Object{"unexpected": true}},
			},
		}
		for idx, tc := range badCases {
			wire, err := catalog.ReadEnvelope(sub.Context(), tc.endpoint, tc.request)
			if err == nil || wire.TransportOutcome != TransportOutcomeBadRequest {
				sub.Fatalf("case %d: expected bad_request, got outcome=%s err=%v", idx, wire.TransportOutcome, err)
			}
		}
		if hits.Load() != 0 {
			sub.Fatalf("expected zero HTTP requests for invalid payloads, got %d", hits.Load())
		}
	})
}

func TestContractEnvelopeLoopbackTruncationUTF8LimitsTimeoutsAndOrigin(test *testing.T) {
	test.Run("invalid_utf8", func(sub *testing.T) {
		badBytes := []byte{0x7b, 0x22, 0xff, 0xfe, 0x22, 0x7d}
		catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
			writer.WriteHeader(http.StatusOK)
			_, _ = writer.Write(badBytes)
		})
		wire, err := catalog.ReadEnvelope(sub.Context(), ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
		if err == nil || wire.TransportOutcome != TransportOutcomeInvalidUTF8 {
			sub.Fatalf("expected invalid_utf8, got outcome=%s err=%v", wire.TransportOutcome, err)
		}
		if wire.RawDigest != envelopeSHA256(badBytes) {
			sub.Fatalf("raw digest mismatch: got %s", wire.RawDigest)
		}
	})

	test.Run("trailing_empty_and_non_object_json", func(sub *testing.T) {
		bodies := []string{
			`{"Code":200}{"Code":200}`,
			`{"Code":200} trailing`,
			``,
			`   `,
			`[1,2,3]`,
			`"plain-string"`,
		}
		for idx, raw := range bodies {
			catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
				writer.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(writer, raw)
			})
			wire, err := catalog.ReadEnvelope(sub.Context(), ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
			if err == nil || wire.TransportOutcome != TransportOutcomeInvalidJSON {
				sub.Fatalf("body %d (%q): expected invalid_json, got outcome=%s err=%v", idx, raw, wire.TransportOutcome, err)
			}
		}
	})

	test.Run("tcp_hijack_content_length_truncation", func(sub *testing.T) {
		catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
			hijacker, ok := writer.(http.Hijacker)
			if !ok {
				sub.Fatal("ResponseWriter does not support Hijacker")
			}
			conn, buf, hijackErr := hijacker.Hijack()
			if hijackErr != nil {
				sub.Fatal(hijackErr)
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 120\r\nConnection: close\r\n\r\n{\"Code\":200,\"Data\":")
			_ = buf.Flush()
			_ = conn.Close()
		})
		wire, err := catalog.ReadEnvelope(sub.Context(), ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
		if err == nil || wire.TransportOutcome != TransportOutcomeTruncated || !wire.Truncated {
			sub.Fatalf("expected truncated outcome, got outcome=%s truncated=%v err=%v", wire.TransportOutcome, wire.Truncated, err)
		}
	})

	test.Run("tcp_hijack_chunked_truncation", func(sub *testing.T) {
		catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
			hijacker := writer.(http.Hijacker)
			conn, buf, hijackErr := hijacker.Hijack()
			if hijackErr != nil {
				sub.Fatal(hijackErr)
			}
			_, _ = buf.WriteString("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nTransfer-Encoding: chunked\r\n\r\n12\r\n{\"Code\":200,\"Data\"\r\n")
			_ = buf.Flush()
			_ = conn.Close()
		})
		wire, err := catalog.ReadEnvelope(sub.Context(), ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
		if err == nil || wire.TransportOutcome != TransportOutcomeTruncated || !wire.Truncated {
			sub.Fatalf("expected chunked truncated outcome, got outcome=%s truncated=%v err=%v", wire.TransportOutcome, wire.Truncated, err)
		}
	})

	test.Run("http_200_syntactically_truncated_json", func(sub *testing.T) {
		catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{"Code":200,"Data":{"Ord":7`)
		})
		wire, err := catalog.ReadEnvelope(sub.Context(), ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
		if err == nil || wire.TransportOutcome != TransportOutcomeTruncated || !wire.Truncated {
			sub.Fatalf("expected syntactic truncated outcome, got outcome=%s truncated=%v err=%v", wire.TransportOutcome, wire.Truncated, err)
		}
	})

	test.Run("size_limit_exceeded", func(sub *testing.T) {
		catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(writer, `{"Code":200,"Msg":%q}`, strings.Repeat("A", 128))
		})
		catalog.maxResponseBytes = 64
		wire, err := catalog.ReadEnvelope(sub.Context(), ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
		if err == nil || wire.TransportOutcome != TransportOutcomeSizeExceeded || !wire.Truncated {
			sub.Fatalf("expected size_exceeded, got outcome=%s truncated=%v err=%v", wire.TransportOutcome, wire.Truncated, err)
		}
	})

	test.Run("timeout", func(sub *testing.T) {
		release := make(chan struct{})
		catalog, _, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
			select {
			case <-release:
			case <-req.Context().Done():
			}
		})
		sub.Cleanup(func() { close(release) })
		ctx, cancel := context.WithTimeout(sub.Context(), 80*time.Millisecond)
		defer cancel()
		wire, err := catalog.ReadEnvelope(ctx, ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
		if err == nil || wire.TransportOutcome != TransportOutcomeTimeout {
			sub.Fatalf("expected timeout, got outcome=%s err=%v", wire.TransportOutcome, err)
		}
	})

	test.Run("non_2xx_and_bridge_error_outcomes", func(sub *testing.T) {
		cases := []struct {
			name        string
			status      int
			body        string
			wantOutcome TransportOutcome
			wantErrCode string
		}{
			{"http_401_html", http.StatusUnauthorized, `<html>401</html>`, TransportOutcomeUnauthorized, ""},
			{"http_403_json", http.StatusForbidden, `{"ok":false,"error":{"code":"forbidden","message":"denied"}}`, TransportOutcomeForbidden, "forbidden"},
			{"http_504_html", http.StatusGatewayTimeout, `<html>504 Gateway Timeout</html>`, TransportOutcomeHTTPStatus, ""},
			{"http_502_empty", http.StatusBadGateway, ``, TransportOutcomeHTTPStatus, ""},
			{"bridge_ok_false", http.StatusBadGateway, `{"ok":false,"error":{"code":"upstream_timeout","message":"gateway timeout"}}`, TransportOutcomeBridgeError, "upstream_timeout"},
		}
		for _, tc := range cases {
			sub.Run(tc.name, func(leaf *testing.T) {
				catalog, _, _ := contractEnvelopeFixture(leaf, func(writer http.ResponseWriter, req *http.Request) {
					writer.WriteHeader(tc.status)
					_, _ = io.WriteString(writer, tc.body)
				})
				wire, err := catalog.ReadEnvelope(leaf.Context(), ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
				if err == nil || wire.TransportOutcome != tc.wantOutcome || wire.HTTP != tc.status {
					leaf.Fatalf("got outcome=%s http=%d err=%v, want outcome=%s http=%d", wire.TransportOutcome, wire.HTTP, err, tc.wantOutcome, tc.status)
				}
				if tc.wantErrCode != "" && wire.ErrCode != tc.wantErrCode {
					leaf.Fatalf("expected err_code=%s, got %s", tc.wantErrCode, wire.ErrCode)
				}
			})
		}
	})

	test.Run("origin_change_before_and_midflight", func(sub *testing.T) {
		var catalog *catalogService
		var mutateMidFlight atomic.Bool
		catalog, contracts, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
			if mutateMidFlight.Load() {
				catalog.switchSource("http://127.0.0.1:9")
			}
			writer.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(writer, `{"Code":200,"Data":{"Ord":7}}`)
		})

		mutateMidFlight.Store(true)
		wire, err := catalog.ReadEnvelope(sub.Context(), ContractEndpoint{Kind: ContractEndpointDetail, Method: http.MethodPost, Path: contractDetailPath}, ContractEnvelopeRequest{Body: Object{"ord": 7}})
		if err == nil || wire.TransportOutcome != TransportOutcomeSourceChanged {
			sub.Fatalf("mid-flight origin change: expected source_changed, got %s err=%v", wire.TransportOutcome, err)
		}

		mutateMidFlight.Store(false)
		wire2, err2 := contracts.ReadContractDetailEnvelope(sub.Context(), envelopeTestToken, "order-1", 7)
		if err2 == nil || wire2.TransportOutcome != TransportOutcomeSourceChanged {
			sub.Fatalf("pre-call origin change: expected source_changed, got %s err=%v", wire2.TransportOutcome, err2)
		}
	})
}

func TestContractLookupSecondPage(test *testing.T) {
	for scenario, want := range map[string]ContractLookupStatus{"unique": LookupUniqueMatch, "duplicate": LookupAmbiguous, "repeat": LookupInvalidEnvelope, "drift": LookupIncompletePagination} {
		test.Run(scenario, func(sub *testing.T) {
			var calls atomic.Int32
			_, contracts, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
				page := calls.Add(1)
				raw, _ := io.ReadAll(req.Body)
				if !strings.Contains(string(raw), fmt.Sprintf(`"pageindex","val":%d`, page)) {
					sub.Error("page index")
				}
				total := 51
				rows := [][]any{{"SO-1", "模拟客户", "51"}}
				if page == 1 {
					rows = nil
					for index := 1; index <= 50; index++ {
						rows = append(rows, []any{fmt.Sprintf("OTHER-%d", index), "模拟客户", fmt.Sprint(index)})
					}
					if scenario == "duplicate" {
						rows[0][0] = "SO-1"
					}
				} else if scenario == "repeat" {
					rows[0][2] = "1"
				} else if scenario == "drift" {
					total++
				}
				fmt.Fprintf(writer, `{"header":{"status":0},"body":{"source":{"table":{"cols":[{"id":"htbh"},{"id":"khmc"},{"id":"ord"}],"rows":%s,"page":{"recordcount":%d}}}}}`, jsonText(rows), total)
			})
			result, _, err := contracts.LookupContractEnvelope(sub.Context(), envelopeTestToken, "order-1", "SO-1", "模拟客户")
			if calls.Load() != 2 || result.Status != want || (err != nil) != (scenario == "repeat") || scenario == "unique" && result.RemoteOrd != 51 {
				sub.Fatal(calls.Load(), result, err)
			}
		})
	}
}

func TestContractEnvelopeLoopbackLookupStates(test *testing.T) {
	cases := []struct {
		name       string
		status     int
		body       string
		wantStatus ContractLookupStatus
		wantOrd    int64
		wantErr    bool
	}{
		{
			name:       "empty_mobile_table",
			status:     http.StatusOK,
			body:       "{\"header\":{\"status\":0},\"body\":{\"source\":{\"table\":{\"cols\":[],\"rows\":[],\"page\":{\"recordcount\":0,\"pageindex\":1,\"pagecount\":0,\"pagesize\":20}}}}}",
			wantStatus: LookupNotFound,
		}, {
			name:       "not_found",
			status:     http.StatusOK,
			body:       `{"header":{"status":0},"body":{"source":{"table":{"cols":[{"id":"htbh"},{"id":"khmc"},{"id":"ord"}],"rows":[],"page":{"recordcount":0}}}}}`,
			wantStatus: LookupNotFound,
		},
		{
			name:       "unique_match_with_nested_strings",
			status:     http.StatusOK,
			body:       `{"header":{"status":0},"body":"{\"source\":{\"table\":{\"cols\":\"[{\\\"id\\\":\\\"htbh\\\"},{\\\"id\\\":\\\"khmc\\\"},{\\\"id\\\":\\\"ord\\\"}]\",\"rows\":\"[[\\\"SO-1\\\",\\\"模拟客户\\\",88]]\",\"page\":{\"recordcount\":1}}}}"}`,
			wantStatus: LookupUniqueMatch,
			wantOrd:    88,
		},
		{
			name:       "ambiguous",
			status:     http.StatusOK,
			body:       `{"header":{"status":0},"body":{"source":{"table":{"cols":[{"id":"htbh"},{"id":"khmc"},{"id":"ord"}],"rows":[["SO-1","模拟客户",88],["SO-1","模拟客户",89]],"page":{"recordcount":2}}}}}`,
			wantStatus: LookupAmbiguous,
		},
		{
			name:       "customer_mismatch",
			status:     http.StatusOK,
			body:       `{"header":{"status":0},"body":{"source":{"table":{"cols":[{"id":"htbh"},{"id":"khmc"},{"id":"ord"}],"rows":[["SO-1","另一客户",88]],"page":{"recordcount":1}}}}}`,
			wantStatus: LookupCustomerMismatch,
		},
		{
			name:       "incomplete_pagination",
			status:     http.StatusOK,
			body:       `{"header":{"status":0},"body":{"source":{"table":{"cols":[{"id":"htbh"},{"id":"khmc"},{"id":"ord"}],"rows":[["SO-1","模拟客户",88]],"page":{"recordcount":51}}}}}`,
			wantStatus: LookupIncompletePagination,
		},
		{
			name:       "missing_page_total_is_incomplete",
			status:     http.StatusOK,
			body:       `{"header":{"status":0},"body":{"source":{"table":{"cols":[{"id":"htbh"},{"id":"khmc"},{"id":"ord"}],"rows":[],"page":{}}}}}`,
			wantStatus: LookupIncompletePagination,
		},
		{
			name:       "conflicting_recordcount_and_total",
			status:     http.StatusOK,
			body:       `{"header":{"status":0},"body":{"source":{"table":{"cols":[{"id":"htbh"},{"id":"khmc"},{"id":"ord"}],"rows":[["SO-1","模拟客户",88]],"page":{"recordcount":1,"total":2}}}}}`,
			wantStatus: LookupInvalidEnvelope,
			wantErr:    true,
		},
		{
			name:       "duplicate_key_invalid_envelope",
			status:     http.StatusOK,
			body:       `{"header":{"status":0},"body":{"source":{"table":{"cols":[],"rows":[],"rows":[]}}}}`,
			wantStatus: LookupInvalidEnvelope,
			wantErr:    true,
		},
		{
			name:       "session_expired_with_empty_body_string",
			status:     http.StatusOK,
			body:       `{"header":{"status":15},"body":""}`,
			wantStatus: LookupTransportFailed,
			wantErr:    true,
		},
		{
			name:       "gateway_504_transport_failed",
			status:     http.StatusGatewayTimeout,
			body:       `<html>504</html>`,
			wantStatus: LookupTransportFailed,
			wantErr:    true,
		},
	}

	for _, tc := range cases {
		test.Run(tc.name, func(sub *testing.T) {
			_, contracts, _ := contractEnvelopeFixture(sub, func(writer http.ResponseWriter, req *http.Request) {
				writer.WriteHeader(tc.status)
				_, _ = io.WriteString(writer, tc.body)
			})
			result, wire, err := contracts.LookupContractEnvelope(sub.Context(), envelopeTestToken, "order-1", "SO-1", "模拟客户")
			if tc.wantErr && err == nil {
				sub.Fatalf("expected error for %s, got nil (result=%+v)", tc.name, result)
			}
			if !tc.wantErr && err != nil {
				sub.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
			if result.Status != tc.wantStatus {
				sub.Fatalf("status mismatch: got %s want %s (detail=%s wire=%s)", result.Status, tc.wantStatus, result.Detail, wire.TransportOutcome)
			}
			if tc.wantOrd > 0 && result.RemoteOrd != tc.wantOrd {
				sub.Fatalf("remote ord mismatch: got %d want %d", result.RemoteOrd, tc.wantOrd)
			}
			if tc.wantStatus == LookupAmbiguous && len(result.CandidateOrds) != 2 {
				sub.Fatalf("expected 2 candidate ords, got %+v", result.CandidateOrds)
			}
		})
	}
}

func TestContractEnvelopeSanitizedAuditAndNoLeakage(test *testing.T) {
	const rawPayloadSecret = "RAW-CUSTOMER-SECRET-PAYLOAD-4242"
	var auditMu sync.Mutex
	var auditEvents []Object
	catalog, _, _ := contractEnvelopeFixture(test, func(writer http.ResponseWriter, req *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(writer, `{"Code":200,"Msg":"OK","Data":{"Ord":7,"Remark":%q}}`, rawPayloadSecret)
	})
	catalog.envelopeAudit = func(event string, data Object) {
		auditMu.Lock()
		defer auditMu.Unlock()
		auditEvents = append(auditEvents, Object{"event": event, "data": data})
	}

	wire, err := catalog.ReadEnvelope(test.Context(), ContractEndpoint{
		Kind:    ContractEndpointDetail,
		Method:  http.MethodPost,
		Path:    contractDetailPath + "?session=" + envelopeTestToken,
		Token:   envelopeTestToken,
		OrderID: "SO-AUDIT-1",
	}, ContractEnvelopeRequest{Body: Object{"ord": 7, "session": envelopeTestToken}})
	if err != nil {
		test.Fatalf("unexpected error: %v", err)
	}

	wireJSON, err := json.Marshal(wire)
	if err != nil {
		test.Fatal(err)
	}
	auditMu.Lock()
	auditJSON, err := json.Marshal(auditEvents)
	auditMu.Unlock()
	if err != nil {
		test.Fatal(err)
	}

	for _, forbidden := range []string{envelopeTestBearer, envelopeTestToken, rawPayloadSecret, "Bearer "} {
		if strings.Contains(string(wireJSON), forbidden) {
			test.Fatalf("wire JSON leaked %q: %s", forbidden, string(wireJSON))
		}
		if strings.Contains(string(auditJSON), forbidden) {
			test.Fatalf("audit JSON leaked %q: %s", forbidden, string(auditJSON))
		}
	}
	if len(auditEvents) != 1 {
		test.Fatalf("expected 1 audit event, got %d", len(auditEvents))
	}
	data := Obj(auditEvents[0]["data"])
	if Str(data["endpoint"]) != contractDetailPath {
		test.Fatalf("expected query string stripped from audit endpoint, got %q", Str(data["endpoint"]))
	}
	if Str(data["request_digest"]) != wire.RequestDigest || Str(data["raw_digest"]) != wire.RawDigest {
		test.Fatalf("audit digests mismatch: data=%+v wire=%+v", data, wire)
	}
}

func TestContractEnvelopeGeneralCatalogUnaffected(test *testing.T) {
	var rawHits, loginHits, custHits, prodHits, bizHits, logHits atomic.Int64
	catalog, _, _ := contractEnvelopeFixture(test, func(writer http.ResponseWriter, req *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/webapi/v3/ov1/login":
			loginHits.Add(1)
			_, _ = io.WriteString(writer, `{"header":{"status":"0","session":"catalog-ok-session"}}`)
		case catalogCustomers:
			custHits.Add(1)
			_, _ = io.WriteString(writer, catalogTestCustomers)
		case catalogProducts:
			prodHits.Add(1)
			_, _ = io.WriteString(writer, catalogTestProducts)
		case "/v1/price-schemes", "/v1/price-schemes/lookup":
			_, _ = io.WriteString(writer, `{"ok":true,"schemes":[],"items":[]}`)
		case "/sysa/mobilephone/salesmanage/custom/add.asp":
			_, _ = io.WriteString(writer, `{"header":{"status":0},"body":{"bill":{"value":"1","groups":[{"fields":[{"id":"code","value":" D1 "},{"id":"where","text":" 模拟地址 "}]}]}}}`)
		case catalogBusinessPath:
			bizHits.Add(1)
			_, _ = io.WriteString(writer, `{"options":[{"value":"正常","label":"正常"},{"value":"赠送","label":"赠送"},{"value":"促销","label":"促销"}]}`)
		case "/v1/logistics-companies":
			logHits.Add(1)
			_, _ = io.WriteString(writer, `{"companies":[{"id":1,"name":"顺丰","enabled":true},{"id":2,"name":"德邦","enabled":true}],"fetched_at":"now"}`)
		case "/v1/raw":
			rawHits.Add(1)
			_, _ = io.WriteString(writer, `<html>模拟</html>`)
		default:
			http.NotFound(writer, req)
		}
	})

	session, err := catalog.Login(test.Context(), "staff", "pw")
	if err != nil || session != "catalog-ok-session" {
		test.Fatalf("Login failed: session=%q err=%v", session, err)
	}
	customer, err := catalog.Customer(test.Context(), 1, true)
	if err != nil || Str(customer["name"]) != "模拟客户" {
		test.Fatalf("Customer failed: %+v err=%v", customer, err)
	}
	products, err := catalog.Products(test.Context(), 1, nil, true)
	if err != nil || len(products) != 2 {
		test.Fatalf("Products failed: len=%d err=%v", len(products), err)
	}
	biz := catalog.BusinessTypes(test.Context(), true)
	if biz["degraded"] == true || len(Objects(biz["options"])) != 3 {
		test.Fatalf("BusinessTypes failed: %+v", biz)
	}
	logistics := catalog.Logistics(test.Context(), true)
	if logistics["degraded"] == true || len(Objects(logistics["options"])) != 2 {
		test.Fatalf("Logistics failed: %+v", logistics)
	}
	doc, err := catalog.Bridge(test.Context(), http.MethodGet, "/v1/raw", "", nil)
	if err != nil || Str(doc["raw"]) != "<html>模拟</html>" {
		test.Fatalf("Bridge /v1/raw failed: %+v err=%v", doc, err)
	}
	if loginHits.Load() < 1 || custHits.Load() < 1 || prodHits.Load() < 1 || bizHits.Load() < 1 || logHits.Load() < 1 || rawHits.Load() != 1 {
		test.Fatalf("unexpected hit counts login=%d cust=%d prod=%d biz=%d log=%d raw=%d",
			loginHits.Load(), custHits.Load(), prodHits.Load(), bizHits.Load(), logHits.Load(), rawHits.Load())
	}
}

func TestContractPreflightDefaultVsSimulatedPositiveControl(test *testing.T) {
	baseIntent := func(entry ContractEntryMode) FrozenIntent {
		return FrozenIntent{
			ProtocolVersion:       2,
			Instance:              "http://127.0.0.1:8080",
			OrderID:               "order-1",
			MappingVersion:        "sim:verified",
			OrderNumber:           "SO-1",
			EntryMode:             entry,
			HasMappedDetailFields: true,
			Customer: FrozenCustomerIdentity{
				LocalCustomerID:          1,
				CustomerName:             "模拟客户",
				TrustedRemoteCustomerID:  7,
				RemoteCustomerIDVerified: true,
			},
		}
	}

	test.Run("default_config_unknown_attribution_fail_closed_all_entries", func(sub *testing.T) {
		profile := DefaultContractCapabilityProfile("http://127.0.0.1:8080")
		if profile.UpstreamUniqueHTIDProof || profile.ExclusiveDetailWriteProof || profile.ExclusiveShippingWriteProof {
			sub.Fatal("default capability profile must never enable unique or exclusive flags")
		}
		for _, entry := range []ContractEntryMode{ContractEntryDirectCreate, ContractEntryFinanceApprove, ContractEntryApprovedSubmit} {
			decision := EvaluateContractPreflight(profile, baseIntent(entry))
			if decision.Allowed {
				sub.Fatalf("entry %s: default unknown attribution must be rejected pre-add/pre-approve", entry)
			}
			if entry == ContractEntryDirectCreate && decision.HoldStatus != "pending_approval" {
				sub.Fatalf("direct_create must hold pending_approval/draft instead of approved, got %q", decision.HoldStatus)
			}
			if entry == ContractEntryFinanceApprove && decision.HoldStatus != "pending_approval" {
				sub.Fatalf("finance_approve must hold pending_approval, got %q", decision.HoldStatus)
			}
			if !strings.Contains(decision.Reason, "当前实例尚未验证合同创建归属，未发起新增") {
				sub.Fatalf("expected clear Chinese attribution reason, got %q", decision.Reason)
			}
		}
	})

	test.Run("default_config_gateway_fabricated_ord_rejected", func(sub *testing.T) {
		profile := DefaultContractCapabilityProfile("http://127.0.0.1:8080")
		profile.AttributionMode = AttributionReceiptOrd
		profile.AttributionProofRef = "sim:receipt_ord"
		profile.GatewayFabricatedOrd = true
		decision := EvaluateContractPreflight(profile, baseIntent(ContractEntryFinanceApprove))
		if decision.Allowed || decision.AttributionMode != AttributionNone {
			sub.Fatalf("gateway fabricated Ord must be rejected, got %+v", decision)
		}
	})

	test.Run("default_config_guessed_customer_id_and_legacy_4637_rejected", func(sub *testing.T) {
		profile := DefaultContractCapabilityProfile("http://127.0.0.1:8080")
		profile.AttributionMode = AttributionReceiptOrd
		profile.AttributionProofRef = "sim:receipt_ord"

		guessedIntent := baseIntent(ContractEntryFinanceApprove)
		profile.ApprovalReadVerified = true
		profile.ProtectedReadMapping = "sim:verified"
		guessedIntent.Customer.RemoteCustomerIDVerified = false
		guessedIntent.Customer.TrustedRemoteCustomerID = 1
		if decision := EvaluateContractPreflight(profile, guessedIntent); decision.Allowed {
			sub.Fatalf("unverified non-zero customer ID must be rejected: %+v", decision)
		}

		profile4637 := profile
		profile4637.Legacy4637Present = true
		if decision := EvaluateContractPreflight(profile4637, baseIntent(ContractEntryFinanceApprove)); !decision.Allowed {
			sub.Fatalf("legacy 4637 config alone must not block new preflight: %+v", decision)
		}
	})

	test.Run("default_flags_with_trusted_ord_ordinary_readonly_positive_control_and_unwritten_items", func(sub *testing.T) {
		profile := DefaultContractCapabilityProfile("http://127.0.0.1:8080")
		profile.AttributionMode = AttributionReceiptOrd
		if EvaluateContractPreflight(profile, baseIntent(ContractEntryFinanceApprove)).Allowed {
			sub.Fatal("无可信回执凭据不得新增")
		}
		profile.AttributionProofRef = "sim:receipt_ord"

		if EvaluateContractPreflight(profile, baseIntent(ContractEntryFinanceApprove)).Allowed {
			sub.Fatal("缺少审批读取证明仍允许新增")
		}
		profile.ApprovalReadVerified = true
		profile.ProtectedReadMapping = "sim:verified"
		ordinaryDecision := EvaluateContractPreflight(profile, baseIntent(ContractEntryFinanceApprove))
		if !ordinaryDecision.Allowed || !ordinaryDecision.ReadOnlyOrdinary || ordinaryDecision.AllowDetailWrite || ordinaryDecision.AllowShippingWrite {
			sub.Fatalf("expected read-only ordinary positive control, got %+v", ordinaryDecision)
		}

		splitIntent := baseIntent(ContractEntryFinanceApprove)
		splitIntent.HasSplitLines = true
		if splitDecision := EvaluateContractPreflight(profile, splitIntent); splitDecision.Allowed {
			sub.Fatalf("split order must fail-closed under default exclusive=false: %+v", splitDecision)
		}

		shipIntent := baseIntent(ContractEntryFinanceApprove)
		shipIntent.Shipping = ShippingTargetIntent{Selected: true, AddressID: "addr-1", AddressVersion: "v1"}
		shipDecision := EvaluateContractPreflight(profile, shipIntent)
		if shipDecision.Allowed || !shipDecision.CanClearShippingRetry {
			sub.Fatalf("selected shipping must fail-closed with clear-shipping retry hint under default flags: %+v", shipDecision)
		}

		obs := Observation{
			Stage: StageFinal,
			Warnings: []ObservationWarning{
				{Code: "optional_missing_4102", RowID: 101, SnapshotIndex: 0, FieldKey: contractBusiness, Message: "第 1 行 4102 业务类型未写入"},
				{Code: "optional_missing_logistics", RowID: 0, SnapshotIndex: -1, FieldKey: "logistics_company", Message: "物流公司未写入"},
				{Code: "optional_missing_rebate", RowID: 0, SnapshotIndex: -1, FieldKey: "rebate_amount", Message: "返利金额字段未写入"},
			},
		}
		if RequiresFreezeForObservation(obs) {
			sub.Fatal("never-confirmed optional warnings without blockers/conflicts must not freeze")
		}
		items := ExtractUnwrittenItems(obs)
		if len(items) != 3 || items[0].Category != "business_type" || items[1].Category != "logistics" || items[2].Category != "rebate_policy" {
			sub.Fatalf("unexpected extracted unwritten items: %+v", items)
		}

		conflictObs := Observation{
			Stage: StageFirst,
			Blockers: []ObservationBlocker{
				{Code: "ordinary_category_conflict", FatalFreeze: true, RowID: 101, SnapshotIndex: 0, FieldKey: contractBusiness, Message: "人工分类为促销，与目标正常冲突"},
			},
		}
		if !RequiresFreezeForObservation(conflictObs) {
			sub.Fatal("ordinary opposite manual value must freeze")
		}
		postConfirmLoss := Observation{
			Stage: StageFinal,
			Delta: ObservationDelta{ToStage: StageFinal, HasChanges: true, HasConflicts: true},
		}
		if !RequiresFreezeForObservation(postConfirmLoss) {
			sub.Fatal("post-confirmation disappearance or drift must freeze")
		}
	})

	test.Run("simulated_positive_control_shipping_5field_binding_and_post_confirm_freeze", func(sub *testing.T) {
		profile := ContractCapabilityProfile{
			Instance:                    "http://127.0.0.1:8080",
			ProtocolVersion:             2,
			AttributionMode:             AttributionReceiptOrd,
			AttributionProofRef:         "sim:receipt_ord",
			ApprovalReadVerified:        true,
			ProtectedReadMapping:        "sim:verified",
			ExclusiveDetailWriteProof:   true,
			ShippingProtocolAvailable:   true,
			ExclusiveShippingWriteProof: true,
			RequiredSplitMappingsReady:  true,
		}
		intent := baseIntent(ContractEntryFinanceApprove)
		intent.HasSplitLines = true
		intent.Shipping = ShippingTargetIntent{Selected: true, AddressID: "addr-1", AddressVersion: "v2"}
		decision := EvaluateContractPreflight(profile, intent)
		if !decision.Allowed || !decision.AllowDetailWrite || !decision.AllowShippingWrite {
			sub.Fatalf("expected simulated positive control allowed, got %+v", decision)
		}

		verifiedField := func(name, val string) ShippingFieldVerification {
			return ShippingFieldVerification{Field: name, Expected: val, Observed: val, State: FieldStateValid, Verified: true}
		}
		goodBinding := &ShippingVerificationBinding{
			OrderID:                "order-1",
			RemoteOrd:              77,
			AddressID:              "addr-1",
			AddressVersion:         "v2",
			Status:                 "verified",
			Recipient:              verifiedField("recipient", "张三"),
			Mobile:                 verifiedField("mobile", "13800000000"),
			Phone:                  verifiedField("phone", ""),
			Address:                verifiedField("address", "上海浦东"),
			PostalCode:             verifiedField("postal_code", "200120"),
			FinalObservationSeq:    4,
			FinalObservationDigest: "digest-final-4",
		}
		if err := ValidateShippingVerificationForAttach(intent, 77, goodBinding); err != nil {
			sub.Fatalf("valid 5-field binding rejected: %v", err)
		}

		if err := ValidateShippingVerificationForAttach(intent, 77, nil); err == nil {
			sub.Fatal("nil shipping binding must be rejected")
		}
		pending := *goodBinding
		pending.Status = "pending_verification"
		if err := ValidateShippingVerificationForAttach(intent, 77, &pending); err == nil {
			sub.Fatal("pending_verification must be rejected")
		}
		notSet := *goodBinding
		notSet.Status = "not_set"
		if err := ValidateShippingVerificationForAttach(intent, 77, &notSet); err == nil {
			sub.Fatal("not_set must be rejected")
		}
		wrongOrder := *goodBinding
		wrongOrder.OrderID = "order-other"
		if err := ValidateShippingVerificationForAttach(intent, 77, &wrongOrder); err == nil {
			sub.Fatal("cross-order shipping binding must be rejected")
		}
		wrongOrd := *goodBinding
		wrongOrd.RemoteOrd = 78
		if err := ValidateShippingVerificationForAttach(intent, 77, &wrongOrd); err == nil {
			sub.Fatal("mismatched remote_ord shipping binding must be rejected")
		}
		wrongVersion := *goodBinding
		wrongVersion.AddressVersion = "v1"
		if err := ValidateShippingVerificationForAttach(intent, 77, &wrongVersion); err == nil {
			sub.Fatal("mismatched address_version shipping binding must be rejected")
		}
		unverifiedPostal := *goodBinding
		unverifiedPostal.PostalCode.Verified = false
		if err := ValidateShippingVerificationForAttach(intent, 77, &unverifiedPostal); err == nil {
			sub.Fatal("unverified postal_code field must be rejected")
		}
		drifted := *goodBinding
		drifted.PostConfirmDrift = true
		if err := ValidateShippingVerificationForAttach(intent, 77, &drifted); err == nil {
			sub.Fatal("post-confirmation drift must freeze and reject attach")
		}
	})
}
