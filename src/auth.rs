use super::{AppState, Error, Result, accounts};
use argon2::{Argon2, PasswordHash, PasswordHasher, PasswordVerifier, password_hash::SaltString};
use axum::{
    Json,
    extract::FromRequestParts,
    http::{HeaderMap, HeaderValue, Method, StatusCode, header, request::Parts},
    response::{IntoResponse, Response},
};
use serde::Deserialize;
use serde_json::json;
use std::{
    collections::HashMap,
    sync::Arc,
    time::{Duration, Instant},
};
use tokio::sync::Mutex;
use uuid::Uuid;

const COOKIE: &str = "sales_session";
const LIFETIME: Duration = Duration::from_secs(8 * 3600);

#[derive(Clone)]
pub(super) struct Identity {
    pub(super) username: String,
    pub(super) token: Option<String>,
    pub(super) admin: bool,
    pub(super) review_finance: bool,
    pub(super) access: AccountAccess,
}

#[derive(Clone, Default)]
pub(super) struct AccountAccess {
    pub(super) customer_id: Option<i64>,
}

impl Identity {
    pub(super) fn owner(&self) -> Option<&str> {
        (!self.admin).then_some(self.username.as_str())
    }

    pub(super) fn can_access(&self, owner: Option<&str>) -> bool {
        self.admin || self.owner() == owner
    }

    pub(super) fn customer(&self) -> Option<i64> {
        self.access.customer_id
    }

    pub(super) fn check_customer(&self, id: i64) -> Result<()> {
        if self.customer().is_some_and(|bound| bound != id) {
            return Err(Error::missing("客户不存在"));
        }
        Ok(())
    }

    pub(super) fn require_staff(&self) -> Result<()> {
        permitted(self.customer().is_none())
    }

    pub(super) fn require_finance(&self) -> Result<()> {
        if self.admin || self.review_finance {
            Ok(())
        } else {
            Err(Error(StatusCode::FORBIDDEN, "需要审核或财务权限".into()))
        }
    }

    pub(super) fn can_use_manual_terms(&self) -> bool {
        self.customer().is_none()
    }

    pub(super) fn can_review(&self, _customer: i64) -> bool {
        self.admin || self.review_finance
    }

    pub(super) fn all_orders(&self) -> bool {
        self.admin || self.review_finance
    }

    fn role(&self) -> &'static str {
        if self.admin {
            "admin"
        } else if self.review_finance {
            "review_finance"
        } else if self.customer().is_some() {
            "customer"
        } else {
            "staff"
        }
    }

    pub(super) fn public(&self, catalog: &super::Catalog) -> serde_json::Value {
        let staff = self.customer().is_none();
        let contract_submission_required = !matches!(catalog, super::Catalog::Demo);
        let contract_write_configured = catalog.contract_write_settings().is_some();
        let local_admin = self.admin && self.token.is_none();
        json!({"username":self.username,
            "role":self.role(),
            "provider":if local_admin {"local"} else if staff {"zhibang"} else {"customer"},
            "customer_id":self.customer(), "can_view_rebates":self.admin || self.review_finance, "staff":staff,
            "can_open_order":matches!(catalog, super::Catalog::Demo) || !local_admin,
            "can_manage_rules":self.admin,
            "can_manage_personnel":self.admin,
            "can_manage_settings": self.admin && matches!(catalog, super::Catalog::Live(_)),
            "contract_submission_required":contract_submission_required,
            "contract_write_configured":contract_write_configured,
            "can_use_manual_terms":self.can_use_manual_terms(),
            "can_lookup_contract":staff && self.token.is_some() && catalog.can_lookup_contracts(),
            "can_submit_contract":staff && self.token.is_some() && contract_write_configured})
    }

    async fn with_account_roles(mut self, db: &sqlx::SqlitePool) -> Result<Self> {
        if self.token.is_some() && self.customer().is_none() {
            let (admin, review_finance) = accounts::roles(db, &self.username).await?;
            self.admin = admin;
            self.review_finance = review_finance;
        }
        Ok(self)
    }
}

pub(super) fn permitted(allowed: bool) -> Result<()> {
    if allowed {
        Ok(())
    } else {
        Err(Error(
            StatusCode::FORBIDDEN,
            "当前账号无权执行此操作".into(),
        ))
    }
}

