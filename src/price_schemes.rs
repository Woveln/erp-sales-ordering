use super::{AppState, Catalog, Error, Identity, Result, catalog::SchemeSyncSummary};
use axum::{
    Json,
    extract::{Query, State},
};
use chrono::{FixedOffset, Utc};
use serde::Deserialize;
use serde_json::{Value, json};
use std::sync::Arc;
use std::time::{Duration, Instant};

/// 方案数量上限：超过视为配置异常，拒绝整表拉取，避免拖垮页面与 Bridge。
const MAX_SCHEMES: usize = 300;
/// 明细抓取的并发上限。
const FETCH_CONCURRENCY: usize = 4;
/// 展平结果缓存时长：关键字输入防抖会高频重新查询，缓存避免反复抓取全部明细。
const SCHEME_CACHE_TTL: Duration = Duration::from_secs(60);
/// 单条明细抓取的超时兜底：get_at 自身已有 12 秒 curl 上限，这里不再叠加。

#[derive(Deserialize)]
pub(super) struct SchemeQuery {
    query: Option<String>,
    only_active: Option<String>,
    page: Option<String>,
    page_size: Option<String>,
}

/// 展平后的方案行：价格是十进制字符串原文，price_cents 解析失败时置空并带原因。
#[derive(Clone, serde::Serialize)]
pub(super) struct SchemeRow {
    /// 稳定行标识（方案：商品项下标：客户），供前端作为列表 key。
    row_key: String,
    scheme_id: i64,
    scheme_title: String,
    order_index: i64,
    ladder_price: bool,
    customer_id: i64,
    customer_name: String,
    customer_code: Option<String>,
    product_id: i64,
    product_name: String,
    product_code: Option<String>,
    product_model: Option<String>,
    unit_id: i64,
    unit_name: Option<String>,
    /// 智邦原文价格（十进制字符串），供核对；展示价格用 price_cents。
    price: Option<String>,
    price_cents: Option<i64>,
    /// price_cents 为空时的原因说明；正常行不带该字段。
    #[serde(skip_serializing_if = "Option::is_none")]
    parse_error: Option<String>,
    remark: Option<String>,
    effect_from: Option<String>,
    effect_to: Option<String>,
    effective_now: bool,
    refreshed_at: Option<String>,
}

#[derive(serde::Serialize)]
struct SchemePage {
    #[serde(skip_serializing_if = "std::ops::Not::not")]
    demo: bool,
    refreshed_at: Option<String>,
    total: usize,
    page: usize,
    page_size: usize,
    rows: Vec<SchemeRow>,
}

/// 展平结果缓存：60 秒 TTL，手动同步成功后失效。
#[derive(Clone)]
pub(super) struct SchemeRowsCache {
    pub(super) rows: Vec<SchemeRow>,
    pub(super) refreshed_at: Option<String>,
    fetched_at: Instant,
}

fn require_admin(identity: &Identity) -> Result<()> {
    super::auth::permitted(identity.admin)
}

/// 手动解析分页参数；非法值给出中文原因而不是静默回退。
fn parse_page(page: Option<&str>, page_size: Option<&str>) -> Result<(usize, usize)> {
    let page = match page.map(str::trim).filter(|value| !value.is_empty()) {
        None => 1,
        Some(raw) => raw
            .parse::<usize>()
            .ok()
            .filter(|value| *value >= 1)
            .ok_or_else(|| Error::bad("page 必须是 1 起始的整数页码"))?,
    };
    let page_size = match page_size.map(str::trim).filter(|value| !value.is_empty()) {
        None => 50,
        Some(raw) => raw
            .parse::<usize>()
            .ok()
            .filter(|value| (1..=200).contains(value))
            .ok_or_else(|| Error::bad("page_size 必须是 1 到 200 之间的整数"))?,
    };
    Ok((page, page_size))
}

/// only_active 接受 true/false/1/0；其余值给出中文提示。
fn parse_only_active(value: Option<&str>) -> Result<Option<bool>> {
    match value.map(str::trim).filter(|value| !value.is_empty()) {
        None => Ok(None),
        Some(raw) => match raw {
            "true" | "1" => Ok(Some(true)),
            "false" | "0" => Ok(Some(false)),
            _ => Err(Error::bad("only_active 仅接受 true、false、1 或 0")),
        },
    }
}

/// 十进制价格字符串转整数分。容忍千分位逗号与空白（含全角空格）；
/// 超过两位的小数按现有定长截断语义丢弃；解析失败返回原因。
fn parse_price_cents(raw: Option<&str>) -> (Option<i64>, Option<String>) {
    let Some(raw) = raw else {
        return (None, Some("方案没有价格".into()));
    };
    let cleaned: String = raw
        .chars()
        .filter(|c| !c.is_whitespace() && *c != ',')
        .collect();
    if cleaned.is_empty() {
        return (None, Some("方案没有价格".into()));
    }
    let (integer, fraction) = match cleaned.split_once('.') {
        Some((integer, fraction)) => (integer, fraction),
        None => (cleaned.as_str(), ""),
    };
    if integer.is_empty()
        || !integer.bytes().all(|byte| byte.is_ascii_digit())
        || !fraction.bytes().all(|byte| byte.is_ascii_digit())
    {
        return (
            None,
            Some(format!("价格「{raw}」不是有效的十进制数，无法换算为分")),
        );
    }
    if integer.len() > 11 {
        return (
            None,
            Some(format!("价格「{raw}」超出可表示范围，无法换算为分")),
        );
    }
    let mut cents: i64 = integer
        .parse::<i64>()
        .ok()
        .map(|value| value * 100)
        .unwrap_or(i64::MAX);
    for (index, digit) in fraction.bytes().take(2).enumerate() {
        cents += i64::from(digit - b'0') * if index == 0 { 10 } else { 1 };
    }
    (Some(cents), None)
}

