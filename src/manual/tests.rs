use super::*;
use crate::{Auth, app_with_manuals, auth::AccountAccess};
use axum::{Router, body::Body, http::Request};
use http_body_util::BodyExt;
use serde_json::json;
use sqlx::SqlitePool;
use tower::ServiceExt;
use uuid::Uuid;

struct Fixture(PathBuf);

impl Fixture {
    fn new() -> Self {
        let root = PathBuf::from(env!("CARGO_MANIFEST_DIR"))
            .join("target/manual-tests")
            .join(Uuid::new_v4().to_string());
        fs::create_dir_all(root.join("web/dist/manual")).unwrap();
        fs::create_dir_all(root.join("web/private/manual")).unwrap();
        fs::write(
            root.join("web/dist/index.html"),
            b"<main>application</main>",
        )
        .unwrap();
        Self(root)
    }

    fn web(&self) -> PathBuf {
        self.0.join("web/dist")
    }
    fn private(&self) -> PathBuf {
        self.0.join("web/private")
    }
    fn write(&self, name: &str, value: &Value) {
        fs::write(
            self.private().join("manual").join(name),
            serde_json::to_vec(value).unwrap(),
        )
        .unwrap();
    }

    fn populate(&self) -> (Manuals, String) {
        // 这只是权限夹具，不是生产镜头；真实 PNG 在 Node 构建/离线包检查中解码校验。
        let mut png = b"\x89PNG\r\n\x1a\n\0\0\0\rIHDR".to_vec();
        png.extend(1440u32.to_be_bytes());
        png.extend(900u32.to_be_bytes());
        let digest = ring::digest::digest(&ring::digest::SHA256, &png);
        let hash: String = digest.as_ref()[..6]
            .iter()
            .map(|byte| format!("{byte:02x}"))
            .collect();
        let url = format!("/manual/orders-04-review.{hash}.png");
        fs::write(
            self.private()
                .join("manual")
                .join(url.strip_prefix("/manual/").unwrap()),
            &png,
        )
        .unwrap();
        // 故意残留旧静态副本，显式授权路由仍不能让 ServeDir 直出。
        fs::write(
            self.web()
                .join("manual")
                .join(url.strip_prefix("/manual/").unwrap()),
            b"public stale image",
        )
        .unwrap();
        fs::write(
            self.web().join("manual/topics.json"),
            b"private text in stale static tree",
        )
        .unwrap();
        self.write("authz.json", &json!({"version":1,"gates": {
            "internal":{"audience":"internal"},
            "customer":{"audience":"customer"},
            "open-order":{"audience":"internal","capabilities":{"can_open_order":true},"page":"new"},
            "manage-rules":{"audience":"internal","capabilities":{"can_manage_rules":true}},
            "review-orders":{"audience":"internal","roleIn":["admin","review_finance"]},
            "submit-contract":{"audience":"internal","all":["open-order"],"capabilities":{"can_submit_contract":true}},
            "order-review-image":{"all":["review-orders","submit-contract"]}
        },"topics":[
            {"id":"orders","audience":"internal","gate":"internal","page":"orders","variants":["default"]},
            {"id":"personnel","audience":"internal","gate":"manage-rules","page":"system","variants":["default"]},
            {"id":"customer-orders","audience":"customer","gate":"customer","page":"orders","variants":["default"]}
        ],"navigation":[
            {"key":"new","visible":{"allCapabilities":["can_open_order"]}},
            {"key":"orders","visible":{"always":true}},
            {"key":"system","visible":{"allCapabilities":["can_manage_personnel"]}}
        ],"shotGates":{"orders-04-review":"order-review-image"}}));
        self.write("topics.json", &json!({"version":1,"topics":[
            {"id":"orders","variants":[{"key":"default","title":"订单说明","intro":"查询订单。","steps":[
                {"key":"read","title":"查询","text":"订单基础正文"},
                {"key":"review","title":"处理","text":"财务处理专用正文","gate":"review-orders",
                 "image":{"stem":"orders-04-review","alt":"财务专用图注","width":1440,"height":900,"gate":"order-review-image"}}
            ],"tips":[{"title":"管理提示","text":"管理专用提示","gate":"manage-rules"}]}]},
            {"id":"personnel","variants":[{"key":"default","title":"人员说明","intro":"管理账号。","steps":[
                {"key":"people","title":"人员","text":"人员专用正文"}]}]},
            {"id":"customer-orders","variants":[{"key":"default","title":"我的订单","intro":"了解订货。","steps":[
                {"key":"read","title":"查询进度","text":"客户公开范围文字"}]}]}
        ]}));
        self.write(
            "assets.json",
            &json!({"version":1,"images":{"orders-04-review":url}}),
        );
        let library = Library::load(&self.private(), &self.web()).unwrap();
        (Manuals(Some(Arc::new(library))), url)
    }
}

