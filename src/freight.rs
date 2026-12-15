use super::catalog::{Catalog, CatalogRead};
use super::policy_import::{self, CsvRow};
use super::rebate_gift_rules::RequiredOption;
use super::{AppState, Error, Identity, Result, directory, rules};
use axum::{
    Json,
    body::{Body, Bytes},
    extract::{Path, Query, State},
    http::{StatusCode, header},
    response::Response,
};
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, SqliteConnection, SqlitePool};
use std::collections::{BTreeMap, BTreeSet, HashMap};

/// 客户商品运费规则（数据库行）。
#[derive(Serialize, FromRow)]
pub(super) struct Rate {
    customer_id: i64,
    product_id: i64,
    unit_id: i64,
    revision: i64,
    unit_cents: i64,
}

/// 对外展示的规则：附智邦客户/商品名称，解析失败只留 null，不影响列表。
#[derive(Serialize)]
pub(super) struct RateView {
    customer_id: i64,
    product_id: i64,
    unit_id: i64,
    unit_name: Option<String>,
    revision: i64,
    unit_cents: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    customer_name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    product_name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    product_code: Option<String>,
}

#[derive(Deserialize)]
pub(super) struct Filter {
    customer_id: Option<i64>,
    product_id: Option<i64>,
    unit_id: Option<i64>,
    offset: Option<i64>,
}

#[derive(Deserialize)]
pub(super) struct RateInput {
    unit_cents: i64,
    expected_revision: RequiredOption<i64>,
}

#[derive(Deserialize)]
pub(super) struct Revision {
    expected_revision: Option<i64>,
}

#[derive(Deserialize)]
pub(super) struct AdoptInput {
    expected_revision: RequiredOption<i64>,
}

#[derive(Serialize)]
pub(super) struct RatePage {
    rates: Vec<RateView>,
    previous_offset: Option<i64>,
    next_offset: Option<i64>,
}

/// 手填运费留痕（数据库行）。
#[derive(FromRow)]
pub(super) struct ManualRow {
    id: i64,
    order_id: String,
    order_number: String,
    customer_id: i64,
    product_id: i64,
    unit_id: Option<i64>,
    current_revision: Option<i64>,
    unit_cents: i64,
    quantity: i64,
    created_at: String,
    created_by: Option<String>,
}

#[derive(Deserialize)]
pub(super) struct ManualFilter {
    customer_id: Option<i64>,
    product_id: Option<i64>,
    unit_id: Option<i64>,
    offset: Option<i64>,
}

impl ManualFilter {
    /// 从查询串解析筛选条件；非法值给中文错误，不要落到 axum 的英文 400。
    pub(super) fn from_query(params: &HashMap<String, String>) -> Result<Self> {
        fn number(name: &str, raw: Option<&String>) -> Result<Option<i64>> {
            match raw
                .map(|value| value.trim())
                .filter(|value| !value.is_empty())
            {
                None => Ok(None),
                Some(value) => value
                    .parse::<i64>()
                    .map(Some)
                    .map_err(|_| Error::bad(format!("{name}须为整数").as_str())),
            }
        }
        Ok(Self {
            customer_id: number("customer_id", params.get("customer_id"))?,
            product_id: number("product_id", params.get("product_id"))?,
            unit_id: number("unit_id", params.get("unit_id"))?,
            offset: number("offset", params.get("offset"))?,
        })
    }
}

#[derive(Serialize)]
pub(super) struct ManualEntry {
    id: i64,
    order_id: String,
    order_number: String,
    customer_id: i64,
    #[serde(skip_serializing_if = "Option::is_none")]
    customer_name: Option<String>,
    product_id: i64,
    unit_id: Option<i64>,
    unit_name: Option<String>,
    current_revision: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    product_name: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    product_code: Option<String>,
    unit_cents: i64,
    quantity: i64,
    created_at: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    created_by: Option<String>,
}

#[derive(Serialize)]
pub(super) struct ManualPage {
    entries: Vec<ManualEntry>,
    previous_offset: Option<i64>,
    next_offset: Option<i64>,
}

const PAGE_SIZE: i64 = 50;

#[derive(Clone, Default)]
struct Names {
    units: BTreeMap<i64, String>,
    customer_name: Option<String>,
    product_name: Option<String>,
    product_code: Option<String>,
}

