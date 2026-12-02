use super::{AppState, Error, Result};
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
    collections::{HashMap, HashSet},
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
    pub(super) policy_operator: bool,
    pub(super) access: AccountAccess,
}

#[derive(Clone, Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
pub(super) struct AccountAccess {
    pub(super) review_customers: Vec<i64>,
    pub(super) finance: bool,
    pub(super) manual_order: bool,
    pub(super) customer_id: Option<i64>,
    pub(super) password_hash: Option<String>,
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
        permitted(self.admin || self.access.finance)
    }

    pub(super) fn can_use_manual_terms(&self) -> bool {
        self.admin || self.customer().is_none() && self.access.manual_order
    }

    pub(super) fn can_review(&self, customer: i64) -> bool {
        self.admin || self.access.review_customers.contains(&customer)
    }

    pub(super) fn all_orders(&self) -> bool {
        self.admin || self.access.finance
    }

    fn public(&self, catalog: &super::Catalog) -> serde_json::Value {
        let staff = self.customer().is_none();
        let contract_submission_required = !matches!(catalog, super::Catalog::Demo);
        let contract_write_configured = catalog.contract_write_settings().is_some();
        let local_admin = self.admin && self.token.is_none();
        json!({"username":self.username,"provider":if local_admin {"local"} else if staff {"zhibang"} else {"customer"},
            "customer_id":self.customer(), "can_view_rebates":self.admin || self.access.finance, "staff":staff,
            "can_open_order":matches!(catalog, super::Catalog::Demo) || !local_admin,
            "can_manage_rules":self.admin || self.policy_operator,
            "can_manage_settings": self.admin && matches!(catalog, super::Catalog::Live(_)),
            "contract_submission_required":contract_submission_required,
            "contract_write_configured":contract_write_configured,
            "can_use_manual_terms":self.can_use_manual_terms(),
            "can_lookup_contract":staff && self.token.is_some() && catalog.can_lookup_contracts(),
            "can_submit_contract":staff && self.token.is_some() && contract_write_configured})
    }

    async fn with_admin_membership(mut self, db: &sqlx::SqlitePool) -> Result<Self> {
        if self.token.is_some() && self.customer().is_none() {
            self.admin = super::zhibang_settings::is_admin_member(db, &self.username).await?;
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
    policy_operators: Arc<HashSet<String>>,
    access: Arc<HashMap<String, AccountAccess>>,
    sessions: Arc<Mutex<HashMap<Uuid, (Instant, Identity)>>>,
    attempts: Arc<Mutex<Vec<Instant>>>,
}

impl Auth {
    pub(super) fn secure_cookies(&self) -> bool {
        self.secure
    }

    pub(super) async fn catalog_sessions(&self) -> HashSet<String> {
        let mut sessions = self.sessions.lock().await;
        sessions.retain(|_, (expires, _)| *expires > Instant::now());
        sessions
            .values()
            .filter_map(|(_, identity)| identity.token.clone())
            .collect()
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
        let mut auth = Self::new(hash, secure);
        auth.policy_operators = Arc::new(
            std::env::var("SALES_POLICY_OPERATORS")
                .unwrap_or_default()
                .split(',')
                .map(str::trim)
                .filter(|name| !name.is_empty())
                .map(str::to_owned)
                .collect(),
        );
        if let Ok(value) = std::env::var("SALES_ACCOUNT_ACCESS") {
            auth.access = Arc::new(
                serde_json::from_str(&value)
                    .map_err(|_| Error::bad("SALES_ACCOUNT_ACCESS 格式无效"))?,
            );
            for (name, access) in auth.access.iter() {
                let customer = access.customer_id.is_some();
                if name.is_empty()
                    || name.len() > 200
                    || name.trim() != name
                    || name.eq_ignore_ascii_case("admin")
                    || access
                        .review_customers
                        .iter()
                        .any(|id| !super::rules::valid_id(*id))
                    || access
                        .customer_id
                        .is_some_and(|id| !super::rules::valid_id(id))
                    || customer != access.password_hash.is_some()
                    || customer
                        && (access.finance
                            || access.manual_order
                            || !access.review_customers.is_empty())
                    || access.password_hash.as_deref().is_some_and(|hash| {
                        PasswordHash::new(hash)
                            .map_or(true, |parsed| parsed.algorithm.as_str() != "argon2id")
                    })
                {
                    return Err(Error::bad("SALES_ACCOUNT_ACCESS 含有无效的账号授权"));
                }
            }
        }
        Ok(auth)
    }

    pub(super) fn new(hash: String, secure: bool) -> Self {
        Self {
            hash: hash.into(),
            secure,
            policy_operators: Default::default(),
            access: Default::default(),
            sessions: Default::default(),
            attempts: Default::default(),
        }
    }

    pub(super) fn is_customer_account(&self, username: &str) -> bool {
        self.access.iter().any(|(name, access)| {
            name.eq_ignore_ascii_case(username) && access.customer_id.is_some()
        })
    }

    pub(super) async fn issue(&self, identity: Identity) -> Uuid {
        let mut sessions = self.sessions.lock().await;
        sessions.retain(|_, (expires, _)| *expires > Instant::now());
        let id = Uuid::new_v4();
        sessions.insert(id, (Instant::now() + LIFETIME, identity));
        id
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
            "管理员密码须至少 {MIN_ADMIN_PASSWORD_CHARS} 个字符且不超过 512 字节"
        )));
    }
    let salt =
        SaltString::encode_b64(Uuid::new_v4().as_bytes()).map_err(|_| Error::bad("生成盐失败"))?;
    Argon2::default()
        .hash_password(password.as_bytes(), &salt)
        .map(|hash| hash.to_string())
        .map_err(|_| Error::bad("生成管理员密码哈希失败"))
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
            return user.with_admin_membership(&state.db).await;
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
    let admin = username.eq_ignore_ascii_case("admin");
    let mut access = state.auth.access.get(username).cloned().unwrap_or_default();
    let customer = access.customer_id.is_some();
    let token = if admin {
        Auth::verify(state.auth.hash.clone(), input.password).await?;
        None
    } else if let Some(hash) = access.password_hash.take() {
        Auth::verify(Arc::from(hash.as_str()), input.password).await?;
        state.catalog.customer_session().await?
    } else {
        Some(state.catalog.login(username, &input.password).await?)
    };
    let identity = Identity {
        username: if admin {
            "admin".into()
        } else {
            username.into()
        },
        token,
        admin,
        policy_operator: !admin && !customer && state.auth.policy_operators.contains(username),
        access,
    };
    let public = identity
        .clone()
        .with_admin_membership(&state.db)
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
        state.auth.sessions.lock().await.remove(&id);
        return state.auth.response(None, response);
    }
    response
        .headers_mut()
        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    response
}
