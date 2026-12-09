use super::{
    Error, Filters, Identity, Line, Result, Snapshot, checked_month, filtered_orders, local_time,
};
use axum::{
    Json,
    body::Body,
    extract::{Query, State},
    http::{StatusCode, header},
    response::Response,
};
use chrono::{Datelike, NaiveDate};
use rust_xlsxwriter::{ExcelDateTime, Format, FormatBorder, Workbook, Worksheet, XlsxError};
use serde::{Deserialize, Serialize};
use sqlx::{FromRow, SqliteConnection, SqlitePool};
use std::{cmp::Ordering, collections::BTreeMap};

#[derive(Deserialize, Default)]
pub(super) struct ReportQuery {
    month: Option<String>,
    date_from: Option<String>,
    date_to: Option<String>,
    customer_id: Option<i64>,
    customer: Option<String>,
    order: Option<String>,
    state: Option<String>,
    search: Option<String>,
    product: Option<String>,
    source: Option<String>,
    policy: Option<String>,
    gift_origin: Option<GiftOrigin>,
    sort: Option<String>,
    direction: Option<String>,
}

#[derive(Clone, Copy, Deserialize)]
#[serde(rename_all = "snake_case")]
enum GiftOrigin {
    Automatic,
    Manual,
}

fn contains(value: &str, query: Option<&str>) -> bool {
    query.is_none_or(|q| value.to_lowercase().contains(&q.trim().to_lowercase()))
}

fn order_comparison(cmp: Ordering, direction: Option<&str>) -> Ordering {
    if direction == Some("desc") {
        cmp.reverse()
    } else {
        cmp
    }
}

#[derive(Serialize)]
pub(super) struct GiftRow {
    customer_id: i64,
    order_id: String,
    number: String,
    customer: String,
    date: String,
    state: String,
    zhibang_number: Option<String>,
    source_code: String,
    source_name: String,
    line: Line,
}

async fn gift_rows(
    db: &mut SqliteConnection,
    q: &ReportQuery,
    owner: Option<&str>,
    approved_month: Option<&str>,
) -> Result<Vec<GiftRow>> {
    let orders = filtered_orders(
        db,
        Filters {
            month: q.month.clone(),
            date_from: q.date_from.clone(),
            date_to: q.date_to.clone(),
            customer_id: q.customer_id,
            state: q.state.clone(),
            search: q.search.clone(),
            approved_month: approved_month.map(str::to_owned),
            ..Filters::default()
        },
        owner,
        None,
    )
    .await?;
    let mut rows = Vec::new();
    for order in orders {
        let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
        let contract = order.zhibang_number.as_deref().unwrap_or_default();
        if !contains(&snapshot.customer_name, q.customer.as_deref())
            || !(contains(&order.number, q.order.as_deref())
                || contains(contract, q.order.as_deref()))
        {
            continue;
        }
        for line in snapshot.lines.iter().filter(|line| line.gift) {
            let manual = line.rule_source.as_deref() == Some("manual");
            if q.gift_origin
                .is_some_and(|origin| matches!(origin, GiftOrigin::Manual) != manual)
            {
                continue;
            }
            let related = snapshot.lines.iter().find(|candidate| {
                !candidate.gift && Some(candidate.product_id) == line.source_product_id
            });
            let source_code = related.map(|line| line.code.as_str()).unwrap_or_default();
            let source_name = related.map(|line| line.name.as_str()).unwrap_or_default();
            if !(contains(&line.code, q.product.as_deref())
                || contains(&line.name, q.product.as_deref()))
                || !(contains(source_code, q.source.as_deref())
                    || contains(source_name, q.source.as_deref()))
                || !contains(
                    line.policy.as_deref().unwrap_or_default(),
                    q.policy.as_deref(),
                )
            {
                continue;
            }
            rows.push(GiftRow {
                customer_id: order.customer_id,
                order_id: order.id.clone(),
                number: order.number.clone(),
                customer: snapshot.customer_name.clone(),
                date: approved_month
                    .and(order.approved_at.as_ref())
                    .unwrap_or(&order.created_at)
                    .clone(),
                state: order.state.clone(),
                zhibang_number: order.zhibang_number.clone(),
                source_code: source_code.to_owned(),
                source_name: source_name.to_owned(),
                line: line.clone(),
            });
        }
    }
    let sort = q.sort.as_deref();
    if sort.is_some() {
        rows.sort_by(|a, b| {
            order_comparison(
                match sort {
                    Some("customer") => a.customer.cmp(&b.customer),
                    Some("product") => a.line.name.cmp(&b.line.name),
                    Some("quantity") => a.line.quantity.cmp(&b.line.quantity),
                    Some("order") => a.number.cmp(&b.number),
                    Some("source") => a.source_name.cmp(&b.source_name),
                    Some("policy") => a.line.policy.cmp(&b.line.policy),
                    Some("state") => a.state.cmp(&b.state),
                    _ => a.date.cmp(&b.date),
                },
                q.direction.as_deref(),
            )
        });
    }
    Ok(rows)
}

