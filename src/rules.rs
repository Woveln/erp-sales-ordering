use super::{Error, Identity, Result, local_time, rebate_gift_rules, rebate_gift_rules::Tier};
use axum::{
    Json,
    extract::{Path, State},
    http::StatusCode,
};
use chrono::NaiveDate;
use serde::{Deserialize, Serialize};
use sqlx::SqlitePool;
use std::collections::BTreeMap;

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
    /// 旧单档接口不接收拆分配置；显式传非空数组时拒绝，避免静默忽略。
    #[serde(default)]
    split: serde_json::Value,
}

fn enabled_by_default() -> bool {
    true
}

#[derive(Serialize)]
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

pub(super) fn require_admin(user: Identity) -> Result<()> {
    if user.admin {
        Ok(())
    } else {
        Err(Error(
            StatusCode::FORBIDDEN,
            "只有管理员可以修改和查看规则".into(),
        ))
    }
}

pub(super) fn valid_id(id: i64) -> bool {
    (1..=9_007_199_254_740_991).contains(&id)
}

#[allow(clippy::type_complexity)]
pub(super) async fn list(user: Identity, State(db): State<SqlitePool>) -> Result<Json<Vec<Rule>>> {
    require_admin(user)?;
    let rates: Vec<(i64, i64, i64, Option<i64>, bool, Option<String>, Option<String>, String)> =
        sqlx::query_as(
            "SELECT customer_id,product_id,rebate_bps,per_unit_cents,enabled,starts_on,ends_on,updated_at
             FROM rebate_rules WHERE scope='customer_product' AND type_id=1 ORDER BY customer_id,product_id",
        )
        .fetch_all(&db)
        .await?;
    let gifts: Vec<(
        i64,
        i64,
        bool,
        String,
        bool,
        Option<String>,
        Option<String>,
        String,
    )> = sqlx::query_as(
        "SELECT customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,updated_at
             FROM gift_rules_v2 WHERE scope='customer' ORDER BY customer_id,product_id",
    )
    .fetch_all(&db)
    .await?;
    let mut merged = BTreeMap::new();
    for (customer_id, product_id, rate, per_unit, enabled, starts_on, ends_on, updated_at) in rates
    {
        merged.insert(
            (customer_id, product_id),
            Rule {
                customer_id,
                product_id,
                rebate_bps: rate,
                rebate_per_unit_cents: per_unit,
                gift_product_id: None,
                buy_quantity: None,
                gift_quantity: None,
                label: None,
                updated_at,
                enabled,
                starts_on,
                ends_on,
                repeat_gift: true,
                max_gift_uses: None,
            },
        );
    }
    for (
        customer_id,
        product_id,
        no_auto_gift,
        tiers_json,
        enabled,
        starts_on,
        ends_on,
        updated_at,
    ) in gifts
    {
        let tiers: Vec<Tier> = serde_json::from_str(&tiers_json)?;
        let tier = if no_auto_gift { None } else { tiers.first() };
        let rule = merged.entry((customer_id, product_id)).or_insert(Rule {
            customer_id,
            product_id,
            rebate_bps: 0,
            rebate_per_unit_cents: None,
            gift_product_id: None,
            buy_quantity: None,
            gift_quantity: None,
            label: None,
            updated_at: updated_at.clone(),
            enabled,
            starts_on: starts_on.clone(),
            ends_on: ends_on.clone(),
            repeat_gift: true,
            max_gift_uses: None,
        });
        if let Some(tier) = tier {
            rule.gift_product_id = Some(tier.gift_product_id);
            rule.buy_quantity = Some(tier.buy_quantity);
            rule.gift_quantity = Some(tier.gift_quantity);
            rule.label = Some(tier.label.clone());
            rule.repeat_gift = tier.repeat;
            rule.max_gift_uses = tier.max_uses;
        }
    }
    Ok(Json(merged.into_values().collect()))
}