/// 名称解析：先按客户去重，再按客户分组批量取商品，单请求内复用结果。
///
/// 智邦档案查询失败（客户或商品不存在、网关超时）只让对应名称留空，
/// 不让一页运费清单整体失败；商品按客户分组一次取回，避免逐行 N+1。
async fn resolve_names(
    catalog: &Catalog,
    pairs: impl IntoIterator<Item = (i64, i64)>,
) -> HashMap<(i64, i64), Names> {
    let mut wanted: BTreeMap<i64, BTreeSet<i64>> = BTreeMap::new();
    for (customer_id, product_id) in pairs {
        wanted.entry(customer_id).or_default().insert(product_id);
    }
    let mut names = HashMap::new();
    for (customer_id, product_ids) in wanted {
        let customer_name = catalog
            .customers(Some(customer_id), "")
            .await
            .ok()
            .and_then(|rows| rows.into_iter().next())
            .map(|customer| customer.name);
        let ids = product_ids.iter().copied().collect::<Vec<_>>();
        let mut products = catalog
            .products(customer_id, &ids, "", CatalogRead::Cached)
            .await
            .map(|rows| {
                rows.into_iter()
                    .map(|product| (product.id, directory::ProductChoice::from(product)))
                    .collect::<HashMap<_, _>>()
            })
            .unwrap_or_default();
        for product_id in product_ids {
            let product = products.remove(&product_id).unwrap_or_default();
            names.insert(
                (customer_id, product_id),
                Names {
                    customer_name: customer_name.clone(),
                    product_name: (product.id > 0).then_some(product.name),
                    product_code: (product.id > 0).then_some(product.code),
                    units: product.units,
                },
            );
        }
    }
    names
}

fn rate_view(rate: Rate, names: Option<&Names>) -> RateView {
    RateView {
        customer_id: rate.customer_id,
        product_id: rate.product_id,
        unit_id: rate.unit_id,
        unit_name: names.and_then(|names| names.units.get(&rate.unit_id).cloned()),
        revision: rate.revision,
        unit_cents: rate.unit_cents,
        customer_name: names.and_then(|names| names.customer_name.clone()),
        product_name: names.and_then(|names| names.product_name.clone()),
        product_code: names.and_then(|names| names.product_code.clone()),
    }
}

pub(super) fn validate_unit(
    snapshot: &directory::Snapshot,
    customer_id: i64,
    product_id: i64,
    unit_id: i64,
) -> Result<()> {
    if !snapshot
        .customers
        .iter()
        .any(|customer| customer.id == customer_id)
    {
        return Err(Error::bad("请选择有效客户"));
    }
    if unit_id <= 0
        || !snapshot
            .products
            .iter()
            .any(|product| product.id == product_id && product.units.contains_key(&unit_id))
    {
        return Err(Error::bad("请选择该商品有效的销售单位"));
    }
    Ok(())
}