/// 方案有效期按智邦本地时间（+08:00）判定，与 Bridge 取价口径一致：
/// 空边界表示不限，畸形边界视为不生效。
fn effective_now(effect_from: Option<&str>, effect_to: Option<&str>) -> bool {
    const ERP_UTC_OFFSET_HOURS: i32 = 8;
    const EFFECT_TIME_FORMAT: &str = "%Y-%m-%d %H:%M:%S";
    let offset = FixedOffset::east_opt(ERP_UTC_OFFSET_HOURS * 3600).expect("固定偏移必然合法");
    let now = Utc::now().with_timezone(&offset).naive_local();
    let bound = |raw: Option<&str>| match raw.map(str::trim) {
        None | Some("") => Ok(None),
        Some(value) => chrono::NaiveDateTime::parse_from_str(value, EFFECT_TIME_FORMAT)
            .map(Some)
            .map_err(|_| ()),
    };
    let (Ok(from), Ok(to)) = (bound(effect_from), bound(effect_to)) else {
        return false;
    };
    from.is_none_or(|from| now >= from) && to.is_none_or(|to| now <= to)
}

/// 行过滤：query 对方案标题、客户名/编号、商品名/编码/型号不区分大小写包含匹配。
fn row_matches(row: &SchemeRow, needle: &str) -> bool {
    let needle = needle.to_lowercase();
    [
        row.scheme_title.as_str(),
        row.customer_name.as_str(),
        row.customer_code.as_deref().unwrap_or(""),
        row.product_name.as_str(),
        row.product_code.as_deref().unwrap_or(""),
        row.product_model.as_deref().unwrap_or(""),
    ]
    .iter()
    .any(|field| field.to_lowercase().contains(&needle))
}

fn scheme_string(scheme: &Value, key: &str) -> Option<String> {
    scheme[key].as_str().map(str::to_owned)
}

/// 把列表项与明细 JSON 展平成行；明细缺失的字段回退列表项。
/// `item_index` 是商品项在方案内的下标，参与构造稳定 row_key。
fn flatten_row(
    scheme: &Value,
    item: &Value,
    item_index: usize,
    mirror_refreshed_at: Option<&str>,
    scheme_refreshed_at: Option<&str>,
) -> Vec<SchemeRow> {
    let customers = scheme["customers"].as_array().cloned().unwrap_or_default();
    let customers = if customers.is_empty() {
        vec![Value::Null]
    } else {
        customers
    };
    let price = item["price"].as_str().map(str::to_owned);
    let (price_cents, parse_error) = parse_price_cents(price.as_deref());
    let effect_from = scheme_string(scheme, "effect_from");
    let effect_to = scheme_string(scheme, "effect_to");
    let active = effective_now(effect_from.as_deref(), effect_to.as_deref());
    let refreshed_at = mirror_refreshed_at
        .map(str::to_owned)
        .or_else(|| scheme_refreshed_at.map(str::to_owned));

    customers
        .iter()
        .map(|customer| SchemeRow {
            row_key: format!(
                "{}:{}:{}",
                scheme["id"].as_i64().unwrap_or(0),
                item_index,
                customer["customer_id"].as_i64().unwrap_or(0)
            ),
            scheme_id: scheme["id"].as_i64().unwrap_or(0),
            scheme_title: scheme_string(scheme, "title").unwrap_or_default(),
            order_index: scheme["order_index"].as_i64().unwrap_or(0),
            ladder_price: scheme["ladder_price"].as_bool().unwrap_or(false),
            customer_id: customer["customer_id"].as_i64().unwrap_or(0),
            customer_name: customer["customer_name"]
                .as_str()
                .unwrap_or("未知客户")
                .to_owned(),
            customer_code: customer["customer_code"]
                .as_str()
                .filter(|code| !code.is_empty())
                .map(str::to_owned),
            product_id: item["product_id"].as_i64().unwrap_or(0),
            product_name: item["product_name"].as_str().unwrap_or("").to_owned(),
            product_code: item["product_code"]
                .as_str()
                .filter(|code| !code.is_empty())
                .map(str::to_owned),
            product_model: item["product_model"]
                .as_str()
                .filter(|model| !model.is_empty())
                .map(str::to_owned),
            unit_id: item["unit_id"].as_i64().unwrap_or(0),
            unit_name: item["unit_name"].as_str().map(str::to_owned),
            price: price.clone(),
            price_cents,
            parse_error: parse_error.clone(),
            remark: item["remark"]
                .as_str()
                .filter(|remark| !remark.is_empty())
                .map(str::to_owned),
            effect_from: effect_from.clone(),
            effect_to: effect_to.clone(),
            effective_now: active,
            refreshed_at: refreshed_at.clone(),
        })
        .collect()
}

/// Bridge 镜像列表响应：顶层 refreshed_at 是整次镜像刷新时间。
#[derive(Deserialize)]
struct MirrorList {
    #[serde(default)]
    refreshed_at: Option<String>,
    #[serde(default)]
    schemes: Vec<Value>,
}

