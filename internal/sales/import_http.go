package sales

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"strings"
)

func RegisterImport(app *App, routes Routes) error {
	register := func(path string, account, schema bool, handler Handler) {
		routes[path] = func(writer http.ResponseWriter, req *http.Request, user Identity) error {
			if !user.Admin {
				return Fail(403, "只有管理员可以修改和查看规则")
			}
			if schema {
				if err := requirePolicySchema(req); err != nil {
					return err
				}
			}
			if account {
				values := req.Header.Values("X-Policy-Expected-Account")
				if len(values) == 0 || len(values) == 1 && values[0] == "" {
					return JSON(writer, 409, Object{"code": "import_account_required", "error": "请刷新页面后重新打开导入，已有批次请用原账号查询。"})
				}
				if len(values) != 1 || values[0] != base64.RawURLEncoding.EncodeToString([]byte(user.Username)) {
					return JSON(writer, 409, Object{"code": "import_account_mismatch", "error": "登录账号已变更，请在本标签页重新登录原账号后查询原批次。"})
				}
			}
			return handler(writer, req, user)
		}
	}
	const policy = "/api/admin/policy-import/"
	const freight = "/api/admin/freight/import/"
	register("POST "+policy+"{kind}", false, true, app.importDirect)
	register("POST "+policy+"{kind}/preview", true, false, app.importBatch(false))
	register("POST "+policy+"{kind}/confirm", true, true, app.importBatch(true))
	register("GET "+policy+"{kind}/batches/{batch_id}", true, false, app.importStatus)
	register("POST "+policy+"{kind}/batches/{batch_id}/close", true, false, app.importStatus)
	register("GET "+policy+"customer-policies/template", false, false, importTemplateCSV("customer-policies-import.csv", importCombinedTemplateCSV()))
	register("GET "+policy+"customer-policies/template.xlsx", true, false, app.importTemplateXLSX)
	register("POST "+policy+"customer-policies/parse-xlsx", true, false, importParseXLSX)
	register("GET "+freight+"template", false, false, importTemplateCSV("freight-import-template.csv", importFreightTemplate))
	register("POST "+freight+"preview", false, false, app.importFreight(false))
	register("POST "+freight+"confirm", false, true, app.importFreight(true))
	return nil
}

func importTemplateCSV(name, body string) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		writer.Header().Set("Content-Type", "text/csv; charset=utf-8")
		writer.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
		writer.Header().Set("Cache-Control", "no-store")
		writer.Write([]byte(body))
		return nil
	}
}

func importBatchKind(kind string) bool {
	return kind == "customer-policies" || kind == "rebate-rules" || kind == "gift-rules"
}

func importRespond(writer http.ResponseWriter, actor string, receipt *importReceipt, confirm bool) error {
	status := 200
	if confirm && receipt.Status == "rejected" {
		status = 409
	}
	return JSON(writer, status, struct {
		Actor string `json:"actor"`
		*importReceipt
	}{actor, receipt})
}

