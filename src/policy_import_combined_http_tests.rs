use super::*;

const HEADER: &str = "客户名称,销售商品名称,销售单位,定额返利（元）,返利比例（%）,搭赠买入量,搭赠赠送量,赠品单位,每单位运费（元）,客户编号,销售商品编号,赠品商品名称,赠品商品编号,返利种类,返利适用范围,客户类别,返利启用,返利生效日,返利截止日,搭赠适用范围,自动搭赠安排,搭赠规则名称,赠送方式,单订单最多触发次数,搭赠启用,搭赠生效日,搭赠截止日";

fn catalog() -> Catalog {
    catalog::test_catalog_unit_fields(|path, _| {
        let (columns, rows) = if path.ends_with("/custom/list.asp") {
            (
                vec!["customer_id", "customer_code", "customer_name"],
                json!([
                    [1, "KU-1", "模拟甲"],
                    [2, "KU-2", "模拟乙"],
                    [3, "KU-3", "同名"],
                    [4, "KU-4", "同名"]
                ]),
            )
        } else {
            assert!(path.ends_with("/product/billlist.asp"), "{path}");
            (
                vec![
                    "product_id",
                    "product_code",
                    "product_name",
                    "unit",
                    "unit_id",
                    "unit_names",
                ],
                json!([
                    [1,"SKU-1","模拟点心","包",11,{"11":"包","12":"件"}],
                    [2,"SKU-2","赠品甲","盒",31,{"31":"盒","32":"盒"}],
                    [3,"SKU-3","同名商品","件",41,{"41":"件"}],
                    [4,"SKU-4","同名商品","件",51,{"51":"件"}],
                ]),
            )
        };
        let columns: Vec<_> = columns.into_iter().map(|id| json!({"id": id})).collect();
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols": columns, "rows": rows, "page": {"total":rows.as_array().unwrap().len()}
            }}}),
        ))
    })
}

fn csv(rows: &[&[(usize, &str)]]) -> String {
    let mut csv = format!("{HEADER}\n");
    for fields in rows {
        let mut row = [""; 27];
        for &(column, value) in *fields {
            row[column] = value;
        }
        csv.push_str(&row.join(","));
        csv.push('\n');
    }
    csv
}

const PACK: &[(usize, &str)] = &[
    (0, "模拟甲"),
    (1, "模拟点心"),
    (2, "包"),
    (3, "1.25"),
    (5, "10"),
    (6, "1"),
    (7, "包"),
    (8, "0.50"),
];
const CASE: &[(usize, &str)] = &[
    (0, "模拟甲"),
    (1, "模拟点心"),
    (2, "件"),
    (4, "2.5"),
    (5, "10"),
    (6, "2"),
    (7, "件"),
    (8, "0.50"),
];