/// 拉取镜像列表并并发抓取全部方案明细，展平成行。
/// 任一明细失败整体报错，不返回残缺表；返回行与镜像级 refreshed_at。
/// 明细完成顺序不定，行序按镜像列表顺序与明细内顺序输出，保证翻页期间重复抓取不跳变。
async fn fetch_rows(
    catalog: &Arc<super::catalog::LiveCatalog>,
) -> Result<(Vec<SchemeRow>, Option<String>)> {
    let list: MirrorList = serde_json::from_value(
        catalog
            .get_at("/v1/price-schemes", "")
            .await
            .map_err(|error| Error(error.0, format!("价格方案列表读取失败：{}", error.1).into()))?,
    )
    .map_err(|_| super::catalog::upstream("智邦 Bridge 价格方案列表格式无效"))?;
    if list.schemes.len() > MAX_SCHEMES {
        return Err(Error::bad(&format!(
            "价格方案数量达到 {} 个，超过查询上限 {}；请先在智邦精简方案或在 Bridge 配置 ZB_SCHEME_IDS 指定要镜像的方案",
            list.schemes.len(),
            MAX_SCHEMES
        )));
    }
    // 分批并发抓取明细，每批上限 FETCH_CONCURRENCY；任一明细失败整体报错，不返回残缺表。
    // 明细完成顺序不定，先按镜像列表下标归组收集，最后按列表顺序拼接，保证行序稳定。
    let mut groups: Vec<(usize, Vec<SchemeRow>)> = Vec::new();
    for (chunk_index, chunk) in list.schemes.chunks(FETCH_CONCURRENCY).enumerate() {
        let mut tasks: tokio::task::JoinSet<Result<(usize, Value, Value)>> =
            tokio::task::JoinSet::new();
        for (offset, scheme) in chunk.iter().enumerate() {
            let list_index = chunk_index * FETCH_CONCURRENCY + offset;
            let id = scheme["id"].as_i64().unwrap_or(0);
            let scheme = scheme.clone();
            let catalog = Arc::clone(catalog);
            tasks.spawn(async move {
                let detail = catalog
                    .get_at(&format!("/v1/price-schemes/{id}"), "")
                    .await
                    .map_err(|error| {
                        Error(error.0, format!("方案 {id} 读取失败：{}", error.1).into())
                    })?;
                Ok((list_index, scheme, detail["scheme"].clone()))
            });
        }
        while let Some(joined) = tasks.join_next().await {
            let (list_index, scheme, detail) = joined.map_err(|error| {
                super::catalog::upstream(&format!("方案明细任务失败：{error}"))
            })??;
            let scheme = if detail.as_object().is_some() {
                detail
            } else {
                scheme
            };
            let items = scheme["items"].as_array().cloned().unwrap_or_default();
            let scheme_refreshed_at = scheme["fetched_at"].as_str().map(str::to_owned);
            let mut group = Vec::new();
            for (item_index, item) in items.iter().enumerate() {
                group.extend(flatten_row(
                    &scheme,
                    item,
                    item_index,
                    list.refreshed_at.as_deref(),
                    scheme_refreshed_at.as_deref(),
                ));
            }
            groups.push((list_index, group));
        }
    }
    groups.sort_by_key(|(list_index, _)| *list_index);
    let mut rows = Vec::new();
    for (_, group) in groups {
        rows.extend(group);
    }
    Ok((rows, list.refreshed_at))
}

pub(super) async fn list(
    identity: Identity,
    State(state): State<AppState>,
    Query(params): Query<SchemeQuery>,
) -> Result<Json<Value>> {
    identity.require_staff()?;
    let (page, page_size) = parse_page(params.page.as_deref(), params.page_size.as_deref())?;
    let only_active = parse_only_active(params.only_active.as_deref())?;
    let needle = params
        .query
        .as_deref()
        .map(str::trim)
        .filter(|value| !value.is_empty());
    match &state.catalog {
        Catalog::Demo => Ok(Json(json!({
            "demo": true,
            "refreshed_at": Value::Null,
            "total": 0,
            "page": page,
            "page_size": page_size,
            "rows": [],
        }))),
        Catalog::Unconfigured => Err(super::catalog::unconfigured()),
        Catalog::Live(catalog) => {
            // 60 秒展平缓存：关键字防抖会高频重新查询，命中时不再抓取全部明细。
            let cached = {
                let guard = catalog.scheme_rows_cache.read().await;
                match guard.as_ref() {
                    Some(cache) if cache.fetched_at.elapsed() < SCHEME_CACHE_TTL => {
                        Some(cache.clone())
                    }
                    _ => None,
                }
            };
            let (rows, refreshed_at) = match cached {
                Some(cache) => (cache.rows, cache.refreshed_at),
                None => {
                    let (rows, refreshed_at) = fetch_rows(catalog).await?;
                    *catalog.scheme_rows_cache.write().await = Some(SchemeRowsCache {
                        rows: rows.clone(),
                        refreshed_at: refreshed_at.clone(),
                        fetched_at: Instant::now(),
                    });
                    (rows, refreshed_at)
                }
            };
            let total_all = rows.len();
            let filtered: Vec<SchemeRow> = rows
                .into_iter()
                .filter(|row| needle.is_none_or(|needle| row_matches(row, needle)))
                .filter(|row| !only_active.unwrap_or(false) || row.effective_now)
                .collect();
            let total = filtered.len();
            let start = (page - 1).saturating_mul(page_size);
            let rows = filtered
                .into_iter()
                .skip(start)
                .take(page_size)
                .collect::<Vec<_>>();
            Ok(Json(
                serde_json::to_value(SchemePage {
                    demo: false,
                    // 镜像级时间：空过滤页也显示，不随分页行缺失而变空。
                    refreshed_at,
                    total,
                    page,
                    page_size,
                    rows,
                })
                .map_err(|_| super::catalog::upstream("价格方案查询结果无法序列化"))?
                .as_object()
                .map(|object| {
                    let mut value = json!(object);
                    // total_all 记录展平后的全量行数，仅在过滤生效时给前端参考。
                    if needle.is_some() || only_active.is_some() {
                        value["total_all"] = json!(total_all);
                    }
                    value
                })
                .unwrap_or(Value::Null),
            ))
        }
    }
}

