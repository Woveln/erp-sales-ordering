//go:build contractloopback

package sales

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"time"
)

func init() { configureContractNegotiation = configureContractLoopback }

func configureContractLoopback(service *contractService) error {
	path := os.Getenv("SALES_CONTRACT_LOOPBACK_MANIFEST")
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	manifest, err := decodeStrictEnvelopeJSONObject(raw)
	if err != nil {
		return fmt.Errorf("合同模拟启动清单无效")
	}
	base, _ := manifest["bridge"].(string)
	instance, _ := manifest["instance"].(string)
	token, _ := manifest["token"].(string)
	parsed, err := url.Parse(base)
	id, problem := canonicalUUID(instance)
	if err != nil || parsed.Hostname() != "127.0.0.1" || base != "http://127.0.0.1:"+parsed.Port() || problem != "" || id != instance || token == "" || !catalogPrintable(token) {
		return fmt.Errorf("合同模拟启动清单来源无效")
	}
	port, err := strconv.ParseUint(parsed.Port(), 10, 16)
	if err != nil || port == 0 {
		return fmt.Errorf("合同模拟端口无效")
	}
	catalog, ok := service.app.Catalog.(*catalogService)
	if !ok || catalog.URL() != base || catalog.bearer != token {
		return fmt.Errorf("合同模拟源与档案服务不符")
	}
	client := catalogClient()
	client.Timeout = 4 * time.Second
	service.creationSource = storeHash([]string{base, instance, "loopback", "mobile.customer.ord"})
	generation := catalog.SourceGeneration()
	service.querySubmission = func(ctx context.Context, key detailSubmissionIntent) bool {
		if catalog.SourceGeneration() != generation || !catalog.ContractOriginOK() || key.Instance != instance {
			return false
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+key.path()+"/"+key.ID, nil)
		if err != nil {
			return false
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Cache-Control", "no-store")
		response, err := client.Do(request)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		kind, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if err != nil || kind != "application/json" || len(response.Header.Values("Content-Type")) != 1 || len(response.Header.Values("Cache-Control")) != 1 || response.Header.Get("Cache-Control") != "no-store" {
			return false
		}
		raw, err := io.ReadAll(io.LimitReader(response.Body, 65537))
		if err != nil || len(raw) > 65536 {
			return false
		}
		doc, err := decodeStrictEnvelopeJSONObject(raw)
		return err == nil && catalog.SourceGeneration() == generation && key.confirmed(response.StatusCode, doc)
	}
	service.negotiate = func(ctx context.Context) (contractProof, error) {
		reject := FailCode(409, "attribution_unverifiable", "当前实例尚未验证合同创建归属，请核对原单")
		if catalog.URL() != base || !catalog.ContractOriginOK() || catalog.SourceGeneration() != generation {
			return contractProof{}, reject
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/v1/contracts/capabilities", nil)
		if err != nil {
			return contractProof{}, reject
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Cache-Control", "no-store")
		response, err := client.Do(request)
		if err != nil {
			return contractProof{}, reject
		}
		defer response.Body.Close()
		contentType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
		if err != nil || response.StatusCode != 200 || contentType != "application/json" || len(response.Header.Values("Content-Type")) != 1 || len(response.Header.Values("Cache-Control")) != 1 || response.Header.Get("Cache-Control") != "no-store" {
			return contractProof{}, reject
		}
		body, err := io.ReadAll(io.LimitReader(response.Body, 65537))
		if err != nil || len(body) > 65536 {
			return contractProof{}, reject
		}
		doc, err := decodeStrictEnvelopeJSONObject(body)
		if err != nil {
			return contractProof{}, reject
		}
		expiry, err := time.Parse(time.RFC3339, Str(doc["expires_at"]))
		now := time.Now()
		_, offset := expiry.Zone()
		if err != nil || offset != 0 || !expiry.After(now) || expiry.After(now.Add(300*time.Second)) {
			return contractProof{}, reject
		}
		delete(doc, "expires_at")
		expected := Object{
			"schema": "contract-capabilities/v1", "instance": instance, "tenant": "loopback", "environment": "simulator", "issuer": "shipping-loopback", "revision": "1", "proof_ref": "loopback/receipt/v1",
			"create":   Object{"mode": "receipt_ord"},
			"customer": Object{"namespace": "mobile.customer.ord", "selector": "CompanyId", "receipt_id": "Data.CompanyId", "detail_id": "Data.CompanyId"},
			"approval": Object{"source": "Data.SpStatus", "status_map_version": "approval/v1"},
			"detail":   Object{"read_schema": "contract-detail/v1", "write_guard": "none", "proof_ref": ""},
			"shipping": Object{"version": "shipping-addresses/v1", "list": true, "read": true, "write_guard": "none", "proof_ref": ""},
		}
		guard := ""
		if _, present := Obj(doc["approval"])["required"]; present {
			Obj(expected["approval"])["required"] = false
		}
		completionSchema := ""
		if value, exists := doc["completion"]; exists {
			schema, valid := Obj(value)["submission_schema"].(string)
			if !valid || schema != "" && schema != completionSubmissionSchema {
				return contractProof{}, reject
			}
			completionSchema = schema
			expected["completion"] = Object{"submission_schema": schema, "write_guard": "none"}
		}
		submissionSchema := ""
		if schema, present := Obj(doc["detail"])["submission_schema"]; present {
			if schema != "" && schema != detailSubmissionSchema {
				return contractProof{}, reject
			}
			submissionSchema, _ = schema.(string)
			Obj(expected["detail"])["submission_schema"] = schema
		}
		if Obj(doc["shipping"])["write_guard"] == "atomic_version" {
			guard = "loopback/shipping/atomic/v1"
			Obj(expected["shipping"])["write_guard"] = "atomic_version"
			Obj(expected["shipping"])["proof_ref"] = guard
		}
		if storeHash(doc) != storeHash(expected) || catalog.SourceGeneration() != generation {
			return contractProof{}, reject
		}
		return contractProof{CompletionSchema: completionSchema, DetailSubmissionSchema: submissionSchema, ShippingGuard: guard, Instance: instance, Tenant: "loopback", Namespace: "mobile.customer.ord", Reference: "loopback/receipt/v1", SemanticDigest: storeHash(doc)}, nil
	}
	shipping := service.app.shippingClient()
	shipping.isolatedWriteProof = func(ctx context.Context, caps Object) bool {
		if shipping.configuredBase() != base || caps["simulator"] != true || caps["contract_version"] != "shipping-addresses/v1" || caps["trusted_creation_enabled"] != false || caps["observation_enabled"] != true {
			return false
		}
		if read, present := caps["contract_read_enabled"]; present && read != true {
			return false
		}
		proof, err := service.negotiate(ctx)
		return err == nil && proof.ShippingGuard == "loopback/shipping/atomic/v1"
	}
	return nil
}
