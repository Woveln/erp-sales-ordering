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
	register := func(path string, account bool, handler Handler) {
		routes[path] = func(writer http.ResponseWriter, req *http.Request, user Identity) error {
			if !user.Admin {
				return Fail(403, "只有管理员可以修改和查看规则")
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
	register("POST "+policy+"{kind}", false, app.importDirect)
	register("POST "+policy+"{kind}/preview", true, app.importBatch(false))
	register("POST "+policy+"{kind}/confirm", true, app.importBatch(true))
	register("GET "+policy+"{kind}/batches/{batch_id}", true, app.importStatus)
	register("POST "+policy+"{kind}/batches/{batch_id}/close", true, app.importStatus)
	register("GET "+policy+"customer-policies/template", false, importTemplateCSV("customer-policies-import.csv", importCombinedTemplateCSV()))
	register("GET "+policy+"customer-policies/template.xlsx", true, app.importTemplateXLSX)
	register("POST "+policy+"customer-policies/parse-xlsx", true, importParseXLSX)
	register("GET "+freight+"template", false, importTemplateCSV("freight-import-template.csv", importFreightTemplate))
	register("POST "+freight+"preview", false, app.importFreight(false))
	register("POST "+freight+"confirm", false, app.importFreight(true))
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

func (input importRequest) build(ctx context.Context, tx *sql.Tx, rows []importCSVRow, issues []importIssue, directory *importDirectory, source string, options Object) (*importPlan, error) {
	var plan *importPlan
	var err error
	if input.kind == "customer-policies" {
		plan, err = importBuildUnifiedPlan(ctx, tx, rows, directory, input.overwrite, options)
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
		var options Object
		generation := uint64(0)
		if catalog, ok := app.Catalog.(interface{ SourceGeneration() uint64 }); ok {
			generation = catalog.SourceGeneration()
		}
		if input.kind == "customer-policies" {
			needsOptions := false
			for _, row := range rows {
				for _, column := range importSplitColumns {
					if importRowText(row, column[0]) != "" || importRowText(row, column[1]) != "" {
						needsOptions = true
						break
					}
				}
				if needsOptions {
					break
				}
			}
			if needsOptions && app.Catalog != nil {
				options, err = importBusinessTypes(ctx, app.Catalog)
				if err != nil {
					// Keep the preview token contract: unavailable options become a
					// stale confirmation (and never a rule write), while a preview
					// still returns structured issues for the user to correct.
					options = Object{"degraded": true, "options": []any{}}
				}
			}
			if needsOptions {
				if catalog, ok := app.Catalog.(interface{ SourceGeneration() uint64 }); ok && catalog.SourceGeneration() != generation {
					failure := Fail(409, "智邦连接已变更，请重新预检")
					if confirm {
						if receipt, replayErr := input.replayAfterFailure(ctx, failure, app.DB); replayErr == nil && receipt != nil {
							return importRespond(writer, input.actor, receipt, true)
						} else if replayErr != nil {
							return replayErr
						}
					}
					return failure
				}
			}
		}
		directory, source, unlock, err := importLoadDirectory(ctx, app, importLegacyNeedsDirectory(input.kind, rows), true)
		if err != nil {
			if confirm {
				if receipt, replayErr := input.replayAfterFailure(ctx, err, app.DB); replayErr == nil && receipt != nil {
					return importRespond(writer, input.actor, receipt, true)
				} else if replayErr != nil {
					return replayErr
				}
			}
			return err
		}
		defer unlock()
		if input.kind == "customer-policies" {
			if catalog, ok := app.Catalog.(interface{ SourceGeneration() uint64 }); ok && catalog.SourceGeneration() != generation {
				failure := Fail(409, "智邦连接已变更，请重新预检")
				if confirm {
					if receipt, replayErr := input.replayAfterFailure(ctx, failure, app.DB); replayErr == nil && receipt != nil {
						return importRespond(writer, input.actor, receipt, true)
					} else if replayErr != nil {
						return replayErr
					}
				}
				return failure
			}
		}
		tx, err := app.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if confirm {
			receipt, err := input.replay(ctx, tx)
			if err != nil {
				return err
			}
			if receipt != nil {
				if err := tx.Commit(); err != nil {
					return err
				}
				return importRespond(writer, input.actor, receipt, true)
			}
		}
		plan, err := input.build(ctx, tx, rows, issues, directory, source, options)
		if err != nil {
			return err
		}
		if !confirm {
			if err := tx.Commit(); err != nil {
				return err
			}
			return JSON(writer, 200, plan.previewResponse())
		}
		receipt := &importReceipt{BatchID: input.id, Kind: input.kind, Status: "rejected", Code: "preview_stale", Message: "文件或相关档案、规则已变更，请重新预检整份文件", Issues: plan.Issues}
		if plan.verifyToken(input.token) {
			if err := plan.writeChanges(ctx, tx, input.actor, input.id); err != nil {
				return err
			}
			receipt.Status, receipt.Code, receipt.Message = "succeeded", "committed", "导入已完成"
			receipt.Count = len(plan.Changes)
			receipt.Created = int(Int(plan.Counts["created"]))
			receipt.Overwritten = int(Int(plan.Counts["overwritten"]))
			receipt.Unchanged = int(Int(plan.Counts["unchanged"]))
		}
		if err := importStoreReceipt(ctx, tx, input.actor, input.id, input.digest, receipt); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		return importRespond(writer, input.actor, receipt, true)
	}
}
