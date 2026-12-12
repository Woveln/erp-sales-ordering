use super::*;
use std::sync::atomic::{AtomicI64, Ordering};

const REBATE_PATH: &str = "/api/admin/policy-import/rebate-rules";
const GIFT_PATH: &str = "/api/admin/policy-import/gift-rules";
const REBATE_HEADER: &str = "适用范围,客户类别,客户编号,客户名称,销售商品编号,销售商品名称,返利种类,返利方式,返利值,启用规则,生效日,截止日";
const GIFT_HEADER: &str = "适用范围,客户编号,客户名称,销售商品编号,销售商品名称,自动搭赠安排,买入门槛,赠品商品编号,赠品商品名称,每档赠送数量,规则名称,赠送方式,单订单最多触发次数,启用规则,生效日,截止日";

async fn post(router: &Router, cookie: &str, path: &str, body: Value) -> (StatusCode, Value) {
    status_json(respond_with_cookie(router, path, Some(body), Some(cookie)).await).await
}

async fn get_receipt(router: &Router, cookie: &str, path: &str, id: &str) -> (StatusCode, Value) {
    status_json(
        respond_with_cookie(router, &format!("{path}/batches/{id}"), None, Some(cookie)).await,
    )
    .await
}

async fn status_json(response: Response) -> (StatusCode, Value) {
    let status = response.status();
    let bytes = response.into_body().collect().await.unwrap().to_bytes();
    (status, serde_json::from_slice(&bytes).unwrap())
}

async fn preview(router: &Router, cookie: &str, path: &str, csv: &str) -> Value {
    body_json(
        respond_with_cookie(
            router,
            &format!("{path}/preview"),
            Some(json!({"csv":csv})),
            Some(cookie),
        )
        .await,
    )
    .await
}

fn confirmation(csv: &str, preview: &Value) -> Value {
    json!({"csv":csv, "preview_token":preview["preview_token"], "batch_id":Uuid::new_v4()})
}

fn category_csv(rows: &[(&str, i32)]) -> String {
    let mut csv = format!("{REBATE_HEADER}\n");
    for (category, percent) in rows {
        csv.push_str(&format!(
            "客户类别,{category},,,,,正常返利,成交额比例,{percent},是,,\n"
        ));
    }
    csv
}

fn gift_csv(thresholds: &[i32]) -> String {
    let mut csv = format!("{GIFT_HEADER}\n");
    for threshold in thresholds {
        csv.push_str(&format!(
            "指定客户,C001,,DEMO-001,,按本页档位赠送,{threshold},DEMO-002,,1,模拟搭赠,达标只赠一次,,是,,\n"
        ));
    }
    csv
}

async fn counts(db: &SqlitePool) -> (i64, i64, i64, i64) {
    sqlx::query_as(
        "SELECT (SELECT count(*) FROM rebate_rules), (SELECT count(*) FROM gift_rules_v2),
                (SELECT count(*) FROM rule_audit), (SELECT count(*) FROM policy_import_batches)",
    )
    .fetch_one(db)
    .await
    .unwrap()
}

async fn router_for(db: &SqlitePool, catalog: Catalog) -> (Router, String, Auth) {
    let auth = Auth::new(String::new(), false);
    let cookie = session_cookie(&auth, "fixture-admin", true).await;
    let router = app(
        AppState {
            db: db.clone(),
            catalog,
            auth: auth.clone(),
            order_number_prefix: "SO-".into(),
        },
        PathBuf::from("web/dist"),
    );
    (router, cookie, auth)
}

async fn session_cookie(auth: &Auth, username: &str, admin: bool) -> String {
    let token = auth
        .issue(Identity {
            username: username.into(),
            token: None,
            admin,
            review_finance: false,
            access: Default::default(),
        })
        .await;
    format!("sales_session={token}")
}

struct TestDb(PathBuf);

impl TestDb {
    fn new() -> Self {
        Self(std::env::temp_dir().join(format!("policy-import-{}.sqlite", Uuid::new_v4())))
    }

