use crate::{
    AppState, Error, Identity, Result,
    default_rules::{self, CategoryInput, ProductInput, Tier, Window},
    directory::Snapshot,
    rebate_gift_rules, rebate_types, rules,
};
use axum::{
    Json,
    extract::{Path, State},
};
use chrono::NaiveDate;
use csv::{ReaderBuilder, StringRecord, Trim};
use serde::{Deserialize, Serialize};
use sqlx::{SqliteConnection, SqlitePool};
use std::{
    borrow::Cow,
    collections::{BTreeMap, HashMap, HashSet, btree_map::Entry},
};

const MAX_CSV_BYTES: usize = 512 * 1024;
const MAX_ROWS: usize = 1000;
const CATEGORY: [&str; 5] = [
    "category",
    "rate_percent",
    "enabled",
    "starts_on",
    "ends_on",
];
const PRODUCT: [&str; 12] = [
    "product_code",
    "product_name",
    "buy_quantity",
    "gift_product_code",
    "gift_product_name",
    "gift_quantity",
    "label",
    "repeat",
    "max_uses",
    "enabled",
    "starts_on",
    "ends_on",
];
const REBATE: [&str; 7] = [
    "customer_code",
    "customer_name",
    "product_code",
    "product_name",
    "rebate_type",
    "method",
    "value",
];
const REBATE_RULES: [&str; 12] = [
    "适用范围",
    "客户类别",
    "客户编号",
    "客户名称",
    "销售商品编号",
    "销售商品名称",
    "返利种类",
    "返利方式",
    "返利值",
    "启用规则",
    "生效日",
    "截止日",
];
const GIFT_RULES: [&str; 16] = [
    "适用范围",
    "客户编号",
    "客户名称",
    "销售商品编号",
    "销售商品名称",
    "自动搭赠安排",
    "买入门槛",
    "赠品商品编号",
    "赠品商品名称",
    "每档赠送数量",
    "规则名称",
    "赠送方式",
    "单订单最多触发次数",
    "启用规则",
    "生效日",
    "截止日",
];

#[derive(Deserialize)]
pub(super) struct ImportInput {
    csv: String,
}

#[derive(Serialize)]
pub(super) struct ImportResult {
    count: usize,
}

pub(super) async fn import(
    identity: Identity,
    State(state): State<AppState>,
    Path(kind): Path<String>,
    Json(input): Json<ImportInput>,
) -> Result<Json<ImportResult>> {
    rules::require_admin(identity.clone())?;
    let columns = columns(&kind)?;
    let rows = parse(&input.csv, columns)?;
    let snapshot = if needs_directory(&kind, &rows) {
        Some(
            state
                .catalog
                .directory_snapshot(identity.token.as_deref())
                .await?,
        )
    } else {
        None
    };
    let count = apply(
        &state.db,
        &identity.username,
        &kind,
        rows,
        snapshot.as_deref(),
    )
    .await?;
    Ok(Json(ImportResult { count }))
}

fn columns(kind: &str) -> Result<&'static [&'static str]> {
    match kind {
        "category" => Ok(&CATEGORY),
        "product" => Ok(&PRODUCT),
        "rebate" => Ok(&REBATE),
        "rebate-rules" => Ok(&REBATE_RULES),
        "gift-rules" => Ok(&GIFT_RULES),
        _ => Err(Error::missing("未知的政策导入类型")),
    }
}

fn needs_directory(kind: &str, rows: &[CsvRow]) -> bool {
    match kind {
        "category" => false,
        "rebate-rules" => rows
            .iter()
            .any(|row| (2..=5).any(|index| !row.text(index).is_empty())),
        "gift-rules" => rows.iter().any(|row| {
            [1, 2, 3, 4, 7, 8]
                .iter()
                .any(|index| !row.text(*index).is_empty())
        }),
        _ => true,
    }
}

async fn apply(
    db: &SqlitePool,
    actor: &str,
    kind: &str,
    rows: Vec<CsvRow>,
    snapshot: Option<&Snapshot>,
) -> Result<usize> {
    let directory = DirectoryIndex::new(snapshot);
    let mut transaction = db.begin().await?;
    let count = match kind {
        "category" => import_categories(&mut transaction, rows, actor).await?,
        "product" => import_products(&mut transaction, rows, actor, &directory).await?,
        "rebate" => import_rebates(&mut transaction, rows, &directory).await?,
        "rebate-rules" => import_rebate_rules(&mut transaction, rows, actor, &directory).await?,
        _ => import_gift_rules(&mut transaction, rows, actor, &directory).await?,
    };
    transaction.commit().await?;
    Ok(count)
}

pub(super) struct CsvRow {
    line: u64,
    fields: StringRecord,
}

impl CsvRow {
    pub(super) fn error(&self, message: &str) -> Error {
        line_error(self.line, message)
    }

    pub(super) fn text(&self, index: usize) -> &str {
        &self.fields[index]
    }

    pub(super) fn line(&self) -> u64 {
        self.line
    }

    fn quantity(&self, index: usize, label: &str) -> Result<i64> {
        self.text(index)
            .parse()
            .ok()
            .filter(|amount| (1..=100_000).contains(amount))
            .ok_or_else(|| self.error(&format!("{label}必须为 1 至 100000 的整数")))
    }

    fn amount(&self, index: usize, label: &str, max: i64) -> Result<i64> {
        decimal_hundredths(self.text(index))
            .filter(|amount| *amount <= max)
            .ok_or_else(|| self.error(&format!("{label}必须为 0 至 {}，最多两位小数", max / 100)))
    }

    fn boolean(&self, index: usize, label: &str, default: bool) -> Result<bool> {
        match self.text(index) {
            "" => Ok(default),
            "1" | "是" => Ok(true),
            "0" | "否" => Ok(false),
            _ => Err(self.error(&format!("{label}请填写 1 或 0"))),
        }
    }

    fn date(&self, index: usize, label: &str) -> Result<Option<NaiveDate>> {
        let value = self.text(index);
        if value.is_empty() {
            return Ok(None);
        }
        NaiveDate::parse_from_str(value, "%Y-%m-%d")
            .ok()
            .filter(|date| date.format("%Y-%m-%d").to_string() == value)
            .map(Some)
            .ok_or_else(|| self.error(&format!("{label}须使用 YYYY-MM-DD")))
    }

