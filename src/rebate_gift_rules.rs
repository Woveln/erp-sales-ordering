use super::{AppState, Error, Identity, Result, local_time, policy_remarks, rebate_types, rules};
use axum::{
    Json,
    extract::{FromRequest, Path, Query, Request, State},
    http::StatusCode,
    response::{IntoResponse, Response},
};
use chrono::NaiveDate;
use serde::{Deserialize, Serialize, de::DeserializeOwned};
use sqlx::{FromRow, SqliteConnection, SqlitePool};
use std::collections::{HashMap, HashSet};
use uuid::Uuid;

/// 严格 JSON 提取器：把 axum 默认的英文 422/400 反序列化错误映射成中文 400。
/// 拆分档位等结构由强类型字段解析，`quantity: 1.5` 这类错误必须返回可读中文
/// 400，而不是英文 422（约定见 item 46 设计 §2/§5）。
pub(super) struct StrictJson<T>(pub(super) T);

impl<S, T> FromRequest<S> for StrictJson<T>
where
    S: Send + Sync,
    T: DeserializeOwned,
{
    type Rejection = Error;

    async fn from_request(request: Request, state: &S) -> Result<Self> {
        let Json(value) = Json::<T>::from_request(request, state)
            .await
            .map_err(|rejection| {
                Error(
                    StatusCode::BAD_REQUEST,
                    format!("请求体格式不正确：{}", rejection.body_text()).into(),
                )
            })?;
        Ok(StrictJson(value))
    }
}

/// 聚合端点专用严格提取器：结构拒绝只回固定中文提示，不透出英文 serde 诊断。
/// 旧 `StrictJson` 保持原行为（其它接口不变）；新端点用这个。
pub(super) struct PolicyJson<T>(pub(super) T);

impl<S, T> FromRequest<S> for PolicyJson<T>
where
    S: Send + Sync,
    T: DeserializeOwned,
{
    type Rejection = Error;

    async fn from_request(request: Request, state: &S) -> Result<Self> {
        let Json(value) = Json::<T>::from_request(request, state)
            .await
            .map_err(|_| Error::bad("请求体格式不正确，请核对字段名称与数据类型后重试"))?;
        Ok(PolicyJson(value))
    }
}

pub(super) const SOURCE_CUSTOMER_PRODUCT: &str = "customer_product";
pub(super) const SOURCE_CUSTOMER_ALL: &str = "customer_default";
pub(super) const SOURCE_CATEGORY: &str = "category_default";
pub(super) const SOURCE_GIFT_CUSTOMER: &str = "customer_product";
pub(super) const SOURCE_GIFT_ALL: &str = "product_default";

/// 拆分档位的一段：同一档位的赠品按此分段生成多行，各写自己的业务类型。
#[derive(Clone, Deserialize, Serialize, PartialEq)]
pub(super) struct GiftSplit {
    pub(super) quantity: i64,
    pub(super) business_type: String,
}

#[derive(Clone, Deserialize, Serialize, PartialEq)]
pub(super) struct Tier {
    pub(super) buy_quantity: i64,
    pub(super) gift_product_id: i64,
    pub(super) gift_quantity: i64,
    pub(super) label: String,
    #[serde(default)]
    pub(super) repeat: bool,
    #[serde(default)]
    pub(super) max_uses: Option<i64>,
    /// 买入数量的单位；为空表示任意单位（旧规则行为）。
    #[serde(default)]
    pub(super) buy_unit_id: Option<i64>,
    /// 赠品行的单位；为空表示赠品商品的默认单位（旧规则行为）。
    #[serde(default)]
    pub(super) gift_unit_id: Option<i64>,
    /// 拆分明细：缺省/null 等同未拆分旧档；显式时 2–10 段、合计等于 gift_quantity。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(super) split: Option<Vec<GiftSplit>>,
}

impl Tier {
    fn validate(&mut self) -> Result<()> {
        self.label = self.label.trim().to_owned();
        if !rules::valid_id(self.gift_product_id)
            || !(1..=100_000).contains(&self.buy_quantity)
            || !(1..=100_000).contains(&self.gift_quantity)
            || self
                .max_uses
                .is_some_and(|cap| !self.repeat || !(1..=100_000).contains(&cap))
            || !(1..=120).contains(&self.label.chars().count())
            || self.label.chars().any(char::is_control)
            || self.buy_unit_id.is_some_and(|unit_id| unit_id <= 0)
            || self.gift_unit_id.is_some_and(|unit_id| unit_id <= 0)
        {
            return Err(Error::bad("档位数量、赠品、单位、名称或上限无效"));
        }
        if let Some(split) = self.split.as_mut() {
            if !(2..=10).contains(&split.len()) {
                return Err(Error::bad("拆分档位须为 2 至 10 段"));
            }
            let mut total: i64 = 0;
            for segment in split.iter_mut() {
                // 控制字符在 trim 之前拒绝："\n赠送\t" 不能静默 trim 成「赠送」通过，
                // 否则报文里被静默改写、合同 4102 写入的值与页面展示不一致。
                if segment.business_type.chars().any(char::is_control) {
                    return Err(Error::bad("拆分档位每段业务类型不含控制字符，请重新选择"));
                }
                segment.business_type = segment.business_type.trim().to_owned();
                if segment.quantity < 1
                    || segment.business_type.is_empty()
                    || segment.business_type.chars().count() > 50
                {
                    return Err(Error::bad(
                        "拆分档位每段数量须为正整数，业务类型须为 1 至 50 字且不含控制字符",
                    ));
                }
                total = total
                    .checked_add(segment.quantity)
                    .ok_or_else(|| Error::bad("拆分档位数量合计须等于赠送数量"))?;
            }
            if total != self.gift_quantity {
                return Err(Error::bad("拆分档位数量合计须等于赠送数量"));
            }
        }
        Ok(())
    }
}

pub(super) fn checked_tiers(tiers: &mut [Tier]) -> Result<()> {
    if tiers.len() > 25 {
        return Err(Error::bad("同一商品最多 25 个搭赠档位"));
    }
    tiers.sort_by_key(|tier| (tier.buy_unit_id, tier.buy_quantity));
    let mut last = None;
    for tier in tiers.iter_mut() {
        tier.validate()?;
        // 同一单位下门槛不能重复；不同单位各自的档位互不冲突。
        let key = (tier.buy_unit_id, tier.buy_quantity);
        if last == Some(key) {
            return Err(Error::bad("同一单位下买入门槛不能重复"));
        }
        last = Some(key);
    }
    Ok(())
}

fn parse_date(value: Option<String>, label: &str) -> Result<Option<NaiveDate>> {
    let Some(value) = value else { return Ok(None) };
    let value = value.trim();
    if value.is_empty() {
        return Ok(None);
    }
    NaiveDate::parse_from_str(value, "%Y-%m-%d")
        .ok()
        .filter(|day| day.format("%Y-%m-%d").to_string() == value)
        .map(Some)
        .ok_or_else(|| Error::bad(&format!("{label}须为 YYYY-MM-DD 格式的有效日期")))
}

fn checked_dates(starts_on: Option<NaiveDate>, ends_on: Option<NaiveDate>) -> Result<()> {
    if matches!((starts_on, ends_on), (Some(start), Some(end)) if start > end) {
        return Err(Error::bad("生效日期不能晚于截止日期"));
    }
    Ok(())
}

fn active(enabled: bool, starts_on: Option<&str>, ends_on: Option<&str>, day: &str) -> bool {
    enabled && starts_on.is_none_or(|start| start <= day) && ends_on.is_none_or(|end| end >= day)
}

fn enabled_by_default() -> bool {
    true
}

#[derive(Serialize)]
pub(super) struct RebateSave {
    pub(super) scope: String,
    pub(super) category: Option<String>,
    pub(super) customer_id: Option<i64>,
    pub(super) product_id: Option<i64>,
    pub(super) unit_id: Option<i64>,
    pub(super) type_id: i64,
    pub(super) rate_bps: i64,
    pub(super) per_unit_cents: Option<i64>,
    pub(super) enabled: bool,
    pub(super) starts_on: Option<NaiveDate>,
    pub(super) ends_on: Option<NaiveDate>,
}

pub(super) fn checked_rebate(input: &RebateSave) -> Result<()> {
    let category = input.category.as_deref().map(str::trim).unwrap_or_default();
    let coordinate_ok = match input.scope.as_str() {
        "category" => {
            !category.is_empty()
                && category.chars().count() <= 120
                && !category.chars().any(char::is_control)
                && input.customer_id.is_none()
                && input.product_id.is_none()
        }
        "customer_all" => {
            category.is_empty()
                && input.customer_id.is_some_and(rules::valid_id)
                && input.product_id.is_none()
        }
        "customer_product" => {
            category.is_empty()
                && input.customer_id.is_some_and(rules::valid_id)
                && input.product_id.is_some_and(rules::valid_id)
        }
        _ => false,
    };
    if !coordinate_ok {
        return Err(Error::bad("返利规则的适用范围与客户/商品/类别不匹配"));
    }
    if input.unit_id.is_some_and(|unit_id| unit_id <= 0) {
        return Err(Error::bad("返利规则的单位无效"));
    }
    // 只有「按客户指定商品」才有单位维度；客户全体/客户类别规则带单位会被忽略，
    // 反而造成行级与整单返利口径不一致，这里直接拒绝，不给静默丢弃的机会。
    if input.unit_id.is_some() && input.scope != "customer_product" {
        return Err(Error::bad("只有按客户指定商品的返利规则可以绑定销售单位"));
    }
    if !(0..=10_000).contains(&input.rate_bps) {
        return Err(Error::bad("返利比例应为 0% 至 100%"));
    }
    if let Some(amount) = input.per_unit_cents
        && (input.rate_bps != 0 || !(0..=1_000_000).contains(&amount))
    {
        return Err(Error::bad(
            "每单位返利应为 0 至 10000 元，并且不能同时设置比例",
        ));
    }
    if input.scope != "customer_product"
        && (input.type_id != rebate_types::NORMAL || input.per_unit_cents.is_some())
    {
        return Err(Error::bad(
            "客户类别和客户全部商品只支持正常返利的成交额比例",
        ));
    }
    checked_dates(input.starts_on, input.ends_on)
}

