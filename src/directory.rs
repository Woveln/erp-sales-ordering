use super::{
    AppState, Catalog, Customer, Error, Identity, Result, catalog::LiveCatalog, search_text,
};
use axum::{
    Json,
    extract::{Query, State},
    http::StatusCode,
};
use serde::{Deserialize, Serialize};
use std::{
    collections::BTreeSet,
    future::Future,
    sync::{
        Arc, Mutex as StdMutex,
        atomic::{AtomicU64, Ordering},
    },
    time::{Duration, Instant},
};
use tokio::sync::{Mutex, OwnedMutexGuard, RwLock, watch};

const DEFAULT_TTL_SECS: u64 = 300;
const DEFAULT_REBUILD_TIMEOUT_SECS: u64 = 60;
const DEFAULT_REFRESH_BACKOFF_SECS: u64 = 30;
const REBUILD_TIMEOUT_ENV: &str = "SALES_CATALOG_REBUILD_TIMEOUT_SECS";
const REFRESH_BACKOFF_ENV: &str = "SALES_CATALOG_REFRESH_BACKOFF_SECS";

/// 冷启动重建结果通过 watch 交给请求；错误转成可克隆的文本，避免请求取消
/// 连带取消真正在跑的重建任务。
type RebuildResult = std::result::Result<Arc<Snapshot>, (StatusCode, String)>;

#[derive(Default)]
pub(super) struct ProductChoice {
    pub id: i64,
    pub code: String,
    pub name: String,
    pub unit: String,
    pub default_unit_id: Option<i64>,
    pub units: std::collections::BTreeMap<i64, String>,
    pub gift_units: Option<std::collections::BTreeMap<i64, String>>,
}

impl From<super::Product> for ProductChoice {
    fn from(product: super::Product) -> Self {
        let default_unit_id = (product.unit_id > 0).then_some(product.unit_id);
        let gift_units: std::collections::BTreeMap<_, _> = product
            .units
            .into_iter()
            .filter(|unit| unit.unit_id > 0)
            .map(|unit| (unit.unit_id, unit.name))
            .collect();
        let mut units = gift_units.clone();
        if let Some(unit_id) = default_unit_id
            && !product.unit.trim().is_empty()
        {
            units.entry(unit_id).or_insert_with(|| product.unit.clone());
        }
        Self {
            id: product.id,
            code: product.code,
            name: product.name,
            unit: product.unit,
            default_unit_id,
            units,
            gift_units: Some(gift_units),
        }
    }
}

pub(super) struct Snapshot {
    pub customers: Vec<Customer>,
    pub products: Vec<ProductChoice>,
}

struct Cached {
    at: std::time::Instant,
    snapshot: Arc<Snapshot>,
}

#[derive(Default)]
struct Entry {
    cached: RwLock<Option<Cached>>,
    refresh: Arc<Mutex<()>>,
    /// 切换智邦地址会清空快照；后台刷新完成时据此丢弃旧地址的结果。
    generation: AtomicU64,
    /// 后台刷新失败的时间，用于退避，避免上游故障时每个过期请求都整拉。
    last_failure: StdMutex<Option<Instant>>,
}

/// 智邦档案快照缓存：档案读请求固定以 gateway 身份（空会话）发起，快照只是
/// 检索下拉用的本地缓存。过期后先返回旧快照，再由后台单飞刷新；冷启动
/// （完全没有快照）把重建放到独立后台任务，请求只等待有限时间，客户端断开
/// 不会取消整拉，重试也不会从第一页重新开始。
pub(super) struct Directory {
    ttl_secs: AtomicU64,
    rebuild_timeout_secs: AtomicU64,
    refresh_backoff_secs: AtomicU64,
    entry: Arc<Entry>,
}

fn env_secs(name: &str, default: u64) -> u64 {
    std::env::var(name).map_or(default, |raw| {
        raw.trim()
            .parse::<u64>()
            .ok()
            .filter(|secs| *secs > 0)
            .unwrap_or_else(|| {
                eprintln!("警告：{name} 须为正整数秒，使用默认 {default} 秒");
                default
            })
    })
}

impl Default for Directory {
    fn default() -> Self {
        Self {
            ttl_secs: AtomicU64::new(DEFAULT_TTL_SECS),
            rebuild_timeout_secs: AtomicU64::new(env_secs(
                REBUILD_TIMEOUT_ENV,
                DEFAULT_REBUILD_TIMEOUT_SECS,
            )),
            refresh_backoff_secs: AtomicU64::new(env_secs(
                REFRESH_BACKOFF_ENV,
                DEFAULT_REFRESH_BACKOFF_SECS,
            )),
            entry: Arc::default(),
        }
    }
}

