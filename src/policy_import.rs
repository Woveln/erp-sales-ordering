use crate::{
    Error, Identity, Result,
    default_rules::{self, CategoryInput, ProductInput, Tier, Window},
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
    collections::{BTreeMap, HashSet, btree_map::Entry},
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
const PRODUCT: [&str; 10] = [
    "product_id",
    "buy_quantity",
    "gift_product_id",
    "gift_quantity",
    "label",
    "repeat",
    "max_uses",
    "enabled",
    "starts_on",
    "ends_on",
];
const REBATE: [&str; 5] = [
    "customer_id",
    "product_id",
    "rebate_type",
    "method",
    "value",
];
const REBATE_RULES: [&str; 10] = [
    "适用范围",
    "客户类别",
    "客户ID",
    "销售商品ID",
    "返利种类",
    "返利方式",
    "返利值",
    "启用规则",
    "生效日",
    "截止日",
];
const GIFT_RULES: [&str; 13] = [
    "适用范围",
    "客户ID",
    "销售商品ID",
    "自动搭赠安排",
    "买入门槛",
    "赠品商品ID",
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
    State(db): State<SqlitePool>,
    Path(kind): Path<String>,
    Json(input): Json<ImportInput>,
) -> Result<Json<ImportResult>> {
    rules::require_admin(identity.clone())?;
    let actor = identity.username.clone();
    let columns: &[&str] = match kind.as_str() {
        "category" => &CATEGORY,
        "product" => &PRODUCT,
        "rebate" => &REBATE,
        "rebate-rules" => &REBATE_RULES,
        "gift-rules" => &GIFT_RULES,
        _ => return Err(Error::missing("未知的政策导入类型")),
    };
    let rows = parse(&input.csv, columns)?;
    let mut transaction = db.begin().await?;
    let count = match kind.as_str() {
        "category" => import_categories(&mut transaction, rows, &actor).await?,
        "product" => import_products(&mut transaction, rows, &actor).await?,
        "rebate" => import_rebates(&mut transaction, rows, &actor).await?,
        "rebate-rules" => import_rebate_rules(&mut transaction, rows, &actor).await?,
        _ => import_gift_rules(&mut transaction, rows, &actor).await?,
    };
    transaction.commit().await?;
    Ok(Json(ImportResult { count }))
}

struct CsvRow {
    line: u64,
    fields: StringRecord,
}

impl CsvRow {
    fn error(&self, message: &str) -> Error {
        line_error(self.line, message)
    }

    fn text(&self, index: usize) -> &str {
        &self.fields[index]
    }

    fn id(&self, index: usize, label: &str) -> Result<i64> {
        self.text(index)
            .parse()
            .ok()
            .filter(|id| rules::valid_id(*id))
            .ok_or_else(|| self.error(&format!("{label}必须是有效的智邦 ID")))
    }

    fn optional_id(&self, index: usize, label: &str) -> Result<Option<i64>> {
        if self.text(index).is_empty() {
            Ok(None)
        } else {
            self.id(index, label).map(Some)
        }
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
        line_error(line, &error.1)
    } else {
        error
    }
}

fn parse(input: &str, columns: &[&str]) -> Result<Vec<CsvRow>> {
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

fn decimal_hundredths(value: &str) -> Option<i64> {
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
) -> Result<usize> {
    let mut products = BTreeMap::new();
    for row in rows {
        let id = row.id(0, "销售商品 ID")?;
        let window = row.window(7)?;
        let repeat = row.boolean(5, "循环赠送", false)?;
        let label = row.text(4);
        if !(1..=120).contains(&label.chars().count()) || label.chars().any(char::is_control) {
            return Err(row.error("规则名称必须为 1 至 120 个字符"));
        }
        let max_uses = if row.text(6).is_empty() {
            None
        } else {
            Some(row.quantity(6, "单订单最多触发次数")?)
        };
        if !repeat && max_uses.is_some() {
            return Err(row.error("只有循环赠送可以填写单订单最多触发次数"));
        }
        let tier = Tier {
            buy_quantity: row.quantity(1, "买入门槛")?,
            gift_product_id: row.id(2, "赠品 ID")?,
            gift_quantity: row.quantity(3, "赠送数量")?,
            label: label.to_owned(),
            repeat,
            max_uses,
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
    _actor: &str,
) -> Result<usize> {
    let mut keys = HashSet::new();
    for row in rows {
        let customer_id = row.id(0, "客户 ID")?;
        let product_id = row.id(1, "销售商品 ID")?;
        let type_id = rebate_types::type_id(conn, row.text(2))
            .await
            .map_err(|e| row_error(row.line, e))?;
        let (rate_bps, per_unit_cents) = match row.text(3) {
            "成交额比例" => (row.amount(4, "返利比例（%）", 10_000)?, None),
            "销售单位定额" => (0, Some(row.amount(4, "每销售单位返利（元）", 1_000_000)?)),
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
        let customer_id = row.optional_id(2, "客户 ID")?;
        let product_id = row.optional_id(3, "销售商品 ID")?;
        let type_id = rebate_types::type_id(conn, row.text(4))
            .await
            .map_err(|e| row_error(row.line, e))?;
        let (rate_bps, per_unit_cents) = match row.text(5) {
            "成交额比例" => (row.amount(6, "返利比例（%）", 10_000)?, None),
            "销售单位定额" => (0, Some(row.amount(6, "每销售单位返利（元）", 1_000_000)?)),
            _ => return Err(row.error("返利方式请填写「成交额比例」或「销售单位定额」")),
        };
        let enabled = row.boolean(7, "启用规则", true)?;
        let starts_on = row.date(8, "生效日")?;
        let ends_on = row.date(9, "截止日")?;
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
    tiers: Vec<Tier>,
    thresholds: HashSet<i64>,
}

async fn import_gift_rules(
    conn: &mut SqliteConnection,
    rows: Vec<CsvRow>,
    actor: &str,
) -> Result<usize> {
    let mut groups: BTreeMap<(String, Option<i64>, i64), GiftGroup> = BTreeMap::new();
    for row in rows {
        let scope = match row.text(0) {
            "所有客户" => "all",
            "指定客户" => "customer",
            _ => return Err(row.error("适用范围请填写「所有客户」或「指定客户」")),
        };
        let customer_id = row.optional_id(1, "客户 ID")?;
        let product_id = row.id(2, "销售商品 ID")?;
        let no_auto_gift = match row.text(3) {
            "按本页档位赠送" => false,
            "不自动搭赠" => true,
            _ => {
                return Err(row.error("自动搭赠安排请填写「按本页档位赠送」或「不自动搭赠」"));
            }
        };
        let enabled = row.boolean(10, "启用规则", true)?;
        let starts_on = row.date(11, "生效日")?;
        let ends_on = row.date(12, "截止日")?;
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
            continue;
        }
        let label = row.text(7);
        if !(1..=120).contains(&label.chars().count()) || label.chars().any(char::is_control) {
            return Err(row.error("规则名称必须为 1 至 120 个字符"));
        }
        let repeat = match row.text(8) {
            "每满门槛赠一次" => true,
            "达标只赠一次" => false,
            _ => return Err(row.error("赠送方式请填写「每满门槛赠一次」或「达标只赠一次」")),
        };
        let max_uses = if row.text(9).is_empty() {
            None
        } else {
            Some(row.quantity(9, "单订单最多触发次数")?)
        };
        if !repeat && max_uses.is_some() {
            return Err(row.error("只有循环赠送可以填写单订单最多触发次数"));
        }
        let buy_quantity = row.quantity(4, "买入门槛")?;
        if group.tiers.len() >= 25 || !group.thresholds.insert(buy_quantity) {
            return Err(row.error("同一商品最多 25 档，并且买入门槛不能重复"));
        }
        group.tiers.push(Tier {
            buy_quantity,
            gift_product_id: row.id(5, "赠品商品 ID")?,
            gift_quantity: row.quantity(6, "每档赠送数量")?,
            label: label.to_owned(),
            repeat,
            max_uses,
        });
    }
    let count = groups.len();
    for ((scope, customer_id, product_id), group) in groups {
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

    #[tokio::test]
    async fn imports_tiers_and_typed_rates_and_rolls_back_failed_batch() {
        let db = SqlitePool::connect("sqlite::memory:").await.unwrap();
        sqlx::migrate!().run(&db).await.unwrap();
        sqlx::query("INSERT INTO rebate_types(name) VALUES('陈列费')")
            .execute(&db)
            .await
            .unwrap();
        let submit = |kind: &str, columns: &[&str], records: &str| {
            import(
                Identity {
                    username: "policy-operator".into(),
                    token: None,
                    admin: true,
                    review_finance: false,
                    access: Default::default(),
                },
                State(db.clone()),
                Path(kind.to_owned()),
                Json(ImportInput {
                    csv: format!("\u{feff}{}\r\n{records}", columns.join(",")),
                }),
            )
        };
        let categories = submit("category", &CATEGORY, "渠道A,2.5,1,,\r\n")
            .await
            .unwrap()
            .0;
        assert_eq!(categories.count, 1);
        let rate: i64 = sqlx::query_scalar(
            "SELECT rate_bps FROM rebate_rules WHERE scope='category' AND category='渠道A'",
        )
        .fetch_one(&db)
        .await
        .unwrap();
        assert_eq!(rate, 250);

        let gifts = submit(
            "product",
            &PRODUCT,
            "2528,5,2529,1,\"批量,买五赠一\",1,,1,,\r\n2528,10,2529,3,较高档,0,,1,,\r\n",
        )
        .await
        .unwrap()
        .0;
        assert_eq!(gifts.count, 1);
        let day = NaiveDate::from_ymd_opt(2026, 12, 2).unwrap();
        let products = default_rules::products(&mut *db.acquire().await.unwrap(), vec![2528])
            .await
            .unwrap();
        let policy = &products[&2528];
        assert_eq!(
            policy.select_gift(day, 5).unwrap().unwrap().label,
            "批量,买五赠一"
        );
        assert_eq!(
            policy.select_gift(day, 10).unwrap().unwrap().gift_quantity,
            3
        );

        let valid = "5890,2528,正常返利,成交额比例,2.35\r\n5890,2528,陈列费,销售单位定额,1.20\r\n";
        let rebates = submit("rebate", &REBATE, valid).await.unwrap().0;
        assert_eq!(rebates.count, 2);
        let broken =
            "5890,2528,正常返利,成交额比例,7.1\r\n\r\n5890,2528,未知类型,销售单位定额,1\r\n";
        let error = submit("rebate", &REBATE, broken).await.err().unwrap();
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
        let submit = |kind: &str, columns: &[&str], records: &str| {
            import(
                Identity {
                    username: "admin".into(),
                    token: None,
                    admin: true,
                    review_finance: false,
                    access: Default::default(),
                },
                State(db.clone()),
                Path(kind.to_owned()),
                Json(ImportInput {
                    csv: format!("\u{feff}{}\r\n{records}", columns.join(",")),
                }),
            )
        };
        let rebate_csv = [
            [
                "客户类别",
                "经销商",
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
                "101",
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
                "101",
                "2528",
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
        let rebates = submit("rebate-rules", &REBATE_RULES, &rebate_csv)
            .await
            .unwrap()
            .0;
        assert_eq!(rebates.count, 3);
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
                "101",
                "2528",
                "按本页档位赠送",
                "5",
                "2529",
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
                "101",
                "2528",
                "按本页档位赠送",
                "10",
                "2529",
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
                "2528",
                "不自动搭赠",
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
        let gifts = submit("gift-rules", &GIFT_RULES, &gift_csv)
            .await
            .unwrap()
            .0;
        assert_eq!(gifts.count, 2);
        let tiers: String = sqlx::query_scalar(
            "SELECT tiers_json FROM gift_rules_v2 WHERE scope='customer' AND customer_id=101 AND product_id=2528",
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
}