    fn window(&self, index: usize) -> Result<Window> {
        let window = Window {
            enabled: self.boolean(index, "启用状态", true)?,
            starts_on: self.date(index + 1, "生效日")?,
            ends_on: self.date(index + 2, "截止日")?,
        };
        if matches!((window.starts_on, window.ends_on), (Some(start), Some(end)) if start > end) {
            return Err(self.error("生效日期不能晚于截止日期"));
        }
        Ok(window)
    }
}

struct DirectoryIndex<'a> {
    customer_names: HashMap<&'a str, Vec<i64>>,
    customer_codes: HashMap<String, Vec<i64>>,
    product_names: HashMap<&'a str, Vec<i64>>,
    product_codes: HashMap<String, Vec<i64>>,
}

impl<'a> DirectoryIndex<'a> {
    fn new(snapshot: Option<&'a Snapshot>) -> Self {
        let mut index = Self {
            customer_names: HashMap::new(),
            customer_codes: HashMap::new(),
            product_names: HashMap::new(),
            product_codes: HashMap::new(),
        };
        for customer in snapshot
            .map(|snapshot| snapshot.customers.as_slice())
            .unwrap_or(&[])
        {
            index
                .customer_names
                .entry(customer.name.trim())
                .or_default()
                .push(customer.id);
            if let Some(code) = customer
                .code
                .as_deref()
                .map(str::trim)
                .filter(|code| !code.is_empty())
            {
                index
                    .customer_codes
                    .entry(code.to_lowercase())
                    .or_default()
                    .push(customer.id);
            }
        }
        for product in snapshot
            .map(|snapshot| snapshot.products.as_slice())
            .unwrap_or(&[])
        {
            index
                .product_names
                .entry(product.name.trim())
                .or_default()
                .push(product.id);
            if !product.code.trim().is_empty() {
                index
                    .product_codes
                    .entry(product.code.trim().to_lowercase())
                    .or_default()
                    .push(product.id);
            }
        }
        index
    }

    fn customer_id(
        &self,
        row: &CsvRow,
        code_column: usize,
        name_column: usize,
        label: &str,
    ) -> Result<i64> {
        self.customer(row, code_column, name_column, label)?
            .ok_or_else(|| row.error(&format!("请填写{label}或客户编号")))
    }

    fn customer(
        &self,
        row: &CsvRow,
        code_column: usize,
        name_column: usize,
        label: &str,
    ) -> Result<Option<i64>> {
        lookup(
            row,
            row.text(code_column),
            row.text(name_column),
            label,
            "客户",
            &self.customer_names,
            &self.customer_codes,
        )
    }

    fn product_id(
        &self,
        row: &CsvRow,
        code_column: usize,
        name_column: usize,
        label: &str,
    ) -> Result<i64> {
        self.product(row, code_column, name_column, label)?
            .ok_or_else(|| row.error(&format!("请填写{label}或商品编号")))
    }

    fn product(
        &self,
        row: &CsvRow,
        code_column: usize,
        name_column: usize,
        label: &str,
    ) -> Result<Option<i64>> {
        lookup(
            row,
            row.text(code_column),
            row.text(name_column),
            label,
            "商品",
            &self.product_names,
            &self.product_codes,
        )
    }
}

enum Match {
    None,
    One(i64),
    Many,
}

fn unique(ids: impl Iterator<Item = i64>) -> Match {
    let mut ids: Vec<i64> = ids.collect();
    ids.sort_unstable();
    ids.dedup();
    match ids.as_slice() {
        [] => Match::None,
        [id] => Match::One(*id),
        _ => Match::Many,
    }
}

fn lookup(
    row: &CsvRow,
    code: &str,
    name: &str,
    label: &str,
    kind: &str,
    names: &HashMap<&str, Vec<i64>>,
    codes: &HashMap<String, Vec<i64>>,
) -> Result<Option<i64>> {
    let code = code.trim();
    let name = name.trim();
    if code.is_empty() && name.is_empty() {
        return Ok(None);
    }
    let by_code = if code.is_empty() {
        None
    } else {
        match unique(
            codes
                .get(&code.to_lowercase())
                .into_iter()
                .flatten()
                .copied(),
        ) {
            Match::None => {
                return Err(row.error(&format!(
                    "在智邦{kind}档案中找不到{kind}编号「{code}」，请核对编号"
                )));
            }
            Match::One(id) => Some(id),
            Match::Many => {
                return Err(row.error(&format!(
                    "{kind}编号「{code}」对应多个{kind}，请在智邦档案中核对编号"
                )));
            }
        }
    };
    let by_name = if name.is_empty() {
        None
    } else {
        match unique(names.get(name).into_iter().flatten().copied()) {
            Match::None => {
                return Err(row.error(&format!(
                    "在智邦{kind}档案中找不到{label}「{name}」，请核对名称"
                )));
            }
            Match::One(id) => Some(id),
            Match::Many => {
                return Err(row.error(&format!(
                    "{label}「{name}」对应多个{kind}，请改填{kind}编号"
                )));
            }
        }
    };
    match (by_code, by_name) {
        (Some(code_id), Some(name_id)) if code_id != name_id => Err(row.error(&format!(
            "{label}「{name}」与{kind}编号「{code}」指向不同{kind}，请核对档案"
        ))),
        (Some(id), _) | (_, Some(id)) => Ok(Some(id)),
        (None, None) => unreachable!(),
    }
}

fn line_error(line: u64, message: &str) -> Error {
    Error::bad(&format!("CSV 第 {line} 行：{message}"))
}

fn record_line(input: &str, pos: &csv::Position) -> u64 {
    let skipped_blank_lines = input.as_bytes()[pos.byte() as usize..]
        .iter()
        .take_while(|&&byte| byte == b'\n')
        .count();
    pos.line() + skipped_blank_lines as u64
}

fn csv_error(input: &str, error: csv::Error) -> Error {
    let line = error.position().map_or(1, |pos| record_line(input, pos));
    line_error(line, "请检查是否使用英文逗号分列、引号成对且每行列数一致")
}

fn row_error(line: u64, error: Error) -> Error {
    if error.0.is_client_error() {
        line_error(line, &error.1.message)
    } else {
        error
    }
}

