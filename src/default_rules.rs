use super::{Error, GiftRule, Identity, Result, local_time, rules};
use axum::{
    Json,
    extract::{Path, State},
};
use chrono::NaiveDate;
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, SqliteConnection, SqlitePool};
use std::collections::{HashMap, HashSet};

#[derive(Serialize, Deserialize, Eq, PartialEq)]
pub(super) struct Window {
    pub(super) enabled: bool,
    pub(super) starts_on: Option<NaiveDate>,
    pub(super) ends_on: Option<NaiveDate>,
}

impl Window {
    fn validate(&self) -> Result<()> {
        if matches!((self.starts_on,self.ends_on),(Some(start),Some(end)) if start>end) {
            return Err(Error::bad("生效日期不能晚于截止日期"));
        }
        Ok(())
    }

    fn active(&self, day: NaiveDate) -> bool {
        self.enabled
            && self.starts_on.is_none_or(|start| day >= start)
            && self.ends_on.is_none_or(|end| day <= end)
    }
}

#[derive(Serialize, Deserialize)]
pub(super) struct CategoryInput {
    pub(super) category: String,
    pub(super) rate_bps: i64,
    #[serde(flatten)]
    pub(super) window: Window,
}

#[derive(Serialize, FromRow)]
struct Category {
    category: String,
    rate_bps: i64,
    #[sqlx(flatten)]
    #[serde(flatten)]
    window: StoredWindow,
    updated_at: String,
}

#[derive(FromRow, Serialize)]
struct StoredWindow {
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
}

impl StoredWindow {
    fn active(&self, day: NaiveDate) -> Result<bool> {
        let parse = |value: Option<&str>| {
            value
                .map(|text| {
                    NaiveDate::parse_from_str(text, "%Y-%m-%d")
                        .map_err(|_| Error::bad("默认规则日期格式无效"))
                })
                .transpose()
        };
        Ok(Window {
            enabled: self.enabled,
            starts_on: parse(self.starts_on.as_deref())?,
            ends_on: parse(self.ends_on.as_deref())?,
        }
        .active(day))
    }
}

#[derive(Serialize, Deserialize)]
pub(super) struct ProductInput {
    #[serde(flatten)]
    pub(super) window: Window,
    pub(super) tiers: Vec<Tier>,
}

#[derive(Serialize, Deserialize)]
pub(super) struct Tier {
    pub(super) buy_quantity: i64,
    pub(super) gift_product_id: i64,
    pub(super) gift_quantity: i64,
    pub(super) label: String,
    pub(super) repeat: bool,
    pub(super) max_uses: Option<i64>,
}

#[derive(FromRow)]
struct StoredProduct {
    product_id: i64,
    #[sqlx(flatten)]
    window: StoredWindow,
    tiers_json: String,
    updated_at: String,
}

#[derive(Serialize)]
pub(super) struct ProductDefaults {
    product_id: i64,
    #[serde(flatten)]
    window: StoredWindow,
    tiers: Vec<Tier>,
    updated_at: String,
}

impl ProductDefaults {
    pub(super) fn select_gift(&self, day: NaiveDate, quantity: i64) -> Result<Option<GiftRule>> {
        if !self.window.active(day)? {
            return Ok(None);
        }
        Ok(self
            .tiers
            .iter()
            .filter(|tier| tier.buy_quantity <= quantity)
            .max_by_key(|tier| tier.buy_quantity)
            .map(|tier| GiftRule {
                label: tier.label.clone(),
                buy_product_id: self.product_id,
                buy_quantity: tier.buy_quantity,
                gift_product_id: tier.gift_product_id,
                gift_quantity: tier.gift_quantity,
                repeat: tier.repeat,
                max_uses: tier.max_uses,
            }))
    }
}

impl TryFrom<StoredProduct> for ProductDefaults {
    type Error = Error;
    fn try_from(row: StoredProduct) -> Result<Self> {
        Ok(Self {
            product_id: row.product_id,
            window: row.window,
            tiers: serde_json::from_str(&row.tiers_json)?,
            updated_at: row.updated_at,
        })
    }
}

pub(super) async fn category_rate(
    db: &mut SqliteConnection,
    key: Option<&str>,
    day: NaiveDate,
) -> Result<Option<i64>> {
    let Some(key) = key else { return Ok(None) };
    let row =
        sqlx::query_as::<_, Category>("SELECT * FROM customer_category_rebates WHERE category=?")
            .bind(key)
            .fetch_optional(db)
            .await?;
    match row {
        Some(category) if category.window.active(day)? => Ok(Some(category.rate_bps)),
        _ => Ok(None),
    }
}

pub(super) async fn products(
    db: &mut SqliteConnection,
    ids: Vec<i64>,
) -> Result<HashMap<i64, ProductDefaults>> {
    let mut query =
        sqlx::QueryBuilder::new("SELECT * FROM product_gift_defaults WHERE product_id IN (");
    let mut separated = query.separated(",");
    for id in ids {
        separated.push_bind(id);
    }
    separated.push_unseparated(")");
    let rows = query
        .build_query_as::<StoredProduct>()
        .fetch_all(db)
        .await?;
    rows.into_iter()
        .map(|row| {
            let id = row.product_id;
            Ok((id, row.try_into()?))
        })
        .collect()
}