impl Drop for Fixture {
    fn drop(&mut self) {
        let _ = fs::remove_dir_all(&self.0);
    }
}

async fn state() -> AppState {
    let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
    sqlx::migrate!().run(&db).await.unwrap();
    let catalog = crate::catalog::with_contract_write(
        crate::catalog::test_catalog(|_, _| panic!("手册不访问上游")),
        json!({}),
    );
    AppState {
        db,
        catalog,
        auth: Auth::new(String::new(), false),
        order_number_prefix: "SO-".into(),
    }
}

async fn cookie(state: &AppState, name: &str, role: &str) -> String {
    if matches!(role, "admin" | "review_finance") {
        sqlx::query("INSERT INTO accounts(username,role,created_at,created_by) VALUES(?,?,datetime('now'),'unit')")
            .bind(name)
            .bind(role)
            .execute(&state.db)
            .await
            .unwrap();
    }
    let token = state
        .auth
        .issue(Identity {
            username: name.into(),
            token: (role != "customer").then(|| "private-session".into()),
            admin: false,
            review_finance: false,
            access: AccountAccess {
                customer_id: (role == "customer").then_some(1),
            },
        })
        .await;
    format!("sales_session={token}")
}

async fn request(
    router: &Router,
    path: &str,
    cookie: Option<&str>,
    method: &str,
    conditional: bool,
) -> Response {
    let mut request = Request::builder().method(method).uri(path);
    if let Some(cookie) = cookie {
        request = request.header(header::COOKIE, cookie);
    }
    if conditional {
        request = request
            .header(header::IF_NONE_MATCH, "*")
            .header(header::IF_MODIFIED_SINCE, "Wed, 01 Jan 2031 00:00:00 GMT")
            .header(header::RANGE, "bytes=0-3");
    }
    router
        .clone()
        .oneshot(request.body(Body::empty()).unwrap())
        .await
        .unwrap()
}

fn private(response: &Response) {
    assert_eq!(
        response.headers()[header::CACHE_CONTROL],
        "private, no-store"
    );
    assert_eq!(response.headers()[header::VARY], "Cookie");
    assert!(!response.headers().contains_key(header::ETAG));
    assert!(!response.headers().contains_key(header::LAST_MODIFIED));
}

async fn body(response: Response) -> Value {
    serde_json::from_slice(&response.into_body().collect().await.unwrap().to_bytes()).unwrap()
}

#[tokio::test]
async fn current_session_filters_text_alt_mapping_and_original_image_for_each_role() {
    let fixture = Fixture::new();
    let (manuals, url) = fixture.populate();
    let state = state().await;
    let admin = cookie(&state, "admin-worker", "admin").await;
    let finance = cookie(&state, "finance-worker", "review_finance").await;
    let staff = cookie(&state, "staff-worker", "staff").await;
    let customer = cookie(&state, "customer-worker", "customer").await;
    let router = app_with_manuals(state, fixture.web(), manuals);
    let anonymous = request(&router, "/api/manual", None, "GET", false).await;
    assert_eq!(anonymous.status(), StatusCode::UNAUTHORIZED);
    private(&anonymous);
    for (cookie, review, people, image) in [
        (admin.as_str(), true, true, true),
        (finance.as_str(), true, false, true),
        (staff.as_str(), false, false, false),
        (customer.as_str(), false, false, false),
    ] {
        let response = request(&router, "/api/manual", Some(cookie), "GET", false).await;
        assert_eq!(response.status(), StatusCode::OK);
        private(&response);
        let data = body(response).await;
        let text = data.to_string();
        assert_eq!(text.contains("财务处理专用正文"), review);
        assert_eq!(text.contains("人员专用正文"), people);
        assert_eq!(text.contains("财务专用图注"), image);
        assert!(!text.contains("gate"));
        assert_eq!(
            data["images"].as_object().unwrap().len(),
            usize::from(image)
        );
        if cookie == customer {
            assert_eq!(data["topics"][0]["id"], "customer-orders");
            assert_eq!(data["topics"].as_array().unwrap().len(), 1);
        }
        let original = request(&router, &url, Some(cookie), "GET", true).await;
        assert_eq!(
            original.status(),
            if image {
                StatusCode::OK
            } else {
                StatusCode::FORBIDDEN
            }
        );
        private(&original);
        if image {
            assert_eq!(original.headers()[header::CONTENT_TYPE], "image/png");
        }
    }
    for path in [
        &url,
        "/manual/topics.json",
        "/manual/orders-04-review.000000000000.png",
        "/manual/",
        "/manual",
        "/%6danual/topics.json",
        "/%6DANUAL/topics.json",
        "/%256danual/topics.json",
        "/%256danual%2ftopics.json",
        "/%256danual/%74opics.json",
        "/%256danual/topics%2ejson",
        "/%25256danual/topics.json",
        "/%25252fmanual/topics.json",
        "/%252f%252fmanual/topics.json",
        "/%6danual%252ftopics.json",
        "//manual/topics.json",
        "/./manual/topics.json",
        "/manual%2ftopics.json",
    ] {
        let response = request(&router, path, None, "GET", true).await;
        assert_eq!(response.status(), StatusCode::FORBIDDEN, "{path}");
        private(&response);
    }
}

