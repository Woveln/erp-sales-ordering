use super::{Error, GiftRule, Identity, Result, local_time};
use axum::{
    Json,
    extract::{Path, State},
    http::StatusCode,
};
use chrono::NaiveDate;
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, SqliteConnection, SqlitePool};

#[derive(Deserialize)]
pub(super) struct RuleInput {
    rebate_bps: i64,
    rebate_per_unit_cents: Option<i64>,
    gift: Option<GiftInput>,
    #[serde(default = "enabled_by_default")]
    enabled: bool,
    starts_on: Option<NaiveDate>,
    ends_on: Option<NaiveDate>,
}

#[derive(Deserialize)]
struct GiftInput {
    product_id: i64,
    buy_quantity: i64,
    quantity: i64,
    label: String,
    #[serde(default = "enabled_by_default")]
    repeat: bool,
    max_uses: Option<i64>,
}

fn enabled_by_default() -> bool {
    true
}

#[derive(FromRow, Serialize)]
pub(super) struct Rule {
    customer_id: i64,
    pub(super) product_id: i64,
    pub(super) rebate_bps: i64,
    pub(super) rebate_per_unit_cents: Option<i64>,
    gift_product_id: Option<i64>,
    buy_quantity: Option<i64>,
    gift_quantity: Option<i64>,
    label: Option<String>,
    updated_at: String,
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
    repeat_gift: bool,
    max_gift_uses: Option<i64>,
}

impl Rule {
    pub(super) fn gift(&self, quantity: i64) -> Option<GiftRule> {
        let buy_quantity = self
            .buy_quantity
            .filter(|threshold| quantity >= *threshold)?;
        Some(GiftRule {
            label: self.label.clone()?,
            buy_product_id: self.product_id,
            buy_quantity,
            gift_product_id: self.gift_product_id?,
            gift_quantity: self.gift_quantity?,
            repeat: self.repeat_gift,
            max_uses: self.max_gift_uses,
        })
    }
}

pub(super) async fn for_customer(
    db: &mut SqliteConnection,
    customer_id: i64,
    day: NaiveDate,
) -> Result<Vec<Rule>> {
    let day = day.to_string();
    Ok(sqlx::query_as(
        "SELECT * FROM customer_product_rules WHERE customer_id=? AND enabled=1
                       AND (starts_on IS NULL OR starts_on<=?) AND (ends_on IS NULL OR ends_on>=?)",
    )
    .bind(customer_id)
    .bind(&day)
    .bind(&day)
    .fetch_all(db)
    .await?)
}

pub(super) fn require_admin(user: Identity) -> Result<()> {
    if user.admin || user.policy_operator {
        Ok(())
    } else {
        Err(Error(
            StatusCode::FORBIDDEN,
            "只有管理员或授权的政策维护人员可以修改和查看规则".into(),
        ))
    }
}

pub(super) fn valid_id(id: i64) -> bool {
    (1..=9_007_199_254_740_991).contains(&id)
}

pub(super) async fn list(user: Identity, State(db): State<SqlitePool>) -> Result<Json<Vec<Rule>>> {
    require_admin(user)?;
    Ok(Json(
        sqlx::query_as("SELECT * FROM customer_product_rules ORDER BY customer_id,product_id")
            .fetch_all(&db)
            .await?,
    ))
}

pub(super) async fn save(
    user: Identity,
    State(db): State<SqlitePool>,
    Path((customer_id, product_id)): Path<(i64, i64)>,
    Json(input): Json<RuleInput>,
) -> Result<Json<Rule>> {
    require_admin(user)?;
    if !valid_id(customer_id) || !valid_id(product_id) || !(0..=10_000).contains(&input.rebate_bps)
    {
        return Err(Error::bad(
            "请输入有效的智邦客户 ID、商品 ID 和 0% 至 100% 的返利比例",
        ));
    }
    if input
        .rebate_per_unit_cents
        .is_some_and(|amount| input.rebate_bps != 0 || !(0..=1_000_000).contains(&amount))
    {
        return Err(Error::bad(
            "每单位返利应为 0 至 10000 元，并且不能同时设置比例",
        ));
    }
    if matches!((input.starts_on, input.ends_on), (Some(start),Some(end)) if start>end) {
        return Err(Error::bad("生效日期不能晚于截止日期"));
    }
    let (gift_id, buy, gift, label, repeat, max_uses) = match input.gift.as_ref() {
        Some(rule)
            if valid_id(rule.product_id)
                && (1..=100_000).contains(&rule.buy_quantity)
                && (1..=100_000).contains(&rule.quantity)
                && (1..=120).contains(&rule.label.trim().chars().count())
                && rule
                    .max_uses
                    .is_none_or(|cap| rule.repeat && (1..=100_000).contains(&cap)) =>
        {
            (
                Some(rule.product_id),
                Some(rule.buy_quantity),
                Some(rule.quantity),
                Some(rule.label.trim()),
                rule.repeat,
                rule.max_uses,
            )
        }
        Some(_) => return Err(Error::bad("赠品 ID、买赠数量或规则名称无效")),
        None => (None, None, None, None, true, None),
    };
    let row = sqlx::query_as(
        "INSERT INTO customer_product_rules
         (customer_id,product_id,rebate_bps,gift_product_id,buy_quantity,gift_quantity,label,updated_at,
          rebate_per_unit_cents,enabled,starts_on,ends_on,repeat_gift,max_gift_uses)
         VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)
         ON CONFLICT(customer_id,product_id) DO UPDATE SET rebate_bps=excluded.rebate_bps,
         gift_product_id=excluded.gift_product_id,buy_quantity=excluded.buy_quantity,
         gift_quantity=excluded.gift_quantity,label=excluded.label,updated_at=excluded.updated_at,
         rebate_per_unit_cents=excluded.rebate_per_unit_cents, enabled=excluded.enabled,
         starts_on=excluded.starts_on,ends_on=excluded.ends_on,repeat_gift=excluded.repeat_gift,
         max_gift_uses=excluded.max_gift_uses
         RETURNING *",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(input.rebate_bps)
    .bind(gift_id)
    .bind(buy)
    .bind(gift)
    .bind(label)
    .bind(local_time().to_rfc3339())
    .bind(input.rebate_per_unit_cents)
    .bind(input.enabled)
    .bind(input.starts_on.map(|day| day.to_string()))
    .bind(input.ends_on.map(|day| day.to_string()))
    .bind(repeat)
    .bind(max_uses)
    .fetch_one(&db)
    .await?;
    Ok(Json(row))
}

pub(super) async fn remove(
    user: Identity,
    State(db): State<SqlitePool>,
    Path((customer_id, product_id)): Path<(i64, i64)>,
) -> Result<StatusCode> {
    require_admin(user)?;
    sqlx::query("DELETE FROM customer_product_rules WHERE customer_id=? AND product_id=?")
        .bind(customer_id)
        .bind(product_id)
        .execute(&db)
        .await?;
    Ok(StatusCode::NO_CONTENT)
}