/// 测试入口：与 `import` 相同的批事务应用路径，目录快照由测试直接给定。
#[cfg(test)]
pub(super) async fn import_for_test(
    db: &SqlitePool,
    actor: &str,
    kind: &str,
    csv: &str,
    snapshot: &Snapshot,
) -> Result<usize> {
    let columns = columns(kind)?;
    let rows = parse(csv, columns)?;
    apply(db, actor, kind, rows, Some(snapshot)).await
}

pub(super) fn parse(input: &str, columns: &[&str]) -> Result<Vec<CsvRow>> {
    if input.len() > MAX_CSV_BYTES {
        return Err(Error::bad("CSV 文件最大 512 KB"));
    }
    let input = input.strip_prefix('\u{feff}').unwrap_or(input);
    let input = if input.contains('\r') {
        // The CSV reader reports the next record before consuming a CRLF pair's LF.
        Cow::Owned(input.replace("\r\n", "\n").replace('\r', "\n"))
    } else {
        Cow::Borrowed(input)
    };
    let mut reader = ReaderBuilder::new()
        .trim(Trim::All)
        .from_reader(input.as_bytes());
    if reader
        .headers()
        .map_err(|error| csv_error(&input, error))?
        .iter()
        .ne(columns.iter().copied())
    {
        return Err(Error::bad("CSV 列名或顺序与模板不一致，请重新下载模板"));
    }
    let mut rows = Vec::new();
    for fields in reader.records() {
        let fields = fields.map_err(|error| csv_error(&input, error))?;
        if fields.iter().all(str::is_empty) {
            continue;
        }
        if rows.len() == MAX_ROWS {
            return Err(Error::bad("每次最多导入 1000 行"));
        }
        let line = fields.position().map_or(2, |pos| record_line(&input, pos));
        rows.push(CsvRow { line, fields });
    }
    if rows.is_empty() {
        return Err(Error::bad("CSV 没有待导入的数据"));
    }
    Ok(rows)
}

pub(super) fn decimal_hundredths(value: &str) -> Option<i64> {
    let (whole, fraction) = value.split_once('.').unwrap_or((value, ""));
    if whole.is_empty()
        || !whole.bytes().all(|c| c.is_ascii_digit())
        || fraction.len() > 2
        || !fraction.bytes().all(|c| c.is_ascii_digit())
        || (value.contains('.') && fraction.is_empty())
    {
        return None;
    }
    let whole = whole.parse::<i64>().ok()?.checked_mul(100)?;
    let fraction_value = match fraction.len() {
        0 => 0,
        1 => fraction.parse::<i64>().ok()? * 10,
        _ => fraction.parse().ok()?,
    };
    whole.checked_add(fraction_value)
}

async fn import_categories(
    conn: &mut SqliteConnection,
    rows: Vec<CsvRow>,
    actor: &str,
) -> Result<usize> {
    let mut keys = HashSet::new();
    for row in rows {
        let category = row.text(0).to_owned();
        if !keys.insert(category.clone()) {
            return Err(row.error("客户类别重复"));
        }
        let input = CategoryInput {
            category,
            rate_bps: row.amount(1, "返利比例（%）", 10_000)?,
            window: row.window(2)?,
        };
        default_rules::upsert_category(conn, actor, input)
            .await
            .map_err(|e| row_error(row.line, e))?;
    }
    Ok(keys.len())
}

async fn import_products(
    conn: &mut SqliteConnection,
    rows: Vec<CsvRow>,
    actor: &str,
    directory: &DirectoryIndex<'_>,
) -> Result<usize> {
    let mut products = BTreeMap::new();
    for row in rows {
        let id = directory.product_id(&row, 0, 1, "销售商品名称")?;
        let window = row.window(9)?;
        let repeat = row.boolean(7, "循环赠送", false)?;
        let label = row.text(6);
        if !(1..=120).contains(&label.chars().count()) || label.chars().any(char::is_control) {
            return Err(row.error("规则名称必须为 1 至 120 个字符"));
        }
        let max_uses = if row.text(8).is_empty() {
            None
        } else {
            Some(row.quantity(8, "单订单最多触发次数")?)
        };
        if !repeat && max_uses.is_some() {
            return Err(row.error("只有循环赠送可以填写单订单最多触发次数"));
        }
        let tier = Tier {
            buy_quantity: row.quantity(2, "买入门槛")?,
            gift_product_id: directory.product_id(&row, 3, 4, "赠品商品名称")?,
            gift_quantity: row.quantity(5, "赠送数量")?,
            label: label.to_owned(),
            repeat,
            max_uses,
            buy_unit_id: None,
            gift_unit_id: None,
            split: None,
        };
        let (_, product) = match products.entry(id) {
            Entry::Vacant(entry) => entry.insert((
                row.line,
                ProductInput {
                    window,
                    tiers: Vec::new(),
                },
            )),
            Entry::Occupied(entry) if entry.get().1.window == window => entry.into_mut(),
            Entry::Occupied(_) => {
                return Err(row.error("同一销售商品的各档启用状态和生效区间必须一致"));
            }
        };
        if product.tiers.len() >= 25
            || product
                .tiers
                .iter()
                .any(|saved| saved.buy_quantity == tier.buy_quantity)
        {
            return Err(row.error("同一商品最多 25 档，并且买入门槛不能重复"));
        }
        product.tiers.push(tier);
    }
    let count = products.len();
    for (id, (line, product)) in products {
        default_rules::upsert_product(conn, actor, id, product)
            .await
            .map_err(|e| row_error(line, e))?;
    }
    Ok(count)
}

async fn import_rebates(
    conn: &mut SqliteConnection,
    rows: Vec<CsvRow>,
    directory: &DirectoryIndex<'_>,
) -> Result<usize> {
    let mut keys = HashSet::new();
    for row in rows {
        let customer_id = directory.customer_id(&row, 0, 1, "客户名称")?;
        let product_id = directory.product_id(&row, 2, 3, "销售商品名称")?;
        let type_id = rebate_types::type_id(conn, row.text(4))
            .await
            .map_err(|e| row_error(row.line, e))?;
        let (rate_bps, per_unit_cents) = match row.text(5) {
            "成交额比例" => (row.amount(6, "返利比例（%）", 10_000)?, None),
            "销售单位定额" => (0, Some(row.amount(6, "每销售单位返利（元）", 1_000_000)?)),
            _ => return Err(row.error("返利方式请填写「成交额比例」或「销售单位定额」")),
        };
        if !keys.insert((customer_id, product_id, type_id)) {
            return Err(row.error("同一客户、商品、返利种类重复"));
        }
        rebate_types::put_rate(
            conn,
            customer_id,
            product_id,
            type_id,
            rate_bps,
            per_unit_cents,
        )
        .await
        .map_err(|e| row_error(row.line, e))?;
    }
    Ok(keys.len())
}

