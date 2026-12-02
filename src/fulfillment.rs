use super::{AppState, Error, Identity, Result, auth, read_order};
use axum::{
    Json,
    extract::{Path, State},
    http::StatusCode,
};
use chrono::{DateTime, NaiveDate, Utc};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use sqlx::{FromRow, SqlitePool};
use std::{collections::HashSet, time::Duration};

const MAX_AGE_SECONDS: i64 = 24 * 3600;

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct FulfillmentLine {
    pub(super) id: String,
    pub(super) contract_id: Option<String>,
    pub(super) product_code: String,
    pub(super) product_name: String,
    pub(super) unit: String,
    pub(super) quantity_millis: i64,
    pub(super) delivery_date: Option<NaiveDate>,
}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
struct Plan {
    id: String,
    number: String,
    title: String,
    approval_status: String,
    contract_ids: Vec<String>,
    #[serde(default)]
    preplan_numbers: Vec<String>,
    lines: Vec<FulfillmentLine>,
}

#[derive(Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Shipment {
    pub(super) id: String,
    pub(super) number: String,
    pub(super) shipped_date: NaiveDate,
    pub(super) lines: Vec<FulfillmentLine>,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Issue {
    Unavailable,
    Incomplete,
    AccessDenied,
    FormatChanged,
}

impl Issue {
    fn name(&self) -> &'static str {
        match self {
            Self::Unavailable => "unavailable",
            Self::Incomplete => "incomplete",
            Self::AccessDenied => "access_denied",
            Self::FormatChanged => "format_changed",
        }
    }
}

#[derive(Deserialize)]
#[serde(tag = "section", rename_all = "snake_case", deny_unknown_fields)]
enum Update {
    Production {
        plans: Vec<Plan>,
    },
    Shipment {
        shipments: Vec<Shipment>,
    },
    Failure {
        failed_section: Section,
        issue: Issue,
    },
}

#[derive(Deserialize, Clone, Copy)]
#[serde(rename_all = "snake_case")]
enum Section {
    Production,
    Shipment,
}

