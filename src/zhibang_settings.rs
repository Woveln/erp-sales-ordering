use super::{
    AppState, Catalog, Error, Identity, Result, accounts, auth,
    catalog::{ConnectionTest, LiveCatalog},
    credential_store,
    directory::{Directory, SyncAccount},
    local_time,
};
use axum::http::StatusCode;
use axum::{Json, extract::State};
use serde::{Deserialize, Serialize};
use sqlx::SqlitePool;
use std::collections::BTreeMap;

const SETTING_KEY: &str = "zhibang_url";
pub(super) const ORIGIN_ERP: &str = "http://erp.example.invalid:8080";

/// 原点 ERP 直连地址，或经 ZHIBANG_VIA_BRIDGE=1 显式声明的 Bridge 兼容地址。
/// 两者都沿用原点实例的合同回查列与合同写入默认配置，且合同写入配置绑定该
/// 地址本身（contract_write_origin），连接地址切换后仍须重新确认才能提交合同。
pub(super) fn is_bridge_base(url: Option<&str>) -> bool {
    let Some(url) = url.map(str::trim).map(|url| url.trim_end_matches('/')) else {
        return false;
    };
    if url == ORIGIN_ERP {
        return true;
    }
    std::env::var("ZHIBANG_VIA_BRIDGE").is_ok_and(|value| value.trim() == "1") && !url.is_empty()
}
///
/// 读取路径的网关身份与取价镜像仅在显式声明 ZHIBANG_VIA_BRIDGE=1 时启用：
/// 原点直连不受影响，档案读取仍按调用者会话发出。
pub(super) fn via_bridge() -> bool {
    std::env::var("ZHIBANG_VIA_BRIDGE").is_ok_and(|value| value.trim() == "1")
}
const SYNC_ACCOUNT_KEY: &str = "zhibang_directory_account";
const ADVANCED_KEY: &str = "zhibang_advanced";
const ADVANCED_FIELDS: &[&str] = &[
    "ZHIBANG_CATALOG_FIELDS",
    "ZHIBANG_CATALOG_SYNC_SECONDS",
    "ZHIBANG_CONTRACT_LIST_FIELDS",
    "ZHIBANG_CONTRACT_POLICY_FIELDS",
    "ZHIBANG_CONTRACT_WRITE",
    "ZHIBANG_SHIPMENT_FIELDS",
    "ZHIBANG_SHIPMENT_SYNC_SECONDS",
    "SALES_ORDER_NUMBER_PREFIX",
];

type Overrides = BTreeMap<String, Option<String>>;

#[derive(Serialize)]
pub(super) struct AdvancedView {
    overrides: Overrides,
    environment: BTreeMap<&'static str, String>,
}

#[derive(Serialize)]
pub(super) struct SettingsView {
    available: bool,
    url: Option<String>,
    source: Option<&'static str>,
    sync_account: Option<SyncAccountView>,
}

#[derive(Serialize)]
pub(super) struct SyncAccountView {
    username: String,
    source: &'static str,
}

#[derive(Deserialize)]
pub(super) struct SyncAccountInput {
    username: String,
    password: String,
}

#[derive(Deserialize)]
pub(super) struct AdminMemberInput {
    username: String,
}

#[derive(Deserialize)]
pub(super) struct UrlInput {
    url: String,
}

fn require_admin(identity: &Identity) -> Result<()> {
    auth::permitted(identity.admin)
}

pub(super) async fn stored(db: &SqlitePool, key: &str) -> Result<Option<String>> {
    Ok(
        sqlx::query_scalar::<_, String>("SELECT value FROM system_settings WHERE key=?")
            .bind(key)
            .fetch_optional(db)
            .await?,
    )
}

pub(super) async fn persist(db: &SqlitePool, key: &str, value: &str) -> Result<()> {
    sqlx::query(
        "INSERT INTO system_settings(key,value,updated_at) VALUES(?,?,?)
         ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at",
    )
    .bind(key)
    .bind(value)
    .bind(local_time().to_rfc3339())
    .execute(db)
    .await?;
    Ok(())
}