impl Directory {
    pub(super) fn interval(&self) -> Duration {
        Duration::from_secs(self.ttl_secs.load(Ordering::Relaxed))
    }

    fn rebuild_timeout(&self) -> Duration {
        Duration::from_secs(self.rebuild_timeout_secs.load(Ordering::Relaxed))
    }

    fn refresh_backoff(&self) -> Duration {
        Duration::from_secs(self.refresh_backoff_secs.load(Ordering::Relaxed))
    }

    #[cfg(test)]
    pub(super) fn set_ttl_secs(&self, seconds: u64) {
        self.ttl_secs.store(seconds, Ordering::Relaxed);
    }

    #[cfg(test)]
    pub(super) fn set_rebuild_timeout_secs(&self, seconds: u64) {
        self.rebuild_timeout_secs.store(seconds, Ordering::Relaxed);
    }

    #[cfg(test)]
    pub(super) fn set_refresh_backoff_secs(&self, seconds: u64) {
        self.refresh_backoff_secs.store(seconds, Ordering::Relaxed);
    }

    pub(super) async fn clear_snapshots(&self) {
        self.entry.generation.fetch_add(1, Ordering::SeqCst);
        *self.entry.cached.write().await = None;
    }

    pub(super) async fn load_for_import(&self, live: &LiveCatalog) -> Result<Arc<Snapshot>> {
        let generation = self.entry.generation.load(Ordering::SeqCst);
        let snapshot = with_rebuild_deadline(self.rebuild_timeout(), async {
            let _guard = self.entry.refresh.lock().await;
            live.download_directory(super::catalog::GATEWAY_SESSION)
                .await
        })
        .await?;
        if self.entry.generation.load(Ordering::SeqCst) != generation {
            return Err(Error(
                StatusCode::SERVICE_UNAVAILABLE,
                "智邦连接已变更，请重新预检".into(),
            ));
        }
        Ok(Arc::new(snapshot))
    }

    pub(super) async fn load(&self, live: Arc<LiveCatalog>) -> Result<Arc<Snapshot>> {
        if let Some((snapshot, fresh)) = self.cached().await {
            if !fresh {
                self.refresh_in_background(Arc::clone(&live));
            }
            return Ok(snapshot);
        }

        // 冷启动只允许一个请求真正重建；其余请求立即返回可读的加载中错误，
        // 避免并发请求在刷新锁上排队等满整个重建时限。
        let guard = self.entry.refresh.clone().try_lock_owned().map_err(|_| {
            Error(
                StatusCode::SERVICE_UNAVAILABLE,
                "智邦档案正在加载，请稍后重试".into(),
            )
        })?;
        if let Some((snapshot, fresh)) = self.cached().await {
            if fresh {
                return Ok(snapshot);
            }
            self.spawn_refresh(live, guard);
            return Ok(snapshot);
        }

        // 冷启动重建放到独立任务里，请求只通过 watch 等待结果。这样浏览器
        // abort 或连接断开不会取消下载；同一时间仍只有一个重建任务。
        let entry = Arc::clone(&self.entry);
        let generation = entry.generation.load(Ordering::SeqCst);
        let timeout = self.rebuild_timeout();
        let (sender, mut receiver) = watch::channel(None::<RebuildResult>);
        tokio::spawn(async move {
            let _guard = guard;
            let result = match with_rebuild_deadline(
                timeout,
                live.download_directory(super::catalog::GATEWAY_SESSION),
            )
            .await
            {
                Ok(snapshot) => {
                    let snapshot = Arc::new(snapshot);
                    let mut cached = entry.cached.write().await;
                    if entry.generation.load(Ordering::SeqCst) == generation {
                        *cached = Some(Cached {
                            at: Instant::now(),
                            snapshot: Arc::clone(&snapshot),
                        });
                    }
                    drop(cached);
                    let mut last_failure = match entry.last_failure.lock() {
                        Ok(last_failure) => last_failure,
                        Err(poisoned) => poisoned.into_inner(),
                    };
                    *last_failure = None;
                    Ok(snapshot)
                }
                Err(error) => Err((error.0, error.1.message)),
            };
            let _ = sender.send(Some(result));
        });
        wait_for_rebuild(&mut receiver, timeout).await
    }

    fn refresh_in_background(&self, live: Arc<LiveCatalog>) {
        if self.in_refresh_backoff() {
            return;
        }
        let Ok(guard) = self.entry.refresh.clone().try_lock_owned() else {
            return;
        };
        self.spawn_refresh(live, guard);
    }

