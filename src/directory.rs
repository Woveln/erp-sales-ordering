use super::{
    AppState, Auth, Catalog, Customer, Error, Identity, Result, catalog::LiveCatalog, search_text,
};
use axum::{
    Json,
    extract::{Query, State},
    http::StatusCode,
};
use serde::{Deserialize, Serialize};
use std::{
    collections::{BTreeSet, HashMap, HashSet},
    sync::Arc,
    time::Duration,
};
use tokio::sync::{Mutex, RwLock};

pub(super) struct ProductChoice {
    pub id: i64,
    pub code: String,
    pub name: String,
    pub unit: String,
}

pub(super) struct Snapshot {
    pub customers: Vec<Customer>,
    pub products: Vec<ProductChoice>,
}

#[derive(Default)]
struct Entry {
    snapshot: RwLock<Option<Arc<Snapshot>>>,
    refresh: Mutex<()>,
}

#[derive(Clone, Deserialize, Serialize)]
pub(super) struct SyncAccount {
    pub(super) url: String,
    pub(super) username: String,
    pub(super) password: String,
}

#[derive(Default)]
struct AdminDirectory {
    account: Option<SyncAccount>,
    entry: Arc<Entry>,
}

pub(super) struct Directory {
    interval: Duration,
    environment_credentials: Option<(String, String)>,
    admin: Mutex<AdminDirectory>,
    entries: Mutex<HashMap<String, Arc<Entry>>>,
}

impl Default for Directory {
    fn default() -> Self {
        Self {
            interval: Duration::from_secs(300),
            environment_credentials: None,
            admin: Mutex::default(),
            entries: Mutex::default(),
        }
    }
}

impl Directory {
    pub(super) fn interval(&self) -> Duration {
        self.interval
    }

    pub(super) async fn readonly_session(&self, live: &LiveCatalog) -> Result<String> {
        let url = live.url().unwrap_or_default();
        let (username, password) = {
            let admin = self.admin.lock().await;
            self.admin_credentials(&admin, &url)
                .map(|(user, password)| (user.clone(), password.clone()))
                .ok_or_else(sync_account_missing)?
        };
        Self::login(live, &url, &username, &password).await
    }

    pub(super) async fn login(
        live: &LiveCatalog,
        url: &str,
        username: &str,
        password: &str,
    ) -> Result<String> {
        live.login_at(Some(url), username, password)
            .await
            .map_err(|error| {
                if matches!(error.0, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
                    return Error(StatusCode::BAD_GATEWAY, "智邦只读档案账号登录失败".into());
                }
                error
            })
    }

