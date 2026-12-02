use crate::{
    Error, Identity, Result,
    default_rules::{self, CategoryInput, ProductInput, Tier, Window},
    rebate_types, rules,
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
    rules::require_admin(identity)?;
    let columns: &[&str] = match kind.as_str() {
        "category" => &CATEGORY,
        "product" => &PRODUCT,
        "rebate" => &REBATE,
        _ => return Err(Error::missing("未知的政策导入类型")),
    };
    let rows = parse(&input.csv, columns)?;
    let mut transaction = db.begin().await?;
    let count = match kind.as_str() {
        "category" => import_categories(&mut transaction, rows).await?,
        "product" => import_products(&mut transaction, rows).await?,
        _ => import_rebates(&mut transaction, rows).await?,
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

async fn import_categories(conn: &mut SqliteConnection, rows: Vec<CsvRow>) -> Result<usize> {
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
        default_rules::upsert_category(conn, input)
            .await
            .map_err(|e| row_error(row.line, e))?;
    }
    Ok(keys.len())
}

async fn import_products(conn: &mut SqliteConnection, rows: Vec<CsvRow>) -> Result<usize> {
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
        default_rules::upsert_product(conn, id, product)
            .await
            .map_err(|e| row_error(line, e))?;
    }
    Ok(count)
}

async fn import_rebates(conn: &mut SqliteConnection, rows: Vec<CsvRow>) -> Result<usize> {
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
                    admin: false,
                    policy_operator: true,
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
        let rate: i64 = sqlx::query_scalar("SELECT rate_bps FROM customer_category_rebates")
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
}