    async fn connect(&self) -> SqlitePool {
        SqlitePool::connect_with(
            SqliteConnectOptions::new()
                .filename(&self.0)
                .create_if_missing(true)
                .journal_mode(sqlx::sqlite::SqliteJournalMode::Wal),
        )
        .await
        .unwrap()
    }
}

impl Drop for TestDb {
    fn drop(&mut self) {
        for suffix in ["", "-shm", "-wal"] {
            let _ = std::fs::remove_file(format!("{}{suffix}", self.0.display()));
        }
    }
}

#[tokio::test]
async fn preview_reports_independent_fields_and_physical_lines_without_writing() {
    let (router, cookie, db, _) = admin_app().await;
    let csv = format!(
        "\u{feff}{REBATE_HEADER}\r\n\
         \r\n\
         客户指定商品,,BAD-C,无此客户,BAD-P,,未知返利,成交额比例,101,不一定,2026-02-30,\r\n\
         列数不符,模拟\r\n\
         客户类别,\"模拟\r\n类别\",,,,,正常返利,成交额比例,4,是,,\r\n\
         客户类别,模拟经销商,,,,,正常返利,成交额比例,3,是,,\r\n"
    );
    let result = preview(&router, &cookie, REBATE_PATH, &csv).await;
    assert_eq!(result["preview_token"], Value::Null);
    let coordinates: Vec<_> = result["issues"]
        .as_array()
        .unwrap()
        .iter()
        .map(|issue| (issue["line"].as_u64().unwrap(), issue["field"].as_str()))
        .collect();
    assert_eq!(
        coordinates,
        vec![
            (3, Some("客户编号")),
            (3, Some("客户名称")),
            (3, Some("销售商品编号")),
            (3, Some("返利种类")),
            (3, Some("返利值")),
            (3, Some("启用规则")),
            (3, Some("生效日")),
            (4, None),
            (5, Some("客户类别")),
        ]
    );
    assert_eq!(result["impacts"][0]["lines"], json!([7]));
    assert_eq!(result["rows"][1]["fields"]["客户类别"], "模拟\n类别");
    assert_eq!(counts(&db).await, (0, 0, 0, 0));

    let bad_header = preview(&router, &cookie, REBATE_PATH, "错误表头\n模拟").await;
    assert_eq!(bad_header["issues"][0]["code"], "csv_header");
    assert_eq!(bad_header["issues"][0]["line"], Value::Null);
    let bad_quotes = preview(
        &router,
        &cookie,
        REBATE_PATH,
        &format!("{REBATE_HEADER}\n\"未闭合"),
    )
    .await;
    assert_eq!(bad_quotes["issues"][0]["code"], "csv_format");
    assert_eq!(bad_quotes["issues"][0]["line"], 2);
}