    fn admin_credentials<'a>(
        &'a self,
        admin: &'a AdminDirectory,
        url: &str,
    ) -> Option<(&'a String, &'a String)> {
        admin
            .account
            .as_ref()
            .filter(|account| account.url == url)
            .map(|account| (&account.username, &account.password))
            .or_else(|| {
                self.environment_credentials
                    .as_ref()
                    .map(|(user, password)| (user, password))
            })
    }

    pub(super) async fn account_view(&self, url: &str) -> Option<(String, &'static str)> {
        let admin = self.admin.lock().await;
        if let Some(account) = admin.account.as_ref().filter(|account| account.url == url) {
            return Some((account.username.clone(), "database"));
        }
        self.environment_credentials
            .as_ref()
            .map(|(username, _)| (username.clone(), "environment"))
    }

    pub(super) async fn set_account(&self, account: SyncAccount) {
        *self.admin.lock().await = AdminDirectory {
            account: Some(account),
            entry: Arc::default(),
        };
    }

    pub(super) async fn clear_snapshots(&self) {
        self.admin.lock().await.entry = Arc::default();
        self.entries.lock().await.clear();
    }

    pub(super) fn configure(seconds: Option<String>) -> Result<Self> {
        let mut directory = Self::default();
        if let Some(value) = seconds {
            let seconds = value
                .parse::<u64>()
                .ok()
                .filter(|seconds| (1..=86_400).contains(seconds))
                .ok_or_else(|| Error::bad("智邦档案同步间隔应为 1 至 86400 秒"))?;
            directory.interval = Duration::from_secs(seconds);
        }
        let user = std::env::var("ZHIBANG_CATALOG_SYNC_USER").ok();
        let password = std::env::var("ZHIBANG_CATALOG_SYNC_PASSWORD").ok();
        match (user, password) {
            (None, None) => (),
            (Some(user), Some(password)) if !user.trim().is_empty() && !password.is_empty() => {
                directory.environment_credentials = Some((user, password));
            }
            _ => return Err(Error::bad("智邦档案同步账号和密码需要一起配置")),
        }
        Ok(directory)
    }

    async fn load(
        &self,
        live: &LiveCatalog,
        token: Option<&str>,
        refresh: bool,
    ) -> Result<Arc<Snapshot>> {
        let (entry, credentials) = if let Some(token) = token {
            (
                self.entries
                    .lock()
                    .await
                    .entry(token.to_owned())
                    .or_default()
                    .clone(),
                None,
            )
        } else {
            let url = live.url().unwrap_or_default();
            let admin = self.admin.lock().await;
            let (user, password) = self
                .admin_credentials(&admin, &url)
                .ok_or_else(sync_account_missing)?;
            (
                admin.entry.clone(),
                Some((url, user.clone(), password.clone())),
            )
        };
        if !refresh && let Some(snapshot) = entry.snapshot.read().await.as_ref() {
            return Ok(snapshot.clone());
        }
        let _guard = entry.refresh.lock().await;
        if !refresh && let Some(snapshot) = entry.snapshot.read().await.as_ref() {
            return Ok(snapshot.clone());
        }
        let result = match token {
            Some(token) => live.download_directory(token).await,
            None => match credentials {
                Some((url, user, password)) => {
                    match live.login_at(Some(&url), &user, &password).await {
                        Ok(token) => live.download_directory(&token).await,
                        Err(error) => Err(error),
                    }
                }
                None => Err(sync_account_missing()),
            },
        };
        match result {
            Ok(snapshot) => {
                let snapshot = Arc::new(snapshot);
                *entry.snapshot.write().await = Some(snapshot.clone());
                Ok(snapshot)
            }
            Err(error) => {
                if matches!(error.0, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
                    *entry.snapshot.write().await = None;
                    if token.is_none() {
                        return Err(Error(
                            StatusCode::BAD_GATEWAY,
                            "智邦档案同步账号登录失败或无档案查询权限".into(),
                        ));
                    }
                }
                Err(error)
            }
        }
    }

    async fn prune(&self, active: &HashSet<String>) {
        self.entries
            .lock()
            .await
            .retain(|token, _| active.contains(token));
    }
}

fn sync_account_missing() -> Error {
    Error(
        StatusCode::SERVICE_UNAVAILABLE,
        "请在「系统设置 → 智邦连接」配置只读档案同步账号".into(),
    )
}

pub(super) fn start_refresh(catalog: Catalog, auth: Auth) {
    let Catalog::Live(live) = catalog else {
        return;
    };
    tokio::spawn(async move {
        let directory = live.directory();
        let mut interval = tokio::time::interval(directory.interval);
        interval.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);
        loop {
            interval.tick().await;
            let active = auth.catalog_sessions().await;
            directory.prune(&active).await;
            if directory
                .account_view(&live.url().unwrap_or_default())
                .await
                .is_some()
                && let Err(err) = directory.load(&live, None, true).await
            {
                eprintln!("智邦档案定时同步失败: {}", err.1);
            }
            for token in active {
                if let Err(err) = directory.load(&live, Some(&token), true).await
                    && err.0 != StatusCode::UNAUTHORIZED
                {
                    eprintln!("智邦档案会话刷新失败: {}", err.1);
                }
            }
        }
    });
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Kind {
    Customers,
    Products,
    Categories,
}