pub(super) async fn upsert_rebate(
    conn: &mut SqliteConnection,
    input: RebateSave,
    actor: &str,
    source: &str,
) -> Result<i64> {
    checked_rebate(&input)?;
    let known: i64 = sqlx::query_scalar("SELECT count(*) FROM rebate_types WHERE id=?")
        .bind(input.type_id)
        .fetch_one(&mut *conn)
        .await?;
    if known == 0 {
        return Err(Error::bad("返利种类不存在"));
    }
    let category = input.category.as_deref().map(str::trim);
    let existing: Option<(i64, i64)> = match input.scope.as_str() {
        "category" => {
            sqlx::query_as(
                "SELECT id,version FROM rebate_rules WHERE scope='category' AND category=? AND type_id=?
                 AND COALESCE(unit_id,0)=COALESCE(?,0)",
            )
            .bind(category)
            .bind(input.type_id)
            .bind(input.unit_id)
            .fetch_optional(&mut *conn)
            .await?
        }
        "customer_all" => {
            sqlx::query_as(
                "SELECT id,version FROM rebate_rules WHERE scope='customer_all' AND customer_id=? AND type_id=?
                 AND COALESCE(unit_id,0)=COALESCE(?,0)",
            )
            .bind(input.customer_id)
            .bind(input.type_id)
            .bind(input.unit_id)
            .fetch_optional(&mut *conn)
            .await?
        }
        _ => {
            sqlx::query_as(
                "SELECT id,version FROM rebate_rules WHERE scope='customer_product' AND customer_id=? AND product_id=? AND type_id=?
                 AND COALESCE(unit_id,0)=COALESCE(?,0)",
            )
            .bind(input.customer_id)
            .bind(input.product_id)
            .bind(input.type_id)
            .bind(input.unit_id)
            .fetch_optional(&mut *conn)
            .await?
        }
    };
    let starts_on = input.starts_on.map(|day| day.to_string());
    let ends_on = input.ends_on.map(|day| day.to_string());
    let now = local_time().to_rfc3339();
    let (id, version) = match existing {
        Some((id, version)) => {
            sqlx::query(
                "UPDATE rebate_rules SET category=?,customer_id=?,product_id=?,unit_id=?,rate_bps=?,per_unit_cents=?,
                 enabled=?,starts_on=?,ends_on=?,version=?,source=?,updated_by=?,updated_at=? WHERE id=?",
            )
            .bind(category)
            .bind(input.customer_id)
            .bind(input.product_id)
            .bind(input.unit_id)
            .bind(input.rate_bps)
            .bind(input.per_unit_cents)
            .bind(input.enabled)
            .bind(&starts_on)
            .bind(&ends_on)
            .bind(version + 1)
            .bind(source)
            .bind(actor)
            .bind(&now)
            .bind(id)
            .execute(&mut *conn)
            .await?;
            (id, version + 1)
        }
        None => {
            let id: i64 = sqlx::query_scalar(
                "INSERT INTO rebate_rules(scope,category,customer_id,product_id,unit_id,type_id,rate_bps,per_unit_cents,
                 enabled,starts_on,ends_on,version,source,updated_by,updated_at)
                 VALUES (?,?,?,?,?,?,?,?,?,?,?,1,?,?,?) RETURNING id",
            )
            .bind(&input.scope)
            .bind(category)
            .bind(input.customer_id)
            .bind(input.product_id)
            .bind(input.unit_id)
            .bind(input.type_id)
            .bind(input.rate_bps)
            .bind(input.per_unit_cents)
            .bind(input.enabled)
            .bind(&starts_on)
            .bind(&ends_on)
            .bind(source)
            .bind(actor)
            .bind(&now)
            .fetch_one(&mut *conn)
            .await?;
            (id, 1)
        }
    };
    audit(
        conn,
        "rebate",
        id,
        version,
        "save",
        &serde_json::json!({
            "scope": input.scope,
            "category": category,
            "customer_id": input.customer_id,
            "product_id": input.product_id,
            "unit_id": input.unit_id,
            "type_id": input.type_id,
            "rate_bps": input.rate_bps,
            "per_unit_cents": input.per_unit_cents,
            "enabled": input.enabled,
            "starts_on": starts_on,
            "ends_on": ends_on,
        })
        .to_string(),
        actor,
    )
    .await?;
    Ok(id)
}

#[derive(Serialize)]
pub(super) struct GiftSave {
    pub(super) scope: String,
    pub(super) customer_id: Option<i64>,
    pub(super) product_id: i64,
    pub(super) no_auto_gift: bool,
    pub(super) enabled: bool,
    pub(super) starts_on: Option<NaiveDate>,
    pub(super) ends_on: Option<NaiveDate>,
    pub(super) tiers: Vec<Tier>,
}

pub(super) fn checked_gift(input: &mut GiftSave) -> Result<()> {
    match input.scope.as_str() {
        "all" if input.customer_id.is_none() => {}
        "customer" if input.customer_id.is_some_and(rules::valid_id) => {}
        _ => return Err(Error::bad("搭赠规则的适用范围与客户不匹配")),
    }
    if !rules::valid_id(input.product_id) {
        return Err(Error::bad("请输入有效的销售商品 ID"));
    }
    if input.no_auto_gift {
        if !input.tiers.is_empty() {
            return Err(Error::bad("选择不自动搭赠时不能设置档位"));
        }
    } else if input.tiers.is_empty() {
        return Err(Error::bad("启用自动搭赠时需设置 1 至 25 个档位"));
    }
    checked_tiers(&mut input.tiers)?;
    checked_dates(input.starts_on, input.ends_on)
}

/// 档位是否带拆分明细。
pub(super) fn tier_has_split(tier: &Tier) -> bool {
    tier.split.as_ref().is_some_and(|split| !split.is_empty())
}

/// 一组档位里全部拆分段的业务类型（去首尾空白、按出现顺序去重）。
pub(super) fn split_business_types(tiers: &[Tier]) -> Vec<String> {
    let mut values: Vec<String> = Vec::new();
    for tier in tiers {
        if let Some(split) = &tier.split {
            for segment in split {
                let value = segment.business_type.trim().to_owned();
                if !value.is_empty() && !values.contains(&value) {
                    values.push(value);
                }
            }
        }
    }
    values
}

fn tiers_have_split(tiers_json: &str) -> bool {
    serde_json::from_str::<Vec<Tier>>(tiers_json)
        .map(|tiers| tiers.iter().any(tier_has_split))
        .unwrap_or(false)
}

/// 旧入口坐标保护：该坐标已存拆分档位时，旧 JSON/DELETE 不能覆盖或删除，返回 409。
pub(super) async fn coord_has_split(
    conn: &mut SqliteConnection,
    scope: &str,
    customer_id: Option<i64>,
    product_id: i64,
) -> Result<bool> {
    let tiers_json: Option<String> = if scope == "all" {
        sqlx::query_scalar(
            "SELECT tiers_json FROM gift_rules_v2 WHERE scope='all' AND product_id=?",
        )
        .bind(product_id)
        .fetch_optional(&mut *conn)
        .await?
    } else {
        sqlx::query_scalar(
            "SELECT tiers_json FROM gift_rules_v2 WHERE scope='customer' AND customer_id=? AND product_id=?",
        )
        .bind(customer_id)
        .bind(product_id)
        .fetch_optional(&mut *conn)
        .await?
    };
    Ok(tiers_json.as_deref().is_some_and(tiers_have_split))
}

/// 旧入口写入前检查：命中拆分坐标整批返回 409，提示转到「优惠与规则」操作。
pub(super) async fn require_no_split_at_coord(
    conn: &mut SqliteConnection,
    scope: &str,
    customer_id: Option<i64>,
    product_id: i64,
) -> Result<()> {
    if coord_has_split(conn, scope, customer_id, product_id).await? {
        return Err(Error::conflict(
            "该商品已有拆分搭赠规则，请到「优惠与规则」中操作",
        ));
    }
    Ok(())
}

pub(super) async fn upsert_gift(
    conn: &mut SqliteConnection,
    mut input: GiftSave,
    actor: &str,
    source: &str,
) -> Result<i64> {
    checked_gift(&mut input)?;
    let existing: Option<(i64, i64)> = if input.scope == "all" {
        sqlx::query_as("SELECT id,version FROM gift_rules_v2 WHERE scope='all' AND product_id=?")
            .bind(input.product_id)
            .fetch_optional(&mut *conn)
            .await?
    } else {
        sqlx::query_as(
            "SELECT id,version FROM gift_rules_v2 WHERE scope='customer' AND customer_id=? AND product_id=?",
        )
        .bind(input.customer_id)
        .bind(input.product_id)
        .fetch_optional(&mut *conn)
        .await?
    };
    let tiers_json = serde_json::to_string(&input.tiers)?;
    let starts_on = input.starts_on.map(|day| day.to_string());
    let ends_on = input.ends_on.map(|day| day.to_string());
    let now = local_time().to_rfc3339();
    let (id, version) = match existing {
        Some((id, version)) => {
            sqlx::query(
                "UPDATE gift_rules_v2 SET no_auto_gift=?,tiers_json=?,enabled=?,starts_on=?,ends_on=?,
                 version=?,source=?,updated_by=?,updated_at=? WHERE id=?",
            )
            .bind(input.no_auto_gift)
            .bind(&tiers_json)
            .bind(input.enabled)
            .bind(&starts_on)
            .bind(&ends_on)
            .bind(version + 1)
            .bind(source)
            .bind(actor)
            .bind(&now)
            .bind(id)
            .execute(&mut *conn)
            .await?;
            (id, version + 1)
        }
        None => {
            let id: i64 = sqlx::query_scalar(
                "INSERT INTO gift_rules_v2(scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,
                 starts_on,ends_on,version,source,updated_by,updated_at)
                 VALUES (?,?,?,?,?,?,?,?,1,?,?,?) RETURNING id",
            )
            .bind(&input.scope)
            .bind(input.customer_id)
            .bind(input.product_id)
            .bind(input.no_auto_gift)
            .bind(&tiers_json)
            .bind(input.enabled)
            .bind(&starts_on)
            .bind(&ends_on)
            .bind(source)
            .bind(actor)
            .bind(&now)
            .fetch_one(&mut *conn)
            .await?;
            (id, 1)
        }
    };
    audit(
        conn,
        "gift",
        id,
        version,
        "save",
        &serde_json::json!({
            "scope": input.scope,
            "customer_id": input.customer_id,
            "product_id": input.product_id,
            "no_auto_gift": input.no_auto_gift,
            "enabled": input.enabled,
            "starts_on": starts_on,
            "ends_on": ends_on,
            "tiers": input.tiers,
        })
        .to_string(),
        actor,
    )
    .await?;
    Ok(id)
}

