use super::catalog::{Catalog, CatalogRead};
use super::{AppState, Error, Identity, Result, rules};
use axum::{
    Json,
    extract::{Path, Query, State},
    http::StatusCode,
};
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, SqliteConnection, SqlitePool};
use std::collections::{BTreeMap, BTreeSet, HashMap};

/// 客户商品运费规则（数据库行）。
#[derive(Serialize, FromRow)]
pub(super) struct Rate {
    customer_id: i64,
    product_id: i64,
    unit_cents: i64,
}

/// 对外展示的规则：附智邦客户/商品名称，解析失败只留 null，不影响列表。
#[derive(Serialize)]
pub(super) struct RateView {
    customer_id: i64,
    product_id: i64,
    unit_cents: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    customer_name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    product_name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    product_code: Option<String>,
}

#[derive(Deserialize)]
pub(super) struct Filter {
    customer_id: Option<i64>,
    product_id: Option<i64>,
    offset: Option<i64>,
}

#[derive(Deserialize)]
pub(super) struct RateInput {
    unit_cents: i64,
}

#[derive(Serialize)]
pub(super) struct RatePage {
    rates: Vec<RateView>,
    previous_offset: Option<i64>,
    next_offset: Option<i64>,
}

/// 手填运费留痕（数据库行）。
#[derive(FromRow)]
pub(super) struct ManualRow {
    id: i64,
    order_id: String,
    order_number: String,
    customer_id: i64,
    product_id: i64,
    unit_cents: i64,
    quantity: i64,
    created_at: String,
    created_by: Option<String>,
}

#[derive(Deserialize)]
pub(super) struct ManualFilter {
    customer_id: Option<i64>,
    product_id: Option<i64>,
    offset: Option<i64>,
}

impl ManualFilter {
    /// 从查询串解析筛选条件；非法值给中文错误，不要落到 axum 的英文 400。
    pub(super) fn from_query(params: &HashMap<String, String>) -> Result<Self> {
        fn number(name: &str, raw: Option<&String>) -> Result<Option<i64>> {
            match raw
                .map(|value| value.trim())
                .filter(|value| !value.is_empty())
            {
                None => Ok(None),
                Some(value) => value
                    .parse::<i64>()
                    .map(Some)
                    .map_err(|_| Error::bad(format!("{name}须为整数").as_str())),
            }
        }
        Ok(Self {
            customer_id: number("customer_id", params.get("customer_id"))?,
            product_id: number("product_id", params.get("product_id"))?,
            offset: number("offset", params.get("offset"))?,
        })
    }
}

#[derive(Serialize)]
pub(super) struct ManualEntry {
    id: i64,
    order_id: String,
    order_number: String,
    customer_id: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    customer_name: Option<String>,
    product_id: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    product_name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    product_code: Option<String>,
    unit_cents: i64,
    quantity: i64,
    created_at: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    created_by: Option<String>,
}

#[derive(Serialize)]
pub(super) struct ManualPage {
    entries: Vec<ManualEntry>,
    previous_offset: Option<i64>,
    next_offset: Option<i64>,
}

const PAGE_SIZE: i64 = 50;

#[derive(Clone, Default)]
struct Names {
    customer_name: Option<String>,
    product_name: Option<String>,
    product_code: Option<String>,
}

/// 名称解析：先按客户去重，再按客户分组批量取商品，单请求内复用结果。
///
/// 智邦档案查询失败（客户或商品不存在、网关超时）只让对应名称留空，
/// 不让一页运费清单整体失败；商品按客户分组一次取回，避免逐行 N+1。
async fn resolve_names(
    catalog: &Catalog,
    pairs: impl IntoIterator<Item = (i64, i64)>,
) -> HashMap<(i64, i64), Names> {
    let mut wanted: BTreeMap<i64, BTreeSet<i64>> = BTreeMap::new();
    for (customer_id, product_id) in pairs {
        wanted.entry(customer_id).or_default().insert(product_id);
    }
    let mut names = HashMap::new();
    for (customer_id, product_ids) in wanted {
        let customer_name = catalog
            .customers(Some(customer_id), "")
            .await
            .ok()
            .and_then(|rows| rows.into_iter().next())
            .map(|customer| customer.name);
        let ids = product_ids.iter().copied().collect::<Vec<_>>();
        let mut products = catalog
            .products(customer_id, &ids, "", CatalogRead::Cached)
            .await
            .map(|rows| {
                rows.into_iter()
                    .map(|product| (product.id, (product.name, product.code)))
                    .collect::<HashMap<_, _>>()
            })
            .unwrap_or_default();
        for product_id in product_ids {
            let product = products.remove(&product_id);
            names.insert(
                (customer_id, product_id),
                Names {
                    customer_name: customer_name.clone(),
                    product_name: product.as_ref().map(|(name, _)| name.clone()),
                    product_code: product.map(|(_, code)| code),
                },
            );
        }
    }
    names
}