    fn in_refresh_backoff(&self) -> bool {
        let last_failure = match self.entry.last_failure.lock() {
            Ok(last_failure) => last_failure,
            Err(poisoned) => poisoned.into_inner(),
        };
        last_failure.is_some_and(|at| at.elapsed() < self.refresh_backoff())
    }

    fn spawn_refresh(&self, live: Arc<LiveCatalog>, guard: OwnedMutexGuard<()>) {
        let entry = Arc::clone(&self.entry);
        let generation = entry.generation.load(Ordering::SeqCst);
        let ttl = self.interval();
        let timeout = self.rebuild_timeout();
        let backoff = self.refresh_backoff();
        tokio::spawn(async move {
            let _guard = guard;
            let still_stale = entry
                .cached
                .read()
                .await
                .as_ref()
                .is_none_or(|cached| cached.at.elapsed() >= ttl);
            if !still_stale {
                return;
            }
            // 拿锁期间可能已有一次失败，重新确认退避窗口。
            let backing_off = {
                let last_failure = match entry.last_failure.lock() {
                    Ok(last_failure) => last_failure,
                    Err(poisoned) => poisoned.into_inner(),
                };
                last_failure.is_some_and(|at| at.elapsed() < backoff)
            };
            if backing_off {
                return;
            }
            match with_rebuild_deadline(
                timeout,
                live.download_directory(super::catalog::GATEWAY_SESSION),
            )
            .await
            {
                Ok(snapshot) => {
                    let mut cached = entry.cached.write().await;
                    if entry.generation.load(Ordering::SeqCst) == generation {
                        *cached = Some(Cached {
                            at: Instant::now(),
                            snapshot: Arc::new(snapshot),
                        });
                    }
                    drop(cached);
                    let mut last_failure = match entry.last_failure.lock() {
                        Ok(last_failure) => last_failure,
                        Err(poisoned) => poisoned.into_inner(),
                    };
                    *last_failure = None;
                }
                Err(error) => {
                    let mut last_failure = match entry.last_failure.lock() {
                        Ok(last_failure) => last_failure,
                        Err(poisoned) => poisoned.into_inner(),
                    };
                    *last_failure = Some(Instant::now());
                    eprintln!(
                        "警告：智邦档案后台刷新失败，继续使用旧快照：{}；{} 秒内不再重试",
                        error.1.message,
                        backoff.as_secs()
                    );
                }
            }
        });
    }

    async fn cached(&self) -> Option<(Arc<Snapshot>, bool)> {
        let cached = self.entry.cached.read().await;
        cached.as_ref().map(|cached| {
            (
                cached.snapshot.clone(),
                cached.at.elapsed() < self.interval(),
            )
        })
    }
}

async fn wait_for_rebuild(
    receiver: &mut watch::Receiver<Option<RebuildResult>>,
    rebuild_timeout: Duration,
) -> Result<Arc<Snapshot>> {
    let wait = async {
        loop {
            if let Some(result) = receiver.borrow_and_update().clone() {
                return result.map_err(|(status, message)| Error(status, message.into()));
            }
            if receiver.changed().await.is_err() {
                return Err(Error(
                    StatusCode::SERVICE_UNAVAILABLE,
                    "智邦档案加载失败，请稍后重试".into(),
                ));
            }
        }
    };
    tokio::time::timeout(rebuild_timeout + Duration::from_secs(1), wait)
        .await
        .map_err(|_| {
            Error(
                StatusCode::SERVICE_UNAVAILABLE,
                "智邦档案正在加载，请稍后重试".into(),
            )
        })?
}

async fn with_rebuild_deadline<T>(
    timeout: Duration,
    rebuild: impl Future<Output = Result<T>>,
) -> Result<T> {
    match tokio::time::timeout(timeout, rebuild).await {
        Ok(result) => result,
        Err(_) => Err(Error(
            StatusCode::SERVICE_UNAVAILABLE,
            format!("智邦档案加载超时（{} 秒），请稍后重试", timeout.as_secs()).into(),
        )),
    }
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
        Catalog::Live(live) => live.directory().load(Arc::clone(live)).await?,
        Catalog::Demo => Arc::new(Snapshot {
            customers: state.catalog.customers(None, "").await?,
            products: state
                .catalog
                .products(1, &[], "", super::catalog::CatalogRead::Cached)
                .await?
                .into_iter()
                .map(ProductChoice::from)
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

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn cold_start_rebuild_timeout_returns_readable_service_unavailable() {
        let error = with_rebuild_deadline::<()>(Duration::from_millis(10), std::future::pending())
            .await
            .expect_err("冷启动重建超时必须返回错误");
        assert_eq!(error.0, StatusCode::SERVICE_UNAVAILABLE);
        assert!(error.1.message.contains("超时"), "{}", error.1.message);
    }
}