async fn audit(
    conn: &mut SqliteConnection,
    kind: &str,
    rule_id: i64,
    version: i64,
    action: &str,
    payload: &str,
    actor: &str,
) -> Result<()> {
    sqlx::query(
        "INSERT INTO rule_audit(kind,rule_id,version,action,payload,actor,created_at) VALUES (?,?,?,?,?,?,?)",
    )
    .bind(kind)
    .bind(rule_id)
    .bind(version)
    .bind(action)
    .bind(payload)
    .bind(actor)
    .bind(local_time().to_rfc3339())
    .execute(conn)
    .await?;
    Ok(())
}

pub(super) async fn delete_rebate(conn: &mut SqliteConnection, id: i64, actor: &str) -> Result<()> {
    let row: Option<(i64, String, i64)> =
        sqlx::query_as("SELECT id,scope,version FROM rebate_rules WHERE id=?")
            .bind(id)
            .fetch_optional(&mut *conn)
            .await?;
    let Some((id, scope, version)) = row else {
        return Err(Error::missing("返利规则不存在"));
    };
    sqlx::query("DELETE FROM rebate_rules WHERE id=?")
        .bind(id)
        .execute(&mut *conn)
        .await?;
    audit(
        conn,
        "rebate",
        id,
        version,
        "delete",
        &serde_json::json!({"scope": scope}).to_string(),
        actor,
    )
    .await
}

pub(super) async fn delete_gift(conn: &mut SqliteConnection, id: i64, actor: &str) -> Result<()> {
    let row: Option<(i64, String, i64)> =
        sqlx::query_as("SELECT id,scope,version FROM gift_rules_v2 WHERE id=?")
            .bind(id)
            .fetch_optional(&mut *conn)
            .await?;
    let Some((id, scope, version)) = row else {
        return Err(Error::missing("搭赠规则不存在"));
    };
    sqlx::query("DELETE FROM gift_rules_v2 WHERE id=?")
        .bind(id)
        .execute(&mut *conn)
        .await?;
    audit(
        conn,
        "gift",
        id,
        version,
        "delete",
        &serde_json::json!({"scope": scope}).to_string(),
        actor,
    )
    .await
}

pub(super) async fn remove_customer_product(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: i64,
) -> Result<()> {
    sqlx::query(
        "DELETE FROM gift_rules_v2 WHERE scope='customer' AND customer_id=? AND product_id=?",
    )
    .bind(customer_id)
    .bind(product_id)
    .execute(&mut *conn)
    .await?;
    sqlx::query(
        "DELETE FROM rebate_rules WHERE scope='customer_product' AND customer_id=? AND product_id=? AND type_id=1",
    )
    .bind(customer_id)
    .bind(product_id)
    .execute(&mut *conn)
    .await?;
    Ok(())
}

#[derive(Clone)]
pub(super) struct RebateHit {
    pub(super) rate_bps: i64,
    pub(super) per_unit_cents: Option<i64>,
    /// 规则绑定的销售单位；为空表示全部单位。
    pub(super) unit_id: Option<i64>,
    pub(super) source: String,
}

pub(super) struct RebateResolution {
    /// 与传入的明细行一一对应：该行命中的 返利种类 → 返利规则。
    pub(super) lines: Vec<HashMap<i64, RebateHit>>,
    /// 客户全部/客户类别兜底比例，仅用于快照表头的整单返利比例。
    pub(super) fallback_bps: i64,
}

#[derive(FromRow)]
struct RebateRecord {
    scope: String,
    rate_bps: i64,
    per_unit_cents: Option<i64>,
    unit_id: Option<i64>,
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
    product_id: Option<i64>,
    type_id: i64,
}

/// 按明细行解析返利规则：规则绑定的单位必须与行的销售单位一致，
/// 未绑定单位（旧规则）对任何单位都生效；匹配只看同单位数量，不做单位换算。
pub(super) async fn resolve_rebates(
    conn: &mut SqliteConnection,
    customer_id: i64,
    category: Option<&str>,
    items: &[(i64, i64)],
    day: NaiveDate,
) -> Result<RebateResolution> {
    let day = day.to_string();
    let rows = sqlx::query_as::<_, RebateRecord>(
        "SELECT scope,rate_bps,per_unit_cents,unit_id,enabled,starts_on,ends_on,product_id,type_id
         FROM rebate_rules
         WHERE (scope='customer_product' AND customer_id=?)
             OR (scope='customer_all' AND customer_id=? AND type_id=1)
             OR (scope='category' AND category=? AND type_id=1)",
    )
    .bind(customer_id)
    .bind(customer_id)
    .bind(category)
    .fetch_all(&mut *conn)
    .await?;
    let mut scoped: HashMap<i64, Vec<&RebateRecord>> = HashMap::new();
    let mut customer_all = None;
    let mut category_rule = None;
    for row in &rows {
        if !active(
            row.enabled,
            row.starts_on.as_deref(),
            row.ends_on.as_deref(),
            &day,
        ) {
            continue;
        }
        match row.scope.as_str() {
            "customer_product" => {
                if let Some(product_id) = row.product_id {
                    scoped.entry(product_id).or_default().push(row);
                }
            }
            "customer_all" => customer_all = customer_all.or(Some(row)),
            _ => category_rule = category_rule.or(Some(row)),
        }
    }
    let fallback = customer_all.or(category_rule);
    let fallback_bps = fallback.map_or(0, |row| row.rate_bps);
    let mut lines = Vec::with_capacity(items.len());
    for (product_id, unit_id) in items {
        let mut entries: HashMap<i64, RebateHit> = HashMap::new();
        for row in scoped
            .get(product_id)
            .map(Vec::as_slice)
            .unwrap_or_default()
        {
            if row.unit_id.is_some_and(|rule_unit| rule_unit != *unit_id) {
                continue;
            }
            // 同一返利种类同时存在「指定单位」和「全部单位」两条规则时，指定单位优先。
            let keep_specific = match entries.get(&row.type_id) {
                Some(existing) => existing.unit_id.is_none() && row.unit_id.is_some(),
                None => true,
            };
            if keep_specific {
                entries.insert(row.type_id, rebate_hit(row, SOURCE_CUSTOMER_PRODUCT));
            }
        }
        if !entries.contains_key(&rebate_types::NORMAL)
            && let Some(row) = fallback
        {
            entries.insert(
                rebate_types::NORMAL,
                rebate_hit(
                    row,
                    if row.scope == "category" {
                        SOURCE_CATEGORY
                    } else {
                        SOURCE_CUSTOMER_ALL
                    },
                ),
            );
        }
        lines.push(entries);
    }
    Ok(RebateResolution {
        lines,
        fallback_bps,
    })
}

fn rebate_hit(row: &RebateRecord, source: &str) -> RebateHit {
    RebateHit {
        rate_bps: row.rate_bps,
        per_unit_cents: row.per_unit_cents,
        unit_id: row.unit_id,
        source: source.into(),
    }
}

#[derive(Clone)]
pub(super) struct GiftHit {
    /// 命中的规则行 ID：同一商品的多条规则各生成一行赠品时，用它区分行标识。
    pub(super) rule_id: i64,
    pub(super) label: String,
    pub(super) buy_quantity: i64,
    pub(super) gift_product_id: i64,
    pub(super) gift_quantity: i64,
    pub(super) repeat: bool,
    pub(super) max_uses: Option<i64>,
    /// 赠品行使用的单位；为空表示赠品商品的默认单位。
    pub(super) gift_unit_id: Option<i64>,
    /// 命中档位的拆分明细（未拆分旧档为 None）；试算按段生成赠品行。
    pub(super) split: Option<Vec<GiftSplit>>,
    pub(super) source: String,
}

#[derive(FromRow)]
struct GiftRecord {
    id: i64,
    scope: String,
    product_id: i64,
    no_auto_gift: bool,
    tiers_json: String,
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
}