async fn import_rebate_rules(
    conn: &mut SqliteConnection,
    rows: Vec<CsvRow>,
    actor: &str,
    directory: &DirectoryIndex<'_>,
) -> Result<usize> {
    let mut keys = HashSet::new();
    let mut count = 0;
    for row in rows {
        let scope = match row.text(0) {
            "客户类别" => "category",
            "客户全部商品" => "customer_all",
            "客户指定商品" => "customer_product",
            _ => {
                return Err(
                    row.error("适用范围请填写「客户类别」「客户全部商品」或「客户指定商品」")
                );
            }
        };
        let category = match row.text(1) {
            "" => None,
            value => Some(value.to_owned()),
        };
        let customer_code = row.text(2);
        let customer_name = row.text(3);
        let product_code = row.text(4);
        let product_name = row.text(5);
        let (customer_id, product_id) = match scope {
            "category" => {
                if category.is_none() {
                    return Err(row.error("客户类别不能为空"));
                }
                if !customer_code.is_empty()
                    || !customer_name.is_empty()
                    || !product_code.is_empty()
                    || !product_name.is_empty()
                {
                    return Err(row.error(
                        "客户类别规则请将客户编号、客户名称、销售商品编号和销售商品名称留空",
                    ));
                }
                (None, None)
            }
            "customer_all" => {
                if category.is_some() {
                    return Err(row.error("客户全部商品规则请将客户类别留空"));
                }
                if !product_code.is_empty() || !product_name.is_empty() {
                    return Err(row.error("客户全部商品规则请将销售商品编号和销售商品名称留空"));
                }
                (Some(directory.customer_id(&row, 2, 3, "客户名称")?), None)
            }
            _ => {
                if category.is_some() {
                    return Err(row.error("客户指定商品规则请将客户类别留空"));
                }
                (
                    Some(directory.customer_id(&row, 2, 3, "客户名称")?),
                    Some(directory.product_id(&row, 4, 5, "销售商品名称")?),
                )
            }
        };
        let type_id = rebate_types::type_id(conn, row.text(6))
            .await
            .map_err(|e| row_error(row.line, e))?;
        let (rate_bps, per_unit_cents) = match row.text(7) {
            "成交额比例" => (row.amount(8, "返利比例（%）", 10_000)?, None),
            "销售单位定额" => (0, Some(row.amount(8, "每销售单位返利（元）", 1_000_000)?)),
            _ => return Err(row.error("返利方式请填写「成交额比例」或「销售单位定额」")),
        };
        let enabled = row.boolean(9, "启用规则", true)?;
        let starts_on = row.date(10, "生效日")?;
        let ends_on = row.date(11, "截止日")?;
        let key = (
            scope.to_owned(),
            category.clone(),
            customer_id,
            product_id,
            type_id,
        );
        if !keys.insert(key) {
            return Err(row.error("同一返利规则的适用范围与客户/商品/类别重复"));
        }
        rebate_gift_rules::upsert_rebate(
            conn,
            rebate_gift_rules::RebateSave {
                scope: scope.to_owned(),
                category,
                customer_id,
                product_id,
                unit_id: None,
                type_id,
                rate_bps,
                per_unit_cents,
                enabled,
                starts_on,
                ends_on,
            },
            actor,
            "import",
        )
        .await
        .map_err(|e| row_error(row.line, e))?;
        count += 1;
    }
    Ok(count)
}

struct GiftGroup {
    line: u64,
    enabled: bool,
    starts_on: Option<NaiveDate>,
    ends_on: Option<NaiveDate>,
    no_auto_gift: bool,
    blocked: bool,
    tiers: Vec<Tier>,
    thresholds: HashSet<i64>,
}