pub(super) async fn save(
    user: Identity,
    State(db): State<SqlitePool>,
    Path((customer_id, product_id)): Path<(i64, i64)>,
    Json(input): Json<RuleInput>,
) -> Result<Json<Rule>> {
    require_admin(user.clone())?;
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
    if input.gift.as_ref().is_some_and(|rule| {
        !rule.split.is_null() && rule.split.as_array().is_none_or(|rows| !rows.is_empty())
    }) {
        return Err(Error::bad(
            "旧规则接口不支持赠品拆分，请使用统一搭赠规则入口 /api/admin/gift-rules",
        ));
    }
    let gift = match input.gift.as_ref() {
        Some(rule)
            if valid_id(rule.product_id)
                && (1..=100_000).contains(&rule.buy_quantity)
                && (1..=100_000).contains(&rule.quantity)
                && (1..=120).contains(&rule.label.trim().chars().count())
                && rule
                    .max_uses
                    .is_none_or(|cap| rule.repeat && (1..=100_000).contains(&cap)) =>
        {
            Some(Tier {
                buy_quantity: rule.buy_quantity,
                gift_product_id: rule.product_id,
                gift_quantity: rule.quantity,
                label: rule.label.trim().to_owned(),
                repeat: rule.repeat,
                max_uses: rule.max_uses,
                buy_unit_id: None,
                gift_unit_id: None,
                split: Vec::new(),
            })
        }
        Some(_) => return Err(Error::bad("赠品 ID、买赠数量或规则名称无效")),
        None => None,
    };
    // 旧入口原子保护（定稿 §5）：BEGIN IMMEDIATE 拿写锁后重读 tiers_json，
    // 同一连接完成写删与审计；统一入口先提交拆分时这里读到后 409。
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    let result = async {
        if let Some(tiers_json) = sqlx::query_scalar::<_, String>(
            "SELECT tiers_json FROM gift_rules_v2 WHERE scope='customer' AND customer_id=? AND product_id=?",
        )
        .bind(customer_id)
        .bind(product_id)
        .fetch_optional(&mut *tx)
        .await?
        {
            let existing: Vec<Tier> = serde_json::from_str(&tiers_json)?;
            if existing.iter().any(|tier| !tier.split.is_empty()) {
                return Err(Error::conflict(
                    "该客户商品已配置拆分赠品规则，请使用统一搭赠规则入口修改",
                ));
            }
        }
        rebate_gift_rules::save_customer_rule(
            &mut tx,
            customer_id,
            product_id,
            input.rebate_bps,
            input.rebate_per_unit_cents,
            gift.clone(),
            input.enabled,
            input.starts_on,
            input.ends_on,
            &user.username,
        )
        .await?;
        Ok(())
    }
    .await;
    match result {
        Ok(()) => tx.commit().await?,
        Err(error) => {
            let _ = tx.rollback().await;
            return Err(error);
        }
    }
    Ok(Json(Rule {
        customer_id,
        product_id,
        rebate_bps: input.rebate_bps,
        rebate_per_unit_cents: input.rebate_per_unit_cents,
        gift_product_id: gift.as_ref().map(|tier| tier.gift_product_id),
        buy_quantity: gift.as_ref().map(|tier| tier.buy_quantity),
        gift_quantity: gift.as_ref().map(|tier| tier.gift_quantity),
        label: gift.as_ref().map(|tier| tier.label.clone()),
        updated_at: local_time().to_rfc3339(),
        enabled: input.enabled,
        starts_on: input.starts_on.map(|day| day.to_string()),
        ends_on: input.ends_on.map(|day| day.to_string()),
        repeat_gift: gift.as_ref().is_none_or(|tier| tier.repeat),
        max_gift_uses: gift.as_ref().and_then(|tier| tier.max_uses),
    }))
}

pub(super) async fn remove(
    user: Identity,
    State(db): State<SqlitePool>,
    Path((customer_id, product_id)): Path<(i64, i64)>,
) -> Result<StatusCode> {
    require_admin(user)?;
    // 旧入口原子保护：写锁后重读 tiers_json，拆分规则拒绝删除（定稿 §5）。
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    let result = async {
        if let Some(tiers_json) = sqlx::query_scalar::<_, String>(
            "SELECT tiers_json FROM gift_rules_v2 WHERE scope='customer' AND customer_id=? AND product_id=?",
        )
        .bind(customer_id)
        .bind(product_id)
        .fetch_optional(&mut *tx)
        .await?
        {
            let existing: Vec<Tier> = serde_json::from_str(&tiers_json)?;
            if existing.iter().any(|tier| !tier.split.is_empty()) {
                return Err(Error::conflict(
                    "该客户商品已配置拆分赠品规则，请使用统一搭赠规则入口修改",
                ));
            }
        }
        rebate_gift_rules::remove_customer_product(&mut tx, customer_id, product_id).await?;
        Ok(())
    }
    .await;
    match result {
        Ok(()) => {
            tx.commit().await?;
            Ok(StatusCode::NO_CONTENT)
        }
        Err(error) => {
            let _ = tx.rollback().await;
            Err(error)
        }
    }
}