fn rate_view(rate: Rate, names: Option<&Names>) -> RateView {
    RateView {
        customer_id: rate.customer_id,
        product_id: rate.product_id,
        unit_cents: rate.unit_cents,
        customer_name: names.and_then(|names| names.customer_name.clone()),
        product_name: names.and_then(|names| names.product_name.clone()),
        product_code: names.and_then(|names| names.product_code.clone()),
    }
}

pub(super) async fn for_customer(
    conn: &mut SqliteConnection,
    customer_id: i64,
) -> Result<HashMap<i64, i64>> {
    let rates = sqlx::query_as::<_, (i64, i64)>(
        "SELECT product_id,unit_cents FROM customer_product_freight WHERE customer_id=?",
    )
    .bind(customer_id)
    .fetch_all(conn)
    .await?;
    Ok(rates.into_iter().collect())
}

/// 订单提交成功时写入手填运费留痕：调用方在订单事务内调用，失败随事务一起回滚。
pub(super) async fn record_manual_entries(
    conn: &mut SqliteConnection,
    order_id: &str,
    order_number: &str,
    customer_id: i64,
    entries: &[(i64, i64, i64)],
    created_by: Option<&str>,
    created_at: &str,
) -> Result<()> {
    for (product_id, unit_cents, quantity) in entries {
        sqlx::query(
            "INSERT INTO freight_manual_entries
             (order_id,order_number,customer_id,product_id,unit_cents,quantity,created_at,created_by)
             VALUES(?,?,?,?,?,?,?,?)",
        )
        .bind(order_id)
        .bind(order_number)
        .bind(customer_id)
        .bind(product_id)
        .bind(unit_cents)
        .bind(quantity)
        .bind(created_at)
        .bind(created_by)
        .execute(&mut *conn)
        .await?;
    }
    Ok(())
}

pub(super) async fn list(
    user: Identity,
    State(state): State<AppState>,
    Query(filter): Query<Filter>,
) -> Result<Json<RatePage>> {
    rules::require_admin(user)?;
    let offset = filter.offset.unwrap_or(0);
    if !(0..=i64::MAX - PAGE_SIZE).contains(&offset) {
        return Err(Error::bad("运费规则分页参数无效"));
    }
    let mut rates = sqlx::query_as::<_, Rate>(
        "SELECT customer_id,product_id,unit_cents FROM customer_product_freight
         WHERE (?1 IS NULL OR customer_id=?1) AND (?2 IS NULL OR product_id=?2)
         ORDER BY customer_id,product_id LIMIT ?3 OFFSET ?4",
    )
    .bind(filter.customer_id)
    .bind(filter.product_id)
    .bind(PAGE_SIZE + 1)
    .bind(offset)
    .fetch_all(&state.db)
    .await?;
    let next_offset = (rates.len() > PAGE_SIZE as usize).then_some(offset + PAGE_SIZE);
    let previous_offset = (offset > 0).then_some((offset - PAGE_SIZE).max(0));
    rates.truncate(PAGE_SIZE as usize);
    let names = resolve_names(
        &state.catalog,
        rates.iter().map(|rate| (rate.customer_id, rate.product_id)),
    )
    .await;
    let rates = rates
        .into_iter()
        .map(|rate| {
            let names = names.get(&(rate.customer_id, rate.product_id));
            rate_view(rate, names)
        })
        .collect();
    Ok(Json(RatePage {
        rates,
        previous_offset,
        next_offset,
    }))
}