#[derive(FromRow, Serialize)]
struct RebateEntry {
    customer_id: i64,
    customer: String,
    order_id: String,
    number: String,
    zhibang_number: Option<String>,
    amount_cents: i64,
    reason: String,
    #[serde(skip)]
    breakdown_json: Option<String>,
    #[sqlx(skip)]
    by_type: super::rebate_types::Amounts,
}

#[derive(Default, Serialize)]
struct CustomerRebate {
    customer_id: i64,
    name: String,
    total_cents: i64,
    by_type: super::rebate_types::Amounts,
    entries: Vec<RebateEntry>,
}

#[derive(Serialize)]
pub(super) struct RebateReport {
    month: String,
    types: Vec<super::rebate_types::RebateType>,
    customers: Vec<CustomerRebate>,
}

async fn rebate_report(
    db: &mut SqliteConnection,
    q: &ReportQuery,
    owner: Option<&str>,
) -> Result<RebateReport> {
    let month = checked_month(q.month.clone())?;
    let entries = sqlx::query_as::<_, RebateEntry>(
        "SELECT o.customer_id,json_extract(o.snapshot,'$.customer_name') AS customer,
         o.id AS order_id,o.number,e.zhibang_number,r.amount_cents,r.reason,
         json_extract(o.snapshot,'$.rebate_by_type') AS breakdown_json
         FROM rebate_entries r JOIN orders o ON o.id=r.order_id
         LEFT JOIN contract_exports e ON e.order_id=o.id
         WHERE r.month=? AND r.request_id IS NULL AND (? IS NULL OR o.customer_id=?)
         AND (? IS NULL OR o.created_by=?) ORDER BY r.id",
    )
    .bind(&month)
    .bind(q.customer_id)
    .bind(q.customer_id)
    .bind(owner)
    .bind(owner)
    .fetch_all(&mut *db)
    .await?;
    let mut customers = BTreeMap::<i64, CustomerRebate>::new();
    for mut entry in entries {
        let contract = entry.zhibang_number.as_deref().unwrap_or_default();
        if !contains(&entry.customer, q.customer.as_deref())
            || !(contains(&entry.number, q.order.as_deref())
                || contains(contract, q.order.as_deref()))
        {
            continue;
        }
        let customer = customers.entry(entry.customer_id).or_default();
        customer.customer_id = entry.customer_id;
        customer.name.clone_from(&entry.customer);
        customer.total_cents += entry.amount_cents;
        entry.by_type = match &entry.breakdown_json {
            Some(json) => serde_json::from_str(json)?,
            None => BTreeMap::from([(super::rebate_types::NORMAL, entry.amount_cents)]),
        };
        for (&kind, &amount) in &entry.by_type {
            *customer.by_type.entry(kind).or_default() += amount;
        }
        customer.entries.push(entry);
    }
    let mut customers = customers.into_values().collect::<Vec<_>>();
    customers.sort_by(|a, b| {
        order_comparison(
            match q.sort.as_deref() {
                Some("total") => a.total_cents.cmp(&b.total_cents),
                Some("entries") => a.entries.len().cmp(&b.entries.len()),
                _ => a.name.cmp(&b.name),
            },
            q.direction.as_deref(),
        )
    });
    Ok(RebateReport {
        month,
        types: super::rebate_types::types(db).await?,
        customers,
    })
}

pub(super) async fn gifts(
    identity: Identity,
    State(db): State<SqlitePool>,
    Query(q): Query<ReportQuery>,
) -> Result<Json<Vec<GiftRow>>> {
    identity.require_staff()?;
    let mut conn = db.acquire().await?;
    Ok(Json(
        gift_rows(
            &mut conn,
            &q,
            (!identity.all_orders()).then(|| identity.owner()).flatten(),
            None,
        )
        .await?,
    ))
}