impl Section {
    fn name(&self) -> &'static str {
        match self {
            Self::Production => "production",
            Self::Shipment => "shipment",
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Import {
    contract_number: String,
    contract_id: String,
    source: String,
    observed_at: DateTime<Utc>,
    update: Update,
}

fn has_text(value: &str, limit: usize) -> bool {
    !value.trim().is_empty()
        && value.chars().count() <= limit
        && !value.chars().any(char::is_control)
}

fn validate_lines(lines: &mut Vec<FulfillmentLine>, contract: &str) -> Result<()> {
    let mut ids = HashSet::new();
    if lines.len() > 1000
        || lines.iter().any(|line| {
            !has_text(&line.id, 100)
                || !ids.insert(&line.id)
                || !has_text(&line.product_code, 100)
                || !has_text(&line.product_name, 200)
                || !has_text(&line.unit, 50)
                || !(1..=1_000_000_000_000).contains(&line.quantity_millis)
        })
    {
        return Err(Error::bad("履约明细含重复或无效的行"));
    }
    lines.retain(|line| line.contract_id.as_deref() == Some(contract));
    Ok(())
}

impl Update {
    fn prepare(
        mut self,
        contract: &str,
    ) -> Result<(Section, Option<String>, Option<&'static str>)> {
        let (section, entries) = match &mut self {
            Self::Production { plans } => {
                let mut ids = HashSet::new();
                if plans.len() > 100
                    || plans.iter().any(|p| {
                        !has_text(&p.id, 100)
                            || !ids.insert(&p.id)
                            || !has_text(&p.number, 100)
                            || !has_text(&p.title, 200)
                            || !has_text(&p.approval_status, 100)
                            || p.preplan_numbers.len() > 100
                            || p.preplan_numbers.iter().any(|n| !has_text(n, 100))
                    })
                {
                    return Err(Error::bad("生产计划含重复或无效记录"));
                }
                for plan in plans.iter_mut() {
                    if !plan.contract_ids.iter().any(|id| id == contract) {
                        return Err(Error::bad("生产计划缺少已确认的合同关联"));
                    }
                    plan.contract_ids.retain(|id| id == contract);
                    plan.contract_ids.truncate(1);
                    validate_lines(&mut plan.lines, contract)?;
                }
                (Section::Production, serde_json::to_string(plans)?)
            }
            Self::Shipment { shipments } => {
                let mut ids = HashSet::new();
                if shipments.len() > 100
                    || shipments.iter().any(|s| {
                        !has_text(&s.id, 100) || !ids.insert(&s.id) || !has_text(&s.number, 100)
                    })
                {
                    return Err(Error::bad("发货单含重复或无效记录"));
                }
                for shipment in shipments.iter_mut() {
                    validate_lines(&mut shipment.lines, contract)?;
                    if shipment.lines.is_empty() {
                        return Err(Error::bad("发货单缺少已确认归属的明细"));
                    }
                }
                (Section::Shipment, serde_json::to_string(shipments)?)
            }
            Self::Failure {
                failed_section,
                issue,
            } => {
                return Ok((*failed_section, None, Some(issue.name())));
            }
        };
        Ok((section, Some(entries), None))
    }
}

async fn import(
    identity: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<String>,
    Json(input): Json<Import>,
) -> Result<StatusCode> {
    auth::permitted(identity.admin)?;
    store(&db, &id, input, true).await?;
    Ok(StatusCode::NO_CONTENT)
}

async fn store(db: &SqlitePool, id: &str, input: Import, attach_id: bool) -> Result<()> {
    if !has_text(&input.source, 100)
        || input.observed_at > Utc::now() + chrono::Duration::minutes(5)
        || input.observed_at.timestamp() <= 0
        || !input
            .contract_id
            .parse::<i64>()
            .is_ok_and(|id| id > 0 && id.to_string() == input.contract_id)
    {
        return Err(Error::bad("请填写有效的履约来源、合同内部 ID 和核对时间"));
    }
    let (section, entries, issue) = input.update.prepare(&input.contract_id)?;
    let observed_at = input.observed_at.timestamp();
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    let (number, contract_id): (Option<String>, Option<String>) =
        sqlx::query_as("SELECT zhibang_number,zhibang_id FROM contract_exports WHERE order_id=?")
            .bind(id)
            .fetch_optional(&mut *tx)
            .await?
            .ok_or_else(|| Error::missing("订单未关联合同"))?;
    if number.as_deref() != Some(input.contract_number.as_str()) {
        return Err(Error::conflict("履约数据必须对应订单已关联的智邦合同"));
    }
    if let Some(existing) = contract_id {
        if existing != input.contract_id {
            return Err(Error::conflict("履约数据的合同内部 ID 与订单不同"));
        }
    } else if issue.is_some() || !attach_id {
        return Err(Error::conflict("请先核实人工登记合同的内部 ID"));
    } else {
        let duplicate: bool =
            sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM contract_exports WHERE zhibang_id=?)")
                .bind(&input.contract_id)
                .fetch_one(&mut *tx)
                .await?;
        if duplicate {
            return Err(Error::conflict("该智邦合同内部 ID 已关联其他订单"));
        }
        sqlx::query("UPDATE contract_exports SET zhibang_id=? WHERE order_id=?")
            .bind(&input.contract_id)
            .bind(id)
            .execute(&mut *tx)
            .await?;
    }
    let previous = sqlx::query_as::<_, Stored>(
        "SELECT * FROM fulfillment_snapshots WHERE order_id=? AND section=?",
    )
    .bind(id)
    .bind(section.name())
    .fetch_optional(&mut *tx)
    .await?;
    if let Some(previous) = previous
        && observed_at <= previous.attempted_at
    {
        if observed_at == previous.attempted_at
            && input.source == previous.source
            && issue == previous.issue.as_deref()
            && (issue.is_some() || entries == previous.entries)
        {
            return Ok(());
        }
        return Err(Error::conflict("存在同时间或较新的履约同步记录"));
    }
    sqlx::query(
        "INSERT INTO fulfillment_snapshots(order_id,section,attempted_at,verified_at,source,entries,issue)
         VALUES(?,?,?,?,?,?,?) ON CONFLICT(order_id,section) DO UPDATE SET
         attempted_at=excluded.attempted_at, source=excluded.source, issue=excluded.issue,
         verified_at=COALESCE(excluded.verified_at,fulfillment_snapshots.verified_at),
         entries=COALESCE(excluded.entries,fulfillment_snapshots.entries)",
    )
    .bind(id)
    .bind(section.name())
    .bind(observed_at)
    .bind(entries.as_ref().map(|_| observed_at))
    .bind(input.source)
    .bind(entries)
    .bind(issue)
    .execute(&mut *tx)
    .await?;
    tx.commit().await?;
    Ok(())
}

async fn sync_one(state: &AppState, id: &str, number: String, contract: String) -> Result<bool> {
    let observed_at = Utc::now();
    let attempt = tokio::time::timeout(
        Duration::from_secs(30),
        state.catalog.shipped_for(&contract),
    )
    .await;
    let update = match attempt {
        Ok(Ok(shipments)) => Update::Shipment { shipments },
        Ok(Err(Error(StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN, _))) => Update::Failure {
            failed_section: Section::Shipment,
            issue: Issue::AccessDenied,
        },
        Ok(Err(_)) => Update::Failure {
            failed_section: Section::Shipment,
            issue: Issue::Incomplete,
        },
        Err(_) => Update::Failure {
            failed_section: Section::Shipment,
            issue: Issue::Unavailable,
        },
    };
    let success = matches!(update, Update::Shipment { .. });
    store(
        &state.db,
        id,
        Import {
            contract_number: number,
            contract_id: contract,
            source: "智邦发货 OpenAPI".into(),
            observed_at,
            update,
        },
        false,
    )
    .await?;
    Ok(success)
}

pub(super) async fn refresh_shipment(
    identity: Identity,
    State(state): State<AppState>,
    Path(id): Path<String>,
) -> Result<StatusCode> {
    auth::permitted(identity.admin)?;
    if state.catalog.shipment_interval().is_none() {
        return Err(Error(
            StatusCode::SERVICE_UNAVAILABLE,
            "未启用智邦发货同步".into(),
        ));
    }
    let order = read_order(&mut *state.db.acquire().await?, &id, &identity).await?;
    let (Some(number), Some(contract)) = (order.zhibang_number, order.zhibang_id) else {
        return Err(Error::conflict("请先核实并关联合同内部 ID"));
    };
    if !sync_one(&state, &id, number, contract).await? {
        return Err(Error(
            StatusCode::BAD_GATEWAY,
            "智邦发货同步失败，请查看履约状态".into(),
        ));
    }
    Ok(StatusCode::NO_CONTENT)
}

pub(super) fn start_shipment_refresh(state: AppState) {
    let Some(interval) = state.catalog.shipment_interval() else {
        return;
    };
    tokio::spawn(async move {
        loop {
            let candidates = sqlx::query_as::<_, (String, String, String)>(
                "SELECT c.order_id,c.zhibang_number,c.zhibang_id FROM contract_exports c
                 LEFT JOIN fulfillment_snapshots f ON f.order_id=c.order_id AND f.section='shipment'
                 WHERE c.zhibang_number IS NOT NULL AND c.zhibang_id IS NOT NULL
                   AND COALESCE(f.attempted_at,0) <= ?
                 ORDER BY COALESCE(f.attempted_at,0),c.order_id LIMIT 8",
            )
            .bind(Utc::now().timestamp() - interval.as_secs() as i64)
            .fetch_all(&state.db)
            .await;
            match candidates {
                Ok(orders) => {
                    for (id, number, contract) in orders {
                        if let Err(error) = sync_one(&state, &id, number, contract).await
                            && error.0 != StatusCode::CONFLICT
                        {
                            eprintln!("shipment sync could not record local result ({})", error.0);
                        }
                    }
                }
                Err(error) => eprintln!("shipment sync could not load local orders: {error}"),
            }
            tokio::time::sleep(interval).await;
        }
    });
}

#[derive(FromRow)]
struct Stored {
    section: String,
    attempted_at: i64,
    verified_at: Option<i64>,
    source: String,
    entries: Option<String>,
    issue: Option<String>,
}

impl Stored {
    fn output(self, identity: &Identity) -> Result<Value> {
        let mut entries: Vec<Value> = self
            .entries
            .as_deref()
            .map(serde_json::from_str)
            .transpose()?
            .unwrap_or_default();
        if identity.customer().is_some() {
            for entry in &mut entries {
                let item = entry.as_object_mut().expect("serialized fulfillment entry");
                for key in [
                    "id",
                    "number",
                    "title",
                    "preplan_numbers",
                    "approval_status",
                    "contract_ids",
                ] {
                    item.remove(key);
                }
                if let Some(lines) = item.get_mut("lines").and_then(Value::as_array_mut) {
                    for line in lines {
                        let item = line.as_object_mut().expect("serialized fulfillment line");
                        item.remove("id");
                        item.remove("contract_id");
                    }
                }
            }
        }
        let status = if self.issue.is_some() {
            "error"
        } else if self
            .verified_at
            .is_some_and(|at| Utc::now().timestamp() - at > MAX_AGE_SECONDS)
        {
            "stale"
        } else if entries.is_empty() {
            "empty"
        } else {
            "available"
        };
        let mut response = json!({
            "status": status, "entries": entries,
            "verified_at": self.verified_at.and_then(|seconds| DateTime::from_timestamp(seconds, 0)),
        });
        if identity.customer().is_none() {
            response["last_attempt_at"] = json!(DateTime::from_timestamp(self.attempted_at, 0));
            response["issue"] = json!(self.issue);
        }
        Ok(response)
    }
}

pub(super) async fn read(
    identity: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<String>,
) -> Result<Json<Value>> {
    let mut conn = db.acquire().await?;
    let order = read_order(&mut conn, &id, &identity).await?;
    let status = if order.zhibang_number.is_none() {
        "not_linked"
    } else {
        "pending"
    };
    let mut result = json!({"production":{"status":status,"entries":[]},"shipment":{"status":status,"entries":[]}});
    let snapshots =
        sqlx::query_as::<_, Stored>("SELECT * FROM fulfillment_snapshots WHERE order_id=?")
            .bind(&id)
            .fetch_all(&mut *conn)
            .await?;
    for snapshot in snapshots {
        let section = snapshot.section.clone();
        result[section] = snapshot.output(&identity)?;
    }
    Ok(Json(result))
}

pub(super) fn routes() -> axum::routing::MethodRouter<super::AppState> {
    axum::routing::get(read).post(import)
}