#[tokio::test]
async fn gift_preview_replaces_entire_group_and_unchanged_skips_audit() {
    let (router, cookie, db, auth) = admin_app().await;
    assert_eq!(
        post(
            &router,
            &cookie,
            GIFT_PATH,
            json!({"csv":gift_csv(&[5, 25])})
        )
        .await,
        (StatusCode::OK, json!({"count":1}))
    );
    let csv = gift_csv(&[20, 10]);
    let result = preview(&router, &cookie, GIFT_PATH, &csv).await;
    assert_eq!(result["row_count"], 2);
    assert_eq!(result["count"], 1);
    assert_eq!(result["overwritten"], 1);
    assert_eq!(result["rows"][0]["customer"]["id"], 1);
    assert_eq!(result["rows"][0]["product"]["code"], "DEMO-001");
    assert_eq!(result["rows"][0]["gift_product"]["code"], "DEMO-002");
    let impact = &result["impacts"][0];
    assert_eq!(impact["lines"], json!([2, 3]));
    assert_eq!(impact["action"], "overwrite");
    assert_eq!(impact["replaces_entire_group"], true);
    assert_eq!(impact["old_tiers"][0]["buy_quantity"], 5);
    assert_eq!(impact["old_tiers"][1]["buy_quantity"], 25);
    assert_eq!(impact["new_tiers"][0]["buy_quantity"], 10);
    assert_eq!(counts(&db).await, (0, 1, 1, 0));

    let submit = confirmation(&csv, &result);
    let id = submit["batch_id"].as_str().unwrap();
    let staff = session_cookie(&auth, "fixture-staff", false).await;
    let other = session_cookie(&auth, "fixture-other", true).await;
    let confirm = format!("{GIFT_PATH}/confirm");
    assert_eq!(
        post(
            &router,
            &staff,
            &format!("{GIFT_PATH}/preview"),
            json!({"csv":csv})
        )
        .await
        .0,
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        post(&router, &staff, &confirm, submit.clone()).await.0,
        StatusCode::FORBIDDEN
    );
    let (status, result) = post(&router, &cookie, &confirm, submit.clone()).await;
    assert_eq!(status, StatusCode::OK, "{result}");
    assert_eq!(result["overwritten"], 1);
    assert_eq!(
        get_receipt(&router, &staff, GIFT_PATH, id).await.0,
        StatusCode::FORBIDDEN
    );
    assert_eq!(
        get_receipt(&router, &other, GIFT_PATH, id).await.0,
        StatusCode::NOT_FOUND
    );
    assert_eq!(
        get_receipt(&router, &cookie, GIFT_PATH, id).await,
        (status, result.clone())
    );
    let stored: (i64, String) = sqlx::query_as("SELECT version, tiers_json FROM gift_rules_v2")
        .fetch_one(&db)
        .await
        .unwrap();
    assert_eq!(stored.0, 2);
    assert_eq!(
        serde_json::from_str::<Value>(&stored.1).unwrap(),
        impact["new_tiers"]
    );

    let unchanged = preview(&router, &cookie, GIFT_PATH, &gift_csv(&[10, 20])).await;
    assert_eq!(unchanged["unchanged"], 1);
    let (_, unchanged) = post(
        &router,
        &cookie,
        &confirm,
        confirmation(&gift_csv(&[10, 20]), &unchanged),
    )
    .await;
    assert_eq!(unchanged["unchanged"], 1);
    assert_eq!(
        post(&router, &cookie, &confirm, submit.clone()).await,
        (status, result)
    );
    let mut reused = submit;
    reused["csv"] = json!(gift_csv(&[30]));
    assert_eq!(
        post(&router, &cookie, &confirm, reused).await.0,
        StatusCode::CONFLICT
    );
    assert_eq!(counts(&db).await, (0, 1, 2, 2));
}

#[tokio::test]
async fn concurrent_confirmations_only_apply_once_and_receipts_survive_reopen() {
    let file = TestDb::new();
    let db = file.connect().await;
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, _) = router_for(&db, Catalog::Demo).await;
    let csv = category_csv(&[("模拟经销商", 3)]);
    let first = preview(&router, &cookie, REBATE_PATH, &csv).await;
    let same = confirmation(&csv, &first);
    let another = confirmation(&csv, &first);
    let confirm = format!("{REBATE_PATH}/confirm");
    let (first, replay, competitor) = tokio::join!(
        post(&router, &cookie, &confirm, same.clone()),
        post(&router, &cookie, &confirm, same.clone()),
        post(&router, &cookie, &confirm, another.clone()),
    );
    assert_eq!(first, replay);
    assert!(
        (first.0 == StatusCode::OK && competitor.0 == StatusCode::CONFLICT)
            || (first.0 == StatusCode::CONFLICT && competitor.0 == StatusCode::OK),
        "{first:?}, {competitor:?}"
    );
    let rejected = if first.0 == StatusCode::CONFLICT {
        &first.1
    } else {
        &competitor.1
    };
    assert_eq!(rejected["code"], "preview_stale");
    assert_eq!(rejected["count"], 0);
    assert_eq!(counts(&db).await, (1, 0, 1, 2));
    db.close().await;
    drop(router);

    let db = file.connect().await;
    let (router, cookie, _) = router_for(&db, Catalog::Demo).await;
    for (submit, result) in [(same, first.1), (another, competitor.1)] {
        let id = submit["batch_id"].as_str().unwrap();
        assert_eq!(
            get_receipt(&router, &cookie, REBATE_PATH, id).await,
            (StatusCode::OK, result)
        );
    }
    db.close().await;
}