#[derive(Deserialize)]
pub(super) struct Search {
    kind: Kind,
    search: Option<String>,
    selected: Option<String>,
}

#[derive(Serialize)]
pub(super) struct Choice {
    id: String,
    label: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    detail: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    address: Option<String>,
}

pub(super) async fn search(
    identity: Identity,
    State(state): State<AppState>,
    Query(query): Query<Search>,
) -> Result<Json<Vec<Choice>>> {
    if let Some(id) = identity.customer() {
        let filter = search_text(query.search.as_deref())?;
        let choices = match query.kind {
            Kind::Products => super::products(
                identity,
                State(state),
                Query(super::Search {
                    customer_id: Some(id),
                    product_id: None,
                    search: Some(filter.into()),
                }),
            )
            .await?
            .0
            .into_iter()
            .map(|p| Choice {
                id: p.id.to_string(),
                label: p.name,
                detail: Some(format!("{} · {}", p.code, p.unit)),
                address: None,
            })
            .collect(),
            _ => {
                return Err(Error(
                    StatusCode::FORBIDDEN,
                    "当前账号无权查询该档案".into(),
                ));
            }
        };
        return Ok(Json(choices));
    }
    let filter = search_text(query.search.as_deref())?.to_lowercase();
    let directory = match &state.catalog {
        Catalog::Live(live) => {
            live.directory()
                .load(live, identity.token.as_deref(), false)
                .await?
        }
        Catalog::Demo => Arc::new(Snapshot {
            customers: state.catalog.customers(None, None, "").await?,
            products: state
                .catalog
                .products(None, 1, &[], "", super::catalog::CatalogRead::Cached)
                .await?
                .into_iter()
                .map(|product| ProductChoice {
                    id: product.id,
                    code: product.code,
                    name: product.name,
                    unit: product.unit,
                })
                .collect(),
        }),
        Catalog::Unconfigured => {
            return Err(Error(
                StatusCode::SERVICE_UNAVAILABLE,
                "尚未配置智邦档案来源".into(),
            ));
        }
    };
    let mut choices = Vec::new();
    let mut selected = None;
    let mut add = |id: String, label: &str, detail: Option<String>, address: Option<&str>| {
        let is_selected = query.selected.as_deref() == Some(&id);
        let matches = choices.len() < 50
            && filter.split_whitespace().all(|term| {
                id.contains(term)
                    || label.to_lowercase().contains(term)
                    || detail
                        .as_deref()
                        .is_some_and(|detail| detail.to_lowercase().contains(term))
            });
        if matches || is_selected {
            let choice = Choice {
                id,
                label: label.into(),
                detail,
                address: address.map(str::to_owned),
            };
            if matches {
                choices.push(choice);
            } else {
                selected = Some(choice);
            }
        }
    };
    match query.kind {
        Kind::Customers => {
            for customer in &directory.customers {
                let detail = [customer.code.as_deref(), customer.category.as_deref()]
                    .into_iter()
                    .flatten()
                    .collect::<Vec<_>>()
                    .join(" · ");
                add(
                    customer.id.to_string(),
                    &customer.name,
                    (!detail.is_empty()).then_some(detail),
                    Some(&customer.address),
                );
            }
        }
        Kind::Products => {
            for product in &directory.products {
                add(
                    product.id.to_string(),
                    &product.name,
                    Some(format!("{} · {}", product.code, product.unit)),
                    None,
                );
            }
        }
        Kind::Categories => {
            // The currently documented customer-list mapping exposes each assigned category.
            let categories: BTreeSet<_> = directory
                .customers
                .iter()
                .filter_map(|customer| customer.category.as_deref())
                .collect();
            for category in categories {
                add(category.into(), category, None, None);
            }
        }
    }
    choices.extend(selected);
    Ok(Json(choices))
}
