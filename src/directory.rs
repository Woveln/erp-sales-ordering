use super::{
    AppState, Catalog, Customer, Error, Identity, Result, catalog::LiveCatalog, search_text,
};
use axum::{
    Json,
    extract::{Query, State},
    http::StatusCode,
};
use serde::{Deserialize, Serialize};
use std::{collections::BTreeSet, sync::Arc, time::Duration};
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

struct Cached {
    at: std::time::Instant,
    snapshot: Arc<Snapshot>,
}

#[derive(Default)]
struct Entry {
    cached: RwLock<Option<Cached>>,
    refresh: Mutex<()>,
}

/// 智邦档案快照缓存：档案读请求固定以 gateway 身份（空会话）发起，快照只是
/// 检索下拉用的本地缓存，过期后按需重建。
pub(super) struct Directory {
    ttl: Duration,
    entry: Arc<Entry>,
}

impl Default for Directory {
    fn default() -> Self {
        Self {
            ttl: Duration::from_secs(300),
            entry: Arc::default(),
        }
    }
}

impl Directory {
    pub(super) fn interval(&self) -> Duration {
        self.ttl
    }

    pub(super) async fn clear_snapshots(&self) {
        *self.entry.cached.write().await = None;
    }

    pub(super) async fn load(&self, live: &LiveCatalog) -> Result<Arc<Snapshot>> {
        if let Some(snapshot) = self.cached().await {
            return Ok(snapshot);
        }
        let _guard = self.entry.refresh.lock().await;
        if let Some(snapshot) = self.cached().await {
            return Ok(snapshot);
        }
        let snapshot = Arc::new(
            live.download_directory(super::catalog::GATEWAY_SESSION)
                .await?,
        );
        *self.entry.cached.write().await = Some(Cached {
            at: std::time::Instant::now(),
            snapshot: snapshot.clone(),
        });
        Ok(snapshot)
    }

    async fn cached(&self) -> Option<Arc<Snapshot>> {
        self.entry
            .cached
            .read()
            .await
            .as_ref()
            .filter(|cached| cached.at.elapsed() < self.ttl)
            .map(|cached| cached.snapshot.clone())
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
        Catalog::Live(live) => live.directory().load(live).await?,
        Catalog::Demo => Arc::new(Snapshot {
            customers: state.catalog.customers(None, "").await?,
            products: state
                .catalog
                .products(1, &[], "", super::catalog::CatalogRead::Cached)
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