/// 按明细行（商品、销售单位、数量）解析搭赠档位：绑定了买入单位的档位只在该单位的行上命中，
/// 未绑定单位的旧档位仍然对任何单位生效；不做单位换算。
/// 元组的第 4 项表示该行是否参与搭赠：只有业务类型「正常」的行为 true，
/// 其它类型既不生成搭赠，也不把自己的数量计入门槛。
///
/// 同一商品可能同时命中「指定客户」和「所有客户」两条规则：两条各自命中就各返回
/// 一个命中（每条规则内部仍只取命中的最高档），调用方按命中逐条生成赠品行。
/// 指定客户规则设置「不自动搭赠」时仍整组阻断通用规则；客户规则有效但未达门槛时
/// 通用规则照常生效。
pub(super) async fn resolve_gifts(
    conn: &mut SqliteConnection,
    customer_id: i64,
    items: &[(i64, i64, i64, bool)],
    day: NaiveDate,
) -> Result<Vec<Vec<GiftHit>>> {
    let mut result = vec![Vec::new(); items.len()];
    if items.is_empty() {
        return Ok(result);
    }
    let day = day.to_string();
    let mut ids = items.iter().map(|(id, _, _, _)| *id).collect::<Vec<_>>();
    ids.sort_unstable();
    ids.dedup();
    let mut query = sqlx::QueryBuilder::new(
        "SELECT id,scope,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on
         FROM gift_rules_v2 WHERE product_id IN (",
    );
    let mut separated = query.separated(",");
    for id in &ids {
        separated.push_bind(*id);
    }
    separated.push_unseparated(") AND (scope='all' OR (scope='customer' AND customer_id=");
    query.push_bind(customer_id);
    query.push("))");
    let rows = query
        .build_query_as::<GiftRecord>()
        .fetch_all(&mut *conn)
        .await?;
    let mut customer: HashMap<i64, &GiftRecord> = HashMap::new();
    let mut all: HashMap<i64, &GiftRecord> = HashMap::new();
    for row in &rows {
        if row.scope == "customer" {
            customer.insert(row.product_id, row);
        } else {
            all.insert(row.product_id, row);
        }
    }
    for (index, (product_id, unit_id, quantity, eligible)) in items.iter().enumerate() {
        if !eligible {
            continue;
        }
        if let Some(row) = customer.get(product_id)
            && active(
                row.enabled,
                row.starts_on.as_deref(),
                row.ends_on.as_deref(),
                &day,
            )
        {
            // 「不自动搭赠」是明确的整组关闭：不再考虑通用规则。
            if row.no_auto_gift {
                continue;
            }
            if let Some(hit) = select_tier(row, *unit_id, *quantity) {
                result[index].push(hit);
            }
        }
        if let Some(row) = all.get(product_id)
            && active(
                row.enabled,
                row.starts_on.as_deref(),
                row.ends_on.as_deref(),
                &day,
            )
            && let Some(hit) = select_tier(row, *unit_id, *quantity)
        {
            result[index].push(hit);
        }
    }
    Ok(result)
}

fn select_tier(row: &GiftRecord, unit_id: i64, quantity: i64) -> Option<GiftHit> {
    if row.no_auto_gift {
        return None;
    }
    let tiers: Vec<Tier> = serde_json::from_str(&row.tiers_json).ok()?;
    tiers
        .iter()
        .filter(|tier| {
            tier.buy_unit_id.is_none_or(|buy_unit| buy_unit == unit_id)
                && tier.buy_quantity <= quantity
        })
        // 同一门槛下，指定单位的档位优先于「全部单位」的档位。
        .max_by_key(|tier| (tier.buy_quantity, tier.buy_unit_id.is_some()))
        .map(|tier| GiftHit {
            rule_id: row.id,
            label: tier.label.clone(),
            buy_quantity: tier.buy_quantity,
            gift_product_id: tier.gift_product_id,
            gift_quantity: tier.gift_quantity,
            repeat: tier.repeat,
            max_uses: tier.max_uses,
            gift_unit_id: tier.gift_unit_id,
            split: tier.split.clone(),
            source: if row.scope == "customer" {
                SOURCE_GIFT_CUSTOMER.into()
            } else {
                SOURCE_GIFT_ALL.into()
            },
        })
}

#[derive(Serialize)]
pub(super) struct RebateRuleRow {
    id: i64,
    scope: String,
    category: Option<String>,
    customer_id: Option<i64>,
    product_id: Option<i64>,
    unit_id: Option<i64>,
    type_id: i64,
    type_name: Option<String>,
    rate_bps: i64,
    per_unit_cents: Option<i64>,
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
    version: i64,
    source: String,
    updated_by: Option<String>,
    updated_at: String,
    customer_name: Option<String>,
    product_name: Option<String>,
}

#[derive(FromRow)]
struct RebateRowRecord {
    id: i64,
    scope: String,
    category: Option<String>,
    customer_id: Option<i64>,
    product_id: Option<i64>,
    unit_id: Option<i64>,
    type_id: i64,
    type_name: Option<String>,
    rate_bps: i64,
    per_unit_cents: Option<i64>,
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
    version: i64,
    source: String,
    updated_by: Option<String>,
    updated_at: String,
}

impl From<RebateRowRecord> for RebateRuleRow {
    fn from(row: RebateRowRecord) -> Self {
        Self {
            id: row.id,
            scope: row.scope,
            category: row.category,
            customer_id: row.customer_id,
            product_id: row.product_id,
            unit_id: row.unit_id,
            type_id: row.type_id,
            type_name: row.type_name,
            rate_bps: row.rate_bps,
            per_unit_cents: row.per_unit_cents,
            enabled: row.enabled,
            starts_on: row.starts_on,
            ends_on: row.ends_on,
            version: row.version,
            source: row.source,
            updated_by: row.updated_by,
            updated_at: row.updated_at,
            customer_name: None,
            product_name: None,
        }
    }
}

#[derive(Serialize)]
pub(super) struct GiftTierRow {
    buy_unit_id: Option<i64>,
    buy_quantity: i64,
    gift_product_id: i64,
    gift_product_name: Option<String>,
    gift_unit_id: Option<i64>,
    gift_quantity: i64,
    label: String,
    repeat: bool,
    max_uses: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    split: Option<Vec<GiftSplit>>,
}

#[derive(Serialize)]
pub(super) struct GiftRuleRow {
    id: i64,
    scope: String,
    customer_id: Option<i64>,
    customer_name: Option<String>,
    product_id: i64,
    product_name: Option<String>,
    no_auto_gift: bool,
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
    tiers: Vec<GiftTierRow>,
    version: i64,
    source: String,
    updated_by: Option<String>,
    updated_at: String,
}

#[derive(FromRow)]
struct GiftRowRecord {
    id: i64,
    scope: String,
    customer_id: Option<i64>,
    product_id: i64,
    no_auto_gift: bool,
    tiers_json: String,
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
    version: i64,
    source: String,
    updated_by: Option<String>,
    updated_at: String,
}

impl GiftRowRecord {
    fn into_row(self) -> Result<GiftRuleRow> {
        let tiers: Vec<Tier> = serde_json::from_str(&self.tiers_json)?;
        Ok(GiftRuleRow {
            id: self.id,
            scope: self.scope,
            customer_id: self.customer_id,
            customer_name: None,
            product_id: self.product_id,
            product_name: None,
            no_auto_gift: self.no_auto_gift,
            enabled: self.enabled,
            starts_on: self.starts_on,
            ends_on: self.ends_on,
            tiers: tiers
                .into_iter()
                .map(|tier| GiftTierRow {
                    buy_unit_id: tier.buy_unit_id,
                    buy_quantity: tier.buy_quantity,
                    gift_product_id: tier.gift_product_id,
                    gift_product_name: None,
                    gift_unit_id: tier.gift_unit_id,
                    gift_quantity: tier.gift_quantity,
                    label: tier.label,
                    repeat: tier.repeat,
                    max_uses: tier.max_uses,
                    split: tier.split.clone(),
                })
                .collect(),
            version: self.version,
            source: self.source,
            updated_by: self.updated_by,
            updated_at: self.updated_at,
        })
    }
}

async fn rebate_row(conn: &mut SqliteConnection, id: i64) -> Result<RebateRuleRow> {
    let row = sqlx::query_as::<_, RebateRowRecord>(
        "SELECT r.id,r.scope,r.category,r.customer_id,r.product_id,r.unit_id,r.type_id,t.name AS type_name,
         r.rate_bps,r.per_unit_cents,r.enabled,r.starts_on,r.ends_on,r.version,r.source,r.updated_by,r.updated_at
         FROM rebate_rules r LEFT JOIN rebate_types t ON t.id=r.type_id WHERE r.id=?",
    )
    .bind(id)
    .fetch_optional(&mut *conn)
    .await?
    .ok_or_else(|| Error::missing("返利规则不存在"))?;
    Ok(row.into())
}

async fn gift_row(conn: &mut SqliteConnection, id: i64) -> Result<GiftRuleRow> {
    sqlx::query_as::<_, GiftRowRecord>(
        "SELECT id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,
         version,source,updated_by,updated_at FROM gift_rules_v2 WHERE id=?",
    )
    .bind(id)
    .fetch_optional(&mut *conn)
    .await?
    .ok_or_else(|| Error::missing("搭赠规则不存在"))?
    .into_row()
}

#[derive(Deserialize, Default)]
pub(super) struct ListQuery {
    scope: Option<String>,
    search: Option<String>,
    enabled: Option<bool>,
}

fn contains(value: &str, query: Option<&str>) -> bool {
    query.is_none_or(|q| value.to_lowercase().contains(&q.trim().to_lowercase()))
}

/// 规则列表里的客户和商品名称取自智邦档案快照；取不到时保持为空，不影响规则本身。
#[derive(Default)]
struct Names {
    customers: HashMap<i64, String>,
    products: HashMap<i64, String>,
}

async fn resolve_names(state: &AppState, customer_ids: &[i64], product_ids: &[i64]) -> Names {
    let mut names = Names::default();
    if customer_ids.is_empty() && product_ids.is_empty() {
        return names;
    }
    for id in customer_ids {
        if let Ok(customers) = state.catalog.customers(Some(*id), "").await
            && let Some(customer) = customers.into_iter().next()
        {
            names.customers.insert(*id, customer.name);
        }
    }
    if product_ids.is_empty() {
        return names;
    }
    // 智邦商品查询按客户取价，需要一个真实客户作为上下文；优先用规则里已解析到的客户，
    // 其次用智邦档案里的第一个客户，最后才退回 0，保证列表能显示商品名称。
    let mut candidates: Vec<i64> = customer_ids
        .iter()
        .copied()
        .filter(|id| names.customers.contains_key(id))
        .take(1)
        .collect();
    if candidates.is_empty()
        && let Ok(customers) = state.catalog.customers(None, "").await
    {
        candidates.extend(customers.iter().take(2).map(|customer| customer.id));
    }
    candidates.push(0);
    let mut missing = product_ids.to_vec();
    for candidate in candidates {
        if missing.is_empty() {
            break;
        }
        if let Ok(products) = state
            .catalog
            .products(candidate, &missing, "", super::catalog::CatalogRead::Cached)
            .await
        {
            for product in products {
                names.products.entry(product.id).or_insert(product.name);
            }
        }
        missing.retain(|id| !names.products.contains_key(id));
    }
    names
}

fn apply_rebate_names(row: &mut RebateRuleRow, names: &Names) {
    row.customer_name = row
        .customer_id
        .and_then(|id| names.customers.get(&id).cloned());
    row.product_name = row
        .product_id
        .and_then(|id| names.products.get(&id).cloned());
}

fn apply_gift_names(row: &mut GiftRuleRow, names: &Names) {
    row.customer_name = row
        .customer_id
        .and_then(|id| names.customers.get(&id).cloned());
    row.product_name = names.products.get(&row.product_id).cloned();
    for tier in &mut row.tiers {
        tier.gift_product_name = names.products.get(&tier.gift_product_id).cloned();
    }
}

pub(super) async fn list_rebates(
    user: Identity,
    State(state): State<AppState>,
    Query(q): Query<ListQuery>,
) -> Result<Json<Vec<RebateRuleRow>>> {
    rules::require_admin(user.clone())?;
    let records = sqlx::query_as::<_, RebateRowRecord>(
        "SELECT r.id,r.scope,r.category,r.customer_id,r.product_id,r.unit_id,r.type_id,t.name AS type_name,
         r.rate_bps,r.per_unit_cents,r.enabled,r.starts_on,r.ends_on,r.version,r.source,r.updated_by,r.updated_at
         FROM rebate_rules r LEFT JOIN rebate_types t ON t.id=r.type_id
         ORDER BY CASE r.scope WHEN 'category' THEN 0 WHEN 'customer_all' THEN 1 ELSE 2 END,
         r.category,r.customer_id,r.product_id,r.type_id",
    )
    .fetch_all(&state.db)
    .await?;
    let customer_ids = distinct_ids(records.iter().filter_map(|row| row.customer_id));
    let product_ids = distinct_ids(records.iter().filter_map(|row| row.product_id));
    let names = resolve_names(&state, &customer_ids, &product_ids).await;
    let rows = records
        .into_iter()
        .map(|record| {
            let mut row = RebateRuleRow::from(record);
            apply_rebate_names(&mut row, &names);
            row
        })
        .filter(|row| {
            q.scope.as_deref().is_none_or(|scope| row.scope == scope)
                && q.enabled.is_none_or(|enabled| row.enabled == enabled)
                && contains(
                    &format!(
                        "{} {} {} {} {} {} {}",
                        row.category.as_deref().unwrap_or_default(),
                        row.customer_id.unwrap_or_default(),
                        row.customer_name.as_deref().unwrap_or_default(),
                        row.product_id.unwrap_or_default(),
                        row.product_name.as_deref().unwrap_or_default(),
                        row.type_name.as_deref().unwrap_or_default(),
                        row.scope
                    ),
                    q.search.as_deref(),
                )
        })
        .collect();
    Ok(Json(rows))
}

fn distinct_ids(ids: impl Iterator<Item = i64>) -> Vec<i64> {
    let mut ids = ids.collect::<Vec<_>>();
    ids.sort_unstable();
    ids.dedup();
    ids
}

pub(super) async fn list_gifts(
    user: Identity,
    State(state): State<AppState>,
    Query(q): Query<ListQuery>,
) -> Result<Json<Vec<GiftRuleRow>>> {
    rules::require_admin(user.clone())?;
    let records = sqlx::query_as::<_, GiftRowRecord>(
        "SELECT id,scope,customer_id,product_id,no_auto_gift,tiers_json,enabled,starts_on,ends_on,
         version,source,updated_by,updated_at FROM gift_rules_v2
         ORDER BY CASE scope WHEN 'all' THEN 0 ELSE 1 END,customer_id,product_id",
    )
    .fetch_all(&state.db)
    .await?;
    let mut rows = records
        .into_iter()
        .map(GiftRowRecord::into_row)
        .collect::<Result<Vec<_>>>()?;
    let customer_ids = distinct_ids(rows.iter().filter_map(|row| row.customer_id));
    let product_ids = distinct_ids(rows.iter().flat_map(|row| {
        std::iter::once(row.product_id).chain(row.tiers.iter().map(|tier| tier.gift_product_id))
    }));
    let names = resolve_names(&state, &customer_ids, &product_ids).await;
    for row in &mut rows {
        apply_gift_names(row, &names);
    }
    rows.retain(|row| {
        q.scope.as_deref().is_none_or(|scope| row.scope == scope)
            && q.enabled.is_none_or(|enabled| row.enabled == enabled)
            && contains(
                &format!(
                    "{} {} {} {} {}",
                    row.customer_id.unwrap_or_default(),
                    row.customer_name.as_deref().unwrap_or_default(),
                    row.product_id,
                    row.product_name.as_deref().unwrap_or_default(),
                    row.tiers
                        .iter()
                        .map(|tier| format!(
                            "{} {}",
                            tier.label,
                            tier.gift_product_name.as_deref().unwrap_or_default()
                        ))
                        .collect::<Vec<_>>()
                        .join(" ")
                ),
                q.search.as_deref(),
            )
    });
    Ok(Json(rows))
}

#[derive(Deserialize)]
pub(super) struct RebateInput {
    scope: String,
    category: Option<String>,
    customer_id: Option<i64>,
    product_id: Option<i64>,
    unit_id: Option<i64>,
    type_id: i64,
    rate_bps: i64,
    per_unit_cents: Option<i64>,
    #[serde(default = "enabled_by_default")]
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
}

pub(super) async fn save_rebate(
    user: Identity,
    State(state): State<AppState>,
    Json(input): Json<RebateInput>,
) -> Result<Json<RebateRuleRow>> {
    rules::require_admin(user.clone())?;
    let save = RebateSave {
        scope: input.scope,
        category: input.category,
        customer_id: input.customer_id,
        product_id: input.product_id,
        unit_id: input.unit_id,
        type_id: input.type_id,
        rate_bps: input.rate_bps,
        per_unit_cents: input.per_unit_cents,
        enabled: input.enabled,
        starts_on: parse_date(input.starts_on, "生效日期")?,
        ends_on: parse_date(input.ends_on, "截止日期")?,
    };
    // 单条保存是「读现有版本 + 写新版本 + 审计」多条语句，包进短写事务（BEGIN IMMEDIATE），
    // 避免与聚合端点或其它入口交错后生成重复版本/错位审计。名称回填在释放连接后做。
    let mut row = {
        let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
        let id = upsert_rebate(&mut tx, save, &user.username, "manual").await?;
        let row = rebate_row(&mut tx, id).await?;
        tx.commit().await?;
        row
    };
    let customer_ids = row.customer_id.into_iter().collect::<Vec<_>>();
    let product_ids = row.product_id.into_iter().collect::<Vec<_>>();
    let names = resolve_names(&state, &customer_ids, &product_ids).await;
    apply_rebate_names(&mut row, &names);
    Ok(Json(row))
}

#[derive(Deserialize)]
pub(super) struct GiftInput {
    scope: String,
    customer_id: Option<i64>,
    product_id: i64,
    #[serde(default)]
    no_auto_gift: bool,
    #[serde(default = "enabled_by_default")]
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
    #[serde(default)]
    tiers: Vec<Tier>,
}

pub(super) async fn save_gift(
    user: Identity,
    State(state): State<AppState>,
    StrictJson(input): StrictJson<GiftInput>,
) -> Result<Json<GiftRuleRow>> {
    rules::require_admin(user.clone())?;
    let mut save = GiftSave {
        scope: input.scope,
        customer_id: input.customer_id,
        product_id: input.product_id,
        no_auto_gift: input.no_auto_gift,
        enabled: input.enabled,
        starts_on: parse_date(input.starts_on, "生效日期")?,
        ends_on: parse_date(input.ends_on, "截止日期")?,
        tiers: input.tiers,
    };
    // 先做结构校验（trim 拆分业务类型），再在获取写连接前做启用状态的选项成员校验；
    // 该 helper 会经连接池读写 system_settings，持有写连接时调用可能耗尽连接池。
    checked_gift(&mut save)?;
    super::validate_gift_split_options(&state, &save.tiers, save.enabled).await?;
    // 单条保存同样是读现有版本 + 写 + 审计的多语句，包进短写事务。
    let mut row = {
        let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
        let id = upsert_gift(&mut tx, save, &user.username, "manual").await?;
        let row = gift_row(&mut tx, id).await?;
        tx.commit().await?;
        row
    };
    let customer_ids = row.customer_id.into_iter().collect::<Vec<_>>();
    let product_ids = distinct_ids(
        std::iter::once(row.product_id).chain(row.tiers.iter().map(|tier| tier.gift_product_id)),
    );
    let names = resolve_names(&state, &customer_ids, &product_ids).await;
    apply_gift_names(&mut row, &names);
    Ok(Json(row))
}

pub(super) async fn remove_rebate(
    user: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<i64>,
) -> Result<StatusCode> {
    rules::require_admin(user.clone())?;
    // 删除也要读版本再删 + 审计，包进短写事务，避免与聚合端点交错。
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    delete_rebate(&mut tx, id, &user.username).await?;
    tx.commit().await?;
    Ok(StatusCode::NO_CONTENT)
}

pub(super) async fn remove_gift(
    user: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<i64>,
) -> Result<StatusCode> {
    rules::require_admin(user.clone())?;
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    delete_gift(&mut tx, id, &user.username).await?;
    tx.commit().await?;
    Ok(StatusCode::NO_CONTENT)
}

// ---- 客户优惠组合保存：单一 SQLite 事务聚合返利 / 搭赠 / 运费 ----

/// 已读基线：`id + version + updated_at` 三字段一起比对（表是 `INTEGER PRIMARY KEY`，
/// 删除后 ID 可能被重用，只看 ID 会把新行当成旧行）。
#[derive(Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Stamp {
    id: i64,
    version: i64,
    updated_at: String,
}