async fn inspect(router: &Router, cookie: &str, csv: &str, overwrite: bool) -> Value {
    let (status, body) = post(
        router,
        cookie,
        &format!("{COMBINED_PATH}/preview"),
        json!({"csv":csv,"overwrite":overwrite}),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{body}");
    body
}

fn confirm_body(csv: &str, checked: &Value, overwrite: bool) -> Value {
    assert!(checked["preview_token"].is_string(), "{checked}");
    let mut submit = confirmation(csv, checked);
    submit["overwrite"] = json!(overwrite);
    submit
}

async fn apply(router: &Router, cookie: &str, submit: &Value) -> (StatusCode, Value) {
    post(
        router,
        cookie,
        &format!("{COMBINED_PATH}/confirm"),
        submit.clone(),
    )
    .await
}

async fn freight_versions(db: &SqlitePool) -> i64 {
    sqlx::query_scalar("SELECT count(*) FROM customer_product_freight_audit")
        .fetch_one(db)
        .await
        .unwrap()
}

const LEGACY_CASE: &[(usize, &str)] = &[
    (0, "模拟甲"),
    (1, "模拟点心"),
    (2, "件"),
    (3, "1.25"),
    (5, "10"),
    (6, "2"),
    (8, "0.50"),
];

fn gift_unit_catalog(dictionary: bool) -> Catalog {
    fn response(path: &str, units: Value) -> (StatusCode, Value) {
        if path.starts_with("/v1/price-schemes/lookup") {
            return (
                StatusCode::OK,
                json!({"ok":true,"lookup":{"found":false,"effective_now":false,"price_e4":null}}),
            );
        }
        let (columns, rows) = if path.ends_with("/custom/list.asp") {
            (vec!["customer_id", "customer_name"], json!([[7, "模拟甲"]]))
        } else {
            assert!(path.ends_with("/product/billlist.asp"), "{path}");
            (
                vec![
                    "product_id",
                    "product_code",
                    "product_name",
                    "unit",
                    "unit_id",
                    "price",
                    "unit_names",
                    "unit_prices",
                ],
                json!([[1, "SKU-1", "模拟点心", "件", 7, 12, units, {"7":12}]]),
            )
        };
        let columns: Vec<_> = columns.into_iter().map(|id| json!({"id": id})).collect();
        (
            StatusCode::OK,
            json!({"source":{"table":{"cols":columns,"rows":rows,"page":{"total":1}}}}),
        )
    }
    if dictionary {
        catalog::test_catalog_unit_fields(|path, _| Ok(response(path, json!({"7":"件","8":"包"}))))
    } else {
        catalog::test_catalog(|path, _| Ok(response(path, Value::Null)))
    }
}

fn gift_unit_csv(unit: &str) -> String {
    let mut fields = LEGACY_CASE.to_vec();
    fields.push((7, unit));
    csv(&[&fields])
}

async fn quote_gift_case(router: &Router, cookie: &str) -> Value {
    let response = respond_with_cookie(
        router,
        "/api/quote",
        Some(json!({
            "request_id": Uuid::new_v4(),
            "customer_id": 7,
            "items": [{"product_id":1,"unit_id":7,"quantity":10}]
        })),
        Some(cookie),
    )
    .await;
    let status = response.status();
    let body = response.into_body().collect().await.unwrap().to_bytes();
    assert_eq!(status, StatusCode::OK, "{}", String::from_utf8_lossy(&body));
    serde_json::from_slice(&body).unwrap()
}

#[tokio::test]
async fn legacy_sales_fallback_cannot_be_imported_as_a_fixed_gift_unit() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, _) = router_for(&db, gift_unit_catalog(false)).await;
    let good_row = &[(0, "模拟甲"), (1, "模拟点心"), (2, "件"), (8, "0.50")];
    let mut bad_row = LEGACY_CASE.to_vec();
    bad_row.push((7, "件"));
    let file = csv(&[good_row, &bad_row]);
    let checked = inspect(&router, &cookie, &file, false).await;
    assert!(checked["preview_token"].is_null(), "{checked}");
    let issue = &checked["issues"][0];
    assert_eq!(issue["line"], 3, "{checked}");
    assert_eq!(issue["field"], "赠品单位", "{checked}");
    assert!(issue["message"].as_str().unwrap().contains("默认单位"));
    assert_eq!(counts(&db).await, (0, 0, 0, 0));
    assert_eq!(freight_versions(&db).await, 0);
    let quote = quote_gift_case(&router, &cookie).await;
    assert_eq!(quote["lines"].as_array().unwrap().len(), 1, "{quote}");
    assert_eq!(quote["freight_cents"], 0);
}

#[tokio::test]
async fn confirmed_default_and_dictionary_gift_units_quote_with_the_selected_unit() {
    for (dictionary, gift_label, gift_id) in [(false, "默认单位", 7), (true, "包", 8)] {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        let (router, cookie, _) = router_for(&db, gift_unit_catalog(dictionary)).await;
        let file = gift_unit_csv(gift_label);
        let checked = inspect(&router, &cookie, &file, false).await;
        assert_eq!(checked["issues"], json!([]), "{checked}");
        let (status, receipt) =
            apply(&router, &cookie, &confirm_body(&file, &checked, false)).await;
        assert_eq!(status, StatusCode::OK, "{receipt}");
        let quote = quote_gift_case(&router, &cookie).await;
        assert_eq!(quote["lines"].as_array().unwrap().len(), 2, "{quote}");
        assert_eq!(quote["lines"][0]["unit_id"], 7);
        assert_eq!(quote["lines"][0]["quantity"], 10);
        assert_eq!(quote["lines"][1]["unit_id"], gift_id);
        assert_eq!(quote["lines"][1]["quantity"], 2);
        assert_eq!(quote["lines"][1]["gift"], true);
        assert_eq!(quote["freight_cents"], if dictionary { 500 } else { 600 });
    }
}

