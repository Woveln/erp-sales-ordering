use super::*;
use crate::contract_write::BUSINESS_TYPE_DBNAME;
use argon2::{Argon2, PasswordHash, PasswordVerifier};
use axum::{
    body::Body,
    http::{Request, header},
    response::Response,
};
use http_body_util::BodyExt;
use std::io::{Cursor, Read};
use tower::ServiceExt;
use zip::ZipArchive;

#[path = "policy_import_http_tests.rs"]
mod policy_import_http;

/// Bridge 明细保存的返回边界：调用方拿到的是拆出来的 report，
/// `bridge_skip_notes` 必须能从这个形状读到跳过原因。
#[test]
fn bridge_detail_save_boundary_exposes_skip_notes() {
    let envelope = serde_json::json!({
        "ok": true,
        "report": {
            "ord": 46, "saved": true, "attempts": 1, "rows": [],
            "notes": ["明细列 sysIcusIInheritIdIidI9999 已跳过"]
        }
    });
    let report = catalog::detail_fields_report(envelope).expect("信封合法时应返回 report");
    assert!(report.get("ok").is_none(), "调用方拿到的是 report 本身");
    assert_eq!(report["saved"], serde_json::json!(true));
    assert_eq!(
        contract_write::bridge_skip_notes(&report),
        vec!["明细列 sysIcusIInheritIdIidI9999 已跳过".to_owned()]
    );

    // 没有跳过项：不产生告警。
    let clean = catalog::detail_fields_report(serde_json::json!({
        "ok": true, "report": {"ord": 46, "saved": true, "attempts": 1, "rows": []}
    }))
    .expect("信封合法时应返回 report");
    assert!(contract_write::bridge_skip_notes(&clean).is_empty());

    // Bridge 没确认保存：报错，不返回半成品 report。
    assert!(
        catalog::detail_fields_report(serde_json::json!({
            "ok": true, "report": {"ord": 46, "saved": false}
        }))
        .is_err()
    );
}

#[tokio::test]
async fn typed_rebates_are_calculated_and_reported_independently() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "tester".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let router = app(
        AppState {
            db: db.clone(),
            catalog: Catalog::Demo,
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::from("web/dist"),
    );
    let cookie = format!("sales_session={token}");
    let response = respond_with_cookie(
        &router,
        "/api/admin/rebate-types",
        Some(json!({"name":"陈列费"})),
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::OK);
    let kind: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    let kind_id = kind["id"].as_i64().unwrap();
    for (id, rate) in [
        (1, json!({"rate_bps":200,"per_unit_cents":null})),
        (kind_id, json!({"rate_bps":0,"per_unit_cents":125})),
    ] {
        assert_eq!(
            respond_with_cookie(
                &router,
                &format!("/api/admin/rebate-policies/1/1/{id}"),
                Some(rate),
                Some(&cookie)
            )
            .await
            .status(),
            StatusCode::NO_CONTENT
        );
    }
    let id = Uuid::new_v4().to_string();
    let mut input = json!({"request_id":id,"customer_id":1,"header":{
        "invoice_type":"模拟票据","invoice_tax_rate":13,"discount_value":1000
    },"items":[{"product_id":1,"quantity":10}]});
    let response =
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await;
    assert_eq!(response.status(), StatusCode::OK);
    let quote: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(quote["rebate_by_type"], json!({"1":1820,"2":1250}));
    assert_eq!(quote["rebate_cents"], 3070);
    input["expected"] = quote;
    assert_eq!(
        respond_with_cookie(&router, "/api/orders", Some(input), Some(&cookie))
            .await
            .status(),
        StatusCode::OK
    );
    assert_eq!(
        respond_with_cookie(
            &router,
            &format!("/api/orders/{id}/actions"),
            Some(json!("approve")),
            Some(&cookie)
        )
        .await
        .status(),
        StatusCode::OK
    );
    let response = respond_with_cookie(&router, "/api/rebates", None, Some(&cookie)).await;
    assert_eq!(response.status(), StatusCode::OK);
    let report: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(report["types"][1]["name"], "陈列费");
    assert_eq!(
        report["customers"][0]["by_type"],
        json!({"1":1820,"2":1250})
    );
    assert_eq!(
        report["customers"][0]["entries"][0]["by_type"],
        json!({"1":1820,"2":1250})
    );
}

#[tokio::test]
async fn document_invoice_type_is_chosen_per_order_and_ignores_product_tax_fields() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {
                    "found": false,
                    "effective_now": false,
                    "price_e4": serde_json::Value::Null,
                }}),
            ));
        }
        let (columns, row) = if path.ends_with("/custom/list.asp") {
            (vec!["customer_id", "customer_name"], json!([1, "测试客户"]))
        } else {
            assert!(path.ends_with("/product/billlist.asp"));
            (
                vec![
                    "product_id",
                    "product_code",
                    "product_name",
                    "unit",
                    "price",
                    "tax",
                    "invoice_type",
                ],
                json!([1, "SKU-1", "测试商品", "箱", 12, 999, "档案中的商品票种"]),
            )
        };
        Ok((
            StatusCode::OK,
            json!({"header":{"status":0},"body":{"source":{"table":{
                "cols":columns.into_iter().map(|id|json!({"id":id})).collect::<Vec<_>>(),
                "rows":[row],"page":{"recordcount":1}
            }}}}),
        ))
    });
    let product = catalog
        .products(1, &[1], "", catalog::CatalogRead::Cached)
        .await
        .unwrap()
        .remove(0);
    let product_json = serde_json::to_value(&product).unwrap();
    assert_eq!(product_json.get("tax_bps"), None);
    assert_eq!(product_json.get("invoice_type"), None);
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    zhibang_settings::persist(
        &state.db,
        "zhibang_invoice_terms",
        r#"{"invoice_type":"旧配置","tax_bps":1300}"#,
    )
    .await
    .unwrap();
    zhibang_settings::load(&state).await.unwrap();
    assert_eq!(
        zhibang_settings::stored(&state.db, "zhibang_invoice_terms")
            .await
            .unwrap(),
        None
    );
    let identity = Identity {
        username: "fixture".into(),
        token: Some("fixture".into()),
        admin: false,
        review_finance: false,
        access: Default::default(),
    };
    let input = |invoice_type: Option<&str>| OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: 1,
        order_number: None,
        header: ContractHeader {
            invoice_type: invoice_type.map(str::to_owned),
            invoice_tax_rate: invoice_type.map(|_| 13),
            ..Default::default()
        },
        items: vec![Item {
            product_id: 1,
            quantity: 1,
            ..Default::default()
        }],
        remark: String::new(),
        address: String::new(),
        delivery_method: Some(DeliveryMethod::Pickup),
        freight_mode: None,
        logistics_company: None,
        draft: None,
        manual_terms: None,
        expected: None,
    };

    let preview_without_invoice = calculate(
        &state,
        &identity,
        &input(None),
        catalog::CatalogRead::Cached,
    )
    .await
    .expect("prices and gifts can be previewed before choosing an invoice type");
    assert_eq!(preview_without_invoice.header.invoice_type, None);
    let missing = require_invoice_type(&input(None).header)
        .err()
        .expect("a document invoice type is still required before submission");
    assert_eq!(missing.0, StatusCode::BAD_REQUEST);
    assert!(missing.1.message.contains("票据类型"));

    let snapshot = calculate(
        &state,
        &identity,
        &input(Some("自定义单据票种")),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(
        snapshot.header.invoice_type.as_deref(),
        Some("自定义单据票种")
    );
    let line = serde_json::to_value(&snapshot.lines[0]).unwrap();
    assert_eq!(line.get("tax_bps"), None);
    assert_eq!(line.get("invoice_type"), None);
}

#[tokio::test]
async fn upgrading_and_restoring_an_existing_database_preserves_orders() {
    std::fs::create_dir_all("data").unwrap();
    let test_id = Uuid::new_v4();
    let source = PathBuf::from("data").join(format!("upgrade-test-{test_id}.sqlite"));
    let backup = PathBuf::from("data").join(format!("restore-test-{test_id}.sqlite"));
    let db = SqlitePool::connect_with(
        SqliteConnectOptions::new()
            .filename(&source)
            .create_if_missing(true),
    )
    .await
    .unwrap();
    let current = sqlx::migrate!();
    let old = sqlx::migrate::Migrator {
        migrations: std::borrow::Cow::Owned(
            current
                .iter()
                .filter(|migration| migration.version <= 6)
                .cloned()
                .collect(),
        ),
        ..sqlx::migrate::Migrator::DEFAULT
    };
    old.run(&db).await.unwrap();
    sqlx::query("INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body) VALUES('old-order','OLD-01',1,'returned','2026-12-01','{}',9200,'{}')")
        .execute(&db).await.unwrap();
    sqlx::query("VACUUM INTO ?")
        .bind(backup.to_str().unwrap())
        .execute(&db)
        .await
        .unwrap();
    current.run(&db).await.unwrap();
    let order: (String, String, i64, i64) = sqlx::query_as(
        "SELECT number,state,total_cents,return_revision FROM orders WHERE id='old-order'",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(order, ("OLD-01".into(), "returned".into(), 9200, 0));
    sqlx::query("UPDATE orders SET state='cancelled' WHERE id='old-order'")
        .execute(&db)
        .await
        .unwrap();
    let restored = SqlitePool::connect_with(SqliteConnectOptions::new().filename(&backup))
        .await
        .unwrap();
    current.run(&restored).await.unwrap();
    let recovered: (String, String, i64, i64) = sqlx::query_as(
        "SELECT number,state,total_cents,return_revision FROM orders WHERE id='old-order'",
    )
    .fetch_one(&restored)
    .await
    .unwrap();
    restored.close().await;
    db.close().await;
    std::fs::remove_file(backup).unwrap();
    std::fs::remove_file(source).unwrap();
    assert_eq!(recovered, order);
}

/// 多单位桩：列含 unit_names/unit_prices（JSON 字典文本）与整数 unit_id。
fn lookup_product_table_units(
    price_column: &str,
    _unit_names: &str,
    _unit_prices: &str,
    row: serde_json::Value,
) -> Value {
    let cols: Vec<Value> = [
        price_column,
        "product_id",
        "product_code",
        "product_name",
        "unit",
        "unit_id",
        "unit_names",
        "unit_prices",
    ]
    .into_iter()
    .map(|id| json!({"id": id}))
    .collect();
    json!({"header":{"status":0},"body":{"source":{"table":{
        "cols": cols,
        "rows": [row],
        "page": {"recordcount": 1},
    }}}})
}

fn lookup_product_table(price_column: &str, row: serde_json::Value) -> Value {
    let cols: Vec<Value> = [
        price_column,
        "product_id",
        "product_code",
        "product_name",
        "unit",
        "unit_id",
    ]
    .into_iter()
    .map(|id| json!({"id": id}))
    .collect();
    json!({"header":{"status":0},"body":{"source":{"table":{
        "cols": cols,
        "rows": [row],
        "page": {"recordcount": 1},
    }}}})
}

#[tokio::test]
async fn bridge_lookup_price_wins_over_catalog_price_when_effective() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            assert!(path.contains("customer_id=7"));
            assert!(path.contains("product_id=1"));
            // 单位列是文本单位名，解析不出数字时按 Bridge 语义传 0（不限单位）。
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {
                    "found": true,
                    "effective_now": true,
                    "price_e4": 9999,
                    "scheme_title": "年度专属价",
                    "effect_from": "2026-01-01",
                    "effect_to": "2026-12-31",
                    "unit_name": "箱",
                    "refreshed_at": "2026-12-03T22:00:00Z",
                }}),
            ));
        }
        assert!(path.ends_with("/product/billlist.asp"));
        Ok((
            StatusCode::OK,
            lookup_product_table(
                "unit_prices",
                json!(["12.5", 1, "SKU-1", "测试商品", "箱", 5]),
            ),
        ))
    });
    let product = catalog
        .products(7, &[1], "", catalog::CatalogRead::Cached)
        .await
        .unwrap()
        .remove(0);
    // 9999 e4 = 0.9999 元，整数分按定长截断规则取 99 分；档案价 12.5 不生效，
    // 价格来自 lookup 即证明查询走了取价镜像且仅此一次。
    assert_eq!(product.price_cents, 99);
    assert_eq!(product.price_source, Some("scheme"));
    let scheme = product.scheme.as_ref().unwrap();
    assert_eq!(scheme.price_cents, 99);
    assert_eq!(scheme.scheme_title.as_deref(), Some("年度专属价"));
    assert_eq!(scheme.effect_from.as_deref(), Some("2026-01-01"));
    assert_eq!(scheme.effect_to.as_deref(), Some("2026-12-31"));
    assert_eq!(scheme.unit_name.as_deref(), Some("箱"));
    assert_eq!(scheme.refreshed_at.as_deref(), Some("2026-12-03T22:00:00Z"));
}

#[tokio::test]
async fn bridge_lookup_miss_falls_back_to_catalog_price() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {
                    "found": false,
                    "effective_now": false,
                    "price_e4": serde_json::Value::Null,
                }}),
            ));
        }
        assert!(path.ends_with("/product/billlist.asp"));
        Ok((
            StatusCode::OK,
            lookup_product_table("price", json!([12, 1, "SKU-1", "测试商品", "箱", 5])),
        ))
    });
    let product = catalog
        .products(7, &[1], "", catalog::CatalogRead::Cached)
        .await
        .unwrap()
        .remove(0);
    assert_eq!(product.price_cents, 1200);
}

#[tokio::test]
async fn bridge_lookup_expired_scheme_falls_back_to_catalog_price() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {
                    "found": true,
                    "effective_now": false,
                    "price_e4": 100,
                }}),
            ));
        }
        assert!(path.ends_with("/product/billlist.asp"));
        Ok((
            StatusCode::OK,
            lookup_product_table("price", json!([12, 1, "SKU-1", "测试商品", "箱", 5])),
        ))
    });
    let product = catalog
        .products(7, &[1], "", catalog::CatalogRead::Cached)
        .await
        .unwrap()
        .remove(0);
    assert_eq!(product.price_cents, 1200);
}

#[tokio::test]
async fn bridge_lookup_failure_surfaces_instead_of_falling_back() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((
                StatusCode::BAD_GATEWAY,
                json!({"ok": false, "error": {
                    "code": "upstream_error",
                    "message": "mock 智邦不可用",
                    "hint": "请检查智邦服务",
                }}),
            ));
        }
        assert!(path.ends_with("/product/billlist.asp"));
        Ok((
            StatusCode::OK,
            lookup_product_table("price", json!([12, 1, "SKU-1", "测试商品", "箱", 5])),
        ))
    });
    let error = catalog
        .products(7, &[1], "", catalog::CatalogRead::Cached)
        .await;
    let Err(error) = error else {
        panic!("取价失败应返回错误");
    };
    assert_eq!(error.0, StatusCode::BAD_GATEWAY);
    assert_eq!(error.1, "智邦返回 HTTP 错误");
}

#[tokio::test]
async fn bridge_lookup_passes_configured_unit_id() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            assert!(path.contains("unit_id=5"));
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {
                    "found": true,
                    "effective_now": true,
                    "unit_id": 5,
                    "price_e4": 5000,
                }}),
            ));
        }
        Ok((
            StatusCode::OK,
            lookup_product_table("price", json!([12, 1, "SKU-1", "测试商品", "箱", 5])),
        ))
    });
    let product = catalog
        .products(7, &[1], "", catalog::CatalogRead::Cached)
        .await
        .unwrap()
        .remove(0);
    // 请求携带配置的整数单位键（unitjb=5），命中价 0.5 元 = 50 分。
    assert_eq!(product.price_cents, 50);
}

#[tokio::test]
async fn bridge_lookup_unit_mismatch_falls_back_to_catalog_price() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            // 返回的单位与请求不一致：按未命中处理，回退档案价。
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {
                    "found": true,
                    "effective_now": true,
                    "unit_id": 9,
                    "price_e4": 5000,
                }}),
            ));
        }
        Ok((
            StatusCode::OK,
            lookup_product_table("price", json!([12, 1, "SKU-1", "测试商品", "箱", 5])),
        ))
    });
    let product = catalog
        .products(7, &[1], "", catalog::CatalogRead::Cached)
        .await
        .unwrap()
        .remove(0);
    assert_eq!(product.price_cents, 1200);
}

/// 多商品桩：一页返回多行，列与 lookup_product_table 相同，recordcount 与行数一致。
fn products_table(rows: &[serde_json::Value]) -> Value {
    let cols: Vec<Value> = [
        "price",
        "product_id",
        "product_code",
        "product_name",
        "unit",
        "unit_id",
    ]
    .into_iter()
    .map(|id| json!({"id": id}))
    .collect();
    json!({"header":{"status":0},"body":{"source":{"table":{
        "cols": cols,
        "rows": rows,
        "page": {"recordcount": rows.len()},
    }}}})
}

#[tokio::test]
async fn bridge_products_lookups_run_concurrently_and_keep_row_order() {
    // 档案行顺序为 5、3、1、4、2（共 5 行，跨两个取价批次）；
    // 每行按 product_id 返回不同方案价，验证并发收集后仍按行序回填、
    // 价格与各自商品一一对应。
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            let id = [5, 3, 1, 4, 2]
                .into_iter()
                .find(|id| path.contains(&format!("product_id={id}")))
                .unwrap();
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {
                    "found": true,
                    "effective_now": true,
                    "price_e4": id * 1000,
                }}),
            ));
        }
        assert!(path.ends_with("/product/billlist.asp"));
        Ok((
            StatusCode::OK,
            products_table(&[
                json!([12, 5, "SKU-5", "商品5", "箱", 5]),
                json!([12, 3, "SKU-3", "商品3", "箱", 5]),
                json!([12, 1, "SKU-1", "商品1", "箱", 5]),
                json!([12, 4, "SKU-4", "商品4", "箱", 5]),
                json!([12, 2, "SKU-2", "商品2", "箱", 5]),
            ]),
        ))
    });
    let products = catalog
        .products(7, &[1, 2, 3, 4, 5], "", catalog::CatalogRead::Cached)
        .await
        .unwrap();
    let ids: Vec<i64> = products.iter().map(|product| product.id).collect();
    assert_eq!(ids, vec![5, 3, 1, 4, 2]);
    // price_e4 = 商品 ID × 1000 → 整数分 = 商品 ID × 10。
    let prices: Vec<i64> = products.iter().map(|product| product.price_cents).collect();
    assert_eq!(prices, vec![50, 30, 10, 40, 20]);
    assert!(
        products
            .iter()
            .all(|product| product.price_source == Some("scheme"))
    );
}

#[tokio::test]
async fn bridge_products_partial_hit_falls_back_per_row() {
    // 商品 1 命中方案价、商品 2 未命中：并发取价后逐行决定来源，互不影响。
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            if path.contains("product_id=1") {
                return Ok((
                    StatusCode::OK,
                    json!({"ok": true, "lookup": {
                        "found": true,
                        "effective_now": true,
                        "price_e4": 5000,
                    }}),
                ));
            }
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        Ok((
            StatusCode::OK,
            products_table(&[
                json!([12, 1, "SKU-1", "商品1", "箱", 5]),
                json!([20, 2, "SKU-2", "商品2", "箱", 5]),
            ]),
        ))
    });
    let products = catalog
        .products(7, &[1, 2], "", catalog::CatalogRead::Cached)
        .await
        .unwrap();
    assert_eq!(products.len(), 2);
    assert_eq!(products[0].id, 1);
    assert_eq!(products[0].price_cents, 50);
    assert_eq!(products[0].price_source, Some("scheme"));
    assert_eq!(products[0].price_note, None);
    assert_eq!(products[1].id, 2);
    assert_eq!(products[1].price_cents, 2000);
    assert_eq!(products[1].price_source, Some("catalog"));
    assert!(
        products[1]
            .price_note
            .as_deref()
            .is_some_and(|note| note.contains("未命中客户专属价方案"))
    );
}

#[tokio::test]
async fn bridge_products_lookup_error_fails_whole_list() {
    // 任一商品取价失败即整体报错：不把失败行降级成无价或档案价。
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            if path.contains("product_id=2") {
                return Ok((
                    StatusCode::BAD_GATEWAY,
                    json!({"ok": false, "error": {
                        "code": "upstream_error",
                        "message": "mock 智邦不可用",
                    }}),
                ));
            }
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        Ok((
            StatusCode::OK,
            products_table(&[
                json!([12, 1, "SKU-1", "商品1", "箱", 5]),
                json!([20, 2, "SKU-2", "商品2", "箱", 5]),
            ]),
        ))
    });
    let result = catalog
        .products(7, &[1, 2], "", catalog::CatalogRead::Cached)
        .await;
    let Err(error) = result else {
        panic!("部分商品取价失败应整体报错");
    };
    assert_eq!(error.0, StatusCode::BAD_GATEWAY);
    assert_eq!(error.1, "智邦返回 HTTP 错误");
}

#[tokio::test]
async fn bridge_connection_test_reports_reachable_bridge() {
    // Bridge 可达且令牌有效：受鉴权的 GET /v1/session 返回 200。
    let catalog = catalog::test_catalog(|path, _| {
        assert_eq!(path, "/v1/session");
        Ok((StatusCode::OK, json!({"ok": true, "session": {}})))
    });
    let result = catalog
        .test_zhibang_url("http://127.0.0.1:8787")
        .await
        .unwrap();
    assert!(result.reachable);
    assert!(result.token_valid);
    assert_eq!(result.http_status, 200);
    assert_eq!(result.endpoint, "/v1/session");
}

#[tokio::test]
async fn bridge_connection_test_flags_invalid_token() {
    // Bridge 可达但令牌无效：/v1/session 的 401/403 仍算可达，token_valid 为假。
    let unauthorized = catalog::test_catalog(|path, _| {
        assert_eq!(path, "/v1/session");
        Ok((StatusCode::UNAUTHORIZED, Value::Null))
    });
    let result = unauthorized
        .test_zhibang_url("http://127.0.0.1:8787")
        .await
        .unwrap();
    assert!(result.reachable);
    assert!(!result.token_valid);
    assert_eq!(result.http_status, 401);
    assert_eq!(result.endpoint, "/v1/session");

    let forbidden = catalog::test_catalog(|path, _| {
        assert_eq!(path, "/v1/session");
        Ok((StatusCode::FORBIDDEN, Value::Null))
    });
    let result = forbidden
        .test_zhibang_url("http://127.0.0.1:8787")
        .await
        .unwrap();
    assert!(result.reachable);
    assert!(!result.token_valid);
    assert_eq!(result.http_status, 403);
    assert_eq!(result.endpoint, "/v1/session");
}

#[tokio::test]
async fn bridge_connection_test_surfaces_unreachable_bridge() {
    // 传输层失败（curl 非零退出 / 超时 / 响应超限）直接报错，不伪装成可达。
    let catalog = catalog::test_catalog(|path, _| {
        assert_eq!(path, "/v1/session");
        Err(crate::catalog::upstream(
            "无法连接智邦、连接测试超时或响应超限",
        ))
    });
    let result = catalog.test_zhibang_url("http://127.0.0.1:8787").await;
    let Err(error) = result else {
        panic!("Bridge 不可达应报错");
    };
    assert_eq!(error.0, StatusCode::BAD_GATEWAY);
    assert_eq!(error.1, "无法连接智邦、连接测试超时或响应超限");

    // 非预期状态（如 502）返回不可达结果，前端仍能显示状态码。
    let catalog = catalog::test_catalog(|path, _| {
        assert_eq!(path, "/v1/session");
        Ok((StatusCode::BAD_GATEWAY, Value::Null))
    });
    let result = catalog
        .test_zhibang_url("http://127.0.0.1:8787")
        .await
        .unwrap();
    assert!(!result.reachable);
    assert!(!result.token_valid);
    assert_eq!(result.http_status, 502);
    assert_eq!(result.endpoint, "/v1/session");
}

#[tokio::test]
async fn bridge_connection_test_flags_legacy_bridge_without_session_endpoint() {
    // 404：Bridge 版本过旧或地址不对，提示升级到含 /v1/session 的版本。
    let catalog = catalog::test_catalog(|path, _| {
        assert_eq!(path, "/v1/session");
        Ok((StatusCode::NOT_FOUND, Value::Null))
    });
    let result = catalog
        .test_zhibang_url("http://127.0.0.1:8787")
        .await
        .unwrap();
    assert!(!result.reachable);
    assert!(!result.token_valid);
    assert_eq!(result.http_status, 404);
    assert_eq!(result.endpoint, "/v1/session");
}

#[test]
fn probe_request_args_keeps_token_out_of_argv() {
    let (args, config) = catalog::probe_request_args(Some("secret-token-abc"));
    assert!(!args.iter().any(|arg| arg.contains("secret-token-abc")));
    assert!(args.contains(&"--config".to_owned()));
    assert!(args.contains(&"-".to_owned()));
    assert_eq!(
        config,
        "header = \"Authorization: Bearer secret-token-abc\"\n"
    );
    // 转义与 ZBAPI-Token 一致：引号/反斜杠不会把 config 语法写坏。
    let (_, config) = catalog::probe_request_args(Some("to\"ken\\1"));
    assert_eq!(
        config,
        "header = \"Authorization: Bearer to\\\"ken\\\\1\"\n"
    );
}

#[test]
fn probe_request_args_omits_authorization_without_token() {
    let (args, config) = catalog::probe_request_args(None);
    assert!(config.is_empty());
    assert!(!args.iter().any(|arg| arg.contains("Authorization")));
}

/// 多单位行桩：默认单位 7（箱），alternate unit 6（件）；字面量保持闭包非捕获以适配函数指针。
fn unit_row(price: &str, unit_prices: &str) -> Value {
    lookup_product_table_units(
        "price",
        r#"{"6":"件","7":"箱"}"#,
        unit_prices,
        json!([
            price,
            1,
            "SKU-1",
            "测试商品",
            "箱",
            7,
            r#"{"6":"件","7":"箱"}"#,
            unit_prices
        ]),
    )
}

fn customer_list_row() -> Value {
    json!({"header":{"status":0},"body":{"source":{"table":{
        "cols": [
            json!({"id": "customer_id"}),
            json!({"id": "customer_name"}),
        ],
        "rows": [json!([7, "单位客户"])],
        "page": {"recordcount": 1},
    }}}})
}

fn miss_lookup_response() -> Value {
    json!({"ok": true, "lookup": {
        "found": false, "effective_now": false,
        "price_e4": serde_json::Value::Null,
    }})
}

#[tokio::test]
async fn products_expose_units_and_unit_prices_for_ordering() {
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        Ok((StatusCode::OK, unit_row("12", r#"{"6":"10","7":"120"}"#)))
    });
    let product = catalog
        .products(7, &[1], "", catalog::CatalogRead::Cached)
        .await
        .unwrap()
        .remove(0);
    // unitjb=7 为默认单位；units 来自 unit_names+unitPrices 字典并按 ID 排序。
    assert_eq!(product.unit_id, 7);
    let units: Vec<(i64, &str, Option<i64>)> = product
        .units
        .iter()
        .map(|unit| (unit.unit_id, unit.name.as_str(), unit.price_cents))
        .collect();
    assert_eq!(units, vec![(6, "件", Some(1000)), (7, "箱", Some(12000))]);
    // 默认单位未命中方案 → 单位字典价 "120"（百分）= 12000 分；无改选提示。
    assert_eq!(product.price_cents, 12000);
    assert_eq!(product.price_source, Some("catalog"));
    let note = product.price_note.as_deref().unwrap();
    assert!(note.contains("未命中客户专属价方案"), "{note}");
    assert!(!note.contains("可改选其它销售单位"));
}

#[tokio::test]
async fn default_unit_missing_price_with_priced_alternative_hints_unit_switch() {
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        // 默认单位 7 缺价（不在 unitPrices 字典），单位 6 有价。
        Ok((StatusCode::OK, unit_row("0", r#"{"6":"1"}"#)))
    });
    let product = catalog
        .products(7, &[1], "", catalog::CatalogRead::Cached)
        .await
        .unwrap()
        .remove(0);
    // 默认单位缺价 → price_missing=true、price_cents=0，并提示改选其它销售单位（不写死单位名）。
    assert!(product.price_missing);
    assert_eq!(product.price_cents, 0);
    let note = product.price_note.as_deref().unwrap();
    assert!(note.contains("可改选其它销售单位"), "{note}");
    assert!(!note.contains("件"));
}

/// 默认单位缺价（不是显式 0 价）必须保持拒绝，不能按免费赠品提交。
#[tokio::test]
async fn default_unit_missing_price_is_rejected_not_turned_into_gift() {
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        // 默认单位 7 缺价（不在 unitPrices 字典），单位 6 有价。
        Ok((StatusCode::OK, unit_row("0", r#"{"6":"1"}"#)))
    });
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let identity = Identity {
        username: "fixture".into(),
        token: Some("fixture".into()),
        admin: false,
        review_finance: false,
        access: Default::default(),
    };
    let input = OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: 7,
        order_number: None,
        header: ContractHeader {
            invoice_type: Some("自定义单据票种".into()),
            invoice_tax_rate: Some(13),
            ..Default::default()
        },
        items: vec![Item {
            product_id: 1,
            quantity: 3,
            ..Default::default()
        }],
        remark: String::new(),
        address: String::new(),
        delivery_method: Some(DeliveryMethod::Pickup),
        freight_mode: None,
        logistics_company: None,
        draft: None,
        manual_terms: None,
        expected: None,
    };
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("缺价应逐行降级而不是整单失败：{}", error.1));
    assert!(snapshot.lines.is_empty());
    assert_eq!(snapshot.line_errors.len(), 1);
    assert_eq!(snapshot.line_errors[0].code, "unit_price_missing");
    assert_eq!(
        snapshot.line_errors[0].message,
        "该单位暂无价格，请改选单位"
    );
    let error = ensure_all_lines_priced(&snapshot).expect_err("缺价行提交必须被拒绝");
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert!(
        error.1.contains("该单位暂无价格，请改选单位"),
        "{}",
        error.1
    );

    // HTTP 提交同样 400，不能把缺价哨兵值提交成免费赠品。
    let token = state.auth.issue(identity.clone()).await;
    let router = app(state, PathBuf::from("web/dist"));
    let response = respond_with_cookie(
        &router,
        "/api/orders",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [{"product_id": 1, "quantity": 3}]
        })),
        Some(&format!("sales_session={token}")),
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(body["line_errors"][0]["code"], "unit_price_missing");
    assert_eq!(
        body["line_errors"][0]["message"],
        "该单位暂无价格，请改选单位"
    );
}

/// 默认单位显式配置 0 价：样品允许 0 元且不是赠品；正常行拒绝 0 元。
#[tokio::test]
async fn explicit_default_unit_zero_price_is_not_automatically_gift() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(369), Some(368)]);
    input.items.truncate(1);
    input.items[0].product_id = 2;
    input.items[0].quantity = 1;
    input.items[0].business_type = Some("样品".into());
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("0 元样品应允许");
    assert_eq!(snapshot.lines.len(), 1);
    assert!(!snapshot.lines[0].gift);
    assert_eq!(snapshot.lines[0].price_cents, 0);
    assert_eq!(snapshot.lines[0].business_type.as_deref(), Some("样品"));
    assert_eq!(snapshot.total_cents, 0);

    input.items[0].business_type = Some("正常".into());
    let error = match calculate(&state, &identity, &input, catalog::CatalogRead::Cached).await {
        Ok(_) => panic!("0 元正常行应返回可读 400"),
        Err(error) => error,
    };
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert!(error.1.contains("成交价需大于 0"), "{}", error.1);
}

#[tokio::test]
async fn declared_gift_allows_missing_unit_price() {
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((StatusCode::OK, unit_row("0", r#"{"6":"1"}"#)))
    });
    let (state, identity) = two_product_state(catalog).await;
    let mut input = two_line_input([None, Some(368)]);
    input.items.truncate(1);
    input.items[0].business_type = Some("赠送".into());
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("显式赠送不依赖商品价格");
    assert!(
        snapshot.line_errors.is_empty(),
        "{:?}",
        snapshot.line_errors
    );
    assert_eq!(snapshot.lines.len(), 1);
    assert!(snapshot.lines[0].gift);
    assert_eq!(snapshot.lines[0].price_cents, 0);
    assert_eq!(snapshot.total_cents, 0);
}

/// 默认单位缺价 + 用户显式手填 0 价：属于赠送意图，可以按赠品提交；
/// 缺价但既不是赠送业务类型也没有 0 价时仍拒绝（见上一个用例）。
#[tokio::test]
async fn manual_zero_price_with_missing_catalog_price_is_rejected() {
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((StatusCode::OK, unit_row("0", r#"{"6":"1"}"#)))
    });
    let (state, identity) = two_product_state(catalog).await;
    let mut input = two_line_input([None, Some(368)]);
    input.items.truncate(1);
    input.manual_terms = Some(manual_terms::Terms {
        reason: "缺价商品不能手填 0 元当赠送".into(),
        prices: vec![manual_terms::Price {
            product_id: 1,
            price_cents: 0,
            row_key: None,
        }],
        gifts: Vec::new(),
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("缺价仍逐行降级");
    assert!(snapshot.lines.is_empty());
    assert_eq!(snapshot.line_errors.len(), 1);
    assert_eq!(snapshot.line_errors[0].code, "unit_price_missing");
}

#[tokio::test]
async fn legacy_gift_item_keeps_business_type_and_is_still_a_gift() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items[0].legacy_gift = true;
    input.items[0].business_type = Some("正常".into());
    input.items[0].policy = Some("手工搭赠".into());
    input.items[0].source_product_id = Some(2);
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("旧手工搭赠展开行应成功");
    let gift = &snapshot.lines[0];
    assert!(gift.gift);
    assert!(gift.legacy_gift);
    assert_eq!(gift.price_cents, 0);
    assert_eq!(gift.business_type.as_deref(), Some("正常"));
    assert_eq!(gift.policy.as_deref(), Some("手工搭赠"));
    assert_eq!(gift.source_product_id, Some(2));
    assert_eq!(gift.rule_source.as_deref(), Some("manual"));
}

#[tokio::test]
async fn item_gift_stays_in_items_for_restore() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items[0].business_type = Some("赠送".into());
    input.items[0].row_key = Some("gift-row".into());
    input.items[0].note = "赠品备注".into();
    input.items[0].points = 2;
    input.items[0].warehouse = "一号仓".into();
    input.items[0].storage_location = "A-01".into();
    input.items[0].outbound_method = "正常出库".into();
    input.items[0].auxiliary_quantity = "1.5".into();
    input.items[0].freight_unit_cents = Some(ManualCents::Int(125));
    input.items[1].row_key = Some("sale-row".into());
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("items 赠送行应成功");
    assert!(snapshot.manual_terms.is_none());
    assert_eq!(snapshot.lines.len(), 2);
    let gift = &snapshot.lines[0];
    assert!(gift.gift);
    assert_eq!(gift.row_key.as_deref(), Some("gift-row"));
    assert_eq!(gift.product_id, 1);
    assert_eq!(gift.quantity, 2);
    assert_eq!(gift.unit_id, 368);
    assert_eq!(gift.freight_unit_cents, Some(125));
    assert_eq!(gift.freight_source, "manual");
    assert_eq!(gift.freight_cents, 250);
    assert_eq!(gift.note, "赠品备注");
    assert_eq!(gift.points, 2);
    assert_eq!(gift.warehouse, "一号仓");
    assert_eq!(gift.business_type.as_deref(), Some("赠送"));

    // 复制订单/退回重提：items 原样恢复（含赠品行），不需要 manual_terms。
    let restored = OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: input.customer_id,
        order_number: None,
        header: input.header.clone(),
        items: input.items.clone(),
        remark: input.remark.clone(),
        address: input.address.clone(),
        delivery_method: input.delivery_method,
        freight_mode: input.freight_mode.clone(),
        logistics_company: None,
        draft: None,
        manual_terms: None,
        expected: None,
    };
    let again = calculate(&state, &identity, &restored, catalog::CatalogRead::Cached)
        .await
        .expect("恢复后的请求应能再次试算");
    assert!(again.line_errors.is_empty(), "{:?}", again.line_errors);
    let gift = again
        .lines
        .iter()
        .find(|line| line.gift && line.product_id == 1)
        .expect("恢复后赠品仍在");
    assert_eq!(gift.quantity, 2);
    assert_eq!(gift.row_key.as_deref(), Some("gift-row"));
    assert_eq!(gift.unit_id, 368);
    assert_eq!(gift.freight_unit_cents, Some(125));
    assert_eq!(gift.freight_source, "manual");
    assert_eq!(gift.freight_cents, 250);
    assert_eq!(gift.note, "赠品备注");
    assert_eq!(gift.points, 2);
    assert_eq!(gift.warehouse, "一号仓");
    assert_eq!(gift.policy, None);
    assert_eq!(gift.business_type.as_deref(), Some("赠送"));
}

/// 复审 P2/P4：新手工赠送行不默认「0 元搭赠」，合同只保留来源前缀和用户备注。
#[tokio::test]
async fn manual_gift_without_policy_keeps_neutral_contract_intro() {
    let catalog = catalog::with_contract_write(
        two_product_unit_catalog(),
        json!({"business_type": "sysIcusIInheritIdIidI4102"}),
    );
    let (state, identity) = two_product_state(catalog).await;
    let mut input = two_line_input([None, None]);
    input.items[0].business_type = Some("赠送".into());
    input.items[0].row_key = Some("gift-row".into());
    input.items[0].note = "客户要求印字".into();
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    let gift = snapshot.lines.iter().find(|line| line.gift).unwrap();
    assert_eq!(gift.policy, None);
    let order = Order {
        return_revision: 0,
        id: "manual-gift-intro".into(),
        number: "SO-MANUAL-GIFT".into(),
        customer_id: 7,
        state: "approved".into(),
        created_at: "2026-12-01T00:00:00+08:00".into(),
        approved_at: None,
        snapshot: String::new(),
        total_cents: 0,
        remark: String::new(),
        zhibang_number: None,
        zhibang_id: None,
        contract_submitted: false,
        created_by: None,
        source: "manual".into(),
    };
    let (contract, _, _) = contract_payload(&state.catalog, &order, &snapshot);
    assert_eq!(
        contract["contractList"][0]["Intro"],
        "手工赠送；客户要求印字"
    );
    assert!(!contract.to_string().contains("0 元搭赠"));
}

#[tokio::test]
async fn unit_scheme_price_wins_for_selected_unit() {
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {"found": true, "effective_now": true,
                    "price_e4": 1500000, "unit_id": 6, "scheme_title": "件价方案",
                    "effect_from": null, "effect_to": null, "unit_name": "件",
                    "refreshed_at": "2026-12-03T22:00:00Z"}}),
            ));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((StatusCode::OK, unit_row("92", r#"{"6":"9.2","7":"92"}"#)))
    });
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let identity = Identity {
        username: "fixture".into(),
        token: Some("fixture".into()),
        admin: false,
        review_finance: false,
        access: Default::default(),
    };
    let input = OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: 7,
        order_number: None,
        header: ContractHeader {
            invoice_tax_rate: Some(13),
            ..Default::default()
        },
        items: vec![Item {
            product_id: 1,
            quantity: 3,
            unit_id: Some(6),
            ..Default::default()
        }],
        remark: String::new(),
        address: String::new(),
        delivery_method: Some(DeliveryMethod::Pickup),
        freight_mode: None,
        logistics_company: None,
        manual_terms: None,
        draft: None,
        expected: None,
    };
    let snapshot = match calculate(&state, &identity, &input, catalog::CatalogRead::Cached).await {
        Ok(snapshot) => snapshot,
        Err(error) => panic!("{}", error.1),
    };
    let line = &snapshot.lines[0];
    // 所选单位 6 命中客户专属价方案（ 150 元），优先于单位档案价 9.2 元。
    assert_eq!(line.price_cents, 15000);
    assert_eq!(line.price_source.as_deref(), Some("scheme"));
    assert_eq!(line.scheme_title.as_deref(), Some("件价方案"));
    assert_eq!(line.unit, "件");
    assert_eq!(line.unit_id, 6);
}

/// 0 元样品：正常试算/下单，gift=false，不计赠品；0 元正常/促销行 400。
#[tokio::test]
async fn zero_price_sample_is_allowed_but_zero_price_normal_is_rejected() {
    let (router, cookie) = two_product_router().await;
    let sample = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 7,
        "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
        "items": [
            {"product_id": 1, "quantity": 2, "unit_id": 368},
            {"product_id": 2, "quantity": 1, "unit_id": 369, "business_type": "样品"}
        ]
    });
    let response =
        respond_with_cookie(&router, "/api/quote", Some(sample.clone()), Some(&cookie)).await;
    assert_eq!(response.status(), StatusCode::OK);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    let sample_line = body["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["product_id"] == 2)
        .expect("0 元样品行应有报价");
    assert_eq!(sample_line["gift"], false, "{body}");
    assert_eq!(sample_line["business_type"], "样品");
    assert_eq!(sample_line["price_cents"], 0);

    let mut create = sample.clone();
    create["expected"] = body;
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let snapshot = &created["snapshot"];
    let saved_sample = snapshot["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["product_id"] == 2)
        .expect("订单快照应保留 0 元样品行");
    assert_eq!(saved_sample["gift"], false);
    assert_eq!(saved_sample["business_type"], "样品");
    assert_eq!(saved_sample["price_cents"], 0);

    let normal = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 7,
        "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
        "items": [{"product_id": 2, "quantity": 1, "unit_id": 369, "business_type": "正常"}]
    });
    let response = respond_with_cookie(&router, "/api/quote", Some(normal), Some(&cookie)).await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(
        body["error"]
            .as_str()
            .unwrap_or_default()
            .contains("成交价需大于 0"),
        "{body}"
    );
    let normal_create = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 7,
        "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
        "items": [{"product_id": 2, "quantity": 1, "unit_id": 369, "business_type": "正常"}]
    });
    let response =
        respond_with_cookie(&router, "/api/orders", Some(normal_create), Some(&cookie)).await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);

    let promo = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 7,
        "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
        "items": [{"product_id": 2, "quantity": 1, "unit_id": 369, "business_type": "促销"}]
    });
    let response = respond_with_cookie(&router, "/api/quote", Some(promo), Some(&cookie)).await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
}

/// 0 元「赠送」仍是赠品：价格归一 0、gift=true、rule_source=manual。
#[tokio::test]
async fn zero_price_gift_business_type_still_marks_gift() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([None, Some(368)]);
    input.items.truncate(1);
    input.items[0].business_type = Some("赠送".into());
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("0 元赠送应允许");
    assert_eq!(snapshot.lines.len(), 1);
    assert!(snapshot.lines[0].gift);
    assert_eq!(snapshot.lines[0].price_cents, 0);
    assert_eq!(snapshot.lines[0].business_type.as_deref(), Some("赠送"));
    assert_eq!(snapshot.lines[0].rule_source.as_deref(), Some("manual"));
}

#[tokio::test]
async fn unit_pricing_branches_honor_selected_units() {
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((StatusCode::OK, unit_row("12", r#"{"6":"1","7":"12"}"#)))
    });
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let identity = Identity {
        username: "fixture".into(),
        token: Some("fixture".into()),
        admin: false,
        review_finance: false,
        access: Default::default(),
    };
    let input = |unit_id: Option<i64>| OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: 7,
        order_number: None,
        header: ContractHeader {
            invoice_type: Some("自定义单据票种".into()),
            invoice_tax_rate: Some(13),
            ..Default::default()
        },
        items: vec![Item {
            product_id: 1,
            quantity: 3,
            unit_id,
            ..Default::default()
        }],
        remark: String::new(),
        address: String::new(),
        delivery_method: Some(DeliveryMethod::Pickup),
        freight_mode: None,
        logistics_company: None,
        draft: None,
        manual_terms: None,
        expected: None,
    };

    // 分支一：指定单位 6（件，档案价 1 元）→ 行价 100 分、单位名 件、unit_id 留档。
    let snapshot = match calculate(
        &state,
        &identity,
        &input(Some(6)),
        catalog::CatalogRead::Cached,
    )
    .await
    {
        Ok(snapshot) => snapshot,
        Err(error) => panic!("priced unit must quote: {}", error.1),
    };
    let line = &snapshot.lines[0];
    assert_eq!(line.price_cents, 100);
    assert_eq!(line.unit, "件");
    assert_eq!(line.unit_id, 6);
    assert_eq!(line.price_source.as_deref(), Some("catalog"));
    assert_eq!(snapshot.total_cents, 300);

    // 分支二：指定单位档案价为 0、业务类型正常 → 400，不再自动转赠送。
    let no_price_catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((StatusCode::OK, unit_row("0", r#"{"6":"0","7":"12"}"#)))
    });
    let state = AppState {
        catalog: no_price_catalog,
        ..state
    };
    let error = match calculate(
        &state,
        &identity,
        &input(Some(6)),
        catalog::CatalogRead::Cached,
    )
    .await
    {
        Ok(_) => panic!("零价正常单位必须 400"),
        Err(error) => error,
    };
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert!(error.1.contains("成交价需大于 0"), "{}", error.1);

    // 分支三：未在销售单位字典中的单位 → 同样只降级该行。
    let snapshot = calculate(
        &state,
        &identity,
        &input(Some(5)),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap_or_else(|error| panic!("未知单位应逐行降级而不是整单失败：{}", error.1));
    assert!(snapshot.lines.is_empty());
    assert!(
        snapshot.line_errors[0]
            .message
            .contains("所选单位不在该商品的销售单位中"),
        "{}",
        snapshot.line_errors[0].message
    );
    assert_eq!(snapshot.line_errors[0].code, "unit_unknown");
}

#[tokio::test]
async fn equal_unit_price_still_records_catalog_source() {
    // 默认单位 7 命中方案价 1200 分；改选单位 6 的档案价 1200 分与默认价相等：
    // 行并未按默认单位的方案价计价，来源必须按档案价留档。
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {"found": true, "effective_now": true,
                "price_e4": 120000, "unit_id": 7, "scheme_title": "默认方案",
                "effect_from": null, "effect_to": null, "unit_name": "箱",
                "refreshed_at": "2026-12-03T22:00:00Z"}}),
            ));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((StatusCode::OK, unit_row("12", r#"{"6":"12","7":"12"}"#)))
    });
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let identity = Identity {
        username: "fixture".into(),
        token: Some("fixture".into()),
        admin: false,
        review_finance: false,
        access: Default::default(),
    };
    let input = OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: 7,
        order_number: None,
        header: ContractHeader {
            invoice_tax_rate: Some(13),
            ..Default::default()
        },
        items: vec![Item {
            product_id: 1,
            quantity: 1,
            unit_id: Some(6),
            ..Default::default()
        }],
        remark: String::new(),
        address: String::new(),
        delivery_method: Some(DeliveryMethod::Pickup),
        freight_mode: None,
        logistics_company: None,
        manual_terms: None,
        draft: None,
        expected: None,
    };
    let snapshot = match calculate(&state, &identity, &input, catalog::CatalogRead::Cached).await {
        Ok(snapshot) => snapshot,
        Err(error) => panic!("{}", error.1),
    };
    let line = &snapshot.lines[0];
    assert_eq!(line.price_cents, 1200);
    assert_eq!(line.unit_id, 6);
    assert_eq!(line.price_source.as_deref(), Some("catalog"));
    // 未命中方案时按单位档案价成交，同时保留可操作说明（提示可改选单位）。
    assert!(
        line.price_note
            .as_deref()
            .is_some_and(|note| note.contains("可改选其它销售单位")),
        "{:?}",
        line.price_note
    );
    assert_eq!(line.scheme_title, None);
    assert_eq!(line.unit_name, None);
}

#[tokio::test]
async fn auto_gift_line_uses_gift_product_default_unit() {
    // 来源商品默认单位 7（箱），赠品商品默认单位 8（盒）：
    // 自动搭赠行必须跟随赠品商品自身的默认单位。
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        // 来源商品默认单位 7（箱），赠品商品默认单位 8（盒）。
        let unit_names_source = r#"{"7":"箱"}"#;
        let unit_prices_source = r#"{"7":"12"}"#;
        let unit_names_gift = r#"{"8":"盒"}"#;
        let unit_prices_gift = r#"{"8":"5"}"#;
        let table = json!({"header":{"status":0},"body":{"source":{"table":{
            "cols": [
                json!({"id": "price"}),
                json!({"id": "product_id"}),
                json!({"id": "product_code"}),
                json!({"id": "product_name"}),
                json!({"id": "unit"}),
                json!({"id": "unit_id"}),
                json!({"id": "unit_names"}),
                json!({"id": "unit_prices"}),
            ],
            "rows": [
                json!(["12", 1, "SKU-1", "来源商品", "箱", 7, unit_names_source, unit_prices_source]),
                json!(["5", 2, "SKU-2", "赠品商品", "盒", 8, unit_names_gift, unit_prices_gift]),
            ],
            "page": {"recordcount": 2},
        }}}});
        Ok((StatusCode::OK, table))
    });
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    sqlx::query(
        "INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
         VALUES ('all', NULL, 1, 0, ?, 1, 1, 'manual', 'fixture', '2026-12-04T00:00:00+08:00')",
    )
    .bind(r#"[{"buy_quantity":10,"gift_product_id":2,"gift_quantity":1,"label":"买十赠一"}]"#)
    .execute(&db)
    .await
    .unwrap();
    let state = AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let identity = Identity {
        username: "fixture".into(),
        token: Some("fixture".into()),
        admin: false,
        review_finance: false,
        access: Default::default(),
    };
    let input = OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: 7,
        order_number: None,
        header: ContractHeader {
            invoice_tax_rate: Some(13),
            ..Default::default()
        },
        items: vec![Item {
            product_id: 1,
            quantity: 10,
            ..Default::default()
        }],
        remark: String::new(),
        address: String::new(),
        delivery_method: Some(DeliveryMethod::Pickup),
        freight_mode: None,
        logistics_company: None,
        manual_terms: None,
        draft: None,
        expected: None,
    };
    let snapshot = match calculate(&state, &identity, &input, catalog::CatalogRead::Cached).await {
        Ok(snapshot) => snapshot,
        Err(error) => panic!("{}", error.1),
    };
    assert_eq!(snapshot.lines.len(), 2);
    let gift = &snapshot.lines[1];
    assert!(gift.gift);
    assert_eq!(gift.product_id, 2);
    // 赠品行跟随赠品商品的默认单位（8 盒），而不是来源商品的 7 箱。
    assert_eq!(gift.unit_id, 8);
    assert_eq!(gift.unit, "盒");
    assert_eq!(snapshot.lines[0].unit_id, 7);
}

#[tokio::test]
async fn legacy_line_without_unit_fields_still_deserializes() {
    let line: super::Line = serde_json::from_value(json!({
        "product_id": 1, "code": "DEMO-001", "name": "正品", "unit": "箱",
        "quantity": 10, "price_cents": 1000, "gift": false,
        "policy": null, "source_product_id": null,
    }))
    .unwrap();
    assert_eq!(line.unit_id, 0);
    assert_eq!(line.unit, "箱");
    assert_eq!(line.price_cents, 1000);
}

#[tokio::test]
async fn default_rules_apply_category_and_highest_gift_tier() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let admin = auth
        .issue(Identity {
            username: "admin".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let salesperson = auth
        .issue(Identity {
            username: "salesperson".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let admin = format!("sales_session={admin}");
    let salesperson = format!("sales_session={salesperson}");
    let router = app(
        AppState {
            order_number_prefix: "SO-".into(),
            catalog: Catalog::Demo,
            db,
            auth,
        },
        PathBuf::new(),
    );
    let today = local_time().date_naive();
    let category = json!({"category":"经销商","rate_bps":250,"enabled":true,"starts_on":today,"ends_on":today});
    let category_path = "/api/admin/default-rules/category";
    assert_eq!(
        respond_with_cookie(
            &router,
            category_path,
            Some(category.clone()),
            Some(&salesperson)
        )
        .await
        .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        respond_with_cookie(&router, category_path, Some(category), Some(&admin))
            .await
            .status(),
        StatusCode::NO_CONTENT
    );
    let tiers = json!({"enabled":true,"tiers":[
      {"buy_quantity":5,"gift_product_id":1,"gift_quantity":1,"label":"同品一档","repeat":false},
      {"buy_quantity":10,"gift_product_id":2,"gift_quantity":3,"label":"异品二档","repeat":true,"max_uses":2}
    ]});
    let path = "/api/admin/default-rules/product/1";
    let mut duplicate = tiers.clone();
    duplicate["tiers"][1]["buy_quantity"] = json!(5);
    assert_eq!(
        respond_with_cookie(&router, path, Some(duplicate), Some(&admin))
            .await
            .status(),
        StatusCode::BAD_REQUEST
    );
    assert_eq!(
        respond_with_cookie(&router, path, Some(tiers.clone()), Some(&admin))
            .await
            .status(),
        StatusCode::NO_CONTENT
    );
    for (quantity, rebate, gift_product, gift_quantity) in [(5, 1150, 1, 1), (35, 8050, 2, 6)] {
        let body = json!({"request_id":Uuid::new_v4(),"customer_id":1,"header":{"invoice_type":"模拟票据","invoice_tax_rate":13},"items":[{"product_id":1,"quantity":quantity}]});
        let quote =
            respond_with_cookie(&router, "/api/quote", Some(body), Some(&salesperson)).await;
        assert_eq!(quote.status(), StatusCode::OK);
        let quote: Value =
            serde_json::from_slice(&quote.into_body().collect().await.unwrap().to_bytes()).unwrap();
        assert_eq!(quote["rebate_cents"], rebate);
        assert_eq!(quote["lines"][1]["product_id"], gift_product);
        assert_eq!(quote["lines"][1]["quantity"], gift_quantity);
        assert_eq!(quote["lines"].as_array().unwrap().len(), 2);
    }
    let mut expired = tiers;
    expired["ends_on"] = json!(today.pred_opt().unwrap());
    assert_eq!(
        respond_with_cookie(&router, path, Some(expired), Some(&admin))
            .await
            .status(),
        StatusCode::NO_CONTENT
    );
    let input = json!({"request_id":Uuid::new_v4(),"customer_id":1,"header":{"invoice_type":"模拟票据","invoice_tax_rate":13},"items":[{"product_id":1,"quantity":35}]});
    let quote = respond_with_cookie(&router, "/api/quote", Some(input), Some(&salesperson)).await;
    let quote: Value =
        serde_json::from_slice(&quote.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(quote["lines"].as_array().unwrap().len(), 1);
    assert_eq!(quote["rebate_cents"], 8050);

    let remove_path = "/api/admin/default-rules/product/1";
    let denied = Request::delete(remove_path)
        .header(header::COOKIE, salesperson.as_str())
        .body(Body::empty())
        .unwrap();
    assert_eq!(
        router.clone().oneshot(denied).await.unwrap().status(),
        StatusCode::FORBIDDEN
    );
    let remove = Request::delete(remove_path)
        .header(header::COOKIE, admin.as_str())
        .body(Body::empty())
        .unwrap();
    assert_eq!(
        router.clone().oneshot(remove).await.unwrap().status(),
        StatusCode::NO_CONTENT
    );
    let list = respond_with_cookie(&router, "/api/admin/default-rules", None, Some(&admin)).await;
    let list: Value =
        serde_json::from_slice(&list.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(list["products"].as_array().unwrap().is_empty());
}

#[tokio::test]
async fn order_actions_follow_current_state_transitions() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let session = auth
        .issue(Identity {
            username: "admin".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let cookie = format!("sales_session={session}");
    let router = app(
        AppState {
            order_number_prefix: "SO-".into(),
            catalog: Catalog::Demo,
            db: db.clone(),
            auth,
        },
        PathBuf::new(),
    );
    for (initial, outcomes) in [
        (
            "pending",
            [Some("approved"), Some("returned"), Some("cancelled")],
        ),
        ("returned", [None, None, Some("cancelled")]),
        ("approved", [None, None, None]),
        ("cancelled", [None, None, None]),
    ] {
        for (action, target) in ["approve", "return", "cancel"].into_iter().zip(outcomes) {
            let id = Uuid::new_v4().to_string();
            sqlx::query("INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body) VALUES(?,?,1,?,'2026-12-01',?,9200,'{}')")
                .bind(&id).bind(&id).bind(initial).bind(json!({
                    "customer_name":"测试客户","zhibang_name":"测试客户","address":"","rebate_bps":200,"total_cents":9200,"lines":[]
                }).to_string()).execute(&db).await.unwrap();
            let response = respond_with_cookie(
                &router,
                &format!("/api/orders/{id}/actions"),
                Some(json!(action)),
                Some(&cookie),
            )
            .await;
            assert_eq!(
                response.status(),
                if target.is_some() {
                    StatusCode::OK
                } else {
                    StatusCode::CONFLICT
                },
                "{initial}/{action}"
            );
            let (state, rebate_count, export_count): (String, i64, i64) = sqlx::query_as(
                "SELECT state, (SELECT COUNT(*) FROM rebate_entries WHERE order_id=o.id), (SELECT COUNT(*) FROM contract_exports WHERE order_id=o.id) FROM orders o WHERE id=?",
            ).bind(&id).fetch_one(&db).await.unwrap();
            assert_eq!(state, target.unwrap_or(initial));
            let side_effect = i64::from(target == Some("approved"));
            assert_eq!((rebate_count, export_count), (side_effect, side_effect));
        }
    }
}

#[tokio::test]
async fn directory_search_reads_shared_gateway_snapshot() {
    let catalog = catalog::test_catalog(|path, body| {
        // 档案查询统一走 gateway：上游只看到空会话，不会看到员工会话。
        assert_eq!(body["session"], "");
        let page = body["datas"]
            .as_array()
            .unwrap()
            .iter()
            .find(|field| field["id"] == "pageindex")
            .unwrap()["val"]
            .as_u64()
            .unwrap();
        let (columns, row) = if path.ends_with("/custom/list.asp") {
            (
                vec!["customer_id", "customer_name"],
                json!([page, format!("shared customer {page}")]),
            )
        } else {
            (
                vec!["product_id", "product_code", "product_name", "unit"],
                json!([
                    page,
                    format!("SKU-{page}"),
                    format!("shared product {page}"),
                    "箱"
                ]),
            )
        };
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols": columns.into_iter().map(|id| json!({"id":id})).collect::<Vec<_>>(),
                "rows":[row], "page":{"total":2}
            }}}),
        ))
    });
    let auth = Auth::new(String::new(), false);
    let mut cookies = Vec::new();
    for username in ["alice", "bob"] {
        let id = auth
            .issue(Identity {
                username: username.into(),
                token: Some(username.into()),
                admin: false,
                review_finance: false,
                access: Default::default(),
            })
            .await;
        cookies.push(format!("sales_session={id}"));
    }
    let router = app(
        AppState {
            order_number_prefix: "SO-".into(),
            catalog,
            auth,
            db: {
                let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
                sqlx::migrate!().run(&db).await.unwrap();
                db
            },
        },
        PathBuf::new(),
    );
    for cookie in &cookies {
        let response = respond_with_cookie(
            &router,
            "/api/catalog?kind=products&search=SKU-2",
            None,
            Some(cookie),
        )
        .await;
        assert_eq!(response.status(), StatusCode::OK);
        let bytes = response.into_body().collect().await.unwrap().to_bytes();
        let result: Value = serde_json::from_slice(&bytes).unwrap();
        assert_eq!(result.as_array().unwrap().len(), 1);
        assert_eq!(result[0]["label"], "shared product 2");
    }
}

async fn catalog_test_router(catalog: Catalog) -> (Router, String) {
    let auth = Auth::new(String::new(), false);
    let cookie = format!(
        "sales_session={}",
        auth.issue(Identity {
            username: "catalog-tester".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await
    );
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let router = app(
        AppState {
            db,
            catalog,
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    (router, cookie)
}

// 上游商品档案里单行 cpbh 为空时，不得让整份快照失败：跳过该商品，其它档案照常可用。
#[tokio::test]
async fn catalog_skips_products_with_empty_code_and_keeps_other_entries() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.ends_with("/custom/list.asp") {
            return Ok((
                StatusCode::OK,
                json!({"source":{"table":{
                    "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                    "rows":[[1,"客户甲"]],
                    "page":{"total":1}
                }}}),
            ));
        }
        assert!(path.ends_with("/product/billlist.asp"), "{path}");
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":[{"id":"product_id"},{"id":"product_code"},{"id":"product_name"},{"id":"unit"}],
                "rows":[
                    [10,"","无编码商品","箱"],
                    [11,"SKU-OK","正常商品","箱"]
                ],
                "page":{"total":2}
            }}}),
        ))
    });
    let (router, cookie) = catalog_test_router(catalog).await;

    let products = body_json(
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(products.as_array().unwrap().len(), 1, "{products}");
    assert_eq!(products[0]["label"], "正常商品");
    assert_eq!(products[0]["detail"], "SKU-OK · 箱");

    let customers = body_json(
        respond_with_cookie(&router, "/api/catalog?kind=customers", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(customers.as_array().unwrap().len(), 1, "{customers}");
    assert_eq!(customers[0]["label"], "客户甲");
}

// 商品编码列整体缺失属于字段映射配错，必须继续报错；不能降级成空商品目录。
#[tokio::test]
async fn catalog_missing_product_code_column_is_still_an_error() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.ends_with("/custom/list.asp") {
            return Ok((
                StatusCode::OK,
                json!({"source":{"table":{
                    "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                    "rows":[[1,"客户甲"]],
                    "page":{"total":1}
                }}}),
            ));
        }
        assert!(path.ends_with("/product/billlist.asp"), "{path}");
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":[{"id":"product_id"},{"id":"product_name"},{"id":"unit"}],
                "rows":[[11,"正常商品","箱"]],
                "page":{"total":1}
            }}}),
        ))
    });
    let (router, cookie) = catalog_test_router(catalog).await;
    let response =
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await;
    assert_eq!(response.status(), StatusCode::BAD_GATEWAY);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(
        body["error"]
            .as_str()
            .is_some_and(|message| message.contains("未返回所配置的列 product_code")),
        "{body}"
    );
}

// /api/products 与试算共用 products()；空编码商品只跳过该行，不再整次 502。
#[tokio::test]
async fn product_endpoint_skips_empty_code_instead_of_failing_whole_query() {
    let catalog = catalog::test_catalog(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {
                    "found": false,
                    "effective_now": false,
                    "price_e4": serde_json::Value::Null,
                }}),
            ));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((
                StatusCode::OK,
                json!({"source":{"table":{
                    "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                    "rows":[[1,"客户甲"]],
                    "page":{"total":1}
                }}}),
            ));
        }
        assert!(path.ends_with("/product/billlist.asp"), "{path}");
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":[{"id":"product_id"},{"id":"product_code"},{"id":"product_name"},{"id":"unit"},{"id":"price"}],
                "rows":[
                    [2530,"","商品 2530","箱",100],
                    [2531,"SKU-2531","商品 2531","箱",200]
                ],
                "page":{"total":2}
            }}}),
        ))
    });
    let (router, cookie) = catalog_test_router(catalog).await;

    let skipped = body_json(
        respond_with_cookie(
            &router,
            "/api/products?customer_id=1&product_id=2530",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(skipped, json!([]));

    let kept = body_json(
        respond_with_cookie(
            &router,
            "/api/products?customer_id=1&product_id=2531",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(kept.as_array().unwrap().len(), 1, "{kept}");
    assert_eq!(kept[0]["code"], "SKU-2531");
}

// TTL 过期后立即返回旧快照；后台只允许一个刷新，不能让请求等整拉。
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn expired_catalog_returns_stale_and_refreshes_once_in_background() {
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
    static CALLS: AtomicUsize = AtomicUsize::new(0);
    static VERSION: AtomicUsize = AtomicUsize::new(1);
    static BLOCK: AtomicBool = AtomicBool::new(false);
    CALLS.store(0, Ordering::SeqCst);
    VERSION.store(1, Ordering::SeqCst);
    BLOCK.store(false, Ordering::SeqCst);
    let catalog = catalog::test_catalog(|path, _| {
        CALLS.fetch_add(1, Ordering::SeqCst);
        while BLOCK.load(Ordering::SeqCst) {
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        let version = VERSION.load(Ordering::SeqCst);
        if path.ends_with("/custom/list.asp") {
            return Ok((
                StatusCode::OK,
                json!({"source":{"table":{
                    "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                    "rows":[[version, format!("客户 v{version}")]],
                    "page":{"total":1}
                }}}),
            ));
        }
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":[{"id":"product_id"},{"id":"product_code"},{"id":"product_name"},{"id":"unit"}],
                "rows":[[version, format!("SKU-{version}"), format!("商品 v{version}"), "箱"]],
                "page":{"total":1}
            }}}),
        ))
    });
    let (router, cookie) = catalog_test_router(catalog.clone()).await;

    let first = body_json(
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(first[0]["label"], "商品 v1");
    assert_eq!(
        CALLS.load(Ordering::SeqCst),
        2,
        "冷启动应拉取客户和商品各一页"
    );

    catalog.set_directory_ttl(0);
    VERSION.store(2, Ordering::SeqCst);
    BLOCK.store(true, Ordering::SeqCst);

    let stale = tokio::time::timeout(
        std::time::Duration::from_secs(1),
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)),
    )
    .await
    .expect("TTL 过期后应立即返回旧快照，不能等待后台刷新");
    let stale = body_json(stale).await;
    assert_eq!(stale[0]["label"], "商品 v1");

    let (second, third, fourth) = tokio::join!(
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)),
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)),
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)),
    );
    for response in [second, third, fourth] {
        let body = body_json(response).await;
        assert_eq!(body[0]["label"], "商品 v1");
    }
    while CALLS.load(Ordering::SeqCst) < 3 {
        tokio::time::sleep(std::time::Duration::from_millis(10)).await;
    }
    assert_eq!(
        CALLS.load(Ordering::SeqCst),
        3,
        "并发过期请求只能触发一个后台刷新"
    );

    // 放行后台后，把它视为新鲜快照再读，避免 TTL=0 触发新一轮刷新。
    catalog.set_directory_ttl(300);
    BLOCK.store(false, Ordering::SeqCst);
    let refreshed = tokio::time::timeout(std::time::Duration::from_secs(3), async {
        loop {
            let body = body_json(
                respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie))
                    .await,
            )
            .await;
            if body[0]["label"] == "商品 v2" {
                break body;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }
    })
    .await
    .expect("后台刷新应在 3 秒内完成");
    assert_eq!(refreshed[0]["label"], "商品 v2");
    assert_eq!(
        CALLS.load(Ordering::SeqCst),
        4,
        "后台刷新完成后不得重复拉取"
    );
}

// 客户端断开（浏览器 30 秒 abort）不得取消后台冷启动重建；重试直接复用结果。
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn cold_start_rebuild_survives_client_disconnect() {
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
    static CALLS: AtomicUsize = AtomicUsize::new(0);
    static BLOCK: AtomicBool = AtomicBool::new(true);
    CALLS.store(0, Ordering::SeqCst);
    BLOCK.store(true, Ordering::SeqCst);
    let catalog = catalog::test_catalog(|path, _| {
        CALLS.fetch_add(1, Ordering::SeqCst);
        while BLOCK.load(Ordering::SeqCst) {
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((
                StatusCode::OK,
                json!({"source":{"table":{
                    "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                    "rows":[[1,"客户甲"]],
                    "page":{"total":1}
                }}}),
            ));
        }
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":[{"id":"product_id"},{"id":"product_code"},{"id":"product_name"},{"id":"unit"}],
                "rows":[[11,"SKU-OK","正常商品","箱"]],
                "page":{"total":1}
            }}}),
        ))
    });
    let (router, cookie) = catalog_test_router(catalog.clone()).await;

    let request_router = router.clone();
    let request_cookie = cookie.clone();
    let first = tokio::spawn(async move {
        respond_with_cookie(
            &request_router,
            "/api/catalog?kind=products",
            None,
            Some(&request_cookie),
        )
        .await
    });
    while CALLS.load(Ordering::SeqCst) == 0 {
        tokio::time::sleep(std::time::Duration::from_millis(10)).await;
    }
    // 模拟浏览器 abort：只丢弃等待响应的请求，后台重建任务必须继续。
    first.abort();
    let _ = first.await;
    BLOCK.store(false, Ordering::SeqCst);

    let products = tokio::time::timeout(std::time::Duration::from_secs(3), async {
        loop {
            let response =
                respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie))
                    .await;
            if response.status() == StatusCode::OK {
                break body_json(response).await;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }
    })
    .await
    .expect("断开请求后后台重建仍应完成");
    assert_eq!(products[0]["label"], "正常商品");
    assert_eq!(CALLS.load(Ordering::SeqCst), 2, "重试不得从第一页重新整拉");
}

// 冷启动重建期间其它请求立即返回「正在加载」，不在刷新锁上排队。
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn concurrent_cold_start_returns_loading_without_queueing() {
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
    static CALLS: AtomicUsize = AtomicUsize::new(0);
    static BLOCK: AtomicBool = AtomicBool::new(true);
    CALLS.store(0, Ordering::SeqCst);
    BLOCK.store(true, Ordering::SeqCst);
    let catalog = catalog::test_catalog(|path, _| {
        CALLS.fetch_add(1, Ordering::SeqCst);
        while BLOCK.load(Ordering::SeqCst) {
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((
                StatusCode::OK,
                json!({"source":{"table":{
                    "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                    "rows":[[1,"客户甲"]],
                    "page":{"total":1}
                }}}),
            ));
        }
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":[{"id":"product_id"},{"id":"product_code"},{"id":"product_name"},{"id":"unit"}],
                "rows":[[11,"SKU-OK","正常商品","箱"]],
                "page":{"total":1}
            }}}),
        ))
    });
    let (router, cookie) = catalog_test_router(catalog.clone()).await;

    let request_router = router.clone();
    let request_cookie = cookie.clone();
    let first = tokio::spawn(async move {
        let response = respond_with_cookie(
            &request_router,
            "/api/catalog?kind=products",
            None,
            Some(&request_cookie),
        )
        .await;
        let status = response.status();
        let body = response.into_body().collect().await.unwrap().to_bytes();
        (status, body)
    });
    while CALLS.load(Ordering::SeqCst) == 0 {
        tokio::time::sleep(std::time::Duration::from_millis(10)).await;
    }
    let second =
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await;
    assert_eq!(second.status(), StatusCode::SERVICE_UNAVAILABLE);
    let second: Value =
        serde_json::from_slice(&second.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(
        second["error"]
            .as_str()
            .is_some_and(|message| message.contains("正在加载")),
        "{second}"
    );

    BLOCK.store(false, Ordering::SeqCst);
    let (status, body) = first.await.unwrap();
    assert_eq!(status, StatusCode::OK);
    let products: Value = serde_json::from_slice(&body).unwrap();
    assert_eq!(products[0]["label"], "正常商品");
    assert_eq!(CALLS.load(Ordering::SeqCst), 2);
}

// 冷启动重建超过总时限返回 503 和可读文案，不能无限转圈。
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn cold_start_rebuild_timeout_returns_503() {
    use std::sync::atomic::{AtomicBool, Ordering};
    static BLOCK: AtomicBool = AtomicBool::new(true);
    BLOCK.store(true, Ordering::SeqCst);
    let catalog = catalog::test_catalog(|path, _| {
        while BLOCK.load(Ordering::SeqCst) {
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((
                StatusCode::OK,
                json!({"source":{"table":{
                    "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                    "rows":[[1,"客户甲"]],
                    "page":{"total":1}
                }}}),
            ));
        }
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":[{"id":"product_id"},{"id":"product_code"},{"id":"product_name"},{"id":"unit"}],
                "rows":[[11,"SKU-OK","正常商品","箱"]],
                "page":{"total":1}
            }}}),
        ))
    });
    let (router, cookie) = catalog_test_router(catalog.clone()).await;
    catalog.set_directory_rebuild_timeout(1);

    let response = tokio::time::timeout(
        std::time::Duration::from_secs(3),
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)),
    )
    .await
    .expect("冷启动必须在总时限后返回");
    assert_eq!(response.status(), StatusCode::SERVICE_UNAVAILABLE);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(
        body["error"]
            .as_str()
            .is_some_and(|message| message.contains("超时")),
        "{body}"
    );

    BLOCK.store(false, Ordering::SeqCst);
    catalog.set_directory_rebuild_timeout(60);
    let products = tokio::time::timeout(std::time::Duration::from_secs(3), async {
        loop {
            let response =
                respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie))
                    .await;
            if response.status() == StatusCode::OK {
                break body_json(response).await;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }
    })
    .await
    .expect("超时后重新请求应能完成重建");
    assert_eq!(products[0]["label"], "正常商品");
}

// 切换智邦地址清空快照后，旧 generation 的在途刷新不得写回缓存。
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn stale_refresh_from_old_generation_is_discarded_after_clear() {
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
    static CALLS: AtomicUsize = AtomicUsize::new(0);
    static VERSION: AtomicUsize = AtomicUsize::new(1);
    static BLOCK: AtomicBool = AtomicBool::new(false);
    CALLS.store(0, Ordering::SeqCst);
    VERSION.store(1, Ordering::SeqCst);
    BLOCK.store(false, Ordering::SeqCst);
    let catalog = catalog::test_catalog(|path, _| {
        CALLS.fetch_add(1, Ordering::SeqCst);
        while BLOCK.load(Ordering::SeqCst) {
            std::thread::sleep(std::time::Duration::from_millis(5));
        }
        let version = VERSION.load(Ordering::SeqCst);
        if path.ends_with("/custom/list.asp") {
            return Ok((
                StatusCode::OK,
                json!({"source":{"table":{
                    "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                    "rows":[[version, format!("客户 v{version}")]],
                    "page":{"total":1}
                }}}),
            ));
        }
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":[{"id":"product_id"},{"id":"product_code"},{"id":"product_name"},{"id":"unit"}],
                "rows":[[version, format!("SKU-{version}"), format!("商品 v{version}"), "箱"]],
                "page":{"total":1}
            }}}),
        ))
    });
    let (router, cookie) = catalog_test_router(catalog.clone()).await;

    let first = body_json(
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(first[0]["label"], "商品 v1");
    assert_eq!(CALLS.load(Ordering::SeqCst), 2);

    catalog.set_directory_ttl(0);
    VERSION.store(2, Ordering::SeqCst);
    BLOCK.store(true, Ordering::SeqCst);
    let stale = body_json(
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(stale[0]["label"], "商品 v1");
    while CALLS.load(Ordering::SeqCst) < 3 {
        tokio::time::sleep(std::time::Duration::from_millis(10)).await;
    }

    catalog.clear_directory_snapshots().await;
    VERSION.store(3, Ordering::SeqCst);
    BLOCK.store(false, Ordering::SeqCst);
    while CALLS.load(Ordering::SeqCst) < 4 {
        tokio::time::sleep(std::time::Duration::from_millis(10)).await;
    }
    tokio::time::sleep(std::time::Duration::from_millis(50)).await;

    let products = tokio::time::timeout(std::time::Duration::from_secs(3), async {
        loop {
            let response =
                respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie))
                    .await;
            if response.status() == StatusCode::OK {
                break body_json(response).await;
            }
            tokio::time::sleep(std::time::Duration::from_millis(10)).await;
        }
    })
    .await
    .expect("旧 generation 的刷新不得阻止新快照重建");
    assert_eq!(products[0]["label"], "商品 v3");
    assert_eq!(
        CALLS.load(Ordering::SeqCst),
        6,
        "旧刷新结果被丢弃后应重新拉取客户和商品"
    );
}

// 后台刷新失败时保留旧快照，接口继续成功返回旧数据而不是 5xx。
#[tokio::test]
async fn failed_catalog_refresh_keeps_serving_stale_snapshot() {
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
    static CALLS: AtomicUsize = AtomicUsize::new(0);
    static FAIL: AtomicBool = AtomicBool::new(false);
    CALLS.store(0, Ordering::SeqCst);
    FAIL.store(false, Ordering::SeqCst);
    let catalog = catalog::test_catalog(|path, _| {
        CALLS.fetch_add(1, Ordering::SeqCst);
        if FAIL.load(Ordering::SeqCst) {
            return Err(Error(StatusCode::BAD_GATEWAY, "上游暂时不可用".into()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((
                StatusCode::OK,
                json!({"source":{"table":{
                    "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                    "rows":[[1,"客户甲"]],
                    "page":{"total":1}
                }}}),
            ));
        }
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":[{"id":"product_id"},{"id":"product_code"},{"id":"product_name"},{"id":"unit"}],
                "rows":[[11,"SKU-OK","正常商品","箱"]],
                "page":{"total":1}
            }}}),
        ))
    });
    let (router, cookie) = catalog_test_router(catalog.clone()).await;

    let first = body_json(
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(first[0]["label"], "正常商品");
    assert_eq!(CALLS.load(Ordering::SeqCst), 2);

    catalog.set_directory_ttl(0);
    FAIL.store(true, Ordering::SeqCst);
    let stale = body_json(
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(stale[0]["label"], "正常商品");
    while CALLS.load(Ordering::SeqCst) < 3 {
        tokio::time::sleep(std::time::Duration::from_millis(10)).await;
    }
    tokio::time::sleep(std::time::Duration::from_millis(50)).await;

    // TTL 保持 0（快照仍然过期），失败退避窗口内多次请求不得再打上游。
    for _ in 0..3 {
        let still_old = body_json(
            respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await,
        )
        .await;
        assert_eq!(still_old[0]["label"], "正常商品");
    }
    assert_eq!(
        CALLS.load(Ordering::SeqCst),
        3,
        "刷新失败后的退避窗口内不得反复整拉"
    );

    // 把退避窗口调成 0 后，过期请求才允许再次尝试刷新。
    catalog.set_directory_refresh_backoff(0);
    let retried = body_json(
        respond_with_cookie(&router, "/api/catalog?kind=products", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(retried[0]["label"], "正常商品");
    while CALLS.load(Ordering::SeqCst) < 4 {
        tokio::time::sleep(std::time::Duration::from_millis(10)).await;
    }
    assert_eq!(
        CALLS.load(Ordering::SeqCst),
        4,
        "退避窗口结束后应允许一次重试"
    );
}

#[tokio::test]
async fn zhibang_reads_use_gateway_identity_and_staff_session_only_for_contract() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let upstream = catalog::test_catalog(|path, data| {
        if path.ends_with("/login") {
            let username = data["datas"][0]["val"].as_str().unwrap();
            let password = data["datas"][1]["val"].as_str().unwrap();
            let token = match (username, password) {
                ("txt:alice", "txt:alice-password") => "token-a",
                ("txt:bob", "txt:bob-password") => "token-b",
                _ => return Ok((StatusCode::OK, json!({"header":{"status":1}}))),
            };
            return Ok((
                StatusCode::OK,
                json!({"header":{"status":0,"session":token}}),
            ));
        }
        if path.ends_with("/sale/contract/add") {
            // 合同新增的员工会话经 ZBAPI-Token 头进入，请求体 session 为空。
            assert_eq!(data["session"], "");
            return Ok((StatusCode::OK, json!({"Code":200,"header":{"status":0}})));
        }
        if path.ends_with("/custom/add.asp?edit=1") {
            return Ok((
                StatusCode::OK,
                json!({"header":{"status":0},"body":{"bill":{"value":1,"groups":[]}}}),
            ));
        }
        assert!(path.ends_with("/custom/list.asp"));
        // 档案读取一律以 gateway 身份发出：请求体 session 为空串，
        // 无论调用者是员工还是客户门户。
        assert_eq!(data["session"], "");
        Ok((
            StatusCode::OK,
            json!({"header":{"status":0},"source":{"table":{
                "cols":[{"id":"customer_id"},{"id":"customer_name"}],"rows":[[1,"Direct customer"]]
            }}}),
        ))
    });
    let catalog_for_contract = upstream.clone();
    let router = app(
        AppState {
            order_number_prefix: "SO-".into(),
            db: db.clone(),
            catalog: upstream,
            auth: Auth::new(auth::hash_password("local-test-password").unwrap(), false),
        },
        PathBuf::new(),
    );
    let mut staff_cookies = Vec::new();
    for (username, password) in [("alice", "alice-password"), ("bob", "bob-password")] {
        let login = respond(
            &router,
            "/api/auth/login",
            Some(json!({"username":username,"password":password})),
        )
        .await;
        assert_eq!(login.status(), StatusCode::OK);
        let cookie = login.headers()[header::SET_COOKIE]
            .to_str()
            .unwrap()
            .split(';')
            .next()
            .unwrap()
            .to_string();
        let login_body = login.into_body().collect().await.unwrap().to_bytes();
        // 登录响应不回传智邦会话；会话只保存在服务端供合同新增使用。
        assert!(!String::from_utf8_lossy(&login_body).contains("token-"));
        staff_cookies.push(cookie);
    }
    // 客户门户登录不需要智邦会话，档案读取与员工一致走 gateway 身份。
    let customer_hash = auth::hash_password("customer-password").unwrap();
    sqlx::query(
        "INSERT INTO accounts(username,role,customer_id,customer_name,password_hash,created_at,created_by)
         VALUES('cust','customer',1,'Direct customer',?,'2026-12-01','admin')",
    )
    .bind(&customer_hash)
    .execute(&db)
    .await
    .unwrap();
    let customer_login = respond(
        &router,
        "/api/auth/login",
        Some(json!({"username":"cust","password":"customer-password"})),
    )
    .await;
    assert_eq!(customer_login.status(), StatusCode::OK);
    let customer_cookie = customer_login.headers()[header::SET_COOKIE]
        .to_str()
        .unwrap()
        .split(';')
        .next()
        .unwrap()
        .to_string();
    let customer_body: Value = serde_json::from_slice(
        &customer_login
            .into_body()
            .collect()
            .await
            .unwrap()
            .to_bytes(),
    )
    .unwrap();
    assert_eq!(customer_body["role"], "customer");
    // 员工与客户门户的档案读取都走 gateway 身份。
    let alice = respond_with_cookie(
        &router,
        "/api/customers?search=alice",
        None,
        Some(&staff_cookies[0]),
    )
    .await;
    assert_eq!(alice.status(), StatusCode::OK);
    let bob = respond_with_cookie(
        &router,
        "/api/customers?search=bob",
        None,
        Some(&staff_cookies[1]),
    )
    .await;
    assert_eq!(bob.status(), StatusCode::OK);
    let customer_read = respond_with_cookie(
        &router,
        "/api/customers?search=customer",
        None,
        Some(&customer_cookie),
    )
    .await;
    assert_eq!(customer_read.status(), StatusCode::OK);
    // 合同新增仍要求员工本人智邦会话（None 会话被拒绝）。
    catalog_for_contract
        .add_contract(Some("token-a"), json!({"session":"","datas":[]}))
        .await
        .unwrap();
    assert!(matches!(
        catalog_for_contract
            .add_contract(None, json!({"session":"","datas":[]}))
            .await,
        Err(Error(StatusCode::FORBIDDEN, _))
    ));
}

async fn respond(app: &Router, uri: &str, payload: Option<Value>) -> Response {
    respond_with_cookie(app, uri, payload, None).await
}

#[tokio::test]
async fn contract_lookup_checks_order_access_and_exact_match() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let upstream = catalog::test_catalog(|path, data| {
        assert!(path.ends_with("/contract/billlist.asp"));
        // 有员工会话时按调用者会话回查；管理员等无会话调用退回 gateway 身份（空串）。
        if data["session"] != "" {
            assert_eq!(data["session"], "owner-token");
        }
        assert_eq!(data["datas"][0]["id"], "htbh");
        let number = data["datas"][0]["val"].as_str().unwrap();
        // Put the fuzzy result first and vary the column order.
        let mut rows = vec![json!(["Other customer", format!("{number}-extra"), 9])];
        match number {
            "FOUND" | "LINKED" | "DUPLICATE" | "PAGED" => {
                rows.push(json!(["Order customer", number, {"value": "42"}]));
            }
            "MISMATCH" => rows.push(json!(["Other customer", number, 42])),
            "MISSING" => (),
            _ => panic!("Unexpected contract lookup: {number}"),
        }
        if number == "DUPLICATE" {
            rows.push(json!(["Other customer", number, 43]));
        }
        let total = if number == "PAGED" { 60 } else { rows.len() };
        Ok((
            StatusCode::OK,
            json!({"header":{"status":0},"source":{"table":{
                "cols":[{"id":"CompanyName"},{"id":"htbh"},{"id":"ord"}],
                "rows":rows,"page":{"total":total}
            }}}),
        ))
    });
    let snapshot = json!({
        "customer_name":"Order customer","zhibang_name":"Order customer","address":"",
        "rebate_bps":0,"rebate_cents":1234,"total_cents":0,"freight_cents":1452,"lines":[]
    });
    for (id, number, state) in [
        ("found", "FOUND", "approved"),
        ("linked", "LOCAL", "approved"),
        ("missing", "MISSING", "approved"),
        ("duplicate", "DUPLICATE", "approved"),
        ("mismatch", "MISMATCH", "approved"),
        ("paged", "PAGED", "approved"),
        ("pending", "PENDING", "pending"),
    ] {
        sqlx::query(
            "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body,created_by)
             VALUES(?,?,1,?,'2026-12-01',?,0,'{}','owner')",
        )
        .bind(id)
        .bind(number)
        .bind(state)
        .bind(snapshot.to_string())
        .execute(&db)
        .await
        .unwrap();
    }
    sqlx::query("INSERT INTO contract_exports(order_id,external_number,zhibang_number) VALUES('linked','LOCAL','LINKED'),('found','FOUND',NULL)")
        .execute(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let mut cookies = Vec::new();
    for (username, token, admin) in [
        ("owner", Some("owner-token"), false),
        ("other", Some("other-token"), false),
        ("admin", None, true),
    ] {
        let id = auth
            .issue(Identity {
                username: username.into(),
                token: token.map(str::to_owned),
                admin,
                review_finance: false,
                access: Default::default(),
            })
            .await;
        cookies.push(format!("sales_session={id}"));
    }
    let router = app(
        AppState {
            order_number_prefix: "SO-".into(),
            db: db.clone(),
            catalog: upstream,
            auth,
        },
        PathBuf::new(),
    );
    for (id, expected) in [
        (
            "found",
            json!({"status":"found","number":"FOUND","id":"42"}),
        ),
        (
            "linked",
            json!({"status":"found","number":"LINKED","id":"42"}),
        ),
        ("missing", json!({"status":"not_found"})),
        ("duplicate", json!({"status":"ambiguous"})),
        ("mismatch", json!({"status":"customer_mismatch"})),
        ("paged", json!({"status":"incomplete"})),
    ] {
        let uri = format!("/api/orders/{id}/contract-lookup");
        let reply = respond_with_cookie(&router, &uri, None, Some(&cookies[0])).await;
        assert_eq!(reply.status(), StatusCode::OK);
        let body = reply.into_body().collect().await.unwrap().to_bytes();
        assert_eq!(serde_json::from_slice::<Value>(&body).unwrap(), expected);
    }
    // 无智邦会话的管理员改用 gateway 身份回查，仍然可用。
    let admin_lookup = respond_with_cookie(
        &router,
        "/api/orders/found/contract-lookup",
        None,
        Some(&cookies[2]),
    )
    .await;
    assert_eq!(admin_lookup.status(), StatusCode::OK);
    let admin_body = admin_lookup.into_body().collect().await.unwrap().to_bytes();
    assert_eq!(
        serde_json::from_slice::<Value>(&admin_body).unwrap(),
        json!({"status":"found","number":"FOUND","id":"42"})
    );
    for (id, index, expected) in [
        ("found", 1, StatusCode::NOT_FOUND),
        ("pending", 0, StatusCode::CONFLICT),
    ] {
        let uri = format!("/api/orders/{id}/contract-lookup");
        assert_eq!(
            respond_with_cookie(&router, &uri, None, Some(&cookies[index]))
                .await
                .status(),
            expected
        );
    }
    let linked_number: Option<String> =
        sqlx::query_scalar("SELECT zhibang_number FROM contract_exports WHERE order_id='found'")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(linked_number, None);
    let preview = respond_with_cookie(
        &router,
        "/api/orders/found/contract-preview",
        None,
        Some(&cookies[0]),
    )
    .await;
    assert_eq!(preview.status(), StatusCode::OK);
    let preview: Value =
        serde_json::from_slice(&preview.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(
        preview["contract"]["!B__SysCusmf_0_11001_9001_0"],
        json!(12.34)
    );
    assert_eq!(preview["contract"]["!B__SysCusmf_0_11001_9002_0"], "无搭赠");
    assert_eq!(
        preview["contract"]["!B__SysCusmf_0_11001_9003_0"],
        json!(14.52)
    );
    assert_eq!(preview["contract"].get("Extras"), None);
}

async fn respond_with_cookie(
    app: &Router,
    uri: &str,
    payload: Option<Value>,
    cookie: Option<&str>,
) -> Response {
    let request = match payload {
        Some(body) => Request::post(uri)
            .header("content-type", "application/json")
            .body(Body::from(body.to_string()))
            .unwrap(),
        None => Request::get(uri).body(Body::empty()).unwrap(),
    };
    let mut request = request;
    if let Some(cookie) = cookie {
        request
            .headers_mut()
            .insert(header::COOKIE, cookie.parse().unwrap());
    }
    app.clone().oneshot(request).await.unwrap()
}

async fn request(app: &Router, uri: &str, payload: Option<Value>) -> (StatusCode, Value) {
    let response = respond(app, uri, payload).await;
    let status = response.status();
    let bytes = response.into_body().collect().await.unwrap().to_bytes();
    (
        status,
        serde_json::from_slice(&bytes).unwrap_or(Value::Null),
    )
}

async fn workbook(app: &Router, uri: &str) -> ZipArchive<Cursor<Vec<u8>>> {
    let reply = respond(app, uri, None).await;
    assert_eq!(reply.status(), StatusCode::OK);
    assert_eq!(
        reply.headers()[header::CONTENT_TYPE],
        "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
    );
    let content = reply.into_body().collect().await.unwrap().to_bytes();
    ZipArchive::new(Cursor::new(content.to_vec())).unwrap()
}

#[tokio::test]
async fn customer_catalog_hides_scheme_details_but_keeps_price_source() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let customer = auth
        .issue(Identity {
            username: "shop-1".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: auth::AccountAccess {
                customer_id: Some(1),
            },
        })
        .await;
    let customer_cookie = format!("sales_session={customer}");
    let staff = auth
        .issue(Identity {
            username: "sales-1".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let staff_cookie = format!("sales_session={staff}");
    let router = app(
        AppState {
            db,
            catalog: Catalog::Demo,
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let input = json!({
        "request_id": Uuid::new_v4(),
        "customer_id": 1,
        "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
        "items": [{"product_id": 1, "quantity": 10}]
    });

    // 客户身份：/api/products 不含 scheme；/api/quote 行不含方案名称与有效期窗口；
    // 但 price_source 保留，客户仍能区分客户专属价与档案价。
    let products = respond_with_cookie(
        &router,
        "/api/products?customer_id=1",
        None,
        Some(&customer_cookie),
    )
    .await
    .into_body()
    .collect()
    .await
    .unwrap()
    .to_bytes();
    let products: Value = serde_json::from_slice(&products).unwrap();
    let product = &products[0];
    assert_eq!(product["price_source"], "catalog");
    assert!(product.get("scheme").is_none());
    for key in ["scheme_title", "effect_from", "effect_to", "refreshed_at"] {
        assert!(product.get(key).is_none(), "products 含 {key}");
    }
    let quote = respond_with_cookie(
        &router,
        "/api/quote",
        Some(input.clone()),
        Some(&customer_cookie),
    )
    .await;
    assert_eq!(quote.status(), StatusCode::OK);
    let quote: Value =
        serde_json::from_slice(&quote.into_body().collect().await.unwrap().to_bytes()).unwrap();
    let line = &quote["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| !line["gift"].as_bool().unwrap_or(false))
        .unwrap()
        .clone();
    assert_eq!(line["price_source"], "catalog");
    for key in ["scheme_title", "effect_from", "effect_to", "refreshed_at"] {
        assert!(line.get(key).is_none(), "quote 行含 {key}");
    }

    // 员工身份：价格来源字段仍然完整返回。
    let products = respond_with_cookie(
        &router,
        "/api/products?customer_id=1",
        None,
        Some(&staff_cookie),
    )
    .await
    .into_body()
    .collect()
    .await
    .unwrap()
    .to_bytes();
    let products: Value = serde_json::from_slice(&products).unwrap();
    assert_eq!(products[0]["price_source"], "catalog");
    let quote = respond_with_cookie(&router, "/api/quote", Some(input), Some(&staff_cookie)).await;
    assert_eq!(quote.status(), StatusCode::OK);
    let quote: Value =
        serde_json::from_slice(&quote.into_body().collect().await.unwrap().to_bytes()).unwrap();
    let line = &quote["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| !line["gift"].as_bool().unwrap_or(false))
        .unwrap()
        .clone();
    assert_eq!(line["price_source"], "catalog");
}

fn xml(workbook: &mut ZipArchive<Cursor<Vec<u8>>>, part: &str) -> String {
    let mut contents = String::new();
    workbook
        .by_name(part)
        .unwrap()
        .read_to_string(&mut contents)
        .unwrap();
    contents
}

#[tokio::test]
async fn approved_order_preserves_gift_rebate_and_idempotency() {
    let db = sqlx::sqlite::SqlitePoolOptions::new()
        .max_connections(1)
        .connect("sqlite::memory:")
        .await
        .unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    sqlx::raw_sql(include_str!("../demo/seed.sql"))
        .execute(&db)
        .await
        .unwrap();
    let masters: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM sqlite_master WHERE name IN ('customers','products','customer_prices')"
    ).fetch_one(&db).await.unwrap();
    assert_eq!(masters, 0);
    for (username, role) in [("worker-a", "review_finance"), ("policy-worker", "admin")] {
        sqlx::query(
            "INSERT INTO accounts(username,role,created_at,created_by) VALUES(?,?,'2026-12-01T00:00:00.000Z','test')",
        )
        .bind(username)
        .bind(role)
        .execute(&db)
        .await
        .unwrap();
    }
    let auth = Auth::new(auth::hash_password("test-local-admin").unwrap(), true);
    let router = app(
        AppState {
            order_number_prefix: "SO-".into(),
            db: db.clone(),
            catalog: Catalog::Demo,
            auth: auth.clone(),
        },
        PathBuf::from("web/dist"),
    );
    assert_eq!(
        respond(&router, "/api/orders", None).await.status(),
        StatusCode::UNAUTHORIZED
    );
    assert_eq!(
        respond(&router, "/api/rebates/export", None).await.status(),
        StatusCode::UNAUTHORIZED
    );
    let bad_login = respond(
        &router,
        "/api/auth/login",
        Some(json!({"username":"admin","password":"wrong"})),
    )
    .await;
    assert_eq!(bad_login.status(), StatusCode::UNAUTHORIZED);
    let login = respond(
        &router,
        "/api/auth/login",
        Some(json!({"username":"admin","password":"test-local-admin"})),
    )
    .await;
    assert_eq!(login.status(), StatusCode::OK);
    let cookie = login.headers()[header::SET_COOKIE].to_str().unwrap();
    assert!(
        cookie.contains("HttpOnly")
            && cookie.contains("SameSite=Strict")
            && cookie.contains("Secure")
    );
    let admin_cookie = cookie.split(';').next().unwrap().to_owned();
    let owner_id = auth
        .issue(Identity {
            username: "worker-a".into(),
            token: Some("test-token-a".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let owner_cookie = format!("sales_session={owner_id}");
    let other_id = auth
        .issue(Identity {
            username: "worker-b".into(),
            token: Some("test-token-b".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let other_cookie = format!("sales_session={other_id}");
    let app = router.clone().layer(axum::middleware::from_fn({
        let owner_cookie = owner_cookie.clone();
        move |mut request: axum::extract::Request, next: axum::middleware::Next| {
            let cookie = owner_cookie.clone();
            async move {
                request
                    .headers_mut()
                    .insert(header::COOKIE, cookie.parse().unwrap());
                next.run(request).await
            }
        }
    }));

    let (_, customers) = request(&app, "/api/customers?customer_id=1", None).await;
    assert_eq!(customers[0]["id"], 1);
    let (_, products) = request(&app, "/api/products?customer_id=1", None).await;
    assert_eq!(products[0]["price_cents"], 9200);
    let id = Uuid::new_v4();
    let mut input = json!({"request_id":id,"customer_id":1,"header":{"invoice_type":"模拟票据","invoice_tax_rate":13},"items":[{"product_id":1,"quantity":10}]});
    let (status, quote) = request(&app, "/api/quote", Some(input.clone())).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(quote["total_cents"], 92000);
    assert_eq!(quote["lines"][1]["quantity"], 2);
    assert_eq!(quote["lines"][1]["gift"], true);
    let rule_path = "/api/admin/rules/1/1";
    let rule = json!({"rebate_bps":500,"gift":{"product_id":2,"buy_quantity":10,"quantity":3,"label":"客户专属"}});
    assert_eq!(
        respond_with_cookie(&router, rule_path, Some(rule.clone()), Some(&owner_cookie))
            .await
            .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        respond_with_cookie(&router, rule_path, Some(rule), Some(&admin_cookie))
            .await
            .status(),
        StatusCode::OK
    );
    let (_, custom) = request(&app, "/api/quote", Some(input.clone())).await;
    assert_eq!(custom["rebate_cents"], 4600);
    assert_eq!(custom["lines"][1]["quantity"], 3);
    assert_eq!(custom["lines"][1]["code"], "DEMO-002");
    let mut second_customer = input.clone();
    second_customer["customer_id"] = json!(2);
    let (_, second_quote) = request(&app, "/api/quote", Some(second_customer)).await;
    assert_eq!(second_quote["lines"][1]["code"], "DEMO-001");
    assert_eq!(second_quote["rebate_cents"], 1470);
    let operator = auth
        .issue(Identity {
            username: "policy-worker".into(),
            token: Some("policy-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let operator_cookie = format!("sales_session={operator}");
    let fixed = json!({
        "rebate_bps":0,"rebate_per_unit_cents":125,
        "gift":{"product_id":2,"buy_quantity":10,"quantity":3,"label":"客户定额","repeat":true,"max_uses":2}
    });
    assert_eq!(
        respond_with_cookie(
            &router,
            rule_path,
            Some(fixed.clone()),
            Some(&operator_cookie)
        )
        .await
        .status(),
        StatusCode::OK
    );
    let mut thirty = input.clone();
    thirty["items"][0]["quantity"] = json!(30);
    let (_, fixed_quote) = request(&app, "/api/quote", Some(thirty.clone())).await;
    assert_eq!(fixed_quote["rebate_cents"], 3750);
    assert_eq!(fixed_quote["product_rebate_per_unit_cents"]["1"], 125);
    assert_eq!(fixed_quote["lines"][1]["quantity"], 6);
    let mut once = fixed.clone();
    once["gift"]["repeat"] = json!(false);
    once["gift"]["max_uses"] = Value::Null;
    assert_eq!(
        respond_with_cookie(&router, rule_path, Some(once), Some(&operator_cookie))
            .await
            .status(),
        StatusCode::OK
    );
    let (_, once_quote) = request(&app, "/api/quote", Some(thirty)).await;
    assert_eq!(once_quote["lines"][1]["quantity"], 3);
    let mut expired = fixed;
    expired["ends_on"] = json!("2020-01-01");
    assert_eq!(
        respond_with_cookie(&router, rule_path, Some(expired), Some(&operator_cookie))
            .await
            .status(),
        StatusCode::OK
    );
    assert_eq!(
        request(&app, "/api/quote", Some(input.clone())).await.1,
        quote
    );
    assert_eq!(respond_with_cookie(&router,rule_path,Some(json!({"rebate_bps":200,"gift":{"product_id":1,"buy_quantity":10,"quantity":2,"label":"买 10 箱赠 2 箱"}})),Some(&admin_cookie)).await.status(),StatusCode::OK);

    input["expected"] = quote.clone();
    input["expected"]["total_cents"] = json!(90000);
    assert_eq!(
        request(&app, "/api/orders", Some(input.clone())).await.0,
        StatusCode::CONFLICT
    );
    input["expected"] = quote;
    assert_eq!(
        request(&app, "/api/orders", Some(input.clone())).await.0,
        StatusCode::CONFLICT
    );
    let (_, current_quote) = request(&app, "/api/quote", Some(input.clone())).await;
    input["expected"] = current_quote;
    let (status, created) = request(&app, "/api/orders", Some(input.clone())).await;
    assert_eq!(status, StatusCode::OK);
    assert_eq!(request(&app, "/api/orders", Some(input)).await.1, created);

    let root = format!("/api/orders/{id}");
    assert_eq!(
        respond_with_cookie(
            &router,
            rule_path,
            Some(json!({"rebate_bps":900,"gift":null})),
            Some(&admin_cookie)
        )
        .await
        .status(),
        StatusCode::OK
    );
    let (_, no_gift) = request(&app,"/api/quote",Some(json!({"request_id":Uuid::new_v4(),"customer_id":1,"header":{"invoice_type":"模拟票据","invoice_tax_rate":13},"items":[{"product_id":1,"quantity":10}]}))).await;
    assert_eq!(no_gift["lines"].as_array().unwrap().len(), 1);
    let actions = format!("{root}/actions");
    let (a, b) = tokio::join!(
        request(&app, &actions, Some(json!("approve"))),
        request(&app, &actions, Some(json!("approve")))
    );
    assert!(matches!(
        (a.0, b.0),
        (StatusCode::OK, StatusCode::CONFLICT) | (StatusCode::CONFLICT, StatusCode::OK)
    ));
    let (_, report) = request(&app, "/api/rebates", None).await;
    assert_eq!(report["customers"][0]["total_cents"], 1840);
    let (_, gifts) = request(&app, "/api/gifts", None).await;
    assert_eq!(gifts[0]["line"]["quantity"], 2);
    let (_, waiting) = request(
        &app,
        "/api/orders?contract_status=pending&has_gifts=true",
        None,
    )
    .await;
    assert_eq!(waiting.as_array().unwrap().len(), 1);
    let (_, no_gifts) = request(&app, "/api/orders?has_gifts=false", None).await;
    assert!(no_gifts.as_array().unwrap().is_empty());
    let (_, preview) = request(&app, &format!("{root}/contract-preview"), None).await;
    assert_eq!(
        preview["contract"]["contractList"][1]["Price"].as_f64(),
        Some(0.0)
    );
    assert!(!preview.to_string().contains("rebate_bps"));

    let adjustment_path = format!("{root}/rebate-adjustments");
    assert!(matches!(
        request(&app, &adjustment_path, Some(json!({}))).await.0,
        StatusCode::NOT_FOUND | StatusCode::METHOD_NOT_ALLOWED
    ));
    let (_, report) = request(&app, "/api/rebates", None).await;
    assert_eq!(report["customers"][0]["total_cents"], 1840);
    let (_, linked) = request(
        &app,
        &format!("{root}/contract-link"),
        Some(json!({"number":"MOCK-001"})),
    )
    .await;
    assert_eq!(linked["order"]["zhibang_number"], "MOCK-001");
    let (_, linked_filter) = request(&app, "/api/orders?contract_status=linked", None).await;
    assert_eq!(linked_filter[0]["order"]["zhibang_number"], "MOCK-001");
    assert_eq!(
        respond_with_cookie(&router, &root, None, Some(&other_cookie))
            .await
            .status(),
        StatusCode::NOT_FOUND
    );
    assert_eq!(
        respond_with_cookie(&router, &root, None, Some(&admin_cookie))
            .await
            .status(),
        StatusCode::OK
    );
    let response = respond_with_cookie(&router, "/api/rebates", None, Some(&other_cookie)).await;
    assert_eq!(response.status(), StatusCode::FORBIDDEN);

    let gift_query = "?product=demo-001&source=DEMO-001&order=mock-001&state=approved";
    let (_, gifts) = request(&app, &format!("/api/gifts{gift_query}"), None).await;
    assert_eq!(gifts[0]["source_code"], "DEMO-001");
    let mut gift_file = workbook(&app, &format!("/api/gifts/export{gift_query}")).await;
    let sheet = xml(&mut gift_file, "xl/worksheets/sheet1.xml");
    // 同一商品同时命中客户规则和通用规则：两条赠品行各自导出。
    assert!(sheet.contains("<autoFilter ref=\"A3:M5\""));
    assert!(sheet.contains("r=\"H4\"") && sheet.contains("r=\"H5\""));
    assert!(sheet.contains("<v>2</v>"));
    assert!(
        sheet.contains("r=\"M4\"") && sheet.contains("r=\"M5\""),
        "{sheet}"
    );
    assert!(sheet.contains("state=\"frozen\""));
    let shared = xml(&mut gift_file, "xl/sharedStrings.xml");
    assert!(
        shared.contains("来源") && shared.contains("搭赠"),
        "{shared}"
    );

    let (_, unfiltered) = request(&app, "/api/rebates", None).await;
    assert_eq!(unfiltered["customers"][0]["total_cents"], 1840);
    let number = created["order"]["number"].as_str().unwrap();
    let rebate_query = format!("?order={number}&sort=total&direction=desc");
    let (_, filtered) = request(&app, &format!("/api/rebates{rebate_query}"), None).await;
    assert_eq!(filtered["customers"][0]["total_cents"], 1840);
    assert_eq!(
        filtered["customers"][0]["entries"]
            .as_array()
            .unwrap()
            .len(),
        1
    );
    let mut rebate_file = workbook(&app, &format!("/api/rebates/export{rebate_query}")).await;
    for part in ["xl/worksheets/sheet1.xml", "xl/worksheets/sheet2.xml"] {
        assert!(
            xml(&mut rebate_file, part).contains("<v>18.4</v>"),
            "{part}"
        );
    }

    let (_, empty) = request(&app, "/api/gifts?product=not-found", None).await;
    assert!(empty.as_array().unwrap().is_empty());
    let mut empty_file = workbook(&app, "/api/gifts/export?product=not-found").await;
    assert!(xml(&mut empty_file, "xl/worksheets/sheet1.xml").contains("A3:M3"));
    let month_end = "/api/month-end/export";
    assert_eq!(
        respond_with_cookie(&router, month_end, None, Some(&other_cookie))
            .await
            .status(),
        StatusCode::FORBIDDEN
    );
    // 审核/财务与管理员都可以导出月末汇总。
    let finance = respond_with_cookie(&router, month_end, None, Some(&owner_cookie)).await;
    assert_eq!(finance.status(), StatusCode::OK);
    assert_eq!(
        respond_with_cookie(&router, month_end, None, Some(&admin_cookie))
            .await
            .status(),
        StatusCode::OK
    );
    let bytes = finance
        .into_body()
        .collect()
        .await
        .unwrap()
        .to_bytes()
        .to_vec();
    let mut finance = ZipArchive::new(Cursor::new(bytes)).unwrap();
    let sheets = xml(&mut finance, "xl/workbook.xml");
    for sheet in ["客户返利汇总", "返利明细", "赠送数量汇总", "赠送明细"] {
        assert!(sheets.contains(sheet));
    }
    assert!(xml(&mut finance, "xl/worksheets/sheet1.xml").contains("<v>18.4</v>"));
    assert!(xml(&mut finance, "xl/worksheets/sheet3.xml").contains("<v>2</v>"));
    let month_gifts = xml(&mut finance, "xl/worksheets/sheet4.xml");
    assert!(month_gifts.contains("r=\"M4\""), "{month_gifts}");
    let month_shared = xml(&mut finance, "xl/sharedStrings.xml");
    assert!(
        month_shared.contains("来源") && month_shared.contains("搭赠"),
        "{month_shared}"
    );
    let logout = respond_with_cookie(
        &router,
        "/api/auth/logout",
        Some(json!({})),
        Some(&owner_cookie),
    )
    .await;
    assert_eq!(logout.status(), StatusCode::NO_CONTENT);
    assert_eq!(
        respond_with_cookie(&router, &root, None, Some(&owner_cookie))
            .await
            .status(),
        StatusCode::UNAUTHORIZED
    );
}

async fn listed_order_numbers(app: &Router, uri: &str) -> Vec<String> {
    let (status, rows) = request(app, uri, None).await;
    assert_eq!(status, StatusCode::OK, "{uri}");
    rows.as_array()
        .unwrap()
        .iter()
        .map(|row| row["order"]["number"].as_str().unwrap().to_owned())
        .collect()
}

#[tokio::test]
async fn order_and_gift_filters_use_closed_date_ranges() {
    let db = sqlx::sqlite::SqlitePoolOptions::new()
        .max_connections(1)
        .connect("sqlite::memory:")
        .await
        .unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let snapshot = json!({
        "customer_name":"日期客户","zhibang_name":"日期客户","address":"",
        "rebate_bps":0,"rebate_cents":0,"total_cents":10000,
        "lines":[
            {"product_id":1,"code":"DEMO-001","name":"正品","unit":"箱",
             "quantity":10,"price_cents":1000,"gift":false,
             "policy":null,"source_product_id":null},
            {"product_id":2,"code":"DEMO-002","name":"赠品","unit":"箱",
             "quantity":2,"price_cents":0,"gift":true,
             "policy":"买十赠二","source_product_id":1}
        ]
    })
    .to_string();
    for (id, number, created_at, state) in [
        (
            "dated-0315",
            "SO-20260315",
            "2026-03-15T00:00:00+08:00",
            "pending",
        ),
        (
            "dated-0331",
            "SO-20260331",
            "2026-03-31T23:59:59+08:00",
            "approved",
        ),
        (
            "dated-0401",
            "SO-20260401",
            "2026-04-01T00:00:00+08:00",
            "pending",
        ),
        ("dated-0430", "SO-20260430", "2026-04-30", "approved"),
        (
            "dated-0501",
            "SO-20260501",
            "2026-05-01T12:30:00+08:00",
            "pending",
        ),
    ] {
        sqlx::query(
            "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body,created_by)
             VALUES(?,?,1,?,?,?,10000,'{}','admin')",
        )
        .bind(id)
        .bind(number)
        .bind(state)
        .bind(created_at)
        .bind(&snapshot)
        .execute(&db)
        .await
        .unwrap();
    }
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "admin".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let cookie = format!("sales_session={token}");
    let router = app(
        AppState {
            db,
            catalog: Catalog::Demo,
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let app = router.clone().layer(axum::middleware::from_fn({
        let cookie = cookie.clone();
        move |mut request: axum::extract::Request, next: axum::middleware::Next| {
            let cookie = cookie.clone();
            async move {
                request
                    .headers_mut()
                    .insert(header::COOKIE, cookie.parse().unwrap());
                next.run(request).await
            }
        }
    }));

    // 只有开始日期：包含开始当天，截止日期不限。
    assert_eq!(
        listed_order_numbers(&app, "/api/orders?date_from=2026-04-01").await,
        ["SO-20260501", "SO-20260430", "SO-20260401"]
    );
    // 只有截止日期：包含截止当天。
    assert_eq!(
        listed_order_numbers(&app, "/api/orders?date_to=2026-03-31").await,
        ["SO-20260331", "SO-20260315"]
    );
    // 闭区间：开始和截止当天都包含。
    assert_eq!(
        listed_order_numbers(&app, "/api/orders?date_from=2026-03-15&date_to=2026-03-31").await,
        ["SO-20260331", "SO-20260315"]
    );
    assert!(
        listed_order_numbers(&app, "/api/orders?date_from=2026-03-16&date_to=2026-03-30")
            .await
            .is_empty()
    );
    // 单日区间。
    assert_eq!(
        listed_order_numbers(&app, "/api/orders?date_from=2026-04-30&date_to=2026-04-30").await,
        ["SO-20260430"]
    );
    // 与月份、状态按 AND 组合。
    assert_eq!(
        listed_order_numbers(&app, "/api/orders?month=2026-04&state=approved").await,
        ["SO-20260430"]
    );
    assert!(
        listed_order_numbers(
            &app,
            "/api/orders?month=2026-04&state=approved&date_from=2026-04-01&date_to=2026-04-29"
        )
        .await
        .is_empty()
    );
    assert!(
        listed_order_numbers(&app, "/api/orders?month=2026-04&date_from=2026-05-01")
            .await
            .is_empty()
    );
    // 空串视为未设置，前端清空日期时不会报错。
    assert_eq!(
        listed_order_numbers(&app, "/api/orders?date_from=&date_to=")
            .await
            .len(),
        5
    );

    // 非法日期与倒置区间返回 400，错误信息为中文。
    for (uri, message) in [
        (
            "/api/orders?date_from=2026-02-30",
            "开始日期格式为 YYYY-MM-DD",
        ),
        (
            "/api/orders?date_to=2026/04/01",
            "截止日期格式为 YYYY-MM-DD",
        ),
        (
            "/api/orders?date_from=2026-04-10&date_to=2026-04-01",
            "开始日期不能晚于截止日期",
        ),
    ] {
        let (status, body) = request(&app, uri, None).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{uri}");
        assert_eq!(body["error"], json!(message), "{uri}");
    }
    for uri in [
        "/api/orders/export?date_from=2026-02-30",
        "/api/gifts?date_to=2026-13-01",
        "/api/gifts/export?date_from=2026-04-10&date_to=2026-04-01",
        "/api/reports/gifts?date_from=2026-04-31",
    ] {
        assert_eq!(
            respond(&app, uri, None).await.status(),
            StatusCode::BAD_REQUEST,
            "{uri}"
        );
    }

    // 订单导出与列表使用同一套过滤条件。
    let mut ranged = workbook(
        &app,
        "/api/orders/export?date_from=2026-03-15&date_to=2026-03-31",
    )
    .await;
    let sheet = xml(&mut ranged, "xl/worksheets/sheet1.xml");
    assert!(sheet.contains("<autoFilter ref=\"A3:J5\""), "{sheet}");
    let mut all = workbook(&app, "/api/orders/export").await;
    assert!(xml(&mut all, "xl/worksheets/sheet1.xml").contains("<autoFilter ref=\"A3:J8\""));

    // 搭赠查询、报表别名与导出使用同一套日期过滤。
    let (_, gifts) = request(
        &app,
        "/api/gifts?date_from=2026-03-15&date_to=2026-03-31",
        None,
    )
    .await;
    assert_eq!(gifts.as_array().unwrap().len(), 2);
    let (_, aliased) = request(
        &app,
        "/api/reports/gifts?date_from=2026-03-15&date_to=2026-03-31",
        None,
    )
    .await;
    assert_eq!(aliased, gifts);
    let (_, april_gifts) =
        request(&app, "/api/gifts?month=2026-04&date_from=2026-04-02", None).await;
    assert_eq!(april_gifts.as_array().unwrap().len(), 1);
    assert_eq!(april_gifts[0]["number"], "SO-20260430");
    let mut gift_file = workbook(
        &app,
        "/api/reports/gifts/export?date_from=2026-03-15&date_to=2026-03-31",
    )
    .await;
    assert!(xml(&mut gift_file, "xl/worksheets/sheet1.xml").contains("<autoFilter ref=\"A3:M5\""));
    let mut all_gifts = workbook(&app, "/api/gifts/export").await;
    assert!(xml(&mut all_gifts, "xl/worksheets/sheet1.xml").contains("<autoFilter ref=\"A3:M8\""));
}

async fn insert_existing_order(
    conn: &mut SqliteConnection,
    id: &str,
    number: &str,
    created_at: &str,
) {
    sqlx::query(
        "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body)
         VALUES(?,?,1,'pending',?,'{}',0,'{}')",
    )
    .bind(id)
    .bind(number)
    .bind(created_at)
    .execute(&mut *conn)
    .await
    .unwrap();
}

#[tokio::test]
async fn order_number_counter_is_daily_atomic_and_rolls_back() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let mut conn = db.acquire().await.unwrap();
    let day_one_morning =
        chrono::DateTime::parse_from_rfc3339("2026-12-03T09:30:00+08:00").unwrap();
    let day_one_night = chrono::DateTime::parse_from_rfc3339("2026-12-03T23:59:59+08:00").unwrap();
    let day_two = chrono::DateTime::parse_from_rfc3339("2026-12-04T00:00:00+08:00").unwrap();
    let day_three = chrono::DateTime::parse_from_rfc3339("2026-12-05T10:00:00+08:00").unwrap();

    // 同一自然日连续取号，跨日重新从 0001 开始。
    assert_eq!(
        next_order_number(&mut conn, "SO-", &day_one_morning)
            .await
            .unwrap(),
        "SO-20261203-0001"
    );
    assert_eq!(
        next_order_number(&mut conn, "SO-", &day_one_night)
            .await
            .unwrap(),
        "SO-20261203-0002"
    );
    assert_eq!(
        next_order_number(&mut conn, "SO-", &day_two).await.unwrap(),
        "SO-20261204-0001"
    );
    // 前缀来自配置，日计数只按日期继承。
    assert_eq!(
        next_order_number(&mut conn, "BD-", &day_two).await.unwrap(),
        "BD-20261204-0002"
    );

    // 事务回滚不消耗序号：回滚前的取号（0003）作废，回滚后仍从 0003 继续。
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await.unwrap();
    assert_eq!(
        next_order_number(&mut tx, "SO-", &day_two).await.unwrap(),
        "SO-20261204-0003"
    );
    tx.rollback().await.unwrap();
    assert_eq!(
        next_order_number(&mut conn, "SO-", &day_two).await.unwrap(),
        "SO-20261204-0003"
    );

    // 历史手工编号已占用时继续向后跳过。
    insert_existing_order(
        &mut conn,
        "legacy-1",
        "SO-20261204-0004",
        "2026-12-04T08:00:00+08:00",
    )
    .await;
    assert_eq!(
        next_order_number(&mut conn, "SO-", &day_two).await.unwrap(),
        "SO-20261204-0005"
    );

    // 超过 9999 自然扩展为 5 位。
    sqlx::query("INSERT INTO order_number_counters(day,last_seq) VALUES('20261205',9999)")
        .execute(&mut *conn)
        .await
        .unwrap();
    assert_eq!(
        next_order_number(&mut conn, "SO-", &day_three)
            .await
            .unwrap(),
        "SO-20261205-10000"
    );
}

#[tokio::test]
async fn created_orders_use_daily_system_numbers_and_ignore_client_value() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog: Catalog::Demo,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let identity = Identity {
        username: "tester".into(),
        token: None,
        admin: true,
        review_finance: false,
        access: Default::default(),
    };
    let input = |client_number: &str| OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: 1,
        order_number: Some(client_number.to_owned()),
        header: ContractHeader {
            invoice_type: Some("模拟票据".into()),
            invoice_tax_rate: Some(13),
            ..Default::default()
        },
        items: vec![Item {
            product_id: 1,
            quantity: 1,
            ..Default::default()
        }],
        remark: String::new(),
        address: String::new(),
        delivery_method: Some(DeliveryMethod::Pickup),
        freight_mode: None,
        logistics_company: None,
        draft: None,
        manual_terms: None,
        expected: None,
    };
    let day = local_time().format("%Y%m%d").to_string();

    let mut first = input("SO-CLIENT-0001");
    let expected = calculate(&state, &identity, &first, catalog::CatalogRead::Fresh)
        .await
        .unwrap()
        .for_viewer(&identity);
    first.expected = Some(expected);
    let first_body = serde_json::to_value(&first).unwrap();
    let Json(first_order) = create_order(
        identity.clone(),
        state.clone(),
        serde_json::from_value(first_body.clone()).unwrap(),
    )
    .await
    .unwrap();
    assert_eq!(first_order["order"]["number"], format!("SO-{day}-0001"));

    // 同一请求重试命中幂等结果，不消耗序号。
    let Json(replayed) = create_order(
        identity.clone(),
        state.clone(),
        serde_json::from_value(first_body).unwrap(),
    )
    .await
    .unwrap();
    assert_eq!(replayed["order"]["number"], format!("SO-{day}-0001"));

    // 第二个订单取 0002，客户端传入的编号被忽略。
    let mut second = input("SO-CLIENT-0002");
    let expected = calculate(&state, &identity, &second, catalog::CatalogRead::Fresh)
        .await
        .unwrap()
        .for_viewer(&identity);
    second.expected = Some(expected);
    let Json(second_order) = create_order(identity.clone(), state.clone(), second)
        .await
        .unwrap();
    assert_eq!(second_order["order"]["number"], format!("SO-{day}-0002"));

    let counters: Vec<(String, i64)> =
        sqlx::query_as("SELECT day,last_seq FROM order_number_counters")
            .fetch_all(&state.db)
            .await
            .unwrap();
    assert_eq!(counters, [(day, 2)]);
}

fn password_matches(hash: &str, password: &str) -> bool {
    PasswordHash::new(hash).ok().is_some_and(|hash| {
        Argon2::default()
            .verify_password(password.as_bytes(), &hash)
            .is_ok()
    })
}

async fn delete_with_cookie(app: &Router, uri: &str, cookie: &str) -> Response {
    let request = Request::delete(uri)
        .header(header::COOKIE, cookie)
        .body(Body::empty())
        .unwrap();
    app.clone().oneshot(request).await.unwrap()
}

fn cookie(response: &Response) -> String {
    response.headers()[header::SET_COOKIE]
        .to_str()
        .unwrap()
        .split(';')
        .next()
        .unwrap()
        .to_owned()
}

#[tokio::test]
async fn logged_out_session_requests_do_not_clear_a_new_login_cookie() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let hash = auth::hash_password("session-test-password").unwrap();
    sqlx::query(
        "INSERT INTO accounts(username,role,customer_id,customer_name,password_hash,created_at,created_by)
         VALUES('session-customer','customer',1,'测试客户',?,'2026-12-01','admin')",
    )
    .bind(&hash)
    .execute(&db)
    .await
    .unwrap();
    let router = app(
        AppState {
            db,
            catalog: Catalog::Demo,
            auth: Auth::new(hash, true),
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let login_a = respond(
        &router,
        "/api/auth/login",
        Some(json!({"username":"session-customer","password":"session-test-password"})),
    )
    .await;
    assert_eq!(login_a.status(), StatusCode::OK);
    let cookie_a = cookie(&login_a);
    let logout = respond_with_cookie(
        &router,
        "/api/auth/logout",
        Some(json!({})),
        Some(&cookie_a),
    )
    .await;
    assert_eq!(logout.status(), StatusCode::NO_CONTENT);
    assert_eq!(
        logout.headers()[header::SET_COOKIE],
        "sales_session=; Path=/; HttpOnly; SameSite=Strict; Max-Age=0; Secure"
    );
    assert_eq!(logout.headers()[header::CACHE_CONTROL], "no-store");

    let login_b = respond(
        &router,
        "/api/auth/login",
        Some(json!({"username":"admin","password":"session-test-password"})),
    )
    .await;
    assert_eq!(login_b.status(), StatusCode::OK);
    let cookie_b = cookie(&login_b);
    assert_ne!(cookie_a, cookie_b);
    let quote = json!({"request_id":Uuid::new_v4(),"customer_id":1,
        "items":[{"product_id":1,"quantity":1}]});

    // 这些旧请求可以晚于新登录返回；401 不得再清除浏览器中的 B 会话 Cookie。
    for (uri, payload) in [
        ("/api/quote", Some(quote)),
        ("/api/auth/session", None),
        ("/api/orders", None),
    ] {
        let stale = respond_with_cookie(&router, uri, payload, Some(&cookie_a)).await;
        assert_eq!(stale.status(), StatusCode::UNAUTHORIZED, "{uri}");
        assert!(
            !stale.headers().contains_key(header::SET_COOKIE),
            "{uri}: {:?}",
            stale.headers()
        );
        assert_eq!(stale.headers()[header::CACHE_CONTROL], "no-store");

        let current =
            respond_with_cookie(&router, "/api/auth/session", None, Some(&cookie_b)).await;
        assert_eq!(current.status(), StatusCode::OK);
        let identity: Value =
            serde_json::from_slice(&current.into_body().collect().await.unwrap().to_bytes())
                .unwrap();
        assert_eq!(identity["username"], "admin");
        assert_eq!(identity["role"], "admin");
    }
    assert_eq!(
        respond_with_cookie(&router, "/api/orders", None, Some(&cookie_b))
            .await
            .status(),
        StatusCode::OK
    );
}

#[tokio::test]
async fn personnel_accounts_require_admin_and_manage_roles() {
    let db = sqlx::sqlite::SqlitePoolOptions::new()
        .max_connections(1)
        .connect("sqlite::memory:")
        .await
        .unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(auth::hash_password("admin-password").unwrap(), false);
    let router = app(
        AppState {
            db: db.clone(),
            catalog: Catalog::Demo,
            auth: auth.clone(),
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let login = respond(
        &router,
        "/api/auth/login",
        Some(json!({"username":"admin","password":"admin-password"})),
    )
    .await;
    assert_eq!(login.status(), StatusCode::OK);
    let admin_cookie = cookie(&login);
    let staff_token = auth
        .issue(Identity {
            username: "sales-1".into(),
            token: Some("zhibang-sales-1".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let staff_cookie = format!("sales_session={staff_token}");
    let finance_token = auth
        .issue(Identity {
            username: "finance-1".into(),
            token: Some("zhibang-finance-1".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let finance_cookie = format!("sales_session={finance_token}");

    // 只有管理员可以进入人员管理。
    for (uri, payload) in [
        ("/api/personnel/accounts", None),
        (
            "/api/personnel/accounts",
            Some(json!({"role":"admin","username":"intruder"})),
        ),
    ] {
        let response = respond_with_cookie(&router, uri, payload, Some(&staff_cookie)).await;
        assert_eq!(response.status(), StatusCode::FORBIDDEN, "{uri}");
    }
    let denied_delete = Request::delete("/api/personnel/accounts/finance-1")
        .header(header::COOKIE, staff_cookie.as_str())
        .body(Body::empty())
        .unwrap();
    assert_eq!(
        router
            .clone()
            .oneshot(denied_delete)
            .await
            .unwrap()
            .status(),
        StatusCode::FORBIDDEN
    );
    let list = respond_with_cookie(
        &router,
        "/api/personnel/accounts",
        None,
        Some(&admin_cookie),
    )
    .await;
    assert_eq!(list.status(), StatusCode::OK);
    let list: Value =
        serde_json::from_slice(&list.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(list["accounts"].as_array().unwrap().len(), 1);
    assert_eq!(list["accounts"][0]["username"], "admin");
    assert_eq!(list["accounts"][0]["role"], "admin");
    assert_eq!(list["accounts"][0]["builtin"], true);
    assert_eq!(list["accounts"][0]["created_by"], Value::Null);

    // 新增审核/财务与管理员账号，重复登录名返回 409。
    for (username, role) in [("finance-1", "review_finance"), ("boss", "admin")] {
        let created = respond_with_cookie(
            &router,
            "/api/personnel/accounts",
            Some(json!({"role":role,"username":username})),
            Some(&admin_cookie),
        )
        .await;
        assert_eq!(created.status(), StatusCode::CREATED, "{username}");
        let created: Value =
            serde_json::from_slice(&created.into_body().collect().await.unwrap().to_bytes())
                .unwrap();
        assert_eq!(created["account"]["role"], role);
        assert_eq!(created["account"]["created_by"], "admin");
        assert_eq!(created["account"]["customer_id"], Value::Null);
        assert!(
            created["account"]["created_at"]
                .as_str()
                .unwrap()
                .ends_with('Z')
        );
    }
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/personnel/accounts",
            Some(json!({"role":"review_finance","username":"finance-1"})),
            Some(&admin_cookie)
        )
        .await
        .status(),
        StatusCode::CONFLICT
    );
    let duplicate = respond_with_cookie(
        &router,
        "/api/personnel/accounts",
        Some(json!({"role":"admin","username":"ADMIN"})),
        Some(&admin_cookie),
    )
    .await;
    assert_eq!(duplicate.status(), StatusCode::BAD_REQUEST);

    // 客户账号绑定 customer_id，密码本地保存。
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/personnel/accounts",
            Some(
                json!({"role":"customer","username":"shop-1","customer_id":101,
                "customer_name":"测试客户","password":"short"})
            ),
            Some(&admin_cookie)
        )
        .await
        .status(),
        StatusCode::BAD_REQUEST
    );
    let customer = respond_with_cookie(
        &router,
        "/api/personnel/accounts",
        Some(
            json!({"role":"customer","username":"shop-1","customer_id":101,
            "customer_name":"测试客户","password":"customer-pass"}),
        ),
        Some(&admin_cookie),
    )
    .await;
    assert_eq!(customer.status(), StatusCode::CREATED);
    let customer: Value =
        serde_json::from_slice(&customer.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(customer["account"]["customer_id"], 101);
    assert_eq!(customer["account"]["customer_name"], "测试客户");
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/personnel/accounts",
            Some(
                json!({"role":"customer","username":"shop-2","customer_id":101,
                "customer_name":"重复客户","password":"customer-pass"})
            ),
            Some(&admin_cookie)
        )
        .await
        .status(),
        StatusCode::CONFLICT
    );

    // 列表按 管理员 → 审核/财务 → 客户 排序。
    let list = respond_with_cookie(
        &router,
        "/api/personnel/accounts",
        None,
        Some(&admin_cookie),
    )
    .await;
    let list: Value =
        serde_json::from_slice(&list.into_body().collect().await.unwrap().to_bytes()).unwrap();
    let names = list["accounts"]
        .as_array()
        .unwrap()
        .iter()
        .map(|account| {
            (
                account["username"].as_str().unwrap().to_owned(),
                account["role"].as_str().unwrap().to_owned(),
            )
        })
        .collect::<Vec<_>>();
    assert_eq!(
        names,
        [
            ("admin".to_owned(), "admin".to_owned()),
            ("boss".to_owned(), "admin".to_owned()),
            ("finance-1".to_owned(), "review_finance".to_owned()),
            ("shop-1".to_owned(), "customer".to_owned()),
        ]
    );

    // 账号角色按请求实时生效：同一会话在账号建立后获得审核/财务权限。
    let session =
        respond_with_cookie(&router, "/api/auth/session", None, Some(&finance_cookie)).await;
    let session: Value =
        serde_json::from_slice(&session.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(session["role"], "review_finance");
    assert_eq!(session["can_view_rebates"], true);
    assert_eq!(session["can_manage_rules"], false);
    assert_eq!(session["can_manage_personnel"], false);
    let session =
        respond_with_cookie(&router, "/api/auth/session", None, Some(&staff_cookie)).await;
    let session: Value =
        serde_json::from_slice(&session.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(session["role"], "staff");
    assert_eq!(session["can_use_manual_terms"], true);

    // 重置客户密码：旧密码失效，新密码可用；非客户账号不能重置。
    let before = accounts::find(&db, "shop-1").await.unwrap().unwrap();
    let before_hash = before.password_hash.unwrap();
    assert!(password_matches(&before_hash, "customer-pass"));
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/personnel/accounts/shop-1/password",
            Some(json!({"password":"customer-pass-2"})),
            Some(&admin_cookie)
        )
        .await
        .status(),
        StatusCode::NO_CONTENT
    );
    let after = accounts::find(&db, "shop-1").await.unwrap().unwrap();
    let after_hash = after.password_hash.unwrap();
    assert_ne!(after_hash, before_hash);
    assert!(!password_matches(&after_hash, "customer-pass"));
    assert!(password_matches(&after_hash, "customer-pass-2"));
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/personnel/accounts/finance-1/password",
            Some(json!({"password":"customer-pass-2"})),
            Some(&admin_cookie)
        )
        .await
        .status(),
        StatusCode::BAD_REQUEST
    );
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/personnel/accounts/missing/password",
            Some(json!({"password":"customer-pass-2"})),
            Some(&admin_cookie)
        )
        .await
        .status(),
        StatusCode::NOT_FOUND
    );

    // 不能删除内置管理员与自己。
    assert_eq!(
        delete_with_cookie(&router, "/api/personnel/accounts/admin", &admin_cookie)
            .await
            .status(),
        StatusCode::BAD_REQUEST
    );
    let boss_token = auth
        .issue(Identity {
            username: "boss".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let boss_cookie = format!("sales_session={boss_token}");
    let self_delete =
        delete_with_cookie(&router, "/api/personnel/accounts/boss", &boss_cookie).await;
    assert_eq!(self_delete.status(), StatusCode::BAD_REQUEST);
    let self_delete: Value =
        serde_json::from_slice(&self_delete.into_body().collect().await.unwrap().to_bytes())
            .unwrap();
    assert_eq!(self_delete["error"], "不能删除当前登录账号");
    assert_eq!(
        delete_with_cookie(&router, "/api/personnel/accounts/missing", &admin_cookie)
            .await
            .status(),
        StatusCode::NOT_FOUND
    );

    // 删除账号后其会话立即失效。
    let shop_token = auth
        .issue(Identity {
            username: "shop-1".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: auth::AccountAccess {
                customer_id: Some(101),
            },
        })
        .await;
    let shop_cookie = format!("sales_session={shop_token}");
    assert_eq!(
        respond_with_cookie(&router, "/api/orders", None, Some(&shop_cookie))
            .await
            .status(),
        StatusCode::OK
    );
    assert_eq!(
        delete_with_cookie(&router, "/api/personnel/accounts/shop-1", &admin_cookie)
            .await
            .status(),
        StatusCode::NO_CONTENT
    );
    assert_eq!(
        respond_with_cookie(&router, "/api/orders", None, Some(&shop_cookie))
            .await
            .status(),
        StatusCode::UNAUTHORIZED
    );
    assert_eq!(
        delete_with_cookie(&router, "/api/personnel/accounts/finance-1", &admin_cookie)
            .await
            .status(),
        StatusCode::NO_CONTENT
    );
    let list = respond_with_cookie(
        &router,
        "/api/personnel/accounts",
        None,
        Some(&admin_cookie),
    )
    .await;
    let list: Value =
        serde_json::from_slice(&list.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(
        !list["accounts"]
            .as_array()
            .unwrap()
            .iter()
            .any(|account| account["username"] == "finance-1")
    );
}

#[tokio::test]
async fn review_finance_sees_all_orders_without_management_rights() {
    let db = sqlx::sqlite::SqlitePoolOptions::new()
        .max_connections(1)
        .connect("sqlite::memory:")
        .await
        .unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    sqlx::query("INSERT INTO accounts(username,role,created_at,created_by) VALUES('reviewer','review_finance','2026-12-01T00:00:00.000Z','test')")
        .execute(&db).await.unwrap();
    sqlx::query(
        "INSERT INTO orders(id,number,customer_id,state,created_at,created_by,snapshot,total_cents,request_body)
         VALUES('order-x','SO-20261201-0001',2,'pending','2026-12-01T00:00:00+08:00','sales-1',?,9200,'{}')",
    )
    .bind(json!({
        "customer_name":"测试客户","zhibang_name":"测试客户","address":"","rebate_bps":200,
        "total_cents":9200,"lines":[]
    }).to_string())
    .execute(&db)
    .await
    .unwrap();
    let auth = Auth::new(String::new(), false);
    let reviewer = auth
        .issue(Identity {
            username: "reviewer".into(),
            token: Some("zhibang-reviewer".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let reviewer_cookie = format!("sales_session={reviewer}");
    let staff = auth
        .issue(Identity {
            username: "sales-1".into(),
            token: Some("zhibang-sales-1".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let staff_cookie = format!("sales_session={staff}");
    let shop = auth
        .issue(Identity {
            username: "shop-1".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: auth::AccountAccess {
                customer_id: Some(1),
            },
        })
        .await;
    let shop_cookie = format!("sales_session={shop}");
    let router = app(
        AppState {
            db: db.clone(),
            catalog: Catalog::Demo,
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );

    // 审核/财务可以看到别人创建的订单。
    let all = respond_with_cookie(&router, "/api/orders", None, Some(&reviewer_cookie)).await;
    assert_eq!(all.status(), StatusCode::OK);
    let all: Value =
        serde_json::from_slice(&all.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(all.as_array().unwrap().len(), 1);
    assert_eq!(all[0]["order"]["created_by"], "sales-1");
    assert_eq!(all[0]["can_review"], true);
    assert_eq!(all[0]["can_edit"], false);
    assert_eq!(
        respond_with_cookie(&router, "/api/orders/order-x", None, Some(&shop_cookie))
            .await
            .status(),
        StatusCode::NOT_FOUND
    );
    let seen =
        respond_with_cookie(&router, "/api/orders/order-x", None, Some(&reviewer_cookie)).await;
    assert_eq!(seen.status(), StatusCode::OK);
    let seen: Value =
        serde_json::from_slice(&seen.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(seen["order"]["number"], "SO-20261201-0001");

    // 可以审核任意订单，但不能维护规则或人员。
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/orders/order-x/actions",
            Some(json!("approve")),
            Some(&reviewer_cookie)
        )
        .await
        .status(),
        StatusCode::OK
    );
    let state: String = sqlx::query_scalar("SELECT state FROM orders WHERE id='order-x'")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(state, "approved");
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/admin/rules/1/1",
            Some(json!({"rebate_bps":500,"gift":null})),
            Some(&reviewer_cookie)
        )
        .await
        .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/personnel/accounts",
            None,
            Some(&reviewer_cookie)
        )
        .await
        .status(),
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        respond_with_cookie(&router, "/api/rebates", None, Some(&reviewer_cookie))
            .await
            .status(),
        StatusCode::OK
    );
    assert_eq!(
        respond_with_cookie(&router, "/api/rebates", None, Some(&staff_cookie))
            .await
            .status(),
        StatusCode::FORBIDDEN
    );

    // 角色与手工条款权限。
    let session =
        respond_with_cookie(&router, "/api/auth/session", None, Some(&reviewer_cookie)).await;
    let session: Value =
        serde_json::from_slice(&session.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(session["role"], "review_finance");
    assert_eq!(session["can_view_rebates"], true);
    assert_eq!(session["can_manage_rules"], false);
    assert_eq!(session["can_manage_personnel"], false);
    assert_eq!(session["can_use_manual_terms"], true);
    let session = respond_with_cookie(&router, "/api/auth/session", None, Some(&shop_cookie)).await;
    let session: Value =
        serde_json::from_slice(&session.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(session["role"], "customer");
    assert_eq!(session["can_use_manual_terms"], false);
    assert_eq!(session["can_view_rebates"], false);
}

#[tokio::test]
async fn admin_members_migrate_into_accounts() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    let current = sqlx::migrate!();
    let old = sqlx::migrate::Migrator {
        migrations: std::borrow::Cow::Owned(
            current
                .iter()
                .filter(|migration| migration.version <= 16)
                .cloned()
                .collect(),
        ),
        ..sqlx::migrate::Migrator::DEFAULT
    };
    old.run(&db).await.unwrap();
    sqlx::query("INSERT INTO admin_members(username) VALUES('legacy-admin')")
        .execute(&db)
        .await
        .unwrap();
    current.run(&db).await.unwrap();
    let migrated: (String, String, String) = sqlx::query_as(
        "SELECT username,role,created_by FROM accounts WHERE username='legacy-admin'",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(
        migrated,
        ("legacy-admin".into(), "admin".into(), "migration".into())
    );
    let created_at: String =
        sqlx::query_scalar("SELECT created_at FROM accounts WHERE username='legacy-admin'")
            .fetch_one(&db)
            .await
            .unwrap();
    assert!(created_at.ends_with('Z'), "{created_at}");
    let remaining: i64 =
        sqlx::query_scalar("SELECT COUNT(*) FROM sqlite_master WHERE name='admin_members'")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(remaining, 0);
}

async fn admin_app() -> (Router, String, SqlitePool, Auth) {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "tester".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let router = app(
        AppState {
            db: db.clone(),
            catalog: Catalog::Demo,
            auth: auth.clone(),
            order_number_prefix: "SO-".into(),
        },
        PathBuf::from("web/dist"),
    );
    (router, format!("sales_session={token}"), db, auth)
}

async fn body_json(response: Response) -> Value {
    let status = response.status();
    let bytes = response.into_body().collect().await.unwrap().to_bytes();
    assert_eq!(
        status,
        StatusCode::OK,
        "{}",
        String::from_utf8_lossy(&bytes)
    );
    serde_json::from_slice(&bytes).unwrap()
}

async fn quote_for(router: &Router, cookie: &str, quantity: i64) -> Value {
    body_json(
        respond_with_cookie(
            router,
            "/api/quote",
            Some(json!({
                "request_id": Uuid::new_v4().to_string(),
                "customer_id": 1,
                "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
                "items": [{"product_id": 1, "quantity": quantity}]
            })),
            Some(cookie),
        )
        .await,
    )
    .await
}

async fn save_rule(router: &Router, cookie: &str, uri: &str, payload: Value) -> Value {
    body_json(respond_with_cookie(router, uri, Some(payload), Some(cookie)).await).await
}

async fn assert_bad(router: &Router, cookie: &str, uri: &str, payload: Value, message: &str) {
    let response = respond_with_cookie(router, uri, Some(payload), Some(cookie)).await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(
        body["error"].as_str().unwrap().contains(message),
        "{}",
        body["error"]
    );
}

#[tokio::test]
async fn rebate_layers_follow_precedence_and_typed_amounts() {
    let (router, cookie, db, _) = admin_app().await;
    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"category","category":"经销商","type_id":1,"rate_bps":200,"enabled":true}),
    )
    .await;
    assert_eq!(quote_for(&router, &cookie, 10).await["rebate_cents"], 1840);

    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_all","customer_id":1,"type_id":1,"rate_bps":500,"enabled":true}),
    )
    .await;
    assert_eq!(quote_for(&router, &cookie, 10).await["rebate_cents"], 4600);

    let scoped = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":1,"rate_bps":300,"enabled":true}),
    )
    .await;
    assert_eq!(scoped["version"], 1);
    assert_eq!(scoped["source"], "manual");
    assert_eq!(scoped["updated_by"], "tester");
    assert_eq!(scoped["type_name"], "正常返利");
    assert_eq!(scoped["customer_name"], "禾川商贸（演示）");
    assert_eq!(scoped["product_name"], "荞麦窝窝头");
    let scoped_id = scoped["id"].as_i64().unwrap();
    assert_eq!(quote_for(&router, &cookie, 10).await["rebate_cents"], 2760);

    // 列表返回客户和商品名称，搜索可以按名称命中。
    let listed = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/rebate-rules?search=禾川",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(listed.as_array().unwrap().len(), 2);
    assert!(
        listed
            .as_array()
            .unwrap()
            .iter()
            .all(|row| row["customer_name"] == "禾川商贸（演示）")
    );
    let listed = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/rebate-rules?search=荞麦",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(listed.as_array().unwrap().len(), 1);
    assert_eq!(listed[0]["product_id"], 1);

    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":1,"rate_bps":0,"enabled":true}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["rebate_cents"], 0);
    assert_eq!(quote["rebate_by_type"], json!({"1":0}));

    let kind = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-types",
        json!({"name":"陈列费"}),
    )
    .await;
    let kind_id = kind["id"].as_i64().unwrap();
    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":kind_id,"rate_bps":250,"enabled":true}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["rebate_by_type"], json!({"1":0,"2":2300}));
    assert_eq!(quote["rebate_cents"], 2300);

    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":1,"rate_bps":0,"per_unit_cents":125,"enabled":true}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["rebate_by_type"], json!({"1":1250,"2":2300}));
    assert_eq!(quote["product_rebate_per_unit_cents"]["1"], 125);

    // 删除客户指定商品层后回落到客户全部商品层。
    sqlx::query("DELETE FROM rebate_rules WHERE scope='customer_product'")
        .execute(&db)
        .await
        .unwrap();
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["rebate_cents"], 4600);
    assert_eq!(quote["lines"][0]["rule_source"], "customer_default");

    // 未来生效的客户全部商品规则不参与计算，回落到客户类别层。
    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_all","customer_id":1,"type_id":1,"rate_bps":500,"enabled":true,"starts_on":"2999-01-01"}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["rebate_cents"], 1840);
    assert_eq!(quote["lines"][0]["rule_source"], "category_default");

    // 类别规则截止日期早于今天后没有任何返利。
    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"category","category":"经销商","type_id":1,"rate_bps":200,"enabled":true,"ends_on":"2000-01-01"}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["rebate_cents"], 0);
    assert_eq!(quote["lines"].as_array().unwrap().len(), 1);

    // 删除不存在的规则返回 404。
    assert_eq!(
        delete_with_cookie(
            &router,
            &format!("/api/admin/rebate-rules/{scoped_id}"),
            &cookie
        )
        .await
        .status(),
        StatusCode::NOT_FOUND
    );
}

#[tokio::test]
async fn gift_rules_respect_blocking_tiers_and_limits() {
    let (router, cookie, _, auth) = admin_app().await;
    let all = save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"all","product_id":1,"enabled":true,"tiers":[
            {"buy_quantity":5,"gift_product_id":1,"gift_quantity":1,"label":"同品一档"},
            {"buy_quantity":10,"gift_product_id":2,"gift_quantity":3,"label":"异品二档","repeat":true,"max_uses":2}
        ]}),
    )
    .await;
    assert_eq!(all["tiers"].as_array().unwrap().len(), 2);
    assert_eq!(all["version"], 1);
    assert_eq!(all["product_name"], "荞麦窝窝头");
    assert_eq!(all["tiers"][0]["gift_product_name"], "荞麦窝窝头");
    assert_eq!(all["tiers"][1]["gift_product_name"], "红糖馒头");
    let all_id = all["id"].as_i64().unwrap();
    let listed = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/gift-rules?search=红糖",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(listed.as_array().unwrap().len(), 1);
    assert_eq!(listed[0]["id"], all_id);

    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["lines"].as_array().unwrap().len(), 2);
    assert_eq!(quote["lines"][1]["product_id"], 2);
    assert_eq!(quote["lines"][1]["quantity"], 3);
    assert_eq!(quote["lines"][1]["rule_source"], "product_default");
    let quote = quote_for(&router, &cookie, 5).await;
    assert_eq!(quote["lines"][1]["product_id"], 1);
    assert_eq!(quote["lines"][1]["quantity"], 1);

    // 客户规则「不自动搭赠」仍整组阻断通用档（保留原语义）。
    let blocked = save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"customer","customer_id":1,"product_id":1,"no_auto_gift":true,"tiers":[]}),
    )
    .await;
    assert_eq!(blocked["customer_name"], "禾川商贸（演示）");
    assert_eq!(blocked["product_name"], "荞麦窝窝头");
    let listed = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/gift-rules?search=禾川",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(listed.as_array().unwrap().len(), 1);
    assert_eq!(listed[0]["customer_id"], 1);
    assert_eq!(
        quote_for(&router, &cookie, 10).await["lines"]
            .as_array()
            .unwrap()
            .len(),
        1
    );

    // 客户规则有效但未达门槛：通用规则照常生效（不再整组接管）。
    save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"customer","customer_id":1,"product_id":1,"tiers":[
            {"buy_quantity":20,"gift_product_id":1,"gift_quantity":2,"label":"客户门槛"}
        ]}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["lines"].as_array().unwrap().len(), 2);
    assert_eq!(quote["lines"][1]["policy"], "异品二档");
    // 达到门槛后客户规则与通用规则各自出一行赠品：客户行在前，通用行在后；
    // 每行的 4089 与自己的规则名对应，行标识互不相同。
    let quote = quote_for(&router, &cookie, 20).await;
    assert_eq!(quote["lines"].as_array().unwrap().len(), 3);
    assert_eq!(quote["lines"][1]["quantity"], 2);
    assert_eq!(quote["lines"][1]["policy"], "客户门槛");
    assert_eq!(quote["lines"][1]["discount_policy"], "客户门槛");
    assert_eq!(quote["lines"][2]["policy"], "异品二档");
    assert_eq!(quote["lines"][2]["discount_policy"], "异品二档");
    assert_ne!(quote["lines"][1]["row_key"], quote["lines"][2]["row_key"]);

    // 每满门槛赠送加单订单次数上限。
    save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"customer","customer_id":1,"product_id":1,"tiers":[
            {"buy_quantity":20,"gift_product_id":2,"gift_quantity":4,"label":"循环档","repeat":true,"max_uses":3}
        ]}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 100).await;
    // 客户循环档 3 次 × 4 = 12；通用循环档 2 次 × 3 = 6，两条规则各自成行。
    assert_eq!(quote["lines"].as_array().unwrap().len(), 3);
    assert_eq!(quote["lines"][1]["quantity"], 12);
    assert_eq!(quote["lines"][2]["quantity"], 6);

    // 停用客户规则后回落到通用档。
    save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"customer","customer_id":1,"product_id":1,"enabled":false,"no_auto_gift":true,"tiers":[]}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["lines"].as_array().unwrap().len(), 2);
    assert_eq!(quote["lines"][1]["quantity"], 3);

    assert_eq!(
        delete_with_cookie(&router, &format!("/api/admin/gift-rules/{all_id}"), &cookie)
            .await
            .status(),
        StatusCode::NO_CONTENT
    );
    assert_eq!(
        quote_for(&router, &cookie, 10).await["lines"]
            .as_array()
            .unwrap()
            .len(),
        1
    );

    // 非管理员不能访问新规则接口。
    let staff = auth
        .issue(Identity {
            username: "staff".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let staff = format!("sales_session={staff}");
    for uri in ["/api/admin/rebate-rules", "/api/admin/gift-rules"] {
        let response = respond_with_cookie(&router, uri, None, Some(&staff)).await;
        assert_eq!(response.status(), StatusCode::FORBIDDEN);
    }
}

#[tokio::test]
async fn gift_lines_split_per_rule_and_carry_4089_policy() {
    let (router, cookie, _, _) = admin_app().await;
    // 同一商品 A 同时命中客户规则和通用规则，赠品同为 B：两条规则各出一行。
    save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"all","product_id":1,"enabled":true,"tiers":[
            {"buy_quantity":5,"gift_product_id":2,"gift_quantity":1,"label":"通用满5赠1"}
        ]}),
    )
    .await;
    save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"customer","customer_id":1,"product_id":1,"enabled":true,"tiers":[
            {"buy_quantity":5,"gift_product_id":2,"gift_quantity":1,"label":"客户满5赠1"},
            {"buy_quantity":10,"gift_product_id":2,"gift_quantity":3,"label":"客户满10赠3"}
        ]}),
    )
    .await;

    let quote = quote_for(&router, &cookie, 12).await;
    let lines = quote["lines"].as_array().unwrap();
    assert_eq!(lines.len(), 3);
    // 客户规则先、通用规则后；同一规则多档仍只取最高档（客户规则只一行）。
    assert_eq!(lines[1]["product_id"], 2);
    assert_eq!(lines[1]["quantity"], 3);
    assert_eq!(lines[1]["policy"], "客户满10赠3");
    assert_eq!(lines[1]["discount_policy"], "客户满10赠3");
    assert_eq!(lines[1]["rule_source"], "customer_product");
    assert_eq!(lines[2]["product_id"], 2);
    assert_eq!(lines[2]["quantity"], 1);
    assert_eq!(lines[2]["policy"], "通用满5赠1");
    assert_eq!(lines[2]["discount_policy"], "通用满5赠1");
    assert_eq!(lines[2]["rule_source"], "product_default");
    assert_ne!(lines[1]["row_key"], lines[2]["row_key"]);

    // 手工赠送行：4089 固定写「手工赠送」，不写规则名。
    let quote = body_json(
        respond_with_cookie(
            &router,
            "/api/quote",
            Some(json!({
                "request_id": Uuid::new_v4().to_string(),
                "customer_id": 1,
                "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
                "items": [
                    {"product_id": 1, "quantity": 1},
                    {"product_id": 2, "quantity": 1, "business_type": "赠送"}
                ]
            })),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let manual = quote["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["rule_source"] == "manual")
        .expect("应有手工赠送行");
    assert_eq!(manual["discount_policy"], "手工赠送");

    // 正常行没有命中返利：4089 留空（字段省略）。样品/促销行同样不参与返利，
    // 但 Demo 档案不支持校验业务类型选项，这里用无规则正常行覆盖空值口径。
    let quote = body_json(
        respond_with_cookie(
            &router,
            "/api/quote",
            Some(json!({
                "request_id": Uuid::new_v4().to_string(),
                "customer_id": 1,
                "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
                "items": [{"product_id": 1, "quantity": 1}]
            })),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert!(
        quote["lines"][0].get("discount_policy").is_none(),
        "{}",
        quote["lines"][0]
    );
    assert!(
        quote["lines"][0]["policy"].is_null(),
        "{}",
        quote["lines"][0]
    );
}

#[tokio::test]
async fn normal_line_4089_lists_rebate_type_names() {
    let (router, cookie, _, _) = admin_app().await;
    // 无返利：4089 留空。
    let quote = quote_for(&router, &cookie, 10).await;
    assert!(quote["lines"][0].get("discount_policy").is_none());

    // 只命中一种返利：只写该类型名。
    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":1,"rate_bps":200,"enabled":true}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["lines"][0]["discount_policy"], "正常返利");

    // 命中两种返利类型：按类型 ID 稳定排序，用英文逗号连接。
    let kind = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-types",
        json!({"name":"陈列费"}),
    )
    .await;
    let kind_id = kind["id"].as_i64().unwrap();
    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":kind_id,"rate_bps":300,"enabled":true}),
    )
    .await;
    let quote = quote_for(&router, &cookie, 10).await;
    assert_eq!(quote["lines"][0]["discount_policy"], "正常返利,陈列费");
}

#[test]
fn viewer_snapshot_hides_4089_policy_names() {
    let snapshot: Snapshot = serde_json::from_value(json!({
        "customer_name": "订单客户", "zhibang_name": "订单客户", "address": "",
        "rebate_bps": 0, "total_cents": 2400,
        "lines": [
            {"product_id": 1, "code": "SKU-1", "name": "测试商品", "unit": "箱",
             "quantity": 2, "price_cents": 1200, "gift": false,
             "policy": Value::Null, "discount_policy": "正常返利,陈列费",
             "source_product_id": Value::Null},
            {"product_id": 2, "code": "SKU-2", "name": "搭赠商品", "unit": "箱",
             "quantity": 1, "price_cents": 0, "gift": true,
             "policy": "客户满5赠1", "discount_policy": "客户满5赠1",
             "source_product_id": 1}
        ]
    }))
    .unwrap();
    let viewed = snapshot.for_viewer(&Identity {
        username: "customer".into(),
        token: None,
        admin: false,
        review_finance: false,
        access: crate::auth::AccountAccess {
            customer_id: Some(1),
        },
    });
    // 客户视图不暴露内部规则名/返利类型名。
    assert!(
        viewed
            .lines
            .iter()
            .all(|line| line.discount_policy.is_none())
    );
    assert!(viewed.lines.iter().all(|line| line.policy.is_none()));
}

#[tokio::test]
async fn rule_api_validates_input_versions_and_audits() {
    let (router, cookie, db, _) = admin_app().await;
    let first = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_all","customer_id":1,"type_id":1,"rate_bps":100,"enabled":true}),
    )
    .await;
    assert_eq!(first["version"], 1);
    let id = first["id"].as_i64().unwrap();
    let second = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_all","customer_id":1,"type_id":1,"rate_bps":150,"enabled":true}),
    )
    .await;
    assert_eq!(second["id"], id);
    assert_eq!(second["version"], 2);
    assert_eq!(second["rate_bps"], 150);
    let rows: i64 =
        sqlx::query_scalar("SELECT count(*) FROM rebate_rules WHERE scope='customer_all'")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(rows, 1);
    let audits: i64 = sqlx::query_scalar("SELECT count(*) FROM rule_audit WHERE kind='rebate'")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(audits, 2);

    for (payload, message) in [
        (
            json!({"scope":"category","category":"经销商","customer_id":1,"type_id":1,"rate_bps":100}),
            "不匹配",
        ),
        (
            json!({"scope":"customer_all","customer_id":1,"type_id":1,"rate_bps":10001}),
            "0% 至 100%",
        ),
        (
            json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":99,"rate_bps":100}),
            "种类不存在",
        ),
        (
            json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":1,"rate_bps":100,"starts_on":"2026-02-30"}),
            "YYYY-MM-DD",
        ),
        (
            json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":1,"rate_bps":100,"starts_on":"2026-05-01","ends_on":"2026-01-01"}),
            "不能晚于",
        ),
        (
            json!({"scope":"customer_product","customer_id":1,"product_id":1,"type_id":1,"rate_bps":100,"per_unit_cents":50}),
            "不能同时设置比例",
        ),
    ] {
        assert_bad(
            &router,
            &cookie,
            "/api/admin/rebate-rules",
            payload,
            message,
        )
        .await;
    }
    assert_bad(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"all","product_id":1,"no_auto_gift":true,"tiers":[
            {"buy_quantity":5,"gift_product_id":1,"gift_quantity":1,"label":"档"}
        ]}),
        "不能设置档位",
    )
    .await;
    assert_bad(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"all","product_id":1,"tiers":[
            {"buy_quantity":5,"gift_product_id":1,"gift_quantity":1,"label":"档"},
            {"buy_quantity":5,"gift_product_id":2,"gift_quantity":1,"label":"档"}
        ]}),
        "门槛不能重复",
    )
    .await;
    assert_bad(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"customer","product_id":1,"tiers":[
            {"buy_quantity":5,"gift_product_id":1,"gift_quantity":1,"label":"档"}
        ]}),
        "客户不匹配",
    )
    .await;

    // 重名返利种类返回 400 并带出已有实体。
    save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-types",
        json!({"name":"重复种类"}),
    )
    .await;
    let response = respond_with_cookie(
        &router,
        "/api/admin/rebate-types",
        Some(json!({"name":"重复种类"})),
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(body["name"], "重复种类");
}

#[tokio::test]
async fn migration_archives_legacy_rule_tables_without_loss_and_is_idempotent() {
    let db = sqlx::sqlite::SqlitePoolOptions::new()
        .max_connections(1)
        .connect("sqlite::memory:")
        .await
        .unwrap();
    for name in [
        "0001_initial.sql",
        "0002_order_owner.sql",
        "0003_customer_product_rules.sql",
        "0004_default_rules.sql",
        "0005_policy_terms.sql",
        "0006_contract_submission.sql",
        "0007_order_resubmission.sql",
        "0008_order_access_and_events.sql",
        "0009_fulfillment.sql",
        "0010_order_drafts.sql",
        "0011_system_settings.sql",
        "0012_admin_members.sql",
        "0013_deleted_orders.sql",
        "0014_rebate_types.sql",
        "0015_customer_product_freight.sql",
        "0016_order_number_seq.sql",
        "0017_accounts.sql",
    ] {
        let sql =
            std::fs::read_to_string(format!("{}/migrations/{name}", env!("CARGO_MANIFEST_DIR")))
                .unwrap();
        sqlx::raw_sql(&sql).execute(&db).await.unwrap();
    }
    sqlx::raw_sql(
        "INSERT INTO customer_category_rebates(category,rate_bps,enabled,starts_on,ends_on,updated_at)
           VALUES('经销商',250,1,NULL,NULL,'2026-01-01T00:00:00Z');
         INSERT INTO rebate_rates(customer_id,rate_bps) VALUES(101,300);
         INSERT INTO customer_product_rules(customer_id,product_id,rebate_bps,gift_product_id,buy_quantity,
             gift_quantity,label,updated_at,rebate_per_unit_cents,enabled,starts_on,ends_on,repeat_gift,max_gift_uses)
           VALUES(101,2528,400,NULL,NULL,NULL,NULL,'2026-01-01T00:00:00Z',NULL,1,NULL,NULL,1,NULL),
                 (101,2529,450,2530,10,2,'组合赠品','2026-01-01T00:00:00Z',NULL,1,NULL,NULL,1,3);
         INSERT INTO rebate_types(id,name) VALUES(2,'陈列费');
         INSERT INTO customer_product_rebates(customer_id,product_id,type_id,rate_bps,per_unit_cents)
           VALUES(101,2528,1,500,NULL),(101,2528,2,0,120);
         INSERT INTO product_gift_defaults(product_id,enabled,starts_on,ends_on,tiers_json,updated_at)
           VALUES(3000,1,NULL,NULL,'[{\"buy_quantity\":5,\"gift_product_id\":3001,\"gift_quantity\":1,\"label\":\"默认档\",\"repeat\":false,\"max_uses\":null}]','2026-01-01T00:00:00Z');
         INSERT INTO gift_rules(label,buy_product_id,buy_quantity,gift_product_id,gift_quantity)
           VALUES('阻断行',3000,5,3001,1),('并入一档',4000,5,4001,1),
                 ('同门槛旧行',4000,5,4002,2),('并入二档',4000,10,4001,3);",
    )
    .execute(&db)
    .await
    .unwrap();
    let migration = std::fs::read_to_string(format!(
        "{}/migrations/0018_rebate_gift_ia.sql",
        env!("CARGO_MANIFEST_DIR")
    ))
    .unwrap();
    sqlx::raw_sql(&migration).execute(&db).await.unwrap();
    let archived: i64 = sqlx::query_scalar("SELECT count(*) FROM legacy_rule_records")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(archived, 13);

    let category: i64 = sqlx::query_scalar(
        "SELECT rate_bps FROM rebate_rules WHERE scope='category' AND category='经销商'",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(category, 250);
    let customer_all: i64 = sqlx::query_scalar(
        "SELECT rate_bps FROM rebate_rules WHERE scope='customer_all' AND customer_id=101",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(customer_all, 300);
    let covered: Option<i64> = sqlx::query_scalar(
        "SELECT rate_bps FROM rebate_rules WHERE scope='customer_product' AND customer_id=101 AND product_id=2528 AND type_id=1",
    )
    .fetch_optional(&db)
    .await
    .unwrap();
    assert_eq!(covered, Some(500));
    let typed: Option<i64> = sqlx::query_scalar(
        "SELECT per_unit_cents FROM rebate_rules WHERE scope='customer_product' AND customer_id=101 AND product_id=2528 AND type_id=2",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(typed, Some(120));
    let combo: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM rebate_rules WHERE scope='customer_product' AND customer_id=101 AND product_id=2529 AND type_id=1 AND rate_bps=450",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(combo, 1);

    let blocked: i64 = sqlx::query_scalar(
        "SELECT no_auto_gift FROM gift_rules_v2 WHERE scope='customer' AND customer_id=101 AND product_id=2528",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(blocked, 1);
    let tiers: String = sqlx::query_scalar(
        "SELECT tiers_json FROM gift_rules_v2 WHERE scope='customer' AND customer_id=101 AND product_id=2529",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    let tiers: Vec<crate::rebate_gift_rules::Tier> = serde_json::from_str(&tiers).unwrap();
    assert_eq!(tiers.len(), 1);
    assert_eq!(tiers[0].gift_product_id, 2530);
    assert!(tiers[0].repeat);
    assert_eq!(tiers[0].max_uses, Some(3));
    let product_tiers: String = sqlx::query_scalar(
        "SELECT tiers_json FROM gift_rules_v2 WHERE scope='all' AND product_id=3000",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    let product_tiers: Vec<crate::rebate_gift_rules::Tier> =
        serde_json::from_str(&product_tiers).unwrap();
    assert_eq!(product_tiers.len(), 1);
    assert_eq!(product_tiers[0].label, "默认档");
    let grouped: String = sqlx::query_scalar(
        "SELECT tiers_json FROM gift_rules_v2 WHERE scope='all' AND product_id=4000",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    let grouped: Vec<crate::rebate_gift_rules::Tier> = serde_json::from_str(&grouped).unwrap();
    assert_eq!(grouped.len(), 2);
    let five = grouped.iter().find(|tier| tier.buy_quantity == 5).unwrap();
    assert_eq!(five.gift_product_id, 4001);
    assert_eq!(five.gift_quantity, 1);

    let note: String = sqlx::query_scalar(
        "SELECT note FROM legacy_rule_records WHERE source_table='gift_rules' AND source_key='1'",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(note, "迁移前已被商品搭赠记录阻断");
    let duplicate_note: String = sqlx::query_scalar(
        "SELECT note FROM legacy_rule_records WHERE source_table='gift_rules' AND source_key='3'",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(duplicate_note, "同门槛重复档位未采用");
    let covered_note: String = sqlx::query_scalar(
        "SELECT note FROM legacy_rule_records WHERE source_table='customer_product_rules' AND source_key='101-2528'",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert!(covered_note.contains("覆盖"));

    // 旧表数据保留，重复执行迁移不新增规则或留档。
    sqlx::raw_sql(&migration).execute(&db).await.unwrap();
    let archived_again: i64 = sqlx::query_scalar("SELECT count(*) FROM legacy_rule_records")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(archived_again, archived);
    for table in ["rebate_rules", "gift_rules_v2"] {
        let count: i64 = sqlx::query_scalar(&format!("SELECT count(*) FROM {table}"))
            .fetch_one(&db)
            .await
            .unwrap();
        assert!(count > 0);
    }
    let legacy_rows: i64 = sqlx::query_scalar("SELECT count(*) FROM gift_rules")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(legacy_rows, 4);
}

#[tokio::test]
async fn gift_lines_carry_freight_and_contract_total_excludes_it() {
    let (router, cookie, db, _) = admin_app().await;
    for (product_id, unit_cents) in [(1, 125), (2, 500), (3, 101)] {
        sqlx::query(
            "INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(1,?,1,?)",
        )
        .bind(product_id)
        .bind(unit_cents)
        .execute(&db)
        .await
        .unwrap();
    }
    save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({
            "scope": "customer", "customer_id": 1, "product_id": 1, "no_auto_gift": false,
            "enabled": true,
            "tiers": [{
                "buy_quantity": 10, "gift_product_id": 2, "gift_quantity": 1,
                "label": "搭赠一箱", "repeat": false
            }]
        }),
    )
    .await;
    let input = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 1,
        "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
        "freight_mode": "公司承担客户代付",
        "items": [
            {"product_id": 1, "quantity": 10},
            {"product_id": 3, "quantity": 2}
        ],
        "manual_terms": {
            "reason": "客户要求试吃",
            "prices": [],
            "gifts": [{"product_id": 3, "quantity": 1, "source_product_id": 1}]
        }
    });
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    assert_eq!(quote["total_cents"], 114400);
    assert_eq!(quote["freight_mode"], "公司承担客户代付");
    // 125×10（正品）+101×2（正品）+500（自动搭赠 1 件）+101（手工搭赠 1 件）。
    assert_eq!(quote["freight_cents"], 2053);
    let lines = quote["lines"].as_array().unwrap();
    let line = |product_id: i64, gift: bool| {
        lines
            .iter()
            .find(|line| line["product_id"] == product_id && line["gift"] == gift)
            .unwrap_or_else(|| panic!("missing line {product_id} gift={gift}"))
    };
    assert_eq!(line(1, false)["freight_cents"], 1250);
    assert_eq!(line(3, false)["freight_cents"], 202);
    assert_eq!(line(2, true)["freight_cents"], 500);
    let manual = line(3, true);
    assert_eq!(manual["freight_cents"], 101);
    assert_eq!(manual["rule_source"], "manual");

    let mut create = input;
    create["expected"] = quote.clone();
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap();
    let (total_cents, snapshot): (i64, String) =
        sqlx::query_as("SELECT total_cents, snapshot FROM orders WHERE id=?")
            .bind(id)
            .fetch_one(&db)
            .await
            .unwrap();
    // 合同金额只含商品应收，运费仅作为参考金额保存在快照里。
    assert_eq!(total_cents, 114400);
    let snapshot: Value = serde_json::from_str(&snapshot).unwrap();
    assert_eq!(snapshot["freight_cents"], 2053);
    assert_eq!(snapshot["freight_mode"], "公司承担客户代付");
    assert_eq!(snapshot["total_cents"], 114400);
    assert!(
        snapshot["lines"]
            .as_array()
            .unwrap()
            .iter()
            .any(|line| line["gift"] == true && line["freight_cents"] == 500)
    );
    assert!(
        snapshot["lines"]
            .as_array()
            .unwrap()
            .iter()
            .any(|line| line["rule_source"] == "manual" && line["freight_cents"] == 101)
    );
}

#[tokio::test]
async fn contract_preview_reports_detail_status_and_write_notes() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let snapshot = json!({
        "customer_name": "订单客户", "zhibang_name": "订单客户", "address": "",
        "rebate_bps": 0, "rebate_cents": 0, "total_cents": 2400, "freight_cents": 500,
        "freight_mode": "客户承担客户自付",
        "lines": [
            {"product_id": 1, "code": "SKU-1", "name": "测试商品", "unit": "箱",
             "quantity": 2, "price_cents": 1200, "gift": false,
             "policy": Value::Null, "source_product_id": Value::Null,
             "freight_cents": 500},
            {"product_id": 2, "code": "SKU-2", "name": "搭赠商品", "unit": "箱",
             "quantity": 1, "price_cents": 0, "gift": true,
             "policy": "买10送1", "source_product_id": 1,
             "freight_cents": 0}
        ]
    });
    sqlx::query(
        "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body,created_by)
         VALUES('detail','SO-DETAIL',1,'approved','2026-12-01',?,2400,'{}','owner')",
    )
    .bind(snapshot.to_string())
    .execute(&db)
    .await
    .unwrap();
    sqlx::query(
        "INSERT INTO contract_write_notes(order_id,kind,detail,created_at)
         VALUES('detail','detail_field','智邦未回写明细字段：业务类型（sysIcusIInheritIdIidI4102）','2026-12-01T00:00:00+08:00')",
    )
    .execute(&db)
    .await
    .unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "owner".into(),
            token: Some("owner-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let cookie = format!("sales_session={token}");
    let app = app(
        AppState {
            db,
            catalog: catalog::test_catalog(|_, _| Ok((StatusCode::OK, json!({})))),
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let preview = body_json(
        respond_with_cookie(
            &app,
            "/api/orders/detail/contract-preview",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(
        preview["contract_write_notes"].as_array().map(Vec::len),
        Some(1)
    );
    let lines = preview["detail_status"].as_array().unwrap();
    assert_eq!(lines.len(), 2);
    assert_eq!(lines[0]["business_type"], "正常");
    assert_eq!(lines[1]["business_type"], "赠送");
    assert_eq!(lines[1]["gift"], true);
    // 智邦合同报文未配置任何明细字段：每行都是未映射。
    let fields = lines[0]["fields"].as_array().unwrap();
    assert!(fields.iter().all(|f| f["status"] == "未映射"));
}

#[tokio::test]
async fn contract_preview_marks_bridged_detail_fields_as_pending_writeback() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let snapshot = json!({
        "customer_name": "订单客户", "zhibang_name": "订单客户", "address": "",
        "header": {"date": "2026-12-01", "invoice_type": "不开票", "invoice_tax_rate": 0},
        "rebate_bps": 0, "rebate_cents": 0, "total_cents": 2400, "freight_cents": 500,
        "freight_mode": "客户承担客户自付",
        "lines": [
            {"product_id": 1, "code": "SKU-1", "name": "测试商品", "unit": "箱",
             "quantity": 2, "price_cents": 1200, "gift": false,
             "policy": Value::Null, "source_product_id": Value::Null,
             "freight_cents": 500, "rebate_cents": 100, "base_quantity":"40"},
            {"product_id": 2, "code": "SKU-2", "name": "搭赠商品", "unit": "箱",
             "quantity": 1, "price_cents": 0, "gift": true,
             "policy": "买10送1", "source_product_id": 1,
             "freight_cents": 0, "base_quantity":"12"}
        ]
    });
    sqlx::query(
        "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body,created_by)
         VALUES('bridged','SO-BRIDGED',1,'approved','2026-12-01',?,2400,'{}','owner')",
    )
    .bind(snapshot.to_string())
    .execute(&db)
    .await
    .unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "owner".into(),
            token: Some("owner-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let cookie = format!("sales_session={token}");
    let app = app(
        AppState {
            db,
            catalog: catalog::with_contract_write(
                catalog::test_catalog(|_, _| Ok((StatusCode::OK, json!({})))),
                json!({
                    "business_type": "sysIcusIInheritIdIidI4102",
                    "gift_flag": "IsGift",
                    "base_quantity": base_quantity::FIELD,
                    "freight_unit": "sysIcusIInheritIdIidI4090",
                    "rebate_total": "sysIcusIInheritIdIidI4093"
                }),
            ),
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let preview = body_json(
        respond_with_cookie(
            &app,
            "/api/orders/bridged/contract-preview",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    let fields = preview["detail_status"][0]["fields"].as_array().unwrap();
    let status = |label: &str| {
        fields
            .iter()
            .find(|field| field["label"] == label)
            .and_then(|field| field["status"].as_str())
            .unwrap_or_default()
    };
    // 经 Bridge 补写的三列只代表报文已提交，不能显示「已写入」。
    assert_eq!(status("业务类型"), "已提交·待补写");
    assert_eq!(status("单件运费"), "已提交·待补写");
    assert_eq!(status("合计返利"), "已提交·待补写");
    assert_eq!(status("常用单位数量"), "已提交·待补写");
    for (index, expected) in ["40", "12"].into_iter().enumerate() {
        let quantity = preview["detail_status"][index]["fields"]
            .as_array()
            .unwrap()
            .iter()
            .find(|field| field["field"] == base_quantity::FIELD)
            .unwrap();
        assert_eq!(quantity["value"], expected);
        assert!(
            preview["contract"]["contractList"][index]
                .get(base_quantity::FIELD)
                .is_none()
        );
    }
    // 赠送标记不再映射/上传，也不出现在明细字段状态里。
    assert!(
        fields.iter().all(|field| field["label"] != "赠送标记"),
        "{fields:?}"
    );
}

#[tokio::test]
async fn contract_preview_marks_4089_as_pending_bridge_write() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let snapshot = json!({
        "customer_name": "订单客户", "zhibang_name": "订单客户", "address": "",
        "header": {"date": "2026-12-01", "invoice_type": "不开票", "invoice_tax_rate": 0},
        "rebate_bps": 0, "rebate_cents": 0, "total_cents": 2400,
        "lines": [
            {"product_id": 1, "code": "SKU-1", "name": "测试商品", "unit": "箱",
             "quantity": 2, "price_cents": 1200, "gift": false,
             "policy": Value::Null, "discount_policy": "正常返利,陈列费",
             "source_product_id": Value::Null},
            {"product_id": 2, "code": "SKU-2", "name": "搭赠商品", "unit": "箱",
             "quantity": 1, "price_cents": 0, "gift": true,
             "policy": "买10送1", "discount_policy": "买10送1", "source_product_id": 1}
        ]
    });
    sqlx::query(
        "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body,created_by)
         VALUES('policy-4089','SO-4089',1,'approved','2026-12-01',?,2400,'{}','owner')",
    )
    .bind(snapshot.to_string())
    .execute(&db)
    .await
    .unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "owner".into(),
            token: Some("owner-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let cookie = format!("sales_session={token}");
    let app = app(
        AppState {
            db,
            catalog: catalog::with_contract_write(
                catalog::test_catalog(|_, _| Ok((StatusCode::OK, json!({})))),
                json!({
                    "business_type": "sysIcusIInheritIdIidI4102",
                    "discount_policy": "sysIcusIInheritIdIidI4089"
                }),
            ),
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let preview = body_json(
        respond_with_cookie(
            &app,
            "/api/orders/policy-4089/contract-preview",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    // 4089 不再进 contract/add：正常行和赠品行都不出现该键。
    for line in preview["contract"]["contractList"].as_array().unwrap() {
        assert!(line.get("sysIcusIInheritIdIidI4089").is_none());
    }
    let lines = preview["detail_status"].as_array().unwrap();
    let status = |index: usize| {
        lines[index]["fields"]
            .as_array()
            .unwrap()
            .iter()
            .find(|field| field["label"] == "优惠政策")
            .and_then(|field| field["status"].as_str())
            .unwrap_or_default()
    };
    // 优惠政策已改为单行文本，只经 Bridge 补写：状态是待补写，不是已写入。
    assert_eq!(status(0), "已提交·待补写");
    assert_eq!(status(1), "已提交·待补写");
}

#[test]
fn legacy_bridge_config_preview_marks_columns_as_not_written() {
    let (catalog, warning) = catalog::with_legacy_contract_write(
        catalog::test_catalog(|_, _| Ok((StatusCode::OK, json!({})))),
        json!({
            "points": "Points",
            "freight_unit": "sysIcusIInheritIdIidI4090"
        }),
    );
    assert!(warning.contains("4102"), "{warning}");
    let snapshot: Snapshot = serde_json::from_value(json!({
        "customer_name": "订单客户", "zhibang_name": "订单客户", "address": "",
        "rebate_bps": 0, "total_cents": 2400,
        "lines": [
            {"product_id": 1, "code": "SKU-1", "name": "测试商品", "unit": "箱",
             "quantity": 2, "price_cents": 1200, "gift": false,
             "policy": Value::Null, "source_product_id": Value::Null,
             "freight_cents": 500}
        ]
    }))
    .unwrap();
    let contract = json!({"contractList": [{"sysIcusIInheritIdIidI4090": "2.50"}]});
    let status = contract_detail_status(&catalog, &snapshot, &contract);
    let fields = status[0]["fields"].as_array().unwrap();
    let freight = fields
        .iter()
        .find(|field| field["label"] == "单件运费")
        .expect("单件运费应在已映射明细里");
    // 旧配置会跳过 Bridge 补写，不能显示「已提交·待补写」。
    assert_eq!(freight["status"], "未补写");
    assert!(
        !catalog
            .contract_write_settings()
            .unwrap()
            .bridge_config_warnings()
            .is_empty()
    );
}

#[tokio::test]
async fn contract_preview_requires_freight_mapping_for_freight_orders() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let snapshot = json!({
        "customer_name": "Order customer", "zhibang_name": "Order customer", "address": "",
        "rebate_bps": 0, "rebate_cents": 0, "total_cents": 1000, "freight_cents": 1952,
        "freight_mode": "客户承担公司代付",
        "lines": []
    });
    sqlx::query(
        "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body,created_by)
         VALUES('freight','SO-FREIGHT',1,'approved','2026-12-01',?,1000,'{}','owner')",
    )
    .bind(snapshot.to_string())
    .execute(&db)
    .await
    .unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "owner".into(),
            token: Some("owner-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let cookie = format!("sales_session={token}");
    let build = |catalog: catalog::Catalog| {
        app(
            AppState {
                db: db.clone(),
                catalog,
                auth: auth.clone(),
                order_number_prefix: "SO-".into(),
            },
            PathBuf::new(),
        )
    };
    let unmapped = build(catalog::test_catalog_without_freight(|_, _| {
        Ok((StatusCode::OK, json!({})))
    }));
    let response = respond_with_cookie(
        &unmapped,
        "/api/orders/freight/contract-preview",
        None,
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(body["error"], "智邦合同尚未映射运费自定义字段");

    let unmapped_mode = build(catalog::test_catalog_without_freight_mode(|_, _| {
        Ok((StatusCode::OK, json!({})))
    }));
    let response = respond_with_cookie(
        &unmapped_mode,
        "/api/orders/freight/contract-preview",
        None,
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(body["error"], "智邦合同尚未映射运费承担方式自定义字段");

    let mapped = build(catalog::test_catalog(|_, _| {
        Ok((StatusCode::OK, json!({})))
    }));
    let preview = body_json(
        respond_with_cookie(
            &mapped,
            "/api/orders/freight/contract-preview",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(
        preview["contract"]["!B__SysCusmf_0_11001_9003_0"],
        json!(19.52)
    );
    assert_eq!(
        preview["contract"]["!B__SysCusmf_0_11001_9004_0"],
        json!("客户承担公司代付")
    );
    assert_eq!(preview["contract"].get("Extras"), None);
}

#[tokio::test]
async fn contract_preview_keeps_mode_local_without_policy_mapping() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let snapshot = json!({
        "customer_name": "Order customer", "zhibang_name": "Order customer", "address": "",
        "rebate_bps": 0, "rebate_cents": 0, "total_cents": 1000, "freight_cents": 0,
        "freight_mode": "公司承担公司自付",
        "lines": []
    });
    sqlx::query(
        "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body,created_by)
         VALUES('mode-only','SO-MODE',1,'approved','2026-12-01',?,1000,'{}','owner')",
    )
    .bind(snapshot.to_string())
    .execute(&db)
    .await
    .unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "owner".into(),
            token: Some("owner-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let cookie = format!("sales_session={token}");
    let router = app(
        AppState {
            db: db.clone(),
            catalog: catalog::test_catalog_without_policy(|_, _| Ok((StatusCode::OK, json!({})))),
            auth: auth.clone(),
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let preview = body_json(
        respond_with_cookie(
            &router,
            "/api/orders/mode-only/contract-preview",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(preview["contract"].get("!B__SysCusmf_0_11001_9001_0"), None);
    assert_eq!(preview["contract"].get("!B__SysCusmf_0_11001_9004_0"), None);
    assert_eq!(preview["contract"].get("Extras"), None);
}

#[tokio::test]
async fn rejects_unknown_freight_mode() {
    let (router, cookie, _, _) = admin_app().await;
    let response = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 1,
            "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
            "items": [{"product_id": 1, "quantity": 1}],
            "freight_mode": "客户承担"
        })),
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(body["error"], "运费承担方式无效，请重新选择");
}

#[tokio::test]
async fn static_assets_use_hash_based_cache_headers() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let web = std::env::temp_dir().join(format!("sales-static-{}", std::process::id()));
    std::fs::create_dir_all(&web).unwrap();
    std::fs::write(
        web.join("index.html"),
        b"<!doctype html><script src=\"/main.0123456789ab.js\"></script>",
    )
    .unwrap();
    std::fs::write(web.join("main.0123456789ab.js"), b"console.log(1)").unwrap();
    std::fs::write(web.join("main.js"), b"console.log(2)").unwrap();
    let router = app(
        AppState {
            db: db.clone(),
            catalog: Catalog::Demo,
            auth: Auth::new(String::new(), false),
            order_number_prefix: "SO-".into(),
        },
        web.clone(),
    );

    // 入口 HTML 每次回源校验，避免客户浏览器长期跑旧 bundle。
    let index = respond(&router, "/", None).await;
    assert_eq!(index.status(), StatusCode::OK);
    assert_eq!(
        index.headers()[header::CACHE_CONTROL],
        "no-cache, must-revalidate"
    );

    let hashed = respond(&router, "/main.0123456789ab.js", None).await;
    assert_eq!(hashed.status(), StatusCode::OK);
    assert_eq!(
        hashed.headers()[header::CACHE_CONTROL],
        "public, max-age=31536000, immutable"
    );

    // 未带内容哈希的旧产物不能被长期缓存。
    let legacy = respond(&router, "/main.js", None).await;
    assert_eq!(legacy.status(), StatusCode::OK);
    assert_eq!(
        legacy.headers()[header::CACHE_CONTROL],
        "no-cache, must-revalidate"
    );

    db.close().await;
    std::fs::remove_dir_all(&web).unwrap();
}
/// 两商品多单位行桩：商品 1 默认单位 369（包，方案只按 368 件定价），
/// 商品 2 默认单位 368（件）。用于多行逐行取价回归。
fn two_product_unit_table() -> Value {
    let cols: Vec<Value> = [
        "price",
        "product_id",
        "product_code",
        "product_name",
        "unit",
        "unit_id",
        "unit_names",
        "unit_prices",
    ]
    .into_iter()
    .map(|id| json!({"id": id}))
    .collect();
    json!({"header":{"status":0},"body":{"source":{"table":{
        "cols": cols,
        "rows": [
            json!([0, 1, "3.05.001.0001", "原点荠菜卷", "包", 369,
                r#"{"368":"件","369":"包"}"#, r#"{"368":"150","369":"2.6"}"#]),
            json!([0, 2, "3.05.001.0002", "原点芹菜卷", "件", 368,
                r#"{"368":"件","369":"包"}"#, r#"{"368":"53","369":"0"}"#]),
        ],
        "page": {"recordcount": 2},
    }}}})
}

fn quantity_page(unit: &str, ratio: &str, main: &str) -> String {
    format!(
        "<table><tr><td>单位分组</td><td>单位</td><td>换算比例</td><td>采购主单位</td><td>停用</td><td>多余列</td></tr>\
         <tr><td>数量组</td><td>包</td><td><div>1.000000</div></td><td></td><td></td><td>忽略</td></tr>\
         <tr><td>数量组</td><td class=\"red\"><div>{unit}</div></td><td><div>{ratio}<font> 包</font></div></td><td>{main}</td><td></td><td>忽略</td></tr></table>"
    )
}

fn single_quantity_page(unit: &str) -> String {
    format!(
        "<table><tr><td>单位分组</td><td>单位</td><td>换算比例</td><td>采购主单位</td><td>停用</td></tr>\
         <tr><td>数量组</td><td>{unit}</td><td>1.000000</td><td>是</td><td></td></tr></table>"
    )
}

#[test]
fn base_quantity_mapping_and_history_are_explicit() {
    let mut config: Value =
        serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
    let configure = |config: &Value, unit: &str| {
        catalog::LiveCatalog::configure_for_startup(&|key| match key {
            "ZHIBANG_URL" => Some("http://mock.invalid".into()),
            "ZHIBANG_CATALOG_FIELDS" => {
                Some(include_str!("../catalog-fields.json").replace("unitjb", unit))
            }
            "ZHIBANG_CONTRACT_WRITE" => Some(config.to_string()),
            "ZHIBANG_CONTRACT_LIST_FIELDS" => {
                Some(json!({"number":"htid","customer":"khmc","id":"ord"}).to_string())
            }
            _ => None,
        })
    };
    assert!(configure(&config, "other").is_ok());
    config["detail_fields"]["base_quantity"] = json!(base_quantity::FIELD);
    assert!(configure(&config, "unitjb").is_ok());
    assert!(configure(&config, "cgMainUnit").is_err());
    config["detail_fields"]["base_quantity"] = json!("other");
    assert!(configure(&config, "unitjb").is_err());
    config["detail_fields"] = json!({"base_quantity":base_quantity::FIELD});
    assert!(configure(&config, "unitjb").is_err());
    let mut snapshot: Snapshot = serde_json::from_value(json!({
        "customer_name":"客户", "zhibang_name":"客户", "address":"", "rebate_bps":0,"total_cents":100,
        "lines":[{"product_id":1,"code":"SKU-1","name":"商品一","unit":"件","quantity":1,"price_cents":100,"gift":false}]
    })).unwrap();
    let catalog = base_quantity_catalog();
    let settings = catalog.contract_write_settings().unwrap();
    assert!(
        settings
            .base_quantity_warning(&snapshot)
            .unwrap()
            .unwrap()
            .contains("历史订单")
    );
    let mut line = snapshot.lines[0].clone();
    line.base_quantity = Some("20".into());
    assert!(base_quantity::validate_snapshot(std::slice::from_ref(&line), false).is_err());
    snapshot.lines.push(line);
    assert!(settings.base_quantity_warning(&snapshot).is_err());
}

fn base_quantity_table() -> Value {
    let columns: Vec<Value> = [
        "price",
        "product_id",
        "product_code",
        "product_name",
        "unit",
        "unit_id",
        "unit_names",
        "unit_prices",
    ]
    .into_iter()
    .map(|id| json!({"id": id}))
    .collect();
    json!({"header":{"status":0},"body":{"source":{"table":{
        "cols": columns,
        "rows": [
            [1, 2139, "SKU-1", "商品一", "包", 369, {"368":"件","369":"包"}, {"368":"10","369":"1"}],
            [1, 2153, "SKU-2", "商品二", "包", 369, {"368":"件","369":"包"}, {"368":"8","369":"1"}],
            [1, 2145, "SKU-3", "商品三", "包", 369, {"368":"件","369":"包"}, {"368":"6","369":"1"}],
            [1, 2162, "SKU-4", "商品四", "个", 370, {"370":"个"}, {"370":"1"}],
            [1, 9000, "SKU-5", "异常商品", "包", 369, {"368":"件","369":"包"}, {"368":"10","369":"1"}]
        ], "page":{"recordcount":5}
    }}}})
}

thread_local! {
    static QUANTITY_PAGES: std::cell::Cell<usize> = const { std::cell::Cell::new(0) };
}

fn base_quantity_catalog() -> Catalog {
    let transport = |path: &str, _: Value| {
        if let Some(product) =
            path.strip_prefix("/v1/raw?path=%2FSYSA%2Fproduct%2Fcontent.asp%3Ford%3D")
        {
            QUANTITY_PAGES.set(QUANTITY_PAGES.get() + 1);
            let page = match product {
                "2139" => quantity_page("件", "10.000000", "是"),
                "2153" => quantity_page("件", "20", "是"),
                "2145" => quantity_page("件", "12", "是"),
                "2162" => single_quantity_page("个"),
                "9000" => quantity_page("件", "", "是"),
                _ => panic!("不应查询 {product}"),
            };
            return Ok((StatusCode::OK, json!(page)));
        }
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        if path.ends_with("/product/billlist.asp") {
            return Ok((StatusCode::OK, base_quantity_table()));
        }
        if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
            return Ok((StatusCode::OK, business_type_options_response()));
        }
        Ok((StatusCode::OK, json!({"Code": 200})))
    };
    catalog::with_contract_write(
        catalog::test_catalog_unit_fields(transport),
        json!({"business_type": BUSINESS_TYPE_DBNAME, "base_quantity": base_quantity::FIELD}),
    )
}

#[tokio::test]
async fn quote_calculates_base_quantity_per_product_and_line() {
    QUANTITY_PAGES.set(0);
    let (state, identity) = two_product_state(base_quantity_catalog()).await;
    sqlx::query("INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
         VALUES ('all', NULL, 2139, 0, ?, 1, 1, 'manual', 'fixture', '2026-12-04T00:00:00+08:00')")
        .bind(r#"[{"buy_quantity":2,"unit_id":368,"gift_product_id":2145,"gift_unit_id":368,"gift_quantity":2,"label":"买二赠二"}]"#)
        .execute(&state.db).await.unwrap();
    let token = state.auth.issue(identity).await;
    let router = app(state, PathBuf::from("web/dist"));
    let quote = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [
                {"product_id": 2139, "quantity": 2, "unit_id": 368},
                {"product_id": 2139, "quantity": 1, "unit_id": 368, "business_type": "样品"},
                {"product_id": 2139, "quantity": 3, "unit_id": 369, "business_type":"促销"},
                {"product_id": 2153, "quantity": 2, "unit_id": 368, "business_type":"促销"},
                {"product_id": 2153, "quantity": 4, "unit_id": 368, "business_type":"赠送"},
                {"product_id": 2162, "quantity": 7, "unit_id": 370}
            ]
        })),
        Some(&format!("sales_session={token}")),
    )
    .await;
    assert_eq!(quote.status(), StatusCode::OK, "{}", quote.status());
    let quote: Value =
        serde_json::from_slice(&quote.into_body().collect().await.unwrap().to_bytes()).unwrap();
    let lines = quote["lines"].as_array().unwrap();
    let by_row = |product: i64, quantity: i64| {
        lines
            .iter()
            .find(|line| line["product_id"] == product && line["quantity"] == quantity)
            .unwrap()
    };
    assert_eq!(lines.len(), 7, "{quote}");
    for (product, quantity, expected) in [
        (2139, 2, "2"),
        (2139, 1, "1"),
        (2139, 3, "0.3"),
        (2153, 2, "2"),
        (2153, 4, "4"),
        (2145, 2, "2"),
        (2162, 7, "7"),
    ] {
        let line = by_row(product, quantity);
        assert_eq!(line["base_quantity"], expected);
        assert_eq!(
            line["base_unit_name"],
            if product == 2162 { "个" } else { "件" }
        );
        assert_eq!(line["contract_detail"]["base_quantity"], expected);
    }
    assert_eq!(by_row(2139, 2)["unit"], "件");
    assert_eq!(by_row(2139, 3)["unit"], "包");
    assert_eq!(by_row(2153, 4)["rule_source"], "manual");
    assert_eq!(by_row(2145, 2)["line_origin"], "rule_gift");
    assert_eq!(quote["total_cents"], 5600);
    assert_eq!(QUANTITY_PAGES.get(), 4);
}

#[tokio::test]
async fn quote_uses_each_products_purchase_main_unit_and_rejects_non_terminating_decimal() {
    let (state, identity) = two_product_state(base_quantity_catalog()).await;
    let token = state.auth.issue(identity).await;
    let router = app(state, PathBuf::from("web/dist"));
    let quote = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [
                {"product_id": 2139, "quantity": 200, "unit_id": 369},
                {"product_id": 2139, "quantity": 15, "unit_id": 369, "business_type": "促销"},
                {"product_id": 2139, "quantity": 20, "unit_id": 368},
                {"product_id": 2153, "quantity": 201, "unit_id": 369},
                {"product_id": 2153, "quantity": 24, "unit_id": 368, "business_type": "赠送"},
                {"product_id": 2145, "quantity": 24, "unit_id": 369, "business_type": "赠送"}
            ]
        })),
        Some(&format!("sales_session={token}")),
    )
    .await;
    assert_eq!(quote.status(), StatusCode::OK, "{}", quote.status());
    let quote: Value =
        serde_json::from_slice(&quote.into_body().collect().await.unwrap().to_bytes()).unwrap();
    let expected = [
        (2139, 200, "20"),
        (2139, 15, "1.5"),
        (2139, 20, "20"),
        (2153, 201, "10.05"),
        (2153, 24, "24"),
        (2145, 24, "2"),
    ];
    for (product, quantity, value) in expected {
        let line = quote["lines"]
            .as_array()
            .unwrap()
            .iter()
            .find(|line| line["product_id"] == product && line["quantity"] == quantity)
            .unwrap();
        assert_eq!(line["base_quantity"], value);
        assert_eq!(line["base_unit_name"], "件");
        assert_eq!(line["contract_detail"]["base_quantity"], value);
    }
    assert_eq!(quote["lines"][0]["unit"], "包");
    assert_eq!(quote["lines"][0]["quantity"], 200);

    let rejected = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [{"product_id": 2145, "quantity": 200, "unit_id": 369}]
        })),
        Some(&format!("sales_session={token}")),
    )
    .await;
    assert_eq!(rejected.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&rejected.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(body["error"].as_str().unwrap().contains("有限小数"));
}

#[tokio::test]
async fn base_quantity_unit_is_frozen_for_orders_and_retries_and_hidden_from_customers() {
    let (mut state, identity) = two_product_state(base_quantity_catalog()).await;
    let cookie = format!("sales_session={}", state.auth.issue(identity.clone()).await);
    let router = app(state.clone(), PathBuf::new());
    let id = Uuid::new_v4().to_string();
    let mut input = json!({
        "request_id": id, "customer_id": 7,
        "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
        "items": [{"product_id": 2162, "quantity": 7, "unit_id": 370}]
    });
    let quoted = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    input["expected"] = quoted;
    let mut tampered = input.clone();
    tampered["expected"]["lines"][0]["base_unit_name"] = json!("箱");
    let rejected = respond_with_cookie(&router, "/api/orders", Some(tampered), Some(&cookie)).await;
    assert_eq!(rejected.status(), StatusCode::CONFLICT);
    let created = body_json(
        respond_with_cookie(&router, "/api/orders", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    assert_eq!(created["snapshot"]["lines"][0]["base_unit_name"], "个");

    state.catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        let mut table = base_quantity_table();
        let product = &mut table["body"]["source"]["table"]["rows"][3];
        product[4] = json!("袋");
        product[6] = json!({"370": "袋"});
        Ok((StatusCode::OK, table))
    });
    let customer = state
        .auth
        .issue(Identity {
            username: "shop-7".into(),
            token: None,
            access: auth::AccountAccess {
                customer_id: Some(7),
            },
            ..identity
        })
        .await;
    let changed = app(state, PathBuf::new());
    let fresh = body_json(
        respond_with_cookie(&changed, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    assert_eq!(fresh["lines"][0]["unit"], "袋");
    assert!(fresh["lines"][0].get("base_unit_name").is_none());
    assert!(fresh["lines"][0].get("base_quantity").is_none());
    let path = format!("/api/orders/{id}");
    let detail = body_json(respond_with_cookie(&changed, &path, None, Some(&cookie)).await).await;
    let list =
        body_json(respond_with_cookie(&changed, "/api/orders", None, Some(&cookie)).await).await;
    let retry =
        body_json(respond_with_cookie(&changed, "/api/orders", Some(input), Some(&cookie)).await)
            .await;
    for view in [&detail, &list[0], &retry] {
        assert_eq!(view["snapshot"], created["snapshot"]);
        assert_eq!(view["order"]["id"], id);
    }
    let customer_cookie = format!("sales_session={customer}");
    let view =
        body_json(respond_with_cookie(&changed, &path, None, Some(&customer_cookie)).await).await;
    let line = &view["snapshot"]["lines"][0];
    assert_eq!(line["quantity"], 7);
    assert!(line.get("base_quantity").is_none());
    assert!(line.get("base_unit_name").is_none());
    assert!(line.get("purchase_main_quantity").is_none());
}

#[tokio::test]
async fn quote_rejects_missing_or_ambiguous_base_quantity_instead_of_guessing() {
    let (state, identity) = two_product_state(base_quantity_catalog()).await;
    let token = state.auth.issue(identity).await;
    let router = app(state, PathBuf::from("web/dist"));
    let quote = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [{"product_id": 9000, "quantity": 2, "unit_id": 368}]
        })),
        Some(&format!("sales_session={token}")),
    )
    .await;
    assert_eq!(quote.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&quote.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(body["error"].as_str().unwrap().contains("常用单位数量"));
}

#[tokio::test]
async fn base_quantity_bridge_write_verifies_each_row_and_retries_without_duplicate_add() {
    use std::sync::atomic::{AtomicBool, AtomicUsize, Ordering};
    static ADD_CALLS: AtomicUsize = AtomicUsize::new(0);
    static DETAIL_CALLS: AtomicUsize = AtomicUsize::new(0);
    static BRIDGE_CALLS: AtomicUsize = AtomicUsize::new(0);
    static SWAP_READBACK: AtomicBool = AtomicBool::new(false);
    ADD_CALLS.store(0, Ordering::SeqCst);
    DETAIL_CALLS.store(0, Ordering::SeqCst);
    BRIDGE_CALLS.store(0, Ordering::SeqCst);
    let transport = |path: &str, data: Value| {
        if path.ends_with("/sale/contract/add") {
            ADD_CALLS.fetch_add(1, Ordering::SeqCst);
            let rows: Vec<Value> =
                serde_json::from_str(data["contractList"].as_str().unwrap()).unwrap();
            assert_eq!(rows.len(), 2);
            assert!(
                rows.iter()
                    .all(|row| row.get("sysIcusIInheritIdIidI4637").is_none())
            );
            return Ok((StatusCode::OK, json!({"Code": 200})));
        }
        if path.ends_with("/contract/billlist.asp") {
            let rows = if ADD_CALLS.load(Ordering::SeqCst) == 0 {
                vec![]
            } else {
                vec![json!(["SO-QTY-4637", "测试客户", 71])]
            };
            return Ok((
                StatusCode::OK,
                json!({"header":{"status":0},"source":{"table":{
                    "cols":[{"id":"htbh"},{"id":"CompanyName"},{"id":"ord"}],
                    "rows":rows, "page":{"total":rows.len()}
                }}}),
            ));
        }
        if path.ends_with("/sales/contract/detail") {
            DETAIL_CALLS.fetch_add(1, Ordering::SeqCst);
            let mut rows = vec![
                json!({"Id":"103", "Order1":"SKU-1", "UnitName":"件", "num1":"2.000000000000", "priceAfterTax":"0.000000000000", "Title":"商品一", "InvoiceType":"增值税专用发票（13%）", "taxRate":13,"concessions":0,"Intro":""}),
                json!({"Id":"104", "Order1":"SKU-1", "UnitName":"包", "num1":"3.000000000000", "priceAfterTax":"0.000000000000", "Title":"商品一", "InvoiceType":"增值税专用发票（13%）", "taxRate":13,"concessions":0,"Intro":"手工赠送"}),
            ];
            let saves = BRIDGE_CALLS.load(Ordering::SeqCst);
            if SWAP_READBACK.swap(false, Ordering::SeqCst) {
                let (first, second) = rows.split_at_mut(1);
                for field in ["UnitName", "num1", "Intro"] {
                    std::mem::swap(&mut first[0][field], &mut second[0][field]);
                }
            }
            if saves > 0 {
                rows[0][base_quantity::FIELD] = json!(2.123456789123);
                rows[1][base_quantity::FIELD] = if saves == 1 {
                    json!("")
                } else {
                    json!("3.0000")
                };
                rows[0][BUSINESS_TYPE_DBNAME] = json!("样品");
                rows[1][BUSINESS_TYPE_DBNAME] = json!("赠送");
            }
            rows.reverse();
            return Ok((
                StatusCode::OK,
                json!({"Code":200,"Data":{
                    "Htid":"SO-QTY-4637", "CompanyName":"测试客户", "Money1":0,
                    "InvoiceMode":2, "contractlist":rows
                }}),
            ));
        }
        if path.contains("/detail-fields") {
            let writes = data["rows"].as_array().unwrap();
            assert_eq!(writes.len(), 2);
            for (id, kind, expected) in [(103, "样品", "2.123456789123"), (104, "赠送", "3")] {
                let row = writes.iter().find(|row| row["row_id"] == id).unwrap();
                assert_eq!(row["business_type"], kind);
                assert_eq!(row["fields"][base_quantity::FIELD], expected);
            }
            let notes = match BRIDGE_CALLS.fetch_add(1, Ordering::SeqCst) {
                1 => vec![
                    "明细列 sysIcusIInheritIdIidI4637 不在合同明细可保存列中，已跳过（行 Id=104）",
                ],
                2 => {
                    SWAP_READBACK.store(true, Ordering::SeqCst);
                    vec![]
                }
                3 => vec![
                    "明细列 sysIcusIInheritIdIidI4090 不在合同明细可保存列中，已跳过（行 Id=14637）",
                ],
                _ => vec![],
            };
            return Ok((
                StatusCode::OK,
                json!({"ok":true,"report":{"saved":true,"notes":notes}}),
            ));
        }
        if path.ends_with("/login") {
            return Ok((
                StatusCode::OK,
                json!({"header":{"status":0,"session":"tok"}}),
            ));
        }
        Ok((StatusCode::OK, json!({"Code":200})))
    };
    let catalog = catalog::with_contract_write(
        catalog::test_catalog_without_policy(transport),
        json!({"business_type": BUSINESS_TYPE_DBNAME, "base_quantity": "sysIcusIInheritIdIidI4637"}),
    );
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db: db.clone(),
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let identity = Identity {
        username: "owner".into(),
        token: Some("owner-token".into()),
        admin: true,
        review_finance: false,
        access: Default::default(),
    };
    let snapshot: Snapshot = serde_json::from_value(json!({
        "customer_name":"测试客户", "zhibang_name":"测试客户", "address":"",
        "rebate_bps":0, "total_cents":0,
        "header":{"invoice_type":"增值税专用发票（13%）", "invoice_tax_rate":13, "date":"2026-12-01"},
        "lines":[
            {"product_id":1,"code":"SKU-1","name":"商品一","unit":"件","unit_id":1,"quantity":2,"price_cents":0,"gift":false,"base_quantity":"2.123456789123","business_type":"样品","business_type_verified":"样品"},
            {"product_id":1,"code":"SKU-1","name":"商品一","unit":"包","unit_id":2,"quantity":3,"price_cents":0,"gift":true,"rule_source":"manual","base_quantity":"3","business_type":"赠送","business_type_verified":"赠送"}
        ]
    })).unwrap();
    sqlx::query("INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body,created_by) VALUES('qty-4637','SO-QTY-4637',1,'pending','2026-12-01T00:00:00+08:00',?,0,'{}','owner')")
        .bind(serde_json::to_string(&snapshot).unwrap()).execute(&db).await.unwrap();
    let legacy =
        contract_write::approve_and_submit(identity.clone(), state.clone(), "qty-4637".into(), 0)
            .await
            .unwrap_err();
    assert_eq!(legacy.0, StatusCode::CONFLICT);
    assert!(legacy.1.contains("旧订单"));
    assert_eq!(ADD_CALLS.load(Ordering::SeqCst), 0);
    assert_eq!(BRIDGE_CALLS.load(Ordering::SeqCst), 0);
    let mut snapshot = snapshot;
    for line in &mut snapshot.lines {
        line.purchase_main_quantity = true;
        line.base_unit_name = Some("包".into());
    }
    sqlx::query("UPDATE orders SET snapshot=? WHERE id='qty-4637'")
        .bind(serde_json::to_string(&snapshot).unwrap())
        .execute(&db)
        .await
        .unwrap();
    let first =
        contract_write::approve_and_submit(identity.clone(), state.clone(), "qty-4637".into(), 0)
            .await;
    let error = first.expect_err("空值不能当成零，也不得自动关联");
    assert_eq!(error.0, StatusCode::CONFLICT, "{}", error.1);
    assert!(
        error.1.contains("4637") && error.1.contains("104"),
        "{}",
        error.1
    );
    assert_eq!(ADD_CALLS.load(Ordering::SeqCst), 1, "重试前只允许一次 add");
    let stored: Option<String> = sqlx::query_scalar(
        "SELECT submitted_payload FROM contract_exports WHERE order_id='qty-4637'",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert!(stored.is_some());
    let linked: bool = sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM contract_exports WHERE order_id='qty-4637' AND zhibang_id IS NOT NULL)").fetch_one(&db).await.unwrap();
    assert!(!linked);
    assert!(DETAIL_CALLS.load(Ordering::SeqCst) >= 2);
    let skipped =
        contract_write::approve_and_submit(identity.clone(), state.clone(), "qty-4637".into(), 0)
            .await
            .unwrap_err();
    assert!(skipped.1.contains("被 Bridge 跳过"), "{}", skipped.1);
    let swapped =
        contract_write::approve_and_submit(identity.clone(), state.clone(), "qty-4637".into(), 0)
            .await
            .expect_err("同商品两行原生字段互换但 Id 和 4637 未变时不得关联");
    assert_eq!(swapped.0, StatusCode::CONFLICT);
    assert!(
        swapped.1.contains("原生字段") && swapped.1.contains("4637"),
        "{}",
        swapped.1
    );
    let _ = contract_write::approve_and_submit(identity, state, "qty-4637".into(), 0)
        .await
        .unwrap();
    let linked: String =
        sqlx::query_scalar("SELECT zhibang_id FROM contract_exports WHERE order_id='qty-4637'")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(linked, "71");
    let notes: Vec<String> =
        sqlx::query_scalar("SELECT detail FROM contract_write_notes WHERE order_id='qty-4637'")
            .fetch_all(&db)
            .await
            .unwrap();
    assert!(
        notes
            .iter()
            .any(|note| note.contains("sysIcusIInheritIdIidI4090"))
    );
    assert_eq!(ADD_CALLS.load(Ordering::SeqCst), 1);
    assert_eq!(BRIDGE_CALLS.load(Ordering::SeqCst), 4);
}

fn business_type_options_response() -> Value {
    json!({
        "ok": true,
        "dbname": "sysIcusIInheritIdIidI4102",
        "label": "业务类型",
        "options": [
            {"value": "正常", "label": "正常"},
            {"value": "赠送", "label": "赠送"},
            {"value": "样品", "label": "样品"},
            {"value": "促销", "label": "促销"},
            {"value": "客情关系", "label": "客情关系"},
            {"value": "补损", "label": "补损"},
            {"value": "市场活动", "label": "市场活动"},
            {"value": "展会样品", "label": "展会样品"}
        ],
        "fetched_at": "2026-12-08T22:00:00+08:00",
        "stale": false
    })
}

fn logistics_companies_response() -> Value {
    json!({
        "ok": true,
        "count": 5,
        "enabled_count": 3,
        "companies": [
            {"id": 11, "name": "顺丰速运", "code": "SF", "importance": 1, "enabled": true, "manual": false, "connected": true},
            {"id": 12, "name": "京东物流", "code": "JD", "importance": 2, "enabled": true, "manual": false, "connected": true},
            {"id": 13, "name": "自有车队", "code": "SELF", "importance": 3, "enabled": true, "manual": true, "connected": false},
            {"id": 14, "name": "已停用物流", "code": "OLD", "importance": 9, "enabled": false, "manual": false, "connected": false},
            {"id": 15, "name": "   ", "code": "BLANK", "importance": 9, "enabled": true, "manual": false, "connected": false}
        ],
        "fetched_at": "2026-12-09T21:00:00+08:00",
        "stale": false
    })
}

fn two_product_unit_catalog() -> Catalog {
    catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/logistics-companies") {
            return Ok((StatusCode::OK, logistics_companies_response()));
        }
        if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
            return Ok((StatusCode::OK, business_type_options_response()));
        }
        if path.starts_with("/v1/price-schemes/lookup") {
            if path.contains("product_id=1") && path.contains("unit_id=368") {
                return Ok((
                    StatusCode::OK,
                    json!({"ok": true, "lookup": {
                        "found": true, "effective_now": true, "price_e4": 1500000,
                        "scheme_title": "乘云帆方案", "unit_name": "件",
                    }}),
                ));
            }
            if path.contains("product_id=2") && path.contains("unit_id=368") {
                return Ok((
                    StatusCode::OK,
                    json!({"ok": true, "lookup": {
                        "found": true, "effective_now": true, "price_e4": 530000,
                        "scheme_title": "乘云帆方案", "unit_name": "件",
                    }}),
                ));
            }
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((StatusCode::OK, two_product_unit_table()))
    })
}

async fn two_product_state(catalog: Catalog) -> (AppState, Identity) {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let identity = Identity {
        username: "fixture".into(),
        token: Some("fixture".into()),
        admin: false,
        review_finance: false,
        access: Default::default(),
    };
    (state, identity)
}

fn two_line_input(unit_ids: [Option<i64>; 2]) -> OrderInput {
    OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: 7,
        order_number: None,
        header: ContractHeader {
            invoice_type: Some("自定义单据票种".into()),
            invoice_tax_rate: Some(13),
            ..Default::default()
        },
        items: vec![
            Item {
                product_id: 1,
                quantity: 2,
                unit_id: unit_ids[0],
                ..Default::default()
            },
            Item {
                product_id: 2,
                quantity: 1,
                unit_id: unit_ids[1],
                ..Default::default()
            },
        ],
        remark: String::new(),
        address: String::new(),
        delivery_method: Some(DeliveryMethod::Pickup),
        freight_mode: None,
        logistics_company: None,
        draft: None,
        manual_terms: None,
        expected: None,
    }
}

/// 多行都按所选单位「件」时，每行都必须各自命中方案，不允许只有首行命中。
#[tokio::test]
async fn multi_line_quote_hits_scheme_per_line_on_the_chosen_unit() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let snapshot = calculate(
        &state,
        &identity,
        &two_line_input([Some(368), Some(368)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap_or_else(|error| panic!("{}", error.1));
    assert_eq!(snapshot.lines.len(), 2);
    for line in &snapshot.lines {
        assert_eq!(
            line.price_source.as_deref(),
            Some("scheme"),
            "line {} unit {} price {}",
            line.product_id,
            line.unit_id,
            line.price_cents
        );
        assert_eq!(line.unit_id, 368);
        assert_eq!(line.unit, "件");
    }
    assert_eq!(snapshot.lines[0].price_cents, 15000);
    assert_eq!(snapshot.lines[1].price_cents, 5300);
    assert_eq!(snapshot.total_cents, 15000 * 2 + 5300);
}

/// 一行按默认单位 369（方案未覆盖该单位、按档案价 2.6 元），另一行按 368 命中方案：
/// 两行结果必须各自正确，不能整单回退，也不能把 150 元当成 369 的价。
#[tokio::test]
async fn multi_line_quote_keeps_hit_and_catalog_lines_independent() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let snapshot = calculate(
        &state,
        &identity,
        &two_line_input([Some(369), Some(368)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap_or_else(|error| panic!("{}", error.1));
    let first = &snapshot.lines[0];
    assert_eq!(first.unit_id, 369);
    assert_eq!(first.price_cents, 260);
    assert_eq!(first.price_source.as_deref(), Some("catalog"));
    let second = &snapshot.lines[1];
    assert_eq!(second.unit_id, 368);
    assert_eq!(second.price_cents, 5300);
    assert_eq!(second.price_source.as_deref(), Some("scheme"));
    assert_eq!(snapshot.total_cents, 260 * 2 + 5300);
}

/// Issue #14：开单页每行要看到「这一行将写入智邦合同」的明细字段预览，
/// 且数值口径必须与合同写入一致；未映射的键为 null 而不是默认值。
#[tokio::test]
async fn quote_exposes_contract_detail_preview_per_line() {
    let catalog = catalog::with_contract_write(
        two_product_unit_catalog(),
        json!({
            "business_type": "sysIcusIInheritIdIidI4102",
            "gift_flag": "IsGift",
            "freight_unit": "sysIcusIInheritIdIidI4090",
            "freight_total": "sysIcusIInheritIdIidI4091",
            "rebate_unit": "sysIcusIInheritIdIidI4092",
            "rebate_total": "sysIcusIInheritIdIidI4093"
        }),
    );
    let (state, identity) = two_product_state(catalog).await;
    let token = state.auth.issue(identity).await;
    let router = app(state, PathBuf::from("web/dist"));
    let quote = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [{"product_id": 1, "quantity": 2, "unit_id": 368}]
        })),
        Some(&format!("sales_session={token}")),
    )
    .await;
    assert_eq!(quote.status(), StatusCode::OK);
    let quote: Value =
        serde_json::from_slice(&quote.into_body().collect().await.unwrap().to_bytes()).unwrap();
    let detail = &quote["lines"][0]["contract_detail"];
    assert_eq!(detail["configured"], true, "{quote}");
    assert_eq!(detail["business_type"], "正常");
    assert!(detail.get("gift_flag").is_none(), "{detail}");
    // 该夹具没有返利规则、也没有运费：返利两列映射后每行都写 0，
    // 运费列无数据仍为 null。
    assert_eq!(detail["rebate_unit_cents"], 0, "{detail}");
    assert_eq!(detail["rebate_total_cents"], 0, "{detail}");
    assert!(detail["freight_unit_cents"].is_null(), "{detail}");
    assert!(detail["freight_total_cents"].is_null(), "{detail}");
    assert!(detail["freight_pay_mode"].is_null(), "{detail}");
    // 未配置对应映射的键同样为 null（不是「0」或默认值）。
    assert!(detail["logistics_company"].is_null(), "{detail}");
    assert_eq!(
        detail.as_object().map(|object| object.len()),
        Some(9),
        "预览键必须固定齐全：{detail}"
    );
    assert_eq!(
        detail["mapped"],
        json!([
            "business_type",
            "rebate_unit_cents",
            "rebate_total_cents",
            "freight_unit_cents",
            "freight_total_cents"
        ]),
        "已映射与未映射的键要能区分：{detail}"
    );
}

/// 七个 detail 键全配时：contract/add 报文明细只保留 4102 等非桥接键，
/// -five 个桥接专用列一个都不能出现（生产实测会让智邦当场 NRE 拒单）；
/// 同一份数据走 Bridge 补写请求时，五列的值仍按数量×单件/行合计正确给出。
#[test]
fn contract_payload_keeps_bridge_only_detail_columns_out_of_add() {
    let catalog = catalog::with_contract_write(
        catalog::test_catalog(|_, _| Ok((StatusCode::OK, json!({})))),
        json!({
            "points": "Points",
            "business_type": "sysIcusIInheritIdIidI4102",
            "gift_flag": "IsGift",
            "freight_unit": "sysIcusIInheritIdIidI4090",
            "freight_total": "sysIcusIInheritIdIidI4091",
            "rebate_unit": "sysIcusIInheritIdIidI4092",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "freight_pay_mode": "sysIcusIInheritIdIidI4088"
        }),
    );
    let snapshot: Snapshot = serde_json::from_value(json!({
        "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
        "freight_mode": "客户承担客户自付", "rebate_bps": 0, "total_cents": 2400,
        "product_rebate_per_unit_cents": {"1": 50},
        "lines": [
            {"product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "箱",
             "quantity": 2, "price_cents": 1200, "gift": false,
             "policy": Value::Null, "source_product_id": Value::Null,
             "freight_cents": 300, "points": 3},
            {"product_id": 2, "code": "TEST-B", "name": "搭赠商品", "unit": "箱",
             "quantity": 3, "price_cents": 0, "gift": true,
             "policy": "买10送1", "source_product_id": 1,
             "freight_cents": 900}
        ]
    }))
    .unwrap();
    let order = Order {
        return_revision: 0,
        id: "add-payload".into(),
        number: "SO-ADD-PAYLOAD".into(),
        customer_id: 1,
        state: "approved".into(),
        created_at: "2026-12-01T00:00:00+08:00".into(),
        approved_at: None,
        snapshot: String::new(),
        total_cents: 2400,
        remark: String::new(),
        zhibang_number: None,
        zhibang_id: None,
        contract_submitted: false,
        created_by: None,
        source: "manual".into(),
    };
    let (contract, _, _) = contract_payload(&catalog, &order, &snapshot);
    let rows = contract["contractList"]
        .as_array()
        .expect("报文明细必须是数组");
    assert_eq!(rows.len(), 2);
    for row in rows {
        for field in [
            "sysIcusIInheritIdIidI4090",
            "sysIcusIInheritIdIidI4091",
            "sysIcusIInheritIdIidI4092",
            "sysIcusIInheritIdIidI4093",
            "sysIcusIInheritIdIidI4088",
        ] {
            assert!(
                row.get(field).is_none(),
                "{field} 只能走 Bridge，不能进 contract/add：{row}"
            );
        }
    }
    // 业务类型/积分仍随 add 报文提交；赠送标记 IsGift 不再上传。
    assert_eq!(rows[0]["sysIcusIInheritIdIidI4102"], "正常");
    assert_eq!(rows[1]["sysIcusIInheritIdIidI4102"], "赠送");
    assert!(rows[0].get("IsGift").is_none(), "{}", rows[0]);
    assert!(rows[1].get("IsGift").is_none(), "{}", rows[1]);
    assert_eq!(rows[0]["Points"], 3);

    // Bridge 补写请求：按合同详情行 Id 匹配快照行后，五列仍全部有值。
    let detail = json!({"contractlist": [
        {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2},
        {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 3}
    ]});
    let settings = catalog.contract_write_settings().expect("已配置合同写入");
    let updates = settings.detail_row_updates_for_test(&detail, &snapshot);
    assert_eq!(updates.len(), 2);
    // 2 件、行运费 300 分、行返利 100 分：单件 150/50，合计按快照写全。
    assert_eq!(updates[0].fields["sysIcusIInheritIdIidI4090"], "1.50");
    assert_eq!(updates[0].fields["sysIcusIInheritIdIidI4091"], "3.00");
    assert_eq!(updates[0].fields["sysIcusIInheritIdIidI4092"], "0.50");
    assert_eq!(updates[0].fields["sysIcusIInheritIdIidI4093"], "1.00");
    assert_eq!(
        updates[0].fields["sysIcusIInheritIdIidI4088"],
        "客户承担客户自付"
    );
    // 搭赠行照计运费、不产生返利；3 件 × 300 分单件 = 900 分合计。
    assert_eq!(updates[1].fields["sysIcusIInheritIdIidI4090"], "3.00");
    assert_eq!(updates[1].fields["sysIcusIInheritIdIidI4091"], "9.00");
    // 返利两列映射后每行都写：赠品行无返利，补 0.00 而不是缺键。
    assert_eq!(updates[1].fields["sysIcusIInheritIdIidI4092"], "0.00");
    assert_eq!(updates[1].fields["sysIcusIInheritIdIidI4093"], "0.00");
}

/// 未配置合同明细映射时，预览整体标记为未配置，全部为 null。
#[tokio::test]
async fn quote_contract_detail_reports_unconfigured_mapping() {
    let (router, cookie) = two_product_router().await;
    let quote = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [{"product_id": 1, "quantity": 1, "unit_id": 368}]
        })),
        Some(&cookie),
    )
    .await;
    assert_eq!(quote.status(), StatusCode::OK);
    let quote: Value =
        serde_json::from_slice(&quote.into_body().collect().await.unwrap().to_bytes()).unwrap();
    let detail = &quote["lines"][0]["contract_detail"];
    assert_eq!(detail["configured"], false, "{detail}");
    assert!(detail["business_type"].is_null(), "{detail}");
    assert!(detail.get("gift_flag").is_none(), "{detail}");
    assert!(detail["rebate_unit_cents"].is_null(), "{detail}");
}

/// 手工赠送（`rule_source == "manual"`）与规则搭赠在合同摘要和明细 Intro 中分开表达，
/// 两类明细的 4102 业务类型都仍是「赠送」。
#[test]
fn contract_payload_separates_manual_gift_from_rule_gift() {
    let catalog = catalog::with_contract_write(
        catalog::test_catalog(|_, _| Ok((StatusCode::OK, json!({})))),
        json!({"business_type": "sysIcusIInheritIdIidI4102"}),
    );
    let order = Order {
        return_revision: 0,
        id: "gift-origin".into(),
        number: "SO-GIFT-ORIGIN".into(),
        customer_id: 1,
        state: "approved".into(),
        created_at: "2026-12-01T00:00:00+08:00".into(),
        approved_at: None,
        snapshot: String::new(),
        total_cents: 0,
        remark: String::new(),
        zhibang_number: None,
        zhibang_id: None,
        contract_submitted: false,
        created_by: None,
        source: "manual".into(),
    };
    let payload = |lines: Value| {
        let snapshot: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "",
            "rebate_bps": 0, "total_cents": 0, "lines": lines
        }))
        .unwrap();
        let (contract, count, summary) = contract_payload(&catalog, &order, &snapshot);
        (contract, count, summary)
    };
    let manual_gift = json!({
        "product_id": 2, "code": "G-MANUAL", "name": "手工赠品", "unit": "箱",
        "quantity": 1, "price_cents": 0, "gift": true, "rule_source": "manual",
        "policy": "0 元搭赠", "source_product_id": 1, "note": "客户要求印字"
    });
    let rule_gift = json!({
        "product_id": 3, "code": "G-RULE", "name": "规则赠品", "unit": "箱",
        "quantity": 2, "price_cents": 0, "gift": true, "rule_source": "rule:1",
        "policy": "满10箱赠2箱", "source_product_id": 1, "note": "按活动装袋"
    });
    let sale = json!({
        "product_id": 1, "code": "SALE", "name": "销售商品", "unit": "箱",
        "quantity": 10, "price_cents": 1000, "gift": false,
        "note": "搭赠品需单独装袋"
    });

    let (both, count, summary) = payload(json!([sale, manual_gift, rule_gift]));
    assert_eq!(count, 2);
    assert_eq!(summary, "手工赠送 1 行，搭赠 1 行，数量及政策见赠品明细");
    let rows = both["contractList"].as_array().expect("报文明细必须是数组");
    assert_eq!(rows.len(), 3);
    assert_eq!(rows[1]["Intro"], "手工赠送｜0 元搭赠；客户要求印字");
    assert_eq!(rows[2]["Intro"], "搭赠｜满10箱赠2箱；按活动装袋");
    assert_eq!(rows[1]["sysIcusIInheritIdIidI4102"], "赠送");
    assert_eq!(rows[2]["sysIcusIInheritIdIidI4102"], "赠送");
    assert_eq!(rows[0]["sysIcusIInheritIdIidI4102"], "正常");
    // 非赠品行只取备注，不走来源前缀逻辑（备注以来源词开头也原样保留）。
    assert_eq!(rows[0]["Intro"], "搭赠品需单独装袋");

    let (manual_only, count, summary) = payload(json!([{
        "product_id": 2, "code": "G-MANUAL", "name": "手工赠品", "unit": "箱",
        "quantity": 3, "price_cents": 0, "gift": true, "rule_source": "manual",
        "note": "加急"
    }]));
    assert_eq!(count, 1);
    assert_eq!(summary, "手工赠送 1 行，数量及政策见赠品明细");
    assert_eq!(manual_only["contractList"][0]["Intro"], "手工赠送；加急");
    assert!(!manual_only.to_string().contains("0 元搭赠"));
    assert_eq!(
        manual_only["contractList"][0]["sysIcusIInheritIdIidI4102"],
        "赠送"
    );

    let (rule_only, count, summary) = payload(json!([rule_gift]));
    assert_eq!(count, 1);
    assert_eq!(summary, "搭赠 1 行，数量及政策见赠品明细");
    assert_eq!(
        rule_only["contractList"][0]["Intro"],
        "搭赠｜满10箱赠2箱；按活动装袋"
    );
    assert_eq!(
        rule_only["contractList"][0]["sysIcusIInheritIdIidI4102"],
        "赠送"
    );

    // 生产实际形态（calculate 生成的规则赠品行）：note 已经是「搭赠｜政策」，
    // 合同 Intro 不能把它再拼一遍。
    let (rule_real, _, _) = payload(json!([{
        "product_id": 3, "code": "G-RULE", "name": "规则赠品", "unit": "箱",
        "quantity": 2, "price_cents": 0, "gift": true, "rule_source": "customer_product",
        "policy": "满10箱赠2箱", "source_product_id": 1, "note": "搭赠｜满10箱赠2箱"
    }]));
    assert_eq!(rule_real["contractList"][0]["Intro"], "搭赠｜满10箱赠2箱");
    let (rule_real_note, _, _) = payload(json!([{
        "product_id": 3, "code": "G-RULE", "name": "规则赠品", "unit": "箱",
        "quantity": 2, "price_cents": 0, "gift": true, "rule_source": "customer_product",
        "policy": "满10箱赠2箱", "source_product_id": 1,
        "note": "搭赠｜满10箱赠2箱；按活动装袋"
    }]));
    assert_eq!(
        rule_real_note["contractList"][0]["Intro"],
        "搭赠｜满10箱赠2箱；按活动装袋"
    );

    let (none, count, summary) = payload(json!([]));
    assert_eq!(count, 0);
    assert_eq!(summary, "无搭赠");
    assert!(none["contractList"].as_array().unwrap().is_empty());
}

/// 规则搭赠行/手工赠送行的合同 Intro：来源前缀与政策只出现一次。
///
/// 回归 PR #47 生产验证发现的问题：规则搭赠行的快照 note 固定是
/// 「搭赠｜<政策>」，旧实现把它整段追加在「搭赠｜<政策>」后面，落库成
/// 「搭赠｜X；搭赠｜X」。
#[test]
fn gift_intro_keeps_source_prefix_once() {
    // 生产实际形态：note 已带「搭赠｜政策」。
    assert_eq!(
        gift_intro("搭赠", Some("满5箱赠1箱"), "搭赠｜满5箱赠1箱"),
        "搭赠｜满5箱赠1箱"
    );
    // 前缀 + 政策 + 真实备注：前缀不重复，备注保留。
    assert_eq!(
        gift_intro("搭赠", Some("满5箱赠1箱"), "搭赠｜满5箱赠1箱；按活动装袋"),
        "搭赠｜满5箱赠1箱；按活动装袋"
    );
    // note 恰好等于前缀：不重复追加。
    assert_eq!(gift_intro("搭赠", None, "搭赠"), "搭赠");
    // 行上没政策、备注里自带政策：沿用备注的政策，只写一次。
    assert_eq!(
        gift_intro("搭赠", None, "搭赠｜满5箱赠1箱"),
        "搭赠｜满5箱赠1箱"
    );
    // 手工赠送：备注自带「手工赠送｜政策」时不重复前缀。
    assert_eq!(
        gift_intro("手工赠送", None, "手工赠送｜0 元搭赠"),
        "手工赠送｜0 元搭赠"
    );
    // 手工赠送：行上有政策、备注只带前缀和真实备注。
    assert_eq!(
        gift_intro("手工赠送", Some("0 元搭赠"), "手工赠送；客户要求印字"),
        "手工赠送｜0 元搭赠；客户要求印字"
    );
    // 手工赠送：备注就是前缀本身。
    assert_eq!(gift_intro("手工赠送", None, "手工赠送"), "手工赠送");
    // 普通备注照旧以「；」追加；备注里的政策与行上不一致时保留原文。
    assert_eq!(
        gift_intro("手工赠送", None, "客户要求印字"),
        "手工赠送；客户要求印字"
    );
    assert_eq!(
        gift_intro("搭赠", Some("满5箱赠1箱"), "搭赠｜旧政策；按活动装袋"),
        "搭赠｜满5箱赠1箱；旧政策；按活动装袋"
    );

    // 复审 P2-1：只是以来源词开头的普通备注不能被当作标记剥掉。
    assert_eq!(
        gift_intro("搭赠", Some("满5箱赠1箱"), "搭赠品需单独装袋"),
        "搭赠｜满5箱赠1箱；搭赠品需单独装袋"
    );
    assert_eq!(
        gift_intro("搭赠", Some("满5箱赠1箱"), "搭赠费另计"),
        "搭赠｜满5箱赠1箱；搭赠费另计"
    );
    assert_eq!(
        gift_intro("手工赠送", None, "手工赠送品不退换"),
        "手工赠送；手工赠送品不退换"
    );
    // 复审 P2-2：政策自身带中文分号时按完整政策匹配，不重复也不截断。
    assert_eq!(
        gift_intro("搭赠", Some("满5赠1；仅限本月"), "搭赠｜满5赠1；仅限本月"),
        "搭赠｜满5赠1；仅限本月"
    );
    assert_eq!(
        gift_intro(
            "搭赠",
            Some("满5赠1；仅限本月"),
            "搭赠｜满5赠1；仅限本月；按活动装袋"
        ),
        "搭赠｜满5赠1；仅限本月；按活动装袋"
    );
    // 行上政策是另一条政策的前缀时不能误匹配（边界必须是「；」或结束）。
    assert_eq!(
        gift_intro("搭赠", Some("满5赠1"), "搭赠｜满5赠10；按活动装袋"),
        "搭赠｜满5赠1；满5赠10；按活动装袋"
    );
}

/// `contract_detail` 是派生视图：回传的旧期望快照要忽略它，
/// 未填充的行也不把它写进落库快照（否则快照比较会误判改动）。
#[test]
fn contract_detail_is_derived_and_never_part_of_the_stored_snapshot() {
    let line: Line = serde_json::from_value(json!({
        "product_id": 1, "code": "P1", "name": "商品", "unit": "件",
        "quantity": 1, "price_cents": 100, "gift": false,
        "contract_detail": {"configured": true, "business_type": "正常"}
    }))
    .expect("旧快照应可回读");
    assert!(line.contract_detail.is_none(), "回读快照时必须丢弃派生预览");
    let stored = serde_json::to_value(&line).unwrap();
    assert!(
        stored.get("contract_detail").is_none(),
        "未填充的行不写入快照：{stored}"
    );
}

/// 三轮复核 P2-2：Bridge 补写后详情回读失败（503 上游错误）时，非拆分单保持
/// github/main 既有错误传播（原样返回上游错误、不关联、保留 submitted_payload），
/// 不降级 200；拆分单返回含原单号核查指引的可读 409 且不关联。
#[tokio::test]
async fn detail_reread_failure_non_split_propagates_and_split_conflicts() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    static DETAIL_CALLS: AtomicUsize = AtomicUsize::new(0);
    static BRIDGE_CALLS: AtomicUsize = AtomicUsize::new(0);
    DETAIL_CALLS.store(0, Ordering::SeqCst);
    BRIDGE_CALLS.store(0, Ordering::SeqCst);
    fn transport(path: &str, data: Value) -> Result<(StatusCode, Value)> {
        if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
            // GET 通道把查询并进路径；测试桩直接返回选项信封。
            return Ok((StatusCode::OK, business_type_options_response()));
        }
        if path.ends_with("/contract/billlist.asp") {
            let number = data["datas"][0]["val"].as_str().unwrap_or("").to_owned();
            let ord: i64 = if number.contains("SPLIT") { 43 } else { 42 };
            return Ok((
                StatusCode::OK,
                json!({"header":{"status":0},"source":{"table":{
                    "cols":[{"id":"htbh"},{"id":"CompanyName"},{"id":"ord"}],
                    "rows":[[number, "测试客户", ord]],
                    "page":{"total":1}
                }}}),
            ));
        }
        if path.ends_with("/sales/contract/detail") {
            let ord = data["ord"].as_i64().unwrap_or(0);
            let split = ord == 43;
            let n = DETAIL_CALLS.fetch_add(1, Ordering::SeqCst);
            // 每单第 2 次详情回读（Bridge 补写后）失败：上游 502/503 原样错误。
            if n % 2 == 1 {
                return Err(Error(StatusCode::BAD_GATEWAY, "智邦返回 HTTP 错误".into()));
            }
            let mut rows = vec![json!({
                "Id": 41, "Order1": "SKU-A", "UnitName": "箱", "num1": "1.000000000000",
                "priceAfterTax": "1200.000000000000", "Title": "测试商品",
                "InvoiceType": "自定义单据票种", "taxRate": "13.000000000000", "isTax": "是",
                "Intro": "", "concessions": "0.000000000000"
            })];
            if split {
                for (id, bt) in [(42, "赠送"), (43, "促销")] {
                    rows.push(json!({
                        "Id": id, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
                        "priceAfterTax": "0.000000000000", "Title": "赠品商品",
                        "InvoiceType": "自定义单据票种", "taxRate": "13.000000000000", "isTax": "是",
                        "Intro": "搭赠｜买10送2", "concessions": "0.000000000000",
                        "sysIcusIInheritIdIidI4102": bt,
                        "sysIcusIInheritIdIidI4089": "买10送2"
                    }));
                }
            }
            let number = if split {
                "SO-SPLIT-503"
            } else {
                "SO-PLAIN-503"
            };
            return Ok((
                StatusCode::OK,
                json!({"Code":200,"Data":{
                    "Htid": number, "CompanyName": "测试客户", "Money1": 1200.0, "InvoiceMode": 2,
                    "!B__SysCusmf_0_11001_9001_0": 0.0,
                    "!B__SysCusmf_0_11001_9002_0": if split { "搭赠 2 行，数量及政策见赠品明细" } else { "无搭赠" },
                    "contractlist": rows
                }}),
            ));
        }
        if path.contains("/detail-fields") {
            BRIDGE_CALLS.fetch_add(1, Ordering::SeqCst);
            return Ok((
                StatusCode::OK,
                json!({"ok":true,"report":{"saved":true,"notes":[]}}),
            ));
        }
        if path.ends_with("/login") {
            return Ok((
                StatusCode::OK,
                json!({"header":{"status":0,"session":"tok"}}),
            ));
        }
        Ok((StatusCode::OK, json!({"Code":200,"header":{"status":0}})))
    }
    let catalog = catalog::with_contract_write(
        catalog::test_catalog(transport),
        json!({
            "business_type": "sysIcusIInheritIdIidI4102",
            "rebate_unit": "sysIcusIInheritIdIidI4092",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "discount_policy": "sysIcusIInheritIdIidI4089"
        }),
    );
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db: db.clone(),
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let identity = Identity {
        username: "owner".into(),
        token: Some("owner-token".into()),
        admin: true,
        review_finance: false,
        access: Default::default(),
    };
    let make_order = |split: bool| -> (String, Snapshot) {
        let mut lines = vec![json!({
            "product_id": 1, "code": "SKU-A", "name": "测试商品", "unit": "箱",
            "quantity": 1, "price_cents": 120000, "gift": false,
            "business_type": "正常", "business_type_verified": "正常"
        })];
        if split {
            for bt in ["赠送", "促销"] {
                lines.push(json!({
                    "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
                    "quantity": 1, "price_cents": 0, "gift": true,
                    "line_origin": "rule_gift", "business_type": bt,
                    "business_type_verified": bt,
                    "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1
                }));
            }
        }
        let snapshot: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "",
            "rebate_bps": 0, "total_cents": 120000,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13, "date": "2026-12-01"},
            "lines": lines
        })).unwrap();
        (
            if split {
                "SO-SPLIT-503".into()
            } else {
                "SO-PLAIN-503".into()
            },
            snapshot,
        )
    };
    for split in [false, true] {
        let (number, snapshot) = make_order(split);
        let id = number.to_lowercase();
        sqlx::query(
            "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,request_body,created_by)
             VALUES(?,?,1,'pending','2026-12-01T00:00:00+08:00',?,120000,'{}','owner')",
        )
        .bind(&id).bind(&number).bind(serde_json::to_string(&snapshot).unwrap())
        .execute(&db).await.unwrap();
        // 预置 submitted_payload：走回查命中路径，不触发 add；payload 由生产组装生成，
        // 保证 verify 与详情逐字一致。
        let order = Order {
            return_revision: 0,
            id: id.clone(),
            number: number.clone(),
            customer_id: 1,
            state: "pending".into(),
            created_at: "2026-12-01T00:00:00+08:00".into(),
            approved_at: None,
            snapshot: String::new(),
            total_cents: 120000,
            remark: String::new(),
            zhibang_number: None,
            zhibang_id: None,
            contract_submitted: false,
            created_by: Some("owner".into()),
            source: "manual".into(),
        };
        let (mut payload, _, _) = contract_payload(&state.catalog, &order, &snapshot);
        let settings = state.catalog.contract_write_settings().unwrap();
        settings.fill(
            &mut payload,
            chrono::NaiveDate::from_ymd_opt(2026, 12, 1).unwrap(),
            &snapshot.header,
        );
        sqlx::query("INSERT INTO contract_exports(order_id,external_number,submitted_payload) VALUES(?,?,?)")
            .bind(&id).bind(&number).bind(serde_json::to_string(&payload).unwrap())
            .execute(&db).await.unwrap();
        let result =
            contract_write::approve_and_submit(identity.clone(), state.clone(), id.clone(), 0)
                .await;
        let error = match result {
            Ok(_) => panic!("补写后回读失败不得返回 200"),
            Err(error) => error,
        };
        if split {
            assert_eq!(error.0, StatusCode::CONFLICT, "{}", error.1);
            assert!(error.1.contains("按原订单号在智邦核查"), "{}", error.1);
            assert!(error.1.contains("智邦返回 HTTP 错误"), "{}", error.1);
        } else {
            assert_eq!(
                error.0,
                StatusCode::BAD_GATEWAY,
                "非拆分单应原样传播上游错误：{} {:?}",
                error.1,
                error.0
            );
            assert!(error.1.contains("智邦返回 HTTP 错误"), "{}", error.1);
        }
        // 不本地关联、保留 submitted_payload。
        let row: (Option<String>, Option<String>, Option<String>) = sqlx::query_as(
            "SELECT submitted_payload, zhibang_number, zhibang_id FROM contract_exports WHERE order_id=?",
        ).bind(&id).fetch_one(&db).await.unwrap();
        assert!(row.0.is_some(), "submitted_payload 应保留");
        assert_eq!(row.1, None, "不得写入本地合同号关联");
        assert_eq!(row.2, None, "不得写入本地合同 ID 关联");
        let state_row: String = sqlx::query_scalar("SELECT state FROM orders WHERE id=?")
            .bind(&id)
            .fetch_one(&db)
            .await
            .unwrap();
        assert_eq!(state_row, "pending", "不得变为已审核关联状态");
    }
    assert_eq!(
        BRIDGE_CALLS.load(Ordering::SeqCst),
        2,
        "两单均应实际发出一次 Bridge 补写"
    );
}

async fn two_product_router() -> (Router, String) {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let token = state.auth.issue(identity).await;
    let router = app(state, PathBuf::from("web/dist"));
    (router, format!("sales_session={token}"))
}

/// 0 元即赠送：一行合法 + 一行零价时返回 200，零价行自动按赠品处理，
/// 不再产生 line_errors，也不计入成交金额。
#[tokio::test]
async fn manual_zero_price_normal_line_is_rejected() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items.truncate(1);
    input.manual_terms = Some(manual_terms::Terms {
        reason: "成交价 0 不应再按赠送处理".into(),
        prices: vec![manual_terms::Price {
            product_id: 1,
            price_cents: 0,
            row_key: None,
        }],
        gifts: Vec::new(),
    });
    let error = match calculate(&state, &identity, &input, catalog::CatalogRead::Cached).await {
        Ok(_) => panic!("0 元正常行必须返回 400"),
        Err(error) => error,
    };
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert!(error.1.contains("成交价需大于 0"), "{}", error.1);
}

#[tokio::test]
async fn normal_item_with_gift_business_type_is_treated_as_gift() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items.truncate(1);
    input.items[0].business_type = Some("赠送".into());
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("业务类型赠送应按赠品处理：{}", error.1));
    assert_eq!(snapshot.lines.len(), 1);
    let line = &snapshot.lines[0];
    assert!(line.gift);
    assert_eq!(line.price_cents, 0);
    assert_eq!(line.business_type.as_deref(), Some("赠送"));
    assert_eq!(snapshot.total_cents, 0);
}

/// 同一商品允许任意多行：正常 + 促销两行分别计价，4102 各按自身业务类型。
#[tokio::test]
async fn same_product_normal_and_promotion_lines_are_allowed() {
    let catalog = catalog::with_contract_write(
        two_product_unit_catalog(),
        json!({"business_type": "sysIcusIInheritIdIidI4102"}),
    );
    let (state, identity) = two_product_state(catalog).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items.truncate(1);
    input.items[0].business_type = Some("正常".into());
    input.items.push(Item {
        product_id: 1,
        quantity: 1,
        unit_id: Some(368),
        business_type: Some("促销".into()),
        row_key: Some("promotion".into()),
        ..Default::default()
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("同商品正常 + 促销应允许");
    assert_eq!(snapshot.lines.len(), 2);
    assert!(
        snapshot.line_errors.is_empty(),
        "{:?}",
        snapshot.line_errors
    );
    assert_eq!(
        snapshot
            .lines
            .iter()
            .map(|line| line.business_type.as_deref())
            .collect::<Vec<_>>(),
        vec![Some("正常"), Some("促销")]
    );
    assert_eq!(snapshot.lines[0].price_cents, 15_000);
    assert_eq!(snapshot.lines[1].price_cents, 15_000);
    assert_eq!(snapshot.total_cents, 45_000);

    let order = Order {
        return_revision: 0,
        id: "same-product-normal-promotion".into(),
        number: "SO-SAME-PRODUCT".into(),
        customer_id: 7,
        state: "approved".into(),
        created_at: "2026-12-09T10:00:00+08:00".into(),
        approved_at: None,
        snapshot: String::new(),
        total_cents: snapshot.total_cents,
        remark: String::new(),
        zhibang_number: None,
        zhibang_id: None,
        contract_submitted: false,
        created_by: None,
        source: "manual".into(),
    };
    let (contract, gift_count, gift_summary) = contract_payload(&state.catalog, &order, &snapshot);
    assert_eq!(gift_count, 0);
    assert_eq!(gift_summary, "无搭赠");
    let rows = contract["contractList"].as_array().expect("合同明细");
    assert_eq!(rows.len(), 2);
    assert_eq!(rows[0]["sysIcusIInheritIdIidI4102"], "正常");
    assert_eq!(rows[1]["sysIcusIInheritIdIidI4102"], "促销");
    assert_eq!(rows[0]["Num"], 2);
    assert_eq!(rows[1]["Num"], 1);
    assert_eq!(rows[0]["Price"], 150.0);
    assert_eq!(rows[1]["Price"], 150.0);

    // HTTP 入口同样接受同商品多行：quote 与 create 都成功，快照保留两行业务类型。
    let token = state.auth.issue(identity).await;
    let router = app(state, PathBuf::from("web/dist"));
    let cookie = format!("sales_session={token}");
    let payload = serde_json::to_value(&input).unwrap();
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(payload.clone()), Some(&cookie)).await,
    )
    .await;
    assert_eq!(quote["lines"].as_array().unwrap().len(), 2, "{quote}");
    assert_eq!(quote["total_cents"], 45_000);
    let mut create = payload;
    create["expected"] = quote.clone();
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let saved = &created["snapshot"];
    assert_eq!(
        saved["lines"]
            .as_array()
            .unwrap()
            .iter()
            .map(|line| line["business_type"].as_str().unwrap())
            .collect::<Vec<_>>(),
        vec!["正常", "促销"]
    );
    assert_eq!(saved["total_cents"], 45_000);
}

/// A 正常销售 + A 手工搭赠可以并存：一条计金额与返利，一条 0 元赠品。
#[tokio::test]
async fn same_product_sale_and_manual_gift_can_coexist() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items.truncate(1);
    input.items[0].business_type = Some("正常".into());
    input.manual_terms = Some(manual_terms::Terms {
        reason: "同商品再加一条搭赠".into(),
        prices: Vec::new(),
        gifts: vec![manual_terms::Gift {
            product_id: 1,
            quantity: 1,
            source_product_id: None,
            business_type: Some("赠送".into()),
            ..Default::default()
        }],
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    assert!(
        snapshot.line_errors.is_empty(),
        "{:?}",
        snapshot.line_errors
    );
    assert_eq!(snapshot.lines.len(), 2);
    let sale = snapshot.lines.iter().find(|line| !line.gift).unwrap();
    let gift = snapshot.lines.iter().find(|line| line.gift).unwrap();
    assert_eq!(sale.product_id, 1);
    assert_eq!(sale.business_type.as_deref(), Some("正常"));
    assert_eq!(gift.product_id, 1);
    assert_eq!(gift.price_cents, 0);
    assert_eq!(gift.business_type.as_deref(), Some("赠送"));
    assert_eq!(snapshot.total_cents, 30000);
}

/// 复审场景①：同商品正常行 + items 赠品行 + 手工调价 8000 分。
/// 赠品留在 items，正常行的 price 覆盖必须保留，复制后应收不变。
#[tokio::test]
async fn same_product_sale_and_item_gift_keep_manual_price_on_restore() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items[1].product_id = 1;
    input.items[1].quantity = 1;
    input.items[1].business_type = Some("赠送".into());
    input.items[0].business_type = Some("正常".into());
    input.items[0].row_key = Some("sale-row".into());
    input.items[1].row_key = Some("gift-row".into());
    input.manual_terms = Some(manual_terms::Terms {
        reason: "同商品正常行调价".into(),
        prices: vec![manual_terms::Price {
            product_id: 1,
            price_cents: 8000,
            row_key: None,
        }],
        gifts: Vec::new(),
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    assert!(
        snapshot.line_errors.is_empty(),
        "{:?}",
        snapshot.line_errors
    );
    assert_eq!(snapshot.lines.len(), 2);
    assert_eq!(snapshot.total_cents, 16000);
    let sale = snapshot.lines.iter().find(|line| !line.gift).unwrap();
    assert_eq!(sale.row_key.as_deref(), Some("sale-row"));
    assert_eq!(sale.price_cents, 8000);
    let gift = snapshot.lines.iter().find(|line| line.gift).unwrap();
    assert_eq!(gift.row_key.as_deref(), Some("gift-row"));
    assert_eq!(gift.price_cents, 0);
    // 正常行仍在 items，调价不能因同商品赠品行被删。
    let terms = snapshot.manual_terms.as_ref().expect("manual_terms 应保留");
    assert_eq!(terms.prices.len(), 1);
    assert_eq!(terms.prices[0].price_cents, 8000);
    assert!(terms.gifts.is_empty());

    let restored = OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: input.customer_id,
        order_number: None,
        header: input.header.clone(),
        items: input.items.clone(),
        remark: input.remark.clone(),
        address: input.address.clone(),
        delivery_method: input.delivery_method,
        freight_mode: input.freight_mode.clone(),
        logistics_company: None,
        draft: None,
        manual_terms: snapshot.manual_terms.clone(),
        expected: None,
    };
    let again = calculate(&state, &identity, &restored, catalog::CatalogRead::Cached)
        .await
        .expect("复制恢复后应能再次试算");
    assert_eq!(again.total_cents, 16000);
    assert_eq!(again.lines.len(), 2);
    assert_eq!(
        again
            .lines
            .iter()
            .find(|line| !line.gift)
            .unwrap()
            .price_cents,
        8000
    );
}

/// 复审 P1：同一商品两条正常行各自手改价，价格必须按 row_key 独立落到各行，
/// 不能被同商品另一行的调价覆盖。
#[tokio::test]
async fn same_product_lines_keep_independent_row_prices() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([None, None]);
    input.items[0].product_id = 1;
    input.items[0].row_key = Some("row-a".into());
    input.items[1].product_id = 1;
    input.items[1].row_key = Some("row-b".into());
    input.manual_terms = Some(manual_terms::Terms {
        reason: "同商品两行分别议价".into(),
        prices: vec![
            manual_terms::Price {
                product_id: 1,
                price_cents: 10000,
                row_key: Some("row-a".into()),
            },
            manual_terms::Price {
                product_id: 1,
                price_cents: 8000,
                row_key: Some("row-b".into()),
            },
        ],
        gifts: Vec::new(),
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("{}", error.1));
    let price = |key: &str| {
        snapshot
            .lines
            .iter()
            .find(|line| line.row_key.as_deref() == Some(key))
            .unwrap_or_else(|| panic!("缺少 {key} 行"))
            .price_cents
    };
    assert_eq!(price("row-a"), 10000);
    assert_eq!(price("row-b"), 8000);
    // 数量分别为 2 和 1：两行各按自己的调价计金额。
    assert_eq!(snapshot.total_cents, 28000);
    assert_eq!(snapshot.manual_terms.as_ref().unwrap().prices.len(), 2);
}

/// 复审 P1 兼容：旧快照只有 product_id 的调价仍可读，但只落到第一条同商品行，
/// 不能像过去那样把价格扩散到同商品的每一条明细行。
#[tokio::test]
async fn legacy_product_price_applies_to_first_same_product_line_only() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([None, None]);
    input.items[0].product_id = 1;
    input.items[0].row_key = Some("row-a".into());
    input.items[1].product_id = 1;
    input.items[1].row_key = Some("row-b".into());
    input.manual_terms = Some(manual_terms::Terms {
        reason: "旧快照商品级调价".into(),
        prices: vec![manual_terms::Price {
            product_id: 1,
            price_cents: 9000,
            row_key: None,
        }],
        gifts: Vec::new(),
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("{}", error.1));
    assert_eq!(snapshot.lines.len(), 2);
    assert_eq!(snapshot.lines[0].price_cents, 9000);
    // 第二条同商品行保留默认单位档案价 2.6 元。
    assert_eq!(snapshot.lines[1].price_cents, 260);
    assert_eq!(snapshot.total_cents, 18260);
}

/// 复审场景②：同商品已有旧手工赠品 3 箱 + 新的 items 赠品行 2 箱（手填运费 125）。
/// 两条赠品各自保留数量与运费归属，不按 product_id 合并。
#[tokio::test]
async fn existing_manual_gift_and_item_gift_stay_independent() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items[0].quantity = 3;
    input.items[0].business_type = Some("赠送".into());
    input.items[0].row_key = Some("gift-row".into());
    input.items[0].freight_unit_cents = Some(ManualCents::Int(125));
    input.items[0].note = "新赠送行".into();
    input.items[1].row_key = Some("sale-row".into());
    input.manual_terms = Some(manual_terms::Terms {
        reason: "旧手工赠品".into(),
        prices: Vec::new(),
        gifts: vec![manual_terms::Gift {
            product_id: 1,
            quantity: 3,
            source_product_id: None,
            business_type: Some("赠送".into()),
            ..Default::default()
        }],
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    assert!(
        snapshot.line_errors.is_empty(),
        "{:?}",
        snapshot.line_errors
    );
    assert_eq!(snapshot.lines.len(), 3);
    let item_gift = snapshot
        .lines
        .iter()
        .find(|line| line.gift && line.row_key.as_deref() == Some("gift-row"))
        .expect("items 赠品行");
    assert_eq!(item_gift.quantity, 3);
    assert_eq!(item_gift.freight_unit_cents, Some(125));
    assert_eq!(item_gift.freight_cents, 375);
    assert_eq!(item_gift.note, "新赠送行");
    // 新 items 赠品也归为人工来源，旧手工赠品不能通过 rule_source 单独区分，按 row_key 定位。
    assert_eq!(item_gift.rule_source.as_deref(), Some("manual"));
    let manual_gift = snapshot
        .lines
        .iter()
        .find(|line| {
            line.gift
                && line.rule_source.as_deref() == Some("manual")
                && line.row_key.as_deref() == Some("legacy-gift-0")
        })
        .expect("旧手工赠品已展开成 items 行");
    assert_eq!(manual_gift.quantity, 3);
    assert_eq!(manual_gift.freight_unit_cents, None);
    assert_eq!(manual_gift.freight_cents, 0);
    assert_eq!(manual_gift.line_origin.as_deref(), Some("items"));
    // 新快照只保留 items；旧 gifts 已单向迁移并清空。
    assert!(snapshot.manual_terms.is_none());

    let mut restored = input.clone();
    restored.request_id = Uuid::new_v4();
    let again = calculate(&state, &identity, &restored, catalog::CatalogRead::Cached)
        .await
        .expect("重复提交旧请求应保持幂等");
    assert_eq!(again.lines.len(), 3);
    assert_eq!(
        again
            .lines
            .iter()
            .filter(|line| line.gift)
            .map(|line| (line.quantity, line.freight_cents))
            .collect::<Vec<_>>(),
        vec![(3, 375), (3, 0)]
    );
}

/// 复审场景③：全单赠送时 items 仍有赠品行，复制/退回重提不会变成空 items。
/// 缺省 row_key 按行序补 `item-<index>`，并避让显式 key；空白 key 视为缺省。
#[tokio::test]
async fn missing_row_keys_are_backfilled_uniquely_and_avoid_explicit_keys() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items[0].row_key = Some("item-1".into());
    input.items[1].row_key = Some("  ".into());
    input.items.push(Item {
        product_id: 1,
        quantity: 1,
        unit_id: Some(368),
        row_key: None,
        business_type: Some("赠送".into()),
        ..Default::default()
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("缺省 key 应自动补齐");
    let keys: Vec<_> = snapshot
        .lines
        .iter()
        .map(|line| line.row_key.as_deref().unwrap())
        .collect();
    assert_eq!(keys, vec!["item-1", "item-1_", "item-2"]);
}

#[tokio::test]
async fn duplicate_explicit_row_keys_are_rejected() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items[0].row_key = Some("same".into());
    input.items[1].row_key = Some("same".into());
    let error = match calculate(&state, &identity, &input, catalog::CatalogRead::Cached).await {
        Ok(_) => panic!("重复显式 key 应拒绝"),
        Err(error) => error,
    };
    assert!(error.1.contains("明细行标识无效或重复"), "{}", error.1);
}

/// 旧 manual_terms.gifts 只展开一次；同一请求重复试算结果一致。
#[tokio::test]
async fn legacy_gifts_expand_once_and_stay_idempotent() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items.truncate(1);
    input.manual_terms = Some(manual_terms::Terms {
        reason: "旧手工赠品".into(),
        prices: Vec::new(),
        gifts: vec![manual_terms::Gift {
            product_id: 2,
            quantity: 1,
            source_product_id: Some(1),
            business_type: Some("赠送".into()),
            unit_id: Some(368),
            note: "旧赠品备注".into(),
            ..Default::default()
        }],
    });
    let first = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("旧 gifts 应展开");
    let second = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("重复试算应幂等");
    for snapshot in [&first, &second] {
        assert_eq!(snapshot.lines.len(), 2);
        assert!(snapshot.manual_terms.is_none());
        let gift = snapshot.lines.iter().find(|line| line.gift).unwrap();
        assert_eq!(gift.row_key.as_deref(), Some("legacy-gift-0"));
        assert_eq!(gift.quantity, 1);
        assert_eq!(gift.note, "旧赠品备注");
        assert_eq!(gift.rule_source.as_deref(), Some("manual"));
    }
}

/// 同一商品允许任意多条正常行和赠品行，业务类型各行独立。
#[tokio::test]
async fn same_product_allows_multiple_normal_and_gift_lines() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items = vec![
        Item {
            product_id: 1,
            quantity: 1,
            unit_id: Some(368),
            row_key: Some("sale".into()),
            ..Default::default()
        },
        Item {
            product_id: 1,
            quantity: 2,
            unit_id: Some(368),
            row_key: Some("gift-a".into()),
            business_type: Some("赠送".into()),
            ..Default::default()
        },
        Item {
            product_id: 1,
            quantity: 3,
            unit_id: Some(368),
            row_key: Some("gift-b".into()),
            business_type: Some("赠送".into()),
            ..Default::default()
        },
    ];
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("同商品正常 + 两条赠品应允许");
    assert_eq!(snapshot.lines.len(), 3);
    assert_eq!(
        snapshot
            .lines
            .iter()
            .filter(|line| line.gift)
            .map(|line| line.quantity)
            .collect::<Vec<_>>(),
        vec![2, 3]
    );

    input.items.push(Item {
        product_id: 1,
        quantity: 1,
        unit_id: Some(368),
        row_key: Some("sale-2".into()),
        business_type: Some("促销".into()),
        ..Default::default()
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("同商品多条正常行 + 赠品应允许");
    assert_eq!(snapshot.lines.len(), 4);
    assert!(
        snapshot.line_errors.is_empty(),
        "{:?}",
        snapshot.line_errors
    );
    assert_eq!(snapshot.lines.iter().filter(|line| !line.gift).count(), 2);
    assert_eq!(snapshot.lines.iter().filter(|line| line.gift).count(), 2);
    assert_eq!(snapshot.total_cents, 30_000);
}

/// HTTP 入口同样把旧 gifts 归一化为 items，并返回可复制的 row_key。
#[tokio::test]
async fn quote_over_http_expands_legacy_gifts_into_items() {
    let (router, cookie) = two_product_router().await;
    let response = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [{"product_id": 1, "quantity": 2, "unit_id": 368}],
            "manual_terms": {
                "reason": "旧手工赠品",
                "prices": [],
                "gifts": [{"product_id": 2, "quantity": 1, "unit_id": 368}]
            }
        })),
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::OK);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(body["lines"].as_array().unwrap().len(), 2, "{body}");
    assert_eq!(body["lines"][1]["row_key"], "legacy-gift-0");
    assert_eq!(body["lines"][1]["business_type"], "赠送");
    assert!(body["manual_terms"].is_null(), "{body}");
}

#[tokio::test]
async fn all_gift_order_stays_in_items_and_can_restore() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items.truncate(1);
    input.items[0].business_type = Some("赠送".into());
    input.items[0].row_key = Some("gift-row".into());
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    assert!(
        snapshot.line_errors.is_empty(),
        "{:?}",
        snapshot.line_errors
    );
    assert_eq!(snapshot.lines.len(), 1);
    assert!(snapshot.lines[0].gift);
    assert!(snapshot.manual_terms.is_none());

    // 恢复时 items 里仍有这条赠品行，不是空 items。
    let restored = OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: input.customer_id,
        order_number: None,
        header: input.header.clone(),
        items: input.items.clone(),
        remark: input.remark.clone(),
        address: input.address.clone(),
        delivery_method: input.delivery_method,
        freight_mode: input.freight_mode.clone(),
        logistics_company: None,
        draft: None,
        manual_terms: None,
        expected: None,
    };
    let again = calculate(&state, &identity, &restored, catalog::CatalogRead::Cached)
        .await
        .expect("全单赠送应能恢复试算");
    assert_eq!(again.lines.len(), 1);
    assert!(again.lines[0].gift);
    assert_eq!(again.total_cents, 0);
}

/// 数量非法的行同样降级：合法行照常计价，非法行带行号原因。
#[tokio::test]
async fn quote_degrades_invalid_quantity_line() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items[1].quantity = 0;
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("数量非法应逐行降级：{}", error.1));
    assert_eq!(snapshot.lines.len(), 1);
    assert_eq!(snapshot.lines[0].product_id, 1);
    assert_eq!(snapshot.total_cents, 30000);
    assert_eq!(snapshot.line_errors.len(), 1);
    assert_eq!(snapshot.line_errors[0].index, 1);
    assert_eq!(snapshot.line_errors[0].product_id, 2);
    assert_eq!(snapshot.line_errors[0].code, "quantity_invalid");
}

/// 失效的销售商品（智邦未返回档案）只降级所属行，合法行照常计价。
#[tokio::test]
async fn quote_degrades_missing_sale_product_line() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items[1].product_id = 99999;
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("失效商品应逐行降级：{}", error.1));
    assert_eq!(snapshot.lines.len(), 1);
    assert_eq!(snapshot.lines[0].product_id, 1);
    assert_eq!(snapshot.total_cents, 30000);
    assert_eq!(snapshot.line_errors.len(), 1);
    assert_eq!(snapshot.line_errors[0].index, 1);
    assert_eq!(snapshot.line_errors[0].product_id, 99999);
    assert_eq!(snapshot.line_errors[0].code, "product_missing");
}

/// 失效的自动赠品只降级所属行；该行已因别的原因失败时，不能把整单拖成 400。
#[tokio::test]
async fn quote_skips_gift_product_of_already_failed_line() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    sqlx::query(
        "INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
         VALUES ('all', NULL, 2, 0, ?, 1, 1, 'manual', 'fixture', '2026-12-04T00:00:00+08:00')",
    )
    .bind(r#"[{"buy_quantity":2,"gift_product_id":99999,"gift_quantity":1,"label":"失效赠品"}]"#)
    .execute(&state.db)
    .await
    .unwrap();
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items[1].quantity = 2;
    // 第二行手填运费非法：只应降级这一行，它命中的失效赠品不能触发整单 400。
    input.items[1].freight_unit_cents = Some(ManualCents::Int(-1));
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("失效赠品属于已失败行时不应整单拒绝：{}", error.1));
    assert_eq!(snapshot.lines.len(), 1);
    assert_eq!(snapshot.lines[0].product_id, 1);
    assert_eq!(snapshot.line_errors.len(), 1);
    assert_eq!(snapshot.line_errors[0].index, 1);
    assert_eq!(snapshot.line_errors[0].code, "freight_unit_invalid");
}

/// 合格行命中的自动赠品已下架：降级该行并说明是哪个赠品，不整单 400。
#[tokio::test]
async fn quote_degrades_line_with_missing_gift_product() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    sqlx::query(
        "INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
         VALUES ('all', NULL, 1, 0, ?, 1, 1, 'manual', 'fixture', '2026-12-04T00:00:00+08:00')",
    )
    .bind(r#"[{"buy_quantity":1,"gift_product_id":99999,"gift_quantity":1,"label":"失效赠品"}]"#)
    .execute(&state.db)
    .await
    .unwrap();
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items.truncate(1);
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("失效自动赠品应逐行降级：{}", error.1));
    assert!(snapshot.lines.is_empty());
    assert_eq!(snapshot.line_errors.len(), 1);
    assert_eq!(snapshot.line_errors[0].index, 0);
    assert_eq!(snapshot.line_errors[0].code, "gift_product_missing");
    let message = &snapshot.line_errors[0].message;
    assert!(
        message.contains("99999") && message.contains("赠品"),
        "{message}"
    );
}

/// 手工搭赠的商品已下架：没有所属输入行，给订单级明确说明。
#[tokio::test]
async fn quote_rejects_missing_manual_gift_with_explicit_reason() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.manual_terms = Some(manual_terms::Terms {
        reason: "手工搭赠失效商品".into(),
        prices: Vec::new(),
        gifts: vec![manual_terms::Gift {
            product_id: 99999,
            quantity: 1,
            source_product_id: None,
            business_type: None,
            ..Default::default()
        }],
    });
    let error = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .err()
        .unwrap_or_else(|| panic!("手工赠品失效必须拒绝"));
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert!(
        error.1.message.contains("手工搭赠") && error.1.message.contains("99999"),
        "{}",
        error.1.message
    );
}

/// HTTP 层同样逐行降级：合法行 200 + 价格，失效商品行只出现在 line_errors。
#[tokio::test]
async fn quote_over_http_degrades_missing_product_line() {
    let (router, cookie) = two_product_router().await;
    let response = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [
                {"product_id": 1, "quantity": 2, "unit_id": 368},
                {"product_id": 99999, "quantity": 1}
            ]
        })),
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::OK);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(body["lines"].as_array().unwrap().len(), 1, "{body}");
    assert_eq!(body["lines"][0]["product_id"], 1);
    assert_eq!(body["lines"][0]["price_cents"], 15000);
    assert_eq!(body["line_errors"][0]["index"], 1);
    assert_eq!(body["line_errors"][0]["code"], "product_missing");
}

/// 只与整单有关的错误（整单优惠超过商品金额）仍是 400，不逐行降级。
#[tokio::test]
async fn quote_keeps_order_level_discount_error() {
    let (router, cookie) = two_product_router().await;
    let response = respond_with_cookie(
        &router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {
                "invoice_type": "自定义单据票种", "invoice_tax_rate": 13,
                "discount_mode": "amount", "discount_value": 99999999
            },
            "items": [{"product_id": 1, "quantity": 2, "unit_id": 368}]
        })),
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(body["error"], "整单优惠不可超过商品金额");
    assert!(body.get("line_errors").is_none(), "{body}");
}

/// 提交路径语义不变：存在真正未计价的行（未知单位）时 400 + line_errors，不写订单。
#[tokio::test]
async fn order_submit_still_rejects_unpriced_lines() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let token = state.auth.issue(identity).await;
    let db = state.db.clone();
    let router = app(state, PathBuf::from("web/dist"));
    let response = respond_with_cookie(
        &router,
        "/api/orders",
        Some(json!({
            "request_id": Uuid::new_v4().to_string(),
            "customer_id": 7,
            "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
            "items": [
                {"product_id": 1, "quantity": 2, "unit_id": 368},
                {"product_id": 2, "quantity": 1, "unit_id": 999999}
            ]
        })),
        Some(&format!("sales_session={token}")),
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(body["line_errors"][0]["code"], "unit_unknown");
    assert_eq!(body["line_errors"][0]["index"], 1);
    let orders: i64 = sqlx::query_scalar("SELECT count(*) FROM orders")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(orders, 0);
}

/// 所选单位不在商品销售单位字典里时，同样给出行号与可操作提示（逐行降级）。
#[tokio::test]
async fn unknown_unit_reports_line_index() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let snapshot = calculate(
        &state,
        &identity,
        &two_line_input([Some(368), Some(999)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap_or_else(|error| panic!("未知单位应逐行降级：{}", error.1));
    assert_eq!(snapshot.lines.len(), 1);
    assert_eq!(snapshot.lines[0].product_id, 1);
    assert_eq!(snapshot.line_errors.len(), 1);
    assert_eq!(snapshot.line_errors[0].index, 1);
    assert_eq!(snapshot.line_errors[0].product_id, 2);
    assert_eq!(snapshot.line_errors[0].code, "unit_unknown");
    assert_eq!(
        snapshot.line_errors[0].message,
        "所选单位不在该商品的销售单位中"
    );
}

/// 方案已过期时按档案价成交，并给出与「未覆盖单位」不同的可操作说明。
#[tokio::test]
async fn expired_scheme_falls_back_to_unit_price_with_distinct_note() {
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((
                StatusCode::OK,
                json!({"ok": true, "lookup": {
                    "found": true, "effective_now": false, "price_e4": 1500000,
                    "scheme_title": "乘云帆方案", "unit_name": "件", "unit_id": 368,
                }}),
            ));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((StatusCode::OK, two_product_unit_table()))
    });
    let (state, identity) = two_product_state(catalog).await;
    let input = two_line_input([Some(368), Some(368)]);
    // 只有第一行按单位 368 计价：把第二行换成默认单位，避免干扰断言。
    let mut input = input;
    input.items.truncate(1);
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("{}", error.1));
    let line = &snapshot.lines[0];
    assert_eq!(line.price_cents, 15000, "过期方案不回退到档案价以外的价");
    assert_eq!(line.price_source.as_deref(), Some("catalog"));
    assert_eq!(line.scheme_title, None);
    assert_eq!(
        line.price_note.as_deref(),
        Some("客户专属价方案已过期，按档案价成交")
    );
}

fn manual_freight_input(product_id: i64, quantity: i64, freight: Value) -> Value {
    json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 1,
        "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
        "items": [{
            "product_id": product_id, "quantity": quantity,
            "freight_unit_cents": freight
        }]
    })
}

async fn staff_app() -> (Router, String) {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "sales".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let router = app(
        AppState {
            db,
            catalog: Catalog::Demo,
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::from("web/dist"),
    );
    (router, format!("sales_session={token}"))
}

#[tokio::test]
async fn manual_line_freight_overrides_rule_and_records_entry() {
    let (router, cookie, db, _) = admin_app().await;
    sqlx::query(
        "INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(1,1,1,125)",
    )
    .execute(&db)
    .await
    .unwrap();
    let input = manual_freight_input(1, 2, json!(300));
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    // 商品应收只算货价，手填运费单独记在 freight_cents。
    assert_eq!(quote["total_cents"], 18400);
    assert_eq!(quote["freight_cents"], 600);
    let line = &quote["lines"][0];
    assert_eq!(line["freight_unit_cents"], 300);
    assert_eq!(line["freight_source"], "manual");
    assert_eq!(line["freight_cents"], 600);

    let mut create = input;
    create["expected"] = quote;
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap();
    let rows: Vec<(String, i64, i64, i64)> = sqlx::query_as(
        "SELECT order_number,product_id,unit_cents,quantity FROM freight_manual_entries WHERE order_id=?",
    )
    .bind(id)
    .fetch_all(&db)
    .await
    .unwrap();
    assert_eq!(rows.len(), 1);
    assert_eq!(rows[0].1, 1);
    assert_eq!(rows[0].2, 300);
    assert_eq!(rows[0].3, 2);
    assert!(rows[0].0.starts_with("SO-"));

    let detail = body_json(
        respond_with_cookie(&router, &format!("/api/orders/{id}"), None, Some(&cookie)).await,
    )
    .await;
    let line = &detail["snapshot"]["lines"][0];
    assert_eq!(line["freight_unit_cents"], 300);
    assert_eq!(line["freight_source"], "manual");
    assert_eq!(detail["snapshot"]["freight_cents"], 600);
}

#[tokio::test]
async fn manual_line_freight_without_rule_is_accepted_and_recorded() {
    let (router, cookie, db, _) = admin_app().await;
    let input = manual_freight_input(1, 3, json!(250));
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    // 客户没有该商品的运费规则也能手填，规则表保持为空。
    assert_eq!(quote["freight_cents"], 750);
    assert_eq!(quote["lines"][0]["freight_source"], "manual");
    let rules: i64 = sqlx::query_scalar("SELECT count(*) FROM customer_product_freight")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(rules, 0);
    let mut create = input;
    create["expected"] = quote;
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap();
    let (unit_cents, quantity): (i64, i64) =
        sqlx::query_as("SELECT unit_cents,quantity FROM freight_manual_entries WHERE order_id=?")
            .bind(id)
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!((unit_cents, quantity), (250, 3));
}

#[tokio::test]
async fn manual_zero_freight_means_free_shipping() {
    let (router, cookie, db, _) = admin_app().await;
    sqlx::query(
        "INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(1,1,1,125)",
    )
    .execute(&db)
    .await
    .unwrap();
    let input = manual_freight_input(1, 4, json!(0));
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    // 手填 0 覆盖规则价，按免运费成交，且留档为 manual 而不是 rule。
    assert_eq!(quote["freight_cents"], 0);
    assert_eq!(quote["lines"][0]["freight_unit_cents"], 0);
    assert_eq!(quote["lines"][0]["freight_source"], "manual");
    let mut create = input;
    create["expected"] = quote;
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap();
    let unit_cents: i64 =
        sqlx::query_scalar("SELECT unit_cents FROM freight_manual_entries WHERE order_id=?")
            .bind(id)
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(unit_cents, 0);
}

#[tokio::test]
async fn manual_line_freight_rejects_invalid_values() {
    let (router, cookie, db, _) = admin_app().await;
    let cases = [
        (json!(-1), "每单位运费不可为负数"),
        (json!(1_000_001), "每单位运费不可超过 10000 元"),
        (json!(3.5), "每单位运费须为整数分"),
        (json!("abc"), "每单位运费须为整数分"),
    ];
    for (value, message) in cases {
        let response = respond_with_cookie(
            &router,
            "/api/quote",
            Some(manual_freight_input(1, 1, value.clone())),
            Some(&cookie),
        )
        .await;
        // 手填运费只影响这一行：试算降级为 200 + line_errors，仍不写订单。
        assert_eq!(response.status(), StatusCode::OK, "{value}");
        let body: Value =
            serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes())
                .unwrap();
        assert!(
            body["line_errors"][0]["message"]
                .as_str()
                .unwrap()
                .contains(message),
            "{value}: {}",
            body["line_errors"]
        );
        assert_eq!(body["line_errors"][0]["code"], "freight_unit_invalid");
        assert_eq!(body["line_errors"][0]["index"], 0);
        assert_eq!(body["lines"].as_array().unwrap().len(), 0, "{value}");
    }
    let orders: i64 = sqlx::query_scalar("SELECT count(*) FROM orders")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(orders, 0);
}

#[tokio::test]
async fn gift_lines_keep_their_own_rule_when_source_line_is_manual() {
    let (router, cookie, db, _) = admin_app().await;
    sqlx::query(
        "INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(1,2,1,500)",
    )
    .execute(&db)
    .await
    .unwrap();
    save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({
            "scope": "customer", "customer_id": 1, "product_id": 1, "no_auto_gift": false,
            "enabled": true,
            "tiers": [{
                "buy_quantity": 10, "gift_product_id": 2, "gift_quantity": 1,
                "label": "搭赠一箱", "repeat": false
            }]
        }),
    )
    .await;
    let quote = body_json(
        respond_with_cookie(
            &router,
            "/api/quote",
            Some(manual_freight_input(1, 10, json!(999))),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let lines = quote["lines"].as_array().unwrap();
    let sale = lines.iter().find(|line| line["gift"] == false).unwrap();
    let gift = lines.iter().find(|line| line["gift"] == true).unwrap();
    assert_eq!(sale["freight_cents"], 9990);
    assert_eq!(sale["freight_source"], "manual");
    // 搭赠行按赠品商品自己的规则计费，不继承来源行手填值。
    assert_eq!(gift["freight_cents"], 500);
    assert_eq!(gift["freight_source"], "rule");
    assert!(gift.get("freight_unit_cents").is_none());
    assert_eq!(quote["freight_cents"], 10490);
}

#[tokio::test]
async fn legacy_snapshot_without_freight_source_reads_as_none() {
    let snapshot: Snapshot = serde_json::from_value(json!({
        "customer_name": "旧客户", "zhibang_name": "旧客户", "address": "",
        "rebate_bps": 0, "total_cents": 100, "lines": [{
            "product_id": 1, "code": "P-1", "name": "旧商品", "unit": "件",
            "quantity": 1, "price_cents": 100, "gift": false, "freight_cents": 0
        }]
    }))
    .unwrap();
    assert_eq!(snapshot.lines[0].freight_source, "none");
    assert_eq!(snapshot.lines[0].freight_unit_cents, None);
    // 旧快照没有 line_errors 字段：读回为空数组，回写时也不输出该字段。
    assert!(snapshot.line_errors.is_empty());
    // 回写时只补来源字段，手填值是空的，旧快照仍然可以原样读回和比较。
    let value = serde_json::to_value(&snapshot).unwrap();
    assert_eq!(value["lines"][0]["freight_source"], "none");
    assert!(value["lines"][0].get("freight_unit_cents").is_none());
    assert!(value.get("line_errors").is_none());
}

#[tokio::test]
async fn manual_freight_list_returns_names_and_adopt_upserts_rule() {
    let (router, cookie, db, _) = admin_app().await;
    let input = manual_freight_input(1, 2, json!(300));
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    let mut create = input;
    create["expected"] = quote;
    body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await).await;

    let page = body_json(
        respond_with_cookie(&router, "/api/admin/freight/manual", None, Some(&cookie)).await,
    )
    .await;
    let entries = page["entries"].as_array().unwrap();
    assert_eq!(entries.len(), 1);
    let entry = &entries[0];
    assert_eq!(entry["customer_name"], "禾川商贸（演示）");
    assert_eq!(entry["product_name"], "荞麦窝窝头");
    assert_eq!(entry["product_code"], "DEMO-001");
    assert_eq!(entry["unit_cents"], 300);
    assert_eq!(entry["quantity"], 2);
    assert!(entry["order_number"].as_str().unwrap().starts_with("SO-"));

    let id = entry["id"].as_i64().unwrap();
    let adopted = body_json(
        respond_with_cookie(
            &router,
            &format!("/api/admin/freight/manual/{id}/adopt"),
            Some(json!({"expected_revision":entry["current_revision"]})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(adopted["customer_id"], 1);
    assert_eq!(adopted["product_id"], 1);
    assert_eq!(adopted["unit_cents"], 300);
    let rule: i64 = sqlx::query_scalar(
        "SELECT unit_cents FROM customer_product_freight WHERE customer_id=1 AND product_id=1",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(rule, 300);
}

#[tokio::test]
async fn freight_rates_carry_names_and_stay_null_when_catalog_misses() {
    let (router, cookie, db, _) = admin_app().await;
    for (product_id, unit_cents) in [(1, 125), (99, 500)] {
        sqlx::query(
            "INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(1,?,1,?)",
        )
        .bind(product_id)
        .bind(unit_cents)
        .execute(&db)
        .await
        .unwrap();
    }
    let page =
        body_json(respond_with_cookie(&router, "/api/admin/freight", None, Some(&cookie)).await)
            .await;
    let rates = page["rates"].as_array().unwrap();
    let known = rates.iter().find(|rate| rate["product_id"] == 1).unwrap();
    assert_eq!(known["customer_name"], "禾川商贸（演示）");
    assert_eq!(known["product_name"], "荞麦窝窝头");
    assert_eq!(known["product_code"], "DEMO-001");
    // 商品档案查不到时名称留空，规则本身照常返回。
    let missing = rates.iter().find(|rate| rate["product_id"] == 99).unwrap();
    assert_eq!(missing["unit_cents"], 500);
    assert_eq!(missing["customer_name"], "禾川商贸（演示）");
    assert!(missing.get("product_name").is_none());
    assert!(missing.get("product_code").is_none());
}

#[tokio::test]
async fn freight_rule_writes_and_deletes_are_fenced_by_the_read_revision() {
    let (router, cookie, _db, _auth) = admin_app().await;
    let path = "/api/admin/freight/1/1/1";
    let first = put_with_cookie(
        &router,
        path,
        json!({"unit_cents":125,"expected_revision":null}),
        &cookie,
    )
    .await;
    assert_eq!(first.status(), StatusCode::OK);
    let first = body_json(first).await;
    assert_eq!(first["unit_id"], 1);
    assert_eq!(first["unit_name"], "箱");
    let revision = first["revision"].as_i64().unwrap();
    assert_eq!(
        put_with_cookie(
            &router,
            path,
            json!({"unit_cents":150,"expected_revision":null}),
            &cookie,
        )
        .await
        .status(),
        StatusCode::CONFLICT
    );
    let updated = put_with_cookie(
        &router,
        path,
        json!({"unit_cents":0,"expected_revision":revision}),
        &cookie,
    )
    .await;
    assert_eq!(updated.status(), StatusCode::OK);
    let updated = body_json(updated).await;
    assert_eq!(updated["unit_cents"], 0);
    assert_eq!(
        delete_with_cookie(
            &router,
            &format!("{path}?expected_revision={revision}"),
            &cookie,
        )
        .await
        .status(),
        StatusCode::CONFLICT
    );
    assert_eq!(
        delete_with_cookie(&router, path, &cookie).await.status(),
        StatusCode::BAD_REQUEST
    );
    let next = updated["revision"].as_i64().unwrap();
    assert_eq!(
        delete_with_cookie(
            &router,
            &format!("{path}?expected_revision={next}"),
            &cookie,
        )
        .await
        .status(),
        StatusCode::NO_CONTENT
    );
}

#[tokio::test]
async fn manual_freight_endpoints_require_admin() {
    let (router, cookie) = staff_app().await;
    for (uri, payload) in [
        ("/api/admin/freight/manual", None),
        ("/api/admin/freight/manual/1/adopt", Some(json!({}))),
    ] {
        let response = respond_with_cookie(&router, uri, payload, Some(&cookie)).await;
        assert_eq!(response.status(), StatusCode::FORBIDDEN, "{uri}");
    }
}

#[tokio::test]
async fn freight_upgrade_preserves_unassigned_manual_entries_and_audit() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    let current = sqlx::migrate!();
    let old = sqlx::migrate::Migrator {
        migrations: std::borrow::Cow::Owned(
            current
                .iter()
                .filter(|migration| migration.version < 25)
                .cloned()
                .collect(),
        ),
        ..sqlx::migrate::Migrator::DEFAULT
    };
    old.run(&db).await.unwrap();
    sqlx::raw_sql(
        "INSERT INTO customer_product_freight VALUES(1,1,125);
         UPDATE customer_product_freight_audit SET actor='admin',batch_id='old';
         INSERT INTO freight_manual_entries
         (order_id,order_number,customer_id,product_id,unit_cents,quantity,created_at,created_by)
         VALUES('o-1','SO-1',1,1,0,2,'2026-12-07T00:00:00+08:00','sales')",
    )
    .execute(&db)
    .await
    .unwrap();
    current.run(&db).await.unwrap();
    let manual: (Option<i64>, i64, i64) = sqlx::query_as(
        "SELECT unit_id,unit_cents,quantity FROM freight_manual_entries WHERE order_id='o-1'",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(manual, (None, 0, 2));
    let audit: (Option<i64>, i64) = sqlx::query_as(
        "SELECT unit_id,new_unit_cents FROM customer_product_freight_audit
         WHERE actor='admin' AND batch_id='old'",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(audit, (None, 125));
    let mut conn = db.acquire().await.unwrap();
    assert_eq!(
        freight::latest_revision(&mut conn, 1, 1, 1).await.unwrap(),
        None
    );
    assert!(
        freight::for_customer(&mut conn, 1)
            .await
            .unwrap()
            .is_empty()
    );
}

#[tokio::test]
async fn freight_manual_entries_migration_upgrades_existing_database() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    let mut names = std::fs::read_dir(format!("{}/migrations", env!("CARGO_MANIFEST_DIR")))
        .unwrap()
        .map(|entry| entry.unwrap().file_name().into_string().unwrap())
        .filter(|name| name.ends_with(".sql") && name.as_str() < "0020")
        .collect::<Vec<_>>();
    names.sort();
    assert!(!names.is_empty());
    for name in &names {
        let sql =
            std::fs::read_to_string(format!("{}/migrations/{name}", env!("CARGO_MANIFEST_DIR")))
                .unwrap();
        sqlx::raw_sql(&sql).execute(&db).await.unwrap();
    }
    sqlx::raw_sql(
        "INSERT INTO customer_product_freight(customer_id,product_id,unit_cents) VALUES(1,1,125)",
    )
    .execute(&db)
    .await
    .unwrap();
    let migration = std::fs::read_to_string(format!(
        "{}/migrations/0020_freight_manual_entries.sql",
        env!("CARGO_MANIFEST_DIR")
    ))
    .unwrap();
    // 旧库升级与新库建表共用同一份迁移，重复执行保持幂等。
    for _ in 0..2 {
        sqlx::raw_sql(&migration).execute(&db).await.unwrap();
    }
    let rate: i64 = sqlx::query_scalar(
        "SELECT unit_cents FROM customer_product_freight WHERE customer_id=1 AND product_id=1",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(rate, 125);
    sqlx::query(
        "INSERT INTO freight_manual_entries
         (order_id,order_number,customer_id,product_id,unit_cents,quantity,created_at,created_by)
         VALUES('o-1','SO-1',1,1,300,2,'2026-12-07T00:00:00+08:00','sales')",
    )
    .execute(&db)
    .await
    .unwrap();
    let (unit_cents, quantity): (i64, i64) =
        sqlx::query_as("SELECT unit_cents,quantity FROM freight_manual_entries")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!((unit_cents, quantity), (300, 2));
}

async fn put_with_cookie(app: &Router, uri: &str, body: Value, cookie: &str) -> Response {
    let mut request = Request::put(uri)
        .header("content-type", "application/json")
        .body(Body::from(body.to_string()))
        .unwrap();
    request
        .headers_mut()
        .insert(header::COOKIE, cookie.parse().unwrap());
    app.clone().oneshot(request).await.unwrap()
}

#[tokio::test]
async fn draft_round_trips_unit_and_manual_freight() {
    let (router, cookie, _db, _auth) = admin_app().await;
    let id = Uuid::new_v4().to_string();
    let draft = json!({
        "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
        "customer_id": 1, "customer_name": "禾川商贸（演示）", "address": "",
        "delivery_method": null, "freight_mode": null, "remark": "",
        "items": [
            {"product_id": 1, "quantity": 2, "unit_id": 368, "freight_unit_cents": 300,
             "row_key": "sale-row", "business_type": "正常",
             "name": "荞麦窝窝头", "code": "DEMO-001", "unit": "件"},
            {"product_id": 2, "quantity": 1, "unit_id": null, "freight_unit_cents": null,
             "name": "红糖馒头", "code": "DEMO-002", "unit": "件"}
        ],
        "manual_terms": null
    });
    let path = format!("/api/order-drafts/{id}");
    let saved = body_json(
        put_with_cookie(
            &router,
            &path,
            json!({"revision": null, "draft": draft}),
            &cookie,
        )
        .await,
    )
    .await;
    // 前端保存草稿时带的销售单位和手填运费必须能被接受并原样返回。
    assert_eq!(saved["draft"]["items"][0]["unit_id"], 368);
    assert_eq!(saved["draft"]["items"][0]["freight_unit_cents"], 300);
    assert_eq!(saved["draft"]["items"][0]["row_key"], "sale-row");
    // 没选的字段留空，不落成 0。
    assert!(saved["draft"]["items"][1].get("unit_id").is_none());
    assert!(
        saved["draft"]["items"][1]
            .get("freight_unit_cents")
            .is_none()
    );

    let loaded = body_json(respond_with_cookie(&router, &path, None, Some(&cookie)).await).await;
    assert_eq!(loaded["item_count"], 2);
    assert_eq!(loaded["draft"]["items"][0]["unit_id"], 368);
    assert_eq!(loaded["draft"]["items"][0]["freight_unit_cents"], 300);
    assert_eq!(loaded["draft"]["items"][0]["row_key"], "sale-row");
    assert_eq!(loaded["draft"]["items"][1]["quantity"], 1);
}

#[tokio::test]
async fn legacy_draft_without_unit_and_freight_fields_still_loads() {
    let (router, cookie, db, _auth) = admin_app().await;
    let id = Uuid::new_v4().to_string();
    let body = json!({
        "customer_id": 1, "customer_name": "旧客户", "address": "", "remark": "",
        "items": [{"product_id": 1, "quantity": 1, "name": "荞麦窝窝头",
                   "code": "DEMO-001", "unit": "件"}]
    });
    sqlx::query("INSERT INTO order_drafts(id,owner,revision,updated_at,body) VALUES(?,?,?,?,?)")
        .bind(&id)
        .bind("tester")
        .bind(Uuid::new_v4().to_string())
        .bind("2026-12-01T00:00:00+08:00")
        .bind(body.to_string())
        .execute(&db)
        .await
        .unwrap();
    let loaded = body_json(
        respond_with_cookie(
            &router,
            &format!("/api/order-drafts/{id}"),
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(loaded["item_count"], 1);
    assert!(loaded["draft"]["items"][0].get("unit_id").is_none());
    assert!(
        loaded["draft"]["items"][0]
            .get("freight_unit_cents")
            .is_none()
    );
    assert_eq!(loaded["draft"]["items"][0]["quantity"], 1);

    // 旧草稿格式（没有 row_key）再次 PUT 保存也必须成功，不能因新字段回归。
    let response = put_with_cookie(
        &router,
        &format!("/api/order-drafts/{id}"),
        json!({"revision": loaded["revision"], "draft": body}),
        &cookie,
    )
    .await;
    assert_eq!(response.status(), StatusCode::OK);
    let resaved = body_json(response).await;
    // 旧草稿第一次保存即补稳定 row_key，之后再读/再存不会丢身份。
    assert_eq!(resaved["draft"]["items"][0]["row_key"], "item-0");
}

#[tokio::test]
async fn draft_round_trips_row_key_and_allows_same_product_multiple_types() {
    let (router, cookie, _db, _auth) = admin_app().await;
    let header = json!({"invoice_type": "模拟票据", "invoice_tax_rate": 13});
    let item = |row_key: &str, business_type: &str, quantity: i64| {
        json!({
            "product_id": 1, "quantity": quantity, "unit_id": null,
            "note": "", "points": 0, "freight_unit_cents": null,
            "row_key": row_key, "business_type": business_type,
            "name": "荞麦窝窝头", "code": "DEMO-001", "unit": "件"
        })
    };
    let draft = json!({
        "header": header,
        "customer_id": 1, "customer_name": "禾川商贸（演示）", "address": "",
        "delivery_method": null, "freight_mode": null, "remark": "",
        "items": [
            item("sale-row", "正常", 2),
            item("gift-row", "赠送", 1),
            item("gift-row-2", "赠送", 1),
        ],
        "manual_terms": null
    });
    let path = format!("/api/order-drafts/{}", Uuid::new_v4());
    let response = put_with_cookie(
        &router,
        &path,
        json!({"revision": null, "draft": draft}),
        &cookie,
    )
    .await;
    let status = response.status();
    let saved: Value =
        serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert_eq!(status, StatusCode::OK, "{saved}");
    assert_eq!(saved["draft"]["items"][0]["row_key"], "sale-row");
    assert_eq!(saved["draft"]["items"][1]["row_key"], "gift-row");
    assert_eq!(saved["draft"]["items"][2]["row_key"], "gift-row-2");

    let loaded = body_json(respond_with_cookie(&router, &path, None, Some(&cookie)).await).await;
    assert_eq!(loaded["item_count"], 3);
    assert_eq!(loaded["draft"]["items"][1]["row_key"], "gift-row");
    assert_eq!(loaded["draft"]["items"][1]["business_type"], "赠送");
    assert_eq!(loaded["draft"]["items"][2]["row_key"], "gift-row-2");

    // 同一商品两条正常销售行也能保存：业务类型各行独立，不再按 product_id 去重。
    let multiple = json!({
        "header": header,
        "customer_id": 1, "customer_name": "禾川商贸（演示）", "address": "",
        "delivery_method": null, "freight_mode": null, "remark": "",
        "items": [item("sale-row-1", "正常", 2), item("promotion-row", "促销", 1)],
        "manual_terms": null
    });
    let response = put_with_cookie(
        &router,
        &format!("/api/order-drafts/{}", Uuid::new_v4()),
        json!({"revision": null, "draft": multiple}),
        &cookie,
    )
    .await;
    assert_eq!(response.status(), StatusCode::OK);
    let saved = body_json(response).await;
    assert_eq!(saved["draft"]["items"].as_array().unwrap().len(), 2);
    assert_eq!(saved["draft"]["items"][0]["business_type"], "正常");
    assert_eq!(saved["draft"]["items"][1]["business_type"], "促销");
    assert_eq!(saved["draft"]["items"][1]["row_key"], "promotion-row");
}

#[tokio::test]
async fn item_gift_reports_as_manual_and_does_not_duplicate_on_copy() {
    let (router, cookie, _db, _auth) = admin_app().await;
    let input = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 1,
        "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
        "items": [
            {"product_id": 1, "quantity": 2, "row_key": "sale-row"},
            {"product_id": 1, "quantity": 1, "row_key": "gift-row", "business_type": "赠送"}
        ]
    });
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    let gift = quote["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["gift"] == true)
        .expect("应生成 items 赠品行");
    assert_eq!(gift["row_key"], "gift-row");
    assert_eq!(gift["rule_source"], "manual");

    let mut create = input;
    create["expected"] = quote;
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap();
    let root = format!("/api/orders/{id}");
    let approved = respond_with_cookie(
        &router,
        &format!("{root}/actions"),
        Some(json!("approve")),
        Some(&cookie),
    )
    .await;
    assert_eq!(approved.status(), StatusCode::OK);

    let manual = body_json(
        respond_with_cookie(
            &router,
            "/api/gifts?gift_origin=manual",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(manual.as_array().unwrap().len(), 1, "{manual}");
    assert_eq!(manual[0]["order_id"], id);
    assert_eq!(manual[0]["line"]["row_key"], "gift-row");
    let automatic = body_json(
        respond_with_cookie(
            &router,
            "/api/gifts?gift_origin=automatic",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert!(automatic.as_array().unwrap().is_empty(), "{automatic}");

    let reply = respond_with_cookie(
        &router,
        "/api/gifts/export?gift_origin=manual",
        None,
        Some(&cookie),
    )
    .await;
    assert_eq!(reply.status(), StatusCode::OK);
    let content = reply.into_body().collect().await.unwrap().to_bytes();
    let mut gift_file = ZipArchive::new(Cursor::new(content.to_vec())).unwrap();
    let sheet = xml(&mut gift_file, "xl/worksheets/sheet1.xml");
    assert!(sheet.contains("A3:M4"), "{sheet}");
    assert!(
        sheet.contains("r=\"H4\"") && sheet.contains("<v>1</v>"),
        "{sheet}"
    );
    assert!(sheet.contains("r=\"M4\""), "{sheet}");
    let shared = xml(&mut gift_file, "xl/sharedStrings.xml");
    assert!(shared.contains("手工赠送"), "{shared}");

    // 复制订单：按快照行恢复后再次试算，items 赠品仍只有一条，不能被 manual_terms 重复恢复。
    let detail = body_json(respond_with_cookie(&router, &root, None, Some(&cookie)).await).await;
    let copied_items: Vec<Value> = detail["snapshot"]["lines"]
        .as_array()
        .unwrap()
        .iter()
        .map(|line| {
            json!({
                "product_id": line["product_id"],
                "quantity": line["quantity"],
                "row_key": line["row_key"],
                "unit_id": line["unit_id"],
                "business_type": line["business_type"],
                "note": line["note"],
                "points": line["points"],
                "freight_unit_cents": line["freight_unit_cents"],
            })
        })
        .collect();
    let copied = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 1,
        "header": detail["snapshot"]["header"],
        "items": copied_items,
        "manual_terms": detail["snapshot"]["manual_terms"],
    });
    let again =
        body_json(respond_with_cookie(&router, "/api/quote", Some(copied), Some(&cookie)).await)
            .await;
    assert_eq!(
        again["lines"]
            .as_array()
            .unwrap()
            .iter()
            .filter(|line| line["gift"] == true)
            .count(),
        1,
        "{again}"
    );
    assert!(
        again["manual_terms"]["gifts"]
            .as_array()
            .is_none_or(Vec::is_empty),
        "{again}"
    );
}

/// 0 元样品不是赠品：快照 gift=false、不进人工/自动赠品查询与 Excel。
#[tokio::test]
async fn zero_price_sample_is_excluded_from_gift_reports_and_export() {
    let (state, mut identity) = two_product_state(two_product_unit_catalog()).await;
    identity.admin = true;
    let token = state.auth.issue(identity).await;
    let router = app(state, PathBuf::from("web/dist"));
    let cookie = format!("sales_session={token}");
    let input = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 7,
        "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
        "items": [{"product_id": 1, "quantity": 2, "unit_id": 368, "business_type": "样品", "row_key": "sample-row"}],
        "manual_terms": {
            "reason": "0 元样品",
            "prices": [{"product_id": 1, "price_cents": 0}],
            "gifts": []
        }
    });
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    let sample = quote["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["row_key"] == "sample-row")
        .expect("样品行");
    assert_eq!(sample["gift"], false, "{quote}");
    assert_eq!(sample["business_type"], "样品");
    assert_eq!(sample["price_cents"], 0);

    let mut create = input;
    create["expected"] = quote;
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap();
    let root = format!("/api/orders/{id}");
    let detail = body_json(respond_with_cookie(&router, &root, None, Some(&cookie)).await).await;
    assert_eq!(detail["snapshot"]["lines"][0]["gift"], false);
    assert_eq!(detail["snapshot"]["lines"][0]["business_type"], "样品");

    for origin in ["manual", "automatic"] {
        let gifts = body_json(
            respond_with_cookie(
                &router,
                &format!("/api/gifts?gift_origin={origin}"),
                None,
                Some(&cookie),
            )
            .await,
        )
        .await;
        assert!(gifts.as_array().unwrap().is_empty(), "{origin}: {gifts}");
    }
    let reply = respond_with_cookie(
        &router,
        "/api/gifts/export?gift_origin=manual",
        None,
        Some(&cookie),
    )
    .await;
    assert_eq!(reply.status(), StatusCode::OK);
    let content = reply.into_body().collect().await.unwrap().to_bytes();
    let mut gift_file = ZipArchive::new(Cursor::new(content.to_vec())).unwrap();
    let sheet = xml(&mut gift_file, "xl/worksheets/sheet1.xml");
    assert!(
        sheet.contains("A3:M3"),
        "样品不应出现在 Excel 数据行：{sheet}"
    );
}

/// 第四轮复审：旧请求形状不带 row_key 时，快照必须补发身份，复制/退回重提才能
/// 按行恢复赠品的数量、单位和手填运费，且不与 manual_terms.gifts 重复。
#[tokio::test]
async fn item_gift_without_row_key_keeps_identity_through_copy_and_resubmit() {
    let (router, cookie, _db, _auth) = admin_app().await;
    let base = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 1,
        "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
        "items": [
            {"product_id": 1, "quantity": 2},
            {"product_id": 1, "quantity": 2, "business_type": "赠送", "freight_unit_cents": 125}
        ]
    });
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(base.clone()), Some(&cookie)).await,
    )
    .await;
    let gift_key = quote["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["gift"] == true)
        .and_then(|line| line["row_key"].as_str())
        .expect("缺 row_key 的赠送行也应在试算结果里补发身份")
        .to_owned();
    let mut create = base;
    create["expected"] = quote;
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap().to_string();
    let root = format!("/api/orders/{id}");

    let detail = body_json(respond_with_cookie(&router, &root, None, Some(&cookie)).await).await;
    let snapshot = &detail["snapshot"];
    let gift_line = snapshot["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["gift"] == true)
        .expect("成单快照应保留赠品行");
    assert_eq!(gift_line["row_key"], gift_key);
    assert_eq!(gift_line["quantity"], 2);
    assert_eq!(gift_line["freight_unit_cents"], 125);
    assert_eq!(gift_line["freight_cents"], 250);

    let item_from_line = |line: &Value| {
        json!({
            "product_id": line["product_id"],
            "quantity": line["quantity"],
            "row_key": line["row_key"],
            "unit_id": line["unit_id"],
            "business_type": line["business_type"],
            "note": line["note"],
            "points": line["points"],
            "freight_unit_cents": line["freight_unit_cents"],
        })
    };
    let copied_items: Vec<Value> = snapshot["lines"]
        .as_array()
        .unwrap()
        .iter()
        .map(item_from_line)
        .collect();
    let copied = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 1,
        "header": snapshot["header"],
        "items": copied_items,
        "manual_terms": snapshot["manual_terms"],
    });
    let copied_quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(copied.clone()), Some(&cookie)).await,
    )
    .await;
    let copied_gift = copied_quote["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["gift"] == true)
        .expect("复制后仍应保留赠品行");
    assert_eq!(copied_gift["row_key"], gift_key);
    assert_eq!(copied_gift["quantity"], 2);
    assert_eq!(copied_gift["freight_cents"], 250);
    assert_eq!(
        copied_quote["lines"]
            .as_array()
            .unwrap()
            .iter()
            .filter(|line| line["gift"] == true)
            .count(),
        1,
        "复制不能把同一赠品恢复两次"
    );

    // 全单赠送复制：只带快照里的赠品行，也应保留身份、数量、单位与运费。
    let all_gift = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 1,
        "header": snapshot["header"],
        "items": [item_from_line(gift_line)],
        "manual_terms": snapshot["manual_terms"],
    });
    let all_gift_quote =
        body_json(respond_with_cookie(&router, "/api/quote", Some(all_gift), Some(&cookie)).await)
            .await;
    assert_eq!(all_gift_quote["lines"].as_array().unwrap().len(), 1);
    assert_eq!(all_gift_quote["lines"][0]["row_key"], gift_key);
    assert_eq!(all_gift_quote["lines"][0]["gift"], true);
    assert_eq!(all_gift_quote["lines"][0]["quantity"], 2);
    assert_eq!(all_gift_quote["lines"][0]["freight_cents"], 250);

    // 退回重提：仍然从同一份快照身份恢复，不新增第二条赠品。
    let returned = body_json(
        respond_with_cookie(
            &router,
            &format!("{root}/actions"),
            Some(json!("return")),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let revision = returned["order"]["return_revision"].as_i64().unwrap();
    let mut revise = copied;
    revise["request_id"] = json!(Uuid::new_v4().to_string());
    revise["expected"] = copied_quote;
    let resubmitted = body_json(
        respond_with_cookie(
            &router,
            &format!("{root}/resubmit"),
            Some(json!({"return_revision": revision, "input": revise})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let resubmitted_gift = resubmitted["snapshot"]["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["gift"] == true)
        .expect("退回重提后赠品行不能丢");
    assert_eq!(resubmitted_gift["row_key"], gift_key);
    assert_eq!(resubmitted_gift["quantity"], 2);
    assert_eq!(resubmitted_gift["freight_cents"], 250);
    assert_eq!(
        resubmitted["snapshot"]["lines"]
            .as_array()
            .unwrap()
            .iter()
            .filter(|line| line["gift"] == true)
            .count(),
        1
    );
}

#[tokio::test]
async fn resubmitting_a_returned_order_records_manual_freight_once() {
    let (router, cookie, db, _auth) = admin_app().await;
    let base = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 1,
        "header": {"invoice_type": "模拟票据", "invoice_tax_rate": 13},
        "items": [{"product_id": 1, "quantity": 20}]
    });
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(base.clone()), Some(&cookie)).await,
    )
    .await;
    let mut create = base.clone();
    create["expected"] = quote;
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap().to_string();
    let order_path = format!("/api/orders/{id}");
    let returned = body_json(
        respond_with_cookie(
            &router,
            &format!("{order_path}/actions"),
            Some(json!("return")),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let revision = returned["order"]["return_revision"].as_i64().unwrap();

    let mut revise = base.clone();
    revise["request_id"] = json!(Uuid::new_v4().to_string());
    revise["items"] = json!([{"product_id": 1, "quantity": 20, "freight_unit_cents": 654}]);
    let revise_quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(revise.clone()), Some(&cookie)).await,
    )
    .await;
    assert_eq!(revise_quote["freight_cents"], 13080);
    let mut payload = revise.clone();
    payload["expected"] = revise_quote;
    let body = json!({"return_revision": revision, "input": payload});
    let resubmitted = body_json(
        respond_with_cookie(
            &router,
            &format!("{order_path}/resubmit"),
            Some(body.clone()),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(resubmitted["order"]["state"], "pending");
    assert_eq!(resubmitted["snapshot"]["lines"][0]["freight_cents"], 13080);
    let rows: Vec<(i64, i64)> =
        sqlx::query_as("SELECT unit_cents,quantity FROM freight_manual_entries WHERE order_id=?")
            .bind(&id)
            .fetch_all(&db)
            .await
            .unwrap();
    assert_eq!(rows, vec![(654, 20)]);

    // 同一请求重放：幂等返回，不重复留档。
    let replay = body_json(
        respond_with_cookie(
            &router,
            &format!("{order_path}/resubmit"),
            Some(body),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(replay["order"]["state"], "pending");
    let count: i64 =
        sqlx::query_scalar("SELECT count(*) FROM freight_manual_entries WHERE order_id=?")
            .bind(&id)
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(count, 1);

    // 再退回一次并按新车填价重提：留档替换成最近一次提交，仍然只有一条。
    let returned_again = body_json(
        respond_with_cookie(
            &router,
            &format!("{order_path}/actions"),
            Some(json!("return")),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let revision_again = returned_again["order"]["return_revision"].as_i64().unwrap();
    let mut revise_again = revise.clone();
    revise_again["request_id"] = json!(Uuid::new_v4().to_string());
    revise_again["items"] = json!([{"product_id": 1, "quantity": 20, "freight_unit_cents": 700}]);
    let revise_again_quote = body_json(
        respond_with_cookie(
            &router,
            "/api/quote",
            Some(revise_again.clone()),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let mut payload_again = revise_again;
    payload_again["expected"] = revise_again_quote;
    let body_again = json!({"return_revision": revision_again, "input": payload_again});
    body_json(
        respond_with_cookie(
            &router,
            &format!("{order_path}/resubmit"),
            Some(body_again),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let rows: Vec<(i64, i64)> =
        sqlx::query_as("SELECT unit_cents,quantity FROM freight_manual_entries WHERE order_id=?")
            .bind(&id)
            .fetch_all(&db)
            .await
            .unwrap();
    assert_eq!(rows, vec![(700, 20)]);
}

#[tokio::test]
async fn adopt_rejects_non_numeric_and_overflowing_ids_as_missing() {
    let (router, cookie, _db, _auth) = admin_app().await;
    for raw in ["abc", "999999999999999999999999", "0", "-1"] {
        let response = respond_with_cookie(
            &router,
            &format!("/api/admin/freight/manual/{raw}/adopt"),
            Some(json!({})),
            Some(&cookie),
        )
        .await;
        assert_eq!(response.status(), StatusCode::NOT_FOUND, "{raw}");
        let body: Value =
            serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes())
                .unwrap();
        assert_eq!(body["error"], "手填运费记录不存在", "{raw}");
    }
}

async fn put_json(app: &Router, uri: &str, body: Value, cookie: &str) -> Response {
    let mut request = Request::put(uri)
        .header("content-type", "application/json")
        .body(Body::from(body.to_string()))
        .unwrap();
    request
        .headers_mut()
        .insert(header::COOKIE, cookie.parse().unwrap());
    app.clone().oneshot(request).await.unwrap()
}

async fn seed_freight(
    router: &Router,
    cookie: &str,
    customer_id: i64,
    product_id: i64,
    cents: i64,
) {
    let response = put_json(
        router,
        &format!("/api/admin/freight/{customer_id}/{product_id}/1"),
        json!({"unit_cents": cents,"expected_revision":null}),
        cookie,
    )
    .await;
    assert_eq!(response.status(), StatusCode::OK);
}

#[tokio::test]
async fn freight_import_template_lists_columns_and_example() {
    let (router, cookie, ..) = admin_app().await;
    let response = respond_with_cookie(
        &router,
        "/api/admin/freight/import/template",
        None,
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::OK);
    let content_type = response.headers()[header::CONTENT_TYPE]
        .to_str()
        .unwrap()
        .to_owned();
    assert!(content_type.starts_with("text/csv"), "{content_type}");
    let bytes = response.into_body().collect().await.unwrap().to_bytes();
    let text = String::from_utf8(bytes.to_vec()).unwrap();
    assert!(!text.starts_with('\u{feff}'), "模板不带 BOM");
    let mut lines = text.lines();
    assert_eq!(
        lines.next(),
        Some("customer_code,customer_name,product_code,product_name,unit_name,unit_price")
    );
    assert_eq!(
        lines.next(),
        Some("C001,禾川商贸（演示）,DEMO-001,荞麦窝窝头,箱,12.50")
    );
    assert_eq!(lines.next(), None);

    // 非管理员拿不到模板。
    let (staff, staff_cookie) = staff_app().await;
    let response = respond_with_cookie(
        &staff,
        "/api/admin/freight/import/template",
        None,
        Some(&staff_cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn freight_import_preview_classifies_rows_and_summarizes() {
    let (router, cookie, ..) = admin_app().await;
    seed_freight(&router, &cookie, 1, 1, 125).await;
    seed_freight(&router, &cookie, 1, 2, 200).await;
    let csv = "customer_code,customer_name,product_code,product_name,unit_name,unit_price
C001,,DEMO-001,,箱,1.25\nC001,,DEMO-002,,箱,2.50\nC001,,DEMO-003,,箱,3.00\n";
    let preview = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/preview",
            Some(json!({"content": csv})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let summary = &preview["summary"];
    assert_eq!(summary["total"], 3);
    assert_eq!(summary["unchanged"], 1);
    assert_eq!(summary["conflict"], 1);
    assert_eq!(summary["new"], 1);
    assert_eq!(preview["rows"][0]["status"], "unchanged");
    assert_eq!(preview["rows"][0]["customer_name"], "禾川商贸（演示）");
    assert_eq!(preview["rows"][0]["product_name"], "荞麦窝窝头");
    assert_eq!(preview["rows"][1]["status"], "conflict");
    assert!(
        preview["rows"][1]["message"]
            .as_str()
            .unwrap()
            .contains("2.00 元")
    );
    assert_eq!(preview["rows"][2]["status"], "new");
    assert_eq!(preview["rows"][2]["unit_price_cents"], 300);

    // 勾选覆盖时，冲突行在预览里提前显示成 update。
    let preview = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/preview",
            Some(json!({"content": csv, "overwrite": true})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(preview["summary"]["update"], 1);
    assert_eq!(preview["summary"]["conflict"], 0);
    assert_eq!(preview["rows"][1]["status"], "update");
}

#[tokio::test]
async fn freight_import_preview_reports_unknown_codes_bad_prices_and_duplicates() {
    let (router, cookie, ..) = admin_app().await;
    let csv = concat!(
        "customer_code,customer_name,product_code,product_name,unit_name,unit_price
",
        "C999,,DEMO-001,,箱,1.00\n",
        "C001,,NOPE-001,,箱,1.00\n",
        "C001,,DEMO-002,,箱,abc\n",
        "C001,,DEMO-003,,箱,-1\n",
        "C001,,DEMO-001,,箱,1.00\n",
        "C001,,DEMO-001,,箱,2.00\n",
    );
    let preview = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/preview",
            Some(json!({"content": csv})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let summary = &preview["summary"];
    assert_eq!(summary["total"], 6);
    assert_eq!(summary["error"], 5);
    assert_eq!(summary["new"], 1);
    let messages: Vec<&str> = preview["rows"]
        .as_array()
        .unwrap()
        .iter()
        .map(|row| row["message"].as_str().unwrap_or(""))
        .collect();
    assert!(
        messages[0].contains("找不到客户编号「C999」"),
        "{messages:?}"
    );
    assert!(messages[1].contains("找不到商品编号「NOPE-001」"));
    assert!(messages[2].contains("每单位运费必须为 0 至 10000"));
    assert!(messages[3].contains("每单位运费必须为 0 至 10000"));
    // 第一行 DEMO-001 正常，第二行同编号被判文件内重复。
    assert_eq!(preview["rows"][4]["status"], "new");
    assert!(messages[5].contains("文件内重复"));
}

#[tokio::test]
async fn freight_import_accepts_names_instead_of_codes() {
    let (router, cookie, ..) = admin_app().await;
    let csv = "customer_code,customer_name,product_code,product_name,unit_name,unit_price
,禾川商贸（演示）,,荞麦窝窝头,箱,1.50
";
    let preview = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/preview",
            Some(json!({"content": csv})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let row = &preview["rows"][0];
    assert_eq!(row["status"], "new", "{preview}");
    assert_eq!(row["unit_price_cents"], 150);
    // 只填名称也要把匹配到的编号回显出来，便于人工核对。
    assert_eq!(row["customer_code"], "C001");
    assert_eq!(row["customer_name"], "禾川商贸（演示）");
    assert_eq!(row["product_code"], "DEMO-001");
    assert_eq!(row["product_name"], "荞麦窝窝头");
}

#[tokio::test]
async fn freight_import_rejects_code_and_name_pointing_to_different_archives() {
    let (router, cookie, ..) = admin_app().await;
    let csv = "customer_code,customer_name,product_code,product_name,unit_name,unit_price
C002,禾川商贸（演示）,DEMO-001,,箱,1.50
";
    let preview = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/preview",
            Some(json!({"content": csv})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let message = preview["rows"][0]["message"].as_str().unwrap_or("");
    assert_eq!(preview["rows"][0]["status"], "error");
    assert!(message.contains("指向不同客户"), "{message}");
}

#[tokio::test]
async fn freight_import_requires_code_or_name() {
    let (router, cookie, ..) = admin_app().await;
    let csv = "customer_code,customer_name,product_code,product_name,unit_name,unit_price
,,,,箱,1.50
";
    let preview = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/preview",
            Some(json!({"content": csv})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let message = preview["rows"][0]["message"].as_str().unwrap_or("");
    assert_eq!(preview["rows"][0]["status"], "error");
    assert!(message.contains("请填写客户编号或客户名称"), "{message}");
}

async fn freight_preview(router: &Router, cookie: &str, csv: &str, overwrite: bool) -> Value {
    body_json(
        respond_with_cookie(
            router,
            "/api/admin/freight/import/preview",
            Some(json!({"content":csv,"overwrite":overwrite})),
            Some(cookie),
        )
        .await,
    )
    .await
}

#[tokio::test]
async fn freight_import_confirm_creates_updates_or_skips_by_overwrite() {
    let (router, cookie, db, _auth) = admin_app().await;
    seed_freight(&router, &cookie, 1, 1, 125).await;
    let csv = "customer_code,customer_name,product_code,product_name,unit_name,unit_price
C001,,DEMO-001,,箱,1.25\nC001,,DEMO-002,,箱,2.50\nC001,,DEMO-003,,箱,3.00\n";
    let confirm = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/confirm",
            Some(json!({"content": csv, "overwrite": false,"preview_token":freight_preview(&router,&cookie,csv,false).await["preview_token"]})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(confirm["created"], 2);
    assert_eq!(confirm["updated"], 0);
    assert_eq!(confirm["skipped"], 1);
    assert_eq!(confirm["errors"].as_array().unwrap().len(), 0);
    let rows: Vec<(i64, i64, i64)> = sqlx::query_as(
        "SELECT customer_id, product_id, unit_cents FROM customer_product_freight ORDER BY product_id",
    )
    .fetch_all(&db)
    .await
    .unwrap();
    assert_eq!(rows, vec![(1, 1, 125), (1, 2, 250), (1, 3, 300)]);

    // 不覆盖：已存在的不同价格跳过，库里保持原值。
    let csv = "customer_code,customer_name,product_code,product_name,unit_name,unit_price
C001,,DEMO-001,,箱,1.50\n";
    let confirm = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/confirm",
            Some(json!({"content": csv,"preview_token":freight_preview(&router,&cookie,csv,false).await["preview_token"]})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(confirm["created"], 0);
    assert_eq!(confirm["updated"], 0);
    assert_eq!(confirm["skipped"], 1);

    // 覆盖：更新为 1.50。
    let confirm = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/confirm",
            Some(json!({"content": csv, "overwrite": true,"preview_token":freight_preview(&router,&cookie,csv,true).await["preview_token"]})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(confirm["created"], 0);
    assert_eq!(confirm["updated"], 1);
    assert_eq!(confirm["skipped"], 0);
    let cents: i64 = sqlx::query_scalar(
        "SELECT unit_cents FROM customer_product_freight WHERE customer_id=1 AND product_id=1",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(cents, 150);
}

#[tokio::test]
async fn freight_import_rejects_changed_options_and_deleted_intervening_rule() {
    let (router, cookie, db, _auth) = admin_app().await;
    let csv = "customer_code,customer_name,product_code,product_name,unit_name,unit_price
C001,,DEMO-001,,箱,1.50\nC001,,DEMO-002,,箱,0\n";
    let preview = freight_preview(&router, &cookie, csv, true).await;
    assert!(preview["preview_token"].is_string());
    for overwrite in [false, true] {
        if overwrite {
            seed_freight(&router, &cookie, 1, 2, 125).await;
            sqlx::query("DELETE FROM customer_product_freight WHERE customer_id=1 AND product_id=2 AND unit_id=1")
                .execute(&db)
                .await
                .unwrap();
        }
        let response = respond_with_cookie(
            &router,
            "/api/admin/freight/import/confirm",
            Some(json!({"content":csv,"overwrite":overwrite,"preview_token":preview["preview_token"]})),
            Some(&cookie),
        )
        .await;
        assert_eq!(response.status(), StatusCode::CONFLICT);
        let count: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM customer_product_freight")
            .fetch_one(&db)
            .await
            .unwrap();
        assert_eq!(count, 0);
    }
}

#[tokio::test]
async fn freight_import_confirm_rejects_entire_bad_batch() {
    let (router, cookie, db, _auth) = admin_app().await;
    let csv = "customer_code,customer_name,product_code,product_name,unit_name,unit_price
C001,,DEMO-002,,箱,2.50\nC999,,DEMO-001,,箱,1.00\n";
    let preview = freight_preview(&router, &cookie, csv, false).await;
    assert!(preview["preview_token"].is_null());
    assert_eq!(preview["rows"][1]["line"], 3);
    let response = respond_with_cookie(
        &router,
        "/api/admin/freight/import/confirm",
        Some(json!({"content":csv})),
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    assert!(
        body_json_lossy(response).await["error"]
            .as_str()
            .unwrap()
            .contains("找不到客户编号")
    );
    let rows: Vec<(i64, i64)> =
        sqlx::query_as("SELECT customer_id, product_id FROM customer_product_freight")
            .fetch_all(&db)
            .await
            .unwrap();
    assert!(rows.is_empty());
}

/// 单位规则桩：商品 1（箱 7 / 件 6）与赠品商品 2（盒 8 / 包 9）。
fn unit_rule_products_table(rows: &[Value]) -> Value {
    let cols: Vec<Value> = [
        "price",
        "product_id",
        "product_code",
        "product_name",
        "unit",
        "unit_id",
        "unit_names",
        "unit_prices",
    ]
    .into_iter()
    .map(|id| json!({"id": id}))
    .collect();
    json!({"header":{"status":0},"body":{"source":{"table":{
        "cols": cols,
        "rows": rows,
        "page": {"recordcount": rows.len()},
    }}}})
}

fn rule_units_catalog() -> Catalog {
    catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
            return Ok((StatusCode::OK, business_type_options_response()));
        }
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((
            StatusCode::OK,
            unit_rule_products_table(&[
                json!([
                    12,
                    1,
                    "SKU-1",
                    "测试商品",
                    "箱",
                    7,
                    r#"{"6":"件","7":"箱"}"#,
                    r#"{"6":"1","7":"12"}"#
                ]),
                json!([
                    5,
                    2,
                    "SKU-2",
                    "赠品商品",
                    "盒",
                    8,
                    r#"{"8":"盒","9":"包"}"#,
                    r#"{"8":"5","9":"0.5"}"#
                ]),
            ]),
        ))
    })
}

async fn rule_units_fixture() -> (AppState, Identity) {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    (
        AppState {
            db,
            catalog: rule_units_catalog(),
            auth: Auth::new(String::new(), false),
            order_number_prefix: "SO-".into(),
        },
        Identity {
            username: "fixture".into(),
            token: Some("fixture".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        },
    )
}

fn unit_rule_input(items: Vec<Item>) -> OrderInput {
    OrderInput {
        request_id: Uuid::new_v4(),
        customer_id: 7,
        order_number: None,
        header: ContractHeader {
            invoice_tax_rate: Some(13),
            ..Default::default()
        },
        items,
        remark: String::new(),
        address: String::new(),
        delivery_method: Some(DeliveryMethod::Pickup),
        freight_mode: None,
        logistics_company: None,
        manual_terms: None,
        draft: None,
        expected: None,
    }
}

fn unit_item(product_id: i64, unit_id: i64, quantity: i64) -> Item {
    Item {
        product_id,
        quantity,
        unit_id: Some(unit_id),
        ..Default::default()
    }
}

async fn save_unit_tiers(state: &AppState, tiers: Vec<rebate_gift_rules::Tier>) {
    let mut conn = state.db.acquire().await.unwrap();
    rebate_gift_rules::upsert_gift(
        &mut conn,
        rebate_gift_rules::GiftSave {
            scope: "all".into(),
            customer_id: None,
            product_id: 1,
            no_auto_gift: false,
            enabled: true,
            starts_on: None,
            ends_on: None,
            tiers,
        },
        "fixture",
        "manual",
    )
    .await
    .unwrap();
}

async fn save_tiers_at(
    state: &AppState,
    scope: &str,
    customer_id: Option<i64>,
    product_id: i64,
    tiers: Vec<rebate_gift_rules::Tier>,
) {
    let mut conn = state.db.acquire().await.unwrap();
    rebate_gift_rules::upsert_gift(
        &mut conn,
        rebate_gift_rules::GiftSave {
            scope: scope.into(),
            customer_id,
            product_id,
            no_auto_gift: false,
            enabled: true,
            starts_on: None,
            ends_on: None,
            tiers,
        },
        "fixture",
        "manual",
    )
    .await
    .unwrap();
}

async fn save_unit_rebate(
    state: &AppState,
    unit_id: Option<i64>,
    rate_bps: i64,
    per_unit: Option<i64>,
) {
    let mut conn = state.db.acquire().await.unwrap();
    rebate_gift_rules::upsert_rebate(
        &mut conn,
        rebate_gift_rules::RebateSave {
            scope: "customer_product".into(),
            category: None,
            customer_id: Some(7),
            product_id: Some(1),
            unit_id,
            type_id: rebate_types::NORMAL,
            rate_bps,
            per_unit_cents: per_unit,
            enabled: true,
            starts_on: None,
            ends_on: None,
        },
        "fixture",
        "manual",
    )
    .await
    .unwrap();
}

fn tier(
    buy_quantity: i64,
    gift_quantity: i64,
    buy_unit_id: Option<i64>,
    gift_unit_id: Option<i64>,
) -> rebate_gift_rules::Tier {
    rebate_gift_rules::Tier {
        buy_quantity,
        gift_product_id: 2,
        gift_quantity,
        label: "测试档位".into(),
        repeat: false,
        max_uses: None,
        buy_unit_id,
        gift_unit_id,
        split: None,
    }
}

fn split_tier(
    buy_quantity: i64,
    gift_quantity: i64,
    split: Vec<(i64, &str)>,
) -> rebate_gift_rules::Tier {
    let mut tier = tier(buy_quantity, gift_quantity, None, None);
    tier.split = Some(
        split
            .into_iter()
            .map(|(quantity, business_type)| rebate_gift_rules::GiftSplit {
                quantity,
                business_type: business_type.into(),
            })
            .collect(),
    );
    tier
}

#[tokio::test]
async fn freight_is_exact_per_sales_unit_with_repeated_rows_and_manual_zero() {
    let (state, identity) = rule_units_fixture().await;
    let mut conn = state.db.acquire().await.unwrap();
    for (product, unit, cents) in [(1, 7, 125), (1, 6, 100), (2, 8, 500), (2, 9, 200)] {
        freight::upsert_unit_cents(&mut conn, 7, product, unit, cents)
            .await
            .unwrap();
    }
    drop(conn);
    save_unit_tiers(&state, vec![tier(10, 2, None, None)]).await;
    let mut manual = unit_item(1, 7, 1);
    manual.freight_unit_cents = Some(ManualCents::Int(0));
    let input = unit_rule_input(vec![
        unit_item(1, 7, 2),
        unit_item(1, 6, 3),
        manual,
        unit_item(1, 6, 10),
    ]);
    let quote = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    let sales: Vec<_> = quote.lines.iter().filter(|line| !line.gift).collect();
    assert_eq!(
        sales
            .iter()
            .map(|line| (line.unit_id, line.freight_cents))
            .collect::<Vec<_>>(),
        vec![(7, 250), (6, 300), (7, 0), (6, 1000)]
    );
    assert_eq!(sales[2].freight_source, "manual");
    let gift = quote.lines.iter().find(|line| line.gift).expect("触发搭赠");
    assert_eq!(gift.product_id, 2);
    assert_eq!(gift.unit_id, 8);
    assert_eq!(gift.quantity, 2);
    assert_eq!(gift.freight_cents, 1000, "赠品按自己的单位 8 计费");
    assert_eq!(
        quote.freight_cents,
        sales.iter().map(|line| line.freight_cents).sum::<i64>() + gift.freight_cents
    );
    assert_eq!(
        quote.total_cents,
        sales
            .iter()
            .map(|line| line.price_cents * line.quantity)
            .sum::<i64>()
    );
    assert_eq!(quote.lines.len(), 5, "重复商品和单位行各自保留，不合并");
    let mut unknown = unit_item(1, 9, 1);
    unknown.unit_id = Some(8);
    let bad = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unknown]),
        catalog::CatalogRead::Cached,
    )
    .await
    .expect("未知单位降级为行错误");
    assert_eq!(bad.lines.len(), 0);
    assert_eq!(bad.freight_cents, 0);
    assert!(
        bad.line_errors
            .iter()
            .any(|error| error.code == "unit_unknown")
    );
}

/// 10 送 2 拆 1+1：每段生成一行规则赠品，各写自己的业务类型，运费按段数量、金额与返利不含赠品。
#[tokio::test]
async fn gift_split_tier_generates_one_line_per_segment() {
    let (state, identity) = rule_units_fixture().await;
    let mut conn = state.db.acquire().await.unwrap();
    sqlx::query(
        "INSERT INTO customer_product_freight(customer_id,product_id,unit_id,unit_cents) VALUES(7,2,8,300)",
    )
    .execute(&mut *conn)
    .await
    .unwrap();
    drop(conn);
    let mut split = split_tier(10, 2, vec![(1, "赠送"), (1, "促销")]);
    split.label = "买10送2拆分".into();
    save_unit_tiers(&state, vec![split]).await;
    save_unit_rebate(&state, None, 200, None).await;
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot.lines.len(), 3);
    let gifts = &snapshot.lines[1..];
    assert_eq!(
        gifts
            .iter()
            .map(|line| line.business_type.clone())
            .collect::<Vec<_>>(),
        vec![Some("赠送".into()), Some("促销".into())]
    );
    for (line, expected) in gifts.iter().zip(["赠送", "促销"]) {
        assert!(line.gift);
        assert_eq!(line.quantity, 1);
        assert_eq!(line.price_cents, 0);
        assert_eq!(line.line_origin.as_deref(), Some("rule_gift"));
        assert_eq!(line.business_type_verified.as_deref(), Some(expected));
        assert_eq!(line.discount_policy.as_deref(), Some("买10送2拆分"));
        assert_eq!(line.freight_cents, 300, "赠品运费按段数量计");
        assert_eq!(line.rebate_cents, None);
    }
    assert_ne!(gifts[0].row_key, gifts[1].row_key);
    assert!(gifts[0].row_key.as_deref().unwrap().contains("-s0"));
    assert!(gifts[1].row_key.as_deref().unwrap().contains("-s1"));
    // 应收只含销售行：10 箱 × 1200 分；返利只算销售行（2%），不含赠品。
    assert_eq!(snapshot.total_cents, 12000);
    assert_eq!(
        snapshot.rebate_by_type.get(&rebate_types::NORMAL),
        Some(&240)
    );
    assert_eq!(snapshot.freight_cents, 600);
    // 未拆分旧档行键不变：同 fixture 另存未拆分档后键无 -s 后缀。
    let (state2, identity2) = rule_units_fixture().await;
    save_unit_tiers(&state2, vec![tier(10, 2, None, None)]).await;
    let snapshot2 = calculate(
        &state2,
        &identity2,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot2.lines.len(), 2);
    assert!(
        snapshot2.lines[1]
            .row_key
            .as_deref()
            .unwrap()
            .starts_with("gift-")
    );
    assert!(
        !snapshot2.lines[1]
            .row_key
            .as_deref()
            .unwrap()
            .contains("-s")
    );
    assert_eq!(snapshot2.lines[1].business_type, None);
}

/// 循环与 cap：每满门槛按 uses 乘每段数量；单次档不循环。
#[tokio::test]
async fn gift_split_repeat_and_cap_scale_each_segment() {
    let (state, identity) = rule_units_fixture().await;
    let mut repeating = split_tier(3, 2, vec![(1, "赠送"), (1, "市场活动")]);
    repeating.repeat = true;
    repeating.max_uses = Some(2);
    save_unit_tiers(&state, vec![repeating]).await;
    // 买 10 件：3 件一档可触发 3 次，cap 2 次 → 每段 1×2=2 件。
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 6, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    let gifts: Vec<_> = snapshot.lines.iter().filter(|line| line.gift).collect();
    assert_eq!(gifts.len(), 2);
    assert!(gifts.iter().all(|line| line.quantity == 2));
    assert_eq!(
        gifts
            .iter()
            .map(|line| line.business_type.as_deref())
            .collect::<Vec<_>>(),
        vec![Some("赠送"), Some("市场活动")]
    );
}

/// 拆分结构非法：总量不等、段数越界、空/超长/含控制字符类型全部在保存入口被拒（400）。
#[tokio::test]
async fn gift_split_structure_is_validated_on_save() {
    let (state, _) = rule_units_fixture().await;
    let mut conn = state.db.acquire().await.unwrap();
    let save = |tiers: Vec<rebate_gift_rules::Tier>| rebate_gift_rules::GiftSave {
        scope: "all".into(),
        customer_id: None,
        product_id: 1,
        no_auto_gift: false,
        enabled: true,
        starts_on: None,
        ends_on: None,
        tiers,
    };
    // 合计 1 != gift_quantity 2。
    let error = rebate_gift_rules::upsert_gift(
        &mut conn,
        save(vec![split_tier(10, 2, vec![(1, "赠送")])]),
        "fixture",
        "manual",
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    // 显式 1 段（段数 < 2）。
    let error = rebate_gift_rules::upsert_gift(
        &mut conn,
        save(vec![split_tier(10, 1, vec![(1, "赠送")])]),
        "fixture",
        "manual",
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    // 11 段超上限（合计凑对也拒）。
    let many: Vec<(i64, &str)> = (0..11).map(|_| (1, "赠送")).collect();
    let error = rebate_gift_rules::upsert_gift(
        &mut conn,
        save(vec![split_tier(10, 11, many)]),
        "fixture",
        "manual",
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    // 空类型（去空白后为空）。
    let error = rebate_gift_rules::upsert_gift(
        &mut conn,
        save(vec![split_tier(10, 2, vec![(1, "  "), (1, "促销")])]),
        "fixture",
        "manual",
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    // 超 50 字类型。
    let long = "促".repeat(51);
    let error = rebate_gift_rules::upsert_gift(
        &mut conn,
        save(vec![{
            let mut t = split_tier(10, 2, vec![(1, "赠送"), (1, "促销")]);
            t.split.as_mut().unwrap()[1].business_type = long;
            t
        }]),
        "fixture",
        "manual",
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    // 含控制字符。
    let error = rebate_gift_rules::upsert_gift(
        &mut conn,
        save(vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促\n销")])]),
        "fixture",
        "manual",
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    // 数量为 0 的段。
    let error = rebate_gift_rules::upsert_gift(
        &mut conn,
        save(vec![split_tier(10, 2, vec![(0, "赠送"), (2, "促销")])]),
        "fixture",
        "manual",
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
}

/// 启用校验：stale 列表可接受，degraded 拒绝启用，列表外类型拒绝，停用只校验结构。
#[tokio::test]
async fn gift_split_enabled_requires_valid_options_but_disabled_keeps_history() {
    use std::sync::atomic::{AtomicBool, Ordering};
    static FAIL: AtomicBool = AtomicBool::new(false);
    FAIL.store(false, Ordering::SeqCst);
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
            if FAIL.load(Ordering::SeqCst) {
                return Err(Error(StatusCode::BAD_GATEWAY, "Bridge 暂时不可用".into()));
            }
            return Ok((StatusCode::OK, business_type_options_response()));
        }
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((
            StatusCode::OK,
            unit_rule_products_table(&[
                json!([
                    12,
                    1,
                    "SKU-1",
                    "测试商品",
                    "箱",
                    7,
                    r#"{"6":"件","7":"箱"}"#,
                    r#"{"6":"1","7":"12"}"#
                ]),
                json!([
                    5,
                    2,
                    "SKU-2",
                    "赠品商品",
                    "盒",
                    8,
                    r#"{"8":"盒","9":"包"}"#,
                    r#"{"8":"5","9":"0.5"}"#
                ]),
            ]),
        ))
    });
    catalog.set_business_type_options_ttl(0);
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let valid = vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])];
    let invalid = vec![split_tier(10, 2, vec![(1, "赠送"), (1, "已失效类型")])];
    // 成功列表在内：启用放行。
    validate_gift_split_options(&state, &valid, true)
        .await
        .expect("列表内的拆分类型应可启用");
    // 列表外类型：启用拒绝并指出类型。
    let error = validate_gift_split_options(&state, &invalid, true)
        .await
        .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    assert!(error.1.contains("已失效类型"), "{}", error.1);
    // 停用状态：结构合法即放行（历史失效值可原样保存）。
    validate_gift_split_options(&state, &invalid, false)
        .await
        .expect("停用状态不应做成员校验");
    // degraded：先预热持久化列表会被清掉吗？新建无缓存且上游失败的 state：
    FAIL.store(true, Ordering::SeqCst);
    let degraded_state = AppState {
        db: state.db.clone(),
        catalog: catalog::test_catalog_unit_fields(|path, _| {
            if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
                return Err(Error(StatusCode::BAD_GATEWAY, "Bridge 不可用".into()));
            }
            Ok((StatusCode::OK, unit_rule_products_table(&[])))
        }),
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    // 该 DB 已持久化成功列表时 stale 可接受；用新空库验证纯 degraded 拒绝。
    let fresh_db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&fresh_db).await.unwrap();
    let failed_state = AppState {
        db: fresh_db,
        catalog: degraded_state.catalog.clone(),
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let error = validate_gift_split_options(&failed_state, &valid, true)
        .await
        .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    assert!(error.1.contains("无法校验"), "{}", error.1);
    // stale 回退：同一 catalog 缓存过期后失败仍给 stale 列表，成员校验放行促销。
    // 强断言：stale 回退若失效（例如错误地拒绝 stale 列表），这里必须直接失败，
    // 不能用条件包裹静默跳过。
    let stale = state.catalog.business_type_options(false).await;
    assert!(
        stale.stale,
        "上游失败且无缓存时 business_type_options 应回退 stale 列表，实测 degraded={}",
        stale.degraded
    );
    validate_gift_split_options(&state, &valid, true)
        .await
        .expect("stale 列表应可接受");
    // 停用 → 再启用 HTTP 路径：失效类型可先停用保存，再启用时被真实选项拦截。
    let router = app(
        AppState {
            db: state.db.clone(),
            catalog: state.catalog.clone(),
            auth: state.auth.clone(),
            order_number_prefix: "SO-".into(),
        },
        PathBuf::from("web/dist"),
    );
    let cookie = admin_cookie_of(&state).await;
    // 停用状态（enabled=false）：失效成员可原样保存。
    let saved = respond_with_cookie(
        &router,
        "/api/admin/gift-rules",
        Some(json!({
            "scope": "all", "product_id": 1, "enabled": false,
            "tiers": [{"buy_quantity": 10, "gift_product_id": 2, "gift_quantity": 2,
                "label": "停用残留", "split": [{"quantity": 1, "business_type": "赠送"},
                {"quantity": 1, "business_type": "已失效类型"}]}]
        })),
        Some(&cookie),
    )
    .await;
    assert_eq!(saved.status(), StatusCode::OK, "停用状态不应做成员校验");
    // 再启用（enabled=true）：同一失效值被拦下，提示停用或修正。
    let enabled = respond_with_cookie(
        &router,
        "/api/admin/gift-rules",
        Some(json!({
            "scope": "all", "product_id": 1, "enabled": true,
            "tiers": [{"buy_quantity": 10, "gift_product_id": 2, "gift_quantity": 2,
                "label": "停用残留", "split": [{"quantity": 1, "business_type": "赠送"},
                {"quantity": 1, "business_type": "已失效类型"}]}]
        })),
        Some(&cookie),
    )
    .await;
    assert_eq!(enabled.status(), StatusCode::BAD_REQUEST);
    let body: Value =
        serde_json::from_slice(&enabled.into_body().collect().await.unwrap().to_bytes()).unwrap();
    assert!(
        body["error"].as_str().unwrap().contains("已失效类型"),
        "{body}"
    );
}

/// 用 state 的 auth 直接签会话 cookie，供需要走 HTTP 路径的规则校验测试使用。
async fn admin_cookie_of(state: &AppState) -> String {
    let token = state
        .auth
        .issue(Identity {
            username: "tester".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    format!("sales_session={token}")
}

/// 试算失效类型：规则里残留已不在选项内的拆分类型时，命中试算返回中文 400 指到规则。
#[tokio::test]
async fn gift_split_calculate_rejects_stale_business_type() {
    let (state, identity) = rule_units_fixture().await;
    // 直接写库绕过保存校验，模拟历史失效值。
    save_unit_tiers(
        &state,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "已失效类型")])],
    )
    .await;
    let result = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await;
    let error = match result {
        Ok(_) => panic!("失效拆分类型必须整单拒绝"),
        Err(error) => error,
    };
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    assert!(error.1.contains("已失效类型"), "{}", error.1);
    assert!(
        error.1.contains("修正") || error.1.contains("停用"),
        "{}",
        error.1
    );
}

/// 同次试算命中「先到的合法规则 + 后到的失效规则」时，报错指向真正失效的那条
/// 规则（首个使用该失效类型的规则），而不是 split_rules.first()。
#[tokio::test]
async fn gift_split_calculate_blames_the_rule_using_stale_type() {
    let (state, identity) = rule_units_fixture().await;
    // 商品 1 的合法拆分规则在前，商品 3 坐标的失效规则在后。
    save_unit_tiers(
        &state,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    {
        let mut conn = state.db.acquire().await.unwrap();
        let mut stale = split_tier(5, 2, vec![(1, "赠送"), (1, "已失效类型")]);
        stale.label = "后置失效规则".into();
        rebate_gift_rules::upsert_gift(
            &mut conn,
            rebate_gift_rules::GiftSave {
                scope: "all".into(),
                customer_id: None,
                product_id: 2,
                no_auto_gift: false,
                enabled: true,
                starts_on: None,
                ends_on: None,
                tiers: vec![stale],
            },
            "fixture",
            "manual",
        )
        .await
        .unwrap();
    }
    let result = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10), unit_item(2, 8, 5)]),
        catalog::CatalogRead::Cached,
    )
    .await;
    let error = match result {
        Ok(_) => panic!("失效拆分类型必须整单拒绝"),
        Err(error) => error,
    };
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    assert!(error.1.contains("已失效类型"), "{}", error.1);
    // 指向真正失效的规则（规则 2「后置失效规则」），而不是先命中的合法规则。
    assert!(error.1.contains("后置失效规则"), "{}", error.1);
    assert!(
        !error.1.contains("测试档位"),
        "不应指向前面的合法规则：{}",
        error.1
    );
}

/// 超长来源 row_key 截断后仍保留段序号且多段唯一。
#[tokio::test]
async fn gift_split_row_keys_keep_segment_suffix_after_truncation() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(
        &state,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    let mut input = unit_rule_input(vec![unit_item(1, 7, 10)]);
    input.items[0].row_key = Some("a".repeat(100));
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    let keys: Vec<String> = snapshot
        .lines
        .iter()
        .filter(|line| line.gift)
        .map(|line| line.row_key.clone().unwrap())
        .collect();
    assert_eq!(keys.len(), 2);
    // 两个键都带段序号且互不相同。
    for (index, key) in keys.iter().enumerate() {
        assert!(
            key.contains(&format!("-s{index}")),
            "键 {index} 应保留段序号：{keys:?}"
        );
        assert!(key.chars().count() <= 100, "键超长：{key}");
    }
    assert_ne!(keys[0], keys[1]);
}

/// 二轮复审 P1：某合法输入行的 row_key 恰好撞上另一行生成的短赠品键时，
/// 避碰循环必须直接构造带 `~1` 的最终候选键插入，试算立即 200 且分配 `~1`，
/// 不得出现「每轮先生成无后缀候选再弃用」的死循环。
#[tokio::test]
async fn gift_row_key_short_exact_collision_gets_tilde_suffix_immediately() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(
        &state,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    let mut input = unit_rule_input(vec![unit_item(1, 7, 10)]);
    // 第一行（10 件）先生成键：未拆分候选 `gift-1-row-a` 被第二行 row_key 占用，
    // 段键 `gift-1-row-a-s0`/`-s1` 又被第三行 row_key 占用。
    input.items[0].row_key = Some("row-a".into());
    let mut collision_unsplit = unit_item(1, 7, 5);
    collision_unsplit.row_key = Some("gift-1-row-a".into());
    let mut collision_segment = unit_item(1, 7, 1);
    collision_segment.row_key = Some("gift-1-row-a-s0".into());
    input.items.push(collision_unsplit);
    input.items.push(collision_segment);
    let snapshot = tokio::time::timeout(
        std::time::Duration::from_secs(5),
        calculate(&state, &identity, &input, catalog::CatalogRead::Cached),
    )
    .await
    .expect("短键精确碰撞不得卡死试算（原实现会无限循环）")
    .expect("碰撞输入仍应试算成功");
    let keys: Vec<String> = snapshot
        .lines
        .iter()
        .filter(|line| line.gift)
        .map(|line| line.row_key.clone().unwrap())
        .collect();
    // 第一行两段：未拆分候选撞 `gift-1-row-a` → 带 `~N` 的最终候选直接插入；
    // 段 0 候选撞 `gift-1-row-a-s0` → 同样带 `~N` 避让；段 1 无冲突保持 `-s1`。
    assert_eq!(keys.len(), 2, "{keys:?}");
    // 首次碰撞从 `~1` 开始（无后缀尝试不占编号）：段 0 精确为 `-s0~1`，段 1 无冲突。
    assert_eq!(keys[0], ["gift-1-row-a-s0", "~1"].concat(), "{keys:?}");
    assert_eq!(keys[1], "gift-1-row-a-s1", "{keys:?}");
    assert!(
        keys[0] != "gift-1-row-a-s0" && keys[0] != "gift-1-row-a",
        "{keys:?}"
    );
    // 输入行自己的键不受影响。
    let input_keys: Vec<&str> = snapshot
        .lines
        .iter()
        .filter(|line| !line.gift)
        .filter_map(|line| line.row_key.as_deref())
        .collect();
    assert!(input_keys.contains(&"row-a"), "{input_keys:?}");
    assert!(input_keys.contains(&"gift-1-row-a"), "{input_keys:?}");
    assert!(input_keys.contains(&"gift-1-row-a-s0"), "{input_keys:?}");
}

/// 二轮复审 P1：两条 100 字来源键仅尾字不同且互撞（各自的后备键空间重叠）时，
/// 每段仍唯一、保留 `-sN` 段序号与 `~N` 避碰后缀，键长不超过 100 字。
#[tokio::test]
async fn gift_row_key_long_prefix_collision_keeps_segment_and_tilde_suffixes() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(
        &state,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    // 两条 100 字键共享前 99 字、尾字不同：段键统一截到前 97 字 + `-sN`，
    // 两条规则的段键前缀相同会互撞，只能靠 `~N` 避让。
    let head = "k".repeat(99);
    let mut input = unit_rule_input(vec![unit_item(1, 7, 10)]);
    input.items[0].row_key = Some(format!("{head}a"));
    let mut other = unit_item(1, 7, 20);
    other.row_key = Some(format!("{head}b"));
    input.items.push(other);
    let snapshot = tokio::time::timeout(
        std::time::Duration::from_secs(5),
        calculate(&state, &identity, &input, catalog::CatalogRead::Cached),
    )
    .await
    .expect("长前缀碰撞不得卡死试算")
    .expect("长前缀碰撞输入仍应试算成功");
    let keys: Vec<String> = snapshot
        .lines
        .iter()
        .filter(|line| line.gift)
        .map(|line| line.row_key.clone().unwrap())
        .collect();
    assert_eq!(keys.len(), 4, "{keys:?}");
    let mut seen = std::collections::BTreeSet::new();
    for key in &keys {
        assert!(key.chars().count() <= 100, "键超长：{key}");
        assert!(
            key.contains("-s0") || key.contains("-s1"),
            "丢段序号：{key}"
        );
        assert!(seen.insert(key.clone()), "键重复：{keys:?}");
    }
    // 两条来源键各自的两段：其中一条（先分配）无后缀，另一条必须带 `~N`。
    let tilde_keys: Vec<&String> = keys.iter().filter(|key| key.contains('~')).collect();
    assert!(
        !tilde_keys.is_empty(),
        "长前缀互撞必须出现 ~N 后缀：{keys:?}"
    );
}

/// 二轮复审 P1：稳定重算一致 + 未拆分旧键兼容（无冲突时不加后缀、上限仍是 100）。
#[tokio::test]
async fn gift_row_key_unchanged_split_key_is_stable_and_legacy_cap_is_100() {
    let (state, identity) = rule_units_fixture().await;
    // 未拆分档位：键保持旧版形状 gift-<rule>-<source>，无冲突不后缀。
    save_unit_tiers(&state, vec![tier(10, 2, None, None)]).await;
    let mut input = unit_rule_input(vec![unit_item(1, 7, 10)]);
    input.items[0].row_key = Some("k".repeat(100));
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    let key = snapshot
        .lines
        .iter()
        .find(|line| line.gift)
        .map(|line| line.row_key.clone().unwrap())
        .unwrap();
    assert_eq!(
        key.chars().count(),
        100,
        "无冲突旧键截断上限仍是 100：{key}"
    );
    assert!(!key.contains('~') && !key.contains("-s"), "{key}");
    // 稳定重算：同输入多次计算键完全一致。
    let again = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    let again_key = again
        .lines
        .iter()
        .find(|line| line.gift)
        .map(|line| line.row_key.clone().unwrap())
        .unwrap();
    assert_eq!(key, again_key);
}

/// 三轮复核 P2-1：未拆分旧键首次碰撞从 `~1` 开始（无后缀尝试不占编号），
/// 连续碰撞依次为 `~2`；拆分段键首次碰撞为 `-s0~1`、无冲突段为 `-s1`。
#[tokio::test]
async fn gift_row_key_legacy_collision_suffix_starts_at_one() {
    let expect_tilde = |n: usize| ["gift-1-source", "~", &n.to_string()].concat();
    let (state, identity) = rule_units_fixture().await;
    // 未拆分档：输入行先占用无后缀键与 `~1`，赠品行连续避碰得 `~2`。
    save_unit_tiers(&state, vec![tier(10, 2, None, None)]).await;
    let mut input = unit_rule_input(vec![unit_item(1, 7, 10)]);
    input.items[0].row_key = Some("source".into());
    let mut first = unit_item(1, 7, 1);
    first.row_key = Some("gift-1-source".into());
    let mut second = unit_item(1, 7, 1);
    second.row_key = Some(expect_tilde(1));
    input.items.push(first);
    input.items.push(second);
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    let keys: Vec<String> = snapshot
        .lines
        .iter()
        .filter(|line| line.gift)
        .map(|line| line.row_key.clone().unwrap())
        .collect();
    assert_eq!(keys, vec![expect_tilde(2)], "{keys:?}");
    // 仅占用无后缀键时首次碰撞精确为 `~1`。
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(&state, vec![tier(10, 2, None, None)]).await;
    let mut input = unit_rule_input(vec![unit_item(1, 7, 10)]);
    input.items[0].row_key = Some("source".into());
    let mut blocker = unit_item(1, 7, 1);
    blocker.row_key = Some("gift-1-source".into());
    input.items.push(blocker);
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    let keys: Vec<String> = snapshot
        .lines
        .iter()
        .filter(|line| line.gift)
        .map(|line| line.row_key.clone().unwrap())
        .collect();
    assert_eq!(keys, vec![expect_tilde(1)], "{keys:?}");
    // 拆分档：段 0 撞无后缀段键得 `-s0~1`，段 1 精确 `-s1`。
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(
        &state,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    let mut input = unit_rule_input(vec![unit_item(1, 7, 10)]);
    input.items[0].row_key = Some("source".into());
    let mut blocker = unit_item(1, 7, 1);
    blocker.row_key = Some(["gift-1-source-s0"].concat());
    input.items.push(blocker);
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap();
    let keys: Vec<String> = snapshot
        .lines
        .iter()
        .filter(|line| line.gift)
        .map(|line| line.row_key.clone().unwrap())
        .collect();
    assert_eq!(
        keys,
        vec![
            ["gift-1-source-s0", "~1"].concat(),
            ["gift-1-source-s1"].concat()
        ],
        "{keys:?}"
    );
}

/// 客户投影不泄露拆分内部业务类型与 4089 文本。
#[tokio::test]
async fn gift_split_customer_view_hides_business_type_and_policy() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(
        &state,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    let customer = Identity {
        username: "customer".into(),
        token: Some("fixture".into()),
        admin: false,
        review_finance: false,
        access: super::auth::AccountAccess {
            customer_id: Some(7),
        },
    };
    let view = snapshot.for_viewer(&customer);
    for line in &view.lines {
        assert_eq!(line.business_type, None);
        assert_eq!(line.business_type_verified, None);
        assert_eq!(line.discount_policy, None);
    }
    let serialized = serde_json::to_string(&view).unwrap();
    assert!(!serialized.contains("促销"), "{serialized}");
}

/// 旧入口保护：已有拆分坐标时旧客户 JSON 写/删 409 且无部分写入；旧商品 JSON 带 split 400。
#[tokio::test]
async fn legacy_rule_entries_cannot_overwrite_split_coordinate() {
    let (state, _) = rule_units_fixture().await;
    // 通用坐标（all, product1）存拆分规则。
    save_unit_tiers(
        &state,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    let mut conn = state.db.acquire().await.unwrap();
    // 旧商品入口带 split 的 tiers 被拒为 400（通过 upsert_product 路径的校验）。
    let error = crate::default_rules::upsert_product(
        &mut conn,
        "fixture",
        1,
        crate::default_rules::ProductInput {
            window: crate::default_rules::Window {
                enabled: true,
                starts_on: None,
                ends_on: None,
            },
            tiers: vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
        },
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    // 未拆分旧档写入同一坐标应 409。
    let error = crate::default_rules::upsert_product(
        &mut conn,
        "fixture",
        1,
        crate::default_rules::ProductInput {
            window: crate::default_rules::Window {
                enabled: true,
                starts_on: None,
                ends_on: None,
            },
            tiers: vec![{
                let mut t = tier(10, 1, None, None);
                t.split = None;
                t
            }],
        },
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::CONFLICT, "{}", error.1);
    assert!(error.1.contains("搭赠规则"), "{}", error.1);
    // 坐标仍是拆分规则（无部分写入）。
    assert!(
        rebate_gift_rules::coord_has_split(&mut conn, "all", None, 1)
            .await
            .unwrap()
    );
    // 旧客户入口写入同一（customer, product）坐标：
    let mut customer_tier = tier(5, 1, None, None);
    customer_tier.split = Some(vec![
        rebate_gift_rules::GiftSplit {
            quantity: 1,
            business_type: "赠送".into(),
        },
        rebate_gift_rules::GiftSplit {
            quantity: 1,
            business_type: "促销".into(),
        },
    ]);
    // gift_quantity 需与合计一致：改为 2。
    customer_tier.gift_quantity = 2;
    rebate_gift_rules::upsert_gift(
        &mut conn,
        rebate_gift_rules::GiftSave {
            scope: "customer".into(),
            customer_id: Some(7),
            product_id: 1,
            no_auto_gift: false,
            enabled: true,
            starts_on: None,
            ends_on: None,
            tiers: vec![customer_tier],
        },
        "fixture",
        "manual",
    )
    .await
    .unwrap();
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await.unwrap();
    let error = rebate_gift_rules::require_no_split_at_coord(&mut tx, "customer", Some(7), 1)
        .await
        .unwrap_err();
    assert_eq!(error.0, StatusCode::CONFLICT, "{}", error.1);
    drop(tx);
    drop(conn);
    // 旧客户 DELETE 同样 409。
    let mut conn = state.db.acquire().await.unwrap();
    let error = rebate_gift_rules::require_no_split_at_coord(&mut conn, "customer", Some(7), 1)
        .await
        .unwrap_err();
    assert_eq!(error.0, StatusCode::CONFLICT, "{}", error.1);
}

/// 旧商品 CSV 命中拆分坐标：拆分种在较大商品 ID（300）、合法无冲突行在商品 1，
/// BTreeMap 按商品 ID 升序先真实写入商品 1、再在 300 命中拆分 400 触发回滚；
/// 断言冲突行号、拆分原因与版本/内容/审计不变，并补商品 1 单行 200 对照。
#[tokio::test]
async fn legacy_csv_import_rejects_split_coordinate_and_rolls_back() {
    let (state, _) = rule_units_fixture().await;
    save_tiers_at(
        &state,
        "all",
        None,
        300,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    let directory = crate::directory::Snapshot {
        customers: vec![],
        products: vec![
            crate::directory::ProductChoice {
                id: 1,
                code: "SKU-1".into(),
                name: "测试商品".into(),
                unit: "箱".into(),
                ..Default::default()
            },
            crate::directory::ProductChoice {
                id: 300,
                code: "SKU-2".into(),
                name: "赠品商品".into(),
                unit: "盒".into(),
                ..Default::default()
            },
        ],
    };
    let header = "product_code,product_name,buy_quantity,gift_product_code,gift_product_name,gift_quantity,label,repeat,max_uses,enabled,starts_on,ends_on";
    // CSV 第 2 行商品 1（无冲突，先写入），第 3 行商品 300 命中拆分坐标触发回滚。
    let csv = format!(
        "{header}\nSKU-1,测试商品,5,SKU-2,赠品商品,1,旧批一档,0,,1,,\nSKU-2,赠品商品,5,SKU-1,测试商品,1,旧批二档,0,,1,,"
    );
    let db = state.db.clone();
    let (base_version, base_tiers): (i64, String) = sqlx::query_as(
        "SELECT version,tiers_json FROM gift_rules_v2 WHERE scope='all' AND product_id=300",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    let base_audits: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM rule_audit WHERE kind='gift' AND rule_id=(SELECT id FROM gift_rules_v2 WHERE scope='all' AND product_id=300)",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    let error = crate::policy_import::import_for_test(&db, "fixture", "product", &csv, &directory)
        .await
        .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    assert!(error.1.contains("CSV 第 3 行"), "{}", error.1);
    assert!(error.1.contains("拆分搭赠规则"), "{}", error.1);
    let mut conn = state.db.acquire().await.unwrap();
    let count1: i64 =
        sqlx::query_scalar("SELECT count(*) FROM gift_rules_v2 WHERE scope='all' AND product_id=1")
            .fetch_one(&mut *conn)
            .await
            .unwrap();
    assert_eq!(count1, 0, "先写入的商品 1 必须随整批回滚");
    let (version, tiers): (i64, String) = sqlx::query_as(
        "SELECT version,tiers_json FROM gift_rules_v2 WHERE scope='all' AND product_id=300",
    )
    .fetch_one(&mut *conn)
    .await
    .unwrap();
    assert_eq!(
        (version, tiers.as_str()),
        (base_version, base_tiers.as_str())
    );
    let audits: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM rule_audit WHERE kind='gift' AND rule_id=(SELECT id FROM gift_rules_v2 WHERE scope='all' AND product_id=300)",
    )
    .fetch_one(&mut *conn)
    .await
    .unwrap();
    assert_eq!(audits, base_audits, "拆分规则审计条数不应变化");
    assert!(
        rebate_gift_rules::coord_has_split(&mut conn, "all", None, 300)
            .await
            .unwrap()
    );
    drop(conn);
    // 成功对照：只导商品 1 单行 → 200，版本 1（从无到有 +1）、审计恰好一条。
    let ok_csv = format!("{header}\nSKU-1,测试商品,5,SKU-2,赠品商品,1,旧批一档,0,,1,,");
    let count =
        crate::policy_import::import_for_test(&db, "fixture", "product", &ok_csv, &directory)
            .await
            .expect("只导商品 1 无冲突单行应成功");
    assert_eq!(count, 1);
    let mut conn = state.db.acquire().await.unwrap();
    let (id, version): (i64, i64) =
        sqlx::query_as("SELECT id,version FROM gift_rules_v2 WHERE scope='all' AND product_id=1")
            .fetch_one(&mut *conn)
            .await
            .unwrap();
    assert_eq!(version, 1);
    let audits: i64 =
        sqlx::query_scalar("SELECT count(*) FROM rule_audit WHERE kind='gift' AND rule_id=?")
            .bind(id)
            .fetch_one(&mut *conn)
            .await
            .unwrap();
    assert_eq!(audits, 1, "成功导入应有恰好一条审计");
    drop(conn);
}

/// 指定客户搭赠 CSV 命中拆分坐标：拆分种在指定客户的大商品 ID（300）、合法行在
/// 商品 1，BTreeMap 先写入商品 1 再命中拆分（CSV 第 3 行）回滚；断言行号/原因/
/// 版本/内容/审计不变，并补商品 1 单行 200 对照（版本 +1、审计 +1）。
#[tokio::test]
async fn legacy_gift_rules_csv_rolls_back_when_hitting_split_coordinate() {
    let (state, _) = rule_units_fixture().await;
    save_tiers_at(
        &state,
        "customer",
        Some(7),
        300,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    let directory = crate::directory::Snapshot {
        customers: vec![Customer {
            id: 7,
            name: "测试客户".into(),
            address: String::new(),
            category: None,
            code: Some("KH-7".into()),
        }],
        products: vec![
            crate::directory::ProductChoice {
                id: 1,
                code: "SKU-1".into(),
                name: "测试商品".into(),
                unit: "箱".into(),
                ..Default::default()
            },
            crate::directory::ProductChoice {
                id: 300,
                code: "SKU-2".into(),
                name: "赠品商品".into(),
                unit: "盒".into(),
                ..Default::default()
            },
        ],
    };
    let header = "适用范围,客户编号,客户名称,销售商品编号,销售商品名称,自动搭赠安排,买入门槛,赠品商品编号,赠品商品名称,每档赠送数量,规则名称,赠送方式,单订单最多触发次数,启用规则,生效日,截止日";
    let csv = format!(
        "{header}\n指定客户,KH-7,测试客户,SKU-1,测试商品,按本页档位赠送,3,SKU-2,赠品商品,1,客户批一档,每满门槛赠一次,,1,,\n指定客户,KH-7,测试客户,SKU-2,赠品商品,按本页档位赠送,5,SKU-1,测试商品,1,客户批二档,达标只赠一次,,1,,"
    );
    let db = state.db.clone();
    let (base_version, base_tiers): (i64, String) = sqlx::query_as(
        "SELECT version,tiers_json FROM gift_rules_v2 WHERE scope='customer' AND customer_id=7 AND product_id=300",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    let base_audits: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM rule_audit WHERE kind='gift' AND rule_id=(SELECT id FROM gift_rules_v2 WHERE scope='customer' AND customer_id=7 AND product_id=300)",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    let error =
        crate::policy_import::import_for_test(&db, "fixture", "gift-rules", &csv, &directory)
            .await
            .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    assert!(error.1.contains("CSV 第 3 行"), "{}", error.1);
    assert!(error.1.contains("拆分搭赠规则"), "{}", error.1);
    let mut conn = state.db.acquire().await.unwrap();
    let count1: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM gift_rules_v2 WHERE scope='customer' AND customer_id=7 AND product_id=1",
    )
    .fetch_one(&mut *conn)
    .await
    .unwrap();
    assert_eq!(count1, 0, "先写入的商品 1 必须随整批回滚");
    let (version, tiers): (i64, String) = sqlx::query_as(
        "SELECT version,tiers_json FROM gift_rules_v2 WHERE scope='customer' AND customer_id=7 AND product_id=300",
    )
    .fetch_one(&mut *conn)
    .await
    .unwrap();
    assert_eq!(
        (version, tiers.as_str()),
        (base_version, base_tiers.as_str())
    );
    let audits: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM rule_audit WHERE kind='gift' AND rule_id=(SELECT id FROM gift_rules_v2 WHERE scope='customer' AND customer_id=7 AND product_id=300)",
    )
    .fetch_one(&mut *conn)
    .await
    .unwrap();
    assert_eq!(audits, base_audits, "拆分规则审计条数不应变化");
    assert!(
        rebate_gift_rules::coord_has_split(&mut conn, "customer", Some(7), 300)
            .await
            .unwrap()
    );
    drop(conn);
    // 成功对照：只导商品 1 单行 → 200，版本 1（+1）、审计恰好一条（+1）。
    let ok_csv = format!(
        "{header}\n指定客户,KH-7,测试客户,SKU-1,测试商品,按本页档位赠送,3,SKU-2,赠品商品,1,客户批一档,每满门槛赠一次,,1,,"
    );
    let count =
        crate::policy_import::import_for_test(&db, "fixture", "gift-rules", &ok_csv, &directory)
            .await
            .expect("只导商品 1 无冲突单行应成功");
    assert_eq!(count, 1);
    let mut conn = state.db.acquire().await.unwrap();
    let (id, version): (i64, i64) = sqlx::query_as(
        "SELECT id,version FROM gift_rules_v2 WHERE scope='customer' AND customer_id=7 AND product_id=1",
    )
    .fetch_one(&mut *conn)
    .await
    .unwrap();
    assert_eq!(version, 1);
    let audits: i64 =
        sqlx::query_scalar("SELECT count(*) FROM rule_audit WHERE kind='gift' AND rule_id=?")
            .bind(id)
            .fetch_one(&mut *conn)
            .await
            .unwrap();
    assert_eq!(audits, 1, "成功导入应有恰好一条审计");
    drop(conn);
}

/// 旧商品 CSV 先写无冲突坐标（商品 2）、再遇拆分坐标（商品 1）→ 带行号 400 且
/// 第一行的写入一并回滚；旧商品 JSON 传 split: [] 在坐标保护前 400，null 仍 204。
#[tokio::test]
async fn legacy_product_entry_write_then_rollback_and_empty_split_rejected() {
    let (state, _) = rule_units_fixture().await;
    save_unit_tiers(
        &state,
        vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
    )
    .await;
    let directory = crate::directory::Snapshot {
        customers: vec![],
        products: vec![
            crate::directory::ProductChoice {
                id: 1,
                code: "SKU-1".into(),
                name: "测试商品".into(),
                unit: "箱".into(),
                ..Default::default()
            },
            crate::directory::ProductChoice {
                id: 2,
                code: "SKU-2".into(),
                name: "赠品商品".into(),
                unit: "盒".into(),
                ..Default::default()
            },
        ],
    };
    let header = "product_code,product_name,buy_quantity,gift_product_code,gift_product_name,gift_quantity,label,repeat,max_uses,enabled,starts_on,ends_on";
    // 先商品 2（无冲突，可写），再商品 1（拆分坐标，拒绝）。
    let csv = format!(
        "{header}\nSKU-2,赠品商品,3,SKU-2,赠品商品,1,先写无冲突,0,,1,,\nSKU-1,测试商品,5,SKU-2,赠品商品,1,后遇拆分,0,,1,,"
    );
    let db = state.db.clone();
    let error = crate::policy_import::import_for_test(&db, "fixture", "product", &csv, &directory)
        .await
        .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    assert!(
        error.1.contains("CSV 第 3 行"),
        "错误应指向拆分坐标行：{}",
        error.1
    );
    // 回滚断言：先写的商品 2 规则一并回滚，商品 1 拆分规则保持原状。
    let mut conn = state.db.acquire().await.unwrap();
    let count2: i64 =
        sqlx::query_scalar("SELECT count(*) FROM gift_rules_v2 WHERE scope='all' AND product_id=2")
            .fetch_one(&mut *conn)
            .await
            .unwrap();
    assert_eq!(count2, 0, "先写的无冲突行也必须随整批回滚");
    assert!(
        rebate_gift_rules::coord_has_split(&mut conn, "all", None, 1)
            .await
            .unwrap()
    );

    // 旧商品 JSON 入口：split: []（显式数组）在坐标保护之前 400；
    // split: null / 省略保持原语义。
    let tiers_with_empty_split = serde_json::from_str::<Vec<rebate_gift_rules::Tier>>(
        r#"[{"buy_quantity":5,"gift_product_id":2,"gift_quantity":1,"label":"空拆分","split":[]}]"#,
    )
    .unwrap();
    let error = crate::default_rules::upsert_product(
        &mut conn,
        "fixture",
        3,
        crate::default_rules::ProductInput {
            window: crate::default_rules::Window {
                enabled: true,
                starts_on: None,
                ends_on: None,
            },
            tiers: tiers_with_empty_split,
        },
    )
    .await
    .unwrap_err();
    assert_eq!(error.0, StatusCode::BAD_REQUEST, "{}", error.1);
    assert!(error.1.contains("旧接口不支持拆分档位"), "{}", error.1);
    // split: null（未拆分）写到无拆分坐标（商品 3）仍然成功。
    let mut plain = tier(5, 1, None, None);
    plain.split = None;
    crate::default_rules::upsert_product(
        &mut conn,
        "fixture",
        3,
        crate::default_rules::ProductInput {
            window: crate::default_rules::Window {
                enabled: true,
                starts_on: None,
                ends_on: None,
            },
            tiers: vec![plain],
        },
    )
    .await
    .unwrap();
    drop(conn);
}

/// 并发：真实连接池（小池 4）24 个命中拆分档的试算冷启动 Live fixture 全部成功，
/// 无 pool timed out；选项缓存持久化在 calculate 事务外执行不死锁。
#[tokio::test(flavor = "multi_thread", worker_threads = 4)]
async fn gift_split_concurrent_calculate_with_small_pool() {
    let db = sqlx::pool::PoolOptions::<sqlx::Sqlite>::new()
        .max_connections(4)
        .connect("sqlite::memory:")
        .await
        .unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
            return Ok((StatusCode::OK, business_type_options_response()));
        }
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((
            StatusCode::OK,
            unit_rule_products_table(&[
                json!([
                    12,
                    1,
                    "SKU-1",
                    "测试商品",
                    "箱",
                    7,
                    r#"{"6":"件","7":"箱"}"#,
                    r#"{"6":"1","7":"12"}"#
                ]),
                json!([
                    5,
                    2,
                    "SKU-2",
                    "赠品商品",
                    "盒",
                    8,
                    r#"{"8":"盒","9":"包"}"#,
                    r#"{"8":"5","9":"0.5"}"#
                ]),
            ]),
        ))
    });
    let state = std::sync::Arc::new(AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    });
    let identity = Identity {
        username: "fixture".into(),
        token: Some("fixture".into()),
        admin: false,
        review_finance: false,
        access: Default::default(),
    };
    {
        let mut conn = state.db.acquire().await.unwrap();
        rebate_gift_rules::upsert_gift(
            &mut conn,
            rebate_gift_rules::GiftSave {
                scope: "all".into(),
                customer_id: None,
                product_id: 1,
                no_auto_gift: false,
                enabled: true,
                starts_on: None,
                ends_on: None,
                tiers: vec![split_tier(10, 2, vec![(1, "赠送"), (1, "促销")])],
            },
            "fixture",
            "manual",
        )
        .await
        .unwrap();
    }
    let mut handles = Vec::new();
    for _ in 0..24 {
        let state = state.clone();
        let identity = identity.clone();
        handles.push(tokio::spawn(async move {
            calculate(
                &state,
                &identity,
                &unit_rule_input(vec![unit_item(1, 7, 10)]),
                catalog::CatalogRead::Cached,
            )
            .await
        }));
    }
    for handle in handles {
        let snapshot = handle
            .await
            .unwrap()
            .unwrap_or_else(|error| panic!("并发试算失败（不应 pool timed out）：{}", error.1));
        assert_eq!(snapshot.lines.len(), 3);
        assert_eq!(snapshot.lines[2].business_type.as_deref(), Some("促销"));
    }
}

#[tokio::test]
async fn gift_tiers_match_their_buy_unit_and_use_the_gift_unit() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(&state, vec![tier(10, 2, Some(7), Some(9))]).await;
    // 买 10 箱送 2 包：命中档位，赠品行用「包」，不跟随赠品商品默认单位「盒」。
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot.lines.len(), 2);
    let gift = &snapshot.lines[1];
    assert!(gift.gift);
    assert_eq!(gift.unit_id, 9);
    assert_eq!(gift.unit, "包");
    assert_eq!(gift.quantity, 2);
    // 同一商品的「件」行数量不参与「箱」档位判断：买 10 件不送。
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 6, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot.lines.len(), 1);
    assert!(!snapshot.lines[0].gift);
}

#[tokio::test]
async fn gift_tiers_without_unit_still_apply_to_every_unit() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(&state, vec![tier(10, 1, None, None)]).await;
    for unit_id in [6, 7] {
        let snapshot = calculate(
            &state,
            &identity,
            &unit_rule_input(vec![unit_item(1, unit_id, 10)]),
            catalog::CatalogRead::Cached,
        )
        .await
        .unwrap();
        assert_eq!(snapshot.lines.len(), 2, "unit {unit_id}");
        // 未指定赠品单位时继续跟随赠品商品的默认单位。
        assert_eq!(snapshot.lines[1].unit_id, 8);
    }
}

#[tokio::test]
async fn box_and_piece_lines_are_judged_independently() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(&state, vec![tier(10, 2, Some(7), None)]).await;
    // 同一商品一单只录一行，箱/包分两单验证：只有箱行触发档位，件行不触发。
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot.lines.iter().filter(|line| line.gift).count(), 1);
    assert_eq!(snapshot.lines.len(), 2);
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 6, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot.lines.iter().filter(|line| line.gift).count(), 0);
    assert_eq!(snapshot.lines.len(), 1);
}

#[tokio::test]
async fn gift_tier_repeat_and_max_uses_apply_per_unit() {
    let (state, identity) = rule_units_fixture().await;
    let mut repeating = tier(3, 2, Some(6), None);
    repeating.repeat = true;
    repeating.max_uses = Some(2);
    save_unit_tiers(&state, vec![repeating]).await;
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 6, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    // 10 件按 3 件一档可触发 3 次，受单订单上限 2 次约束 → 2 次 × 2 = 4 件赠品。
    assert_eq!(snapshot.lines[1].quantity, 4);
    // 换成箱行（另一个单位）不命中该档位。
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot.lines.len(), 1);
}

#[tokio::test]
async fn gift_tier_gift_unit_outside_product_units_is_rejected() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_tiers(&state, vec![tier(10, 2, None, Some(99))]).await;
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 6, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap_or_else(|error| panic!("赠品单位错误应逐行降级：{}", error.1));
    // 搭赠规则不合法时整行降级，不留下「有金额、没赠品」的半行结果。
    assert!(snapshot.lines.is_empty());
    assert_eq!(snapshot.line_errors.len(), 1);
    assert_eq!(snapshot.line_errors[0].code, "gift_unit_invalid");
    let message = &snapshot.line_errors[0].message;
    assert!(
        message.contains("赠品") && message.contains("99"),
        "{message}"
    );
}

#[tokio::test]
async fn rebate_rules_match_only_their_unit_and_keep_per_unit_amounts() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_rebate(&state, Some(6), 0, Some(125)).await;
    // 件行命中：125 分/件 × 10 件。
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 6, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot.lines[0].rebate_cents, Some(1250));
    assert_eq!(
        snapshot.rebate_by_type.get(&rebate_types::NORMAL),
        Some(&1250)
    );
    // 指定单位的规则不进「商品级」兜底表，避免被其它单位当成默认值。
    assert!(snapshot.product_rebate_per_unit_cents.is_empty());
    assert!(snapshot.product_rebate_bps.is_empty());
    // 箱行不命中该规则：没有返利，也不会拿件价按箱数相乘。
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot.lines[0].rebate_cents, None);
    assert_eq!(snapshot.rebate_by_type.get(&rebate_types::NORMAL), Some(&0));
    assert!(snapshot.product_rebate_per_unit_cents.is_empty());
}

#[tokio::test]
async fn same_customer_product_can_carry_one_rule_per_unit() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_rebate(&state, Some(6), 0, Some(125)).await;
    save_unit_rebate(&state, Some(7), 0, Some(1250)).await;
    // 同一客户商品可以同时有「件」「箱」两条规则，各自命中自己的单位、互不覆盖。
    let piece = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 6, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(piece.lines[0].rebate_cents, Some(1250));
    let boxed = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(boxed.lines[0].rebate_cents, Some(12500));
}

#[tokio::test]
async fn legacy_rebate_without_unit_applies_to_every_unit() {
    let (state, identity) = rule_units_fixture().await;
    save_unit_rebate(&state, None, 200, None).await;
    // 旧规则没有单位：件行 100×10×2% = 20；箱行 1200×10×2% = 240。
    let piece = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 6, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(piece.lines[0].rebate_cents, Some(20));
    assert_eq!(piece.rebate_by_type.get(&rebate_types::NORMAL), Some(&20));
    let boxed = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(boxed.lines[0].rebate_cents, Some(240));
    assert_eq!(boxed.rebate_by_type.get(&rebate_types::NORMAL), Some(&240));
}

#[tokio::test]
async fn rule_units_reject_non_positive_ids() {
    let (state, _) = rule_units_fixture().await;
    let mut conn = state.db.acquire().await.unwrap();
    let error = rebate_gift_rules::upsert_gift(
        &mut conn,
        rebate_gift_rules::GiftSave {
            scope: "all".into(),
            customer_id: None,
            product_id: 1,
            no_auto_gift: false,
            enabled: true,
            starts_on: None,
            ends_on: None,
            tiers: vec![tier(10, 2, Some(0), None)],
        },
        "fixture",
        "manual",
    )
    .await
    .unwrap_err();
    assert!(error.1.message.contains("单位"), "{}", error.1.message);
    let error = rebate_gift_rules::upsert_rebate(
        &mut conn,
        rebate_gift_rules::RebateSave {
            scope: "customer_product".into(),
            category: None,
            customer_id: Some(7),
            product_id: Some(1),
            unit_id: Some(0),
            type_id: rebate_types::NORMAL,
            rate_bps: 100,
            per_unit_cents: None,
            enabled: true,
            starts_on: None,
            ends_on: None,
        },
        "fixture",
        "manual",
    )
    .await
    .unwrap_err();
    assert!(error.1.message.contains("单位"), "{}", error.1.message);
}

#[tokio::test]
async fn rebate_unit_only_allowed_for_customer_product() {
    let (state, _) = rule_units_fixture().await;
    let mut conn = state.db.acquire().await.unwrap();
    for (scope, customer_id, product_id) in
        [("customer_all", Some(7), None), ("category", None, None)]
    {
        let error = rebate_gift_rules::upsert_rebate(
            &mut conn,
            rebate_gift_rules::RebateSave {
                scope: scope.into(),
                category: (scope == "category").then(|| "重点客户".into()),
                customer_id,
                product_id,
                unit_id: Some(6),
                type_id: rebate_types::NORMAL,
                rate_bps: 500,
                per_unit_cents: None,
                enabled: true,
                starts_on: None,
                ends_on: None,
            },
            "fixture",
            "manual",
        )
        .await
        .unwrap_err();
        assert!(
            error.1.message.contains("只有按客户指定商品"),
            "{scope}: {}",
            error.1.message
        );
    }
}

#[tokio::test]
async fn legacy_tier_json_without_units_still_deserializes() {
    let tiers: Vec<rebate_gift_rules::Tier> = serde_json::from_str(
        r#"[{"buy_quantity":10,"gift_product_id":2,"gift_quantity":1,"label":"旧档"}]"#,
    )
    .unwrap();
    assert_eq!(tiers.len(), 1);
    assert_eq!(tiers[0].buy_unit_id, None);
    assert_eq!(tiers[0].gift_unit_id, None);
    // 迁移后的旧库（tiers_json 无单位字段）读取不报错。
    let (state, identity) = rule_units_fixture().await;
    let mut conn = state.db.acquire().await.unwrap();
    sqlx::query(
        "INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,version,source,updated_by,updated_at)
         VALUES('all',NULL,1,0,?,1,1,'legacy','migrate','2026-01-01')",
    )
    .bind(r#"[{"buy_quantity":10,"gift_product_id":2,"gift_quantity":1,"label":"旧档"}]"#)
    .execute(&mut *conn)
    .await
    .unwrap();
    let snapshot = calculate(
        &state,
        &identity,
        &unit_rule_input(vec![unit_item(1, 7, 10)]),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap();
    assert_eq!(snapshot.lines.len(), 2);
    assert_eq!(snapshot.lines[1].unit_id, 8);
}

#[tokio::test]
async fn rebate_rules_migration_keeps_old_rows_and_allows_one_rule_per_unit() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    let dir = std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("migrations");
    let mut files = std::fs::read_dir(&dir)
        .unwrap()
        .map(|entry| entry.unwrap().path())
        .filter(|path| path.extension().is_some_and(|ext| ext == "sql"))
        .collect::<Vec<_>>();
    files.sort();
    for path in &files {
        let name = path.file_name().unwrap().to_str().unwrap();
        if name.starts_with("0021") {
            continue;
        }
        sqlx::raw_sql(&std::fs::read_to_string(path).unwrap())
            .execute(&db)
            .await
            .unwrap();
    }
    // 旧库里的类别返利没有单位字段；迁移后按「全部单位」处理且原值不变。
    sqlx::query(
        "INSERT INTO rebate_rules(scope,category,customer_id,product_id,type_id,rate_bps,per_unit_cents,enabled,starts_on,ends_on,version,source,updated_by,updated_at)
         VALUES('category','测试类别',NULL,NULL,1,100,NULL,1,NULL,NULL,1,'legacy','migrate','2026-01-01')",
    )
    .execute(&db)
    .await
    .unwrap();
    sqlx::raw_sql(&std::fs::read_to_string(dir.join("0021_rebate_rule_units.sql")).unwrap())
        .execute(&db)
        .await
        .unwrap();
    let unit: Option<i64> =
        sqlx::query_scalar("SELECT unit_id FROM rebate_rules WHERE scope='category'")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(unit, None);
    // 同一类别可以再给「件」「箱」各配一条，旧规则不冲突；同单位重复则被唯一索引拦下。
    for unit in [6, 7] {
        sqlx::query(
            "INSERT INTO rebate_rules(scope,category,unit_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
             SELECT scope,category,?,type_id,120,enabled,1,source,updated_by,updated_at FROM rebate_rules WHERE scope='category' AND unit_id IS NULL",
        )
        .bind(unit)
        .execute(&db)
        .await
        .unwrap();
    }
    let duplicate = sqlx::query(
        "INSERT INTO rebate_rules(scope,category,unit_id,type_id,rate_bps,enabled,version,source,updated_by,updated_at)
         SELECT scope,category,6,type_id,130,enabled,1,source,updated_by,updated_at FROM rebate_rules WHERE scope='category' AND unit_id IS NULL",
    )
    .execute(&db)
    .await;
    assert!(duplicate.is_err(), "同一类别同一单位只能保留一条规则");
    let rows: Vec<(Option<i64>, i64)> = sqlx::query_as(
        "SELECT unit_id,rate_bps FROM rebate_rules WHERE scope='category' ORDER BY COALESCE(unit_id,0)",
    )
    .fetch_all(&db)
    .await
    .unwrap();
    assert_eq!(rows, vec![(None, 100), (Some(6), 120), (Some(7), 120)]);
}

#[tokio::test]
async fn product_units_endpoint_lists_units_without_customer() {
    let (router, cookie, ..) = admin_app().await;
    let body = body_json(
        respond_with_cookie(
            &router,
            "/api/products/units?product_id=1",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(body["product_id"], 1);
    assert!(body["units"].is_array());
    // 演示档案只有一个默认单位，字典为空；键存在，前端据此显示「暂无单位」。
    assert!(body["default_unit_id"].is_null() || body["default_unit_id"].as_i64().is_some());

    // 非法商品 ID 直接拒绝，不要拿 0 去查档案。
    let response = respond_with_cookie(
        &router,
        "/api/products/units?product_id=0",
        None,
        Some(&cookie),
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
}

#[tokio::test]
async fn gift_rule_listing_keeps_unit_ids_of_each_tier() {
    let (router, cookie, ..) = admin_app().await;
    save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"customer","customer_id":1,"product_id":1,"tiers":[{
            "buy_unit_id": 7, "buy_quantity": 10, "gift_product_id": 2, "gift_unit_id": 8,
            "gift_quantity": 2, "label": "买 10 箱 送 2 包"
        }]}),
    )
    .await;
    let listed = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/gift-rules?search=禾川",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    let tier = &listed[0]["tiers"][0];
    // 列表要带回单位，否则前端编辑回显与摘要会丢「买 10 箱 送 2 包」。
    assert_eq!(tier["buy_unit_id"], 7);
    assert_eq!(tier["gift_unit_id"], 8);
}

// 业务类型下拉：Bridge 选项接口的进程内 60 秒缓存、refresh 透传与失败降级。
// 传输桩用静态计数/开关模拟 Bridge 的正常应答与故障。
static BUSINESS_TYPE_CALLS: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
static BUSINESS_TYPE_REFRESH_CALLS: std::sync::atomic::AtomicUsize =
    std::sync::atomic::AtomicUsize::new(0);
static BUSINESS_TYPE_BRIDGE_DOWN: std::sync::atomic::AtomicBool =
    std::sync::atomic::AtomicBool::new(false);

fn business_type_transport(path: &str, _: Value) -> Result<(StatusCode, Value)> {
    use std::sync::atomic::Ordering;
    assert!(
        path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options"),
        "意外的 Bridge 路径：{path}"
    );
    if BUSINESS_TYPE_BRIDGE_DOWN.load(Ordering::SeqCst) {
        return Err(Error(
            StatusCode::BAD_GATEWAY,
            "Bridge 合同添加页结构变化".into(),
        ));
    }
    if path.ends_with("refresh=1") {
        BUSINESS_TYPE_REFRESH_CALLS.fetch_add(1, Ordering::SeqCst);
    } else {
        BUSINESS_TYPE_CALLS.fetch_add(1, Ordering::SeqCst);
    }
    Ok((
        StatusCode::OK,
        json!({
            "ok": true,
            "dbname": "sysIcusIInheritIdIidI4102",
            "label": "业务类型",
            "options": [
                {"value": "正常", "label": "正常"},
                {"value": "赠送", "label": "赠送"},
                {"value": "促销", "label": "促销"}
            ],
            "fetched_at": if path.ends_with("refresh=1") { "2026-12-08T22:00:00+08:00" } else { "2026-12-08T21:30:00+08:00" },
            "stale": false
        }),
    ))
}

#[tokio::test]
async fn business_type_options_cache_degrades_and_passes_refresh_through() {
    use std::sync::atomic::Ordering;
    BUSINESS_TYPE_CALLS.store(0, Ordering::SeqCst);
    BUSINESS_TYPE_REFRESH_CALLS.store(0, Ordering::SeqCst);
    BUSINESS_TYPE_BRIDGE_DOWN.store(false, Ordering::SeqCst);
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "staff".into(),
            token: Some("zb-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let customer = auth
        .issue(Identity {
            username: "shop-1".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: auth::AccountAccess {
                customer_id: Some(1),
            },
        })
        .await;
    let router = app(
        AppState {
            db,
            catalog: catalog::test_catalog(business_type_transport),
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let cookie = format!("sales_session={token}");
    let customer_cookie = format!("sales_session={customer}");

    // 首次请求打 Bridge；60 秒内第二次直接命中进程内缓存。
    let first = body_json(
        respond_with_cookie(&router, "/api/business-type-options", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(first["options"].as_array().unwrap().len(), 3);
    assert_eq!(first["fetched_at"], "2026-12-08T21:30:00+08:00");
    assert_eq!(first.get("stale"), None);
    assert_eq!(first.get("degraded"), None);
    let second = body_json(
        respond_with_cookie(&router, "/api/business-type-options", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(second, first);
    assert_eq!(BUSINESS_TYPE_CALLS.load(Ordering::SeqCst), 1);

    // refresh=1 绕过缓存并透传 Bridge：拿到新的 fetched_at。
    let refreshed = body_json(
        respond_with_cookie(
            &router,
            "/api/business-type-options?refresh=1",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(refreshed["fetched_at"], "2026-12-08T22:00:00+08:00");
    assert_eq!(BUSINESS_TYPE_REFRESH_CALLS.load(Ordering::SeqCst), 1);

    // Bridge 故障：保留上次成功值并标 stale:true，HTTP 仍 200。
    BUSINESS_TYPE_BRIDGE_DOWN.store(true, Ordering::SeqCst);
    let stale = respond_with_cookie(
        &router,
        "/api/business-type-options?refresh=1",
        None,
        Some(&cookie),
    )
    .await;
    assert_eq!(stale.status(), StatusCode::OK);
    let stale = body_json(stale).await;
    assert_eq!(stale["stale"], true);
    assert_eq!(stale["fetched_at"], "2026-12-08T22:00:00+08:00");
    assert_eq!(stale["options"].as_array().unwrap().len(), 3);
    assert_eq!(stale.get("degraded"), None);

    // 客户视图不暴露该接口。
    let denied = respond_with_cookie(
        &router,
        "/api/business-type-options",
        None,
        Some(&customer_cookie),
    )
    .await;
    assert_eq!(denied.status(), StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn business_type_options_fall_back_to_normal_and_gift_when_bridge_never_succeeded() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "staff".into(),
            token: Some("zb-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let router = app(
        AppState {
            db,
            catalog: catalog::test_catalog(|_, _| {
                Err(Error(
                    StatusCode::BAD_GATEWAY,
                    "Bridge 合同添加页结构变化".into(),
                ))
            }),
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let cookie = format!("sales_session={token}");
    let response =
        respond_with_cookie(&router, "/api/business-type-options", None, Some(&cookie)).await;
    // 从没成功过也不能 5xx 挡开单：固定兜底正常/赠送，并标 degraded。
    assert_eq!(response.status(), StatusCode::OK);
    let body = body_json(response).await;
    assert_eq!(body["degraded"], true);
    assert_eq!(body.get("stale"), None);
    assert_eq!(
        body["options"],
        json!([
            {"value": "正常", "label": "正常"},
            {"value": "赠送", "label": "赠送"}
        ])
    );
}

#[tokio::test]
async fn business_type_options_are_refetched_after_cache_ttl_expires() {
    use std::sync::atomic::Ordering;
    static CALLS: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
    fn transport(path: &str, _: Value) -> Result<(StatusCode, Value)> {
        assert!(path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options"));
        let call = CALLS.fetch_add(1, Ordering::SeqCst) + 1;
        Ok((
            StatusCode::OK,
            json!({
                "ok": true,
                "options": [{"value": "正常", "label": "正常"}],
                "fetched_at": format!("2026-12-08T21:3{call}:00+08:00"),
                "stale": false
            }),
        ))
    }
    CALLS.store(0, Ordering::SeqCst);
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "staff".into(),
            token: Some("zb-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let catalog = catalog::test_catalog(transport);
    // 生产 TTL 固定 60 秒；单测把 TTL 调成 0，验证过期后会重新向 Bridge 取值。
    catalog.set_business_type_options_ttl(0);
    let router = app(
        AppState {
            db,
            catalog,
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let cookie = format!("sales_session={token}");
    let first = body_json(
        respond_with_cookie(&router, "/api/business-type-options", None, Some(&cookie)).await,
    )
    .await;
    let second = body_json(
        respond_with_cookie(&router, "/api/business-type-options", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(CALLS.load(Ordering::SeqCst), 2);
    assert_ne!(first["fetched_at"], second["fetched_at"]);
}

// 合同头业务类型已从产品口径移除：旧值可反序列化，但不再走白名单校验。
#[tokio::test]
async fn header_business_type_is_not_validated_anymore() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items.truncate(1);
    input.header.business_type = "历史头业务类型".into();
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("合同头业务类型不再校验，不应拒绝");
    assert_eq!(snapshot.header.business_type, "历史头业务类型");
}

// 每行业务类型：输入行值进快照并按行保留；未显式传值时不写字段，读取时回退默认值。
#[tokio::test]
async fn order_snapshot_keeps_per_line_business_type_and_omits_absent_values() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([None, None]);
    input.items[0].business_type = Some(" 促销 ".into());
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("试算应成功");
    assert_eq!(snapshot.lines[0].business_type.as_deref(), Some("促销"));
    assert_eq!(snapshot.lines[1].business_type, None);

    let text = serde_json::to_string(&snapshot).unwrap();
    let restored: Snapshot = serde_json::from_str(&text).unwrap();
    assert_eq!(restored.lines[0].business_type.as_deref(), Some("促销"));
    assert_eq!(restored.lines[1].business_type, None);
}

// 业务类型文本非法（控制字符）在生成快照前直接 400，不进入行级降级。
#[tokio::test]
async fn invalid_line_business_type_is_rejected_before_snapshot() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([None, None]);
    input.items[0].business_type = Some("促销\u{0}".into());
    let error = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .err()
        .expect("非法业务类型必须在生成快照前拒绝");
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert!(error.1.contains("业务类型"), "{}", error.1);
}

// 手工搭赠行可以显式改业务类型：行值进快照，未传时保持 None（写入回退「赠送」）。
#[tokio::test]
async fn manual_gift_business_type_is_kept_on_the_gift_line() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([None, None]);
    input.manual_terms = Some(manual_terms::Terms {
        reason: "搭赠行业务类型手工调整".into(),
        prices: Vec::new(),
        gifts: vec![manual_terms::Gift {
            product_id: 2,
            quantity: 1,
            source_product_id: Some(1),
            business_type: Some("样品".into()),
            ..Default::default()
        }],
    });
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("试算应成功");
    let manual = snapshot
        .lines
        .iter()
        .find(|line| line.rule_source.as_deref() == Some("manual"))
        .expect("应生成手工搭赠行");
    assert!(manual.gift);
    assert_eq!(manual.business_type.as_deref(), Some("样品"));
}

// P1：不在智邦选项列表内的行值在生成快照前直接 400，并指明非法值。
#[tokio::test]
async fn business_type_not_in_options_is_rejected_before_snapshot() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = two_line_input([None, None]);
    input.items[0].business_type = Some("非法选项PROOF".into());
    let error = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .err()
        .expect("非选项值必须在生成快照前拒绝");
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert!(error.1.contains("非法选项PROOF"), "{}", error.1);
    assert!(error.1.contains("不在智邦当前可选项内"), "{}", error.1);
}

// P1：从未成功拉到选项（degraded）时只允许配置的正常/赠送默认值。
#[tokio::test]
async fn degraded_business_type_options_only_allow_normal_and_gift_defaults() {
    fn degraded_catalog() -> Catalog {
        catalog::test_catalog_unit_fields(|path, _| {
            if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
                return Err(Error(StatusCode::BAD_GATEWAY, "Bridge 不可用".into()));
            }
            if path.starts_with("/v1/price-schemes/lookup") {
                return Ok((StatusCode::OK, miss_lookup_response()));
            }
            if path.ends_with("/custom/list.asp") {
                return Ok((StatusCode::OK, customer_list_row()));
            }
            Ok((StatusCode::OK, two_product_unit_table()))
        })
    }
    let (state, identity) = two_product_state(degraded_catalog()).await;
    let mut rejected = two_line_input([None, None]);
    rejected.items[0].business_type = Some("促销".into());
    let error = calculate(&state, &identity, &rejected, catalog::CatalogRead::Cached)
        .await
        .err()
        .expect("degraded 时非默认值必须拒绝");
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert!(error.1.contains("当前无法校验业务类型选项"), "{}", error.1);
    assert!(error.1.contains("促销"), "{}", error.1);
    assert!(error.1.contains("正常/赠送"), "{}", error.1);

    for allowed in ["正常", "赠送"] {
        let mut input = two_line_input([None, None]);
        input.items[0].business_type = Some(allowed.into());
        let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
            .await
            .unwrap_or_else(|error| panic!("{allowed} 应被允许：{}", error.1));
        assert_eq!(snapshot.lines[0].business_type.as_deref(), Some(allowed));
    }

    // 退回重提：原订单快照里记录过「促销」已通过校验，即使当前选项服务不可用，
    // 原值也应原样通过（客户端新改的值仍走上面的严格校验）。
    let historical = std::collections::BTreeSet::from(["促销".to_owned()]);
    let snapshot = calculate_with_history(
        &state,
        &identity,
        &rejected,
        catalog::CatalogRead::Cached,
        &historical,
    )
    .await
    .expect("历史已校验值应在选项不可用时放行");
    assert_eq!(snapshot.lines[0].business_type.as_deref(), Some("促销"));
    assert_eq!(
        snapshot.lines[0].business_type_verified.as_deref(),
        Some("促销")
    );
}

// P2：客户传入的业务类型被忽略；客户快照与派生合同预览都不暴露该字段。
#[tokio::test]
async fn customer_quote_and_order_detail_hide_line_business_type() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let login = auth
        .issue(Identity {
            username: "shop-7".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: auth::AccountAccess {
                customer_id: Some(7),
            },
        })
        .await;
    let catalog = catalog::with_contract_write(
        two_product_unit_catalog(),
        json!({"business_type": "sysIcusIInheritIdIidI4102"}),
    );
    let router = app(
        AppState {
            db,
            catalog,
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let cookie = format!("sales_session={login}");
    let mut input = two_line_input([None, None]);
    input.items[0].business_type = Some("促销".into());

    let quote = body_json(
        respond_with_cookie(
            &router,
            "/api/quote",
            Some(serde_json::to_value(&input).unwrap()),
            Some(&cookie),
        )
        .await,
    )
    .await;
    for line in quote["lines"].as_array().unwrap() {
        assert!(line.get("business_type").is_none(), "{line}");
        assert!(line["contract_detail"]["business_type"].is_null(), "{line}");
    }

    let mut create = serde_json::to_value(&input).unwrap();
    create["expected"] = quote.clone();
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap();
    let detail = body_json(
        respond_with_cookie(&router, &format!("/api/orders/{id}"), None, Some(&cookie)).await,
    )
    .await;
    for line in detail["snapshot"]["lines"].as_array().unwrap() {
        assert!(line.get("business_type").is_none(), "{line}");
    }
}

// P2：冷启动失败做负缓存，并发请求只抓一次上游；负缓存过期后重试。
#[tokio::test]
async fn cold_start_option_failures_are_negatively_cached_for_concurrent_callers() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    static CALLS: AtomicUsize = AtomicUsize::new(0);
    CALLS.store(0, Ordering::SeqCst);
    let catalog = catalog::test_catalog(|path, _| {
        assert!(path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options"));
        CALLS.fetch_add(1, Ordering::SeqCst);
        Err(Error(StatusCode::BAD_GATEWAY, "Bridge 不可用".into()))
    });
    let (first, second, third, fourth) = tokio::join!(
        catalog.business_type_options(false),
        catalog.business_type_options(false),
        catalog.business_type_options(false),
        catalog.business_type_options(false),
    );
    for options in [first, second, third, fourth] {
        assert!(options.degraded);
        assert_eq!(options.options.len(), 2);
    }
    assert_eq!(CALLS.load(Ordering::SeqCst), 1, "并发请求应共享一次失败");

    catalog.set_business_type_options_failure_ttl(0);
    assert!(catalog.business_type_options(false).await.degraded);
    assert_eq!(CALLS.load(Ordering::SeqCst), 2, "负缓存过期后应重试");
}

// P2：热切换 Bridge 地址时清空选项缓存，避免旧实例选项成为新实例的 stale 值。
#[tokio::test]
async fn switching_bridge_address_clears_business_type_option_cache() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    static CALLS: AtomicUsize = AtomicUsize::new(0);
    CALLS.store(0, Ordering::SeqCst);
    let catalog = catalog::test_catalog(|path, _| {
        assert!(path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options"));
        CALLS.fetch_add(1, Ordering::SeqCst);
        Ok((StatusCode::OK, business_type_options_response()))
    });
    assert!(!catalog.business_type_options(false).await.degraded);
    assert_eq!(CALLS.load(Ordering::SeqCst), 1);
    catalog
        .set_zhibang_url("http://127.0.0.1:9000")
        .await
        .unwrap();
    assert!(!catalog.business_type_options(false).await.degraded);
    assert_eq!(CALLS.load(Ordering::SeqCst), 2, "切换地址后应重新拉取");
}

// P1：最近一次成功（stale 回退）的选项列表仍用于成员校验，不能因为上游暂时失败
// 就把所有非默认值拒掉。
#[tokio::test]
async fn stale_business_type_options_still_validate_line_values() {
    use std::sync::atomic::{AtomicBool, Ordering};
    static FAIL: AtomicBool = AtomicBool::new(false);
    FAIL.store(false, Ordering::SeqCst);
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
            if FAIL.load(Ordering::SeqCst) {
                return Err(Error(StatusCode::BAD_GATEWAY, "Bridge 暂时不可用".into()));
            }
            return Ok((StatusCode::OK, business_type_options_response()));
        }
        if path.starts_with("/v1/price-schemes/lookup") {
            return Ok((StatusCode::OK, miss_lookup_response()));
        }
        if path.ends_with("/custom/list.asp") {
            return Ok((StatusCode::OK, customer_list_row()));
        }
        Ok((StatusCode::OK, two_product_unit_table()))
    });
    // 成功一次 → 缓存过期后上游失败 → stale 旧值仍含「促销」。
    catalog.set_business_type_options_ttl(0);
    assert!(!catalog.business_type_options(false).await.degraded);
    FAIL.store(true, Ordering::SeqCst);
    let stale = catalog.business_type_options(false).await;
    assert!(stale.stale);
    assert!(!stale.degraded);
    assert!(stale.options.iter().any(|option| option.value == "促销"));

    let (state, identity) = two_product_state(catalog).await;
    let mut input = two_line_input([None, None]);
    input.items[0].business_type = Some("促销".into());
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .expect("stale 上次成功列表内的值应允许提交");
    assert_eq!(snapshot.lines[0].business_type.as_deref(), Some("促销"));
}

// P2：最近成功选项持久化到 system_settings；进程重启/换 Bridge 后缓存丢失，
// 仍能用持久化列表做 stale 校验，历史合法「促销」不被拒。
#[tokio::test]
async fn successful_business_type_options_persist_across_restart() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let success = AppState {
        db: db.clone(),
        catalog: catalog::test_catalog(|path, _| {
            assert!(path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options"));
            Ok((StatusCode::OK, business_type_options_response()))
        }),
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let fresh = business_type_options_for_state(&success, false).await;
    assert!(!fresh.degraded);
    assert!(fresh.from_upstream);
    assert!(fresh.options.iter().any(|option| option.value == "促销"));
    assert!(
        zhibang_settings::stored(&db, BUSINESS_TYPE_OPTIONS_SETTING_KEY)
            .await
            .unwrap()
            .is_some(),
        "成功列表应写入 system_settings"
    );

    // 新的 Catalog 进程内缓存为空，且 Bridge 选项接口故障；持久化列表兜底。
    let restarted = AppState {
        db,
        catalog: catalog::test_catalog(|_, _| {
            Err(Error(StatusCode::BAD_GATEWAY, "Bridge 选项接口故障".into()))
        }),
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let stale = business_type_options_for_state(&restarted, false).await;
    assert!(!stale.degraded);
    assert!(stale.stale);
    assert!(stale.options.iter().any(|option| option.value == "促销"));
    assert!(stale.fetched_at.is_some());
    validate_business_type_value_list(&restarted, &["促销".to_owned()], &Default::default())
        .await
        .expect("持久化的历史成功列表应允许促销");
}

// P1：审核/补建前校验实际快照；历史标记一致的值放行，被篡改成非法值的拒绝。
#[tokio::test]
async fn snapshot_business_type_validation_rejects_dirty_history_but_keeps_verified_values() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog: catalog::test_catalog(|path, _| {
            assert!(path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options"));
            Ok((StatusCode::OK, business_type_options_response()))
        }),
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let snapshot = |value: &str, verified: Option<&str>| -> Snapshot {
        let mut line = json!({
            "product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "箱",
            "quantity": 1, "price_cents": 1200, "gift": false,
            "business_type": value
        });
        if let Some(verified) = verified {
            line["business_type_verified"] = json!(verified);
        }
        serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 1200,
            "lines": [line]
        }))
        .unwrap()
    };
    // 旧快照被改成列表外非法值：审核/补建前必须拒绝。
    let dirty = snapshot("非法选项PROOF", None);
    let error = match validate_snapshot_business_types(&state, &dirty).await {
        Ok(_) => panic!("脏快照必须拒绝"),
        Err(error) => error,
    };
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert!(error.1.contains("非法选项PROOF"), "{}", error.1);
    // 服务端记录过该值已通过校验：原样审核/补建放行。
    validate_snapshot_business_types(&state, &snapshot("促销", Some("促销")))
        .await
        .expect("历史已校验值应放行");
    // 标记与当前值不一致（被改过）仍按当前选项校验：列表外值拒绝。
    let tampered = snapshot("非法选项PROOF", Some("促销"));
    assert!(
        validate_snapshot_business_types(&state, &tampered)
            .await
            .is_err()
    );
}

async fn insert_rebate_rule(db: &SqlitePool, customer_id: i64, product_id: i64, rate_bps: i64) {
    sqlx::query(
        "INSERT INTO rebate_rules
         (scope,customer_id,product_id,type_id,rate_bps,per_unit_cents,enabled,
          version,source,updated_by,updated_at)
         VALUES('customer_product',?,?,1,?,NULL,1,1,'manual','fixture','2026-12-09T00:00:00+08:00')",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(rate_bps)
    .execute(db)
    .await
    .unwrap();
}

async fn insert_gift_rule(
    db: &SqlitePool,
    product_id: i64,
    buy_unit_id: i64,
    gift_product_id: i64,
    gift_unit_id: Option<i64>,
) {
    let tiers = json!([{
        "buy_quantity": 5,
        "gift_product_id": gift_product_id,
        "gift_quantity": 1,
        "label": "满5赠1",
        "repeat": false,
        "buy_unit_id": buy_unit_id,
        "gift_unit_id": gift_unit_id,
    }])
    .to_string();
    sqlx::query(
        "INSERT INTO gift_rules_v2
         (scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,
          version,source,updated_by,updated_at)
         VALUES('all',NULL,?,0,?,1,1,'product_default','fixture','2026-12-09T00:00:00+08:00')",
    )
    .bind(product_id)
    .bind(tiers)
    .execute(db)
    .await
    .unwrap();
}

/// 返利与搭赠只看业务类型：正常/促销/样品/赠送 四行都满足返利与满赠档位，
/// 但只有正常行有行返利、只有正常行触发自动搭赠。
#[tokio::test]
async fn only_normal_business_type_lines_earn_rebate_and_gifts() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    insert_rebate_rule(&state.db, 7, 1, 1000).await;
    insert_gift_rule(&state.db, 1, 368, 2, Some(368)).await;
    let mut input = two_line_input([Some(368), Some(368)]);
    input.items = ["正常", "促销", "样品", "赠送"]
        .into_iter()
        .map(|business_type| Item {
            product_id: 1,
            quantity: 5,
            unit_id: Some(368),
            business_type: Some(business_type.into()),
            ..Default::default()
        })
        .collect();
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("{}", error.1));
    assert_eq!(
        snapshot.lines.len(),
        5,
        "4 条销售行 + 仅正常行触发的 1 条搭赠行"
    );
    let line = |business_type: &str| {
        snapshot
            .lines
            .iter()
            .find(|line| line.business_type.as_deref() == Some(business_type))
            .unwrap_or_else(|| panic!("缺少业务类型 {business_type} 的行"))
    };
    assert_eq!(line("正常").rebate_cents, Some(7_500));
    assert_eq!(line("促销").rebate_cents, Some(0));
    assert_eq!(line("样品").rebate_cents, Some(0));
    // 赠送行本身是赠品，行返利留空；合同按 0.00 写。
    assert_eq!(line("赠送").rebate_cents, None);
    let gifts = snapshot
        .lines
        .iter()
        .filter(|line| line.line_origin.as_deref() == Some("rule_gift"))
        .collect::<Vec<_>>();
    assert_eq!(gifts.len(), 1, "只有正常行能触发自动搭赠");
    assert_eq!(gifts[0].product_id, 2);
    assert_eq!(gifts[0].quantity, 1);
    assert_eq!(snapshot.rebate_by_type.get(&1), Some(&7_500));
    assert_eq!(snapshot.rebate_cents, Some(7_500));
    assert_eq!(
        snapshot.total_cents, 225_000,
        "赠品行不计金额，返利不影响应收"
    );

    let contract_catalog = catalog::with_contract_write(
        two_product_unit_catalog(),
        json!({
            "business_type": "sysIcusIInheritIdIidI4102",
            "rebate_unit": "sysIcusIInheritIdIidI4092",
            "rebate_total": "sysIcusIInheritIdIidI4093",
        }),
    );
    let settings = contract_catalog
        .contract_write_settings()
        .expect("测试合同配置应有效");
    let detail = |line: &Line| settings.detail_bridge_values(line, &snapshot);
    let normal = detail(line("正常"));
    assert_eq!(normal["sysIcusIInheritIdIidI4092"], "15.00");
    assert_eq!(normal["sysIcusIInheritIdIidI4093"], "75.00");
    for business_type in ["促销", "样品", "赠送"] {
        let values = detail(line(business_type));
        assert_eq!(
            values["sysIcusIInheritIdIidI4092"], "0.00",
            "{business_type} 行不应有单件返利"
        );
        assert_eq!(
            values["sysIcusIInheritIdIidI4093"], "0.00",
            "{business_type} 行不应有合计返利"
        );
    }
    let gift = detail(gifts[0]);
    assert_eq!(gift["sysIcusIInheritIdIidI4092"], "0.00");
    assert_eq!(gift["sysIcusIInheritIdIidI4093"], "0.00");
}

/// 0 元样品行不生成自动搭赠、不计返利；把该行改成正常价正常行后，
/// 同一份规则仍按行产生 1 条赠品（规则按行匹配，不跨行汇总数量）。
#[tokio::test]
async fn zero_price_sample_line_generates_no_gift_and_no_rebate() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    insert_rebate_rule(&state.db, 7, 1, 1000).await;
    insert_rebate_rule(&state.db, 7, 2, 1000).await;
    insert_gift_rule(&state.db, 1, 368, 2, Some(368)).await;
    insert_gift_rule(&state.db, 2, 369, 1, Some(368)).await;
    let input = |sample_as_normal: bool| {
        let mut input = two_line_input([Some(368), Some(369)]);
        input.items = (0..4)
            .map(|_| Item {
                product_id: 1,
                quantity: 1,
                unit_id: Some(368),
                business_type: Some("正常".into()),
                ..Default::default()
            })
            .collect();
        input.items.push(if sample_as_normal {
            Item {
                product_id: 1,
                quantity: 5,
                unit_id: Some(368),
                business_type: Some("正常".into()),
                ..Default::default()
            }
        } else {
            Item {
                product_id: 2,
                quantity: 5,
                unit_id: Some(369),
                business_type: Some("样品".into()),
                ..Default::default()
            }
        });
        input
    };
    let sample = calculate(
        &state,
        &identity,
        &input(false),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap_or_else(|error| panic!("{}", error.1));
    assert_eq!(sample.lines.len(), 5, "样品行数量达到门槛也不产生赠品");
    assert!(
        sample
            .lines
            .iter()
            .all(|line| line.line_origin.as_deref() != Some("rule_gift")),
        "0 元样品行不能作为搭赠来源"
    );
    let sample_line = sample
        .lines
        .iter()
        .find(|line| line.business_type.as_deref() == Some("样品"))
        .expect("样品行应保留在快照里");
    assert_eq!(sample_line.price_cents, 0);
    assert_eq!(sample_line.rebate_cents, Some(0));
    assert_eq!(sample.rebate_by_type.get(&1), Some(&6_000));
    assert_eq!(sample.rebate_cents, Some(6_000));

    let priced = calculate(
        &state,
        &identity,
        &input(true),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap_or_else(|error| panic!("{}", error.1));
    assert_eq!(priced.lines.len(), 6, "改成正常行后仍按原规则产生 1 条赠品");
    let gifts = priced
        .lines
        .iter()
        .filter(|line| line.line_origin.as_deref() == Some("rule_gift"))
        .collect::<Vec<_>>();
    assert_eq!(gifts.len(), 1);
    assert_eq!(gifts[0].product_id, 2);
    assert_eq!(gifts[0].quantity, 1);
    assert_eq!(gifts[0].price_cents, 0);
    assert_eq!(priced.rebate_by_type.get(&1), Some(&13_500));
    assert_eq!(priced.rebate_cents, Some(13_500));
}

async fn business_type_rules_router() -> (Router, String) {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut identity = identity;
    identity.admin = true;
    // 本地测试身份不经过 accounts 角色覆盖，直接保留管理员审核权限。
    identity.token = None;
    insert_rebate_rule(&state.db, 7, 1, 1000).await;
    insert_rebate_rule(&state.db, 7, 2, 1000).await;
    insert_gift_rule(&state.db, 1, 368, 2, Some(368)).await;
    insert_gift_rule(&state.db, 2, 369, 1, Some(368)).await;
    let auth = state.auth.clone();
    let token = auth.issue(identity).await;
    let router = app(state, PathBuf::from("web/dist"));
    (router, format!("sales_session={token}"))
}

fn business_type_rules_input() -> Value {
    json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 7,
        "header": {"invoice_type": "自定义单据票种", "invoice_tax_rate": 13},
        "items": [
            {"product_id": 1, "quantity": 5, "unit_id": 368, "row_key": "normal-row",
             "business_type": "正常"},
            {"product_id": 2, "quantity": 5, "unit_id": 369, "row_key": "sample-row",
             "business_type": "样品"}
        ]
    })
}

/// 只比较会影响返利/搭赠结论的字段，便于草稿、复制、退回重提逐项对齐。
fn business_type_rules_summary(quote: &Value) -> Value {
    let lines = quote["lines"]
        .as_array()
        .expect("试算结果应包含明细行")
        .iter()
        .map(|line| {
            json!({
                "product_id": line["product_id"],
                "business_type": line["business_type"],
                "gift": line["gift"],
                "quantity": line["quantity"],
                "price_cents": line["price_cents"],
                "rebate_cents": line["rebate_cents"],
                "line_origin": line["line_origin"],
            })
        })
        .collect::<Vec<_>>();
    json!({
        "total_cents": quote["total_cents"],
        "rebate_cents": quote["rebate_cents"],
        "rebate_by_type": quote["rebate_by_type"],
        "lines": lines,
    })
}

/// 草稿保存/恢复后重新试算，业务类型、行返利和自动搭赠结论必须不变。
#[tokio::test]
async fn draft_restore_keeps_business_type_rebate_and_gift_rules() {
    let (router, cookie) = business_type_rules_router().await;
    let input = business_type_rules_input();
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    assert_eq!(quote["lines"].as_array().unwrap().len(), 3);
    assert_eq!(
        quote["lines"]
            .as_array()
            .unwrap()
            .iter()
            .filter(|line| line["line_origin"] == "rule_gift")
            .count(),
        1,
        "只有正常行触发搭赠"
    );
    let sample_line = quote["lines"]
        .as_array()
        .unwrap()
        .iter()
        .find(|line| line["business_type"] == "样品")
        .expect("样品行应保留");
    assert_eq!(sample_line["rebate_cents"], 0);
    assert_eq!(sample_line["price_cents"], 0);

    let id = Uuid::new_v4();
    let draft = json!({
        "header": input["header"],
        "customer_id": 7,
        "customer_name": "单位客户",
        "address": "",
        "delivery_method": "pickup",
        "freight_mode": null,
        "remark": "",
        "items": [
            {"product_id": 1, "quantity": 5, "unit_id": 368, "row_key": "normal-row",
             "business_type": "正常", "name": "原点荠菜卷", "code": "3.05.001.0001", "unit": "件"},
            {"product_id": 2, "quantity": 5, "unit_id": 369, "row_key": "sample-row",
             "business_type": "样品", "name": "原点芹菜卷", "code": "3.05.001.0002", "unit": "包"}
        ],
        "manual_terms": null
    });
    let path = format!("/api/order-drafts/{id}");
    body_json(
        put_with_cookie(
            &router,
            &path,
            json!({"revision": null, "draft": draft}),
            &cookie,
        )
        .await,
    )
    .await;
    let loaded = body_json(respond_with_cookie(&router, &path, None, Some(&cookie)).await).await;
    assert_eq!(loaded["draft"]["items"][0]["business_type"], "正常");
    assert_eq!(loaded["draft"]["items"][1]["business_type"], "样品");
    assert_eq!(loaded["draft"]["items"][1]["quantity"], 5);

    let mut restored = loaded["draft"].clone();
    restored["request_id"] = json!(Uuid::new_v4().to_string());
    let restored_quote =
        body_json(respond_with_cookie(&router, "/api/quote", Some(restored), Some(&cookie)).await)
            .await;
    assert_eq!(
        business_type_rules_summary(&restored_quote),
        business_type_rules_summary(&quote)
    );
}

/// 复制开单（从快照销售行重建输入）和退回重提都必须得到同样的返利/搭赠结论。
#[tokio::test]
async fn copy_and_resubmit_keep_business_type_rebate_and_gift_rules() {
    let (router, cookie) = business_type_rules_router().await;
    let input = business_type_rules_input();
    let quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(input.clone()), Some(&cookie)).await,
    )
    .await;
    assert_eq!(quote["lines"].as_array().unwrap().len(), 3);
    assert_eq!(quote["rebate_cents"], 7_500);
    assert_eq!(quote["rebate_by_type"], json!({"1": 7500}));

    let item_from_line = |line: &Value| {
        json!({
            "product_id": line["product_id"],
            "quantity": line["quantity"],
            "row_key": line["row_key"],
            "unit_id": line["unit_id"],
            "business_type": line["business_type"],
            "note": line["note"],
            "points": line["points"],
            "freight_unit_cents": line["freight_unit_cents"],
        })
    };
    // 自动搭赠行在提交时按规则重算，复制输入只带销售行，避免把赠品行当正常行再送一遍。
    let copied_items = quote["lines"]
        .as_array()
        .unwrap()
        .iter()
        .filter(|line| line["line_origin"] != "rule_gift")
        .map(item_from_line)
        .collect::<Vec<_>>();
    let copied = json!({
        "request_id": Uuid::new_v4().to_string(),
        "customer_id": 7,
        "header": quote["header"],
        "items": copied_items,
        "manual_terms": quote["manual_terms"],
    });
    let copied_quote = body_json(
        respond_with_cookie(&router, "/api/quote", Some(copied.clone()), Some(&cookie)).await,
    )
    .await;
    assert_eq!(
        business_type_rules_summary(&copied_quote),
        business_type_rules_summary(&quote),
        "复制后返利与搭赠结论不变"
    );

    let mut create = input;
    create["expected"] = quote.clone();
    let created =
        body_json(respond_with_cookie(&router, "/api/orders", Some(create), Some(&cookie)).await)
            .await;
    let id = created["order"]["id"].as_str().unwrap().to_owned();
    let root = format!("/api/orders/{id}");
    assert_eq!(created["snapshot"]["rebate_cents"], 7_500);
    assert_eq!(
        created["snapshot"]["lines"]
            .as_array()
            .unwrap()
            .iter()
            .filter(|line| line["line_origin"] == "rule_gift")
            .count(),
        1
    );

    let returned = body_json(
        respond_with_cookie(
            &router,
            &format!("{root}/actions"),
            Some(json!("return")),
            Some(&cookie),
        )
        .await,
    )
    .await;
    let revision = returned["order"]["return_revision"].as_i64().unwrap();
    let mut revise = copied;
    revise["request_id"] = json!(Uuid::new_v4().to_string());
    revise["expected"] = copied_quote;
    let resubmitted = body_json(
        respond_with_cookie(
            &router,
            &format!("{root}/resubmit"),
            Some(json!({"return_revision": revision, "input": revise})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(
        business_type_rules_summary(&resubmitted["snapshot"]),
        business_type_rules_summary(&quote),
        "退回重提后返利与搭赠结论不变"
    );
}

// 物流公司下拉：Bridge 档案接口的 300 秒缓存、refresh 透传、失败降级与取值校验。
static LOGISTICS_CALLS: std::sync::atomic::AtomicUsize = std::sync::atomic::AtomicUsize::new(0);
static LOGISTICS_REFRESH_CALLS: std::sync::atomic::AtomicUsize =
    std::sync::atomic::AtomicUsize::new(0);
static LOGISTICS_BRIDGE_DOWN: std::sync::atomic::AtomicBool =
    std::sync::atomic::AtomicBool::new(false);
// 这些用例共享上面的计数器与开关，必须串行执行，避免并行测试互相重置状态。
static LOGISTICS_TEST_LOCK: tokio::sync::Mutex<()> = tokio::sync::Mutex::const_new(());

fn logistics_transport(path: &str, _: Value) -> Result<(StatusCode, Value)> {
    use std::sync::atomic::Ordering;
    assert!(
        path.starts_with("/v1/logistics-companies?enabled_only=1"),
        "意外的 Bridge 路径：{path}"
    );
    if path.ends_with("refresh=1") {
        LOGISTICS_REFRESH_CALLS.fetch_add(1, Ordering::SeqCst);
    } else {
        LOGISTICS_CALLS.fetch_add(1, Ordering::SeqCst);
    }
    if LOGISTICS_BRIDGE_DOWN.load(Ordering::SeqCst) {
        return Err(Error(
            StatusCode::BAD_GATEWAY,
            "Bridge 未部署物流公司接口".into(),
        ));
    }
    let mut response = logistics_companies_response();
    response["fetched_at"] = json!(if path.ends_with("refresh=1") {
        "2026-12-09T22:00:00+08:00"
    } else {
        "2026-12-09T21:00:00+08:00"
    });
    Ok((StatusCode::OK, response))
}

#[tokio::test]
async fn logistics_companies_cache_degrades_and_passes_refresh_through() {
    use std::sync::atomic::Ordering;
    let _guard = LOGISTICS_TEST_LOCK.lock().await;
    LOGISTICS_CALLS.store(0, Ordering::SeqCst);
    LOGISTICS_REFRESH_CALLS.store(0, Ordering::SeqCst);
    LOGISTICS_BRIDGE_DOWN.store(false, Ordering::SeqCst);
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "staff".into(),
            token: Some("zb-token".into()),
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let customer = auth
        .issue(Identity {
            username: "shop-1".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: auth::AccountAccess {
                customer_id: Some(1),
            },
        })
        .await;
    let catalog = catalog::test_catalog(logistics_transport);
    catalog.set_logistics_companies_failure_ttl(15);
    // 本用例验证 refresh 透传，关掉限频；限频另有专门用例。
    catalog.set_logistics_companies_refresh_interval(0);
    let router = app(
        AppState {
            db,
            catalog: catalog.clone(),
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let cookie = format!("sales_session={token}");
    let customer_cookie = format!("sales_session={customer}");

    // 首次请求打 Bridge；只返回启用的公司，停用和空名行被过滤。
    let first = body_json(
        respond_with_cookie(&router, "/api/logistics-companies", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(
        first["options"],
        json!([
            {"value": "顺丰速运", "label": "顺丰速运"},
            {"value": "京东物流", "label": "京东物流"},
            {"value": "自有车队", "label": "自有车队"}
        ])
    );
    assert_eq!(first["fetched_at"], "2026-12-09T21:00:00+08:00");
    assert_eq!(first.get("stale"), None);
    assert_eq!(first.get("degraded"), None);
    let second = body_json(
        respond_with_cookie(&router, "/api/logistics-companies", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(second, first);
    assert_eq!(LOGISTICS_CALLS.load(Ordering::SeqCst), 1);

    // TTL 到期后重新打 Bridge（默认 300 秒，这里压到 0 触发重取）。
    catalog.set_logistics_companies_ttl(0);
    let refetched = body_json(
        respond_with_cookie(&router, "/api/logistics-companies", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(refetched, first);
    assert_eq!(LOGISTICS_CALLS.load(Ordering::SeqCst), 2);

    // refresh=1 绕过缓存并透传 Bridge。
    let refreshed = body_json(
        respond_with_cookie(
            &router,
            "/api/logistics-companies?refresh=1",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(refreshed["fetched_at"], "2026-12-09T22:00:00+08:00");
    assert_eq!(LOGISTICS_REFRESH_CALLS.load(Ordering::SeqCst), 1);

    // Bridge 故障：保留上次成功值并标 stale:true，HTTP 仍 200。
    LOGISTICS_BRIDGE_DOWN.store(true, Ordering::SeqCst);
    let stale = respond_with_cookie(
        &router,
        "/api/logistics-companies?refresh=1",
        None,
        Some(&cookie),
    )
    .await;
    assert_eq!(stale.status(), StatusCode::OK);
    let stale = body_json(stale).await;
    assert_eq!(stale["stale"], true);
    assert_eq!(stale["fetched_at"], "2026-12-09T22:00:00+08:00");
    assert_eq!(stale["options"].as_array().unwrap().len(), 3);
    assert!(stale["degraded"].is_null() || stale.get("degraded").is_none());

    // 与业务类型选项一致：客户账号不提供物流公司下拉，读接口要求员工权限。
    let denied = respond_with_cookie(
        &router,
        "/api/logistics-companies",
        None,
        Some(&customer_cookie),
    )
    .await;
    assert_eq!(denied.status(), StatusCode::FORBIDDEN);
}

#[tokio::test]
async fn logistics_companies_degrade_to_empty_list_when_bridge_never_succeeded() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "staff".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let router = app(
        AppState {
            db,
            catalog: catalog::test_catalog(|_, _| {
                Err(Error(StatusCode::NOT_FOUND, "Bridge 未提供该接口".into()))
            }),
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let cookie = format!("sales_session={token}");
    let response =
        respond_with_cookie(&router, "/api/logistics-companies", None, Some(&cookie)).await;
    // 从没成功过也不能 5xx 挡开单：空列表 + degraded，前端只提示不阻断。
    assert_eq!(response.status(), StatusCode::OK);
    let body = body_json(response).await;
    assert_eq!(body["degraded"], true);
    assert_eq!(body["options"], json!([]));
    assert!(body.get("stale").is_none());
}

/// 空档案按失败处理（回退上次成功值或降级），不能把「没有公司」当成可用列表。
#[tokio::test]
async fn empty_logistics_archive_is_a_degraded_failure() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "staff".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let router = app(
        AppState {
            db,
            catalog: catalog::test_catalog(|path, _| {
                assert!(path.starts_with("/v1/logistics-companies"));
                Ok((StatusCode::OK, json!({"ok": true, "companies": []})))
            }),
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::new(),
    );
    let cookie = format!("sales_session={token}");
    let body = body_json(
        respond_with_cookie(&router, "/api/logistics-companies", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(body["degraded"], true);
    assert_eq!(body["options"], json!([]));
}

fn delivery_input(company: &str) -> OrderInput {
    let mut input = two_line_input([Some(368), Some(368)]);
    input.delivery_method = Some(DeliveryMethod::Delivery);
    input.address = "上海市测试路 1 号".into();
    input.logistics_company = Some(company.into());
    input
}

#[tokio::test]
async fn logistics_company_is_stored_on_delivery_and_cleared_on_pickup() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let snapshot = calculate(
        &state,
        &identity,
        &delivery_input("顺丰速运"),
        catalog::CatalogRead::Cached,
    )
    .await
    .unwrap_or_else(|error| panic!("{}", error.1));
    assert_eq!(snapshot.logistics_company.as_deref(), Some("顺丰速运"));

    // 自提：前端不显示也不提交，后端仍防御性清空。
    let mut pickup = delivery_input("顺丰速运");
    pickup.delivery_method = Some(DeliveryMethod::Pickup);
    pickup.address.clear();
    let snapshot = calculate(&state, &identity, &pickup, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("{}", error.1));
    assert_eq!(snapshot.logistics_company, None);

    // 旧请求没有该字段：快照同样为空。
    let mut legacy = delivery_input("");
    legacy.logistics_company = None;
    let snapshot = calculate(&state, &identity, &legacy, catalog::CatalogRead::Cached)
        .await
        .unwrap_or_else(|error| panic!("{}", error.1));
    assert_eq!(snapshot.logistics_company, None);
}

#[tokio::test]
async fn logistics_company_outside_the_archive_is_rejected() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let error = calculate(
        &state,
        &identity,
        &delivery_input("不存在的物流"),
        catalog::CatalogRead::Cached,
    )
    .await
    .err()
    .expect("不在档案内的物流公司必须拒绝");
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert_eq!(
        error.1,
        "物流公司「不存在的物流」不在智邦当前档案内，请重新选择"
    );

    // 长度超过 50 字与控制字符在进入选项校验前就拒绝。
    let too_long = "物".repeat(51);
    let error = calculate(
        &state,
        &identity,
        &delivery_input(&too_long),
        catalog::CatalogRead::Cached,
    )
    .await
    .err()
    .expect("超长物流公司必须拒绝");
    assert_eq!(error.1, "物流公司不可超过 50 字");
    let error = calculate(
        &state,
        &identity,
        &delivery_input("顺丰\u{7}速运"),
        catalog::CatalogRead::Cached,
    )
    .await
    .err()
    .expect("控制字符必须拒绝");
    assert_eq!(error.1, "物流公司包含控制字符，请重新选择");
}

#[tokio::test]
async fn logistics_company_is_accepted_when_the_archive_is_unavailable() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let state = AppState {
        db,
        catalog: catalog::test_catalog(|path, _| {
            assert!(path.starts_with("/v1/logistics-companies"));
            Err(Error(StatusCode::NOT_FOUND, "Bridge 未提供该接口".into()))
        }),
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    // Bridge 不可用/未部署时列表降级：允许保留已选值，不因无法校验而阻断开单。
    validate_logistics_company_value(&state, Some("临时手填物流"))
        .await
        .unwrap();
    validate_logistics_company_value(&state, None)
        .await
        .unwrap();
}

#[tokio::test]
async fn draft_round_trips_logistics_company_and_legacy_body_still_loads() {
    let (router, cookie, db, _auth) = admin_app().await;
    let header = json!({"invoice_type": "模拟票据", "invoice_tax_rate": 13});
    let item = json!({
        "product_id": 1, "quantity": 2, "name": "荞麦窝窝头",
        "code": "DEMO-001", "unit": "件"
    });
    let id = Uuid::new_v4().to_string();
    let path = format!("/api/order-drafts/{id}");
    let saved = body_json(
        put_with_cookie(
            &router,
            &path,
            json!({
                "revision": null,
                "draft": {
                    "header": header,
                    "customer_id": 1, "customer_name": "禾川商贸（演示）", "address": "上海测试路 1 号",
                    "delivery_method": "delivery", "freight_mode": null,
                    "logistics_company": "顺丰速运", "remark": "",
                    "items": [item], "manual_terms": null
                }
            }),
            &cookie,
        )
        .await,
    )
    .await;
    assert_eq!(saved["draft"]["logistics_company"], "顺丰速运");

    // 自提草稿不保留物流公司。
    let pickup_id = Uuid::new_v4().to_string();
    let pickup = body_json(
        put_with_cookie(
            &router,
            &format!("/api/order-drafts/{pickup_id}"),
            json!({
                "revision": null,
                "draft": {
                    "header": header,
                    "customer_id": 1, "customer_name": "禾川商贸（演示）", "address": "",
                    "delivery_method": "pickup", "freight_mode": null,
                    "logistics_company": "顺丰速运", "remark": "",
                    "items": [item], "manual_terms": null
                }
            }),
            &cookie,
        )
        .await,
    )
    .await;
    assert!(pickup["draft"].get("logistics_company").is_none());

    // 超长值拒绝。
    let rejected = put_with_cookie(
        &router,
        &format!("/api/order-drafts/{}", Uuid::new_v4()),
        json!({
            "revision": null,
            "draft": {
                "header": header,
                "customer_id": 1, "customer_name": "禾川商贸（演示）", "address": "",
                "delivery_method": "delivery", "freight_mode": null,
                "logistics_company": "物".repeat(51), "remark": "",
                "items": [item], "manual_terms": null
            }
        }),
        &cookie,
    )
    .await;
    assert_eq!(rejected.status(), StatusCode::BAD_REQUEST);

    // 旧草稿没有该字段也能读、能再保存。
    let legacy_id = Uuid::new_v4().to_string();
    let legacy = json!({
        "customer_id": 1, "customer_name": "旧客户", "address": "", "remark": "",
        "items": [{"product_id": 1, "quantity": 1, "name": "荞麦窝窝头",
                   "code": "DEMO-001", "unit": "件"}]
    });
    sqlx::query("INSERT INTO order_drafts(id,owner,revision,updated_at,body) VALUES(?,?,?,?,?)")
        .bind(&legacy_id)
        .bind("tester")
        .bind(Uuid::new_v4().to_string())
        .bind("2026-12-01T00:00:00+08:00")
        .bind(legacy.to_string())
        .execute(&db)
        .await
        .unwrap();
    let legacy_path = format!("/api/order-drafts/{legacy_id}");
    let loaded =
        body_json(respond_with_cookie(&router, &legacy_path, None, Some(&cookie)).await).await;
    assert!(loaded["draft"].get("logistics_company").is_none());
    let resaved = put_with_cookie(
        &router,
        &legacy_path,
        json!({"revision": loaded["revision"], "draft": legacy}),
        &cookie,
    )
    .await;
    assert_eq!(resaved.status(), StatusCode::OK);
}

/// P1-1：`refresh=1` 在限频窗口内按普通读处理，不重复打 Bridge。
#[tokio::test]
async fn forced_refresh_is_rate_limited() {
    use std::sync::atomic::Ordering;
    let _guard = LOGISTICS_TEST_LOCK.lock().await;
    LOGISTICS_CALLS.store(0, Ordering::SeqCst);
    LOGISTICS_REFRESH_CALLS.store(0, Ordering::SeqCst);
    LOGISTICS_BRIDGE_DOWN.store(false, Ordering::SeqCst);
    let (state, _) = two_product_state(catalog::test_catalog(logistics_transport)).await;
    state.catalog.set_logistics_companies_refresh_interval(60);
    let first = logistics_companies_for_state(&state, false).await;
    assert!(!first.degraded);
    assert_eq!(LOGISTICS_CALLS.load(Ordering::SeqCst), 1);

    let refreshed = logistics_companies_for_state(&state, true).await;
    assert!(refreshed.from_upstream);
    assert_eq!(LOGISTICS_REFRESH_CALLS.load(Ordering::SeqCst), 1);

    // 紧接着再强制刷新：限频窗口内按普通读处理，直接返回缓存。
    let limited = logistics_companies_for_state(&state, true).await;
    assert!(!limited.from_upstream, "限频窗口内不应真打 Bridge");
    assert_eq!(LOGISTICS_REFRESH_CALLS.load(Ordering::SeqCst), 1);

    // 限频窗口为 0 后才允许强制刷新。
    state.catalog.set_logistics_companies_refresh_interval(0);
    let refreshed_again = logistics_companies_for_state(&state, true).await;
    assert!(refreshed_again.from_upstream);
    assert_eq!(LOGISTICS_REFRESH_CALLS.load(Ordering::SeqCst), 2);
}

/// P2-B：连续失败时负缓存退避，但窗口过期后必须重新抓取（不能永久降级）。
#[tokio::test]
async fn logistics_failures_are_retried_after_negative_cache_expires() {
    use std::sync::atomic::Ordering;
    let _guard = LOGISTICS_TEST_LOCK.lock().await;
    LOGISTICS_CALLS.store(0, Ordering::SeqCst);
    LOGISTICS_REFRESH_CALLS.store(0, Ordering::SeqCst);
    LOGISTICS_BRIDGE_DOWN.store(true, Ordering::SeqCst);
    let (state, _) = two_product_state(catalog::test_catalog(logistics_transport)).await;
    state.catalog.set_logistics_companies_failure_ttl(60);
    let first = logistics_companies_for_state(&state, false).await;
    assert!(first.degraded);
    assert_eq!(LOGISTICS_CALLS.load(Ordering::SeqCst), 1);
    // 负缓存窗口内不重复抓取。
    let cached = logistics_companies_for_state(&state, false).await;
    assert!(cached.degraded);
    assert_eq!(LOGISTICS_CALLS.load(Ordering::SeqCst), 1);
    // 把窗口调到 0 模拟过期：下一次读必须重新抓 Bridge。
    state.catalog.set_logistics_companies_failure_ttl(0);
    let retried = logistics_companies_for_state(&state, false).await;
    assert!(retried.degraded);
    assert_eq!(LOGISTICS_CALLS.load(Ordering::SeqCst), 2);
    LOGISTICS_BRIDGE_DOWN.store(false, Ordering::SeqCst);
}

/// P2-3：持久化列表只在同一个 Bridge 地址下兜底，切实例后不采用旧列表。
#[tokio::test]
async fn persisted_logistics_companies_only_fall_back_for_same_bridge() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let success = AppState {
        db: db.clone(),
        catalog: catalog::test_catalog(|path, _| {
            assert!(path.starts_with("/v1/logistics-companies"));
            Ok((StatusCode::OK, logistics_companies_response()))
        }),
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let fresh = logistics_companies_for_state(&success, false).await;
    assert!(!fresh.degraded);
    assert!(
        zhibang_settings::stored(&db, LOGISTICS_COMPANIES_SETTING_KEY)
            .await
            .unwrap()
            .is_some(),
        "成功列表应写入 system_settings"
    );

    // 同地址重启 + Bridge 故障：持久化列表兜底为 stale。
    let restarted = AppState {
        db: db.clone(),
        catalog: catalog::test_catalog(|_, _| {
            Err(Error(StatusCode::BAD_GATEWAY, "Bridge 物流接口故障".into()))
        }),
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let stale = logistics_companies_for_state(&restarted, false).await;
    assert!(!stale.degraded);
    assert!(stale.stale);
    assert!(
        stale
            .options
            .iter()
            .any(|option| option.value == "顺丰速运")
    );

    // 换成另一套智邦地址后，旧实例的列表不能当作新实例的合法值。
    let switched_catalog = catalog::test_catalog(|_, _| {
        Err(Error(
            StatusCode::BAD_GATEWAY,
            "新实例 Bridge 尚未就绪".into(),
        ))
    });
    switched_catalog
        .set_zhibang_url("http://10.0.0.9:8099")
        .await
        .unwrap();
    let switched = AppState {
        db,
        catalog: switched_catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    };
    let degraded = logistics_companies_for_state(&switched, false).await;
    assert!(degraded.degraded);
    assert!(degraded.options.is_empty());
}

/// P1-2：列表可用时，送货单写入口不能绕过「必须选物流公司」。
#[tokio::test]
async fn delivery_write_requires_logistics_company_when_archive_available() {
    let (state, identity) = two_product_state(two_product_unit_catalog()).await;
    let mut input = delivery_input("");
    input.logistics_company = None;
    let error = create_order(identity, state, input)
        .await
        .expect_err("送货单缺少物流公司必须拒绝");
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert_eq!(error.1, "请选择物流公司");
}

/// P1-3：选了物流公司但未映射 4023 时，建单阶段就报错，不能等审核才卡住。
#[tokio::test]
async fn logistics_company_mapping_is_checked_before_pending_order() {
    let catalog = catalog::with_contract_write(
        two_product_unit_catalog(),
        json!({"business_type": "sysIcusIInheritIdIidI4102"}),
    );
    let (state, identity) = two_product_state(catalog).await;
    let error = create_order(identity, state, delivery_input("顺丰速运"))
        .await
        .expect_err("未映射 4023 时必须拒绝建单");
    assert_eq!(error.0, StatusCode::BAD_REQUEST);
    assert_eq!(error.1, "智邦合同尚未映射物流公司明细字段");
}

// ---- item 54：客户优惠组合保存（PUT /api/admin/customer-policies/{customer_id}）----

async fn policy_put(app: &Router, cookie: &str, customer_id: i64, body: Value) -> Response {
    put_with_cookie(
        app,
        &format!("/api/admin/customer-policies/{customer_id}"),
        body,
        cookie,
    )
    .await
}

async fn policy_error(
    app: &Router,
    cookie: &str,
    customer_id: i64,
    body: Value,
) -> (StatusCode, Value) {
    let response = policy_put(app, cookie, customer_id, body).await;
    let status = response.status();
    let body = body_json_lossy(response).await;
    (status, body)
}

async fn body_json_lossy(response: Response) -> Value {
    let bytes = response.into_body().collect().await.unwrap().to_bytes();
    serde_json::from_slice(&bytes).unwrap_or(Value::Null)
}

#[tokio::test]
async fn customer_product_remark_updates_are_versioned_and_atomic() {
    let (router, cookie, db, auth) = admin_app().await;
    let path = "/api/admin/customer-policies/1";
    let read = |path| respond_with_cookie(&router, path, None, Some(&cookie));
    let put = |body| policy_put(&router, &cookie, 1, body);
    assert_eq!(body_json(read(path).await).await, json!([]));
    let staff = auth
        .issue(Identity {
            username: "staff".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let staff = format!("sales_session={staff}");
    assert_eq!(
        respond_with_cookie(&router, path, None, Some(&staff))
            .await
            .status(),
        StatusCode::FORBIDDEN
    );
    for input in [
        json!({"product_id":null,"remark":{"expected_version":null,"text":"模拟备注"}}),
        json!({"product_id":1,"remark":{"text":null}}),
        json!({"product_id":1,"remark":{"expected_version":null}}),
        json!({"product_id":1,"remark":{"expected_version":null,"text":"😀".repeat(101)}}),
    ] {
        assert_eq!(put(input).await.status(), StatusCode::BAD_REQUEST);
    }
    let saved = body_json(
        put(json!({"product_id":1,
            "freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents":null,"unit_cents":10}],
            "remark":{"expected_version":null,"text":"  模拟首行\n模拟次行  "}}))
        .await,
    )
    .await;
    let first = &saved["remark"];
    assert_eq!(first["customer_id"], 1);
    assert_eq!(first["product_id"], 1);
    assert_eq!(first["remark"], "模拟首行\n模拟次行");
    assert_eq!(body_json(read(path).await).await, json!([first]));
    assert_eq!(
        body_json(read("/api/admin/customer-policies/1?product_id=2").await).await,
        json!([])
    );
    assert_eq!(
        body_json(read("/api/admin/customer-policies/2").await).await,
        json!([])
    );
    let old = body_json(
        put(json!({"product_id":1,"freights":[{"unit_id":1,"expected_revision":saved["freights"][0]["revision"],"expected_unit_cents":10,"unit_cents":20}]})).await,
    )
    .await;
    assert!(old.get("remark").is_none());
    assert_eq!(body_json(read(path).await).await, json!([first]));

    let update = |text| {
        put(json!({"product_id":1,"remark":{"expected_version":first["version"],"text":text}}))
    };
    let (left, right) = tokio::join!(update("模拟左"), update("模拟右"));
    let (winner, loser) = if left.status() == StatusCode::OK {
        (left, right)
    } else {
        (right, left)
    };
    assert_eq!(loser.status(), StatusCode::CONFLICT);
    assert_eq!(body_json_lossy(loser).await["path"], "remark");
    let winner = body_json(winner).await["remark"].clone();
    assert_ne!(winner["version"], first["version"]);
    let stale = put(json!({"product_id":1,
        "freights":[{"unit_id":1,"expected_revision":old["freights"][0]["revision"],"expected_unit_cents":20,"unit_cents":99}],
        "remark":{"expected_version":first["version"],"text":null}}))
    .await;
    assert_eq!(stale.status(), StatusCode::CONFLICT);
    assert_eq!(body_json_lossy(stale).await["path"], "remark");

    sqlx::query(
        "CREATE TRIGGER reject_remark BEFORE INSERT ON customer_product_remarks
         BEGIN SELECT RAISE(ABORT, 'injected failure'); END",
    )
    .execute(&db)
    .await
    .unwrap();
    let rejected = put(json!({"product_id":1,
        "freights":[{"unit_id":1,"expected_revision":old["freights"][0]["revision"],"expected_unit_cents":20,"unit_cents":99}],
        "remark":{"expected_version":winner["version"],"text":"模拟写入失败"}}))
    .await;
    assert_eq!(rejected.status(), StatusCode::INTERNAL_SERVER_ERROR);
    assert_eq!(body_json_lossy(rejected).await["path"], "remark");
    assert_eq!(body_json(read(path).await).await, json!([winner]));
    sqlx::query("DROP TRIGGER reject_remark")
        .execute(&db)
        .await
        .unwrap();
    let cleared = body_json(
        put(
            json!({"product_id":1,"freights":[{"unit_id":1,"expected_revision":old["freights"][0]["revision"],"expected_unit_cents":20,"unit_cents":21}],
            "remark":{"expected_version":winner["version"],"text":" \n\t "}}),
        )
        .await,
    )
    .await;
    assert_eq!(cleared.get("remark"), Some(&Value::Null));
    assert_eq!(body_json(read(path).await).await, json!([]));
    let recreated = body_json(
        put(json!({"product_id":1,"remark":{"expected_version":null,"text":winner["remark"]}}))
            .await,
    )
    .await;
    assert_ne!(recreated["remark"]["version"], winner["version"]);
}

#[tokio::test]
async fn customer_product_remarks_migration_preserves_legacy_order_and_freight() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    let current = sqlx::migrate!();
    let old = sqlx::migrate::Migrator {
        migrations: std::borrow::Cow::Owned(
            current
                .iter()
                .filter(|migration| migration.version < 22)
                .cloned()
                .collect(),
        ),
        ..sqlx::migrate::Migrator::DEFAULT
    };
    old.run(&db).await.unwrap();
    let snapshot = r#"{"customer_name":"模拟","zhibang_name":"模拟","address":"","rebate_bps":0,"total_cents":10,"lines":[]}"#;
    sqlx::query(
        "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,remark,request_body)
         VALUES('legacy','SO-LEGACY',1,'pending','2026-01-01',?,10,'历史开单备注','{}')",
    )
    .bind(snapshot)
    .execute(&db)
    .await
    .unwrap();
    let mut conn = db.acquire().await.unwrap();
    sqlx::query("INSERT INTO customer_product_freight VALUES(1,2,15)")
        .execute(&mut *conn)
        .await
        .unwrap();
    drop(conn);
    current.run(&db).await.unwrap();
    current.run(&db).await.unwrap();
    let mut conn = db.acquire().await.unwrap();
    assert!(
        policy_remarks::for_customer(&mut conn, 1)
            .await
            .unwrap()
            .is_empty()
    );
    assert_eq!(
        sqlx::query_scalar::<_,i64>("SELECT unit_cents FROM legacy_customer_product_freight WHERE customer_id=1 AND product_id=2").fetch_one(&mut *conn).await.unwrap(),
        15
    );
    assert!(
        freight::for_customer(&mut conn, 1)
            .await
            .unwrap()
            .is_empty()
    );
    let order: Order = sqlx::query_as(&format!("{ORDER_FIELDS} WHERE o.id='legacy'"))
        .fetch_one(&mut *conn)
        .await
        .unwrap();
    assert_eq!(order.snapshot, snapshot);
    let snapshot = serde_json::from_str(&order.snapshot).unwrap();
    assert_eq!(
        contract_payload(&Catalog::Demo, &order, &snapshot).0["Remark"],
        "历史开单备注"
    );
    drop(conn);
    assert!(matches!(
        old.run(&db).await,
        Err(sqlx::migrate::MigrateError::VersionMissing(22))
    ));
}

#[tokio::test]
async fn customer_product_remark_requires_a_payable_rebate_of_the_matching_unit_and_type() {
    let (state, identity) = rule_units_fixture().await;
    let mut conn = state.db.acquire().await.unwrap();
    policy_remarks::save(&mut conn, 7, 1, Some("模拟返利备注"))
        .await
        .unwrap();
    let kind =
        sqlx::query_scalar("INSERT INTO rebate_types(name) VALUES('模拟分类返利') RETURNING id")
            .fetch_one(&mut *conn)
            .await
            .unwrap();
    rebate_gift_rules::upsert_rebate(
        &mut conn,
        rebate_gift_rules::RebateSave {
            scope: "customer_product".into(),
            category: None,
            customer_id: Some(7),
            product_id: Some(1),
            unit_id: Some(6),
            type_id: kind,
            rate_bps: 1,
            per_unit_cents: None,
            enabled: true,
            starts_on: None,
            ends_on: None,
        },
        "fixture",
        "manual",
    )
    .await
    .unwrap();
    drop(conn);
    for (unit, quantity, discount, business_type, amount) in [
        (7, 100, 0, None, 0),
        (6, 1, 0, None, 0),
        (6, 100, 10_000, None, 0),
        (6, 100, 0, Some("促销"), 0),
        (6, 100, 0, None, 1),
    ] {
        let mut item = unit_item(1, unit, quantity);
        item.business_type = business_type.map(str::to_owned);
        let mut input = unit_rule_input(vec![item]);
        input.header.discount_value = discount;
        let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached)
            .await
            .unwrap();
        assert_eq!(
            snapshot.rebate_by_type.get(&kind).copied().unwrap_or(0),
            amount
        );
        assert_eq!(
            snapshot.contract_remark.as_deref(),
            (amount > 0).then_some("模拟返利备注"),
            "{unit} {quantity} {discount} {business_type:?}",
        );
    }
}

#[tokio::test]
async fn customer_product_remark_rounds_by_product_and_type_before_triggering() {
    let (router, cookie, db, _) = admin_app().await;
    let kind = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-types",
        json!({"name":"模拟陈列费"}),
    )
    .await["id"]
        .clone();
    let rate = |kind| {
        json!({"type_id":kind,"unit_id":null,"op":"save","expected":null,
        "value":{"rate_bps":1,"per_unit_cents":null,"enabled":true}})
    };
    body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id":2,"rebates":[rate(json!(1)),rate(kind.clone())],
                "remark":{"expected_version":null,"text":"only2"}}),
        )
        .await,
    )
    .await;
    body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id":3,"rebates":[{"type_id":1,"op":"save","expected":null,
                "value":{"rate_bps":0,"per_unit_cents":100,"enabled":true}}]}),
        )
        .await,
    )
    .await;
    let make_input = |products: &[i64], remark: String| {
        json!({
            "request_id":Uuid::new_v4(), "customer_id":1, "delivery_method":"pickup",
            "header":{"discount_mode":"rate","discount_value":6000,"invoice_type":"模拟票据","invoice_tax_rate":13},
            "items":products.iter().map(|id| json!({"product_id":id,"quantity":1})).collect::<Vec<_>>(),
            "remark":remark
        })
    };
    let call = |path, payload| respond_with_cookie(&router, path, payload, Some(&cookie));
    for (products, total, normal_rebate, other_rebate, base, combined) in [
        (&[2][..], 3440, 0, 0, "plain".into(), None),
        (&[3][..], 4480, 100, 0, "plain".into(), None),
        (&[2, 3][..], 7920, 100, 0, "plain".into(), None),
        (&[2, 3][..], 7920, 100, 0, "原".repeat(200), None),
        (
            &[2, 3, 2][..],
            11_360,
            101,
            1,
            "原".repeat(194),
            Some(format!("{}\nonly2", "原".repeat(194))),
        ),
    ] {
        let mut input = make_input(products, base);
        let quote = body_json(call("/api/quote", Some(input.clone())).await).await;
        assert_eq!(quote["total_cents"], total);
        assert_eq!(quote["rebate_by_type"]["1"], normal_rebate);
        let kind_key = kind.as_i64().unwrap().to_string();
        assert_eq!(
            quote["rebate_by_type"][kind_key].as_i64().unwrap_or(0),
            other_rebate
        );
        assert_eq!(
            quote["lines"][0]["rebate_cents"],
            i64::from(products[0] == 3) * 100
        );
        input["expected"] = quote;
        let created = body_json(call("/api/orders", Some(input.clone())).await).await;
        let stored: String = sqlx::query_scalar("SELECT snapshot FROM orders WHERE id=?")
            .bind(created["order"]["id"].as_str().unwrap())
            .fetch_one(&db)
            .await
            .unwrap();
        let stored: Snapshot = serde_json::from_str(&stored).unwrap();
        assert_eq!(stored.contract_remark, combined);
        if combined.is_some() {
            input["request_id"] = json!(Uuid::new_v4());
            input["remark"] = json!("原".repeat(195));
            let quote = call("/api/quote", Some(input.clone())).await;
            assert_eq!(quote.status(), StatusCode::BAD_REQUEST);
            let submit = call("/api/orders", Some(input)).await;
            assert_eq!(submit.status(), StatusCode::BAD_REQUEST);
            assert!(
                body_json_lossy(submit).await["error"]
                    .as_str()
                    .unwrap()
                    .contains("200")
            );
        }
    }
}

#[tokio::test]
async fn legacy_contract_remark_preview_and_reconciliation_preserve_the_original_text() {
    fn transport(path: &str, data: Value) -> Result<(StatusCode, Value)> {
        if path.ends_with("/contract/billlist.asp") {
            let number = data["datas"][0]["val"].as_str().unwrap();
            let ord = if number.contains("UNSENT") { 41 } else { 42 };
            return Ok((
                StatusCode::OK,
                json!({"header":{"status":0},"source":{"table":{
                    "cols":[{"id":"htbh"},{"id":"CompanyName"},{"id":"ord"}],
                    "rows":[[number,"模拟历史客户",ord]],"page":{"total":1}
                }}}),
            ));
        }
        assert!(path.ends_with("/sales/contract/detail"), "{path}");
        let number = if data["ord"] == 41 {
            "SO-LEGACY-UNSENT"
        } else {
            "SO-LEGACY-SENT"
        };
        Ok((
            StatusCode::OK,
            json!({"Code":200,"Data":{
                "Htid":number, "Money1":12, "Intro2":"😀".repeat(101), "InvoiceMode":2,
                "contractlist":[{"Order1":"MOCK-A","UnitName":"箱","num1":1,"priceAfterTax":12,
                    "InvoiceType":"增值税专用发票（13%）","taxRate":13,"isTax":"是","concessions":0,"Intro":""}]
            }}),
        ))
    }
    let catalog =
        catalog::with_contract_write(catalog::test_catalog_without_policy(transport), json!({}));
    let (state, identity) = two_product_state(catalog).await;
    let original = "😀".repeat(101);
    let legacy_snapshot = json!({
        "customer_name":"模拟历史客户","zhibang_name":"模拟历史客户","address":"",
        "rebate_bps":0,"total_cents":1200,
        "header":{"date":"2026-12-01","invoice_type":"增值税专用发票（13%）","invoice_tax_rate":13},
        "lines":[{"product_id":1,"code":"MOCK-A","name":"模拟货品","unit":"箱",
            "quantity":1,"price_cents":1200,"gift":false}]
    });
    for (id, number, has_saved_payload) in [
        ("unsent", "SO-LEGACY-UNSENT", false),
        ("sent", "SO-LEGACY-SENT", true),
        ("oversized", "SO-NEW", false),
    ] {
        let mut snapshot = legacy_snapshot.clone();
        if id == "oversized" {
            snapshot["contract_remark"] = json!(format!("{}\n模拟", "原".repeat(200)));
        }
        let remark = if has_saved_payload {
            "本地文本不同"
        } else {
            &original
        };
        sqlx::query(
            "INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,remark,request_body,created_by)
             VALUES(?,?,1,'approved','2026-12-01',?,1200,?,'{}',?)",
        )
        .bind(id).bind(number).bind(snapshot.to_string()).bind(remark).bind(&identity.username)
        .execute(&state.db).await.unwrap();
        if has_saved_payload {
            let mut conn = state.db.acquire().await.unwrap();
            let order = read_order(&mut conn, id, &identity).await.unwrap();
            let snapshot: Snapshot = serde_json::from_str(&order.snapshot).unwrap();
            let (mut payload, _, _) = contract_payload(&state.catalog, &order, &snapshot);
            state.catalog.contract_write_settings().unwrap().fill(
                &mut payload,
                chrono::NaiveDate::from_ymd_opt(2026, 12, 1).unwrap(),
                &snapshot.header,
            );
            payload["Remark"] = json!(&original);
            sqlx::query("INSERT INTO contract_exports(order_id,external_number,submitted_payload) VALUES(?,?,?)")
                .bind(id).bind(number).bind(payload.to_string()).execute(&mut *conn).await.unwrap();
        }
        let preview =
            contract_preview(identity.clone(), State(state.clone()), Path(id.into())).await;
        let submit =
            contract_write::submit(identity.clone(), State(state.clone()), Path(id.into())).await;
        if id == "oversized" {
            assert_eq!(preview.unwrap_err().0, StatusCode::BAD_REQUEST);
            assert_eq!(submit.unwrap_err().0, StatusCode::BAD_REQUEST);
        } else {
            assert_eq!(preview.unwrap().0["contract"]["Remark"], original);
            let linked = submit.unwrap().0;
            assert!(linked["order"]["zhibang_id"].is_string(), "{linked}");
            let retried =
                contract_write::submit(identity.clone(), State(state.clone()), Path(id.into()))
                    .await
                    .unwrap()
                    .0;
            assert_eq!(
                retried["order"]["zhibang_id"],
                linked["order"]["zhibang_id"]
            );
        }
    }
}

#[tokio::test]
async fn customer_policy_requires_admin_and_rejects_malformed_operations() {
    let (router, cookie, _db, auth) = admin_app().await;
    let body = json!({"product_id": 1, "rebates": [{
        "type_id": 1, "unit_id": null, "op": "save", "expected": null,
        "value": {"rate_bps": 100, "per_unit_cents": null, "enabled": true,
                  "starts_on": null, "ends_on": null}
    }]});
    let staff = auth
        .issue(Identity {
            username: "staff".into(),
            token: None,
            admin: false,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let staff = format!("sales_session={staff}");
    assert_eq!(
        policy_put(&router, &staff, 1, body.clone()).await.status(),
        StatusCode::FORBIDDEN
    );

    let kind = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-types",
        json!({"name":"组合校验种类"}),
    )
    .await["id"]
        .as_i64()
        .unwrap();
    let save_op = |type_id: i64, unit_id: Value, value: Value| {
        json!({"type_id": type_id, "unit_id": unit_id, "op": "save", "expected": null,
               "value": value})
    };
    let rebate = |rate_bps: i64, per_unit_cents: Value| {
        json!({"rate_bps": rate_bps, "per_unit_cents": per_unit_cents, "enabled": true,
               "starts_on": null, "ends_on": null})
    };
    let cases: Vec<(Value, &str, Option<&str>)> = vec![
        (json!({"product_id": 1}), "至少提交一项", None),
        (
            json!({"product_id": 1, "rebates": [], "gift": null, "freights": []}),
            "至少提交一项",
            None,
        ),
        (json!({"rebates": []}), "请求体格式不正确", None),
        (
            json!({"product_id": 1, "scope": "customer_product"}),
            "请求体格式不正确",
            None,
        ),
        (
            json!({"product_id": 0, "rebates": [save_op(1, json!(null), rebate(100, json!(null)))]}),
            "销售商品",
            Some("product_id"),
        ),
        (
            json!({"product_id": 1, "rebates": [
                save_op(1, json!(null), rebate(100, json!(null))),
                save_op(1, json!(null), rebate(200, json!(null)))
            ]}),
            "只能提交一次",
            Some("rebates.1"),
        ),
        (
            json!({"product_id": 1, "rebates": [save_op(1, json!(null), rebate(10_001, json!(null)))]}),
            "返利比例",
            Some("rebates.0"),
        ),
        (
            json!({"product_id": 1, "rebates": [save_op(1, json!(null), rebate(100, json!(125)))]}),
            "不能同时设置比例",
            Some("rebates.0"),
        ),
        (
            json!({"product_id": 1, "rebates": [save_op(1, json!(null), json!({
                "rate_bps": 100, "per_unit_cents": null, "enabled": true,
                "starts_on": "2026-02-30", "ends_on": null
            }))]}),
            "有效日期",
            Some("rebates.0"),
        ),
        (
            json!({"product_id": 1, "rebates": [save_op(1, json!(0), rebate(100, json!(null)))]}),
            "销售单位无效",
            Some("rebates.0"),
        ),
        (
            json!({"product_id": 1, "freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents": null, "unit_cents": 1_000_001}]}),
            "每单位运费",
            Some("freights.0"),
        ),
        (
            json!({"product_id": 1, "freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents": null, "unit_cents": -1}]}),
            "每单位运费",
            Some("freights.0"),
        ),
        (
            json!({"product_id": null, "gift": {"op": "save", "expected": null, "value": {
                "no_auto_gift": true, "enabled": true, "starts_on": null, "ends_on": null, "tiers": []
            }}}),
            "不支持搭赠",
            Some("gift"),
        ),
        (
            json!({"product_id": null, "freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents": null, "unit_cents": 0}]}),
            "不支持运费",
            Some("freights.0"),
        ),
        (
            json!({"product_id": null, "rebates": [save_op(kind, json!(null), rebate(100, json!(null)))]}),
            "只支持正常返利",
            Some("rebates.0"),
        ),
        (
            json!({"product_id": 1, "rebates": [{
                "type_id": 1, "unit_id": null, "op": "delete", "expected": null
            }]}),
            "删除返利规则须提供",
            Some("rebates.0"),
        ),
        (
            json!({"product_id": 1, "rebates": [{
                "type_id": 1, "unit_id": null, "op": "delete",
                "expected": {"id": 1, "version": 1, "updated_at": ""}
            }]}),
            "基线版本无效",
            Some("rebates.0"),
        ),
        (
            json!({"product_id": 1, "gift": {
                "op": "delete",
                "expected": {"id": 1, "version": 1, "updated_at": "2026-12-01T00:00:00+08:00"},
                "value": {"no_auto_gift": true, "enabled": true, "starts_on": null,
                          "ends_on": null, "tiers": []}
            }}),
            "不能同时提交规则内容",
            Some("gift"),
        ),
        (
            json!({"product_id": 1, "rebates": [{
                "type_id": 1, "unit_id": null, "op": "save", "expected": null,
                "value": {"rate_bps": 100, "per_unit_cents": null, "enabled": true,
                          "starts_on": null, "ends_on": null}, "source": "manual"
            }]}),
            "请求体格式不正确",
            None,
        ),
    ];
    for (payload, message, path) in cases {
        let (status, body) = policy_error(&router, &cookie, 1, payload.clone()).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{payload}: {body}");
        assert!(
            body["error"].as_str().unwrap().contains(message),
            "{payload}: {}",
            body["error"]
        );
        if let Some(path) = path {
            assert_eq!(body["path"], path, "{payload}: {body}");
        }
    }
    // 畸形结构（如分数字段）也必须是中文 400，不是英文 422。
    let (status, body) = policy_error(
        &router,
        &cookie,
        1,
        json!({"product_id": 1, "rebates": [save_op(1, json!(null), json!({"rate_bps": 1.5, "per_unit_cents": null, "enabled": true, "starts_on": null, "ends_on": null}))]}),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert!(body["error"].as_str().unwrap().contains("请求体格式不正确"));
}

#[tokio::test]
async fn customer_all_policy_saves_versions_and_rejects_stale_baselines() {
    let (router, cookie, db, _auth) = admin_app().await;
    let value = json!({"rate_bps": 500, "per_unit_cents": null, "enabled": true,
                       "starts_on": null, "ends_on": null});
    let saved = body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id": null, "rebates": [{
                "type_id": 1, "unit_id": null, "op": "save", "expected": null,
                "value": value
            }]}),
        )
        .await,
    )
    .await;
    assert_eq!(saved["customer_id"], 1);
    assert_eq!(saved["product_id"], Value::Null);
    assert_eq!(saved["rebates"].as_array().unwrap().len(), 1);
    assert_eq!(saved["rebates"][0]["type_id"], 1);
    assert_eq!(saved["rebates"][0]["rule"]["scope"], "customer_all");
    assert_eq!(saved["rebates"][0]["rule"]["version"], 1);
    assert_eq!(saved["rebates"][0]["rule"]["rate_bps"], 500);
    assert_eq!(saved["rebates"][0]["rule"]["type_name"], "正常返利");
    // 未操作的搭赠/运费字段省略，而不是返回 null。
    assert!(saved.get("gift").is_none(), "{saved}");
    assert!(saved.get("freights").is_none(), "{saved}");
    assert_eq!(quote_for(&router, &cookie, 10).await["rebate_cents"], 4600);

    let stamp = saved["rebates"][0]["rule"].clone();
    let stamp_of = |rule: &Value| json!({"id": rule["id"], "version": rule["version"], "updated_at": rule["updated_at"]});
    let updated = body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id": null, "rebates": [{
                "type_id": 1, "unit_id": null, "op": "save", "expected": stamp_of(&stamp),
                "value": {"rate_bps": 200, "per_unit_cents": null, "enabled": true,
                          "starts_on": null, "ends_on": null}
            }]}),
        )
        .await,
    )
    .await;
    assert_eq!(updated["rebates"][0]["rule"]["version"], 2);
    assert_eq!(updated["rebates"][0]["rule"]["id"], stamp["id"]);
    assert_eq!(quote_for(&router, &cookie, 10).await["rebate_cents"], 1840);

    // 用旧基线再写：409，且版本/内容不变。
    let (status, body) = policy_error(
        &router,
        &cookie,
        1,
        json!({"product_id": null, "rebates": [{
            "type_id": 1, "unit_id": null, "op": "save", "expected": stamp_of(&stamp),
            "value": {"rate_bps": 900, "per_unit_cents": null, "enabled": true,
                      "starts_on": null, "ends_on": null}
        }]}),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert_eq!(body["path"], "rebates.0");
    let (version, rate): (i64, i64) = sqlx::query_as(
        "SELECT version,rate_bps FROM rebate_rules WHERE scope='customer_all' AND customer_id=1",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!((version, rate), (2, 200));

    // 删除：返回 rule:null，并把删除写入审计。
    let deleted = body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id": null, "rebates": [{
                "type_id": 1, "unit_id": null, "op": "delete",
                "expected": stamp_of(&updated["rebates"][0]["rule"])
            }]}),
        )
        .await,
    )
    .await;
    assert_eq!(deleted["rebates"][0]["rule"], Value::Null);
    let remaining: i64 =
        sqlx::query_scalar("SELECT count(*) FROM rebate_rules WHERE scope='customer_all'")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(remaining, 0);
    let actions: Vec<String> =
        sqlx::query_scalar("SELECT action FROM rule_audit WHERE kind='rebate' ORDER BY id")
            .fetch_all(&db)
            .await
            .unwrap();
    assert_eq!(actions, vec!["save", "save", "delete"]);

    // expected:null 明确表示「新增」；坐标已有行时必须 409，不能静默覆盖。
    policy_put(
        &router,
        &cookie,
        1,
        json!({"product_id": null, "rebates": [{
            "type_id": 1, "unit_id": null, "op": "save", "expected": null,
            "value": {"rate_bps": 100, "per_unit_cents": null, "enabled": true,
                      "starts_on": null, "ends_on": null}
        }]}),
    )
    .await;
    let (status, body) = policy_error(
        &router,
        &cookie,
        1,
        json!({"product_id": null, "rebates": [{
            "type_id": 1, "unit_id": null, "op": "save", "expected": null,
            "value": {"rate_bps": 300, "per_unit_cents": null, "enabled": true,
                      "starts_on": null, "ends_on": null}
        }]}),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert_eq!(body["path"], "rebates.0");
}

#[tokio::test]
async fn customer_product_policy_combines_rebate_gift_and_freight() {
    let (router, cookie, db, _auth) = admin_app().await;
    let kind = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-types",
        json!({"name":"组合陈列费"}),
    )
    .await["id"]
        .as_i64()
        .unwrap();
    let payload = json!({
        "product_id": 1,
        "rebates": [
            {"type_id": 1, "unit_id": null, "op": "save", "expected": null,
             "value": {"rate_bps": 300, "per_unit_cents": null, "enabled": true,
                       "starts_on": null, "ends_on": null}},
            {"type_id": kind, "unit_id": 7, "op": "save", "expected": null,
             "value": {"rate_bps": 0, "per_unit_cents": 125, "enabled": true,
                       "starts_on": null, "ends_on": null}}
        ],
        "gift": {"op": "save", "expected": null, "value": {
            "no_auto_gift": false, "enabled": true, "starts_on": null, "ends_on": null,
            "tiers": [{"buy_quantity": 12, "gift_product_id": 2, "gift_quantity": 2,
                       "label": "组合满12赠2", "repeat": false}]
        }},
        "freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents": null, "unit_cents": 0}]
    });
    let saved = body_json(policy_put(&router, &cookie, 1, payload).await).await;
    assert_eq!(saved["customer_id"], 1);
    assert_eq!(saved["product_id"], 1);
    // 返利按请求顺序返回，并各自回填 ID/版本/时间。
    assert_eq!(
        saved["rebates"]
            .as_array()
            .unwrap()
            .iter()
            .map(|row| row["type_id"].as_i64().unwrap())
            .collect::<Vec<_>>(),
        vec![1, kind]
    );
    assert_eq!(saved["rebates"][0]["rule"]["scope"], "customer_product");
    assert_eq!(saved["rebates"][0]["rule"]["version"], 1);
    assert_eq!(saved["rebates"][1]["rule"]["unit_id"], 7);
    assert_eq!(saved["rebates"][1]["rule"]["per_unit_cents"], 125);
    assert_eq!(saved["gift"]["scope"], "customer");
    assert_eq!(saved["gift"]["version"], 1);
    assert_eq!(saved["gift"]["tiers"][0]["buy_quantity"], 12);
    // 运费 0 是有效规则，必须回填为 0，而不是退回「未设置」。
    assert_eq!(saved["freights"][0]["unit_cents"], 0);
    assert_eq!(saved["freights"][0]["customer_id"], 1);
    assert_eq!(saved["freights"][0]["product_id"], 1);
    // 名称由前端按目录展示；组合应答不额外访问 Bridge。
    assert!(saved["freights"][0].get("customer_name").is_none());

    let quote = quote_for(&router, &cookie, 12).await;
    // 12 箱 × 9200 分，正常返利 3%；指定单位 7 的定额不命中默认单位 0。
    assert_eq!(quote["total_cents"], 110_400);
    assert_eq!(quote["rebate_by_type"], json!({"1": 3312}));
    assert_eq!(quote["lines"].as_array().unwrap().len(), 2);
    assert_eq!(quote["lines"][1]["quantity"], 2);
    assert_eq!(quote["lines"][1]["policy"], "组合满12赠2");
    assert_eq!(quote["freight_cents"], 0);

    // 只改运费：返利/搭赠段省略，仍按各自基线校验通过。
    let freight_saved = body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id": 1, "freights":[{"unit_id":1,"expected_revision":1,"expected_unit_cents": 0, "unit_cents": 125}]}),
        )
        .await,
    )
    .await;
    assert_eq!(freight_saved["freights"][0]["unit_cents"], 125);
    assert!(freight_saved.get("gift").is_none());
    assert_eq!(freight_saved["rebates"], json!([]));
    let quote = quote_for(&router, &cookie, 12).await;
    assert_eq!(
        quote["freight_cents"], 1500,
        "12 箱正品 × 125 分，赠品商品无规则"
    );

    // 运费基线过期：409 定位 freight，金额不变。
    let (status, body) = policy_error(
        &router,
        &cookie,
        1,
        json!({"product_id": 1, "freights":[{"unit_id":1,"expected_revision":1,"expected_unit_cents": 0, "unit_cents": 500}]}),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT, "{body}");
    assert_eq!(body["path"], "freights.0");
    let cents: i64 =
        sqlx::query_scalar("SELECT unit_cents FROM customer_product_freight WHERE customer_id=1")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(cents, 125);

    // 删除搭赠：返回 gift:null；返利与运费保持不动。
    let deleted_gift = body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id": 1, "gift": {
                "op": "delete",
                "expected": {"id": saved["gift"]["id"], "version": saved["gift"]["version"],
                             "updated_at": saved["gift"]["updated_at"]}
            }}),
        )
        .await,
    )
    .await;
    assert_eq!(deleted_gift["gift"], Value::Null);
    assert_eq!(deleted_gift["rebates"], json!([]));
    assert!(deleted_gift.get("freights").is_none());
    let gifts: i64 = sqlx::query_scalar("SELECT count(*) FROM gift_rules_v2")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(gifts, 0);
    assert_eq!(
        quote_for(&router, &cookie, 12).await["lines"]
            .as_array()
            .unwrap()
            .len(),
        1
    );

    // 删除指定单位返利：rule 为 null，另一条返利仍在。
    let deleted_rebate = body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id": 1, "rebates": [{
                "type_id": kind, "unit_id": 7, "op": "delete",
                "expected": {"id": saved["rebates"][1]["rule"]["id"],
                             "version": saved["rebates"][1]["rule"]["version"],
                             "updated_at": saved["rebates"][1]["rule"]["updated_at"]}
            }]}),
        )
        .await,
    )
    .await;
    assert_eq!(deleted_rebate["rebates"][0]["rule"], Value::Null);
    let remaining: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM rebate_rules WHERE scope='customer_product' AND customer_id=1 AND product_id=1",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(remaining, 1);
    // 审计覆盖返利新增/删除、搭赠新增/删除，actor 为当前登录身份、source 为 manual。
    let audit: Vec<(String, String, Option<String>)> =
        sqlx::query_as("SELECT kind,action,payload FROM rule_audit ORDER BY id")
            .fetch_all(&db)
            .await
            .unwrap();
    assert!(
        audit
            .iter()
            .any(|(kind, action, _)| kind == "rebate" && action == "save")
    );
    assert!(
        audit
            .iter()
            .any(|(kind, action, _)| kind == "rebate" && action == "delete")
    );
    assert!(
        audit
            .iter()
            .any(|(kind, action, _)| kind == "gift" && action == "save")
    );
    assert!(
        audit
            .iter()
            .any(|(kind, action, _)| kind == "gift" && action == "delete")
    );
    let updated_by: Vec<String> =
        sqlx::query_scalar("SELECT updated_by FROM rebate_rules WHERE scope='customer_product'")
            .fetch_all(&db)
            .await
            .unwrap();
    assert_eq!(updated_by, vec!["tester".to_owned()]);
}

#[tokio::test]
async fn customer_policy_rolls_the_whole_batch_back_when_a_late_segment_fails() {
    let (router, cookie, db, _auth) = admin_app().await;
    // 先落一条基线返利（版本 1、审计 1 条）。
    let saved = body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id": 1, "rebates": [{
                "type_id": 1, "unit_id": null, "op": "save", "expected": null,
                "value": {"rate_bps": 300, "per_unit_cents": null, "enabled": true,
                          "starts_on": null, "ends_on": null}
            }]}),
        )
        .await,
    )
    .await;
    let stamp = &saved["rebates"][0]["rule"];
    // 在最后一段（运费）注入 SQL 失败：返利/搭赠已写过，但必须整批回滚。
    sqlx::query(
        "CREATE TRIGGER policy_test_fail_freight BEFORE INSERT ON customer_product_freight
         BEGIN SELECT RAISE(ABORT, 'injected failure'); END",
    )
    .execute(&db)
    .await
    .unwrap();
    let (status, body) = policy_error(
        &router,
        &cookie,
        1,
        json!({
            "product_id": 1,
            "rebates": [{
                "type_id": 1, "unit_id": null, "op": "save",
                "expected": {"id": stamp["id"], "version": stamp["version"],
                             "updated_at": stamp["updated_at"]},
                "value": {"rate_bps": 900, "per_unit_cents": null, "enabled": true,
                          "starts_on": null, "ends_on": null}
            }],
            "gift": {"op": "save", "expected": null, "value": {
                "no_auto_gift": false, "enabled": true, "starts_on": null, "ends_on": null,
                "tiers": [{"buy_quantity": 5, "gift_product_id": 2, "gift_quantity": 1,
                           "label": "失败回滚赠品"}]
            }},
            "freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents": null, "unit_cents": 125}]
        }),
    )
    .await;
    assert_eq!(status, StatusCode::INTERNAL_SERVER_ERROR, "{body}");
    assert_eq!(body["path"], "freights.0");
    let (version, rate): (i64, i64) =
        sqlx::query_as("SELECT version,rate_bps FROM rebate_rules WHERE scope='customer_product'")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!((version, rate), (1, 300), "返利写入必须随整批回滚");
    let gifts: i64 = sqlx::query_scalar("SELECT count(*) FROM gift_rules_v2")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(gifts, 0, "搭赠写入必须随整批回滚");
    let freight: i64 = sqlx::query_scalar("SELECT count(*) FROM customer_product_freight")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(freight, 0, "失败段自身不得留下部分写入");
    let audits: i64 = sqlx::query_scalar("SELECT count(*) FROM rule_audit")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(audits, 1, "审计必须随整批回滚，只剩基线那一条");
    sqlx::query("DROP TRIGGER policy_test_fail_freight")
        .execute(&db)
        .await
        .unwrap();
    // 注入移除后同一请求成功，证明 409/500 不是永久状态。
    let retried = policy_put(
        &router,
        &cookie,
        1,
        json!({
            "product_id": 1,
            "rebates": [{
                "type_id": 1, "unit_id": null, "op": "save",
                "expected": {"id": stamp["id"], "version": stamp["version"],
                             "updated_at": stamp["updated_at"]},
                "value": {"rate_bps": 900, "per_unit_cents": null, "enabled": true,
                          "starts_on": null, "ends_on": null}
            }],
            "freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents": null, "unit_cents": 125}]
        }),
    )
    .await;
    assert_eq!(retried.status(), StatusCode::OK);
}

#[tokio::test]
async fn customer_policy_same_baseline_allows_only_one_concurrent_writer() {
    let (router, cookie, db, _auth) = admin_app().await;
    let saved = body_json(
        policy_put(
            &router,
            &cookie,
            1,
            json!({"product_id": 1, "rebates": [{
                "type_id": 1, "unit_id": null, "op": "save", "expected": null,
                "value": {"rate_bps": 300, "per_unit_cents": null, "enabled": true,
                          "starts_on": null, "ends_on": null}
            }]}),
        )
        .await,
    )
    .await;
    let stamp = &saved["rebates"][0]["rule"];
    let request = |rate: i64| {
        let router = &router;
        let cookie = &cookie;
        let expected = json!({"id": stamp["id"], "version": stamp["version"],
                              "updated_at": stamp["updated_at"]});
        async move {
            let response = policy_put(
                router,
                cookie,
                1,
                json!({"product_id": 1, "rebates": [{
                    "type_id": 1, "unit_id": null, "op": "save", "expected": expected,
                    "value": {"rate_bps": rate, "per_unit_cents": null, "enabled": true,
                              "starts_on": null, "ends_on": null}
                }]}),
            )
            .await;
            response.status()
        }
    };
    let (first, second) = tokio::join!(request(400), request(500));
    assert_eq!(
        [first, second]
            .iter()
            .filter(|status| **status == StatusCode::OK)
            .count(),
        1,
        "同基线并发只能有一个写成功：{first:?} {second:?}"
    );
    assert_eq!(
        [first, second]
            .iter()
            .filter(|status| **status == StatusCode::CONFLICT)
            .count(),
        1,
        "另一个必须是 409：{first:?} {second:?}"
    );
    let (version, rate): (i64, i64) =
        sqlx::query_as("SELECT version,rate_bps FROM rebate_rules WHERE scope='customer_product'")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(version, 2);
    assert!(rate == 400 || rate == 500);

    // 搭赠同样只允许一个新增提交成功。
    let gift = |no_auto_gift: bool| {
        let tiers = if no_auto_gift {
            json!([])
        } else {
            json!([{"buy_quantity": 5, "gift_product_id": 2, "gift_quantity": 1,
                    "label": "并发赠品档"}])
        };
        json!({"product_id": 1, "gift": {"op": "save", "expected": null, "value": {
            "no_auto_gift": no_auto_gift, "enabled": true, "starts_on": null, "ends_on": null,
            "tiers": tiers
        }}})
    };
    let (first, second) = tokio::join!(
        policy_put(&router, &cookie, 1, gift(true)),
        policy_put(&router, &cookie, 1, gift(false)),
    );
    let statuses = [first.status(), second.status()];
    assert_eq!(
        statuses
            .iter()
            .filter(|status| **status == StatusCode::OK)
            .count(),
        1,
        "{statuses:?}"
    );
    assert_eq!(
        statuses
            .iter()
            .filter(|status| **status == StatusCode::CONFLICT)
            .count(),
        1,
        "{statuses:?}"
    );
    let gifts: i64 = sqlx::query_scalar("SELECT count(*) FROM gift_rules_v2")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(gifts, 1);
}

/// 单连接池下的启动顺序验证：拆分选项校验必须在借写连接之前完成，否则会等连接池超时。
/// 有持久化 4102 缓存 → stale 列表可校验并保存成功；无缓存且上游失败 → 400 拒绝，
/// 同批返利/运费一条也不落库。
#[tokio::test]
async fn customer_policy_split_validation_never_holds_the_single_write_connection() {
    fn split_gift(enabled: bool) -> Value {
        json!({"op": "save", "expected": null, "value": {
            "no_auto_gift": false, "enabled": enabled, "starts_on": null, "ends_on": null,
            "tiers": [{"buy_quantity": 10, "gift_product_id": 2, "gift_quantity": 2,
                       "label": "降级拆分验证", "repeat": false,
                       "split": [{"quantity": 1, "business_type": "赠送"},
                                 {"quantity": 1, "business_type": "促销"}]}]
        }})
    }
    fn body(enabled: bool) -> Value {
        json!({
            "product_id": 1,
            "rebates": [{"type_id": 1, "unit_id": null, "op": "save", "expected": null,
                         "value": {"rate_bps": 300, "per_unit_cents": null, "enabled": true,
                                   "starts_on": null, "ends_on": null}}],
            "gift": split_gift(enabled),
            "freights":[{"unit_id":7,"expected_revision":null,"expected_unit_cents": null, "unit_cents": 0}]
        })
    }
    let pool = || {
        sqlx::sqlite::SqlitePoolOptions::new()
            .max_connections(1)
            .connect("sqlite::memory:")
    };
    let auth = Auth::new(String::new(), false);
    let token = auth
        .issue(Identity {
            username: "tester".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    let cookie = format!("sales_session={token}");
    // 业务类型选项接口不可用；目录仍可校验销售单位。
    let failing_catalog = || {
        catalog::test_catalog_unit_fields(|path, _| {
            if path.starts_with("/v1/fields/sysIcusIInheritIdIidI4102/options") {
                return Err(Error(
                    StatusCode::BAD_GATEWAY,
                    format!("选项服务不可用：{path}").into(),
                ));
            }
            if path.starts_with("/v1/price-schemes/lookup") {
                return Ok((StatusCode::OK, miss_lookup_response()));
            }
            if path.ends_with("/custom/list.asp") {
                return Ok((
                    StatusCode::OK,
                    json!({"header":{"status":0},"body":{"source":{"table":{
                        "cols":[{"id":"customer_id"},{"id":"customer_name"}],
                        "rows":[[1,"模拟客户"]],"page":{"recordcount":1}
                    }}}}),
                ));
            }
            Ok((
                StatusCode::OK,
                unit_rule_products_table(&[
                    json!([
                        12,
                        1,
                        "SKU-1",
                        "测试商品",
                        "箱",
                        7,
                        r#"{"6":"件","7":"箱"}"#,
                        r#"{"6":"1","7":"12"}"#
                    ]),
                    json!([
                        5,
                        2,
                        "SKU-2",
                        "赠品商品",
                        "盒",
                        8,
                        r#"{"8":"盒","9":"包"}"#,
                        r#"{"8":"5","9":"0.5"}"#
                    ]),
                ]),
            ))
        })
    };

    let db = pool().await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    zhibang_settings::persist(
        &db,
        BUSINESS_TYPE_OPTIONS_SETTING_KEY,
        &json!({
            "options": [{"value": "正常", "label": "正常"}, {"value": "赠送", "label": "赠送"},
                        {"value": "促销", "label": "促销"}],
            "fetched_at": "2026-12-01T00:00:00+08:00"
        })
        .to_string(),
    )
    .await
    .unwrap();
    let router = app(
        AppState {
            db: db.clone(),
            catalog: failing_catalog(),
            auth: auth.clone(),
            order_number_prefix: "SO-".into(),
        },
        PathBuf::from("web/dist"),
    );
    let saved = policy_put(&router, &cookie, 1, body(true)).await;
    assert_eq!(saved.status(), StatusCode::OK);
    // 单条旧入口同样在单连接池下完成短事务写入（名称回填在释放连接之后）。
    let legacy = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"customer_product","customer_id":2,"product_id":1,"type_id":1,
               "rate_bps":100,"enabled":true}),
    )
    .await;
    assert_eq!(legacy["version"], 1);

    // 无持久化缓存：降级必须 400 拒绝启用拆分，且同批返利/运费不落库。
    let fresh = pool().await.unwrap();
    sqlx::migrate!().run(&fresh).await.unwrap();
    let router = app(
        AppState {
            db: fresh.clone(),
            catalog: failing_catalog(),
            auth,
            order_number_prefix: "SO-".into(),
        },
        PathBuf::from("web/dist"),
    );
    let (status, rejected) = policy_error(&router, &cookie, 1, body(true)).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{rejected}");
    assert_eq!(rejected["path"], "gift");
    assert!(rejected["error"].as_str().unwrap().contains("无法校验"));
    for table in ["rebate_rules", "gift_rules_v2", "customer_product_freight"] {
        let count: i64 = sqlx::query_scalar(&format!("SELECT count(*) FROM {table}"))
            .fetch_one(&fresh)
            .await
            .unwrap();
        assert_eq!(count, 0, "{table} 不得留下部分写入");
    }
    // 停用状态只校验结构：降级下仍可原样保存历史拆分值。
    let disabled = policy_put(&router, &cookie, 1, body(false)).await;
    assert_eq!(disabled.status(), StatusCode::OK);
}

/// 旧入口与三类 CSV 的既有契约不受组合端点影响（回归）。
#[tokio::test]
async fn legacy_rule_apis_and_all_three_csv_imports_keep_their_contracts() {
    let (router, cookie, db, _auth) = admin_app().await;
    // 旧组合入口（rules.rs）：POST/DELETE 仍按原负载工作。
    let legacy = save_rule(
        &router,
        &cookie,
        "/api/admin/rules/1/1",
        json!({"rebate_bps":300,"gift":{"product_id":2,"buy_quantity":5,"quantity":1,
               "label":"旧组合入口"},"enabled":true}),
    )
    .await;
    assert_eq!(legacy["rebate_bps"], 300);
    assert_eq!(
        quote_for(&router, &cookie, 5).await["lines"]
            .as_array()
            .unwrap()
            .len(),
        2
    );
    assert_eq!(
        delete_with_cookie(&router, "/api/admin/rules/1/1", &cookie)
            .await
            .status(),
        StatusCode::NO_CONTENT
    );
    // 旧返利政策入口（rebate_types.rs）现在走短事务，但负载/状态码不变。
    assert_eq!(
        respond_with_cookie(
            &router,
            "/api/admin/rebate-policies/1/1/1",
            Some(json!({"rate_bps":200,"per_unit_cents":null})),
            Some(&cookie)
        )
        .await
        .status(),
        StatusCode::NO_CONTENT
    );
    let policies = body_json(
        respond_with_cookie(&router, "/api/admin/rebate-policies", None, Some(&cookie)).await,
    )
    .await;
    assert_eq!(policies[0]["rate_bps"], 200);
    assert_eq!(
        delete_with_cookie(&router, "/api/admin/rebate-policies/1/1/1", &cookie)
            .await
            .status(),
        StatusCode::NO_CONTENT
    );
    // 独立返利/搭赠接口与删除的既有语义。
    let rebate = save_rule(
        &router,
        &cookie,
        "/api/admin/rebate-rules",
        json!({"scope":"category","category":"经销商","type_id":1,"rate_bps":200,"enabled":true}),
    )
    .await;
    assert_eq!(rebate["version"], 1);
    assert_eq!(
        delete_with_cookie(
            &router,
            &format!("/api/admin/rebate-rules/{}", rebate["id"]),
            &cookie
        )
        .await
        .status(),
        StatusCode::NO_CONTENT
    );
    let gift = save_rule(
        &router,
        &cookie,
        "/api/admin/gift-rules",
        json!({"scope":"all","product_id":3,"enabled":true,"tiers":[
            {"buy_quantity":3,"gift_product_id":2,"gift_quantity":1,"label":"旧通用档"}
        ]}),
    )
    .await;
    assert_eq!(gift["version"], 1);
    assert_eq!(
        delete_with_cookie(
            &router,
            &format!("/api/admin/gift-rules/{}", gift["id"]),
            &cookie
        )
        .await
        .status(),
        StatusCode::NO_CONTENT
    );
    // 运费独立接口。
    assert_eq!(
        put_with_cookie(
            &router,
            "/api/admin/freight/1/2/1",
            json!({"unit_cents": 250,"expected_revision":null}),
            &cookie
        )
        .await
        .status(),
        StatusCode::OK
    );
    assert_eq!(
        delete_with_cookie(
            &router,
            "/api/admin/freight/1/2/1?expected_revision=1",
            &cookie
        )
        .await
        .status(),
        StatusCode::NO_CONTENT
    );

    // 三类 CSV：返利、搭赠、运费走各自原路径与模板/预览/确认行为。
    let rebate_csv = "适用范围,客户类别,客户编号,客户名称,销售商品编号,销售商品名称,返利种类,返利方式,返利值,启用规则,生效日,截止日\n\
客户指定商品,,C001,禾川商贸（演示）,DEMO-001,荞麦窝窝头,正常返利,成交额比例,5,是,,\n";
    let imported = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/policy-import/rebate-rules",
            Some(json!({"csv": rebate_csv})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(imported["count"], 1);
    let gift_csv = "适用范围,客户编号,客户名称,销售商品编号,销售商品名称,自动搭赠安排,买入门槛,赠品商品编号,赠品商品名称,每档赠送数量,规则名称,赠送方式,单订单最多触发次数,启用规则,生效日,截止日\n\
指定客户,C001,禾川商贸（演示）,DEMO-001,荞麦窝窝头,按本页档位赠送,10,DEMO-002,红糖馒头,1,CSV导入档,每满门槛赠一次,,是,,\n";
    let imported = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/policy-import/gift-rules",
            Some(json!({"csv": gift_csv})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(imported["count"], 1);
    let customers: i64 = sqlx::query_scalar(
        "SELECT count(*) FROM gift_rules_v2 WHERE scope='customer' AND customer_id=1 AND product_id=1",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert_eq!(customers, 1);
    // 拆分坐标保护仍对旧 CSV 生效：同坐标已有拆分规则时整批 400 且带行号。
    sqlx::query("UPDATE gift_rules_v2 SET tiers_json=? WHERE scope='customer' AND customer_id=1 AND product_id=1")
        .bind(json!([{"buy_quantity":10,"gift_product_id":2,"gift_quantity":2,"label":"拆分保护","repeat":false,
                     "max_uses":null,"buy_unit_id":null,"gift_unit_id":null,
                     "split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}]).to_string())
        .execute(&db)
        .await
        .unwrap();
    let blocked = respond_with_cookie(
        &router,
        "/api/admin/policy-import/gift-rules",
        Some(json!({"csv": gift_csv})),
        Some(&cookie),
    )
    .await;
    assert_eq!(blocked.status(), StatusCode::BAD_REQUEST);
    let blocked = body_json_lossy(blocked).await;
    assert!(
        blocked["error"].as_str().unwrap().contains("拆分搭赠规则"),
        "{blocked}"
    );
    // 运费 CSV：模板 → 预览 → 确认。
    let template = respond_with_cookie(
        &router,
        "/api/admin/freight/import/template",
        None,
        Some(&cookie),
    )
    .await;
    assert_eq!(template.status(), StatusCode::OK);
    assert!(
        template.headers()[header::CONTENT_TYPE]
            .to_str()
            .unwrap()
            .contains("text/csv")
    );
    let freight_csv = "customer_code,customer_name,product_code,product_name,unit_name,unit_price\n\
C001,禾川商贸（演示）,DEMO-003,杂粮发糕,箱,6.50\n";
    let preview = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/preview",
            Some(json!({"content": freight_csv})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(preview["summary"]["new"], 1);
    let confirmed = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight/import/confirm",
            Some(json!({"content": freight_csv,"preview_token":preview["preview_token"]})),
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(confirmed["created"], 1);
    assert_eq!(confirmed["errors"], json!([]));
    let rate = body_json(
        respond_with_cookie(
            &router,
            "/api/admin/freight?customer_id=1&product_id=3",
            None,
            Some(&cookie),
        )
        .await,
    )
    .await;
    assert_eq!(rate["rates"][0]["unit_cents"], 650);
}

/// P2-1：必填可空基线、严格档位 DTO 与本地化路径拒绝。
#[tokio::test]
async fn customer_policy_requires_explicit_baselines_and_strict_tiers() {
    let (router, cookie, db, _auth) = admin_app().await;
    let rebate_value = json!({"rate_bps": 100, "per_unit_cents": null, "enabled": true,
                              "starts_on": null, "ends_on": null});

    // 1) 返利 op 缺失 expected：必填字段缺失必须 400，且不能静默当作 expected:null 落库。
    let (status, body) = policy_error(
        &router,
        &cookie,
        1,
        json!({"product_id": 1, "rebates": [{
            "type_id": 1, "unit_id": null, "op": "save", "value": rebate_value
        }]}),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert!(
        body["error"].as_str().unwrap().contains("请求体格式不正确"),
        "{body}"
    );

    // 2) 搭赠 op 缺失 expected。
    let (status, body) = policy_error(
        &router,
        &cookie,
        1,
        json!({"product_id": 1, "gift": {"op": "save", "value": {
            "no_auto_gift": true, "enabled": true, "starts_on": null, "ends_on": null, "tiers": []
        }}}),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert!(
        body["error"].as_str().unwrap().contains("请求体格式不正确"),
        "{body}"
    );

    // 3) 运费缺失 expected_unit_cents。
    let (status, body) = policy_error(
        &router,
        &cookie,
        1,
        json!({"product_id": 1, "freights":[{"unit_id":1,"expected_revision":null,"unit_cents":125}]}),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert!(
        body["error"].as_str().unwrap().contains("请求体格式不正确"),
        "{body}"
    );

    // 以上三例全部应在任何写入前被拒绝。
    for table in ["rebate_rules", "gift_rules_v2", "customer_product_freight"] {
        let count: i64 = sqlx::query_scalar(&format!("SELECT count(*) FROM {table}"))
            .fetch_one(&db)
            .await
            .unwrap();
        assert_eq!(count, 0, "{table}");
    }

    // 4) expected_unit_cents 非法范围（-1 / 超上限）：400 定位 freight，不是 409。
    for cents in [-1, 1_000_001] {
        let (status, body) = policy_error(
            &router,
            &cookie,
            1,
            json!({"product_id": 1, "freights":[{"unit_id":1,"expected_revision":1,"expected_unit_cents": cents, "unit_cents": 0}]}),
        )
        .await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{cents}: {body}");
        assert_eq!(body["path"], "freights.0", "{body}");
    }

    // 5) 聚合档位 DTO 拒绝未知字段（独立规则入口的宽松负载不被收紧）。
    let tier_with = |extra: Value| {
        let mut tier = json!({"buy_quantity": 5, "gift_product_id": 2, "gift_quantity": 1,
                              "label": "严格档位", "repeat": false});
        tier.as_object_mut()
            .unwrap()
            .extend(extra.as_object().unwrap().clone());
        tier
    };
    let gift_with_tier = |tier: Value| {
        json!({"product_id": 1, "gift": {"op": "save", "expected": null, "value": {
            "no_auto_gift": false, "enabled": true, "starts_on": null, "ends_on": null,
            "tiers": [tier]
        }}})
    };
    let (status, body) = policy_error(
        &router,
        &cookie,
        1,
        gift_with_tier(tier_with(json!({"unknown_tier": 1}))),
    )
    .await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert!(
        body["error"].as_str().unwrap().contains("请求体格式不正确"),
        "{body}"
    );

    let tier = {
        let mut t = tier_with(json!({}));
        t["split"] = json!([{"quantity": 1, "business_type": "赠送", "unknown_split": 1},
                            {"quantity": 1, "business_type": "促销"}]);
        t["gift_quantity"] = json!(2);
        t
    };
    let (status, body) = policy_error(&router, &cookie, 1, gift_with_tier(tier)).await;
    assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
    assert!(
        body["error"].as_str().unwrap().contains("请求体格式不正确"),
        "{body}"
    );

    // 6) 非法路径参数 abc：统一 JSON 中文 400，不透英文纯文本。
    let response = put_with_cookie(
        &router,
        "/api/admin/customer-policies/abc",
        json!({"product_id": 1, "freights":[{"unit_id":1,"expected_revision":null,"expected_unit_cents": null, "unit_cents": 0}]}),
        &cookie,
    )
    .await;
    assert_eq!(response.status(), StatusCode::BAD_REQUEST);
    let content_type = response
        .headers()
        .get(header::CONTENT_TYPE)
        .and_then(|value| value.to_str().ok())
        .unwrap_or_default()
        .to_owned();
    assert!(content_type.contains("application/json"), "{content_type}");
    let body = body_json_lossy(response).await;
    let error = body["error"].as_str().unwrap();
    assert!(
        error
            .chars()
            .any(|c| ('\u{4e00}'..='\u{9fff}').contains(&c)),
        "{body}"
    );
    assert!(!error.to_lowercase().contains("invalid digit"), "{body}");
    assert!(!error.to_lowercase().contains("expected integer"), "{body}");
}
