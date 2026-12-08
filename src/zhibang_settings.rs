use super::{
    AppState, Catalog, Error, Identity, Result, accounts, auth,
    catalog::{ConnectionTest, LiveCatalog},
    local_time,
};
use axum::{Json, extract::State, http::StatusCode};
use serde::{Deserialize, Serialize};
use sqlx::SqlitePool;
use std::collections::BTreeMap;

const SETTING_KEY: &str = "zhibang_url";
const ADVANCED_KEY: &str = "zhibang_advanced";
const ADVANCED_FIELDS: &[&str] = &[
    "ZHIBANG_CATALOG_FIELDS",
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
    // 部署形态固定为「开单服务 → zhibang-bridge → 智邦」：只要已配置智邦地址，
    // 就沿用原点实例的合同回查列与合同写入默认值。
    std::env::var(name).ok().or_else(|| {
        if url.is_none_or(|url| url.trim().is_empty()) {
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
    Ok(Json(SettingsView {
        available,
        url: stored.clone().or(env_url.clone()),
        source: stored
            .map(|_| "database")
            .or_else(|| env_url.map(|_| "environment")),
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
    sqlx::query("DELETE FROM system_settings WHERE key='zhibang_invoice_terms'")
        .execute(&state.db)
        .await?;
    if let Some(url) = stored(&state.db, SETTING_KEY).await? {
        state.catalog.set_zhibang_url(&url).await?;
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    const ORIGIN: &str = "http://erp.example.invalid:8080";

    #[tokio::test]
    async fn origin_contract_defaults_are_available_and_bound_to_the_origin() {
        let mut overrides = Overrides::new();
        let catalog = Catalog::configure(
            &|name| match name {
                "SALES_CATALOG" => Some("zhibang".into()),
                "ZHIBANG_URL" => Some(ORIGIN.into()),
                _ => configured_with_fields(&overrides, name, None, Some(ORIGIN)),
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
            configured_with_fields(&overrides, "ZHIBANG_CONTRACT_WRITE", None, Some(ORIGIN))
                .is_none()
        );
    }

    #[test]
    fn legacy_bridge_config_starts_with_warning_but_save_is_rejected() {
        let mut overrides = Overrides::new();
        let mut config: serde_json::Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = serde_json::json!({
            "points": "Points",
            "freight_total": "sysIcusIInheritIdIidI4091"
        });
        overrides.insert("ZHIBANG_CONTRACT_WRITE".into(), Some(config.to_string()));
        let settings = |name: &str| match name {
            "SALES_CATALOG" => Some("zhibang".into()),
            "ZHIBANG_URL" => Some(ORIGIN.into()),
            _ => configured_with_fields(&overrides, name, None, Some(ORIGIN)),
        };

        // 启动加载旧配置：允许服务启动，但必须带降级告警。
        let catalog = Catalog::configure(&settings, None).expect("旧配置不应阻止启动");
        let write = catalog
            .contract_write_settings()
            .expect("旧配置的合同写入设置应保留");
        let warnings = write.bridge_config_warnings();
        assert_eq!(warnings.len(), 1, "{warnings:?}");
        assert!(warnings[0].contains("4102"), "{warnings:?}");
        assert!(warnings[0].contains("跳过 Bridge 明细补写"), "{warnings:?}");

        // 保存同一份配置仍然被拒绝，管理员必须补齐 business_type 才能保存。
        let error = LiveCatalog::configure(&settings)
            .err()
            .expect("保存新配置必须拒绝");
        assert!(error.1.contains("4102"), "{}", error.1);
    }

    #[tokio::test]
    async fn missing_zhibang_url_refuses_to_start() {
        let error = Catalog::configure(
            &|name| match name {
                "SALES_CATALOG" => Some("zhibang".into()),
                _ => configured_with_fields(&Overrides::new(), name, None, None),
            },
            None,
        )
        .err()
        .expect("未配置智邦地址时应拒绝启动");
        assert!(error.1.contains("ZHIBANG_URL"), "{}", error.1);
    }

    #[test]
    fn contract_defaults_require_a_configured_url() {
        assert!(
            configured_with_fields(&Overrides::new(), "ZHIBANG_CONTRACT_WRITE", None, None)
                .is_none()
        );
        assert!(
            configured_with_fields(
                &Overrides::new(),
                "ZHIBANG_CONTRACT_WRITE",
                None,
                Some("  ")
            )
            .is_none()
        );
        assert!(
            configured_with_fields(
                &Overrides::new(),
                "ZHIBANG_CONTRACT_WRITE",
                None,
                Some(ORIGIN)
            )
            .is_some()
        );
    }
}
