use super::{Catalog, Error, Line, Product, Result, contract_write::DetailRowWrite};
use scraper::{ElementRef, Html, Selector};
use serde::Deserialize;
use serde_json::Value;
use std::collections::{BTreeMap, HashMap};

pub(super) const FIELD: &str = "sysIcusIInheritIdIidI4637";

pub(super) fn skipped(note: &str) -> bool {
    note.split_once(" 不在合同明细可保存列中，已跳过（行 Id=")
        .and_then(|(column, _)| column.split_whitespace().next_back())
        == Some(FIELD)
}

pub(super) fn restore_numbers(body: &[u8], parsed: &mut Value) -> Result<()> {
    #[derive(Deserialize)]
    struct Document<'body> {
        #[serde(borrow, rename = "Data")]
        data: Detail<'body>,
    }
    #[derive(Deserialize)]
    struct Detail<'body> {
        #[serde(borrow)]
        contractlist: Vec<Row<'body>>,
    }
    #[derive(Deserialize)]
    struct Row<'body> {
        #[serde(borrow, rename = "sysIcusIInheritIdIidI4637")]
        quantity: Option<&'body serde_json::value::RawValue>,
    }
    let raw: Document = serde_json::from_slice(body).map_err(|_| unconfirmed("详情格式无效"))?;
    for (index, row) in raw.data.contractlist.into_iter().enumerate() {
        let cell = &mut parsed["Data"]["contractlist"][index];
        if cell[FIELD].is_number()
            && let Some(number) = row.quantity
        {
            cell[FIELD] = Value::String(number.get().to_owned());
        }
    }
    Ok(())
}

fn decimal_parts(text: &str) -> Option<(u128, usize)> {
    let (whole, fraction) = match text.split_once('.') {
        Some((_, "")) => return None,
        Some(parts) => parts,
        None => (text, ""),
    };
    let fraction = fraction.trim_end_matches('0');
    if whole.is_empty()
        || !whole
            .bytes()
            .chain(fraction.bytes())
            .all(|byte| byte.is_ascii_digit())
    {
        return None;
    }
    Some((format!("{whole}{fraction}").parse().ok()?, fraction.len()))
}

fn multiply(text: &str, quantity: i64) -> Option<String> {
    let (coefficient, scale) = decimal_parts(text.trim())?;
    let product = coefficient.checked_mul(u128::try_from(quantity).ok()?)?;
    if product == 0 {
        return None;
    }
    let mut digits = format!("{product:0width$}", width = scale + 1);
    if scale > 0 {
        digits.insert(digits.len() - scale, '.');
        digits.truncate(digits.trim_end_matches('0').trim_end_matches('.').len());
    }
    Some(digits)
}

fn readback_number(text: &str) -> Option<(u128, i64)> {
    let text = text.trim();
    let (decimal, exponent) = match text.split_once(['e', 'E']) {
        Some((decimal, exponent)) => (decimal, exponent.parse::<i64>().ok()?),
        None => (text, 0),
    };
    let (mut coefficient, scale) = decimal_parts(decimal)?;
    if coefficient == 0 {
        return None;
    }
    let mut exponent = exponent.checked_sub(i64::try_from(scale).ok()?)?;
    while coefficient.is_multiple_of(10) {
        coefficient /= 10;
        exponent = exponent.checked_add(1)?;
    }
    Some((coefficient, exponent))
}

