use super::{
    ContractHeader, DeliveryMethod, Error, FREIGHT_MODES, Identity, Item, Result, local_time,
    manual_freight_cents, manual_terms, normalize_items_and_terms, rules,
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

#[derive(Clone, Deserialize, Serialize)]
pub(super) struct Reference {
    pub(super) id: Uuid,
    revision: Uuid,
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
    /// 整单物流公司（仅送货单）；旧草稿没有该字段时为 None，可正常读取。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    logistics_company: Option<String>,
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
        if self.logistics_company.as_deref().is_some_and(|company| {
            company.trim().is_empty()
                || company.trim().chars().count() > 50
                || company.chars().any(char::is_control)
        }) {
            return Err(Error::bad("物流公司无效，请重新选择"));
        }
        let mut row_identities = HashSet::new();
        for (index, item) in self.items.iter().enumerate() {
            if !rules::valid_id(item.product_id)
                || !(1..=100_000).contains(&item.quantity)
                || item.unit_id.is_some_and(|id| !rules::valid_id(id))
                || manual_freight_cents(item.freight_unit_cents.as_ref()).is_err()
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
    let Save {
        revision,
        mut draft,
    } = input;
    // 自提单不保留物流公司：不显示、不提交，草稿也不留存。
    if draft.delivery_method == Some(DeliveryMethod::Pickup) {
        draft.logistics_company = None;
    }
    // 草稿允许离线保存未核验的值，但保存前先去空白；空值直接清掉。
    draft.logistics_company = draft
        .logistics_company
        .map(|company| company.trim().to_owned())
        .filter(|company| !company.is_empty());
    draft.validate()?;
    if let Some(terms) = &draft.manual_terms {
        terms.validate(&identity, &draft.items)?;
    }
    // 草稿与订单共用同一套行归一化：旧 gifts 展开成 items、补齐 row_key、
    // 清空 gifts 后再持久化；旧草稿第一次保存即完成迁移，重复保存不会重复展开。
    normalize_items_and_terms(&mut draft.items, &mut draft.manual_terms)?;
    draft.validate()?;
    let new_revision = Uuid::new_v4().to_string();
    let body = serde_json::to_string(&draft)?;
    let now = local_time().to_rfc3339();
    let owner = &identity.username;
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    if let Some(revision) = revision {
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