#[tokio::test]
async fn lost_gift_dictionary_rejects_confirmation_and_retained_fixed_unit() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let (complete, complete_cookie, _) = router_for(&db, gift_unit_catalog(true)).await;
    let (legacy, legacy_cookie, _) = router_for(&db, gift_unit_catalog(false)).await;
    let file = gift_unit_csv("件");
    let checked = inspect(&complete, &complete_cookie, &file, false).await;
    let submit = confirm_body(&file, &checked, false);
    let (status, rejected) = apply(&legacy, &legacy_cookie, &submit).await;
    assert_eq!(status, StatusCode::CONFLICT, "{rejected}");
    assert_eq!(rejected["code"], "preview_stale");
    assert_eq!(rejected["issues"][0]["field"], "赠品单位");
    assert_eq!(counts(&db).await, (0, 0, 0, 1));
    assert_eq!(freight_versions(&db).await, 0);

    let submit = confirm_body(&file, &checked, false);
    let (status, receipt) = apply(&complete, &complete_cookie, &submit).await;
    assert_eq!(status, StatusCode::OK, "{receipt}");
    let retained = inspect(&legacy, &legacy_cookie, &gift_unit_csv(""), true).await;
    assert!(retained["preview_token"].is_null(), "{retained}");
    assert_eq!(retained["issues"][0]["field"], "赠品单位");
    assert_eq!(counts(&db).await, (1, 1, 2, 2));
    assert_eq!(freight_versions(&db).await, 1);
}

#[tokio::test]
async fn template_creates_independent_freight_units_once() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, auth) = router_for(&db, catalog()).await;
    let path = format!("{COMBINED_PATH}/template");
    let staff = session_cookie(&auth, "import-fixture-staff", false).await;
    let response = respond_with_cookie(&router, &path, None, Some(&staff)).await;
    assert_eq!(response.status(), StatusCode::FORBIDDEN);
    let response = respond_with_cookie(&router, &path, None, Some(&cookie)).await;
    assert_eq!(response.status(), StatusCode::OK);
    assert_eq!(
        response.headers()[header::CONTENT_TYPE],
        "text/csv; charset=utf-8"
    );
    let body = response.into_body().collect().await.unwrap().to_bytes();
    let template = std::str::from_utf8(&body).unwrap();
    assert!(template.starts_with(&format!("\u{feff}{HEADER}\r\n")));
    let checked = inspect(&router, &cookie, template, false).await;
    assert_eq!(checked["count"], 6);
    assert_eq!(checked["row_count"], 3);
    assert_eq!(checked["issues"], json!([]));
    assert_eq!(
        checked["rows"][0]["sale_unit"],
        json!({"id":11,"name":"包"})
    );
    assert_eq!(
        checked["rows"][1]["gift_unit"],
        json!({"id":12,"name":"件"})
    );
    let impacts = checked["impacts"].as_array().unwrap();
    assert_eq!(impacts[0]["new_state"]["per_unit_cents"], 125);
    assert_eq!(impacts[1]["new_state"]["rate_bps"], 250);
    assert_eq!(impacts[2]["kind"], "gift");
    assert_eq!(impacts[2]["new_tiers"][0]["buy_unit_name"], "包");
    assert_eq!(impacts[2]["new_tiers"][1]["gift_unit_name"], "件");
    assert_eq!(impacts[3]["kind"], "freight");
    assert_eq!(impacts[3]["lines"], json!([2]));
    assert_eq!(
        impacts[3]["new_state"],
        json!({"unit_id":11,"unit_cents":50})
    );
    assert_eq!(
        impacts[4]["new_state"],
        json!({"unit_id":12,"unit_cents":150})
    );
    assert_eq!(
        impacts[5]["new_state"],
        json!({"unit_id":11,"unit_cents":0})
    );
    assert_eq!(counts(&db).await, (0, 0, 0, 0));
    assert_eq!(freight_versions(&db).await, 0);

    let submit = confirm_body(template, &checked, false);
    let (status, receipt) = apply(&router, &cookie, &submit).await;
    assert_eq!(status, StatusCode::OK, "{receipt}");
    assert_eq!(receipt["created"], 6);
    let id = submit["batch_id"].as_str().unwrap();
    assert_eq!(
        get_receipt(&router, &cookie, COMBINED_PATH, id).await.1,
        receipt
    );
    let audit: Vec<(i64, Option<i64>, i64, String, String)> = sqlx::query_as(
        "SELECT customer_id, old_unit_cents, new_unit_cents, actor, batch_id FROM customer_product_freight_audit ORDER BY customer_id"
    ).fetch_all(&db).await.unwrap();
    assert_eq!(
        audit,
        [
            (1, None, 50, TEST_ADMIN.to_owned(), id.to_owned()),
            (1, None, 150, TEST_ADMIN.to_owned(), id.to_owned()),
            (2, None, 0, TEST_ADMIN.to_owned(), id.to_owned()),
        ]
    );
    let unchanged = inspect(&router, &cookie, template, false).await;
    assert_eq!(unchanged["unchanged"], 6);
    assert_eq!(
        apply(&router, &cookie, &confirm_body(template, &unchanged, false))
            .await
            .0,
        StatusCode::OK
    );
    assert_eq!(counts(&db).await, (2, 1, 3, 2));
    assert_eq!(freight_versions(&db).await, 3);
}