pub(super) async fn refresh(
    identity: Identity,
    State(state): State<AppState>,
) -> Result<Json<Value>> {
    require_admin(&identity)?;
    let started = std::time::Instant::now();
    let summary: SchemeSyncSummary = match &state.catalog {
        Catalog::Demo => {
            return Err(Error::bad("演示模式不支持同步价格方案"));
        }
        Catalog::Unconfigured => return Err(super::catalog::unconfigured()),
        Catalog::Live(catalog) => match catalog.refresh_price_schemes().await {
            Ok(summary) => summary,
            Err(error) => {
                super::audit::scheme_sync(
                    &identity.username,
                    "error",
                    None,
                    None,
                    started.elapsed().as_millis() as u64,
                );
                return Err(error);
            }
        },
    };
    super::audit::scheme_sync(
        &identity.username,
        "ok",
        Some(summary.parsed),
        Some(summary.skipped),
        started.elapsed().as_millis() as u64,
    );
    Ok(Json(json!({
        "sync": {
            "reason": summary.reason,
            "scanned": summary.scanned,
            "parsed": summary.parsed,
            "skipped": summary.skipped,
            "failures": summary.failures,
            "schemes": summary.schemes,
            "duration_ms": summary.duration_ms,
            "refreshed_at": summary.refreshed_at,
        }
    })))
}