#[tokio::test]
async fn rebate_import_counts_each_action_and_ignores_unrelated_rule_changes() {
    let (router, cookie, db, _) = admin_app().await;
    let baseline = category_csv(&[("模拟覆盖", 2), ("模拟不变", 3)]);
    assert_eq!(
        post(&router, &cookie, REBATE_PATH, json!({"csv":baseline}))
            .await
            .0,
        StatusCode::OK
    );
    let csv = category_csv(&[("模拟新增", 1), ("模拟覆盖", 4), ("模拟不变", 3)]);
    let checked = preview(&router, &cookie, REBATE_PATH, &csv).await;
    for (index, action) in ["create", "overwrite", "unchanged"].into_iter().enumerate() {
        assert_eq!(checked["impacts"][index]["lines"], json!([index + 2]));
        assert_eq!(checked["impacts"][index]["action"], action);
    }
    let unrelated = category_csv(&[("模拟无关", 9)]);
    assert_eq!(
        post(&router, &cookie, REBATE_PATH, json!({"csv":unrelated}))
            .await
            .0,
        StatusCode::OK
    );
    let (status, result) = post(
        &router,
        &cookie,
        &format!("{REBATE_PATH}/confirm"),
        confirmation(&csv, &checked),
    )
    .await;
    assert_eq!(status, StatusCode::OK, "{result}");
    for action in ["created", "overwritten", "unchanged"] {
        assert_eq!(result[action], 1);
    }
    assert_eq!(result["count"], 3);
    let readback: Vec<(i64, i64)> =
        sqlx::query_as("SELECT rate_bps, version FROM rebate_rules ORDER BY rate_bps")
            .fetch_all(&db)
            .await
            .unwrap();
    assert_eq!(readback, vec![(100, 1), (300, 1), (400, 2), (900, 1)]);
    assert_eq!(counts(&db).await, (4, 0, 5, 1));
}

#[tokio::test]
async fn confirmation_rolls_back_rules_and_audit_when_a_later_row_fails() {
    let (router, cookie, db, _) = admin_app().await;
    let csv = category_csv(&[("A-模拟首行", 3), ("B-模拟次行", 5)]);
    let result = preview(&router, &cookie, REBATE_PATH, &csv).await;
    assert_eq!(result["created"], 2);
    let submit = confirmation(&csv, &result);
    let confirm = format!("{REBATE_PATH}/confirm");
    sqlx::query(
        "CREATE TRIGGER reject_second_audit BEFORE INSERT ON rule_audit
         WHEN json_extract(new.payload, '$.category')='B-模拟次行'
         BEGIN SELECT RAISE(ABORT, 'synthetic second write failure'); END",
    )
    .execute(&db)
    .await
    .unwrap();
    let (status, _) = post(&router, &cookie, &confirm, submit.clone()).await;
    assert_eq!(status, StatusCode::INTERNAL_SERVER_ERROR);
    assert_eq!(counts(&db).await, (0, 0, 0, 0));
    assert_eq!(
        get_receipt(
            &router,
            &cookie,
            REBATE_PATH,
            submit["batch_id"].as_str().unwrap()
        )
        .await
        .0,
        StatusCode::NOT_FOUND
    );
    sqlx::query("DROP TRIGGER reject_second_audit")
        .execute(&db)
        .await
        .unwrap();
    assert_eq!(
        post(&router, &cookie, &confirm, submit).await.0,
        StatusCode::OK
    );
    assert_eq!(counts(&db).await, (2, 0, 2, 1));
}

