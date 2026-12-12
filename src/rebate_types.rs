use super::{Error, Identity, Line, Result, rebate_gift_rules, rules};
use axum::{
    Json,
    extract::{Path, State},
    http::StatusCode,
    response::{IntoResponse, Response},
};
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, SqliteConnection, SqlitePool};
use std::collections::BTreeMap;

pub(super) const NORMAL: i64 = 1;
pub(super) type Amounts = BTreeMap<i64, i64>;

#[derive(Deserialize)]
pub(super) struct NewType {
    name: String,
}

#[derive(FromRow, Serialize)]
pub(super) struct RebateType {
    pub id: i64,
    pub name: String,
}

#[derive(Deserialize, FromRow, Serialize)]
pub(super) struct Rate {
    pub type_id: i64,
    pub rate_bps: i64,
    pub per_unit_cents: Option<i64>,
    /// 规则绑定的销售单位；为空表示全部单位。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub unit_id: Option<i64>,
}

#[derive(FromRow, Serialize)]
pub(super) struct Policy {
    pub customer_id: i64,
    pub product_id: i64,
    #[sqlx(flatten)]
    #[serde(flatten)]
    pub rate: Rate,
}

pub(super) async fn types(conn: &mut SqliteConnection) -> Result<Vec<RebateType>> {
    Ok(
        sqlx::query_as("SELECT id,name FROM rebate_types ORDER BY id")
            .fetch_all(conn)
            .await?,
    )
}

pub(super) async fn list(
    user: Identity,
    State(db): State<SqlitePool>,
) -> Result<Json<Vec<RebateType>>> {
    rules::require_admin(user)?;
    Ok(Json(types(&mut *db.acquire().await?).await?))
}

pub(super) async fn staff_list(
    user: Identity,
    State(db): State<SqlitePool>,
) -> Result<Json<Vec<RebateType>>> {
    user.require_staff()?;
    Ok(Json(types(&mut *db.acquire().await?).await?))
}

pub(super) async fn add(
    user: Identity,
    State(db): State<SqlitePool>,
    Json(input): Json<NewType>,
) -> Result<Response> {
    rules::require_admin(user)?;
    let name = input.name.trim();
    if !(1..=40).contains(&name.chars().count()) || name.chars().any(char::is_control) {
        return Err(Error::bad("返利种类名称须为 1 至 40 个字符"));
    }
    let item = sqlx::query_as::<_, RebateType>(
        "INSERT INTO rebate_types(name) VALUES(?) ON CONFLICT(name) DO NOTHING RETURNING id,name",
    )
    .bind(name)
    .fetch_optional(&db)
    .await?;
    match item {
        Some(item) => Ok(Json(item).into_response()),
        None => {
            let existing =
                sqlx::query_as::<_, RebateType>("SELECT id,name FROM rebate_types WHERE name=?")
                    .bind(name)
                    .fetch_one(&db)
                    .await?;
            Ok((StatusCode::BAD_REQUEST, Json(existing)).into_response())
        }
    }
}

pub(super) async fn type_id(conn: &mut SqliteConnection, name: &str) -> Result<i64> {
    sqlx::query_scalar("SELECT id FROM rebate_types WHERE name=?")
        .bind(name.trim())
        .fetch_optional(conn)
        .await?
        .ok_or_else(|| Error::bad("返利种类不存在"))
}

pub(super) async fn put_rate(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: i64,
    type_id: i64,
    rate_bps: i64,
    per_unit_cents: Option<i64>,
) -> Result<()> {
    if !rules::valid_id(customer_id)
        || !rules::valid_id(product_id)
        || !(0..=10_000).contains(&rate_bps)
        || per_unit_cents.is_some_and(|amount| rate_bps != 0 || !(0..=1_000_000).contains(&amount))
    {
        return Err(Error::bad(
            "请选择客户和商品，并填写 0 至 100% 的返利比例或 0 至 10000 元的单位定额",
        ));
    }
    rebate_gift_rules::upsert_rebate(
        conn,
        rebate_gift_rules::RebateSave {
            scope: "customer_product".into(),
            category: None,
            customer_id: Some(customer_id),
            product_id: Some(product_id),
            unit_id: None,
            type_id,
            rate_bps,
            per_unit_cents,
            enabled: true,
            starts_on: None,
            ends_on: None,
        },
        "legacy",
        "legacy",
    )
    .await?;
    Ok(())
}

#[cfg(test)]
pub(super) async fn for_customer(
    conn: &mut SqliteConnection,
    customer_id: i64,
) -> Result<Vec<Policy>> {
    rebate_gift_rules::customer_product_rates(conn, customer_id).await
}

type RateRow = (i64, i64, i64, i64, Option<i64>, Option<i64>);