#[tokio::test]
async fn conflicts_report_physical_rows_and_independent_fields() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, _) = router_for(&db, catalog()).await;
    let csv = csv(&[
        PACK,
        &[],
        &[(0, "模拟甲"), (1, "模拟点心"), (2, "包"), (8, "0.60")],
        PACK,
        &[
            (0, "同名"),
            (1, "同名商品"),
            (3, "0"),
            (4, "2"),
            (8, "0.001"),
        ],
        &[
            (0, "模拟甲"),
            (1, "模拟点心"),
            (2, "包"),
            (5, "20"),
            (6, "1"),
            (7, "盒"),
            (11, "赠品甲"),
        ],
        &[
            (0, "模拟甲"),
            (1, "模拟点心"),
            (2, "包"),
            (5, "50"),
            (6, "1"),
        ],
        &[(0, "模拟甲"), (1, "模拟点心"), (2, "箱"), (8, "0")],
    ]);
    let checked = inspect(&router, &cookie, &csv, true).await;
    assert!(checked["preview_token"].is_null());
    let issues = checked["issues"].as_array().unwrap();
    for (line, field, code) in [
        (4, "每单位运费（元）", "freight_conflict"),
        (5, "定额返利（元）", "duplicate_rebate"),
        (5, "搭赠买入量", "duplicate_tier"),
        (6, "客户名称", "directory_ambiguous"),
        (6, "销售商品名称", "directory_ambiguous"),
        (6, "销售单位", "unit_required"),
        (6, "返利比例（%）", "rebate_method_conflict"),
        (6, "每单位运费（元）", "invalid_value"),
        (7, "赠品单位", "unit_ambiguous"),
        (9, "销售单位", "unit_not_found"),
    ] {
        assert!(
            issues.iter().any(|issue| issue["line"] == line
                && issue["field"] == field
                && issue["code"] == code),
            "missing {line} {field} {code}: {issues:?}"
        );
    }
    let only_missing = csv_from_row_without_gift_unit();
    let missing = inspect(&router, &cookie, &only_missing, true).await;
    assert_eq!(missing["issues"][0]["field"], "赠品单位");
    assert_eq!(missing["issues"][0]["code"], "unit_required");
    assert_eq!(counts(&db).await, (0, 0, 0, 0));
    assert_eq!(freight_versions(&db).await, 0);
}