pub(super) async fn rebates(
    identity: Identity,
    State(db): State<SqlitePool>,
    Query(q): Query<ReportQuery>,
) -> Result<Json<RebateReport>> {
    identity.require_finance()?;
    let mut conn = db.acquire().await?;
    Ok(Json(rebate_report(&mut conn, &q, None).await?))
}

impl From<XlsxError> for Error {
    fn from(error: XlsxError) -> Self {
        eprintln!("excel export: {error}");
        Self(StatusCode::INTERNAL_SERVER_ERROR, "Excel 生成失败".into())
    }
}

const HEADER: u32 = 2;

struct SheetStyle {
    title: Format,
    caption: Format,
    heading: Format,
    cell: Format,
    money: Format,
    date: Format,
}

impl SheetStyle {
    fn new() -> Self {
        let base = Format::new()
            .set_font_name("Microsoft YaHei")
            .set_font_size(10);
        let cell = base
            .clone()
            .set_border_bottom(FormatBorder::Thin)
            .set_border_color("E6EBE8");
        Self {
            title: base
                .clone()
                .set_font_size(15)
                .set_bold()
                .set_font_color("1F6659"),
            caption: base.clone().set_font_color("55675E"),
            heading: base
                .set_bold()
                .set_background_color("E6F1EB")
                .set_font_color("214D3F")
                .set_border_bottom(FormatBorder::Thin)
                .set_border_color("C7DBD2"),
            money: cell.clone().set_num_format("#,##0.00;[Red]-#,##0.00;0.00"),
            date: cell.clone().set_num_format("yyyy-mm-dd"),
            cell,
        }
    }

    fn sheet<'a>(
        &self,
        workbook: &'a mut Workbook,
        name: &str,
        caption: &str,
        columns: &[(&str, f64)],
        count: usize,
    ) -> Result<&'a mut Worksheet> {
        let sheet = workbook.add_worksheet();
        sheet.set_name(name)?;
        let last_col = columns.len() as u16 - 1;
        sheet.merge_range(0, 0, 0, last_col, name, &self.title)?;
        sheet.set_row_height(0, 26)?;
        sheet.merge_range(1, 0, 1, last_col, caption, &self.caption)?;
        sheet.set_row_height(HEADER, 21)?;
        sheet.set_freeze_panes(HEADER + 1, 0)?;
        for (index, (label, width)) in columns.iter().enumerate() {
            sheet.set_column_width(index as u16, *width)?;
            sheet.write_string_with_format(HEADER, index as u16, *label, &self.heading)?;
        }
        let last_row = u32::try_from(count)
            .ok()
            .and_then(|n| n.checked_add(HEADER))
            .filter(|n| *n < 1_048_576)
            .ok_or_else(|| Error::bad("导出行数超出 Excel 上限，请缩小筛选范围"))?;
        sheet.autofilter(HEADER, 0, last_row, last_col)?;
        Ok(sheet)
    }
}

fn download(workbook: &mut Workbook, filename: &str) -> Result<Response> {
    let bytes = workbook.save_to_buffer()?;
    Response::builder()
        .header(
            header::CONTENT_TYPE,
            "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
        )
        .header(
            header::CONTENT_DISPOSITION,
            format!("attachment; filename=\"{filename}\""),
        )
        .header(header::CACHE_CONTROL, "no-store")
        .body(Body::from(bytes))
        .map_err(|_| Error(StatusCode::INTERNAL_SERVER_ERROR, "无法生成下载响应".into()))
}

fn state_label(value: &str) -> &str {
    match value {
        "pending" => "待审核",
        "approved" => "已审核",
        "returned" => "已退回",
        "cancelled" => "已取消",
        other => other,
    }
}