#[tokio::test]
async fn static_guard_denies_same_root_sentinels_readable_through_serve_dir() {
    const SENTINEL: &[u8] = b"STATIC_MANUAL_SENTINEL";
    let fixture = Fixture::new();
    let (manuals, _) = fixture.populate();
    let vectors = super::shared_tests::static_vectors();
    for vector in &vectors {
        if let Some(file) = &vector.file {
            let file = fixture.web().join(file);
            fs::create_dir_all(file.parent().unwrap()).unwrap();
            fs::write(file, SENTINEL).unwrap();
        }
    }
    let router = app_with_manuals(state().await, fixture.web(), manuals);
    let unguarded =
        Router::new().fallback_service(tower_http::services::ServeDir::new(fixture.web()));
    for vector in vectors {
        if vector.old_leaks {
            // 和修复版使用同一个 web 根；先证明路径确实可经 ServeDir 读出哨兵，而非只测 404。
            let response = request(&unguarded, &vector.path, None, "GET", false).await;
            assert_eq!(response.status(), StatusCode::OK, "{}", vector.name);
            assert_eq!(
                response.into_body().collect().await.unwrap().to_bytes(),
                SENTINEL
            );
        }
        for method in ["GET", "HEAD"] {
            for conditional in [false, true] {
                let response = request(&router, &vector.path, None, method, conditional).await;
                assert_eq!(
                    response.status(),
                    StatusCode::FORBIDDEN,
                    "{method} {}",
                    vector.name
                );
                private(&response);
                assert!(
                    response
                        .into_body()
                        .collect()
                        .await
                        .unwrap()
                        .to_bytes()
                        .is_empty()
                );
            }
        }
    }
}

#[tokio::test]
async fn static_guard_leaves_normal_assets_queries_and_api_path_parameters_unchanged() {
    let fixture = Fixture::new();
    let (manuals, _) = fixture.populate();
    fs::write(
        fixture.web().join("main.0123456789ab.js"),
        "normal-hashed-js",
    )
    .unwrap();
    fs::write(
        fixture.web().join("main.0123456789ab.css"),
        "normal-hashed-css",
    )
    .unwrap();
    let state = state().await;
    let staff = cookie(&state, "path-worker", "staff").await;
    let router = app_with_manuals(state, fixture.web(), manuals);
    for path in [
        "/",
        "/index.html",
        "/main.0123456789ab.js",
        "/main.0123456789ab.css",
    ] {
        for method in ["GET", "HEAD"] {
            let response = request(&router, path, None, method, false).await;
            assert_eq!(response.status(), StatusCode::OK, "{method} {path}");
            assert_eq!(
                response.headers()[header::CACHE_CONTROL],
                if path.ends_with(".js") || path.ends_with(".css") {
                    "public, max-age=31536000, immutable"
                } else {
                    "no-cache, must-revalidate"
                }
            );
        }
    }
    let response = request(&router, "/index.html?literal=%ff%00%25", None, "GET", false).await;
    assert_eq!(response.status(), StatusCode::OK);
    // 使用真实业务路由，证明静态守卫不会把合法编码的业务参数误判成静态路径。
    for path in ["/api/orders/customer%2F100%25", "/api/orders/%2e%2e"] {
        let anonymous = request(&router, path, None, "GET", false).await;
        assert_eq!(anonymous.status(), StatusCode::UNAUTHORIZED, "{path}");
        let response = request(&router, path, Some(&staff), "GET", false).await;
        assert_eq!(response.status(), StatusCode::NOT_FOUND, "{path}");
        assert_eq!(response.headers()[header::CACHE_CONTROL], "no-store");
        assert_eq!(body(response).await["error"], "订单不存在");
    }
    assert_eq!(
        request(&router, "/api/health", None, "GET", false)
            .await
            .status(),
        StatusCode::OK
    );
    let response = request(&router, "/api/manual", Some(&staff), "GET", false).await;
    assert_eq!(response.status(), StatusCode::OK);
    private(&response);
}