fn csv_from_row_without_gift_unit() -> String {
    csv(&[&[
        (0, "模拟甲"),
        (1, "模拟点心"),
        (2, "包"),
        (5, "50"),
        (6, "1"),
    ]])
}

#[tokio::test]
async fn merging_preserves_other_units_remarks_and_split_tiers() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, _) = router_for(&db, catalog()).await;
    let seed = csv(&[
        PACK,
        CASE,
        &[
            (2, "全部单位"),
            (3, "0.10"),
            (9, "ku-1"),
            (10, "sku-1"),
            (5, "2"),
            (6, "1"),
            (7, "默认单位"),
        ],
    ]);
    let checked = inspect(&router, &cookie, &seed, false).await;
    assert_eq!(
        apply(&router, &cookie, &confirm_body(&seed, &checked, false))
            .await
            .0,
        StatusCode::OK
    );
    sqlx::raw_sql(
        "INSERT INTO rebate_types(id,name) VALUES (2,'模拟陈列费');
         INSERT INTO rebate_rules(scope,customer_id,product_id,type_id,unit_id,rate_bps,updated_at)
         VALUES ('customer_product',1,1,2,11,10,'2026-12-01');
         UPDATE rebate_rules SET enabled=0, starts_on='2026-12-01' WHERE unit_id=11 AND type_id=1;
         UPDATE gift_rules_v2 SET tiers_json=json_insert(tiers_json,'$[2].split',
            json('[{\"quantity\":1,\"business_type\":\"赠送\"},{\"quantity\":1,\"business_type\":\"样品\"}]'));
         INSERT INTO customer_product_remarks VALUES (1,1,'模拟备注','fixture-remark')"
    ).execute(&db).await.unwrap();
    let patch = csv(&[&[
        (0, "模拟甲"),
        (1, "模拟点心"),
        (2, "包"),
        (3, "0"),
        (5, "10"),
        (6, "3"),
        (8, "0"),
    ]]);
    let protected = inspect(&router, &cookie, &patch, false).await;
    assert!(protected["preview_token"].is_null());
    assert_eq!(protected["issues"].as_array().unwrap().len(), 3);
    assert!(
        protected["issues"]
            .as_array()
            .unwrap()
            .iter()
            .all(|issue| issue["code"] == "overwrite_required")
    );
    let checked = inspect(&router, &cookie, &patch, true).await;
    let impacts = checked["impacts"].as_array().unwrap();
    assert_eq!(impacts[0]["old_state"]["per_unit_cents"], 125);
    assert_eq!(
        impacts[0]["new_state"],
        json!({"enabled":false,"starts_on":"2026-12-01","ends_on":null,"rate_bps":0,"per_unit_cents":0})
    );
    assert_eq!(impacts[1]["replaces_entire_group"], false);
    assert_eq!(impacts[1]["old_tiers"][0], impacts[1]["new_tiers"][0]);
    assert_eq!(impacts[1]["old_tiers"][2], impacts[1]["new_tiers"][2]);
    assert_eq!(impacts[1]["new_tiers"][1]["gift_unit_id"], 11);
    let receipt = apply(&router, &cookie, &confirm_body(&patch, &checked, true)).await;
    assert_eq!(receipt.0, StatusCode::OK, "{}", receipt.1);
    assert_eq!(receipt.1["overwritten"], 3);
    type RebateRow = (i64, Option<i64>, i64, Option<i64>, i64);
    let untouched: Vec<RebateRow> = sqlx::query_as(
        "SELECT type_id,unit_id,rate_bps,per_unit_cents,version FROM rebate_rules WHERE type_id!=1 OR unit_id IS NULL OR unit_id!=11 ORDER BY type_id,unit_id"
    ).fetch_all(&db).await.unwrap();
    assert_eq!(
        untouched,
        [
            (1, None, 0, Some(10), 1),
            (1, Some(12), 250, None, 1),
            (2, Some(11), 10, None, 1)
        ]
    );
    let remark: (String, String) =
        sqlx::query_as("SELECT remark,version FROM customer_product_remarks")
            .fetch_one(&db)
            .await
            .unwrap();
    assert_eq!(remark, ("模拟备注".to_owned(), "fixture-remark".to_owned()));
    for (file, code) in [
        (csv(&[CASE]), "split_protected"),
        (
            csv(&[&[(0, "模拟甲"), (1, "模拟点心"), (20, "不自动搭赠")]]),
            "gift_group_protected",
        ),
        (
            csv(&[&[
                (0, "模拟甲"),
                (1, "模拟点心"),
                (2, "包"),
                (5, "10"),
                (6, "3"),
                (24, "否"),
            ]]),
            "gift_group_protected",
        ),
    ] {
        let result = inspect(&router, &cookie, &file, true).await;
        assert!(result["preview_token"].is_null());
        assert_eq!(result["issues"][0]["code"], code, "{result}");
    }
}