#[tokio::test]
async fn confirmation_rechecks_directory_file_and_exact_rule_version() {
    static PRODUCT_ID: AtomicI64 = AtomicI64::new(10);
    let catalog = catalog::test_catalog(|path, _| {
        let (columns, rows) = if path.ends_with("/custom/list.asp") {
            (
                vec!["customer_id", "customer_name"],
                json!([[1, "模拟客户"]]),
            )
        } else {
            assert!(path.ends_with("/product/billlist.asp"), "{path}");
            (
                vec!["product_id", "product_code", "product_name", "unit"],
                json!([[
                    PRODUCT_ID.load(Ordering::Relaxed),
                    "FIXTURE-10",
                    "模拟商品",
                    "盒"
                ],]),
            )
        };
        let columns: Vec<_> = columns.into_iter().map(|id| json!({"id":id})).collect();
        Ok((
            StatusCode::OK,
            json!({"source":{"table":{
                "cols":columns, "rows":rows, "page":{"total":1}
            }}}),
        ))
    });
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let (router, cookie, _) = router_for(&db, catalog).await;
    let csv = format!(
        "{REBATE_HEADER}\n客户指定商品,,,模拟客户,FIXTURE-10,,正常返利,成交额比例,3,是,,\n"
    );
    let confirm = format!("{REBATE_PATH}/confirm");
    let initial = preview(&router, &cookie, REBATE_PATH, &csv).await;
    assert_eq!(initial["rows"][0]["product"]["id"], 10);
    PRODUCT_ID.store(11, Ordering::Relaxed);
    let (status, rejection) = post(&router, &cookie, &confirm, confirmation(&csv, &initial)).await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert_eq!(rejection["code"], "preview_stale");
    assert_eq!(counts(&db).await, (0, 0, 0, 1));

    let fresh = preview(&router, &cookie, REBATE_PATH, &csv).await;
    assert_eq!(fresh["rows"][0]["product"]["id"], 11);
    assert_eq!(
        post(
            &router,
            &cookie,
            &confirm,
            confirmation(&format!("{csv}\n"), &fresh)
        )
        .await
        .0,
        StatusCode::CONFLICT
    );
    assert_eq!(
        post(&router, &cookie, REBATE_PATH, json!({"csv":csv}))
            .await
            .0,
        StatusCode::OK
    );
    let unchanged = preview(&router, &cookie, REBATE_PATH, &csv).await;
    assert_eq!(unchanged["impacts"][0]["version"], 1);
    assert_eq!(unchanged["impacts"][0]["action"], "unchanged");
    assert_eq!(
        post(&router, &cookie, REBATE_PATH, json!({"csv":csv}))
            .await
            .0,
        StatusCode::OK
    );
    assert_eq!(
        post(&router, &cookie, &confirm, confirmation(&csv, &unchanged))
            .await
            .0,
        StatusCode::CONFLICT
    );
    assert_eq!(counts(&db).await, (1, 0, 2, 3));
}

#[tokio::test]
async fn split_protection_blocks_mixed_batch_at_preview_and_after_preview() {
    let (router, cookie, db, _) = admin_app().await;
    let csv = gift_csv(&[10]).replace("指定客户,C001", "所有客户,")
        + "所有客户,,,DEMO-003,,按本页档位赠送,10,DEMO-002,,1,模拟搭赠,达标只赠一次,,是,,\n";
    let initial = preview(&router, &cookie, GIFT_PATH, &csv).await;
    assert_eq!(initial["created"], 2, "{initial}");
    let split = json!([
        {"buy_quantity":10, "gift_product_id":2, "gift_quantity":2, "label":"模拟拆分",
         "split":[{"quantity":1,"business_type":"赠送"},{"quantity":1,"business_type":"促销"}]}
    ]);
    sqlx::query(
        "INSERT INTO gift_rules_v2(scope,product_id,tiers_json,updated_at) VALUES ('all',3,?,'2026-12-01')",
    )
    .bind(split.to_string()).execute(&db).await.unwrap();
    let (status, rejection) = post(
        &router,
        &cookie,
        &format!("{GIFT_PATH}/confirm"),
        confirmation(&csv, &initial),
    )
    .await;
    assert_eq!(status, StatusCode::CONFLICT);
    assert_eq!(rejection["issues"][0]["line"], 3);
    assert_eq!(rejection["issues"][0]["code"], "split_protected");
    let blocked = preview(&router, &cookie, GIFT_PATH, &csv).await;
    assert_eq!(blocked["preview_token"], Value::Null);
    assert_eq!(blocked["issues"], rejection["issues"]);
    assert_eq!(counts(&db).await, (0, 1, 0, 1));
}
