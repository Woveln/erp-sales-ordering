use super::*;
use axum::{
    body::Body,
    http::{Request, header},
    response::Response,
};
use http_body_util::BodyExt;
use std::io::{Cursor, Read};
use tower::ServiceExt;
use zip::ZipArchive;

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
            policy_operator: false,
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
        .products(Some("fixture"), 1, &[1], "", catalog::CatalogRead::Cached)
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
        policy_operator: false,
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
    assert!(missing.1.contains("票据类型"));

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
            policy_operator: false,
            access: Default::default(),
        })
        .await;
    let salesperson = auth
        .issue(Identity {
            username: "salesperson".into(),
            token: None,
            admin: false,
            policy_operator: false,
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
            policy_operator: false,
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
async fn directory_search_includes_later_pages_and_isolates_sessions() {
    let catalog = catalog::test_catalog(|path, body| {
        let token = body["session"].as_str().unwrap();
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
                json!([page, format!("{token} customer {page}")]),
            )
        } else {
            (
                vec!["product_id", "product_code", "product_name", "unit"],
                json!([
                    page,
                    format!("SKU-{page}"),
                    format!("{token} product {page}"),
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
                policy_operator: false,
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
    for (cookie, expected) in cookies.iter().zip(["alice product 2", "bob product 2"]) {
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
        assert_eq!(result[0]["label"], expected);
    }
}

#[tokio::test]
async fn zhibang_requests_use_the_matching_users_session() {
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
        let name = match data["session"].as_str().unwrap() {
            "token-a" => "Alice customer",
            "token-b" if data["datas"][0]["val"] == "expired" => {
                return Ok((StatusCode::UNAUTHORIZED, Value::Null));
            }
            "token-b" => "Bob customer",
            other => panic!("Unexpected upstream token {other}"),
        };
        assert!(path.ends_with("/custom/list.asp"));
        Ok((
            StatusCode::OK,
            json!({"header":{"status":0},"source":{"table":{
                "cols":[{"id":"customer_id"},{"id":"customer_name"}],"rows":[[1,name]]
            }}}),
        ))
    });
    let router = app(
        AppState {
            order_number_prefix: "SO-".into(),
            db,
            catalog: upstream,
            auth: Auth::new(auth::hash_password("local-test-password").unwrap(), false),
        },
        PathBuf::new(),
    );
    for (username, password, expected) in [
        ("alice", "alice-password", "Alice customer"),
        ("bob", "bob-password", "Bob customer"),
    ] {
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
        assert!(!String::from_utf8_lossy(&login_body).contains("token-"));
        let users = respond_with_cookie(&router, "/api/customers", None, Some(&cookie)).await;
        let body = users.into_body().collect().await.unwrap().to_bytes();
        let data: Value = serde_json::from_slice(&body).unwrap();
        assert_eq!(data[0]["name"], expected);
        if username == "bob" {
            assert_eq!(
                respond_with_cookie(
                    &router,
                    "/api/customers?search=expired",
                    None,
                    Some(&cookie)
                )
                .await
                .status(),
                StatusCode::UNAUTHORIZED
            );
            assert_eq!(
                respond_with_cookie(&router, "/api/auth/session", None, Some(&cookie))
                    .await
                    .status(),
                StatusCode::UNAUTHORIZED
            );
        }
    }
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
        assert_eq!(data["session"], "owner-token");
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
        "rebate_bps":0,"rebate_cents":1234,"total_cents":0,"lines":[]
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
                policy_operator: false,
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
    for (id, index, expected) in [
        ("found", 1, StatusCode::NOT_FOUND),
        ("found", 2, StatusCode::FORBIDDEN),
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
    let auth = Auth::new(auth::hash_password("test-local-admin").unwrap(), true);
    let router = app(
        AppState {
            order_number_prefix: "SO-".into(),
            db,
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
            policy_operator: false,
            access: auth::AccountAccess {
                review_customers: vec![1],
                finance: true,
                ..Default::default()
            },
        })
        .await;
    let owner_cookie = format!("sales_session={owner_id}");
    let other_id = auth
        .issue(Identity {
            username: "worker-b".into(),
            token: Some("test-token-b".into()),
            admin: false,
            policy_operator: false,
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
            policy_operator: true,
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
    assert!(sheet.contains("<autoFilter ref=\"A3:L4\""));
    assert!(sheet.contains("r=\"H4\"") && sheet.contains("<v>2</v>"));
    assert!(sheet.contains("state=\"frozen\""));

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
    assert!(xml(&mut empty_file, "xl/worksheets/sheet1.xml").contains("A3:L3"));
    let month_end = "/api/month-end/export";
    assert_eq!(
        respond_with_cookie(&router, month_end, None, Some(&operator_cookie))
            .await
            .status(),
        StatusCode::FORBIDDEN
    );
    let finance = respond_with_cookie(&router, month_end, None, Some(&admin_cookie)).await;
    assert_eq!(finance.status(), StatusCode::OK);
    let bytes = finance
        .into_body()
        .collect()
        .await
        .unwrap()
        .to_bytes()
        .to_vec();
    let mut finance = ZipArchive::new(Cursor::new(bytes)).unwrap();
    let sheets = xml(&mut finance, "xl/workbook.xml");
    for sheet in ["客户返利汇总", "返利明细", "搭赠数量汇总", "搭赠明细"] {
        assert!(sheets.contains(sheet));
    }
    assert!(xml(&mut finance, "xl/worksheets/sheet1.xml").contains("<v>18.4</v>"));
    assert!(xml(&mut finance, "xl/worksheets/sheet3.xml").contains("<v>2</v>"));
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