#[tokio::test]
async fn advanced_scopes_and_rule_windows_share_one_batch() {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, _) = router_for(&db, catalog()).await;
    let input = csv(&[
        &[
            (4, "0"),
            (14, "客户类别"),
            (15, "模拟类别"),
            (16, "否"),
            (17, "2026-12-01"),
            (18, "2026-12-31"),
        ],
        &[(0, "模拟乙"), (4, "6.75"), (14, "客户全部商品")],
        &[
            (1, "模拟点心"),
            (2, "全部单位"),
            (5, "8"),
            (6, "2"),
            (7, "默认单位"),
            (11, "赠品甲"),
            (19, "所有客户"),
            (21, "模拟循环赠"),
            (22, "每满门槛赠一次"),
            (23, "3"),
            (25, "2026-12-10"),
        ],
        &[(0, "模拟甲"), (1, "模拟点心"), (20, "不自动搭赠")],
    ]);
    let checked = inspect(&router, &cookie, &input, false).await;
    assert_eq!(checked["issues"], json!([]));
    assert_eq!(
        checked["rows"][2]["sale_unit"],
        json!({"id":null,"name":"全部单位"})
    );
    let initial = apply(&router, &cookie, &confirm_body(&input, &checked, false)).await;
    assert_eq!(initial.0, StatusCode::OK, "{}", initial.1);
    assert_eq!(initial.1["created"], 4);

    let state: (String,i64,bool,Option<String>,Option<String>) = sqlx::query_as(
        "SELECT category,rate_bps,enabled,starts_on,ends_on FROM rebate_rules WHERE scope='category'"
    ).fetch_one(&db).await.unwrap();
    assert_eq!(
        state,
        (
            "模拟类别".to_owned(),
            0,
            false,
            Some("2026-12-01".to_owned()),
            Some("2026-12-31".to_owned())
        )
    );
    let blocked: bool = sqlx::query_scalar(
        "SELECT no_auto_gift FROM gift_rules_v2 WHERE scope='customer' AND customer_id=1",
    )
    .fetch_one(&db)
    .await
    .unwrap();
    assert!(blocked);
    let specific = inspect(&router, &cookie, &csv(&[PACK]), true).await;
    assert_eq!(specific["issues"][0]["code"], "gift_group_protected");
    let without_clear = csv(&[&[
        (1, "模拟点心"),
        (2, "全部单位"),
        (5, "8"),
        (6, "2"),
        (11, "赠品甲"),
        (19, "所有客户"),
        (22, "达标只赠一次"),
    ]]);
    let checked = inspect(&router, &cookie, &without_clear, true).await;
    assert_eq!(checked["issues"][0]["code"], "tier_limit_requires_repeat");
    let clear = csv(&[
        &[(4, "1"), (14, "客户类别"), (15, "模拟类别"), (18, "不限")],
        &[
            (1, "模拟点心"),
            (2, "全部单位"),
            (5, "8"),
            (6, "2"),
            (11, "赠品甲"),
            (19, "所有客户"),
            (22, "达标只赠一次"),
            (23, "不限"),
            (25, "不限"),
        ],
    ]);
    let checked = inspect(&router, &cookie, &clear, true).await;
    let impacts = checked["impacts"].as_array().unwrap();
    assert_eq!(impacts[0]["new_state"]["ends_on"], Value::Null);
    assert_eq!(impacts[1]["new_state"]["starts_on"], Value::Null);
    assert_eq!(impacts[1]["new_tiers"][0]["max_uses"], Value::Null);
    assert_eq!(impacts[1]["new_tiers"][0]["label"], "模拟循环赠");
    assert_eq!(
        apply(&router, &cookie, &confirm_body(&clear, &checked, true))
            .await
            .0,
        StatusCode::OK
    );

    let disagree = csv(&[
        &[
            (0, "模拟乙"),
            (1, "模拟点心"),
            (2, "包"),
            (5, "8"),
            (6, "2"),
            (7, "包"),
            (25, "2026-12-10"),
        ],
        &[
            (0, "模拟乙"),
            (1, "模拟点心"),
            (2, "件"),
            (5, "8"),
            (6, "2"),
            (7, "件"),
            (25, "不限"),
        ],
    ]);
    let checked = inspect(&router, &cookie, &disagree, true).await;
    assert_eq!(checked["issues"][0]["code"], "gift_group_mismatch");
    assert_eq!(checked["issues"][0]["line"], 3);
    assert_eq!(checked["issues"][0]["field"], "搭赠生效日");
}