func (app *App) importStatus(writer http.ResponseWriter, req *http.Request, user Identity) error {
	ctx, actor, kind := req.Context(), user.Username, req.PathValue("kind")
	if !importBatchKind(kind) {
		return Missing("未知的政策导入类型")
	}
	id, err := importValidateBatchID(req.PathValue("batch_id"))
	if err != nil {
		return err
	}
	var db orderReader = app.DB
	var tx *sql.Tx
	if req.Method == http.MethodPost {
		tx, err = app.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		db = tx
	}
	_, receipt, err := importLoadReceipt(ctx, db, actor, id)
	if err != nil {
		return err
	}
	if receipt == nil {
		if tx == nil {
			return JSON(writer, 404, Object{"code": "batch_pending", "actor": actor, "kind": kind, "batch_id": id, "error": "该批次尚无最终结果"})
		}
		receipt = &importReceipt{BatchID: id, Kind: kind, Status: "rejected", Code: "batch_closed", Message: "批次已结束，未导入任何规则", Issues: []importIssue{}}
		if err := importStoreReceipt(ctx, tx, actor, id, "", receipt); err != nil {
			return err
		}
	} else if receipt.Kind != kind {
		return Conflict("批次号已用于其他请求，请核对原批次结果")
	}
	if tx != nil {
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return importRespond(writer, actor, receipt, false)
}

type importRequest struct {
	actor, kind, csv, id, token, digest, fileDigest string
	overwrite                                       bool
}

func importReadRequest(req *http.Request, actor string, confirm bool) (importRequest, error) {
	input := importRequest{actor: actor, kind: req.PathValue("kind")}
	invalid := Bad("请求体格式不正确，请核对字段名称与数据类型后重试")
	media, _, _ := mime.ParseMediaType(req.Header.Get("Content-Type"))
	var raw Object
	if media != "application/json" && !strings.HasSuffix(media, "+json") || Body(req, &raw) != nil {
		return input, invalid
	}
	var ok bool
	if input.csv, ok = raw["csv"].(string); !ok {
		return input, invalid
	}
	if value, present := raw["overwrite"]; present {
		if input.overwrite, ok = value.(bool); !ok {
			return input, invalid
		}
	}
	if !importBatchKind(input.kind) {
		return input, Missing("未知的政策导入类型")
	}
	if input.kind != "customer-policies" {
		input.overwrite = false
	}
	input.fileDigest = importDigestHex([]byte(input.csv))
	if !confirm {
		return input, nil
	}
	id, ok := raw["batch_id"].(string)
	if !ok {
		return input, invalid
	}
	if input.token, ok = raw["preview_token"].(string); !ok {
		return input, invalid
	}
	var err error
	if input.id, err = importValidateBatchID(id); err != nil {
		return input, err
	}
	if len(input.csv) > importMaxCSV {
		return input, Bad("CSV 文件最大 512 KB")
	}
	if _, err := hex.DecodeString(input.token); err != nil || len(input.token) != 64 {
		return input, Bad("预检凭证无效，请重新预检")
	}
	data := []any{input.kind, input.fileDigest, input.token}
	if input.kind == "customer-policies" {
		data = []any{data, input.overwrite}
	}
	encoded, _ := json.Marshal(data)
	input.digest = importDigestHex(encoded)
	return input, nil
}

func (input importRequest) replay(ctx context.Context, db orderReader) (*importReceipt, error) {
	digest, receipt, err := importLoadReceipt(ctx, db, input.actor, input.id)
	if err != nil {
		return nil, err
	}
	return importReplay(digest, receipt, input.kind, input.digest)
}

func (input importRequest) replayAfterFailure(ctx context.Context, failure error, db orderReader) (*importReceipt, error) {
	receipt, err := input.replay(ctx, db)
	if err != nil {
		return nil, err
	}
	if receipt != nil {
		return receipt, nil
	}
	return nil, failure
}

// importBusinessTypes is deliberately separate from BusinessTypes: imports
// must read a fresh, source-bound snapshot and never mutate shared cache state.
func importBusinessTypes(ctx context.Context, catalog any) (Object, error) {
	if reader, ok := catalog.(interface {
		ImportBusinessTypes(context.Context) (Object, error)
	}); ok {
		return reader.ImportBusinessTypes(ctx)
	}
	// Narrow test/demonstration catalog adapters may only expose the legacy
	// method. Production catalogService implements the read-only method above.
	if legacy, ok := catalog.(interface {
		BusinessTypes(context.Context, bool) Object
	}); ok {
		result := legacy.BusinessTypes(ctx, true)
		if result == nil || result["degraded"] == true || result["stale"] == true || len(Objects(result["options"])) == 0 {
			return nil, catalogUpstream("智邦业务类型选项暂不可用")
		}
		return result, nil
	}
	return nil, catalogUnavailable()
}

func importSourceChanged(err error) bool {
	if api, ok := err.(*APIError); ok && api.Message == "智邦连接已变更，请重新预检" {
		return true
	}
	return false
}

func (input importRequest) build(ctx context.Context, tx *sql.Tx, rows []importCSVRow, issues []importIssue, directory *importDirectory, source string, options Object, validateOptions bool) (*importPlan, error) {
	var plan *importPlan
	var err error
	if input.kind == "customer-policies" {
		plan, err = importBuildUnifiedPlan(ctx, tx, rows, directory, input.overwrite, options, validateOptions)
	} else {
		plan, err = importBuildLegacyRulesPlan(ctx, tx, input.kind, rows, directory, false)
	}
	if err != nil {
		return nil, err
	}
	plan.Issues = append(plan.Issues, issues...)
	importSortIssues(plan.Issues)
	plan.Actor, plan.FileDigest, plan.Source, plan.Overwrite = input.actor, input.fileDigest, source, input.overwrite
	for _, row := range plan.Rows {
		for _, key := range []string{"product", "gift_product"} {
			id := Int(Obj(row[key])["id"])
			product := directory.productByID[id]
			if product == nil {
				continue
			}
			units := []any{product["unit"]}
			if input.kind == "customer-policies" {
				units = append(units, product["default_unit_id"], product["units"], product["gift_units"])
			}
			if group := directory.mainGroups[id]; group != nil {
				units = append(units, group.targetID, group.target, group.factors)
			}
			plan.Units[fmt.Sprint(id)] = units
		}
	}
	return plan, nil
}

func (app *App) importBatch(confirm bool) Handler {
	return func(writer http.ResponseWriter, req *http.Request, user Identity) error {
		ctx := req.Context()
		input, err := importReadRequest(req, user.Username, confirm)
		if err != nil {
			return err
		}
		failOrReplay := func(failure error) error {
			if importSourceChanged(failure) {
				failure = Fail(409, "智邦连接已变更，请重新预检")
			}
			if !confirm {
				return failure
			}
			receipt, replayErr := input.replayAfterFailure(ctx, failure, app.DB)
			if replayErr != nil {
				return replayErr
			}
			if receipt != nil {
				return importRespond(writer, input.actor, receipt, true)
			}
			return failure
		}
		if confirm {
			receipt, err := input.replay(ctx, app.DB)
			if err != nil {
				return err
			}
			if receipt != nil {
				return importRespond(writer, input.actor, receipt, true)
			}
		}
		columns, _ := importColumns(input.kind)
		rows, issues := importParse(input.csv, columns, true)
		needed := importLegacyNeedsDirectory(input.kind, rows)
		hasGen := false
		generation := uint64(0)
		if catalog, ok := app.Catalog.(interface{ SourceGeneration() uint64 }); ok {
			hasGen, generation = true, catalog.SourceGeneration()
		}
		directory, source, err := importFetchDirectory(ctx, app, needed, true)
		if err != nil {
			return failOrReplay(err)
		}
		directory.loadLegacyGroups(ctx, app, rows)
		lockVerified := func() (func(), error) {
			unlock, lockErr := importLockSource(app, needed, source)
			if lockErr != nil {
				return nil, lockErr
			}
			if hasGen && needed {
				if catalog, ok := app.Catalog.(interface{ SourceGeneration() uint64 }); ok && catalog.SourceGeneration() != generation {
					unlock()
					return nil, Fail(409, "智邦连接已变更，请重新预检")
				}
			}
			return unlock, nil
		}
		finalize := func(tx *sql.Tx, unlock func(), plan *importPlan) error {
			if !confirm {
				if err := tx.Commit(); err != nil {
					unlock()
					return err
				}
				unlock()
				return JSON(writer, 200, plan.previewResponse())
			}
			receipt := &importReceipt{BatchID: input.id, Kind: input.kind, Status: "rejected", Code: "preview_stale", Message: "文件或相关档案、规则已变更，请重新预检整份文件", Issues: plan.Issues}
			if plan.verifyToken(input.token) {
				if err := plan.writeChanges(ctx, tx, input.actor, input.id); err != nil {
					_ = tx.Rollback()
					unlock()
					return err
				}
				receipt.Status, receipt.Code, receipt.Message = "succeeded", "committed", "导入已完成"
				receipt.Count = len(plan.Changes)
				receipt.Created = int(Int(plan.Counts["created"]))
				receipt.Overwritten = int(Int(plan.Counts["overwritten"]))
				receipt.Unchanged = int(Int(plan.Counts["unchanged"]))
			}
			if err := importStoreReceipt(ctx, tx, input.actor, input.id, input.digest, receipt); err != nil {
				_ = tx.Rollback()
				unlock()
				return err
			}
			if err := tx.Commit(); err != nil {
				unlock()
				return err
			}
			unlock()
			return importRespond(writer, input.actor, receipt, true)
		}

		// Identify active gifts and explicit splits before fetching remote data.
		unlock, err := lockVerified()
		if err != nil {
			return failOrReplay(err)
		}
		tx, err := app.DB.BeginTx(ctx, nil)
		if err != nil {
			unlock()
			return failOrReplay(err)
		}
		if confirm {
			receipt, replayErr := input.replay(ctx, tx)
			if replayErr != nil {
				_ = tx.Rollback()
				unlock()
				return replayErr
			}
			if receipt != nil {
				if commitErr := tx.Commit(); commitErr != nil {
					unlock()
					return commitErr
				}
				unlock()
				return importRespond(writer, input.actor, receipt, true)
			}
		}
		plan, err := input.build(ctx, tx, rows, issues, directory, source, nil, false)
		if err != nil {
			_ = tx.Rollback()
			unlock()
			return err
		}
		if len(plan.Issues) > 0 || input.kind != "customer-policies" || len(plan.ExplicitSplits) == 0 && len(plan.giftIDs) == 0 {
			return finalize(tx, unlock, plan)
		}
		_ = tx.Rollback()
		unlock()

		// Fetch outside locks and transactions, then recheck the final tiers.
		for id := range plan.giftIDs {
			directory.loadMainGroup(ctx, app, id)
		}
		var options Object
		var optErr error
		if len(plan.ExplicitSplits) > 0 {
			options, optErr = importBusinessTypes(ctx, app.Catalog)
		}
		if hasGen {
			if catalog, ok := app.Catalog.(interface{ SourceGeneration() uint64 }); ok && catalog.SourceGeneration() != generation {
				return failOrReplay(Fail(409, "智邦连接已变更，请重新预检"))
			}
		}
		if optErr != nil {
			if importSourceChanged(optErr) {
				return failOrReplay(optErr)
			}
			if confirm {
				receipt, replayErr := input.replayAfterFailure(ctx, optErr, app.DB)
				if replayErr != nil && replayErr != optErr {
					return replayErr
				}
				if receipt != nil {
					return importRespond(writer, input.actor, receipt, true)
				}
			}
			options = Object{"degraded": true, "options": []any{}}
		}
		unlock2, err := lockVerified()
		if err != nil {
			return failOrReplay(err)
		}
		tx2, err := app.DB.BeginTx(ctx, nil)
		if err != nil {
			unlock2()
			return failOrReplay(err)
		}
		if confirm {
			receipt, replayErr := input.replay(ctx, tx2)
			if replayErr != nil {
				_ = tx2.Rollback()
				unlock2()
				return replayErr
			}
			if receipt != nil {
				if commitErr := tx2.Commit(); commitErr != nil {
					unlock2()
					return commitErr
				}
				unlock2()
				return importRespond(writer, input.actor, receipt, true)
			}
		}
		plan2, err := input.build(ctx, tx2, rows, issues, directory, source, options, true)
		if err != nil {
			_ = tx2.Rollback()
			unlock2()
			return err
		}
		return finalize(tx2, unlock2, plan2)
	}
}