pub(super) async fn save(
    user: Identity,
    State(state): State<AppState>,
    Path((customer_id, product_id)): Path<(i64, i64)>,
    Json(input): Json<RateInput>,
) -> Result<Json<RateView>> {
    rules::require_admin(user)?;
    if !rules::valid_id(customer_id) || !rules::valid_id(product_id) {
        return Err(Error::bad("请选择有效的智邦客户和商品"));
    }
    if !(0..=1_000_000).contains(&input.unit_cents) {
        return Err(Error::bad("每单位运费须为 0 至 10000 元"));
    }
    let row = sqlx::query_as::<_, Rate>(
        "INSERT INTO customer_product_freight(customer_id, product_id, unit_cents) VALUES (?,?,?)
         ON CONFLICT(customer_id,product_id) DO UPDATE SET unit_cents=excluded.unit_cents
         RETURNING customer_id,product_id,unit_cents",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(input.unit_cents)
    .fetch_one(&state.db)
    .await?;
    let names = resolve_names(&state.catalog, [(customer_id, product_id)]).await;
    Ok(Json(rate_view(row, names.get(&(customer_id, product_id)))))
}

pub(super) async fn remove(
    user: Identity,
    State(db): State<SqlitePool>,
    Path((customer_id, product_id)): Path<(i64, i64)>,
) -> Result<StatusCode> {
    rules::require_admin(user)?;
    sqlx::query("DELETE FROM customer_product_freight WHERE customer_id=? AND product_id=?")
        .bind(customer_id)
        .bind(product_id)
        .execute(&db)
        .await?;
    Ok(StatusCode::NO_CONTENT)
}

/// 手填运费清单：按提交时间倒序分页，附客户/商品名称。
pub(super) async fn list_manual(
    user: Identity,
    State(state): State<AppState>,
    Query(params): Query<HashMap<String, String>>,
) -> Result<Json<ManualPage>> {
    rules::require_admin(user)?;
    let filter = ManualFilter::from_query(&params)?;
    let offset = filter.offset.unwrap_or(0);
    if !(0..=i64::MAX - PAGE_SIZE).contains(&offset) {
        return Err(Error::bad("手填运费分页参数无效"));
    }
    let mut rows = sqlx::query_as::<_, ManualRow>(
        "SELECT id,order_id,order_number,customer_id,product_id,unit_cents,quantity,
                created_at,created_by
         FROM freight_manual_entries
         WHERE (?1 IS NULL OR customer_id=?1) AND (?2 IS NULL OR product_id=?2)
         ORDER BY created_at DESC, id DESC LIMIT ?3 OFFSET ?4",
    )
    .bind(filter.customer_id)
    .bind(filter.product_id)
    .bind(PAGE_SIZE + 1)
    .bind(offset)
    .fetch_all(&state.db)
    .await?;
    let next_offset = (rows.len() > PAGE_SIZE as usize).then_some(offset + PAGE_SIZE);
    let previous_offset = (offset > 0).then_some((offset - PAGE_SIZE).max(0));
    rows.truncate(PAGE_SIZE as usize);
    let names = resolve_names(
        &state.catalog,
        rows.iter().map(|row| (row.customer_id, row.product_id)),
    )
    .await;
    let entries = rows
        .into_iter()
        .map(|row| {
            let names = names.get(&(row.customer_id, row.product_id));
            ManualEntry {
                id: row.id,
                order_id: row.order_id,
                order_number: row.order_number,
                customer_id: row.customer_id,
                customer_name: names.and_then(|names| names.customer_name.clone()),
                product_id: row.product_id,
                product_name: names.and_then(|names| names.product_name.clone()),
                product_code: names.and_then(|names| names.product_code.clone()),
                unit_cents: row.unit_cents,
                quantity: row.quantity,
                created_at: row.created_at,
                created_by: row.created_by,
            }
        })
        .collect();
    Ok(Json(ManualPage {
        entries,
        previous_offset,
        next_offset,
    }))
}

/// 把手填记录采纳为正式规则（同客户同商品 upsert），返回生效后的规则。
/// 手填记录 id 一律按「找不到」处理：非数字、溢出、零和负数都返回同一条中文 404，
/// 不把 axum 的英文路径解析错误或数据库类型错误暴露给前端。
fn manual_entry_id(raw: &str) -> Result<i64> {
    raw.parse::<i64>()
        .ok()
        .filter(|id| *id > 0)
        .ok_or_else(|| Error::missing("手填运费记录不存在"))
}

pub(super) async fn adopt(
    user: Identity,
    State(state): State<AppState>,
    Path(raw): Path<String>,
) -> Result<Json<RateView>> {
    rules::require_admin(user)?;
    let id = manual_entry_id(&raw)?;
    let (customer_id, product_id, unit_cents) = sqlx::query_as::<_, (i64, i64, i64)>(
        "SELECT customer_id,product_id,unit_cents FROM freight_manual_entries WHERE id=?",
    )
    .bind(id)
    .fetch_optional(&state.db)
    .await?
    .ok_or_else(|| Error::missing("手填运费记录不存在"))?;
    let rate = sqlx::query_as::<_, Rate>(
        "INSERT INTO customer_product_freight(customer_id, product_id, unit_cents) VALUES (?,?,?)
         ON CONFLICT(customer_id,product_id) DO UPDATE SET unit_cents=excluded.unit_cents
         RETURNING customer_id,product_id,unit_cents",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(unit_cents)
    .fetch_one(&state.db)
    .await?;
    let names = resolve_names(&state.catalog, [(customer_id, product_id)]).await;
    Ok(Json(rate_view(rate, names.get(&(customer_id, product_id)))))
}