#[derive(Clone)]
pub(super) struct Auth {
    hash: Arc<str>,
    secure: bool,
    sessions: Arc<Mutex<HashMap<Uuid, (Instant, Identity)>>>,
    attempts: Arc<Mutex<Vec<Instant>>>,
}

impl Auth {
    pub(super) fn secure_cookies(&self) -> bool {
        self.secure
    }

    pub(super) fn configure(
        demo: bool,
        admin_hash: Option<String>,
        insecure_http: bool,
    ) -> Result<Self> {
        let hash = match admin_hash.or_else(|| std::env::var("SALES_ADMIN_PASSWORD_HASH").ok()) {
            Some(value) => value,
            None if demo => hash_password("demo-sales-admin")?,
            None => {
                return Err(Error::bad(
                    "请使用 --admin-password-file 或配置 SALES_ADMIN_PASSWORD_HASH",
                ));
            }
        };
        let parsed =
            PasswordHash::new(&hash).map_err(|_| Error::bad("本地管理员密码哈希格式无效"))?;
        if parsed.algorithm.as_str() != "argon2id" {
            return Err(Error::bad("本地管理员密码哈希须为 Argon2id"));
        }
        let secure = match (
            insecure_http,
            std::env::var("SALES_COOKIE_SECURE").as_deref(),
        ) {
            (true, _) | (false, Ok("0")) => false,
            (false, Ok("1")) => true,
            (false, Err(_)) => !demo,
            _ => return Err(Error::bad("SALES_COOKIE_SECURE 须为 0 或 1")),
        };
        Ok(Self::new(hash, secure))
    }

    pub(super) fn new(hash: String, secure: bool) -> Self {
        Self {
            hash: hash.into(),
            secure,
            sessions: Default::default(),
            attempts: Default::default(),
        }
    }

    pub(super) async fn issue(&self, identity: Identity) -> Uuid {
        let mut sessions = self.sessions.lock().await;
        sessions.retain(|_, (expires, _)| *expires > Instant::now());
        let id = Uuid::new_v4();
        sessions.insert(id, (Instant::now() + LIFETIME, identity));
        id
    }

    /// 账号被删除或密码被重置后立即失效其登录会话。
    pub(super) async fn revoke_username(&self, username: &str) {
        let mut sessions = self.sessions.lock().await;
        sessions.retain(|_, (_, identity)| !identity.username.eq_ignore_ascii_case(username));
    }

    async fn limit(&self) -> Result<()> {
        let mut attempts = self.attempts.lock().await;
        attempts.retain(|time| time.elapsed() < Duration::from_secs(60));
        if attempts.len() >= 30 {
            return Err(Error(
                StatusCode::TOO_MANY_REQUESTS,
                "登录请求过多，请稍后再试".into(),
            ));
        }
        attempts.push(Instant::now());
        Ok(())
    }

    async fn verify(hash: Arc<str>, password: String) -> Result<()> {
        let valid = tokio::task::spawn_blocking(move || {
            PasswordHash::new(&hash).ok().is_some_and(|hash| {
                Argon2::default()
                    .verify_password(password.as_bytes(), &hash)
                    .is_ok()
            })
        })
        .await
        .map_err(|_| Error(StatusCode::INTERNAL_SERVER_ERROR, "管理员验证失败".into()))?;
        if valid {
            Ok(())
        } else {
            Err(unauthorized("账号或密码错误"))
        }
    }

    async fn remove(&self, headers: &HeaderMap) {
        if let Some(id) = cookie_id(headers) {
            self.sessions.lock().await.remove(&id);
        }
    }

    fn response(&self, id: Option<Uuid>, body: impl IntoResponse) -> Response {
        let mut response = body.into_response();
        let age = id.map_or(0, |_| LIFETIME.as_secs());
        let value = id.map(|id| id.to_string()).unwrap_or_default();
        let secure = if self.secure { "; Secure" } else { "" };
        let cookie =
            format!("{COOKIE}={value}; Path=/; HttpOnly; SameSite=Strict; Max-Age={age}{secure}");
        response.headers_mut().insert(
            header::SET_COOKIE,
            HeaderValue::from_str(&cookie).expect("valid session cookie"),
        );
        response
            .headers_mut()
            .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
        response
    }
}

pub(super) const MIN_ADMIN_PASSWORD_CHARS: usize = 8;