pub(super) async fn export_orders(
    identity: Identity,
    State(db): State<SqlitePool>,
    Query(q): Query<Filters>,
) -> Result<Response> {
    identity.require_staff()?;
    let orders = filtered_orders(&mut *db.acquire().await?, q, None, Some(&identity)).await?;
    let mut workbook = Workbook::new();
    let style = SheetStyle::new();
    let sheet = style.sheet(
        &mut workbook,
        "销售订单",
        &format!("筛选结果 · {} 笔", orders.len()),
        &[
            ("订单号", 44.0),
            ("客户", 30.0),
            ("实际操作员", 22.0),
            ("来源", 14.0),
            ("下单时间（北京时间）", 24.0),
            ("订单状态", 14.0),
            ("应付金额", 16.0),
            ("赠送", 11.0),
            ("智邦合同号", 44.0),
            ("合同状态", 18.0),
        ],
        orders.len(),
    )?;
    for (index, order) in orders.into_iter().enumerate() {
        let row = HEADER + 1 + index as u32;
        let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
        let contract_state = if order.zhibang_number.is_some() {
            "已关联"
        } else if order.contract_submitted {
            "结果待确认"
        } else if order.state == "approved" {
            "待关联"
        } else {
            ""
        };
        let created_at = order
            .created_at
            .get(..19)
            .unwrap_or(&order.created_at)
            .replace('T', " ");
        for (col, value) in [
            (0, order.number.as_str()),
            (1, &snapshot.customer_name),
            (2, order.created_by.as_deref().unwrap_or_default()),
            (
                3,
                if order.source == "customer" {
                    "客户自助"
                } else {
                    "业务开单"
                },
            ),
            (4, &created_at),
            (5, state_label(&order.state)),
            (
                7,
                if snapshot.lines.iter().any(|line| line.gift) {
                    "有"
                } else {
                    "无"
                },
            ),
            (8, order.zhibang_number.as_deref().unwrap_or_default()),
            (9, contract_state),
        ] {
            sheet.write_string_with_format(row, col, value, &style.cell)?;
        }
        sheet.write_number_with_format(row, 6, order.total_cents as f64 / 100.0, &style.money)?;
    }
    download(&mut workbook, "sales-orders.xlsx")
}

pub(super) async fn export_gifts(
    identity: Identity,
    State(db): State<SqlitePool>,
    Query(q): Query<ReportQuery>,
) -> Result<Response> {
    identity.require_staff()?;
    let owner = if identity.all_orders() {
        None
    } else {
        identity.owner()
    };
    let rows = gift_rows(&mut *db.acquire().await?, &q, owner, None).await?;
    let mut workbook = Workbook::new();
    let style = SheetStyle::new();
    let month = q.month.as_deref().unwrap_or("全部月份");
    write_gift_details(&mut workbook, &style, &rows, month, "下单日期")?;
    download(
        &mut workbook,
        &format!(
            "gifts-{}.xlsx",
            q.month
                .unwrap_or_else(|| local_time().format("%Y%m%d").to_string())
        ),
    )
}

fn write_gift_details(
    workbook: &mut Workbook,
    style: &SheetStyle,
    rows: &[GiftRow],
    month: &str,
    date_label: &str,
) -> Result<()> {
    let caption = format!("{month}  |  当前筛选共 {} 条赠送明细", rows.len());
    let sheet = style.sheet(
        workbook,
        "赠送明细",
        &caption,
        &[
            (date_label, 15.),
            ("客户", 24.),
            ("订单编号", 45.),
            ("智邦合同号", 23.),
            ("订单状态", 14.),
            ("赠品编码", 17.),
            ("赠品名称", 24.),
            ("赠送数量", 13.),
            ("单位", 10.),
            ("正品编码", 17.),
            ("关联正品", 24.),
            ("赠送政策", 28.),
            ("来源", 14.),
        ],
        rows.len(),
    )?;
    for (i, item) in rows.iter().enumerate() {
        let row = HEADER + 1 + i as u32;
        let day = item.date.get(..10).unwrap_or_default();
        if let Ok(date) = NaiveDate::parse_from_str(day, "%Y-%m-%d") {
            let date =
                ExcelDateTime::from_ymd(date.year() as u16, date.month() as u8, date.day() as u8)?;
            sheet.write_datetime_with_format(row, 0, date, &style.date)?;
        } else {
            sheet.write_string_with_format(row, 0, day, &style.cell)?;
        }
        for (col, value) in [
            (1, item.customer.as_str()),
            (2, item.number.as_str()),
            (3, item.zhibang_number.as_deref().unwrap_or_default()),
            (4, state_label(&item.state)),
            (5, item.line.code.as_str()),
            (6, item.line.name.as_str()),
            (8, item.line.unit.as_str()),
            (9, item.source_code.as_str()),
            (10, item.source_name.as_str()),
            (11, item.line.policy.as_deref().unwrap_or_default()),
            (12, item.line.gift_origin_label()),
        ] {
            sheet.write_string_with_format(row, col, value, &style.cell)?;
        }
        sheet.write_number_with_format(row, 7, item.line.quantity as f64, &style.cell)?;
    }
    Ok(())
}