async fn import_gift_rules(
    conn: &mut SqliteConnection,
    rows: Vec<CsvRow>,
    actor: &str,
    directory: &DirectoryIndex<'_>,
) -> Result<usize> {
    let mut groups: BTreeMap<(String, Option<i64>, i64), GiftGroup> = BTreeMap::new();
    for row in rows {
        let scope = match row.text(0) {
            "所有客户" => "all",
            "指定客户" => "customer",
            _ => return Err(row.error("适用范围请填写「所有客户」或「指定客户」")),
        };
        let customer_code = row.text(1);
        let customer_name = row.text(2);
        let customer_id = match scope {
            "all" => {
                if !customer_code.is_empty() || !customer_name.is_empty() {
                    return Err(row.error("所有客户规则请将客户编号和客户名称留空"));
                }
                None
            }
            "customer" => Some(directory.customer_id(&row, 1, 2, "客户名称")?),
            _ => unreachable!(),
        };
        let product_id = directory.product_id(&row, 3, 4, "销售商品名称")?;
        let no_auto_gift = match row.text(5) {
            "按本页档位赠送" => false,
            "不自动搭赠" => true,
            _ => {
                return Err(row.error("自动搭赠安排请填写「按本页档位赠送」或「不自动搭赠」"));
            }
        };
        let enabled = row.boolean(13, "启用规则", true)?;
        let starts_on = row.date(14, "生效日")?;
        let ends_on = row.date(15, "截止日")?;
        if matches!((starts_on, ends_on), (Some(start), Some(end)) if start > end) {
            return Err(row.error("生效日期不能晚于截止日期"));
        }
        let key = (scope.to_owned(), customer_id, product_id);
        let group = groups.entry(key).or_insert(GiftGroup {
            line: row.line,
            enabled,
            starts_on,
            ends_on,
            no_auto_gift,
            blocked: false,
            tiers: Vec::new(),
            thresholds: HashSet::new(),
        });
        if group.enabled != enabled
            || group.starts_on != starts_on
            || group.ends_on != ends_on
            || group.no_auto_gift != no_auto_gift
        {
            return Err(row.error("同一搭赠规则的启用状态、生效区间与安排必须一致"));
        }
        if no_auto_gift {
            if group.blocked {
                return Err(row.error("同一搭赠规则只能填写一行「不自动搭赠」"));
            }
            if (6..=12).any(|index| !row.text(index).is_empty()) {
                return Err(row.error(
                    "「不自动搭赠」时请将买入门槛、赠品商品编号、赠品商品名称、每档赠送数量、规则名称、赠送方式和触发次数留空",
                ));
            }
            group.blocked = true;
            continue;
        }
        let label = row.text(10);
        if !(1..=120).contains(&label.chars().count()) || label.chars().any(char::is_control) {
            return Err(row.error("规则名称必须为 1 至 120 个字符"));
        }
        let repeat = match row.text(11) {
            "每满门槛赠一次" => true,
            "达标只赠一次" => false,
            _ => return Err(row.error("赠送方式请填写「每满门槛赠一次」或「达标只赠一次」")),
        };
        let max_uses = if row.text(12).is_empty() {
            None
        } else {
            Some(row.quantity(12, "单订单最多触发次数")?)
        };
        if !repeat && max_uses.is_some() {
            return Err(row.error("只有循环赠送可以填写单订单最多触发次数"));
        }
        let buy_quantity = row.quantity(6, "买入门槛")?;
        if group.tiers.len() >= 25 || !group.thresholds.insert(buy_quantity) {
            return Err(row.error("同一商品最多 25 档，并且买入门槛不能重复"));
        }
        group.tiers.push(Tier {
            buy_quantity,
            gift_product_id: directory.product_id(&row, 7, 8, "赠品商品名称")?,
            gift_quantity: row.quantity(9, "每档赠送数量")?,
            label: label.to_owned(),
            repeat,
            max_uses,
            buy_unit_id: None,
            gift_unit_id: None,
            split: None,
        });
    }
    let count = groups.len();
    for ((scope, customer_id, product_id), group) in groups {
        // 旧 CSV 只维护未拆分规则：命中已有拆分坐标带行号整批拒绝（400），事务回滚无部分写入。
        if rebate_gift_rules::coord_has_split(conn, &scope, customer_id, product_id).await? {
            return Err(row_error(
                group.line,
                Error::conflict("该商品已有拆分搭赠规则，请到「优惠与规则」中操作"),
            ));
        }
        rebate_gift_rules::upsert_gift(
            conn,
            rebate_gift_rules::GiftSave {
                scope,
                customer_id,
                product_id,
                no_auto_gift: group.no_auto_gift,
                enabled: group.enabled,
                starts_on: group.starts_on,
                ends_on: group.ends_on,
                tiers: group.tiers,
            },
            actor,
            "import",
        )
        .await
        .map_err(|e| row_error(group.line, e))?;
    }
    Ok(count)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::{Customer, directory::ProductChoice};

    fn directory() -> Snapshot {
        let customer = |id: i64, name: &str, code: &str| Customer {
            id,
            name: name.into(),
            address: String::new(),
            category: Some("经销商".into()),
            code: Some(code.into()),
        };
        Snapshot {
            customers: vec![
                customer(5890, "苏州客户", "KH-5890"),
                customer(7001, "同名客户", "KH-7001"),
                customer(7002, "同名客户", "KH-7002"),
                customer(7003, "KH-7001", "KH-7003"),
                customer(7004, "重复编号客户", "KH-7001"),
            ],
            products: vec![
                ProductChoice {
                    id: 2528,
                    code: "SP-2528".into(),
                    name: "原点商品".into(),
                    unit: "箱".into(),
                },
                ProductChoice {
                    id: 2529,
                    code: "SP-2529".into(),
                    name: "赠品商品".into(),
                    unit: "箱".into(),
                },
                ProductChoice {
                    id: 8001,
                    code: "SP-8001".into(),
                    name: "同名商品".into(),
                    unit: "箱".into(),
                },
                ProductChoice {
                    id: 8002,
                    code: "SP-8002".into(),
                    name: "同名商品".into(),
                    unit: "箱".into(),
                },
                ProductChoice {
                    id: 8003,
                    code: "SP-8003".into(),
                    name: "SP-8001".into(),
                    unit: "箱".into(),
                },
            ],
        }
    }

    async fn submit(
        db: &SqlitePool,
        directory: &Snapshot,
        kind: &str,
        columns: &[&str],
        records: &str,
    ) -> Result<usize> {
        let csv = format!("\u{feff}{}\n{records}", columns.join(","));
        let rows = parse(&csv, columns)?;
        apply(db, "policy-operator", kind, rows, Some(directory)).await
    }

    #[tokio::test]
    async fn imports_tiers_and_typed_rates_and_rolls_back_failed_batch() {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        sqlx::query("INSERT INTO rebate_types(name) VALUES('陈列费')")
            .execute(&db)
            .await
            .unwrap();
        let directory = directory();
        let categories = submit(&db, &directory, "category", &CATEGORY, "渠道A,2.5,1,,\n")
            .await
            .unwrap();
        assert_eq!(categories, 1);
        let rate: i64 = sqlx::query_scalar(
            "SELECT rate_bps FROM rebate_rules WHERE scope='category' AND category='渠道A'",
        )
        .fetch_one(&db)
        .await
        .unwrap();
        assert_eq!(rate, 250);

        let gifts = submit(
            &db,
            &directory,
            "product",
            &PRODUCT,
            "SP-2528,,5,SP-2529,,1,\"批量,买五赠一\",1,,1,,\r\nSP-2528,,10,,赠品商品,3,较高档,0,,1,,\r\n",
        )
        .await
        .unwrap();
        assert_eq!(gifts, 1);
        let day = NaiveDate::from_ymd_opt(2026, 12, 2).unwrap();
        let products = default_rules::products(&mut db.acquire().await.unwrap(), vec![2528])
            .await
            .unwrap();
        let policy = &products[&2528];
        assert_eq!(
            policy.select_gift(day, 5, 0).unwrap().unwrap().label,
            "批量,买五赠一"
        );
        assert_eq!(
            policy
                .select_gift(day, 10, 0)
                .unwrap()
                .unwrap()
                .gift_quantity,
            3
        );

        let valid = "KH-5890,,,原点商品,正常返利,成交额比例,2.35\r\n,苏州客户,SP-2528,,陈列费,销售单位定额,1.20\r\n";
        let rebates = submit(&db, &directory, "rebate", &REBATE, valid)
            .await
            .unwrap();
        assert_eq!(rebates, 2);
        let broken = "KH-5890,,,原点商品,正常返利,成交额比例,7.1\r\n\r\n,苏州客户,SP-2528,,未知类型,销售单位定额,1\r\n";
        let error = submit(&db, &directory, "rebate", &REBATE, broken)
            .await
            .err()
            .unwrap();
        assert!(error.1.contains("第 4 行"), "{}", error.1);
        let policies = rebate_types::for_customer(&mut *db.acquire().await.unwrap(), 5890)
            .await
            .unwrap();
        assert_eq!(policies.len(), 2);
        assert_eq!(policies[0].rate.rate_bps, 235);
        assert_eq!(policies[1].rate.per_unit_cents, Some(120));
    }

    #[tokio::test]
    async fn imports_chinese_rebate_and_gift_templates() {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        sqlx::query("INSERT INTO rebate_types(name) VALUES('陈列费')")
            .execute(&db)
            .await
            .unwrap();
        let directory = directory();
        let rebate_csv = [
            [
                "客户类别",
                "经销商",
                "",
                "",
                "",
                "",
                "正常返利",
                "成交额比例",
                "2.50",
                "是",
                "2026-01-01",
                "2026-12-31",
            ],
            [
                "客户全部商品",
                "",
                "KH-5890",
                "",
                "",
                "",
                "正常返利",
                "成交额比例",
                "3.00",
                "是",
                "",
                "",
            ],
            [
                "客户指定商品",
                "",
                "",
                "苏州客户",
                "",
                "原点商品",
                "陈列费",
                "销售单位定额",
                "1.20",
                "是",
                "",
                "",
            ],
        ]
        .iter()
        .map(|row| row.join(","))
        .collect::<Vec<_>>()
        .join("\r\n");
        let rebates = submit(&db, &directory, "rebate-rules", &REBATE_RULES, &rebate_csv)
            .await
            .unwrap();
        assert_eq!(rebates, 3);
        let category: i64 = sqlx::query_scalar(
            "SELECT rate_bps FROM rebate_rules WHERE scope='category' AND category='经销商'",
        )
        .fetch_one(&db)
        .await
        .unwrap();
        assert_eq!(category, 250);
        let per_unit: Option<i64> = sqlx::query_scalar(
            "SELECT per_unit_cents FROM rebate_rules WHERE scope='customer_product' AND product_id=2528",
        )
        .fetch_one(&db)
        .await
        .unwrap();
        assert_eq!(per_unit, Some(120));

        let gift_csv = [
            [
                "指定客户",
                "KH-5890",
                "",
                "SP-2528",
                "",
                "按本页档位赠送",
                "5",
                "SP-2529",
                "",
                "1",
                "买五赠一",
                "每满门槛赠一次",
                "2",
                "是",
                "",
                "",
            ],
            [
                "指定客户",
                "",
                "苏州客户",
                "",
                "原点商品",
                "按本页档位赠送",
                "10",
                "",
                "赠品商品",
                "3",
                "买十赠三",
                "达标只赠一次",
                "",
                "是",
                "",
                "",
            ],
            [
                "所有客户",
                "",
                "",
                "",
                "原点商品",
                "不自动搭赠",
                "",
                "",
                "",
                "",
                "",
                "",
                "",
                "是",
                "",
                "",
            ],
        ]
        .iter()
        .map(|row| row.join(","))
        .collect::<Vec<_>>()
        .join("\r\n");
        let gifts = submit(&db, &directory, "gift-rules", &GIFT_RULES, &gift_csv)
            .await
            .unwrap();
        assert_eq!(gifts, 2);
        let tiers: String = sqlx::query_scalar(
            "SELECT tiers_json FROM gift_rules_v2 WHERE scope='customer' AND customer_id=5890 AND product_id=2528",
        )
        .fetch_one(&db)
        .await
        .unwrap();
        let tiers: Vec<Tier> = serde_json::from_str(&tiers).unwrap();
        assert_eq!(tiers.len(), 2);
        assert_eq!(tiers[0].buy_quantity, 5);
        assert!(tiers[0].repeat);
        assert_eq!(tiers[0].max_uses, Some(2));
        let blocked: bool = sqlx::query_scalar(
            "SELECT no_auto_gift FROM gift_rules_v2 WHERE scope='all' AND product_id=2528",
        )
        .fetch_one(&db)
        .await
        .unwrap();
        assert!(blocked);
    }

    #[tokio::test]
    async fn resolves_references_from_code_or_name_columns() {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        let directory = directory();

        let count = submit(
            &db,
            &directory,
            "rebate",
            &REBATE,
            "kh-5890,,,原点商品,正常返利,成交额比例,1.00\n",
        )
        .await
        .unwrap();
        assert_eq!(count, 1);
        let customer_id: i64 =
            sqlx::query_scalar("SELECT customer_id FROM rebate_rules WHERE product_id=2528")
                .fetch_one(&db)
                .await
                .unwrap();
        assert_eq!(customer_id, 5890);

        let count = submit(
            &db,
            &directory,
            "rebate",
            &REBATE,
            ",苏州客户,sp-2528,,正常返利,成交额比例,1.25\n",
        )
        .await
        .unwrap();
        assert_eq!(count, 1);

        let count = submit(
            &db,
            &directory,
            "rebate",
            &REBATE,
            "KH-5890,苏州客户,SP-2528,原点商品,正常返利,成交额比例,1.50\n",
        )
        .await
        .unwrap();
        assert_eq!(count, 1);
        let rate: i64 = sqlx::query_scalar(
            "SELECT rate_bps FROM rebate_rules WHERE scope='customer_product' AND customer_id=5890 AND product_id=2528",
        )
        .fetch_one(&db)
        .await
        .unwrap();
        assert_eq!(rate, 150);
    }

    #[tokio::test]
    async fn rejects_unknown_ambiguous_or_mismatched_references() {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        let directory = directory();

        for (records, message) in [
            (
                ",,,原点商品,正常返利,成交额比例,1.00\n",
                "请填写客户名称或客户编号",
            ),
            (
                "NOPE,,,原点商品,正常返利,成交额比例,1.00\n",
                "找不到客户编号",
            ),
            (
                ",不存在客户,,原点商品,正常返利,成交额比例,1.00\n",
                "找不到客户名称",
            ),
            (
                "KH-7001,,,原点商品,正常返利,成交额比例,1.00\n",
                "客户编号「KH-7001」对应多个客户",
            ),
            (
                ",同名客户,,原点商品,正常返利,成交额比例,1.00\n",
                "客户名称「同名客户」对应多个客户",
            ),
            (
                "KH-5890,重复编号客户,SP-2528,原点商品,正常返利,成交额比例,1.00\n",
                "指向不同客户",
            ),
            (
                "KH-5890,苏州客户,SP-2528,赠品商品,正常返利,成交额比例,1.00\n",
                "指向不同商品",
            ),
            (
                ",苏州客户,,同名商品,正常返利,成交额比例,1.00\n",
                "对应多个商品",
            ),
        ] {
            let error = submit(&db, &directory, "rebate", &REBATE, records)
                .await
                .err()
                .unwrap();
            assert!(error.1.contains("第 2 行"), "{}", error.1);
            assert!(error.1.contains(message), "{}", error.1);
        }
    }

    #[tokio::test]
    async fn rebate_rule_scopes_reject_unused_coordinates() {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        let directory = directory();
        let row = |fields: [&str; 12]| fields.join(",") + "\n";
        for (records, message) in [
            (
                row([
                    "客户全部商品",
                    "经销商",
                    "",
                    "苏州客户",
                    "",
                    "",
                    "正常返利",
                    "成交额比例",
                    "1.00",
                    "是",
                    "",
                    "",
                ]),
                "客户类别留空",
            ),
            (
                row([
                    "客户类别",
                    "经销商",
                    "",
                    "苏州客户",
                    "",
                    "",
                    "正常返利",
                    "成交额比例",
                    "1.00",
                    "是",
                    "",
                    "",
                ]),
                "客户类别规则请将客户编号",
            ),
            (
                row([
                    "客户指定商品",
                    "经销商",
                    "",
                    "苏州客户",
                    "",
                    "原点商品",
                    "正常返利",
                    "成交额比例",
                    "1.00",
                    "是",
                    "",
                    "",
                ]),
                "客户类别留空",
            ),
            (
                row([
                    "客户全部商品",
                    "",
                    "",
                    "苏州客户",
                    "",
                    "原点商品",
                    "正常返利",
                    "成交额比例",
                    "1.00",
                    "是",
                    "",
                    "",
                ]),
                "销售商品编号和销售商品名称留空",
            ),
        ] {
            let error = submit(&db, &directory, "rebate-rules", &REBATE_RULES, &records)
                .await
                .err()
                .unwrap();
            assert!(error.1.contains("第 2 行"), "{}", error.1);
            assert!(error.1.contains(message), "{}", error.1);
        }
    }

    #[tokio::test]
    async fn blocked_gift_rows_must_be_empty_and_unique() {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        let directory = directory();
        let blocked_with_gift = [
            "所有客户",
            "",
            "",
            "",
            "原点商品",
            "不自动搭赠",
            "",
            "",
            "赠品商品",
            "",
            "",
            "",
            "",
            "是",
            "",
            "",
        ]
        .join(",");
        let error = submit(
            &db,
            &directory,
            "gift-rules",
            &GIFT_RULES,
            &format!("{blocked_with_gift}\n"),
        )
        .await
        .err()
        .unwrap();
        assert!(error.1.contains("不自动搭赠"), "{}", error.1);

        let blocked = [
            "所有客户",
            "",
            "",
            "",
            "原点商品",
            "不自动搭赠",
            "",
            "",
            "",
            "",
            "",
            "",
            "",
            "是",
            "",
            "",
        ]
        .join(",");
        let error = submit(
            &db,
            &directory,
            "gift-rules",
            &GIFT_RULES,
            &format!("{blocked}\n{blocked}\n"),
        )
        .await
        .err()
        .unwrap();
        assert!(error.1.contains("只能填写一行"), "{}", error.1);

        let all_with_customer = [
            "所有客户",
            "KH-5890",
            "",
            "",
            "原点商品",
            "不自动搭赠",
            "",
            "",
            "",
            "",
            "",
            "",
            "",
            "是",
            "",
            "",
        ]
        .join(",");
        let error = submit(
            &db,
            &directory,
            "gift-rules",
            &GIFT_RULES,
            &format!("{all_with_customer}\n"),
        )
        .await
        .err()
        .unwrap();
        assert!(
            error.1.contains("所有客户规则请将客户编号和客户名称留空"),
            "{}",
            error.1
        );
    }

    #[tokio::test]
    async fn resolves_product_and_gift_references_by_code_or_name_columns() {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        let directory = directory();
        let day = NaiveDate::from_ymd_opt(2026, 12, 2).unwrap();

        let count = submit(
            &db,
            &directory,
            "product",
            &PRODUCT,
            "SP-2528,原点商品,5,SP-2529,赠品商品,1,买五赠一,0,,1,,\n",
        )
        .await
        .unwrap();
        assert_eq!(count, 1);
        let products = default_rules::products(&mut db.acquire().await.unwrap(), vec![2528])
            .await
            .unwrap();
        assert_eq!(
            products[&2528]
                .select_gift(day, 5, 0)
                .unwrap()
                .unwrap()
                .gift_product_id,
            2529
        );

        let count = submit(
            &db,
            &directory,
            "product",
            &PRODUCT,
            ",赠品商品,3,SP-2528,,1,买三赠一,0,,1,,\n",
        )
        .await
        .unwrap();
        assert_eq!(count, 1);
        let products = default_rules::products(&mut db.acquire().await.unwrap(), vec![2529])
            .await
            .unwrap();
        assert_eq!(
            products[&2529]
                .select_gift(day, 3, 0)
                .unwrap()
                .unwrap()
                .gift_product_id,
            2528
        );

        let first = [
            "指定客户",
            "",
            "苏州客户",
            "SP-2528",
            "原点商品",
            "按本页档位赠送",
            "5",
            "SP-2529",
            "赠品商品",
            "1",
            "买五赠一",
            "每满门槛赠一次",
            "1",
            "",
            "",
            "",
        ]
        .join(",")
            + "\n";
        let count = submit(&db, &directory, "gift-rules", &GIFT_RULES, &first)
            .await
            .unwrap();
        assert_eq!(count, 1);
        let (customer_id, product_id, tiers): (i64, i64, String) = sqlx::query_as(
            "SELECT customer_id,product_id,tiers_json FROM gift_rules_v2 WHERE scope='customer'",
        )
        .fetch_one(&db)
        .await
        .unwrap();
        assert_eq!((customer_id, product_id), (5890, 2528));
        let tiers: Vec<Tier> = serde_json::from_str(&tiers).unwrap();
        assert_eq!(tiers[0].gift_product_id, 2529);
        assert_eq!(tiers[0].max_uses, Some(1));

        let second = [
            "指定客户",
            "KH-5890",
            "",
            "",
            "赠品商品",
            "按本页档位赠送",
            "3",
            "",
            "原点商品",
            "1",
            "买三赠一",
            "达标只赠一次",
            "",
            "",
            "",
            "",
        ]
        .join(",")
            + "\n";
        let count = submit(&db, &directory, "gift-rules", &GIFT_RULES, &second)
            .await
            .unwrap();
        assert_eq!(count, 1);
        let count: i64 =
            sqlx::query_scalar("SELECT COUNT(*) FROM gift_rules_v2 WHERE scope='customer'")
                .fetch_one(&db)
                .await
                .unwrap();
        assert_eq!(count, 2);
    }

    #[tokio::test]
    async fn rejects_product_and_gift_reference_mismatches() {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        let directory = directory();

        let error = submit(
            &db,
            &directory,
            "product",
            &PRODUCT,
            "SP-2528,赠品商品,5,SP-2529,,1,买五赠一,0,,1,,\n",
        )
        .await
        .err()
        .unwrap();
        assert!(
            error
                .1
                .contains("销售商品名称「赠品商品」与商品编号「SP-2528」指向不同商品"),
            "{}",
            error.1
        );

        let row = |fields: [&str; 16]| fields.join(",") + "\n";
        for (fields, message) in [
            (
                [
                    "指定客户",
                    "KH-5890",
                    "KH-7001",
                    "SP-2528",
                    "原点商品",
                    "按本页档位赠送",
                    "5",
                    "SP-2529",
                    "赠品商品",
                    "1",
                    "买五赠一",
                    "每满门槛赠一次",
                    "1",
                    "",
                    "",
                    "",
                ],
                "客户名称「KH-7001」与客户编号「KH-5890」指向不同客户",
            ),
            (
                [
                    "指定客户",
                    "KH-5890",
                    "",
                    "SP-2528",
                    "原点商品",
                    "按本页档位赠送",
                    "5",
                    "SP-2529",
                    "原点商品",
                    "1",
                    "买五赠一",
                    "每满门槛赠一次",
                    "1",
                    "",
                    "",
                    "",
                ],
                "赠品商品名称「原点商品」与商品编号「SP-2529」指向不同商品",
            ),
            (
                [
                    "指定客户",
                    "KH-5890",
                    "",
                    "SP-2528",
                    "原点商品",
                    "按本页档位赠送",
                    "5",
                    "",
                    "同名商品",
                    "1",
                    "买五赠一",
                    "每满门槛赠一次",
                    "1",
                    "",
                    "",
                    "",
                ],
                "赠品商品名称「同名商品」对应多个商品",
            ),
            (
                [
                    "指定客户",
                    "",
                    "",
                    "SP-2528",
                    "原点商品",
                    "按本页档位赠送",
                    "5",
                    "SP-2529",
                    "赠品商品",
                    "1",
                    "买五赠一",
                    "每满门槛赠一次",
                    "1",
                    "",
                    "",
                    "",
                ],
                "请填写客户名称或客户编号",
            ),
        ] {
            let error = submit(&db, &directory, "gift-rules", &GIFT_RULES, &row(fields))
                .await
                .err()
                .unwrap();
            assert!(error.1.contains(message), "{}", error.1);
        }
    }

    #[test]
    fn rejects_legacy_id_headers() {
        for (columns, header) in [
            (
                PRODUCT.as_slice(),
                "product_id,buy_quantity,gift_product_id,gift_quantity,label,repeat,max_uses,enabled,starts_on,ends_on",
            ),
            (
                REBATE.as_slice(),
                "customer_id,product_id,rebate_type,method,value",
            ),
            (
                REBATE_RULES.as_slice(),
                "适用范围,客户类别,客户ID,销售商品ID,返利种类,返利方式,返利值,启用规则,生效日,截止日",
            ),
            (
                GIFT_RULES.as_slice(),
                "适用范围,客户ID,销售商品ID,自动搭赠安排,买入门槛,赠品商品ID,每档赠送数量,规则名称,赠送方式,单订单最多触发次数,启用规则,生效日,截止日",
            ),
        ] {
            let input = format!("\u{feff}{header}\n");
            let error = parse(&input, columns).err().unwrap();
            assert!(error.1.contains("请重新下载模板"), "{}", error.1);
        }
    }

    #[test]
    fn skips_directory_for_imports_without_references() {
        let category = parse(
            "\u{feff}category,rate_percent,enabled,starts_on,ends_on\n渠道A,2.5,1,,\n",
            &CATEGORY,
        )
        .unwrap();
        assert!(!needs_directory("category", &category));

        let category_rule = parse(
            &format!(
                "\u{feff}{}\n{}\n",
                REBATE_RULES.join(","),
                [
                    "客户类别",
                    "经销商",
                    "",
                    "",
                    "",
                    "",
                    "正常返利",
                    "成交额比例",
                    "1",
                    "是",
                    "",
                    "",
                ]
                .join(",")
            ),
            &REBATE_RULES,
        )
        .unwrap();
        assert!(!needs_directory("rebate-rules", &category_rule));

        let customer_rule = parse(
            &format!(
                "\u{feff}{}\n{}\n",
                REBATE_RULES.join(","),
                [
                    "客户全部商品",
                    "",
                    "",
                    "苏州客户",
                    "",
                    "",
                    "正常返利",
                    "成交额比例",
                    "1",
                    "是",
                    "",
                    "",
                ]
                .join(",")
            ),
            &REBATE_RULES,
        )
        .unwrap();
        assert!(needs_directory("rebate-rules", &customer_rule));
    }
}