// ==================== 单元测试：解析、过滤、分页、失败路径与鉴权（issue #10）。====================

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{AppState, Auth, Catalog, catalog::test_catalog};
    use axum::{
        Router,
        body::Body,
        http::{Request, StatusCode, header},
    };
    use http_body_util::BodyExt;
    use sqlx::SqlitePool;
    use tower::ServiceExt;

    /// 带内存数据库的应用；cookie 形如 sales_session=<token>。
    async fn app_with(catalog: Catalog) -> (Router, Auth) {
        let db = SqlitePool::connect("sqlite::memory:")
            .await
            .expect("内存数据库");
        sqlx::migrate!().run(&db).await.expect("迁移");
        let auth = Auth::new(String::new(), false);
        let router = crate::app(
            AppState {
                db,
                catalog,
                auth: auth.clone(),
                order_number_prefix: "SO-".into(),
            },
            std::path::PathBuf::new(),
        );
        (router, auth)
    }

    async fn cookie_for(auth: &Auth, admin: bool, customer: bool) -> String {
        let token = auth
            .issue(crate::auth::Identity {
                username: if customer {
                    "shop-1".into()
                } else {
                    "staff-1".into()
                },
                token: None,
                admin,
                review_finance: false,
                access: crate::auth::AccountAccess {
                    customer_id: customer.then_some(1),
                },
            })
            .await;
        format!("sales_session={token}")
    }

    async fn get_json(router: &Router, uri: &str, cookie: &str) -> (StatusCode, Value) {
        let response = router
            .clone()
            .oneshot(
                Request::get(uri)
                    .header(header::COOKIE, cookie)
                    .body(Body::empty())
                    .expect("request"),
            )
            .await
            .expect("oneshot");
        let status = response.status();
        let bytes = response
            .into_body()
            .collect()
            .await
            .expect("body")
            .to_bytes();
        (
            status,
            serde_json::from_slice(&bytes).unwrap_or(Value::Null),
        )
    }

    async fn post_json(router: &Router, uri: &str, cookie: &str) -> (StatusCode, Value) {
        let response = router
            .clone()
            .oneshot(
                Request::post(uri)
                    .header(header::COOKIE, cookie)
                    .body(Body::empty())
                    .expect("request"),
            )
            .await
            .expect("oneshot");
        let status = response.status();
        let bytes = response
            .into_body()
            .collect()
            .await
            .expect("body")
            .to_bytes();
        (
            status,
            serde_json::from_slice(&bytes).unwrap_or(Value::Null),
        )
    }

    /// 标准镜像：方案 1 生效中（价格 12,345.67 / 解析失败 abc），方案 2 已过期。
    fn mirror_list() -> Value {
        json!({
            "ok": true,
            "refreshed_at": "2026-12-01T08:00:00Z",
            "count": 2,
            "schemes": [
                {"id": 1, "title": "年度协议", "ladder_price": false, "order_index": 1,
                 "effect_from": null, "effect_to": null, "fetched_at": "2026-12-01T08:00:00Z"},
                {"id": 2, "title": "已过期方案", "ladder_price": false, "order_index": 2,
                 "effect_from": "2025-01-01 00:00:00", "effect_to": "2025-12-31 23:59:59",
                 "fetched_at": "2026-12-01T08:00:00Z"}
            ]
        })
    }

    fn sample_scheme(id: i64, title: &str, effect_from: Value, effect_to: Value) -> Value {
        json!({
            "id": id, "title": title, "ladder_price": false, "order_index": id,
            "effect_from": effect_from, "effect_to": effect_to,
            "fetched_at": "2026-12-01T08:00:00Z",
            "customers": [
                {"customer_id": 1, "customer_name": "禾川商贸（模拟）", "customer_code": "C001"},
                {"customer_id": 2, "customer_name": "南浦食品（模拟）", "customer_code": "C002"}
            ],
            "items": [
                {"product_id": 1, "product_name": "模拟商品1", "product_code": "P001",
                 "product_model": "M1", "unit_id": 7, "unit_name": "箱",
                 "price": "12,345.67", "remark": "年度协议"},
                {"product_id": 2, "product_name": "模拟商品2", "product_code": "P002",
                 "product_model": "M2", "unit_id": 6, "unit_name": "件",
                 "price": "abc", "remark": ""}
            ]
        })
    }

    fn detail_of(id: i64) -> Value {
        let scheme = match id {
            1 => sample_scheme(1, "年度协议", Value::Null, Value::Null),
            2 => sample_scheme(
                2,
                "已过期方案",
                json!("2025-01-01 00:00:00"),
                json!("2025-12-31 23:59:59"),
            ),
            other => panic!("unexpected scheme id {other}"),
        };
        json!({"ok": true, "scheme": scheme})
    }

    /// 标准镜像桩：无捕获闭包直接转裸 fn 指针。
    fn mirror_transport() -> crate::catalog::TestTransport {
        |path: &str, _data: Value| {
            if let Some(id_part) = path.strip_prefix("/v1/price-schemes/") {
                let id: i64 = id_part
                    .split('?')
                    .next()
                    .unwrap_or("")
                    .parse()
                    .map_err(|_| Error::bad("非法方案编号"))?;
                Ok((StatusCode::OK, detail_of(id)))
            } else {
                Ok((StatusCode::OK, mirror_list()))
            }
        }
    }

    // 价格字符串解析：千分位、空白、两位小数截断与失败原因。
    #[test]
    fn parse_price_cents_handles_separators_and_reports_failures() {
        assert_eq!(parse_price_cents(Some("1234.5")), (Some(123_450), None));
        assert_eq!(parse_price_cents(Some("1,234.56")), (Some(123_456), None));
        assert_eq!(parse_price_cents(Some(" 12 345 ")), (Some(1_234_500), None));
        assert_eq!(parse_price_cents(Some("9.999")), (Some(999), None));
        assert_eq!(
            parse_price_cents(Some("")),
            (None, Some("方案没有价格".into()))
        );
        assert_eq!(parse_price_cents(None), (None, Some("方案没有价格".into())));
        let (cents, reason) = parse_price_cents(Some("abc"));
        assert_eq!(cents, None);
        assert!(reason.unwrap().contains("不是有效的十进制数"));
        let (cents, reason) = parse_price_cents(Some("12345678901234"));
        assert_eq!(cents, None);
        assert!(reason.unwrap().contains("超出可表示范围"));
    }

    // 分页与参数解析：默认值、显式值、空白回退，非法值给中文错误。
    #[test]
    fn page_params_validate_and_slice() {
        assert_eq!(parse_page(None, None).unwrap(), (1, 50));
        assert_eq!(parse_page(Some("3"), Some("10")).unwrap(), (3, 10));
        assert_eq!(parse_page(Some(" 2 "), Some("")).unwrap(), (2, 50));
        assert!(parse_page(Some("0"), None).is_err());
        assert!(parse_page(Some("x"), None).is_err());
        assert!(parse_page(None, Some("201")).is_err());
        assert_eq!(parse_only_active(None).unwrap(), None);
        assert_eq!(parse_only_active(Some("1")).unwrap(), Some(true));
        assert_eq!(parse_only_active(Some("false")).unwrap(), Some(false));
        assert!(parse_only_active(Some("maybe")).is_err());
    }

    // 展平与分页：2 方案 × 2 客户 × 2 商品 = 8 行；大页拿全量断言行内容，再验第二页切片。
    #[tokio::test]
    async fn list_flattens_rows_and_paginates() {
        let (router, auth) = app_with(test_catalog(mirror_transport())).await;
        let cookie = cookie_for(&auth, true, false).await;
        let (status, body) =
            get_json(&router, "/api/price-schemes?page=1&page_size=200", &cookie).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert_eq!(body["total"], 8);
        assert_eq!(body["refreshed_at"], "2026-12-01T08:00:00Z");
        let rows = body["rows"].as_array().unwrap();
        assert_eq!(rows.len(), 8);
        // 命中行：价格含千分位仍应解析为 1234567 分。
        let hit = rows
            .iter()
            .find(|row| {
                row["scheme_id"] == 1 && row["customer_id"] == 1 && row["product_code"] == "P001"
            })
            .expect("命中行");
        assert_eq!(hit["price_cents"], 1_234_567);
        assert_eq!(hit["price"], "12,345.67");
        assert_eq!(hit["product_name"], "模拟商品1");
        assert_eq!(hit["unit_name"], "箱");
        assert_eq!(hit["effective_now"], true);
        assert_eq!(hit["refreshed_at"], "2026-12-01T08:00:00Z");
        assert!(hit.get("parse_error").is_none());
        // 解析失败行：price_cents 为空并带原因。
        let failed = rows
            .iter()
            .find(|row| row["price_cents"].is_null())
            .expect("解析失败行");
        assert!(
            failed["parse_error"]
                .as_str()
                .unwrap()
                .contains("不是有效的十进制数")
        );
        // 过期方案的行 effective_now=false。
        assert!(
            rows.iter()
                .filter(|row| row["scheme_id"] == 2)
                .all(|row| row["effective_now"] == false)
        );
        // 分页切片：page_size=3 时第二页有 3 行。
        let (_, body) = get_json(&router, "/api/price-schemes?page=2&page_size=3", &cookie).await;
        assert_eq!(body["page"], 2);
        assert_eq!(body["page_size"], 3);
        assert_eq!(body["rows"].as_array().map(Vec::len), Some(3));
    }

    // query 过滤与 only_active：命中客户名/商品编码，不区分大小写；total_all 仅在过滤时返回。
    #[tokio::test]
    async fn query_and_only_active_filter_rows() {
        let (router, auth) = app_with(test_catalog(mirror_transport())).await;
        let cookie = cookie_for(&auth, true, false).await;
        let (_, body) = get_json(&router, "/api/price-schemes?query=p001", &cookie).await;
        assert_eq!(body["total"], 4, "{body}");
        assert_eq!(body["total_all"], 8);
        assert!(
            body["rows"]
                .as_array()
                .unwrap()
                .iter()
                .all(|row| row["product_code"] == "P001")
        );
        let (_, body) = get_json(
            &router,
            "/api/price-schemes?query=%E5%8D%97%E6%B5%A6",
            &cookie,
        )
        .await;
        assert_eq!(body["total"], 4, "{body}");
        assert!(
            body["rows"]
                .as_array()
                .unwrap()
                .iter()
                .all(|row| row["customer_name"].as_str().unwrap().contains("南浦"))
        );
        // only_active=true 排除过期方案 2 的 4 行。
        let (_, body) = get_json(&router, "/api/price-schemes?only_active=true", &cookie).await;
        assert_eq!(body["total"], 4, "{body}");
        assert_eq!(body["total_all"], 8);
        assert!(
            body["rows"]
                .as_array()
                .unwrap()
                .iter()
                .all(|row| row["effective_now"] == true)
        );
        // 无过滤时不带 total_all。
        let (_, body) = get_json(&router, "/api/price-schemes", &cookie).await;
        assert!(body.get("total_all").is_none());
    }

    // 明细抓取失败：整体报错（502），不返回残缺表。
    #[tokio::test]
    async fn detail_failure_fails_whole_page() {
        fn failing_transport(path: &str, _data: Value) -> crate::Result<(StatusCode, Value)> {
            let Some(id_part) = path.strip_prefix("/v1/price-schemes/") else {
                return Ok((StatusCode::OK, mirror_list()));
            };
            let id: i64 = id_part
                .split('?')
                .next()
                .unwrap_or("")
                .parse()
                .map_err(|_| Error::bad("非法方案编号"))?;
            if id == 2 {
                return Ok((
                    StatusCode::OK,
                    json!({"ok": false, "error": {"code": "not_found", "message": "镜像里没有价格方案 2"}}),
                ));
            }
            Ok((StatusCode::OK, detail_of(id)))
        }
        let (router, auth) = app_with(test_catalog(failing_transport)).await;
        let cookie = cookie_for(&auth, true, false).await;
        let (status, body) = get_json(&router, "/api/price-schemes", &cookie).await;
        assert_eq!(status, StatusCode::BAD_GATEWAY, "{body}");
        assert!(
            body["error"].as_str().unwrap().contains("方案 2 读取失败"),
            "{body}"
        );
    }

    // 方案数超上限：整表拒绝，中文错误带上限值。
    #[tokio::test]
    async fn scheme_over_limit_is_rejected() {
        fn over_limit_transport(path: &str, _data: Value) -> crate::Result<(StatusCode, Value)> {
            assert!(path.starts_with("/v1/price-schemes"));
            let schemes: Vec<Value> = (1..=301)
                .map(|id| json!({"id": id, "title": format!("方案{id}"), "customers": [], "items": []}))
                .collect();
            Ok((
                StatusCode::OK,
                json!({"ok": true, "refreshed_at": Value::Null, "count": 301, "schemes": schemes}),
            ))
        }
        let (router, auth) = app_with(test_catalog(over_limit_transport)).await;
        let cookie = cookie_for(&auth, true, false).await;
        let (status, body) = get_json(&router, "/api/price-schemes", &cookie).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
        assert!(
            body["error"].as_str().unwrap().contains("超过查询上限 300"),
            "{body}"
        );
    }

    // 参数校验走路由：非法 page/page_size/only_active 返回 400 与中文提示。
    #[tokio::test]
    async fn invalid_query_params_return_chinese_errors() {
        let (router, auth) = app_with(test_catalog(mirror_transport())).await;
        let cookie = cookie_for(&auth, true, false).await;
        for (uri, message) in [
            ("/api/price-schemes?page=0", "page 必须是 1 起始的整数页码"),
            (
                "/api/price-schemes?page_size=999",
                "page_size 必须是 1 到 200 之间的整数",
            ),
            (
                "/api/price-schemes?only_active=yes",
                "only_active 仅接受 true、false、1 或 0",
            ),
        ] {
            let (status, body) = get_json(&router, uri, &cookie).await;
            assert_eq!(status, StatusCode::BAD_REQUEST, "{uri}: {body}");
            assert_eq!(body["error"], message, "{uri}");
        }
    }

    // Demo 模式：查询返回空表带 demo:true；refresh 报「演示模式不支持同步价格方案」。
    #[tokio::test]
    async fn demo_mode_lists_empty_and_blocks_refresh() {
        let (router, auth) = app_with(Catalog::Demo).await;
        let cookie = cookie_for(&auth, true, false).await;
        let (status, body) = get_json(&router, "/api/price-schemes", &cookie).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert_eq!(body["demo"], true);
        assert_eq!(body["rows"].as_array().map(Vec::len), Some(0));
        let (status, body) = post_json(&router, "/api/price-schemes/refresh", &cookie).await;
        assert_eq!(status, StatusCode::BAD_REQUEST, "{body}");
        assert_eq!(body["error"], "演示模式不支持同步价格方案");
    }

    // 鉴权：客户门户查询与同步都是 403；员工可查询但同步 403；未登录 401。
    #[tokio::test]
    async fn auth_gates_list_and_refresh() {
        let (router, auth) = app_with(test_catalog(mirror_transport())).await;
        let customer = cookie_for(&auth, false, true).await;
        let (status, body) = get_json(&router, "/api/price-schemes", &customer).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{body}");
        assert_eq!(body["error"], "当前账号无权执行此操作");
        let (status, body) = post_json(&router, "/api/price-schemes/refresh", &customer).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{body}");
        let staff = cookie_for(&auth, false, false).await;
        let (status, _) = get_json(&router, "/api/price-schemes", &staff).await;
        assert_eq!(status, StatusCode::OK);
        let (status, body) = post_json(&router, "/api/price-schemes/refresh", &staff).await;
        assert_eq!(status, StatusCode::FORBIDDEN, "{body}");
        let (_, body) = get_json(
            &router,
            "/api/price-schemes",
            "sales_session=00000000-0000-0000-0000-000000000000",
        )
        .await;
        assert_eq!(body["error"], "登录已过期，请重新登录");
    }

    // refresh：成功回传 sync 摘要；Bridge 失败（502 upstream_error）翻译为「价格方案同步失败：…」并保留排查提示。
    #[tokio::test]
    async fn refresh_translates_bridge_errors_and_returns_summary() {
        fn ok_refresh_transport(path: &str, _data: Value) -> crate::Result<(StatusCode, Value)> {
            assert_eq!(path, "/v1/price-schemes/refresh");
            Ok((
                StatusCode::OK,
                json!({
                    "ok": true,
                    "sync": {"reason": "manual", "scanned": 3, "parsed": 2, "skipped": 1,
                             "failures": 0, "schemes": 2, "duration_ms": 120,
                             "refreshed_at": "2026-12-04T06:00:00Z"}
                }),
            ))
        }
        let (router, auth) = app_with(test_catalog(ok_refresh_transport)).await;
        let admin = cookie_for(&auth, true, false).await;
        let (status, body) = post_json(&router, "/api/price-schemes/refresh", &admin).await;
        assert_eq!(status, StatusCode::OK, "{body}");
        assert_eq!(body["sync"]["reason"], "manual");
        assert_eq!(body["sync"]["parsed"], 2);
        assert_eq!(body["sync"]["skipped"], 1);
        assert_eq!(body["sync"]["duration_ms"], 120);

        fn failing_refresh_transport(
            path: &str,
            _data: Value,
        ) -> crate::Result<(StatusCode, Value)> {
            assert_eq!(path, "/v1/price-schemes/refresh");
            Ok((
                StatusCode::BAD_GATEWAY,
                json!({
                    "ok": false,
                    "error": {"code": "upstream_error",
                              "message": "本次刷新没有解析到任何价格方案（扫描 50，失败 0），保留旧镜像"}
                }),
            ))
        }
        let (router, auth) = app_with(test_catalog(failing_refresh_transport)).await;
        let admin = cookie_for(&auth, true, false).await;
        let (status, body) = post_json(&router, "/api/price-schemes/refresh", &admin).await;
        assert_eq!(status, StatusCode::BAD_GATEWAY, "{body}");
        let message = body["error"].as_str().unwrap();
        assert!(message.contains("价格方案同步失败"), "{message}");
        assert!(
            message.contains("请检查智邦 Web 账号权限与网络"),
            "{message}"
        );
        assert!(message.contains("保留旧镜像"), "{message}");
        assert!(
            !message.to_lowercase().contains("bearer"),
            "不得泄露令牌: {message}"
        );
    }

    // 未配置 Bridge：查询与同步都返回 503 配置提示。
    #[tokio::test]
    async fn unconfigured_catalog_returns_503() {
        let (router, auth) = app_with(Catalog::Unconfigured).await;
        let admin = cookie_for(&auth, true, false).await;
        let (status, body) = get_json(&router, "/api/price-schemes", &admin).await;
        assert_eq!(status, StatusCode::SERVICE_UNAVAILABLE, "{body}");
        assert_eq!(body["error"], "请配置智邦档案接口或启动演示模式");
        let (status, _) = post_json(&router, "/api/price-schemes/refresh", &admin).await;
        assert_eq!(status, StatusCode::SERVICE_UNAVAILABLE);
    }

    // R6-5/R6-7：query 命中方案标题（中文）；row_key 稳定且全表唯一。
    #[tokio::test]
    async fn scheme_title_matches_and_row_keys_are_stable() {
        let (router, auth) = app_with(test_catalog(mirror_transport())).await;
        let cookie = cookie_for(&auth, true, false).await;
        // 标题命中：query=年度协议 只留方案 1 的 4 行。
        let (_, body) = get_json(
            &router,
            "/api/price-schemes?query=%E5%B9%B4%E5%BA%A6%E5%8D%8F%E8%AE%AE",
            &cookie,
        )
        .await;
        assert_eq!(body["total"], 4, "{body}");
        assert!(
            body["rows"]
                .as_array()
                .unwrap()
                .iter()
                .all(|row| row["scheme_title"] == "年度协议")
        );
        // 全表 row_key 唯一且形如 方案:商品项:客户。
        let (_, body) = get_json(&router, "/api/price-schemes?page_size=200", &cookie).await;
        let rows = body["rows"].as_array().unwrap();
        let mut keys: Vec<&str> = rows
            .iter()
            .map(|row| row["row_key"].as_str().unwrap())
            .collect();
        keys.sort();
        let distinct = keys.len();
        keys.dedup();
        assert_eq!(keys.len(), distinct, "row_key 必须唯一");
        assert!(
            keys.iter().all(|key| key.split(':').count() == 3),
            "{keys:?}"
        );
        assert!(keys.contains(&"1:0:1"));
        assert!(keys.contains(&"2:1:2"));
    }

    // R6-4：60 秒缓存命中（第二次查询不再抓明细）；手动同步成功后缓存失效重抓。
    #[tokio::test]
    async fn cache_hits_until_refresh_invalidates() {
        static BRIDGE_CALLS: std::sync::atomic::AtomicUsize =
            std::sync::atomic::AtomicUsize::new(0);
        fn counting_transport(path: &str, _data: Value) -> crate::Result<(StatusCode, Value)> {
            use std::sync::atomic::Ordering;
            BRIDGE_CALLS.fetch_add(1, Ordering::SeqCst);
            if path == "/v1/price-schemes/refresh" {
                return Ok((
                    StatusCode::OK,
                    json!({"ok": true, "sync": {"reason": "manual", "scanned": 2, "parsed": 2,
                             "skipped": 0, "failures": 0, "schemes": 2, "duration_ms": 10,
                             "refreshed_at": "2026-12-04T06:00:00Z"}}),
                ));
            }
            if let Some(id_part) = path.strip_prefix("/v1/price-schemes/") {
                let id: i64 = id_part
                    .split('?')
                    .next()
                    .unwrap_or("")
                    .parse()
                    .map_err(|_| Error::bad("非法方案编号"))?;
                Ok((StatusCode::OK, detail_of(id)))
            } else {
                Ok((StatusCode::OK, mirror_list()))
            }
        }
        use std::sync::atomic::Ordering;
        BRIDGE_CALLS.store(0, Ordering::SeqCst);
        let (router, auth) = app_with(test_catalog(counting_transport)).await;
        let admin = cookie_for(&auth, true, false).await;
        let (_, body) = get_json(&router, "/api/price-schemes", &admin).await;
        assert_eq!(body["total"], 8, "{body}");
        assert_eq!(
            BRIDGE_CALLS.load(Ordering::SeqCst),
            3,
            "首次：1 列表 + 2 明细"
        );
        // 缓存命中：不再产生新的 Bridge 调用。
        let (_, body) = get_json(&router, "/api/price-schemes?query=p001", &admin).await;
        assert_eq!(body["total"], 4, "{body}");
        assert_eq!(BRIDGE_CALLS.load(Ordering::SeqCst), 3, "缓存命中不得重抓");
        // 手动同步成功后缓存失效，下一次查询重新抓取。
        let (status, _) = post_json(&router, "/api/price-schemes/refresh", &admin).await;
        assert_eq!(status, StatusCode::OK);
        assert_eq!(
            BRIDGE_CALLS.load(Ordering::SeqCst),
            4,
            "同步本身占 1 次调用"
        );
        let (_, body) = get_json(&router, "/api/price-schemes", &admin).await;
        assert_eq!(body["total"], 8, "{body}");
        assert_eq!(
            BRIDGE_CALLS.load(Ordering::SeqCst),
            7,
            "同步后重抓：1 列表 + 2 明细"
        );
    }

    // R6-9：明细完成顺序颠倒时，行序仍按镜像列表顺序与明细内顺序输出，且两次抓取一致。
    #[tokio::test]
    async fn fetch_rows_order_is_stable_across_fetches() {
        // 列表顺序：方案 1（1 个客户 2 个商品项）→ 方案 2（2 个客户各 1 个商品项）。
        fn reordered_list() -> Value {
            json!({"refreshed_at": "2026-12-04T06:00:00Z", "schemes": [
                {"id": 1, "title": "方案甲", "customers": [{"customer_id": 1, "customer_name": "甲客户"}], "items_count": 2},
                {"id": 2, "title": "方案乙", "customers": [{"customer_id": 1, "customer_name": "甲客户"}, {"customer_id": 2, "customer_name": "乙客户"}], "items_count": 1},
            ]})
        }
        fn scheme_detail(id: i64, item_price: &str, customer_ids: &[i64]) -> Value {
            let items: Vec<Value> = customer_ids
                .iter()
                .map(|customer_id| {
                    json!({"product_id": 10 * id + customer_id, "product_name": "商品", "product_code": "P",
                             "unit_id": 7, "unit_name": "箱", "price": item_price})
                })
                .collect();
            json!({"id": id, "title": if id == 1 { "方案甲" } else { "方案乙" }, "fetched_at": "2026-12-04T06:00:00Z",
                     "customers": [{"customer_id": 1, "customer_name": "甲客户"}, {"customer_id": 2, "customer_name": "乙客户"}],
                     "items": items})
        }
        // 方案 2 的明细先返回（模拟完成顺序颠倒）；测试桩路径会把查询串并进来。
        fn shuffled_transport(path: &str, _data: Value) -> crate::Result<(StatusCode, Value)> {
            if path.starts_with("/v1/price-schemes/refresh") {
                return Ok((
                    StatusCode::OK,
                    json!({"ok": true, "sync": {"reason": "manual", "scanned": 2, "parsed": 2,
                             "skipped": 0, "failures": 0, "schemes": 2, "duration_ms": 5,
                             "refreshed_at": "2026-12-04T06:00:05Z"}}),
                ));
            }
            let rest = path.strip_prefix("/v1/price-schemes/");
            if rest == Some("2") || rest == Some("2?") {
                Ok((
                    StatusCode::OK,
                    json!({"ok": true, "scheme": scheme_detail(2, "200", &[1, 2])}),
                ))
            } else if rest == Some("1") || rest == Some("1?") {
                std::thread::sleep(std::time::Duration::from_millis(30));
                Ok((
                    StatusCode::OK,
                    json!({"ok": true, "scheme": scheme_detail(1, "100", &[1])}),
                ))
            } else {
                Ok((StatusCode::OK, reordered_list()))
            }
        }
        let (router, auth) = app_with(test_catalog(shuffled_transport)).await;
        let cookie = cookie_for(&auth, true, false).await;
        let key = |body: &Value| -> Vec<String> {
            body["rows"]
                .as_array()
                .unwrap()
                .iter()
                .map(|row| row["row_key"].as_str().unwrap().to_owned())
                .collect()
        };
        let (_, first) = get_json(&router, "/api/price-schemes?page_size=200", &cookie).await;
        let first_keys = key(&first);
        // 行序 = 镜像列表顺序（方案 1 → 方案 2）×（商品项 × 客户）。
        assert_eq!(
            first_keys,
            vec!["1:0:1", "1:0:2", "2:0:1", "2:0:2", "2:1:1", "2:1:2"],
            "{first_keys:?}"
        );
        // 缓存过期场景不便等待 60 秒：绕过缓存直接比对第二次真实抓取（刷新缓存 TTL 用同步失效代替）。
        let (status, _) = post_json(&router, "/api/price-schemes/refresh", &cookie).await;
        assert_eq!(status, StatusCode::OK);
        let (_, second) = get_json(&router, "/api/price-schemes?page_size=200", &cookie).await;
        assert_eq!(key(&second), first_keys, "两次抓取的行序必须一致");
    }
}