#[tokio::test]
async fn failed_receipt_insert_rolls_back_all_three_changes_and_retry_is_recoverable() {
    let file = TestDb::new();
    let db = file.connect().await;
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, _) = router_for(&db, catalog()).await;
    let input = csv(&[PACK, CASE]);
    let checked = inspect(&router, &cookie, &input, false).await;
    let submit = confirm_body(&input, &checked, false);
    let id = submit["batch_id"].as_str().unwrap();
    sqlx::query(
        "CREATE TRIGGER fixture_reject_receipt BEFORE INSERT ON policy_import_batches
        BEGIN SELECT RAISE(ABORT, 'fixture rejected receipt'); END",
    )
    .execute(&db)
    .await
    .unwrap();
    assert_eq!(
        apply(&router, &cookie, &submit).await.0,
        StatusCode::INTERNAL_SERVER_ERROR
    );
    assert_eq!(counts(&db).await, (0, 0, 0, 0));
    assert_eq!(freight_versions(&db).await, 0);
    assert_eq!(
        freight::latest_revision(&mut db.acquire().await.unwrap(), 1, 1, 11)
            .await
            .unwrap(),
        None
    );
    assert_eq!(
        get_receipt(&router, &cookie, COMBINED_PATH, id).await.1["code"],
        "batch_pending"
    );
    sqlx::query("DROP TRIGGER fixture_reject_receipt")
        .execute(&db)
        .await
        .unwrap();
    let committed = apply(&router, &cookie, &submit).await;
    assert_eq!(committed.0, StatusCode::OK, "{}", committed.1);
    assert_eq!(counts(&db).await, (2, 1, 3, 1));
    assert_eq!(freight_versions(&db).await, 2);
    db.close().await;

    let reopened = file.connect().await;
    let (router, cookie, _) = router_for(&reopened, Catalog::Unconfigured).await;
    assert_eq!(
        get_receipt(&router, &cookie, COMBINED_PATH, id).await,
        committed
    );
    assert_eq!(
        close_batch(&router, &cookie, COMBINED_PATH, id).await,
        committed
    );
    assert_eq!(apply(&router, &cookie, &submit).await, committed);
    reopened.close().await;
}