pub(super) async fn export_rebates(
    identity: Identity,
    State(db): State<SqlitePool>,
    Query(q): Query<ReportQuery>,
) -> Result<Response> {
    identity.require_finance()?;
    let report = rebate_report(&mut *db.acquire().await?, &q, None).await?;
    let mut workbook = Workbook::new();
    write_rebates(&mut workbook, &SheetStyle::new(), &report)?;
    download(&mut workbook, &format!("rebates-{}.xlsx", report.month))
}

fn write_rebates(workbook: &mut Workbook, style: &SheetStyle, report: &RebateReport) -> Result<()> {
    let entry_count = report
        .customers
        .iter()
        .map(|customer| customer.entries.len())
        .sum();
    let caption = format!(
        "统计月份 {}  |  当前筛选共 {} 个客户",
        report.month,
        report.customers.len()
    );
    let mut summary_columns = vec![
        ("统计月份", 15.),
        ("客户", 28.),
        ("确认返利（元）", 19.),
        ("明细笔数", 14.),
    ];
    summary_columns.extend(report.types.iter().map(|kind| (kind.name.as_str(), 19.)));
    let summary = style.sheet(
        workbook,
        "客户返利汇总",
        &caption,
        &summary_columns,
        report.customers.len(),
    )?;
    for (i, customer) in report.customers.iter().enumerate() {
        let row = HEADER + 1 + i as u32;
        summary.write_string_with_format(row, 0, &report.month, &style.cell)?;
        summary.write_string_with_format(row, 1, &customer.name, &style.cell)?;
        summary.write_number_with_format(
            row,
            2,
            customer.total_cents as f64 / 100.,
            &style.money,
        )?;
        summary.write_number_with_format(row, 3, customer.entries.len() as f64, &style.cell)?;
        for (index, kind) in report.types.iter().enumerate() {
            let amount = customer.by_type.get(&kind.id).copied().unwrap_or_default();
            summary.write_number_with_format(
                row,
                4 + index as u16,
                amount as f64 / 100.,
                &style.money,
            )?;
        }
    }
    let mut detail_columns = vec![
        ("统计月份", 15.),
        ("客户", 28.),
        ("订单编号", 45.),
        ("智邦合同号", 23.),
        ("返利金额（元）", 19.),
        ("原因", 38.),
    ];
    detail_columns.extend(report.types.iter().map(|kind| (kind.name.as_str(), 19.)));
    let details = style.sheet(
        workbook,
        "返利明细",
        &format!("统计月份 {}  |  共 {entry_count} 笔", report.month),
        &detail_columns,
        entry_count,
    )?;
    let mut row = HEADER + 1;
    for customer in &report.customers {
        for entry in &customer.entries {
            for (col, value) in [
                (0, report.month.as_str()),
                (1, entry.customer.as_str()),
                (2, entry.number.as_str()),
                (3, entry.zhibang_number.as_deref().unwrap_or_default()),
                (5, entry.reason.as_str()),
            ] {
                details.write_string_with_format(row, col, value, &style.cell)?;
            }
            details.write_number_with_format(
                row,
                4,
                entry.amount_cents as f64 / 100.,
                &style.money,
            )?;
            for (index, kind) in report.types.iter().enumerate() {
                let amount = entry.by_type.get(&kind.id).copied().unwrap_or_default();
                details.write_number_with_format(
                    row,
                    6 + index as u16,
                    amount as f64 / 100.,
                    &style.money,
                )?;
            }
            row += 1;
        }
    }
    Ok(())
}

#[derive(Deserialize)]
pub(super) struct MonthEndQuery {
    month: Option<String>,
}