pub(super) async fn upsert_unit_cents(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: i64,
    unit_id: i64,
    unit_cents: i64,
) -> Result<RateView> {
    if !rules::valid_id(customer_id) || !rules::valid_id(product_id) || unit_id <= 0 {
        return Err(Error::bad("请选择有效的智邦客户和商品"));
    }
    if !(0..=1_000_000).contains(&unit_cents) {
        return Err(Error::bad("每单位运费须为 0 至 10000 元"));
    }
    sqlx::query(
        "INSERT INTO customer_product_freight(customer_id, product_id, unit_id, unit_cents) VALUES (?,?,?,?)
         ON CONFLICT(customer_id,product_id,unit_id) DO UPDATE SET unit_cents=excluded.unit_cents",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(unit_id)
    .bind(unit_cents)
    .execute(&mut *conn)
    .await?;
    let stored = current(conn, customer_id, product_id, unit_id)
        .await?
        .filter(|rate| rate.unit_cents == unit_cents)
        .ok_or_else(|| {
            Error(
                StatusCode::INTERNAL_SERVER_ERROR,
                "运费规则写入后读回不一致".into(),
            )
        })?;
    Ok(rate_view(stored, None))
}

async fn current(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: i64,
    unit_id: i64,
) -> Result<Option<Rate>> {
    Ok(sqlx::query_as(
        "SELECT * FROM freight_rates WHERE customer_id=? AND product_id=? AND unit_id=?",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(unit_id)
    .fetch_optional(conn)
    .await?)
}

pub(super) async fn check_revision(
    conn: &mut SqliteConnection,
    customer_id: i64,
    product_id: i64,
    unit_id: i64,
    expected: Option<i64>,
) -> Result<Option<i64>> {
    let rate = current(conn, customer_id, product_id, unit_id).await?;
    if rate.as_ref().map(|rate| rate.revision) != expected {
        return Err(Error::conflict(
            "运费规则已被其他操作修改，请重新读取后再保存",
        ));
    }
    Ok(rate.map(|rate| rate.unit_cents))
}

pub(super) async fn for_customer(
    conn: &mut SqliteConnection,
    customer_id: i64,
) -> Result<HashMap<(i64, i64), i64>> {
    let rates = sqlx::query_as::<_, (i64, i64, i64)>(
        "SELECT product_id,unit_id,unit_cents FROM customer_product_freight WHERE customer_id=?",
    )
    .bind(customer_id)
    .fetch_all(conn)
    .await?;
    Ok(rates
        .into_iter()
        .map(|(product, unit, cents)| ((product, unit), cents))
        .collect())
}

/// 订单提交成功时写入手填运费留痕：调用方在订单事务内调用，失败随事务一起回滚。
pub(super) async fn record_manual_entries(
    conn: &mut SqliteConnection,
    order_id: &str,
    order_number: &str,
    customer_id: i64,
    entries: &[&super::Line],
    created_by: Option<&str>,
    created_at: &str,
) -> Result<()> {
    for line in entries {
        sqlx::query(
            "INSERT INTO freight_manual_entries
             (order_id,order_number,customer_id,product_id,unit_id,unit_cents,quantity,created_at,created_by)
             VALUES(?,?,?,?,?,?,?,?,?)",
        )
        .bind(order_id)
        .bind(order_number)
        .bind(customer_id)
        .bind(line.product_id)
        .bind((line.unit_id>0).then_some(line.unit_id))
        .bind(line.freight_unit_cents)
        .bind(line.quantity)
        .bind(created_at)
        .bind(created_by)
        .execute(&mut *conn)
        .await?;
    }
    Ok(())
}

pub(super) async fn list(
    user: Identity,
    State(state): State<AppState>,
    Query(filter): Query<Filter>,
) -> Result<Json<RatePage>> {
    rules::require_admin(user)?;
    let offset = filter.offset.unwrap_or(0);
    if !(0..=i64::MAX - PAGE_SIZE).contains(&offset) {
        return Err(Error::bad("运费规则分页参数无效"));
    }
    let mut rates = sqlx::query_as::<_, Rate>(
        "SELECT * FROM freight_rates
         WHERE (?1 IS NULL OR customer_id=?1) AND (?2 IS NULL OR product_id=?2)
         AND (?3 IS NULL OR unit_id=?3)
         ORDER BY customer_id,product_id,unit_id LIMIT ?4 OFFSET ?5",
    )
    .bind(filter.customer_id)
    .bind(filter.product_id)
    .bind(filter.unit_id)
    .bind(PAGE_SIZE + 1)
    .bind(offset)
    .fetch_all(&state.db)
    .await?;
    let next_offset = (rates.len() > PAGE_SIZE as usize).then_some(offset + PAGE_SIZE);
    let previous_offset = (offset > 0).then_some((offset - PAGE_SIZE).max(0));
    rates.truncate(PAGE_SIZE as usize);
    let names = resolve_names(
        &state.catalog,
        rates.iter().map(|rate| (rate.customer_id, rate.product_id)),
    )
    .await;
    let rates = rates
        .into_iter()
        .map(|rate| {
            let names = names.get(&(rate.customer_id, rate.product_id));
            rate_view(rate, names)
        })
        .collect();
    Ok(Json(RatePage {
        rates,
        previous_offset,
        next_offset,
    }))
}

pub(super) async fn save(
    user: Identity,
    State(state): State<AppState>,
    Path((customer_id, product_id, unit_id)): Path<(i64, i64, i64)>,
    Json(input): Json<RateInput>,
) -> Result<Json<RateView>> {
    rules::require_admin(user)?;
    let directory = state.catalog.directory_for_import().await?;
    validate_unit(&directory, customer_id, product_id, unit_id)?;
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    check_revision(
        &mut tx,
        customer_id,
        product_id,
        unit_id,
        input.expected_revision.into_option(),
    )
    .await?;
    let rate =
        upsert_unit_cents(&mut tx, customer_id, product_id, unit_id, input.unit_cents).await?;
    tx.commit().await?;
    Ok(Json(rate.with_names(&directory)))
}

impl RateView {
    fn with_names(mut self, directory: &directory::Snapshot) -> Self {
        self.customer_name = directory
            .customers
            .iter()
            .find(|customer| customer.id == self.customer_id)
            .map(|customer| customer.name.clone());
        if let Some(product) = directory
            .products
            .iter()
            .find(|product| product.id == self.product_id)
        {
            self.product_name = Some(product.name.clone());
            self.product_code = Some(product.code.clone());
            self.unit_name = product.units.get(&self.unit_id).cloned();
        }
        self
    }
}

pub(super) async fn remove(
    user: Identity,
    State(db): State<SqlitePool>,
    Path((customer_id, product_id, unit_id)): Path<(i64, i64, i64)>,
    Query(revision): Query<Revision>,
) -> Result<StatusCode> {
    rules::require_admin(user)?;
    let expected = revision
        .expected_revision
        .ok_or_else(|| Error::bad("请提供当前运费规则版本"))?;
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    check_revision(&mut tx, customer_id, product_id, unit_id, Some(expected)).await?;
    sqlx::query(
        "DELETE FROM customer_product_freight WHERE customer_id=? AND product_id=? AND unit_id=?",
    )
    .bind(customer_id)
    .bind(product_id)
    .bind(unit_id)
    .execute(&mut *tx)
    .await?;
    tx.commit().await?;
    Ok(StatusCode::NO_CONTENT)
}

/// 手填运费清单：按提交时间倒序分页，附客户/商品名称。
pub(super) async fn list_manual(
    user: Identity,
    State(state): State<AppState>,
    Query(params): Query<HashMap<String, String>>,
) -> Result<Json<ManualPage>> {
    rules::require_admin(user)?;
    let filter = ManualFilter::from_query(&params)?;
    let offset = filter.offset.unwrap_or(0);
    if !(0..=i64::MAX - PAGE_SIZE).contains(&offset) {
        return Err(Error::bad("手填运费分页参数无效"));
    }
    let mut rows = sqlx::query_as::<_, ManualRow>(
        "SELECT manual.*,rate.revision AS current_revision
         FROM freight_manual_entries manual LEFT JOIN freight_rates rate USING(customer_id,product_id,unit_id)
         WHERE (?1 IS NULL OR customer_id=?1) AND (?2 IS NULL OR product_id=?2)
         AND (?3 IS NULL OR unit_id=?3)
         ORDER BY created_at DESC, id DESC LIMIT ?4 OFFSET ?5",
    )
    .bind(filter.customer_id)
    .bind(filter.product_id)
    .bind(filter.unit_id)
    .bind(PAGE_SIZE + 1)
    .bind(offset)
    .fetch_all(&state.db)
    .await?;
    let next_offset = (rows.len() > PAGE_SIZE as usize).then_some(offset + PAGE_SIZE);
    let previous_offset = (offset > 0).then_some((offset - PAGE_SIZE).max(0));
    rows.truncate(PAGE_SIZE as usize);
    let names = resolve_names(
        &state.catalog,
        rows.iter().map(|row| (row.customer_id, row.product_id)),
    )
    .await;
    let entries = rows
        .into_iter()
        .map(|row| {
            let names = names.get(&(row.customer_id, row.product_id));
            ManualEntry {
                id: row.id,
                order_id: row.order_id,
                order_number: row.order_number,
                customer_id: row.customer_id,
                customer_name: names.and_then(|names| names.customer_name.clone()),
                product_id: row.product_id,
                unit_id: row.unit_id,
                current_revision: row.current_revision,
                unit_name: row.unit_id.and_then(|id| names?.units.get(&id).cloned()),
                product_name: names.and_then(|names| names.product_name.clone()),
                product_code: names.and_then(|names| names.product_code.clone()),
                unit_cents: row.unit_cents,
                quantity: row.quantity,
                created_at: row.created_at,
                created_by: row.created_by,
            }
        })
        .collect();
    Ok(Json(ManualPage {
        entries,
        previous_offset,
        next_offset,
    }))
}

/// 手填记录 id 一律按「找不到」处理：非数字、溢出、零和负数都返回同一条中文 404，
/// 不把 axum 的英文路径解析错误或数据库类型错误暴露给前端。
fn manual_entry_id(raw: &str) -> Result<i64> {
    raw.parse::<i64>()
        .ok()
        .filter(|id| *id > 0)
        .ok_or_else(|| Error::missing("手填运费记录不存在"))
}

pub(super) async fn adopt(
    user: Identity,
    State(state): State<AppState>,
    Path(raw): Path<String>,
    body: Bytes,
) -> Result<Json<RateView>> {
    rules::require_admin(user)?;
    let id = manual_entry_id(&raw)?;
    let exists = sqlx::query_scalar::<_, bool>(
        "SELECT EXISTS(SELECT 1 FROM freight_manual_entries WHERE id=?)",
    )
    .bind(id)
    .fetch_one(&state.db)
    .await?;
    if !exists {
        return Err(Error::missing("手填运费记录不存在"));
    }
    let input: AdoptInput = serde_json::from_slice(&body)
        .map_err(|_| Error::bad("请求体格式不正确，请重新读取手填记录"))?;
    let RequiredOption::Present(expected_revision) = input.expected_revision;
    let directory = state.catalog.directory_for_import().await?;
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    let (customer_id, product_id, unit_id, unit_cents) = sqlx::query_as::<
        _,
        (i64, i64, Option<i64>, i64),
    >(
        "SELECT customer_id,product_id,unit_id,unit_cents FROM freight_manual_entries WHERE id=?",
    )
    .bind(id)
    .fetch_optional(&mut *tx)
    .await?
    .ok_or_else(|| Error::missing("手填运费记录不存在"))?;
    let unit_id = unit_id.ok_or_else(|| Error::bad("手填记录缺少销售单位，无法采纳"))?;
    validate_unit(&directory, customer_id, product_id, unit_id)?;
    check_revision(&mut tx, customer_id, product_id, unit_id, expected_revision).await?;
    let rate = upsert_unit_cents(&mut tx, customer_id, product_id, unit_id, unit_cents).await?;
    tx.commit().await?;
    Ok(Json(rate.with_names(&directory)))
}

// ---- 运费规则 CSV 批量导入 ----

const IMPORT_COLUMNS: [&str; 6] = [
    "customer_code",
    "customer_name",
    "product_code",
    "product_name",
    "unit_name",
    "unit_price",
];
/// 模板固定为「表头 + 一行示例」；编号与名称二选一即可，示例两样都给，便于对照。
const IMPORT_TEMPLATE: &str = "customer_code,customer_name,product_code,product_name,unit_name,unit_price\n\
C001,禾川商贸（演示）,DEMO-001,荞麦窝窝头,箱,12.50\n";
const MAX_IMPORT_UNIT_CENTS: i64 = 1_000_000;

/// 预览和确认共用的入参：`overwrite` 只在确认时生效，预览带上它可以把
/// 冲突行提前显示成 `update`。
#[derive(Deserialize)]
pub(super) struct ImportInput {
    content: String,
    preview_token: Option<String>,
    #[serde(default)]
    overwrite: bool,
}

#[derive(Serialize)]
pub(super) struct PreviewRow {
    unit_id: Option<i64>,
    unit_name: String,
    line: u64,
    customer_code: String,
    customer_name: Option<String>,
    product_code: String,
    product_name: Option<String>,
    unit_price_cents: Option<i64>,
    status: &'static str,
    message: Option<String>,
}

#[derive(Serialize, Default)]
pub(super) struct PreviewSummary {
    total: usize,
    new: usize,
    update: usize,
    unchanged: usize,
    conflict: usize,
    error: usize,
}

#[derive(Serialize)]
pub(super) struct Preview {
    preview_token: Option<String>,
    rows: Vec<PreviewRow>,
    summary: PreviewSummary,
}

#[derive(Serialize)]
pub(super) struct ImportError {
    line: u64,
    message: String,
}

#[derive(Serialize)]
pub(super) struct ConfirmResult {
    created: usize,
    updated: usize,
    skipped: usize,
    errors: Vec<ImportError>,
}

/// 智邦档案里的一条客户或商品，编号、名称与 ID 一起带出来，
/// 预览时既能显示用户填的编号解释了哪条档案，也能回填名称。
#[derive(Clone, Serialize)]
struct ArchiveRecord {
    id: i64,
    code: String,
    name: String,
}

/// 按编号与名称各建一份索引；编号不区分大小写，名称按去空格后的原文精确匹配
/// （与 `policy_import` 的取法一致）。
#[derive(Default)]
struct ArchiveIndex {
    by_code: HashMap<String, Vec<ArchiveRecord>>,
    by_name: HashMap<String, Vec<ArchiveRecord>>,
}

enum Match<'a> {
    None,
    One(&'a ArchiveRecord),
    Many,
}

impl ArchiveIndex {
    fn insert(&mut self, record: ArchiveRecord) {
        let name = record.name.trim().to_owned();
        if !name.is_empty() {
            self.by_name.entry(name).or_default().push(record.clone());
        }
        let code = import_key(&record.code);
        if !code.is_empty() {
            self.by_code.entry(code).or_default().push(record);
        }
    }

    /// 编号与名称二选一：填哪列就核哪列，两列都填必须指向同一条档案。
    fn resolve(
        &self,
        code: &str,
        name: &str,
        kind: &str,
    ) -> std::result::Result<ArchiveRecord, String> {
        let code = code.trim();
        let name = name.trim();
        if code.is_empty() && name.is_empty() {
            return Err(format!("请填写{kind}编号或{kind}名称"));
        }
        let by_code = if code.is_empty() {
            None
        } else {
            match pick(self.by_code.get(&import_key(code))) {
                Match::None => {
                    return Err(format!(
                        "在智邦{kind}档案中找不到{kind}编号「{code}」，请核对编号"
                    ));
                }
                Match::Many => {
                    return Err(format!("{kind}编号「{code}」对应多个{kind}，请核对档案"));
                }
                Match::One(record) => Some(record),
            }
        };
        let by_name = if name.is_empty() {
            None
        } else {
            match pick(self.by_name.get(name)) {
                Match::None => {
                    return Err(format!(
                        "在智邦{kind}档案中找不到{kind}名称「{name}」，请核对名称"
                    ));
                }
                Match::Many => {
                    return Err(format!("{kind}名称「{name}」对应多个{kind}，请改填编号"));
                }
                Match::One(record) => Some(record),
            }
        };
        match (by_code, by_name) {
            (Some(by_code), Some(by_name)) if by_code.id != by_name.id => Err(format!(
                "{kind}名称「{name}」与编号「{code}」指向不同{kind}，请核对档案"
            )),
            (Some(record), _) | (_, Some(record)) => Ok(record.clone()),
            (None, None) => unreachable!("上面已拦截两列都为空"),
        }
    }
}

fn pick(records: Option<&Vec<ArchiveRecord>>) -> Match<'_> {
    let records = records.map(Vec::as_slice).unwrap_or(&[]);
    // 同一 id 在档案里重复出现时不算多义。
    let mut unique: Vec<&ArchiveRecord> = Vec::with_capacity(records.len());
    for record in records {
        if !unique.iter().any(|existing| existing.id == record.id) {
            unique.push(record);
        }
    }
    match (unique.first(), unique.get(1)) {
        (None, _) => Match::None,
        (Some(record), None) => Match::One(record),
        _ => Match::Many,
    }
}

fn import_key(raw: &str) -> String {
    raw.trim().to_lowercase()
}

/// 智邦档案里按编号和名称索引的客户/商品，用来把 CSV 一行换成 ID 与名称。
struct ImportDirectory {
    units: HashMap<i64, BTreeMap<i64, String>>,
    customers: ArchiveIndex,
    products: ArchiveIndex,
}

impl ImportDirectory {
    fn new(snapshot: &directory::Snapshot) -> Self {
        let mut customers = ArchiveIndex::default();
        for customer in &snapshot.customers {
            customers.insert(ArchiveRecord {
                id: customer.id,
                code: customer.code.clone().unwrap_or_default(),
                name: customer.name.clone(),
            });
        }
        let mut products = ArchiveIndex::default();
        for product in &snapshot.products {
            products.insert(ArchiveRecord {
                id: product.id,
                code: product.code.clone(),
                name: product.name.clone(),
            });
        }
        Self {
            units: snapshot
                .products
                .iter()
                .map(|product| (product.id, product.units.clone()))
                .collect(),
            customers,
            products,
        }
    }
}

/// 一行 CSV 解析后的中间结果：填写的编号/名称、能匹配到的档案，以及第一条错误。
#[derive(Serialize)]
struct ImportEntry {
    unit_id: Option<i64>,
    unit_name: String,
    revision: Option<i64>,
    existing: Option<i64>,
    line: u64,
    customer_code: String,
    customer_name: String,
    product_code: String,
    product_name: String,
    customer: Option<ArchiveRecord>,
    product: Option<ArchiveRecord>,
    unit_cents: Option<i64>,
    error: Option<String>,
}

impl ImportEntry {
    fn coordinate(&self) -> (i64, i64, i64) {
        (
            self.customer.as_ref().expect("已校验").id,
            self.product.as_ref().expect("已校验").id,
            self.unit_id.expect("已校验"),
        )
    }
}

async fn prepare_import(state: &AppState, content: &str) -> Result<Vec<ImportEntry>> {
    let rows = policy_import::parse(content, &IMPORT_COLUMNS)?;
    let snapshot = state.catalog.directory_for_import().await?;
    let directory = ImportDirectory::new(&snapshot);
    Ok(read_import_rows(rows, &directory))
}

fn read_import_rows(rows: Vec<CsvRow>, directory: &ImportDirectory) -> Vec<ImportEntry> {
    let mut entries = Vec::with_capacity(rows.len());
    for row in rows {
        let customer_code = row.text(0).trim().to_owned();
        let customer_name = row.text(1).trim().to_owned();
        let product_code = row.text(2).trim().to_owned();
        let product_name = row.text(3).trim().to_owned();
        let mut entry = ImportEntry {
            unit_id: None,
            unit_name: row.text(4).trim().to_owned(),
            revision: None,
            existing: None,
            line: row.line(),
            customer_code: customer_code.clone(),
            customer_name: customer_name.clone(),
            product_code: product_code.clone(),
            product_name: product_name.clone(),
            customer: None,
            product: None,
            unit_cents: None,
            error: None,
        };
        match directory
            .customers
            .resolve(&customer_code, &customer_name, "客户")
        {
            Ok(customer) => entry.customer = Some(customer),
            Err(message) => entry.error = Some(message),
        }
        if entry.error.is_none() {
            match directory
                .products
                .resolve(&product_code, &product_name, "商品")
            {
                Ok(product) => entry.product = Some(product),
                Err(message) => entry.error = Some(message),
            }
        }
        if entry.error.is_none() {
            let product = entry.product.as_ref().expect("已校验");
            let mut matches = directory.units[&product.id].iter().filter(|(id, name)| {
                **id > 0 && !entry.unit_name.is_empty() && name.trim() == entry.unit_name
            });
            match (matches.next(), matches.next()) {
                (Some((&id, _)), None) => entry.unit_id = Some(id),
                _ => entry.error = Some("请填写该商品唯一匹配的销售单位名称".into()),
            }
        }
        if entry.error.is_none() {
            match policy_import::decimal_hundredths(row.text(5)) {
                Some(cents) if (0..=MAX_IMPORT_UNIT_CENTS).contains(&cents) => {
                    entry.unit_cents = Some(cents);
                }
                _ => {
                    entry.error = Some("每单位运费必须为 0 至 10000，最多两位小数".into());
                }
            }
        }
        entries.push(entry);
    }
    mark_duplicates(&mut entries);
    entries
}

fn mark_duplicates(entries: &mut [ImportEntry]) {
    let mut seen = HashMap::new();
    for entry in entries.iter_mut() {
        if entry.error.is_some() {
            continue;
        }
        let key = entry.coordinate();
        match seen.get(&key) {
            Some(first) => {
                entry.error = Some(format!(
                    "文件内重复：与第 {first} 行指向同一条「客户 × 商品 × 销售单位」，请删掉重复行"
                ));
            }
            None => {
                seen.insert(key, entry.line);
            }
        }
    }
}

fn money(cents: i64) -> String {
    format!("{}.{:02} 元", cents / 100, cents % 100)
}

pub(super) async fn latest_revision(
    conn: &mut SqliteConnection,
    customer: i64,
    product: i64,
    unit: i64,
) -> Result<Option<i64>> {
    Ok(sqlx::query_scalar("SELECT MAX(id) FROM customer_product_freight_audit WHERE customer_id=? AND product_id=? AND unit_id=?").bind(customer).bind(product).bind(unit).fetch_one(conn).await?)
}

async fn preview_payload(
    conn: &mut SqliteConnection,
    identity: &Identity,
    input: &ImportInput,
    entries: &mut [ImportEntry],
) -> Result<Vec<u8>> {
    for entry in entries.iter_mut().filter(|entry| entry.error.is_none()) {
        let (customer, product, unit) = entry.coordinate();
        let rate = current(conn, customer, product, unit).await?;
        entry.existing = rate.as_ref().map(|rate| rate.unit_cents);
        entry.revision = match rate {
            Some(rate) => Some(rate.revision),
            None => latest_revision(conn, customer, product, unit).await?,
        };
    }
    Ok(serde_json::to_vec(&(
        "freight",
        &identity.username,
        &input.content,
        input.overwrite,
        entries,
    ))?)
}

pub(super) async fn import_template(identity: Identity) -> Result<Response> {
    rules::require_admin(identity)?;
    Response::builder()
        .header(header::CONTENT_TYPE, "text/csv; charset=utf-8")
        .header(
            header::CONTENT_DISPOSITION,
            "attachment; filename=\"freight-import-template.csv\"",
        )
        .header(header::CACHE_CONTROL, "no-store")
        .body(Body::from(IMPORT_TEMPLATE))
        .map_err(|_| Error(StatusCode::INTERNAL_SERVER_ERROR, "无法生成下载响应".into()))
}

pub(super) async fn import_preview(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<ImportInput>,
) -> Result<Json<Preview>> {
    rules::require_admin(identity.clone())?;
    let mut entries = prepare_import(&state, &input.content).await?;
    let mut tx = state.db.begin().await?;
    let payload = preview_payload(&mut tx, &identity, &input, &mut entries).await?;
    tx.commit().await?;
    let mut summary = PreviewSummary::default();
    let mut rows = Vec::with_capacity(entries.len());
    for entry in entries {
        let (status, message) = match &entry.error {
            Some(error) => ("error", Some(error.clone())),
            None => {
                let cents = entry.unit_cents.expect("已校验");
                match entry.existing.as_ref() {
                    None => ("new", None),
                    Some(&existing) if existing == cents => ("unchanged", None),
                    Some(_) if input.overwrite => ("update", None),
                    Some(&existing) => (
                        "conflict",
                        Some(format!(
                            "已存在规则 {}，未勾选「覆盖已存在规则」将跳过",
                            money(existing)
                        )),
                    ),
                }
            }
        };
        summary.total += 1;
        match status {
            "new" => summary.new += 1,
            "update" => summary.update += 1,
            "unchanged" => summary.unchanged += 1,
            "conflict" => summary.conflict += 1,
            _ => summary.error += 1,
        }
        rows.push(PreviewRow {
            unit_id: entry.unit_id,
            unit_name: entry.unit_name,
            line: entry.line,
            customer_code: entry
                .customer
                .as_ref()
                .map(|customer| customer.code.clone())
                .filter(|code| !code.is_empty())
                .unwrap_or(entry.customer_code),
            customer_name: Some(match &entry.customer {
                Some(customer) => customer.name.clone(),
                None => entry.customer_name,
            })
            .filter(|name| !name.is_empty()),
            product_code: entry
                .product
                .as_ref()
                .map(|product| product.code.clone())
                .filter(|code| !code.is_empty())
                .unwrap_or(entry.product_code),
            product_name: Some(match &entry.product {
                Some(product) => product.name.clone(),
                None => entry.product_name,
            })
            .filter(|name| !name.is_empty()),
            unit_price_cents: entry.unit_cents,
            status,
            message,
        });
    }
    let preview_token = (summary.error == 0).then(|| policy_import::sign_preview(&payload));
    Ok(Json(Preview {
        rows,
        summary,
        preview_token,
    }))
}

pub(super) async fn import_confirm(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<ImportInput>,
) -> Result<Json<ConfirmResult>> {
    rules::require_admin(identity.clone())?;
    let mut entries = prepare_import(&state, &input.content).await?;
    if let Some(entry) = entries.iter().find(|entry| entry.error.is_some()) {
        return Err(Error::bad(&format!(
            "第 {} 行：{}，整批未导入",
            entry.line,
            entry.error.as_deref().unwrap_or_default()
        )));
    }
    let token = input
        .preview_token
        .as_deref()
        .ok_or_else(|| Error::bad("请先预检运费文件"))?;
    let mut transaction = state.db.begin_with("BEGIN IMMEDIATE").await?;
    let payload = preview_payload(&mut transaction, &identity, &input, &mut entries).await?;
    policy_import::verify_preview(&payload, token)?;
    let mut result = ConfirmResult {
        created: 0,
        updated: 0,
        skipped: 0,
        errors: Vec::new(),
    };
    for entry in entries {
        let (customer_id, product_id, unit_id) = entry.coordinate();
        let cents = entry.unit_cents.expect("已校验");
        match entry.existing {
            None => result.created += 1,
            Some(current) if input.overwrite && current != cents => result.updated += 1,
            Some(_) => {
                result.skipped += 1;
                continue;
            }
        }
        upsert_unit_cents(&mut transaction, customer_id, product_id, unit_id, cents).await?;
    }
    transaction.commit().await?;
    Ok(Json(result))
}