#[tokio::test]
async fn freight_revision_and_overwrite_option_fence_concurrent_confirms() {
    let file = TestDb::new();
    let db = file.connect().await;
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, _) = router_for(&db, catalog()).await;
    sqlx::query("INSERT INTO customer_product_freight VALUES(1,1,11,25)")
        .execute(&db)
        .await
        .unwrap();
    let input = csv(&[PACK, CASE]);
    let checked = inspect(&router, &cookie, &input, true).await;
    let stale = confirm_body(&input, &checked, true);
    sqlx::raw_sql(
        "UPDATE customer_product_freight SET unit_cents=99;
         UPDATE customer_product_freight SET unit_cents=25;",
    )
    .execute(&db)
    .await
    .unwrap();
    let rejected = apply(&router, &cookie, &stale).await;
    assert_eq!(rejected.0, StatusCode::CONFLICT);
    assert_eq!(rejected.1["code"], "preview_stale");
    assert_eq!(counts(&db).await, (0, 0, 0, 1));
    assert_eq!(freight_versions(&db).await, 3);

    let fresh = inspect(&router, &cookie, &input, true).await;
    let wrong_option = confirm_body(&input, &fresh, false);
    let rejected = apply(&router, &cookie, &wrong_option).await;
    assert_eq!(rejected.1["code"], "preview_stale");
    assert_eq!(rejected.1["issues"][0]["code"], "overwrite_required");
    let first = confirm_body(&input, &fresh, true);
    let second = confirm_body(&input, &fresh, true);
    let (committed, replay, concurrent) = tokio::join!(
        apply(&router, &cookie, &first),
        apply(&router, &cookie, &first),
        apply(&router, &cookie, &second),
    );
    assert_eq!(committed, replay);
    assert_eq!(
        committed.0 == StatusCode::OK,
        concurrent.0 == StatusCode::CONFLICT
    );
    assert_eq!(counts(&db).await, (2, 1, 3, 4));
    assert_eq!(freight_versions(&db).await, 5);
    for (submit, response) in [(&first, committed), (&second, concurrent)] {
        assert_eq!(response.1["batch_id"], submit["batch_id"]);
        assert_eq!(
            get_receipt(
                &router,
                &cookie,
                COMBINED_PATH,
                submit["batch_id"].as_str().unwrap()
            )
            .await
            .1,
            response.1
        );
    }
    let pending = confirm_body(&input, &inspect(&router, &cookie, &input, true).await, true);
    let id = pending["batch_id"].as_str().unwrap();
    let closed = close_batch(&router, &cookie, COMBINED_PATH, id).await;
    assert_eq!(closed.1["code"], "batch_closed");
    assert_eq!(
        apply(&router, &cookie, &pending).await,
        (StatusCode::CONFLICT, closed.1)
    );
    db.close().await;
}

#[tokio::test]
async fn confirmation_rejects_same_unit_name_remapped_to_another_id() {
    static PACK_ID: AtomicI64 = AtomicI64::new(11);
    let catalog = catalog::test_catalog_unit_fields(|path, _| {
        let (columns, rows) = if path.ends_with("/custom/list.asp") {
            (vec!["customer_id", "customer_name"], json!([[1, "模拟甲"]]))
        } else {
            assert!(path.ends_with("/product/billlist.asp"), "{path}");
            let pack = PACK_ID.load(Ordering::Relaxed);
            (
                vec![
                    "product_id",
                    "product_code",
                    "product_name",
                    "unit",
                    "unit_id",
                    "unit_names",
                ],
                json!([[1,"SKU-1","模拟点心","包",pack,{(pack.to_string()):"包"}]]),
            )
        };
        let columns: Vec<_> = columns.into_iter().map(|id| json!({"id":id})).collect();
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{"cols":columns,"rows":rows,"page":{"total":1}}}}),
        ))
    });
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, _) = router_for(&db, catalog).await;
    let input = csv(&[PACK]);
    let checked = inspect(&router, &cookie, &input, false).await;
    assert_eq!(checked["rows"][0]["sale_unit"]["id"], 11);
    PACK_ID.store(51, Ordering::Relaxed);
    let rejected = apply(&router, &cookie, &confirm_body(&input, &checked, false)).await;
    assert_eq!(rejected.0, StatusCode::CONFLICT);
    assert_eq!(rejected.1["code"], "preview_stale");
    assert_eq!(counts(&db).await, (0, 0, 0, 1));
    assert_eq!(freight_versions(&db).await, 0);
    let fresh = inspect(&router, &cookie, &input, false).await;
    assert_eq!(fresh["rows"][0]["sale_unit"]["id"], 51);
    assert_eq!(
        apply(&router, &cookie, &confirm_body(&input, &fresh, false))
            .await
            .0,
        StatusCode::OK
    );
}