pub(super) async fn export_month_end(
    identity: Identity,
    State(db): State<SqlitePool>,
    Query(q): Query<MonthEndQuery>,
) -> Result<Response> {
    identity.require_finance()?;
    let month = checked_month(q.month)?;
    let mut tx = db.begin().await?;
    let report = rebate_report(
        &mut tx,
        &ReportQuery {
            month: Some(month.clone()),
            ..ReportQuery::default()
        },
        None,
    )
    .await?;
    let gifts = gift_rows(
        &mut tx,
        &ReportQuery {
            state: Some("approved".into()),
            ..ReportQuery::default()
        },
        None,
        Some(&month),
    )
    .await?;
    tx.commit().await?;

    let mut workbook = Workbook::new();
    let style = SheetStyle::new();
    write_rebates(&mut workbook, &style, &report)?;
    let mut grouped = BTreeMap::new();
    for gift in &gifts {
        let (_, quantity) = grouped
            .entry((
                gift.customer_id,
                gift.line.product_id,
                gift.line.unit.as_str(),
            ))
            .or_insert((gift, 0_i64));
        *quantity += gift.line.quantity;
    }
    let summary = style.sheet(
        &mut workbook,
        "赠送数量汇总",
        &format!("统计月份 {month}  |  按订单审核月份统计承诺赠送数量"),
        &[
            ("统计月份", 15.),
            ("客户 ID", 19.),
            ("客户", 28.),
            ("赠品编码", 19.),
            ("赠品名称", 28.),
            ("单位", 10.),
            ("赠送数量", 16.),
        ],
        grouped.len(),
    )?;
    for (index, (gift, quantity)) in grouped.into_values().enumerate() {
        let row = HEADER + 1 + index as u32;
        for (col, value) in [
            &month,
            &gift.customer_id.to_string(),
            &gift.customer,
            &gift.line.code,
            &gift.line.name,
            &gift.line.unit,
        ]
        .into_iter()
        .enumerate()
        {
            summary.write_string_with_format(row, col as u16, value, &style.cell)?;
        }
        summary.write_number_with_format(row, 6, quantity as f64, &style.cell)?;
    }
    write_gift_details(&mut workbook, &style, &gifts, &month, "审核日期")?;
    download(&mut workbook, &format!("month-end-{month}.xlsx"))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{Cursor, Read};
    use zip::ZipArchive;

    fn gift_row(policy: Option<&str>, rule_source: Option<&str>) -> GiftRow {
        GiftRow {
            customer_id: 7,
            order_id: "order-1".into(),
            number: "SO-1".into(),
            customer: "测试客户".into(),
            date: "2026-12-01T00:00:00+08:00".into(),
            state: "approved".into(),
            zhibang_number: None,
            source_code: "SALE".into(),
            source_name: "正品".into(),
            line: serde_json::from_value(serde_json::json!({
                "product_id": 2, "code": "GIFT", "name": "赠品", "unit": "箱",
                "quantity": 2, "price_cents": 0, "gift": true,
                "policy": policy, "source_product_id": 1, "rule_source": rule_source
            }))
            .unwrap(),
        }
    }

    fn shared_string_index(xml: &str, text: &str) -> usize {
        xml.split("<si>")
            .skip(1)
            .position(|item| item.contains(text))
            .unwrap_or_else(|| panic!("共享字符串缺少 {text}"))
    }

    fn cell_value(xml: &str, cell: &str) -> usize {
        let start = xml
            .find(&format!("r=\"{cell}\""))
            .unwrap_or_else(|| panic!("缺少单元格 {cell}"));
        let value_start = start + xml[start..].find("<v>").expect("单元格缺少值") + 3;
        let value_end = value_start + xml[value_start..].find("</v>").expect("单元格缺少值");
        xml[value_start..value_end].parse().unwrap()
    }

    /// 赠送明细导出（报表和月末共用）必须带「来源」列，手工赠送与规则搭赠分别标注。
    #[test]
    fn gift_details_export_labels_origin() {
        let rows = vec![
            gift_row(None, Some("manual")),
            gift_row(Some("满10箱赠2箱"), Some("rule:1")),
        ];
        let mut workbook = Workbook::new();
        let style = SheetStyle::new();
        write_gift_details(&mut workbook, &style, &rows, "2026-12", "下单日期").unwrap();
        let bytes = workbook.save_to_buffer().unwrap();
        let mut archive = ZipArchive::new(Cursor::new(bytes)).unwrap();
        let mut sheet = String::new();
        archive
            .by_name("xl/worksheets/sheet1.xml")
            .unwrap()
            .read_to_string(&mut sheet)
            .unwrap();
        let mut shared = String::new();
        archive
            .by_name("xl/sharedStrings.xml")
            .unwrap()
            .read_to_string(&mut shared)
            .unwrap();
        let header = shared_string_index(&shared, "来源");
        let manual = shared_string_index(&shared, "手工赠送");
        let rule = shared_string_index(&shared, "搭赠");
        assert_eq!(cell_value(&sheet, "M3"), header);
        assert_eq!(cell_value(&sheet, "M4"), manual);
        assert_eq!(cell_value(&sheet, "M5"), rule);
        assert!(sheet.contains("<autoFilter ref=\"A3:M5\""), "{sheet}");
    }
}