/// 兼容旧设置页：管理员名单读写 accounts 表中 role=admin 的账号。
pub(super) async fn admin_members(
    identity: Identity,
    State(state): State<AppState>,
) -> Result<Json<Vec<String>>> {
    require_admin(&identity)?;
    Ok(Json(accounts::admin_members(&state.db).await?))
}

pub(super) async fn add_admin_member(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<AdminMemberInput>,
) -> Result<StatusCode> {
    require_admin(&identity)?;
    let username = input.username.trim();
    if let Some(account) = accounts::find(&state.db, username).await? {
        if account.role == accounts::Role::Admin {
            return Ok(StatusCode::NO_CONTENT);
        }
        return Err(Error::conflict("该登录名已存在，请先在人员管理中调整角色"));
    }
    accounts::insert(
        &state.db,
        username,
        accounts::Role::Admin,
        None,
        None,
        None,
        &identity.username,
    )
    .await?;
    Ok(StatusCode::NO_CONTENT)
}

pub(super) async fn remove_admin_member(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<AdminMemberInput>,
) -> Result<StatusCode> {
    require_admin(&identity)?;
    let username = input.username.trim();
    if let Some(account) = accounts::find(&state.db, username).await?
        && account.role == accounts::Role::Admin
    {
        accounts::delete(&state.db, username).await?;
        state.auth.revoke_username(username).await;
    }
    Ok(StatusCode::NO_CONTENT)
}

pub(super) async fn startup_overrides(db: &SqlitePool) -> Result<Overrides> {
    advanced_overrides(db).await
}

pub(super) fn configured(overrides: &Overrides, name: &str) -> Option<String> {
    configured_with_fields(overrides, name, None, None)
}

pub(super) fn configured_with_fields(
    overrides: &Overrides,
    name: &str,
    launch_fields: Option<&str>,
    url: Option<&str>,
) -> Option<String> {
    match overrides.get(name) {
        Some(value) => value.clone(),
        None => startup_value(name, launch_fields, url),
    }
}