pub(super) fn hash_password(password: &str) -> Result<String> {
    if password.chars().count() < MIN_ADMIN_PASSWORD_CHARS || password.len() > 512 {
        return Err(Error::bad(&format!(
            "密码须至少 {MIN_ADMIN_PASSWORD_CHARS} 个字符且不超过 512 字节"
        )));
    }
    let salt =
        SaltString::encode_b64(Uuid::new_v4().as_bytes()).map_err(|_| Error::bad("生成盐失败"))?;
    Argon2::default()
        .hash_password(password.as_bytes(), &salt)
        .map(|hash| hash.to_string())
        .map_err(|_| Error::bad("生成密码哈希失败"))
}

fn cookie_id(headers: &HeaderMap) -> Option<Uuid> {
    headers
        .get_all(header::COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .flat_map(|value| value.split(';'))
        .filter_map(|part| part.trim().split_once('='))
        .find_map(|(name, value)| {
            (name == COOKIE)
                .then(|| Uuid::parse_str(value).ok())
                .flatten()
        })
}

fn unauthorized(message: &str) -> Error {
    Error(StatusCode::UNAUTHORIZED, message.into())
}

fn same_site(headers: &HeaderMap) -> Result<()> {
    if headers
        .get("sec-fetch-site")
        .is_some_and(|value| value != "same-origin" && value != "none")
    {
        return Err(Error(StatusCode::FORBIDDEN, "拒绝跨站请求".into()));
    }
    Ok(())
}

impl FromRequestParts<AppState> for Identity {
    type Rejection = Error;
    async fn from_request_parts(parts: &mut Parts, state: &AppState) -> Result<Self> {
        if !parts.method.is_safe() {
            same_site(&parts.headers)?;
        }
        let id = cookie_id(&parts.headers).ok_or_else(|| unauthorized("请登录"))?;
        let mut sessions = state.auth.sessions.lock().await;
        if let Some((expires, user)) = sessions.get(&id)
            && *expires > Instant::now()
        {
            let user = user.clone();
            drop(sessions);
            return user.with_account_roles(&state.db).await;
        }
        sessions.remove(&id);
        Err(unauthorized("登录已过期，请重新登录"))
    }
}

#[derive(Deserialize)]
pub(super) struct Login {
    username: String,
    password: String,
}

pub(super) async fn login(
    axum::extract::State(state): axum::extract::State<AppState>,
    headers: HeaderMap,
    Json(input): Json<Login>,
) -> Result<Response> {
    same_site(&headers)?;
    let username = input.username.trim();
    if username.is_empty()
        || username.len() > 200
        || input.password.is_empty()
        || input.password.len() > 512
    {
        return Err(Error::bad("请输入有效的账号和密码"));
    }
    state.auth.limit().await?;
    let admin = username.eq_ignore_ascii_case(accounts::BUILTIN_ADMIN);
    let mut identity = Identity {
        username: if admin {
            accounts::BUILTIN_ADMIN.into()
        } else {
            username.into()
        },
        token: None,
        admin: false,
        review_finance: false,
        access: Default::default(),
    };
    if admin {
        Auth::verify(state.auth.hash.clone(), input.password).await?;
        identity.admin = true;
    } else if let Some(account) = accounts::find(&state.db, username).await?
        && account.role == accounts::Role::Customer
    {
        let hash = account
            .password_hash
            .ok_or_else(|| Error::bad("该账号尚未设置登录密码"))?;
        Auth::verify(Arc::from(hash.as_str()), input.password).await?;
        identity.username = account.username;
        identity.access.customer_id = account.customer_id;
        // 档案读请求统一走 gateway 身份，客户门户登录不再需要智邦会话；
        // 员工会话只在合同新增及其回查时使用。
        identity.token = None;
    } else {
        identity.token = Some(state.catalog.login(username, &input.password).await?);
    }
    let public = identity
        .clone()
        .with_account_roles(&state.db)
        .await?
        .public(&state.catalog);
    state.auth.remove(&headers).await;
    let id = state.auth.issue(identity.clone()).await;
    Ok(state.auth.response(Some(id), Json(public)))
}

pub(super) async fn current(
    identity: Identity,
    axum::extract::State(state): axum::extract::State<AppState>,
) -> impl IntoResponse {
    (
        [(header::CACHE_CONTROL, "no-store")],
        Json(identity.public(&state.catalog)),
    )
}

pub(super) async fn logout(
    axum::extract::State(state): axum::extract::State<AppState>,
    headers: HeaderMap,
    method: Method,
) -> Result<Response> {
    if !method.is_safe() {
        same_site(&headers)?;
    }
    state.auth.remove(&headers).await;
    Ok(state.auth.response(None, StatusCode::NO_CONTENT))
}

pub(super) async fn private_api(
    axum::extract::State(state): axum::extract::State<AppState>,
    request: axum::extract::Request,
    next: axum::middleware::Next,
) -> Response {
    let path = request.uri().path();
    let session_request = path != "/api/auth/login";
    let id = cookie_id(request.headers());
    let mut response = next.run(request).await;
    if session_request
        && response.status() == StatusCode::UNAUTHORIZED
        && let Some(id) = id
    {
        // 普通 401 只撤销请求携带的会话，晚到响应不能清除后来登录的 Cookie。
        state.auth.sessions.lock().await.remove(&id);
    }
    response
        .headers_mut()
        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    response
}

#[cfg(test)]
mod tests {
    use super::*;
    use axum::{body::Body, http::Request};
    use tower::ServiceExt;

    #[tokio::test]
    async fn business_401_revokes_only_its_request_session_without_clearing_cookies() {
        let auth = Auth::new(String::new(), false);
        let identity = Identity {
            username: "session-test-admin".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        };
        let rejected = auth.issue(identity.clone()).await;
        let active = auth.issue(identity).await;
        let state = AppState {
            db: sqlx::SqlitePool::connect("sqlite::memory:").await.unwrap(),
            catalog: crate::Catalog::Demo,
            auth: auth.clone(),
            order_number_prefix: "SO-".into(),
        };
        let router = axum::Router::new()
            .route(
                "/api/business",
                axum::routing::get(|_: Identity| async { StatusCode::UNAUTHORIZED }),
            )
            .route_layer(axum::middleware::from_fn_with_state(
                state.clone(),
                private_api,
            ))
            .with_state(state);
        let response = router
            .oneshot(
                Request::get("/api/business")
                    .header(header::COOKIE, format!("{COOKIE}={rejected}"))
                    .body(Body::empty())
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(response.status(), StatusCode::UNAUTHORIZED);
        assert!(!response.headers().contains_key(header::SET_COOKIE));
        assert_eq!(response.headers()[header::CACHE_CONTROL], "no-store");
        let sessions = auth.sessions.lock().await;
        assert!(!sessions.contains_key(&rejected));
        assert!(sessions.contains_key(&active));
    }

    #[tokio::test]
    async fn invalid_or_expired_sessions_are_rejected_without_clearing_cookies() {
        let auth = Auth::new(String::new(), false);
        let identity = Identity {
            username: "session-test-admin".into(),
            token: None,
            admin: true,
            review_finance: false,
            access: Default::default(),
        };
        let expired = auth.issue(identity.clone()).await;
        let active = auth.issue(identity).await;
        auth.sessions.lock().await.get_mut(&expired).unwrap().0 = Instant::now();
        let expired_cookie = format!("{COOKIE}={expired}");
        let unknown_cookie = format!("{COOKIE}={}", Uuid::new_v4());
        let router = crate::app(
            AppState {
                db: sqlx::SqlitePool::connect("sqlite::memory:").await.unwrap(),
                catalog: crate::Catalog::Demo,
                auth: auth.clone(),
                order_number_prefix: "SO-".into(),
            },
            std::path::PathBuf::new(),
        );

        for cookie in [
            None,
            Some("sales_session=invalid"),
            Some(unknown_cookie.as_str()),
            Some(expired_cookie.as_str()),
        ] {
            for uri in ["/api/auth/session", "/api/orders"] {
                let mut request = Request::get(uri);
                if let Some(cookie) = cookie {
                    request = request.header(header::COOKIE, cookie);
                }
                let response = router
                    .clone()
                    .oneshot(request.body(Body::empty()).unwrap())
                    .await
                    .unwrap();
                assert_eq!(response.status(), StatusCode::UNAUTHORIZED, "{uri}");
                assert!(
                    !response.headers().contains_key(header::SET_COOKIE),
                    "{uri}"
                );
                assert_eq!(response.headers()[header::CACHE_CONTROL], "no-store");
            }
        }
        let sessions = auth.sessions.lock().await;
        assert!(!sessions.contains_key(&expired));
        assert!(sessions.contains_key(&active));
    }
}
