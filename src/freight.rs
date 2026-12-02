use super::{Error, Identity, Result, rules};
use axum::{
    Json,
    extract::{Path, Query, State},
    http::StatusCode,
};
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, SqliteConnection, SqlitePool};
use std::collections::HashMap;

#[derive(Serialize, FromRow)]
pub(super) struct Rate {
    customer_id: i64,
    product_id: i64,
    unit_cents: i64,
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
    rates: Vec<Rate>,
    previous_offset: Option<i64>,
    next_offset: Option<i64>,
}

const PAGE_SIZE: i64 = 50;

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

pub(super) async fn list(
    user: Identity,
    State(db): State<SqlitePool>,
    Query(filter): Query<Filter>,
) -> Result<Json<RatePage>> {
    rules::require_admin(user)?;
    let offset = filter.offset.unwrap_or(0);
    if !(0..=i64::MAX - PAGE_SIZE).contains(&offset) {
        return Err(Error::bad("运费规则分页参数无效"));
    }
    let mut rates = sqlx::query_as(
        "SELECT customer_id,product_id,unit_cents FROM customer_product_freight
         WHERE (?1 IS NULL OR customer_id=?1) AND (?2 IS NULL OR product_id=?2)
         ORDER BY customer_id,product_id LIMIT ?3 OFFSET ?4",
    )
    .bind(filter.customer_id)
    .bind(filter.product_id)
    .bind(PAGE_SIZE + 1)
    .bind(offset)
    .fetch_all(&db)
    .await?;
    let next_offset = (rates.len() > PAGE_SIZE as usize).then_some(offset + PAGE_SIZE);
    let previous_offset = (offset > 0).then_some((offset - PAGE_SIZE).max(0));
    rates.truncate(PAGE_SIZE as usize);
    Ok(Json(RatePage {
        rates,
        previous_offset,
        next_offset,
    }))
}

pub(super) async fn save(
    user: Identity,
    State(db): State<SqlitePool>,
    Path((customer_id, product_id)): Path<(i64, i64)>,
    Json(input): Json<RateInput>,
) -> Result<Json<Rate>> {
    rules::require_admin(user)?;
    if !rules::valid_id(customer_id) || !rules::valid_id(product_id) {
        return Err(Error::bad("请选择有效的智邦客户和商品"));
    }
    if !(0..=1_000_000).contains(&input.unit_cents) {
        return Err(Error::bad("每单位运费须为 0 至 10000 元"));
    }
    let row = sqlx::query_as(
        "INSERT INTO customer_product_freight(customer_id, product_id, unit_cents) VALUES (?,?,?)
         ON CONFLICT(customer_id,product_id) DO UPDATE SET unit_cents=excluded.unit_cents
         RETURNING customer_id,product_id,unit_cents",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(input.unit_cents)
    .fetch_one(&db)
    .await?;
    Ok(Json(row))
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
