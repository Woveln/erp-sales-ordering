use super::{Error, Result};
use serde::Serialize;
use sqlx::{FromRow, SqliteConnection};
use std::collections::HashMap;
use uuid::Uuid;

pub(super) const CONTRACT_REMARK_LIMIT: usize = 200;

pub(super) fn validate_contract_length(remark: &str) -> Result<()> {
    if remark.encode_utf16().count() > CONTRACT_REMARK_LIMIT {
        return Err(Error::bad(
            "智邦合同备注合计不可超过 200 字，请缩短开单备注或联系管理员",
        ));
    }
    Ok(())
}

#[derive(FromRow, Serialize)]
pub(super) struct Remark {
    customer_id: i64,
    product_id: i64,
    remark: String,
    version: String,
}

pub(super) async fn list(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: Option<i64>,
) -> Result<Vec<Remark>> {
    Ok(sqlx::query_as(
        "SELECT customer_id, product_id, remark, version FROM customer_product_remarks
         WHERE customer_id=? AND (? IS NULL OR product_id=?) ORDER BY product_id",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(product_id)
    .fetch_all(conn)
    .await?)
}

pub(super) async fn for_customer(
    conn: &mut SqliteConnection,
    customer_id: i64,
) -> Result<HashMap<i64, String>> {
    Ok(sqlx::query_as(
        "SELECT product_id, remark FROM customer_product_remarks WHERE customer_id=?",
    )
    .bind(customer_id)
    .fetch_all(conn)
    .await?
    .into_iter()
    .collect())
}

pub(super) async fn current_version(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: i64,
) -> Result<Option<String>> {
    Ok(sqlx::query_scalar(
        "SELECT version FROM customer_product_remarks WHERE customer_id=? AND product_id=?",
    )
    .bind(customer_id)
    .bind(product_id)
    .fetch_optional(conn)
    .await?)
}

pub(super) async fn save(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: i64,
    text: Option<&str>,
) -> Result<Option<Remark>> {
    if let Some(text) = text {
        let row = sqlx::query_as(
            "INSERT INTO customer_product_remarks(customer_id, product_id, remark, version)
             VALUES(?,?,?,?) ON CONFLICT(customer_id, product_id) DO UPDATE SET
             remark=excluded.remark, version=excluded.version
             RETURNING customer_id, product_id, remark, version",
        )
        .bind(customer_id)
        .bind(product_id)
        .bind(text)
        .bind(Uuid::new_v4().to_string())
        .fetch_one(conn)
        .await?;
        Ok(Some(row))
    } else {
        sqlx::query("DELETE FROM customer_product_remarks WHERE customer_id=? AND product_id=?")
            .bind(customer_id)
            .bind(product_id)
            .execute(conn)
            .await?;
        Ok(None)
    }
}