#[derive(Clone, Copy, Deserialize, PartialEq)]
#[serde(rename_all = "lowercase")]
pub(super) enum OpKind {
    Save,
    Delete,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct RebateValue {
    rate_bps: i64,
    per_unit_cents: Option<i64>,
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
}

/// 必填可空字段的反序列化包装：字段必须显式出现，值可以是 `null`。
/// 普通 `Option<T>` 字段缺省时 serde 默认 `None`，会把「漏传」冒充「期望不存在」，
/// 组合保存必须区分这两种语义（P2-1）。
#[derive(Clone, Deserialize)]
#[serde(untagged)]
pub(super) enum RequiredOption<T> {
    Present(Option<T>),
}

impl<T> RequiredOption<T> {
    pub(super) fn into_option(self) -> Option<T> {
        match self {
            RequiredOption::Present(value) => value,
        }
    }
}

/// 聚合端点专用的拆分段 DTO：`deny_unknown_fields` 只约束聚合入口，
/// 不改变独立规则接口与 CSV 用的 `GiftSplit` 宽松负载。
#[derive(Clone, Deserialize, PartialEq)]
#[serde(deny_unknown_fields)]
pub(super) struct PolicyGiftSplit {
    quantity: i64,
    business_type: String,
}

/// 聚合端点专用的档位 DTO：字段与 `Tier` 一致，但拒绝未知字段，
/// 避免 `unknown_tier` 之类的畸形字段被静默忽略后当成合法档位。
#[derive(Clone, Deserialize, PartialEq)]
#[serde(deny_unknown_fields)]
pub(super) struct PolicyTier {
    buy_quantity: i64,
    gift_product_id: i64,
    gift_quantity: i64,
    label: String,
    #[serde(default)]
    repeat: bool,
    #[serde(default)]
    max_uses: Option<i64>,
    #[serde(default)]
    buy_unit_id: Option<i64>,
    #[serde(default)]
    gift_unit_id: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    split: Option<Vec<PolicyGiftSplit>>,
}

impl PolicyTier {
    fn into_tier(self) -> Tier {
        Tier {
            buy_quantity: self.buy_quantity,
            gift_product_id: self.gift_product_id,
            gift_quantity: self.gift_quantity,
            label: self.label,
            repeat: self.repeat,
            max_uses: self.max_uses,
            buy_unit_id: self.buy_unit_id,
            gift_unit_id: self.gift_unit_id,
            split: self.split.map(|segments| {
                segments
                    .into_iter()
                    .map(|segment| GiftSplit {
                        quantity: segment.quantity,
                        business_type: segment.business_type,
                    })
                    .collect()
            }),
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct PolicyRebateOp {
    type_id: i64,
    unit_id: Option<i64>,
    op: OpKind,
    expected: RequiredOption<Stamp>,
    value: Option<RebateValue>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct GiftValue {
    no_auto_gift: bool,
    enabled: bool,
    starts_on: Option<String>,
    ends_on: Option<String>,
    tiers: Vec<PolicyTier>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct PolicyGiftOp {
    op: OpKind,
    expected: RequiredOption<Stamp>,
    value: Option<GiftValue>,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct PolicyFreightInput {
    unit_id: i64,
    expected_revision: RequiredOption<i64>,
    expected_unit_cents: RequiredOption<i64>,
    unit_cents: i64,
}

/// 已校验的运费段：`expected_unit_cents` 已解包为普通可空值。
pub(super) struct PolicyFreight {
    unit_id: i64,
    expected_revision: Option<i64>,
    expected_unit_cents: Option<i64>,
    unit_cents: i64,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct PolicyRemarkInput {
    expected_version: RequiredOption<String>,
    text: RequiredOption<String>,
}

struct PreparedRemark {
    expected_version: Option<String>,
    text: Option<String>,
}

/// `product_id` 必须显式出现：`Option<i64>` 字段缺省时 serde 会当 `None`，
/// 那样商品级保存漏传字段会被静默写成「客户全部商品」返利，所以用非 Option 的包装强制要求。
#[derive(Deserialize)]
#[serde(untagged)]
pub(super) enum RequiredProductId {
    All,
    Product(i64),
}

/// 组合保存请求：坐标由路径 `customer_id` 与 `product_id` 推导，客户端不传 scope/actor/source。
#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct CustomerPolicyInput {
    product_id: RequiredProductId,
    #[serde(default)]
    rebates: Vec<PolicyRebateOp>,
    #[serde(default)]
    gift: Option<PolicyGiftOp>,
    #[serde(default)]
    freights: Vec<PolicyFreightInput>,
    #[serde(default)]
    remark: Option<PolicyRemarkInput>,
}

#[derive(Serialize)]
pub(super) struct PolicyRebateResult {
    type_id: i64,
    unit_id: Option<i64>,
    rule: Option<RebateRuleRow>,
}

#[derive(Serialize)]
pub(super) struct CustomerPolicyResponse {
    customer_id: i64,
    product_id: Option<i64>,
    rebates: Vec<PolicyRebateResult>,
    /// 外层 None = 本次未操作搭赠（字段省略）；Some(None) = 删除后为 null。
    #[serde(skip_serializing_if = "Option::is_none")]
    gift: Option<Option<GiftRuleRow>>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    freights: Vec<super::freight::RateView>,
    #[serde(skip_serializing_if = "Option::is_none")]
    remark: Option<Option<policy_remarks::Remark>>,
}

fn checked_stamp(stamp: &Stamp) -> Result<()> {
    if !rules::valid_id(stamp.id)
        || stamp.version < 1
        || stamp.updated_at.trim().is_empty()
        || stamp.updated_at.chars().count() > 64
        || stamp.updated_at.chars().any(char::is_control)
    {
        return Err(Error::bad("基线版本无效，请重新读取后再保存"));
    }
    Ok(())
}

/// 组合保存的已校验、已归一化操作。校验全部发生在借写连接之前。
struct PreparedPolicies {
    product_id: Option<i64>,
    rebates: Vec<PreparedRebate>,
    gift: Option<PreparedGift>,
    freights: Vec<PolicyFreight>,
    remark: Option<PreparedRemark>,
}

struct PreparedRebate {
    type_id: i64,
    unit_id: Option<i64>,
    action: PreparedAction<RebateSave>,
}

struct PreparedGift {
    action: PreparedAction<GiftSave>,
}

/// 保存携带已归一的值，删除携带已读基线行 ID。
enum PreparedAction<S> {
    Save { expected: Option<Stamp>, value: S },
    Delete { expected: Stamp, id: i64 },
}

fn rebate_stamp_sql(scope: &str) -> &'static str {
    match scope {
        "customer_all" => {
            "SELECT id,version,updated_at FROM rebate_rules
             WHERE scope='customer_all' AND customer_id=? AND type_id=1"
        }
        _ => {
            "SELECT id,version,updated_at FROM rebate_rules
             WHERE scope='customer_product' AND customer_id=? AND product_id=? AND type_id=?
             AND COALESCE(unit_id,0)=COALESCE(?,0)"
        }
    }
}

async fn rebate_stamp(
    conn: &mut SqliteConnection,
    scope: &str,
    customer_id: i64,
    product_id: Option<i64>,
    type_id: i64,
    unit_id: Option<i64>,
) -> Result<Option<Stamp>> {
    let row = if scope == "customer_all" {
        sqlx::query_as::<_, (i64, i64, String)>(rebate_stamp_sql(scope))
            .bind(customer_id)
            .fetch_optional(&mut *conn)
            .await?
    } else {
        sqlx::query_as::<_, (i64, i64, String)>(rebate_stamp_sql(scope))
            .bind(customer_id)
            .bind(product_id)
            .bind(type_id)
            .bind(unit_id)
            .fetch_optional(&mut *conn)
            .await?
    };
    Ok(row.map(|(id, version, updated_at)| Stamp {
        id,
        version,
        updated_at,
    }))
}

async fn gift_stamp(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: i64,
) -> Result<Option<Stamp>> {
    let row = sqlx::query_as::<_, (i64, i64, String)>(
        "SELECT id,version,updated_at FROM gift_rules_v2
         WHERE scope='customer' AND customer_id=? AND product_id=?",
    )
    .bind(customer_id)
    .bind(product_id)
    .fetch_optional(&mut *conn)
    .await?;
    Ok(row.map(|(id, version, updated_at)| Stamp {
        id,
        version,
        updated_at,
    }))
}

fn same_stamp(current: Option<&Stamp>, expected: Option<&Stamp>) -> bool {
    match (current, expected) {
        (None, None) => true,
        (Some(current), Some(expected)) => {
            current.id == expected.id
                && current.version == expected.version
                && current.updated_at == expected.updated_at
        }
        _ => false,
    }
}

fn conflict_at(path: &str, message: &str) -> Error {
    Error::conflict(message).at(path)
}

/// 事务内写后读回的行应已存在；缺失是内部一致性错误，不是「规则不存在」404。
fn readback_error(error: Error, path: &str, message: &str) -> Error {
    if error.0 == StatusCode::NOT_FOUND {
        return Error(StatusCode::INTERNAL_SERVER_ERROR, message.into()).at(path);
    }
    error.at(path)
}

/// 归一 + 校验全部段：空操作、重复返利坐标、scope 不匹配、非法 ID/金额/日期都在这里
/// 400；不触碰数据库连接。
fn prepare_policies(customer_id: i64, input: CustomerPolicyInput) -> Result<PreparedPolicies> {
    let product_id = match input.product_id {
        RequiredProductId::All => None,
        RequiredProductId::Product(id) => Some(id),
    };
    if let Some(product_id) = product_id
        && !rules::valid_id(product_id)
    {
        return Err(Error::bad("请输入有效的销售商品 ID").at("product_id"));
    }
    if input.rebates.is_empty()
        && input.gift.is_none()
        && input.freights.is_empty()
        && input.remark.is_none()
    {
        return Err(Error::bad("请至少提交一项规则修改"));
    }
    let coordinate_product = match product_id {
        Some(product_id) => product_id,
        None => {
            // 客户全部商品范围没有商品坐标：只接受 `type_id=1, unit_id=null` 的返利。
            if input.gift.is_some() {
                return Err(Error::bad("客户全部商品范围不支持搭赠，请先选择商品").at("gift"));
            }
            if !input.freights.is_empty() {
                return Err(Error::bad("客户全部商品范围不支持运费，请先选择商品").at("freights.0"));
            }
            if input.remark.is_some() {
                return Err(Error::bad("客户商品备注须指定商品").at("remark"));
            }
            if let Some((index, _)) = input
                .rebates
                .iter()
                .enumerate()
                .find(|(_, op)| op.type_id != rebate_types::NORMAL || op.unit_id.is_some())
            {
                return Err(Error::bad("客户全部商品只支持正常返利（不绑定销售单位）")
                    .at(&format!("rebates.{index}")));
            }
            0
        }
    };
    let mut seen = HashSet::new();
    let mut rebates = Vec::with_capacity(input.rebates.len());
    for (index, op) in input.rebates.into_iter().enumerate() {
        let path = format!("rebates.{index}");
        if !rules::valid_id(op.type_id) || op.unit_id.is_some_and(|unit_id| unit_id <= 0) {
            return Err(Error::bad("返利种类或销售单位无效").at(&path));
        }
        if !seen.insert((op.type_id, op.unit_id)) {
            return Err(Error::bad("同一返利种类与销售单位只能提交一次").at(&path));
        }
        let action = match op.op {
            OpKind::Save => {
                let value = op
                    .value
                    .ok_or_else(|| Error::bad("保存返利规则须提供规则内容").at(&path))?;
                let expected = op.expected.clone().into_option();
                if let Some(expected) = expected.as_ref() {
                    checked_stamp(expected).map_err(|error| error.at(&path))?;
                }
                let save = RebateSave {
                    scope: if product_id.is_some() {
                        "customer_product".into()
                    } else {
                        "customer_all".into()
                    },
                    category: None,
                    customer_id: Some(customer_id),
                    product_id,
                    unit_id: op.unit_id,
                    type_id: op.type_id,
                    rate_bps: value.rate_bps,
                    per_unit_cents: value.per_unit_cents,
                    enabled: value.enabled,
                    starts_on: parse_date(value.starts_on, "生效日期")
                        .map_err(|error| error.at(&path))?,
                    ends_on: parse_date(value.ends_on, "截止日期")
                        .map_err(|error| error.at(&path))?,
                };
                checked_rebate(&save).map_err(|error| error.at(&path))?;
                PreparedAction::Save {
                    expected,
                    value: save,
                }
            }
            OpKind::Delete => {
                if op.value.is_some() {
                    return Err(Error::bad("删除返利规则不能同时提交规则内容").at(&path));
                }
                let expected = op
                    .expected
                    .into_option()
                    .ok_or_else(|| Error::bad("删除返利规则须提供已读基线版本").at(&path))?;
                checked_stamp(&expected).map_err(|error| error.at(&path))?;
                PreparedAction::Delete {
                    id: expected.id,
                    expected,
                }
            }
        };
        rebates.push(PreparedRebate {
            type_id: op.type_id,
            unit_id: op.unit_id,
            action,
        });
    }
    let gift = input
        .gift
        .map(|op| -> Result<PreparedGift> {
            let action = match op.op {
                OpKind::Save => {
                    let value = op
                        .value
                        .ok_or_else(|| Error::bad("保存搭赠规则须提供规则内容").at("gift"))?;
                    let expected = op.expected.clone().into_option();
                    if let Some(expected) = expected.as_ref() {
                        checked_stamp(expected).map_err(|error| error.at("gift"))?;
                    }
                    let mut save = GiftSave {
                        scope: "customer".into(),
                        customer_id: Some(customer_id),
                        product_id: coordinate_product,
                        no_auto_gift: value.no_auto_gift,
                        enabled: value.enabled,
                        starts_on: parse_date(value.starts_on, "生效日期")
                            .map_err(|error| error.at("gift"))?,
                        ends_on: parse_date(value.ends_on, "截止日期")
                            .map_err(|error| error.at("gift"))?,
                        tiers: value.tiers.into_iter().map(PolicyTier::into_tier).collect(),
                    };
                    checked_gift(&mut save).map_err(|error| error.at("gift"))?;
                    PreparedAction::Save {
                        expected,
                        value: save,
                    }
                }
                OpKind::Delete => {
                    if op.value.is_some() {
                        return Err(Error::bad("删除搭赠规则不能同时提交规则内容").at("gift"));
                    }
                    let expected = op
                        .expected
                        .into_option()
                        .ok_or_else(|| Error::bad("删除搭赠规则须提供已读基线版本").at("gift"))?;
                    checked_stamp(&expected).map_err(|error| error.at("gift"))?;
                    PreparedAction::Delete {
                        id: expected.id,
                        expected,
                    }
                }
            };
            Ok(PreparedGift { action })
        })
        .transpose()?;
    let mut freight_units = std::collections::HashSet::new();
    let mut freights = Vec::new();
    for (index, freight) in input.freights.into_iter().enumerate() {
        let path = format!("freights.{index}");
        if freight.unit_id <= 0 || !freight_units.insert(freight.unit_id) {
            return Err(Error::bad("销售单位无效或重复").at(&path));
        }
        let expected_unit_cents = freight.expected_unit_cents.into_option();
        let expected_revision = freight.expected_revision.into_option();
        if expected_revision.is_some_and(|revision| revision <= 0)
            || expected_revision.is_some() != expected_unit_cents.is_some()
        {
            return Err(Error::bad("运费基线版本无效").at(&path));
        }
        // 基线金额与新金额同口径校验：非法期望值（如 -1）是 400，不是 409。
        if expected_unit_cents.is_some_and(|cents| !(0..=1_000_000).contains(&cents)) {
            return Err(Error::bad("每单位运费基线须为 0 至 10000 元").at(&path));
        }
        if !(0..=1_000_000).contains(&freight.unit_cents) {
            return Err(Error::bad("每单位运费须为 0 至 10000 元").at(&path));
        }
        freights.push(PolicyFreight {
            unit_id: freight.unit_id,
            expected_revision,
            expected_unit_cents,
            unit_cents: freight.unit_cents,
        });
    }
    let remark = input
        .remark
        .map(|remark| {
            let expected_version = remark.expected_version.into_option();
            if expected_version
                .as_deref()
                .is_some_and(|version| Uuid::parse_str(version).is_err())
            {
                return Err(Error::bad("备注基线版本无效，请重新读取后再保存").at("remark"));
            }
            let text = remark
                .text
                .into_option()
                .map(|text| {
                    text.trim_matches(|ch: char| {
                        ch == '\u{feff}' || (ch.is_whitespace() && ch != '\u{85}')
                    })
                    .to_owned()
                })
                .filter(|text| !text.is_empty());
            if text.as_deref().is_some_and(|text| {
                text.encode_utf16().count() > policy_remarks::CONTRACT_REMARK_LIMIT
                    || text
                        .chars()
                        .any(|ch| ch.is_control() && !matches!(ch, '\n' | '\r' | '\t'))
            }) {
                return Err(
                    Error::bad("客户商品备注不可超过 200 字或包含无效控制字符").at("remark")
                );
            }
            Ok(PreparedRemark {
                expected_version,
                text,
            })
        })
        .transpose()?;
    Ok(PreparedPolicies {
        product_id,
        rebates,
        gift,
        freights,
        remark,
    })
}

fn policy_customer_id(raw: &str) -> Result<i64> {
    let id = raw
        .parse()
        .map_err(|_| Error::bad("客户 ID 无效，请重新选择客户"))?;
    if !rules::valid_id(id) {
        return Err(Error::bad("请选择有效的智邦客户"));
    }
    Ok(id)
}

#[derive(Deserialize)]
pub(super) struct PolicyRemarkQuery {
    product_id: Option<i64>,
}

pub(super) async fn list_customer_policy_remarks(
    user: Identity,
    State(db): State<SqlitePool>,
    Path(raw_customer_id): Path<String>,
    query: std::result::Result<Query<PolicyRemarkQuery>, axum::extract::rejection::QueryRejection>,
) -> Result<Json<Vec<policy_remarks::Remark>>> {
    rules::require_admin(user)?;
    let customer_id = policy_customer_id(&raw_customer_id)?;
    let Query(query) = query.map_err(|_| Error::bad("商品 ID 无效").at("product_id"))?;
    if query.product_id.is_some_and(|id| !rules::valid_id(id)) {
        return Err(Error::bad("商品 ID 无效").at("product_id"));
    }
    let mut conn = db.acquire().await?;
    Ok(Json(
        policy_remarks::list(&mut conn, customer_id, query.product_id).await?,
    ))
}

/// `PUT /api/admin/customer-policies/{customer_id}`：一次确认、一次提交。
///
/// 校验顺序：结构归一 → 拆分选项成员校验（经连接池，绝不持有写连接）→
/// `BEGIN IMMEDIATE` → 逐坐标比对全部 `expected`（任一不匹配 409 全批回滚）→
/// 复用共享写入/删除与 `rule_audit` → 同连接读回权威行 → commit 后才响应。
/// 事务内不访问 Bridge、目录或第二条池连接。
pub(super) async fn save_customer_policies(
    user: Identity,
    State(state): State<AppState>,
    Path(raw_customer_id): Path<String>,
    PolicyJson(input): PolicyJson<CustomerPolicyInput>,
) -> Result<Response> {
    rules::require_admin(user.clone())?;
    let customer_id = policy_customer_id(&raw_customer_id)?;
    let mut prepared = prepare_policies(customer_id, input)?;
    if let Some(product_id) = prepared.product_id
        && !prepared.freights.is_empty()
    {
        let directory = state.catalog.directory_for_import().await?;
        for (index, freight) in prepared.freights.iter().enumerate() {
            super::freight::validate_unit(&directory, customer_id, product_id, freight.unit_id)
                .map_err(|error| error.at(&format!("freights.{index}")))?;
        }
    }
    // 结构归一后再做拆分业务类型的启用校验：该 helper 会经连接池读写 system_settings，
    // 必须在借写连接之前完成，否则单连接池会死锁。只校验本次写入的搭赠。
    if let Some(gift) = prepared.gift.as_ref()
        && let PreparedAction::Save { value, .. } = &gift.action
    {
        super::validate_gift_split_options(&state, &value.tiers, value.enabled)
            .await
            .map_err(|error| error.at("gift"))?;
    }
    let actor = user.username.clone();
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    // 1) 先按坐标校验全部 expected：任一条不匹配，整批回滚，不写任何表。
    for (index, op) in prepared.rebates.iter().enumerate() {
        let path = format!("rebates.{index}");
        let scope = if prepared.product_id.is_some() {
            "customer_product"
        } else {
            "customer_all"
        };
        let current = rebate_stamp(
            &mut tx,
            scope,
            customer_id,
            prepared.product_id,
            op.type_id,
            op.unit_id,
        )
        .await?;
        let expected = match &op.action {
            PreparedAction::Save { expected, .. } => expected.as_ref(),
            PreparedAction::Delete { expected, .. } => Some(expected),
        };
        if !same_stamp(current.as_ref(), expected) {
            return Err(conflict_at(
                &path,
                "返利规则已被其他操作修改，请重新读取后再保存",
            ));
        }
    }
    if let Some(gift) = prepared.gift.as_ref()
        && prepared.product_id.is_some()
    {
        let current = gift_stamp(&mut tx, customer_id, prepared.product_id.unwrap()).await?;
        let expected = match &gift.action {
            PreparedAction::Save { expected, .. } => expected.as_ref(),
            PreparedAction::Delete { expected, .. } => Some(expected),
        };
        if !same_stamp(current.as_ref(), expected) {
            return Err(conflict_at(
                "gift",
                "搭赠规则已被其他操作修改，请重新读取后再保存",
            ));
        }
    }
    for (index, freight) in prepared.freights.iter().enumerate() {
        let path = format!("freights.{index}");
        let current = super::freight::check_revision(
            &mut tx,
            customer_id,
            prepared.product_id.expect("已校验"),
            freight.unit_id,
            freight.expected_revision,
        )
        .await
        .map_err(|error| error.at(&path))?;
        if current != freight.expected_unit_cents {
            return Err(conflict_at(
                &path,
                "运费规则已被其他操作修改，请重新读取后再保存",
            ));
        }
    }
    if let (Some(remark), Some(product_id)) = (prepared.remark.as_ref(), prepared.product_id) {
        let current = policy_remarks::current_version(&mut tx, customer_id, product_id).await?;
        if current != remark.expected_version {
            return Err(conflict_at(
                "remark",
                "客户商品备注已被其他操作修改，请重新读取后再保存",
            ));
        }
    }
    // 2) 再按请求顺序写入/删除，审计一律 source=manual、actor=当前登录身份。
    let mut rebate_results = Vec::with_capacity(prepared.rebates.len());
    for (index, op) in prepared.rebates.iter_mut().enumerate() {
        let path = format!("rebates.{index}");
        let rule = match &mut op.action {
            PreparedAction::Save { value, .. } => {
                value.customer_id = Some(customer_id);
                let id = upsert_rebate(&mut tx, take_save(value), &actor, "manual")
                    .await
                    .map_err(|error| error.at(&path))?;
                Some(
                    rebate_row(&mut tx, id)
                        .await
                        .map_err(|error| readback_error(error, &path, "返利规则写入后读回失败"))?,
                )
            }
            PreparedAction::Delete { id, .. } => {
                delete_rebate(&mut tx, *id, &actor)
                    .await
                    .map_err(|error| error.at(&path))?;
                None
            }
        };
        rebate_results.push(PolicyRebateResult {
            type_id: op.type_id,
            unit_id: op.unit_id,
            rule,
        });
    }
    let gift_result = match prepared.gift.as_mut() {
        Some(gift) => Some(match &mut gift.action {
            PreparedAction::Save { value, .. } => {
                value.customer_id = prepared.product_id.map(|_| customer_id);
                let id = upsert_gift(&mut tx, take_gift(value), &actor, "manual")
                    .await
                    .map_err(|error| error.at("gift"))?;
                Some(
                    gift_row(&mut tx, id)
                        .await
                        .map_err(|error| readback_error(error, "gift", "搭赠规则写入后读回失败"))?,
                )
            }
            PreparedAction::Delete { id, .. } => {
                delete_gift(&mut tx, *id, &actor)
                    .await
                    .map_err(|error| error.at("gift"))?;
                None
            }
        }),
        None => None,
    };
    let mut freights = Vec::new();
    for (index, freight) in prepared.freights.iter().enumerate() {
        freights.push(
            super::freight::upsert_unit_cents(
                &mut tx,
                customer_id,
                prepared.product_id.expect("已校验"),
                freight.unit_id,
                freight.unit_cents,
            )
            .await
            .map_err(|error| error.at(&format!("freights.{index}")))?,
        );
    }
    let remark_result = match (prepared.remark, prepared.product_id) {
        (Some(remark), Some(product_id)) => Some(
            policy_remarks::save(&mut tx, customer_id, product_id, remark.text.as_deref())
                .await
                .map_err(|error| error.at("remark"))?,
        ),
        _ => None,
    };
    // 3) 提交前已在同一事务读回权威行；commit 成功后才应答。
    tx.commit().await?;
    Ok(Json(CustomerPolicyResponse {
        customer_id,
        product_id: prepared.product_id,
        rebates: rebate_results,
        gift: gift_result,
        freights,
        remark: remark_result,
    })
    .into_response())
}

/// 把已校验的返利值交给共享写入函数：字段全为标量，按值复制一份即可。
fn take_save(value: &mut RebateSave) -> RebateSave {
    RebateSave {
        scope: value.scope.clone(),
        category: value.category.clone(),
        customer_id: value.customer_id,
        product_id: value.product_id,
        unit_id: value.unit_id,
        type_id: value.type_id,
        rate_bps: value.rate_bps,
        per_unit_cents: value.per_unit_cents,
        enabled: value.enabled,
        starts_on: value.starts_on,
        ends_on: value.ends_on,
    }
}

fn take_gift(value: &mut GiftSave) -> GiftSave {
    GiftSave {
        scope: value.scope.clone(),
        customer_id: value.customer_id,
        product_id: value.product_id,
        no_auto_gift: value.no_auto_gift,
        enabled: value.enabled,
        starts_on: value.starts_on,
        ends_on: value.ends_on,
        tiers: std::mem::take(&mut value.tiers),
    }
}

#[cfg(test)]
type RebateRateRow = (i64, i64, i64, i64, Option<i64>, Option<i64>);

#[cfg(test)]
pub(super) async fn customer_product_rates(
    conn: &mut SqliteConnection,
    customer_id: i64,
) -> Result<Vec<rebate_types::Policy>> {
    let rows: Vec<RebateRateRow> = sqlx::query_as(
        "SELECT customer_id,product_id,type_id,rate_bps,per_unit_cents,unit_id FROM rebate_rules
         WHERE scope='customer_product' AND customer_id=? ORDER BY product_id,type_id,unit_id",
    )
    .bind(customer_id)
    .fetch_all(&mut *conn)
    .await?;
    Ok(rows
        .into_iter()
        .map(
            |(customer_id, product_id, type_id, rate_bps, per_unit_cents, unit_id)| {
                rebate_types::Policy {
                    customer_id,
                    product_id,
                    rate: rebate_types::Rate {
                        type_id,
                        rate_bps,
                        per_unit_cents,
                        unit_id,
                    },
                }
            },
        )
        .collect())
}

#[allow(clippy::too_many_arguments)]
pub(super) async fn save_customer_rule(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: i64,
    rebate_bps: i64,
    rebate_per_unit_cents: Option<i64>,
    gift: Option<Tier>,
    enabled: bool,
    starts_on: Option<NaiveDate>,
    ends_on: Option<NaiveDate>,
    actor: &str,
) -> Result<()> {
    upsert_rebate(
        conn,
        RebateSave {
            scope: "customer_product".into(),
            category: None,
            customer_id: Some(customer_id),
            product_id: Some(product_id),
            unit_id: None,
            type_id: rebate_types::NORMAL,
            rate_bps: rebate_bps,
            per_unit_cents: rebate_per_unit_cents,
            enabled,
            starts_on,
            ends_on,
        },
        actor,
        "legacy",
    )
    .await?;
    upsert_gift(
        conn,
        GiftSave {
            scope: "customer".into(),
            customer_id: Some(customer_id),
            product_id,
            no_auto_gift: gift.is_none(),
            enabled,
            starts_on,
            ends_on,
            tiers: gift.into_iter().collect(),
        },
        actor,
        "legacy",
    )
    .await?;
    Ok(())
}