pub(super) async fn save_category(
    user: Identity,
    State(db): State<SqlitePool>,
    Json(input): Json<CategoryInput>,
) -> Result<axum::http::StatusCode> {
    rules::require_admin(user)?;
    upsert_category(&mut *db.acquire().await?, input).await?;
    Ok(axum::http::StatusCode::NO_CONTENT)
}

pub(super) async fn upsert_category(db: &mut SqliteConnection, input: CategoryInput) -> Result<()> {
    let key = input.category.trim();
    if key.is_empty()
        || key.chars().count() > 120
        || key.chars().any(char::is_control)
        || !(0..=10_000).contains(&input.rate_bps)
    {
        return Err(Error::bad("请输入有效的客户类别标识和返利比例"));
    }
    input.window.validate()?;
    sqlx::query(
        "INSERT INTO customer_category_rebates VALUES (?,?,?,?,?,?)
         ON CONFLICT(category) DO UPDATE SET rate_bps=excluded.rate_bps,enabled=excluded.enabled,
         starts_on=excluded.starts_on,ends_on=excluded.ends_on,updated_at=excluded.updated_at",
    )
    .bind(key)
    .bind(input.rate_bps)
    .bind(input.window.enabled)
    .bind(input.window.starts_on.map(|d| d.to_string()))
    .bind(input.window.ends_on.map(|d| d.to_string()))
    .bind(local_time().to_rfc3339())
    .execute(db)
    .await?;
    Ok(())
}

pub(super) async fn save_product(
    user: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<i64>,
    Json(input): Json<ProductInput>,
) -> Result<axum::http::StatusCode> {
    rules::require_admin(user)?;
    upsert_product(&mut *db.acquire().await?, id, input).await?;
    Ok(axum::http::StatusCode::NO_CONTENT)
}

pub(super) async fn upsert_product(
    db: &mut SqliteConnection,
    id: i64,
    mut input: ProductInput,
) -> Result<()> {
    if !rules::valid_id(id)
        || input.tiers.len() > 25
        || (input.window.enabled && input.tiers.is_empty())
    {
        return Err(Error::bad("请输入有效商品 ID；启用时需设置 1 至 25 个档位"));
    }
    input.window.validate()?;
    let mut quantities = HashSet::new();
    for tier in &mut input.tiers {
        tier.label = tier.label.trim().to_owned();
        if !rules::valid_id(tier.gift_product_id)
            || !(1..=100_000).contains(&tier.buy_quantity)
            || !(1..=100_000).contains(&tier.gift_quantity)
            || tier
                .max_uses
                .is_some_and(|cap| !(1..=100_000).contains(&cap))
            || (!tier.repeat && tier.max_uses.is_some())
            || !(1..=120).contains(&tier.label.chars().count())
            || !quantities.insert(tier.buy_quantity)
        {
            return Err(Error::bad(
                "档位数量、赠品、名称或上限无效，买入门槛不能重复",
            ));
        }
    }
    input.tiers.sort_by_key(|tier| tier.buy_quantity);
    sqlx::query(
        "INSERT INTO product_gift_defaults VALUES (?,?,?,?,?,?)
        ON CONFLICT(product_id) DO UPDATE SET enabled=excluded.enabled,starts_on=excluded.starts_on,
        ends_on=excluded.ends_on,tiers_json=excluded.tiers_json,updated_at=excluded.updated_at",
    )
    .bind(id)
    .bind(input.window.enabled)
    .bind(input.window.starts_on.map(|d| d.to_string()))
    .bind(input.window.ends_on.map(|d| d.to_string()))
    .bind(serde_json::to_string(&input.tiers)?)
    .bind(local_time().to_rfc3339())
    .execute(db)
    .await?;
    Ok(())
}

pub(super) async fn remove_product(
    user: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<i64>,
) -> Result<axum::http::StatusCode> {
    rules::require_admin(user)?;
    if !rules::valid_id(id) {
        return Err(Error::bad("请输入有效商品 ID"));
    }
    sqlx::query("DELETE FROM product_gift_defaults WHERE product_id=?")
        .bind(id)
        .execute(&db)
        .await?;
    Ok(axum::http::StatusCode::NO_CONTENT)
}

pub(super) async fn list(
    user: Identity,
    State(db): State<SqlitePool>,
) -> Result<Json<serde_json::Value>> {
    rules::require_admin(user)?;
    let categories =
        sqlx::query_as::<_, Category>("SELECT * FROM customer_category_rebates ORDER BY category")
            .fetch_all(&db)
            .await?;
    let products = sqlx::query_as::<_, StoredProduct>(
        "SELECT * FROM product_gift_defaults ORDER BY product_id",
    )
    .fetch_all(&db)
    .await?
    .into_iter()
    .map(ProductDefaults::try_from)
    .collect::<Result<Vec<_>>>()?;
    Ok(Json(
        serde_json::json!({"categories":categories,"products":products}),
    ))
}
