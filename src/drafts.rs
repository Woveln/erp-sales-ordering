use super::{
    ContractHeader, DeliveryMethod, Error, FREIGHT_MODES, Identity, Result, local_time,
    manual_terms, rules,
};
use axum::{
    Json,
    extract::{Path, State},
    http::StatusCode,
};
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, SqliteConnection, SqlitePool};
use std::collections::HashSet;
use uuid::Uuid;

#[derive(Deserialize, Serialize)]
pub(super) struct Reference {
    pub(super) id: Uuid,
    revision: Uuid,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Item {
    product_id: i64,
    quantity: i64,
    name: String,
    code: String,
    unit: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    unit_id: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    freight_unit_cents: Option<i64>,
    #[serde(default)]
    auxiliary_quantity: String,
    #[serde(default)]
    warehouse: String,
    #[serde(default)]
    storage_location: String,
    #[serde(default)]
    outbound_method: String,
    #[serde(default)]
    note: String,
    #[serde(default)]
    points: i64,
    /// 行标识：同一商品可以同时存在正常行和赠品行，草稿恢复时必须按行区分。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    row_key: Option<String>,
    /// 草稿保留每行业务类型，恢复草稿后再提交仍按所选值写合同。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    business_type: Option<String>,
    /// 旧 `manual_terms.gifts` 单向展开后的显式赠送标记。
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    legacy_gift: bool,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    policy: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    source_product_id: Option<i64>,
}

#[derive(Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
struct Draft {
    #[serde(default)]
    order_number: String,
    #[serde(default)]
    header: ContractHeader,
    customer_id: Option<i64>,
    customer_name: String,
    address: String,
    delivery_method: Option<DeliveryMethod>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    freight_mode: Option<String>,
    remark: String,
    items: Vec<Item>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    manual_terms: Option<manual_terms::Terms>,
}

impl Draft {
    fn validate(&self) -> Result<()> {
        if self.customer_id.is_some_and(|id| !rules::valid_id(id))
            || self.order_number.chars().count() > 50
            || self.order_number.chars().any(char::is_control)
            || self.customer_name.chars().count() > 200
            || self.address.chars().count() > 200
            || self.remark.chars().count() > 200
            || self.items.len() > 100
            || self.customer_id.is_none() && !self.items.is_empty()
        {
            return Err(Error::bad("草稿客户或明细无效"));
        }
        if self
            .freight_mode
            .as_deref()
            .is_some_and(|mode| !FREIGHT_MODES.contains(&mode))
        {
            return Err(Error::bad("运费承担方式无效，请重新选择"));
        }
        let mut normal_products = HashSet::new();
        let mut row_identities = HashSet::new();
        for (index, item) in self.items.iter().enumerate() {
            if !rules::valid_id(item.product_id)
                || !(1..=100_000).contains(&item.quantity)
                || item.unit_id.is_some_and(|id| !rules::valid_id(id))
                || item
                    .freight_unit_cents
                    .is_some_and(|cents| !(0..=1_000_000).contains(&cents))
                || item.name.chars().count() > 200
                || item.code.chars().count() > 100
                || item.unit.chars().count() > 50
                || item.auxiliary_quantity.chars().count() > 20
                || item.warehouse.chars().count() > 100
                || item.storage_location.chars().count() > 100
                || item.outbound_method.chars().count() > 100
                || item.note.chars().count() > 200
                || item.business_type.as_deref().is_some_and(|value| {
                    value.trim().chars().count() > 50 || value.chars().any(char::is_control)
                })
            {
                return Err(Error::bad("商品或订购数量无效"));
            }
            // 旧草稿没有 row_key 时用行序号做稳定回退，仅用于本次校验。
            let explicit_key = item
                .row_key
                .as_deref()
                .map(str::trim)
                .filter(|key| !key.is_empty());
            if explicit_key
                .is_some_and(|key| key.chars().count() > 100 || key.chars().any(char::is_control))
            {
                return Err(Error::bad("明细行标识无效或重复，请刷新后重试"));
            }
            let identity = explicit_key
                .map(|key| format!("row:{key}"))
                .unwrap_or_else(|| format!("legacy:{index}"));
            if !row_identities.insert(identity) {
                return Err(Error::bad("明细行标识无效或重复，请刷新后重试"));
            }
            // 与订单层口径一致：业务类型「赠送」或调价为 0 都视为赠品，
            // 赠品允许同商品多行，正常销售行每个商品只能一条。
            let zero_price = self.manual_terms.as_ref().is_some_and(|terms| {
                terms
                    .prices
                    .iter()
                    .any(|price| price.product_id == item.product_id && price.price_cents == 0)
            });
            if !item.legacy_gift
                && item.business_type.as_deref().map(str::trim) != Some("赠送")
                && !zero_price
                && !normal_products.insert(item.product_id)
            {
                return Err(Error::bad(
                    "同一商品只能有一条正常销售行；赠品请选择业务类型「赠送」",
                ));
            }
        }
        Ok(())
    }
}

#[derive(FromRow)]
struct Row {
    id: String,
    revision: String,
    updated_at: String,
    body: String,
}

#[derive(Serialize)]
pub(super) struct Summary {
    id: String,
    revision: String,
    updated_at: String,
    customer_name: String,
    item_count: usize,
}

#[derive(Serialize)]
pub(super) struct Loaded {
    #[serde(flatten)]
    summary: Summary,
    draft: Draft,
}

impl Row {
    fn decode(self) -> Result<Loaded> {
        let draft: Draft = serde_json::from_str(&self.body)?;
        Ok(Loaded {
            summary: Summary {
                id: self.id,
                revision: self.revision,
                updated_at: self.updated_at,
                customer_name: draft.customer_name.clone(),
                item_count: draft.items.len(),
            },
            draft,
        })
    }
}

async fn load(db: &mut SqliteConnection, owner: &str, id: Uuid) -> Result<Option<Row>> {
    Ok(sqlx::query_as(
        "SELECT id,revision,updated_at,body FROM order_drafts WHERE owner=? AND id=?",
    )
    .bind(owner)
    .bind(id.to_string())
    .fetch_optional(db)
    .await?)
}

pub(super) async fn list(
    identity: Identity,
    State(db): State<SqlitePool>,
) -> Result<Json<Vec<Summary>>> {
    identity.require_staff()?;
    let rows: Vec<Row> = sqlx::query_as(
        "SELECT id,revision,updated_at,body FROM order_drafts WHERE owner=? ORDER BY updated_at DESC,id",
    )
    .bind(&identity.username)
    .fetch_all(&db)
    .await?;
    Ok(Json(
        rows.into_iter()
            .map(|row| row.decode().map(|entry| entry.summary))
            .collect::<Result<_>>()?,
    ))
}

pub(super) async fn get(
    identity: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<Uuid>,
) -> Result<Json<Loaded>> {
    identity.require_staff()?;
    let row = load(&mut *db.acquire().await?, &identity.username, id)
        .await?
        .ok_or_else(|| Error::missing("草稿不存在"))?;
    Ok(Json(row.decode()?))
}

#[derive(Deserialize)]
pub(super) struct Save {
    revision: Option<Uuid>,
    draft: Draft,
}

pub(super) async fn save(
    identity: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<Uuid>,
    Json(input): Json<Save>,
) -> Result<Json<Loaded>> {
    identity.require_staff()?;
    input.draft.validate()?;
    if let Some(terms) = &input.draft.manual_terms {
        terms.validate(
            &identity,
            input.draft.items.iter().map(|item| item.product_id),
        )?;
    }
    let new_revision = Uuid::new_v4().to_string();
    let body = serde_json::to_string(&input.draft)?;
    let now = local_time().to_rfc3339();
    let owner = &identity.username;
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    if let Some(revision) = input.revision {
        let update = sqlx::query(
            "UPDATE order_drafts SET revision=?,updated_at=?,body=? WHERE id=? AND owner=? AND revision=?",
        )
        .bind(&new_revision).bind(&now).bind(&body).bind(id.to_string())
        .bind(owner).bind(revision.to_string()).execute(&mut *tx).await?;
        if update.rows_affected() != 1 {
            return Err(Error::conflict("草稿已变化，请重新打开"));
        }
    } else {
        let count: i64 = sqlx::query_scalar("SELECT COUNT(*) FROM order_drafts WHERE owner=?")
            .bind(owner)
            .fetch_one(&mut *tx)
            .await?;
        if count >= 50 {
            return Err(Error::conflict("最多保存 50 份草稿，请先处理已有草稿"));
        }
        let insert = sqlx::query(
            "INSERT OR IGNORE INTO order_drafts(id,owner,revision,updated_at,body) VALUES(?,?,?,?,?)",
        ).bind(id.to_string()).bind(owner).bind(&new_revision).bind(&now).bind(&body)
            .execute(&mut *tx).await?;
        if insert.rows_affected() != 1 {
            return Err(Error::conflict("该草稿已保存，请重新打开"));
        }
    }
    tx.commit().await?;
    Ok(Json(
        Row {
            id: id.to_string(),
            revision: new_revision,
            updated_at: now,
            body,
        }
        .decode()?,
    ))
}

pub(super) async fn remove(
    db: &mut SqliteConnection,
    identity: &Identity,
    reference: &Reference,
) -> Result<()> {
    identity.require_staff()?;
    let removed = sqlx::query("DELETE FROM order_drafts WHERE owner=? AND id=? AND revision=?")
        .bind(&identity.username)
        .bind(reference.id.to_string())
        .bind(reference.revision.to_string())
        .execute(db)
        .await?;
    if removed.rows_affected() != 1 {
        return Err(Error::conflict("草稿已修改或关闭，请重新打开"));
    }
    Ok(())
}

pub(super) async fn discard(
    identity: Identity,
    State(db): State<SqlitePool>,
    Path((id, revision)): Path<(Uuid, Uuid)>,
) -> Result<StatusCode> {
    remove(
        &mut *db.acquire().await?,
        &identity,
        &Reference { id, revision },
    )
    .await?;
    Ok(StatusCode::NO_CONTENT)
}
