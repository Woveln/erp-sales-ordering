pub(super) use super::rebate_gift_rules::{StrictJson, Tier};
use super::{Error, Identity, Result, rebate_gift_rules, rules};
use axum::{
    Json,
    extract::{Path, State},
};
use chrono::NaiveDate;
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, SqliteConnection, SqlitePool};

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

#[derive(Serialize, Deserialize)]
pub(super) struct ProductInput {
    #[serde(flatten)]
    pub(super) window: Window,
    pub(super) tiers: Vec<Tier>,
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
    #[cfg(test)]
    pub(super) fn select_gift(
        &self,
        day: NaiveDate,
        quantity: i64,
        unit_id: i64,
    ) -> Result<Option<super::rebate_gift_rules::GiftHit>> {
        let day = day.to_string();
        if !self.window.enabled
            || self
                .window
                .starts_on
                .as_deref()
                .is_some_and(|start| day.as_str() < start)
            || self
                .window
                .ends_on
                .as_deref()
                .is_some_and(|end| day.as_str() > end)
        {
            return Ok(None);
        }
        Ok(self
            .tiers
            .iter()
            .filter(|tier| {
                tier.buy_unit_id.is_none_or(|buy_unit| buy_unit == unit_id)
                    && tier.buy_quantity <= quantity
            })
            .max_by_key(|tier| (tier.buy_quantity, tier.buy_unit_id.is_some()))
            .map(|tier| super::rebate_gift_rules::GiftHit {
                // 测试助手直接按档位命中，没有 gift_rules_v2 行 ID。
                rule_id: 0,
                label: tier.label.clone(),
                buy_quantity: tier.buy_quantity,
                gift_product_id: tier.gift_product_id,
                gift_quantity: tier.gift_quantity,
                repeat: tier.repeat,
                max_uses: tier.max_uses,
                gift_unit_id: tier.gift_unit_id,
                split: tier.split.clone(),
                source: rebate_gift_rules::SOURCE_GIFT_ALL.into(),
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

#[cfg(test)]
pub(super) async fn products(
    db: &mut SqliteConnection,
    ids: Vec<i64>,
) -> Result<std::collections::HashMap<i64, ProductDefaults>> {
    if ids.is_empty() {
        return Ok(Default::default());
    }
    let mut query = sqlx::QueryBuilder::new(
        "SELECT product_id,enabled,starts_on,ends_on,tiers_json,updated_at FROM gift_rules_v2
         WHERE scope='all' AND product_id IN (",
    );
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
    rules::require_admin(user.clone())?;
    upsert_category(&mut *db.acquire().await?, &user.username, input).await?;
    Ok(axum::http::StatusCode::NO_CONTENT)
}

pub(super) async fn upsert_category(
    db: &mut SqliteConnection,
    actor: &str,
    input: CategoryInput,
) -> Result<()> {
    let key = input.category.trim();
    if key.is_empty()
        || key.chars().count() > 120
        || key.chars().any(char::is_control)
        || !(0..=10_000).contains(&input.rate_bps)
    {
        return Err(Error::bad("请输入有效的客户类别标识和返利比例"));
    }
    input.window.validate()?;
    rebate_gift_rules::upsert_rebate(
        db,
        rebate_gift_rules::RebateSave {
            scope: "category".into(),
            category: Some(key.to_owned()),
            customer_id: None,
            product_id: None,
            unit_id: None,
            type_id: super::rebate_types::NORMAL,
            rate_bps: input.rate_bps,
            per_unit_cents: None,
            enabled: input.window.enabled,
            starts_on: input.window.starts_on,
            ends_on: input.window.ends_on,
        },
        actor,
        "legacy",
    )
    .await?;
    Ok(())
}

impl ProductInput {
    /// 旧商品入口只维护未拆分规则：任何显式 `split` 数组（含 `[]`）都在坐标保护
    /// 之前拒为 400；`null`/省略保持原语义（未拆分）。
    fn reject_explicit_split(&self) -> Result<()> {
        if self.tiers.iter().any(|tier| tier.split.is_some()) {
            return Err(Error::bad("旧接口不支持拆分档位，请到「优惠与规则」中操作"));
        }
        Ok(())
    }
}

pub(super) async fn save_product(
    user: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<i64>,
    StrictJson(input): StrictJson<ProductInput>,
) -> Result<axum::http::StatusCode> {
    rules::require_admin(user.clone())?;
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    upsert_product(&mut tx, &user.username, id, input).await?;
    tx.commit().await?;
    Ok(axum::http::StatusCode::NO_CONTENT)
}

pub(super) async fn upsert_product(
    db: &mut SqliteConnection,
    actor: &str,
    id: i64,
    input: ProductInput,
) -> Result<()> {
    if !rules::valid_id(id) {
        return Err(Error::bad("请输入有效商品 ID"));
    }
    input.window.validate()?;
    input.reject_explicit_split()?;
    if input.tiers.iter().any(rebate_gift_rules::tier_has_split) {
        return Err(Error::bad("旧接口不支持拆分档位，请到「优惠与规则」中操作"));
    }
    let enabled = input.window.enabled;
    // 短事务内先检查拆分坐标：命中已有拆分规则整批 409，不做部分写入。
    // 调用方可能已传入连接（如测试/内部），事务语义由该连接的调用上下文决定；
    // HTTP 入口走 save_product 的单连接路径，这里在同一连接上先查再写。
    rebate_gift_rules::require_no_split_at_coord(db, "all", None, id).await?;
    rebate_gift_rules::upsert_gift(
        db,
        rebate_gift_rules::GiftSave {
            scope: "all".into(),
            customer_id: None,
            product_id: id,
            no_auto_gift: false,
            enabled,
            starts_on: input.window.starts_on,
            ends_on: input.window.ends_on,
            tiers: input.tiers,
        },
        actor,
        "legacy",
    )
    .await?;
    Ok(())
}

pub(super) async fn remove_product(
    user: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<i64>,
) -> Result<axum::http::StatusCode> {
    rules::require_admin(user.clone())?;
    if !rules::valid_id(id) {
        return Err(Error::bad("请输入有效商品 ID"));
    }
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    rebate_gift_rules::require_no_split_at_coord(&mut tx, "all", None, id).await?;
    if let Some(row) = sqlx::query_as::<_, (i64, i64)>(
        "SELECT id,version FROM gift_rules_v2 WHERE scope='all' AND product_id=?",
    )
    .bind(id)
    .fetch_optional(&mut *tx)
    .await?
    {
        rebate_gift_rules::delete_gift(&mut tx, row.0, &user.username).await?;
    }
    tx.commit().await?;
    Ok(axum::http::StatusCode::NO_CONTENT)
}

pub(super) async fn list(
    user: Identity,
    State(db): State<SqlitePool>,
) -> Result<Json<serde_json::Value>> {
    rules::require_admin(user)?;
    let categories = sqlx::query_as::<_, Category>(
        "SELECT category,rate_bps,enabled,starts_on,ends_on,updated_at FROM rebate_rules
         WHERE scope='category' AND type_id=1 ORDER BY category",
    )
    .fetch_all(&db)
    .await?;
    let products = sqlx::query_as::<_, StoredProduct>(
        "SELECT product_id,enabled,starts_on,ends_on,tiers_json,updated_at FROM gift_rules_v2
         WHERE scope='all' ORDER BY product_id",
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