fn cells(row: ElementRef<'_>) -> impl Iterator<Item = ElementRef<'_>> {
    row.child_elements()
        .filter(|cell| matches!(cell.value().name(), "td" | "th"))
        .take(3)
}

fn cell_text(cell: ElementRef<'_>) -> String {
    cell.text().collect::<String>().trim().to_owned()
}

struct RatioCell {
    number: String,
    target_unit: String,
}

impl RatioCell {
    fn parse(cell: ElementRef<'_>) -> Self {
        let mut fragments = cell.text().skip_while(|part| part.trim().is_empty());
        let first = fragments.next().unwrap_or_default().trim_start();
        let boundary = first
            .find(|ch: char| !ch.is_ascii_digit() && ch != '.')
            .unwrap_or(first.len());
        let (number, target) = first.split_at(boundary);
        let mut target_unit = target.to_owned();
        target_unit.extend(fragments);
        Self {
            number: number.to_owned(),
            target_unit: target_unit.trim().to_owned(),
        }
    }

    fn number_for(&self, unit: &str) -> Option<&str> {
        (self.target_unit == unit && !self.number.is_empty()).then_some(self.number.as_str())
    }
}

fn quantity_group(html: &str, base: &str) -> Option<HashMap<String, RatioCell>> {
    let page = Html::parse_document(html);
    let tables = Selector::parse("table").ok()?;
    let rows = Selector::parse(
        ":scope > tr, :scope > tbody > tr, :scope > thead > tr, :scope > tfoot > tr",
    )
    .ok()?;
    let mut group = None;
    for table in page.select(&tables) {
        let mut entries = table.select(&rows).map(cells);
        if !entries.any(|row| row.map(cell_text).eq(["单位分组", "单位", "换算比例"])) {
            continue;
        }
        if group.is_some() {
            return None;
        }
        let mut factors = HashMap::new();
        for mut row in entries {
            if row.next().map(cell_text).as_deref() != Some("数量组") {
                continue;
            }
            let unit = cell_text(row.next()?);
            let ratio = RatioCell::parse(row.next()?);
            if unit.is_empty() || factors.insert(unit, ratio).is_some() {
                return None;
            }
        }
        if multiply(factors.get(base)?.number_for("")?, 1).as_deref() != Some("1") {
            return None;
        }
        group = Some(factors);
    }
    group
}

fn unique_unit(product: &Product, id: i64) -> Option<&str> {
    let unit = product
        .units
        .iter()
        .find(|unit| unit.unit_id == id && id > 0)?;
    (product
        .units
        .iter()
        .filter(|other| other.name == unit.name)
        .count()
        == 1)
        .then_some(unit.name.as_str())
}

pub(super) async fn fill(
    catalog: &Catalog,
    products: &HashMap<i64, Product>,
    lines: &mut [Line],
) -> Result<()> {
    let Catalog::Live(live) = catalog else {
        return Err(super::catalog::unconfigured());
    };
    let mut groups = HashMap::new();
    for line in lines {
        let problem = |reason: &str| {
            Error::bad(&format!(
                "商品「{}」({}) 单位「{}」无法计算常用单位数量：{reason}，请核对智邦商品数量组",
                line.name, line.product_id, line.unit
            ))
        };
        let product = products
            .get(&line.product_id)
            .ok_or_else(|| problem("缺少商品资料"))?;
        let base =
            unique_unit(product, product.unit_id).ok_or_else(|| problem("基本单位缺失或不唯一"))?;
        let unit = unique_unit(product, line.unit_id)
            .filter(|name| *name == line.unit)
            .ok_or_else(|| problem("开单单位缺失或不唯一"))?;
        let ratio = if unit == base {
            "1"
        } else {
            if let std::collections::hash_map::Entry::Vacant(entry) = groups.entry(product.id) {
                let query = format!(
                    "path=%2FSYSA%2Fproduct%2Fcontent.asp%3Ford%3D{}",
                    product.id
                );
                let page = live
                    .get_at("/v1/raw", &query)
                    .await
                    .map_err(|error| problem(&error.1.message))?;
                let group = page
                    .as_str()
                    .and_then(|html| quantity_group(html, base))
                    .ok_or_else(|| problem("数量组缺失、重复或基本单位不一致"))?;
                entry.insert(group);
            }
            groups[&product.id]
                .get(unit)
                .and_then(|ratio| ratio.number_for(base))
                .ok_or_else(|| problem("换算比例缺失或目标单位与基本单位不一致"))?
        };
        line.base_quantity = Some(
            multiply(ratio, line.quantity)
                .ok_or_else(|| problem("换算比例或数量无效、超出范围"))?,
        );
        line.base_unit_name = Some(base.to_owned());
    }
    Ok(())
}

pub(super) fn validate_snapshot(lines: &[Line], enabled: bool) -> Result<bool> {
    if lines.iter().all(|line| line.base_quantity.is_none()) {
        return Ok(false);
    }
    if !enabled {
        return Err(Error::conflict(
            "订单已留存常用单位数量，请恢复合同明细 4637 映射后重试",
        ));
    }
    for line in lines {
        if line
            .base_quantity
            .as_deref()
            .is_none_or(|quantity| multiply(quantity, 1).as_deref() != Some(quantity))
        {
            return Err(Error::conflict(
                "订单常用单位数量快照不完整或无效，请核查原订单",
            ));
        }
    }
    Ok(true)
}

pub(super) fn unconfirmed(reason: &str) -> Error {
    Error::conflict(&format!(
        "常用单位数量（4637）{reason}，暂不自动关联，请按原订单号在智邦核查合同明细后再重试"
    ))
}

pub(super) fn verify(rows: &[DetailRowWrite], saved: &BTreeMap<i64, &Value>) -> Result<()> {
    if saved.len() != rows.len() {
        return Err(unconfirmed("回读行数不一致"));
    }
    for row in rows {
        let actual = saved
            .get(&row.row_id)
            .and_then(|line| line.get(FIELD))
            .and_then(|value| match value {
                Value::String(text) => readback_number(text),
                Value::Number(number) => readback_number(&number.to_string()),
                _ => None,
            });
        let expected = row.fields.get(FIELD).and_then(|text| readback_number(text));
        if actual.is_none() || actual != expected {
            return Err(unconfirmed(&format!(
                "明细行 {} 回读缺失、为空或数值不一致",
                row.row_id
            )));
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    const PAGE: &str = r#"<table><tr class="top"><td><div>单位分组</div></td><td><div>单位</div></td><td><div>换算比例</div></td><td>ignored</td></tr><tr><td>数量组</td><td class="red"><div>包</div></td><td><div>1.000000</div></td><td>ignored</td></tr><tr><td>数量组</td><td><div>件</div></td><td><div>20.000000<font>包</font></div></td></tr></table>"#;

    #[test]
    fn skip_notes_match_the_column_instead_of_row_numbers() {
        assert!(skipped(
            "明细列 sysIcusIInheritIdIidI4637 不在合同明细可保存列中，已跳过（行 Id=103）"
        ));
        for other in [
            "明细列 sysIcusIInheritIdIidI4090 不在合同明细可保存列中，已跳过（行 Id=14637）",
            "明细列 sysIcusIInheritIdIidI4090 不在合同明细可保存列中，已跳过（行 Id=4637）",
            "明细列 sysIcusIInheritIdIidI46370 不在合同明细可保存列中，已跳过（行 Id=103）",
            "明细列 sysIcusIInheritIdIidI4090 已跳过，请核对 sysIcusIInheritIdIidI4637",
        ] {
            assert!(!skipped(other), "{other}");
        }
    }

    #[test]
    fn page_parser_uses_columns_and_normalizes_nested_text() {
        let parsed = quantity_group(PAGE, "包").unwrap();
        let ratio = parsed["件"].number_for("包").unwrap();
        assert_eq!(multiply(ratio, 2).as_deref(), Some("40"));
        assert_eq!(
            multiply("0.333333333333", 2).as_deref(),
            Some("0.666666666666")
        );
        assert_eq!(
            multiply("2.123456789123", 1).as_deref(),
            Some("2.123456789123")
        );
    }

    #[test]
    fn ratio_and_complete_unit_are_distinct_even_when_unit_starts_with_digits() {
        let page = PAGE
            .replace('包', "箱")
            .replace("20.000000<font>箱", "2<font>10箱");
        let converted = |html: &str, base: &str| {
            let group = quantity_group(html, base)?;
            multiply(group["件"].number_for(base)?, 3)
        };
        assert!(converted(&page, "箱").is_none());
        let valid = page.replace("<div>箱</div>", "<div>10箱</div>");
        assert_eq!(converted(&valid, "10箱").as_deref(), Some("6"));
        let segmented = valid.replace("<font>10箱</font>", "<font>10<b>箱</b></font>");
        assert_eq!(converted(&segmented, "10箱").as_deref(), Some("6"));
        for text in [
            "2<br>0箱",
            "2<span>0</span>箱",
            "2 10箱",
            "2箱 3箱",
            "2<font>大箱</font>",
        ] {
            assert!(
                converted(&page.replace("2<font>10箱</font>", text), "箱").is_none(),
                "{text}"
            );
        }
        for text in ["2箱", "2 箱", "<span>2</span><font><b> 箱</b></font>"] {
            let valid = page.replace("2<font>10箱</font>", text);
            assert_eq!(converted(&valid, "箱").as_deref(), Some("6"));
        }
    }

    #[test]
    fn page_parser_rejects_duplicate_unit_in_tfoot() {
        let rows = "<tr><td>单位分组<td>单位<td>换算比例</tr>
                    <tr><td>数量组<td>箱<td>1</tr>
                    <tr><td>数量组<td>件<td>2箱</tr>";
        let group = quantity_group(&format!("<table>{rows}</table>"), "箱").unwrap();
        let ratio = group["件"].number_for("箱").unwrap();
        assert_eq!(multiply(ratio, 3).as_deref(), Some("6"));

        let footer = "<tfoot><tr><td>数量组<td>件<td>9箱</tr></tfoot>";
        assert!(quantity_group(&format!("<table>{rows}{footer}</table>"), "箱").is_none());
    }

    #[test]
    fn page_parser_rejects_empty_alert_duplicate_group_and_wrong_base_ratio() {
        assert!(quantity_group("<script>alert(1)</script>", "包").is_none());
        assert!(quantity_group(&PAGE.replace("1.000000", "2.000000"), "包").is_none());
        assert!(quantity_group(&format!("{PAGE}{PAGE}"), "包").is_none());
        assert!(quantity_group(&PAGE.replace("件", "包"), "包").is_none());
        for bad in ["", "0", "-1", "0.00", "1e9", "0.5.5", "NaN", "1包", "1."] {
            assert!(multiply(bad, 2).is_none(), "{bad}");
        }
        assert!(multiply(&u128::MAX.to_string(), 2).is_none());
    }

    #[test]
    fn number_restore_keeps_json_decimal_digits_as_text() {
        let body = br#"{"Code":200,"Data":{"contractlist":[{"Id":"103","sysIcusIInheritIdIidI4637":2.123456789123456789}]}}"#;
        let mut value: Value = serde_json::from_slice(body).unwrap();
        restore_numbers(body, &mut value).unwrap();
        let plan = [DetailRowWrite {
            row_id: 103,
            line_index: 0,
            business_type: "正常".into(),
            fields: [(FIELD.into(), "2.123456789123456789".into())].into(),
        }];
        let saved = &value["Data"]["contractlist"][0];
        verify(&plan, &[(103, saved)].into()).unwrap();
        let scientific = serde_json::json!({FIELD:"2123456789123456789e-18"});
        verify(&plan, &[(103, &scientific)].into()).unwrap();
        let mut incomplete = serde_json::json!({"Id":"103"});
        assert!(verify(&plan, &[(103, &incomplete)].into()).is_err());
        for bad in [
            Value::Null,
            "".into(),
            " ".into(),
            "2.123456789123456788".into(),
            0.into(),
        ] {
            incomplete[FIELD] = bad;
            assert!(verify(&plan, &[(103, &incomplete)].into()).is_err());
        }
    }
}
