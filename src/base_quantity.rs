use super::{Catalog, Error, Line, Product, contract_write::DetailRowWrite};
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

pub(super) fn restore_numbers(body: &[u8], parsed: &mut Value) -> super::Result<()> {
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
    convert_quantity(quantity, text, "1").ok()
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum ConversionError {
    Invalid,
    NonTerminating,
    Overflow,
}

fn checked_pow(mut base: u128, mut exponent: usize) -> Option<u128> {
    let mut result = 1u128;
    while exponent > 0 {
        if exponent % 2 == 1 {
            result = result.checked_mul(base)?;
        }
        exponent /= 2;
        if exponent > 0 {
            base = base.checked_mul(base)?;
        }
    }
    Some(result)
}

fn scale_pow10(mut value: u128, exponent: usize) -> Option<u128> {
    for _ in 0..exponent {
        value = value.checked_mul(10)?;
    }
    Some(value)
}

fn greatest_common_divisor(mut left: u128, mut right: u128) -> u128 {
    while right != 0 {
        let remainder = left % right;
        left = right;
        right = remainder;
    }
    left
}

fn format_decimal(coefficient: u128, scale: usize) -> String {
    let mut digits = coefficient.to_string();
    if scale == 0 {
        return digits;
    }
    if digits.len() <= scale {
        let mut padded = String::with_capacity(scale + 2);
        padded.push_str("0.");
        padded.extend(std::iter::repeat_n('0', scale - digits.len()));
        padded.push_str(&digits);
        digits = padded;
    } else {
        digits.insert(digits.len() - scale, '.');
    }
    while digits.ends_with('0') {
        digits.pop();
    }
    if digits.ends_with('.') {
        digits.pop();
    }
    digits
}

fn convert_quantity(quantity: i64, source: &str, target: &str) -> Result<String, ConversionError> {
    let quantity = u128::try_from(quantity)
        .ok()
        .filter(|value| *value > 0)
        .ok_or(ConversionError::Invalid)?;
    let (source_coefficient, source_scale) = decimal_parts(source.trim())
        .filter(|(coefficient, _)| *coefficient > 0)
        .ok_or(ConversionError::Invalid)?;
    let (target_coefficient, target_scale) = decimal_parts(target.trim())
        .filter(|(coefficient, _)| *coefficient > 0)
        .ok_or(ConversionError::Invalid)?;
    let mut numerator = quantity
        .checked_mul(source_coefficient)
        .ok_or(ConversionError::Overflow)?;
    let mut denominator = target_coefficient;
    match target_scale.cmp(&source_scale) {
        std::cmp::Ordering::Greater => {
            numerator = scale_pow10(numerator, target_scale - source_scale)
                .ok_or(ConversionError::Overflow)?;
        }
        std::cmp::Ordering::Less => {
            denominator = scale_pow10(denominator, source_scale - target_scale)
                .ok_or(ConversionError::Overflow)?;
        }
        std::cmp::Ordering::Equal => {}
    }
    let divisor = greatest_common_divisor(numerator, denominator);
    numerator /= divisor;
    denominator /= divisor;
    let mut twos = 0usize;
    while denominator.is_multiple_of(2) {
        denominator /= 2;
        twos += 1;
    }
    let mut fives = 0usize;
    while denominator.is_multiple_of(5) {
        denominator /= 5;
        fives += 1;
    }
    if denominator != 1 {
        return Err(ConversionError::NonTerminating);
    }
    let scale = twos.max(fives);
    if twos < scale {
        numerator = numerator
            .checked_mul(checked_pow(2, scale - twos).ok_or(ConversionError::Overflow)?)
            .ok_or(ConversionError::Overflow)?;
    }
    if fives < scale {
        numerator = numerator
            .checked_mul(checked_pow(5, scale - fives).ok_or(ConversionError::Overflow)?)
            .ok_or(ConversionError::Overflow)?;
    }
    Ok(format_decimal(numerator, scale))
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

fn cells(row: ElementRef<'_>) -> Vec<ElementRef<'_>> {
    row.child_elements()
        .filter(|cell| matches!(cell.value().name(), "td" | "th"))
        .collect()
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
        (self.target_unit == unit && multiply(&self.number, 1).is_some())
            .then_some(self.number.as_str())
    }
}

#[derive(Clone, Copy)]
struct HeaderColumns {
    group: usize,
    unit: usize,
    ratio: usize,
    main: usize,
    disabled: usize,
}

fn unique_column(cells: &[String], name: &str) -> Result<Option<usize>, ()> {
    let mut found = None;
    for (index, cell) in cells.iter().enumerate() {
        if cell == name {
            if found.is_some() {
                return Err(());
            }
            found = Some(index);
        }
    }
    Ok(found)
}

fn header_columns(cells: &[String]) -> Result<Option<HeaderColumns>, ()> {
    if !["单位分组", "单位", "换算比例"]
        .iter()
        .all(|name| cells.iter().any(|cell| cell == name))
    {
        return Ok(None);
    }
    let group = unique_column(cells, "单位分组")?.ok_or(())?;
    let unit = unique_column(cells, "单位")?.ok_or(())?;
    let ratio = unique_column(cells, "换算比例")?.ok_or(())?;
    let main = unique_column(cells, "采购主单位")?.ok_or(())?;
    let disabled = unique_column(cells, "停用")?.ok_or(())?;
    Ok(Some(HeaderColumns {
        group,
        unit,
        ratio,
        main,
        disabled,
    }))
}

fn flag(cell: ElementRef<'_>) -> Option<bool> {
    match cell_text(cell).as_str() {
        "是" => Some(true),
        "" | "否" => Some(false),
        _ => None,
    }
}

struct UnitEntry {
    ratio: RatioCell,
    main: bool,
    disabled: bool,
}

struct QuantityGroup {
    base: String,
    target: String,
    units: HashMap<String, UnitEntry>,
}

impl QuantityGroup {
    fn factor(&self, unit: &str) -> Option<&str> {
        let entry = self.units.get(unit)?;
        (!entry.disabled).then_some(())?;
        if unit == self.base {
            return (entry.ratio.target_unit.is_empty()
                && multiply(&entry.ratio.number, 1).as_deref() == Some("1"))
            .then_some("1");
        }
        entry.ratio.number_for(&self.base)
    }
}

fn quantity_group(html: &str, base: &str) -> Option<QuantityGroup> {
    let page = Html::parse_document(html);
    let tables = Selector::parse("table").ok()?;
    let rows = Selector::parse(
        ":scope > tr, :scope > tbody > tr, :scope > thead > tr, :scope > tfoot > tr",
    )
    .ok()?;
    let mut group = None;
    for table in page.select(&tables) {
        let entries: Vec<Vec<ElementRef<'_>>> = table.select(&rows).map(cells).collect();
        let mut header = None;
        for (index, row) in entries.iter().enumerate() {
            let texts = row.iter().map(|cell| cell_text(*cell)).collect::<Vec<_>>();
            if let Some(columns) = header_columns(&texts).ok()? {
                if header.is_some() {
                    return None;
                }
                header = Some((index, columns));
            }
        }
        let Some((header_index, columns)) = header else {
            continue;
        };
        if group.is_some() {
            return None;
        }
        let mut units = HashMap::new();
        for row in entries.iter().skip(header_index + 1) {
            if row
                .get(columns.group)
                .map(|cell| cell_text(*cell))
                .as_deref()
                != Some("数量组")
            {
                if row.iter().any(|cell| cell_text(*cell) == "数量组") {
                    return None;
                }
                continue;
            }
            if row.len() != entries[header_index].len()
                || row.iter().chain(&entries[header_index]).any(|cell| {
                    ["colspan", "rowspan"]
                        .iter()
                        .any(|attr| cell.attr(attr).is_some_and(|value| value != "1"))
                })
            {
                return None;
            }
            let unit = cell_text(*row.get(columns.unit)?);
            let ratio = RatioCell::parse(*row.get(columns.ratio)?);
            let main = flag(*row.get(columns.main)?)?;
            let disabled = flag(*row.get(columns.disabled)?)?;
            if unit.is_empty()
                || units
                    .insert(
                        unit,
                        UnitEntry {
                            ratio,
                            main,
                            disabled,
                        },
                    )
                    .is_some()
            {
                return None;
            }
        }
        let base_entry = units.get(base)?;
        if base_entry.disabled
            || !base_entry.ratio.target_unit.is_empty()
            || multiply(&base_entry.ratio.number, 1).as_deref() != Some("1")
        {
            return None;
        }
        for (unit, entry) in &units {
            if entry.disabled || unit == base {
                continue;
            }
            entry.ratio.number_for(base)?;
        }
        let mut mains = units
            .iter()
            .filter(|(_, entry)| entry.main && !entry.disabled)
            .map(|(unit, _)| unit.clone());
        let target = mains
            .next()
            .or_else(|| (units.len() == 1).then(|| base.to_owned()))?;
        if mains.next().is_some() {
            return None;
        }
        group = Some(QuantityGroup {
            base: base.to_owned(),
            target,
            units,
        });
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
) -> super::Result<()> {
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
                .ok_or_else(|| {
                    problem("数量组缺失、重复、含停用单位，或采购主单位/基本单位倍率不唯一")
                })?;
            entry.insert(group);
        }
        let group = &groups[&product.id];
        let source_ratio = group
            .factor(unit)
            .ok_or_else(|| problem("开单单位缺失、已停用或换算比例无效"))?;
        let target_ratio = group
            .factor(&group.target)
            .ok_or_else(|| problem("采购主单位缺失、已停用或换算比例无效"))?;
        let converted = convert_quantity(line.quantity, source_ratio, target_ratio).map_err(
            |error| match error {
                ConversionError::Invalid => problem("换算比例或数量无效"),
                ConversionError::NonTerminating => {
                    problem("换算结果不是有限小数，无法无损写入 4637")
                }
                ConversionError::Overflow => problem("换算比例或数量超出范围"),
            },
        )?;
        line.base_quantity = Some(converted);
        line.base_unit_name = Some(group.target.clone());
        line.purchase_main_quantity = true;
    }
    Ok(())
}

pub(super) fn validate_snapshot(lines: &[Line], enabled: bool) -> super::Result<bool> {
    if lines
        .iter()
        .all(|line| line.base_quantity.is_none() && !line.purchase_main_quantity)
    {
        return Ok(false);
    }
    if !enabled {
        return Err(Error::conflict(
            "订单已留存常用单位数量，请恢复合同明细 4637 映射后重试",
        ));
    }
    for line in lines {
        if line.purchase_main_quantity
            && line
                .base_unit_name
                .as_deref()
                .is_none_or(|name| name.trim().is_empty())
        {
            return Err(Error::conflict("订单缺少采购主单位名称，请核对原单"));
        }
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

pub(super) fn verify(rows: &[DetailRowWrite], saved: &BTreeMap<i64, &Value>) -> super::Result<()> {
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

    const PAGE: &str = r#"<table><tr class="top"><td><div>单位分组</div></td><td><div>单位</div></td><td><div>换算比例</div></td><td><div>采购主单位</div></td><td><div>停用</div></td><td>ignored</td></tr><tr><td>数量组</td><td class="red"><div>包</div></td><td><div>1.000000</div></td><td></td><td></td><td>ignored</td></tr><tr><td>数量组</td><td><div>件</div></td><td><div>20.000000<font>包</font></div></td><td>是</td><td></td><td>ignored</td></tr></table>"#;

    fn page(rows: &str) -> String {
        format!(
            "<table><tr><td>单位分组</td><td>单位</td><td>换算比例</td><td>采购主单位</td><td>停用</td></tr>{rows}</table>"
        )
    }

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
    fn page_parser_uses_purchase_main_unit_and_exact_decimal_ratio() {
        let parsed = quantity_group(PAGE, "包").unwrap();
        assert_eq!(parsed.target, "件");
        assert_eq!(parsed.factor("包"), Some("1"));
        assert_eq!(parsed.factor("件"), Some("20.000000"));
        let convert = |quantity, group: &QuantityGroup| {
            convert_quantity(
                quantity,
                group.factor("包").unwrap(),
                group.factor("件").unwrap(),
            )
            .unwrap()
        };
        assert_eq!(convert(200, &parsed), "10");
        assert_eq!(convert(201, &parsed), "10.05");
        assert_eq!(convert(20, &parsed), "1");
        let ten_per_piece = quantity_group(&PAGE.replace("20.000000", "10.000000"), "包").unwrap();
        assert_eq!(convert(200, &ten_per_piece), "20");
        assert_eq!(convert(15, &ten_per_piece), "1.5");
        assert_eq!(
            convert_quantity(
                20,
                ten_per_piece.factor("件").unwrap(),
                ten_per_piece.factor("件").unwrap()
            )
            .unwrap(),
            "20"
        );
        assert_eq!(parsed.target, "件");
        assert_eq!(
            multiply("0.333333333333", 2).as_deref(),
            Some("0.666666666666")
        );
        assert_eq!(
            multiply("2.123456789123", 1).as_deref(),
            Some("2.123456789123")
        );
        assert_eq!(
            convert_quantity(200, "1", "12"),
            Err(ConversionError::NonTerminating)
        );
        assert_eq!(convert_quantity(24, "1", "12").as_deref(), Ok("2"));
        assert_eq!(convert_quantity(1, "1", "4").as_deref(), Ok("0.25"));
        assert_eq!(convert_quantity(3, "1", "4").as_deref(), Ok("0.75"));
    }

    #[test]
    fn parser_uses_header_names_unique_enabled_main_and_single_unit() {
        let reordered = r#"<table><tr><td>停用</td><td>采购主单位</td><td>换算比例</td><td>单位</td><td>单位分组</td><td>部门</td></tr>
            <tr><td></td><td>是</td><td>1</td><td>个</td><td>数量组</td><td>基础价格</td></tr></table>"#;
        let single = quantity_group(reordered, "个").unwrap();
        assert_eq!(single.target, "个");
        assert_eq!(single.factor("个"), Some("1"));
        assert_eq!(convert_quantity(7, "1", "1").as_deref(), Ok("7"));

        let active = page(
            "<tr><td>数量组</td><td>包</td><td>1</td><td></td><td></td></tr>\
             <tr><td>数量组</td><td>件</td><td>10 包</td><td></td><td>是</td></tr>\
             <tr><td>数量组</td><td>箱</td><td>100 包</td><td>是</td><td></td></tr>",
        );
        let group = quantity_group(&active, "包").unwrap();
        assert_eq!(group.target, "箱");
        assert!(group.factor("件").is_none());

        let no_main = page(
            "<tr><td>数量组</td><td>包</td><td>1</td><td></td><td></td></tr>\
             <tr><td>数量组</td><td>件</td><td>10 包</td><td></td><td></td></tr>",
        );
        assert!(quantity_group(&no_main, "包").is_none());
        let shifted = no_main.replace("<td>数量组</td><td>件", "<td></td><td>数量组</td><td>件");
        assert!(quantity_group(&shifted, "包").is_none());
        let two_mains = page(
            "<tr><td>数量组</td><td>包</td><td>1</td><td></td><td></td></tr>\
             <tr><td>数量组</td><td>件</td><td>10 包</td><td>是</td><td></td></tr>\
             <tr><td>数量组</td><td>箱</td><td>100 包</td><td>是</td><td></td></tr>",
        );
        assert!(quantity_group(&two_mains, "包").is_none());
        let disabled_main = page(
            "<tr><td>数量组</td><td>包</td><td>1</td><td></td><td></td></tr>\
             <tr><td>数量组</td><td>件</td><td>10 包</td><td>是</td><td>是</td></tr>",
        );
        assert!(quantity_group(&disabled_main, "包").is_none());
        let no_main_header =
            page("<tr><td>数量组</td><td>包</td><td>1</td><td></td><td></td></tr>")
                .replace("<td>采购主单位</td>", "<td>单位</td>");
        assert!(quantity_group(&no_main_header, "包").is_none());
        let without_disabled = r#"<table><tr><td>单位分组</td><td>单位</td><td>换算比例</td><td>采购主单位</td></tr>
            <tr><td>数量组</td><td>包</td><td>1</td><td></td></tr>
            <tr><td>数量组</td><td>件</td><td>10 包</td><td>是</td></tr></table>"#;
        assert!(quantity_group(without_disabled, "包").is_none());
        assert_eq!(
            quantity_group(&reordered.replace("是", ""), "个")
                .unwrap()
                .target,
            "个"
        );
        assert!(quantity_group(&reordered.replace("<td></td>", "<td>未知</td>"), "个").is_none());
        assert!(
            quantity_group(&PAGE.replace("<td>是</td>", "<td>是</td><td></td>"), "包").is_none()
        );
    }

    #[test]
    fn ratio_and_complete_unit_are_distinct_even_when_unit_starts_with_digits() {
        let page = PAGE
            .replace('包', "箱")
            .replace("20.000000<font>箱", "2<font>10箱");
        let converted = |html: &str, base: &str| {
            let group = quantity_group(html, base)?;
            multiply(group.factor("件")?, 3)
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
        let rows = "<tr><td>数量组<td>箱<td>1<td><td></tr>
                    <tr><td>数量组<td>件<td>2箱<td>是<td></tr>";
        let table = page(rows);
        let group = quantity_group(&table, "箱").unwrap();
        let ratio = group.factor("件").unwrap();
        assert_eq!(multiply(ratio, 3).as_deref(), Some("6"));

        let footer = "<tfoot><tr><td>数量组<td>件<td>9箱<td><td></tr></tfoot>";
        let with_footer = format!(
            "{}{footer}</table>",
            table.strip_suffix("</table>").unwrap()
        );
        assert!(quantity_group(&with_footer, "箱").is_none());
    }

    #[test]
    fn page_parser_rejects_empty_alert_duplicate_group_and_wrong_base_ratio() {
        assert!(quantity_group("<script>alert(1)</script>", "包").is_none());
        assert!(quantity_group(&PAGE.replace("1.000000", "2.000000"), "包").is_none());
        assert!(quantity_group(&format!("{PAGE}{PAGE}"), "包").is_none());
        assert!(quantity_group(&PAGE.replace("件", "包"), "包").is_none());
        assert!(quantity_group(&PAGE.replace("<div>采购主单位</div>", ""), "包").is_none());
        assert!(quantity_group(&PAGE.replace("采购主单位", "单位"), "包").is_none());
        for bad in ["", "0", "-1", "0.00", "1e9", "0.5.5", "NaN", "1包", "1."] {
            assert!(multiply(bad, 2).is_none(), "{bad}");
        }
        assert!(multiply(&u128::MAX.to_string(), 2).is_none());
        let zero_ratio = PAGE.replace("20.000000", "0");
        assert!(quantity_group(&zero_ratio, "包").is_none());
        let disabled_base = PAGE.replace(
            "<td><div>1.000000</div></td><td></td><td></td>",
            "<td><div>1.000000</div></td><td></td><td>是</td>",
        );
        assert!(quantity_group(&disabled_base, "包").is_none());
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