fn startup_value(name: &str, launch_fields: Option<&str>, url: Option<&str>) -> Option<String> {
    if name == "ZHIBANG_CATALOG_FIELDS" {
        return launch_fields
            .map(str::to_owned)
            .or_else(|| std::env::var(name).ok())
            .or_else(|| Some(include_str!("../catalog-fields.json").to_owned()));
    }
    std::env::var(name).ok().or_else(|| {
        if !is_bridge_base(url) {
            return None;
        }
        match name {
            "ZHIBANG_CONTRACT_LIST_FIELDS" => {
                Some(r#"{"number":"htid","customer":"khmc","id":"ord"}"#)
            }
            "ZHIBANG_CONTRACT_WRITE" => Some(include_str!("../zhibang-contract-defaults.json")),
            _ => None,
        }
        .map(str::to_owned)
    })
}

pub(super) async fn saved_url(db: &SqlitePool) -> Result<Option<String>> {
    stored(db, SETTING_KEY).await
}

async fn advanced_overrides(db: &SqlitePool) -> Result<Overrides> {
    stored(db, ADVANCED_KEY)
        .await?
        .map(|value| serde_json::from_str(&value).map_err(Into::into))
        .transpose()
        .map(Option::unwrap_or_default)
}

fn advanced_view(
    overrides: Overrides,
    launch_fields: Option<&str>,
    url: Option<&str>,
) -> AdvancedView {
    AdvancedView {
        overrides,
        environment: ADVANCED_FIELDS
            .iter()
            .filter_map(|&name| startup_value(name, launch_fields, url).map(|value| (name, value)))
            .collect(),
    }
}

fn live(state: &AppState) -> Result<&LiveCatalog> {
    match &state.catalog {
        Catalog::Live(live) => Ok(live),
        _ => Err(Error::bad("仅智邦模式支持该设置")),
    }
}

pub(super) async fn get_advanced(
    identity: Identity,
    State(state): State<AppState>,
) -> Result<Json<AdvancedView>> {
    require_admin(&identity)?;
    let live = live(&state)?;
    Ok(Json(advanced_view(
        advanced_overrides(&state.db).await?,
        live.launch_catalog_fields.as_deref(),
        live.url().as_deref(),
    )))
}

pub(super) async fn save_advanced(
    identity: Identity,
    State(state): State<AppState>,
    Json(overrides): Json<Overrides>,
) -> Result<Json<AdvancedView>> {
    require_admin(&identity)?;
    let live = live(&state)?;
    if overrides.iter().any(|(key, value)| {
        !ADVANCED_FIELDS.contains(&key.as_str()) || value.as_ref().is_some_and(|v| v.len() > 16_384)
    }) {
        return Err(Error::bad("智邦高级设置包含未知项目或内容过长"));
    }
    let effective = overrides.clone();
    let launch_fields = live.launch_catalog_fields.as_deref();
    let url = live.url();
    let settings =
        |name: &str| configured_with_fields(&effective, name, launch_fields, url.as_deref());
    LiveCatalog::configure(&settings)?;
    super::order_number_prefix(settings("SALES_ORDER_NUMBER_PREFIX"))?;
    persist(&state.db, ADVANCED_KEY, &serde_json::to_string(&overrides)?).await?;
    Ok(Json(advanced_view(
        overrides,
        launch_fields,
        url.as_deref(),
    )))
}

pub(super) async fn get(
    identity: Identity,
    State(state): State<AppState>,
) -> Result<Json<SettingsView>> {
    require_admin(&identity)?;
    let stored = stored(&state.db, SETTING_KEY).await?;
    let env_url = state.catalog.zhibang_url();
    let available = stored.is_some() || env_url.is_some();
    let sync_account = if let Catalog::Live(live) = &state.catalog {
        live.directory()
            .account_view(env_url.as_deref().unwrap_or_default())
            .await
            .map(|(username, source)| SyncAccountView { username, source })
    } else {
        None
    };
    Ok(Json(SettingsView {
        available,
        url: stored.clone().or(env_url.clone()),
        source: stored
            .map(|_| "database")
            .or_else(|| env_url.map(|_| "environment")),
        sync_account,
    }))
}

pub(super) async fn save(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<UrlInput>,
) -> Result<Json<SettingsView>> {
    require_admin(&identity)?;
    let live = live(&state)?;
    let _settings = live.connection_settings.lock().await;
    let url = input.url.trim();
    if url.chars().count() > 500 {
        return Err(Error::bad("智邦地址不能超过 500 个字符"));
    }
    let normalized = LiveCatalog::validate_url(url)?;
    persist(&state.db, SETTING_KEY, &normalized).await?;
    state.catalog.set_zhibang_url(&normalized).await?;
    get(identity, State(state.clone())).await
}

pub(super) async fn save_sync_account(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<SyncAccountInput>,
) -> Result<Json<SyncAccountView>> {
    require_admin(&identity)?;
    let live = live(&state)?;
    let username = input.username.trim().to_owned();
    if username.is_empty()
        || username.chars().count() > 160
        || input.password.is_empty()
        || input.password.chars().count() > 512
    {
        return Err(Error::bad("请填写智邦只读档案同步账号和密码"));
    }
    let _settings = live.connection_settings.lock().await;
    let url = live.url().ok_or_else(|| Error::bad("请先保存智邦地址"))?;
    let session = Directory::login(live, &url, &username, &input.password).await?;
    check_sync_permission(live, &session).await?;
    let account = SyncAccount {
        url,
        username: username.clone(),
        password: input.password,
    };
    let sealed = credential_store::seal(&state.db, serde_json::to_vec(&account)?)?;
    persist(&state.db, SYNC_ACCOUNT_KEY, &sealed).await?;
    live.directory().set_account(account).await;
    Ok(Json(SyncAccountView {
        username,
        source: "database",
    }))
}

pub(super) async fn test_sync_account(
    identity: Identity,
    State(state): State<AppState>,
) -> Result<StatusCode> {
    require_admin(&identity)?;
    let live = live(&state)?;
    let _settings = live.connection_settings.lock().await;
    let session = live.directory().readonly_session(live).await?;
    check_sync_permission(live, &session).await?;
    Ok(StatusCode::NO_CONTENT)
}

async fn check_sync_permission(live: &LiveCatalog, session: &str) -> Result<()> {
    live.check_directory_permission(session)
        .await
        .map_err(|error| {
            if matches!(error.0, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
                return Error(
                    StatusCode::BAD_GATEWAY,
                    "该智邦账号无法读取客户或商品档案".into(),
                );
            }
            error
        })
}

pub(super) async fn test(
    identity: Identity,
    State(state): State<AppState>,
    input: Option<Json<UrlInput>>,
) -> Result<Json<ConnectionTest>> {
    require_admin(&identity)?;
    let url = match input {
        Some(Json(input)) if !input.url.trim().is_empty() => input.url,
        _ => state
            .catalog
            .zhibang_url()
            .ok_or_else(|| Error::bad("请先填写智邦地址"))?,
    };
    Ok(Json(state.catalog.test_zhibang_url(&url).await?))
}

pub(super) async fn load(state: &AppState) -> Result<()> {
    let Catalog::Live(live) = &state.catalog else {
        return Ok(());
    };
    sqlx::query("DELETE FROM system_settings WHERE key='zhibang_invoice_terms'")
        .execute(&state.db)
        .await?;
    if let Some(url) = stored(&state.db, SETTING_KEY).await? {
        state.catalog.set_zhibang_url(&url).await?;
    }
    if let Some(sealed) = stored(&state.db, SYNC_ACCOUNT_KEY).await? {
        match credential_store::open(&state.db, &sealed)
            .and_then(|data| serde_json::from_slice(&data).map_err(Into::into))
        {
            Ok(account) => live.directory().set_account(account).await,
            Err(_) => eprintln!("无法读取已保存的智邦同步凭据，请核对密钥或重新保存账号"),
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn origin_contract_defaults_are_available_and_bound_to_the_origin() {
        let mut overrides = Overrides::new();
        let catalog = Catalog::configure(
            &|name| match name {
                "SALES_CATALOG" => Some("zhibang".into()),
                "ZHIBANG_URL" => Some(ORIGIN_ERP.into()),
                _ => configured_with_fields(&overrides, name, None, Some(ORIGIN_ERP)),
            },
            None,
        )
        .unwrap();
        assert!(catalog.can_lookup_contracts());
        assert!(catalog.contract_write_settings().is_some());
        catalog
            .set_zhibang_url("http://127.0.0.1:3001")
            .await
            .unwrap();
        assert!(catalog.contract_write_settings().is_none());

        overrides.insert("ZHIBANG_CONTRACT_WRITE".into(), None);
        assert!(
            configured_with_fields(&overrides, "ZHIBANG_CONTRACT_WRITE", None, Some(ORIGIN_ERP))
                .is_none()
        );
    }

    #[tokio::test]
    async fn origin_direct_configure_disables_gateway_reads_and_price_lookup() {
        // 走真实 configure 路径锁定：原点直连（未声明 ZHIBANG_VIA_BRIDGE）不启用
        // 网关读取与取价镜像；该行为不受测试环境 env 影响（未设即 false）。
        let catalog = Catalog::configure(
            &|name| match name {
                "SALES_CATALOG" => Some("zhibang".into()),
                "ZHIBANG_URL" => Some(ORIGIN_ERP.into()),
                _ => configured_with_fields(&Overrides::new(), name, None, Some(ORIGIN_ERP)),
            },
            None,
        )
        .unwrap();
        assert!(!catalog.gateway_reads());
        assert!(!catalog.price_lookup());
    }

    #[test]
    fn bridge_base_accepts_origin_and_declared_bridge() {
        assert!(is_bridge_base(Some(ORIGIN_ERP)));
        assert!(is_bridge_base(Some("http://erp.example.invalid:8080/")));
        assert!(!is_bridge_base(Some("http://127.0.0.1:8099")));
        assert!(!is_bridge_base(None));
        assert!(!is_bridge_base(Some("  ")));
    }
}