#[tokio::test]
async fn role_revocation_logout_and_switching_accounts_never_reuse_image_authorization() {
    let fixture = Fixture::new();
    let (manuals, url) = fixture.populate();
    let state = state().await;
    let admin = cookie(&state, "switch-worker", "admin").await;
    let customer = cookie(&state, "customer-worker", "customer").await;
    let router = app_with_manuals(state.clone(), fixture.web(), manuals);
    let response = request(&router, &url, Some(&admin), "HEAD", true).await;
    assert_eq!(response.status(), StatusCode::OK);
    private(&response);
    sqlx::query("DELETE FROM accounts WHERE username='switch-worker'")
        .execute(&state.db)
        .await
        .unwrap();
    let response = request(&router, &url, Some(&admin), "GET", true).await;
    assert_eq!(response.status(), StatusCode::FORBIDDEN);
    private(&response);
    let response = request(&router, &url, Some(&customer), "GET", true).await;
    assert_eq!(response.status(), StatusCode::FORBIDDEN);
    private(&response);
    assert_eq!(
        request(&router, "/api/auth/logout", Some(&admin), "POST", false)
            .await
            .status(),
        StatusCode::NO_CONTENT
    );
    let response = request(&router, &url, Some(&admin), "GET", true).await;
    assert_eq!(response.status(), StatusCode::FORBIDDEN);
    private(&response);
    assert_eq!(
        request(&router, "/api/manual", Some(&admin), "GET", false)
            .await
            .status(),
        StatusCode::UNAUTHORIZED
    );
}

#[tokio::test]
async fn missing_private_artifacts_disable_only_manual_and_keep_business_health_available() {
    let fixture = Fixture::new();
    let state = state().await;
    let staff = cookie(&state, "worker", "staff").await;
    let router = app_with_manuals(state, fixture.web(), Manuals::default());
    let response = request(&router, "/api/manual", Some(&staff), "GET", false).await;
    assert_eq!(response.status(), StatusCode::SERVICE_UNAVAILABLE);
    private(&response);
    let response = request(
        &router,
        "/manual/old.0123456789ab.png",
        Some(&staff),
        "GET",
        false,
    )
    .await;
    assert_eq!(response.status(), StatusCode::SERVICE_UNAVAILABLE);
    private(&response);
    assert_eq!(
        request(&router, "/api/health", None, "GET", false)
            .await
            .status(),
        StatusCode::OK
    );
}

#[test]
fn image_gate_removes_alt_and_map_without_removing_authorized_step_text() {
    let fixture = Fixture::new();
    let (manuals, _) = fixture.populate();
    let library = manuals.0.unwrap();
    let data = serde_json::to_value(
        library.visible(&json!({"staff":true,"role":"review_finance","can_open_order":true})),
    )
    .unwrap();
    assert!(data.to_string().contains("财务处理专用正文"));
    assert!(!data.to_string().contains("财务专用图注"));
    assert!(data["images"].as_object().unwrap().is_empty());
}

#[test]
fn malformed_or_public_private_roots_and_unknown_or_cyclic_gates_fail_closed() {
    let fixture = Fixture::new();
    fixture.populate();
    assert!(Library::load(&fixture.web(), &fixture.web()).is_err());
    let path = fixture.private().join("manual/authz.json");
    let mut authz: Value = json_file(&path).unwrap();
    authz["gates"]["internal"]["not"] = json!(["absent"]);
    fixture.write("authz.json", &authz);
    assert!(Library::load(&fixture.private(), &fixture.web()).is_err());
    authz["gates"]["internal"]["not"] = json!(["internal"]);
    fixture.write("authz.json", &authz);
    assert!(Library::load(&fixture.private(), &fixture.web()).is_err());
}

#[test]
fn corrupted_bytes_or_unindexed_old_hashes_disable_private_library() {
    let fixture = Fixture::new();
    let (_, url) = fixture.populate();
    let path = fixture
        .private()
        .join("manual")
        .join(url.strip_prefix("/manual/").unwrap());
    fs::write(path, b"corrupt").unwrap();
    assert!(Library::load(&fixture.private(), &fixture.web()).is_err());
    fixture.populate();
    fs::write(
        fixture.private().join("manual/stale.000000000000.png"),
        b"old",
    )
    .unwrap();
    assert!(Library::load(&fixture.private(), &fixture.web()).is_err());
}
