use super::{AppState, Error, Identity, Result, local_time, rebate_types, rules};
use axum::{
    Json,
    extract::{FromRequest, Path, Query, Request, State},
    http::StatusCode,
};
use chrono::NaiveDate;
use serde::{Deserialize, Serialize, de::DeserializeOwned};
use sqlx::{FromRow, SqliteConnection, SqlitePool};
use std::collections::HashMap;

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

fn checked_rebate(input: &RebateSave) -> Result<()> {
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

fn checked_gift(input: &mut GiftSave) -> Result<()> {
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

/// 旧入口写入前检查：命中拆分坐标整批返回 409，提示转到「搭赠规则」操作。
pub(super) async fn require_no_split_at_coord(
    conn: &mut SqliteConnection,
    scope: &str,
    customer_id: Option<i64>,
    product_id: i64,
) -> Result<()> {
    if coord_has_split(conn, scope, customer_id, product_id).await? {
        return Err(Error::conflict(
            "该商品已有拆分搭赠规则，请到「搭赠规则」中操作",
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
    let mut conn = state.db.acquire().await?;
    let id = upsert_rebate(&mut conn, save, &user.username, "manual").await?;
    let mut row = rebate_row(&mut conn, id).await?;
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
    let mut conn = state.db.acquire().await?;
    let id = upsert_gift(&mut conn, save, &user.username, "manual").await?;
    let mut row = gift_row(&mut conn, id).await?;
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
    delete_rebate(&mut *db.acquire().await?, id, &user.username).await?;
    Ok(StatusCode::NO_CONTENT)
}

pub(super) async fn remove_gift(
    user: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<i64>,
) -> Result<StatusCode> {
    rules::require_admin(user.clone())?;
    delete_gift(&mut *db.acquire().await?, id, &user.username).await?;
    Ok(StatusCode::NO_CONTENT)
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