pub(super) async fn policies(
    user: Identity,
    State(db): State<SqlitePool>,
) -> Result<Json<Vec<Policy>>> {
    rules::require_admin(user)?;
    let rows: Vec<RateRow> = sqlx::query_as(
        "SELECT customer_id,product_id,type_id,rate_bps,per_unit_cents,unit_id FROM rebate_rules
         WHERE scope='customer_product' ORDER BY customer_id,product_id,type_id,unit_id",
    )
    .fetch_all(&db)
    .await?;
    Ok(Json(
        rows.into_iter()
            .map(
                |(customer_id, product_id, type_id, rate_bps, per_unit_cents, unit_id)| Policy {
                    customer_id,
                    product_id,
                    rate: Rate {
                        type_id,
                        rate_bps,
                        per_unit_cents,
                        unit_id,
                    },
                },
            )
            .collect(),
    ))
}

pub(super) async fn save(
    user: Identity,
    State(db): State<SqlitePool>,
    Path((customer_id, product_id, kind)): Path<(i64, i64, i64)>,
    Json(input): Json<NewRate>,
) -> Result<StatusCode> {
    rules::require_admin(user)?;
    // 旧返利政策入口也是「读现有版本 + 写 + 审计」多条语句，包进短写事务，
    // 避免与组合保存或其它入口交错后生成重复版本。
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    put_rate(
        &mut tx,
        customer_id,
        product_id,
        kind,
        input.rate_bps,
        input.per_unit_cents,
    )
    .await?;
    tx.commit().await?;
    Ok(StatusCode::NO_CONTENT)
}

#[derive(Deserialize)]
pub(super) struct NewRate {
    rate_bps: i64,
    per_unit_cents: Option<i64>,
}

pub(super) async fn remove(
    user: Identity,
    State(db): State<SqlitePool>,
    Path((customer_id, product_id, kind)): Path<(i64, i64, i64)>,
) -> Result<StatusCode> {
    rules::require_admin(user)?;
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    sqlx::query(
        "DELETE FROM rebate_rules WHERE scope='customer_product' AND customer_id=? AND product_id=? AND type_id=?",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(kind)
    .execute(&mut *tx)
    .await?;
    tx.commit().await?;
    Ok(StatusCode::NO_CONTENT)
}

pub(super) fn numerator(line: &Line, rate_bps: i64, per_unit_cents: Option<i64>) -> i128 {
    let units = i128::from(line.quantity);
    match per_unit_cents {
        Some(amount) => units * i128::from(amount) * 10_000,
        None => {
            (i128::from(line.price_cents) * units - i128::from(line.discount_cents))
                * i128::from(rate_bps)
        }
    }
}

pub(super) fn round_cents(numerator: i128) -> i64 {
    ((numerator + 5000) / 10_000) as i64
}

pub(super) fn calculate(
    lines: &[Line],
    policies: &[Policy],
    normal_business_type: &str,
    rates: &mut Amounts,
    amounts: &mut Amounts,
) -> Amounts {
    let mut by_product = BTreeMap::<i64, Vec<&Rate>>::new();
    for policy in policies {
        by_product
            .entry(policy.product_id)
            .or_default()
            .push(&policy.rate);
    }
    let mut totals = BTreeMap::from([(NORMAL, 0i128)]);
    // 只有业务类型「正常」的行参与返利；赠送/促销/样品等其它类型一律 0。
    for line in lines
        .iter()
        .filter(|line| line.is_normal_for_rules(normal_business_type))
    {
        if let Some(entries) = by_product.get(&line.product_id) {
            // 绑定了单位的规则只对该单位的行生效；同单位金额只按该行数量计算，不做换算。
            let matching = entries
                .iter()
                .filter(|rate| rate.unit_id.is_none_or(|unit_id| unit_id == line.unit_id))
                .copied()
                .collect::<Vec<_>>();
            if !matching.is_empty() {
                for rate in &matching {
                    *totals.entry(rate.type_id).or_default() +=
                        numerator(line, rate.rate_bps, rate.per_unit_cents);
                    if rate.type_id == NORMAL && rate.unit_id.is_none() {
                        // 商品级的兜底只有「全部单位」规则能写，指定单位规则不能代表其它单位。
                        rates.remove(&line.product_id);
                        amounts.remove(&line.product_id);
                        if let Some(amount) = rate.per_unit_cents {
                            amounts.insert(line.product_id, amount);
                        } else {
                            rates.insert(line.product_id, rate.rate_bps);
                        }
                    }
                }
                if matching.iter().any(|rate| rate.type_id == NORMAL) {
                    continue;
                }
            }
        }
        *totals.entry(NORMAL).or_default() += numerator(
            line,
            rates.get(&line.product_id).copied().unwrap_or_default(),
            amounts.get(&line.product_id).copied(),
        );
    }
    totals
        .into_iter()
        .map(|(kind, amount)| (kind, round_cents(amount)))
        .collect()
}
