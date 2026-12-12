use super::{AppState, Error, MAX_CSV_BYTES, MAX_ROWS, Result, batch};
use axum::{
    Json,
    body::Bytes,
    extract::{State, rejection::BytesRejection},
    http::{StatusCode, header},
    response::{IntoResponse, Response},
};
use chrono::{Duration, NaiveDate};
use roxmltree::{Document, Node};
use rust_xlsxwriter::{DataValidation, Format, Workbook};
use serde_json::json;
use std::{
    collections::HashSet,
    io::{Cursor, Read},
};

const COLUMNS: [&str; 27] = batch::combined::COLUMNS;
const MAX_XLSX_BYTES: usize = 2 * 1024 * 1024;
const MAX_XML_BYTES: u64 = 8 * 1024 * 1024;
const MAX_EXPANDED_BYTES: u64 = 32 * 1024 * 1024;
static PARSERS: tokio::sync::Semaphore = tokio::sync::Semaphore::const_new(2);

pub(crate) async fn template_xlsx(
    _: batch::ImportAccount,
    State(state): State<AppState>,
) -> Result<Response> {
    let types = crate::rebate_types::types(&mut *state.db.acquire().await?).await?;
    let names: Vec<_> = types.into_iter().map(|item| item.name).collect();
    let bytes = template_bytes(&names)?;
    Ok((
        [
            (
                header::CONTENT_TYPE,
                "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
            ),
            (
                header::CONTENT_DISPOSITION,
                "attachment; filename=\"customer-policies-import.xlsx\"",
            ),
            (header::CACHE_CONTROL, "no-store"),
        ],
        bytes,
    )
        .into_response())
}

pub(crate) async fn parse_xlsx(
    _: batch::ImportAccount,
    body: std::result::Result<Bytes, BytesRejection>,
) -> Result<Json<serde_json::Value>> {
    let bytes = body.map_err(|_| Error::bad("Excel 文件最大 2 MiB，请上传原始 .xlsx 文件"))?;
    let permit = PARSERS.try_acquire().map_err(|_| {
        Error(
            StatusCode::TOO_MANY_REQUESTS,
            "Excel 解析繁忙，请稍后重试".into(),
        )
    })?;
    let csv = tokio::task::spawn_blocking(move || {
        let _permit = permit;
        convert(&bytes)
    })
    .await
    .map_err(|_| {
        Error(
            StatusCode::INTERNAL_SERVER_ERROR,
            "Excel 文件解析失败".into(),
        )
    })??;
    Ok(Json(json!({"csv": csv})))
}

fn template_bytes(types: &[String]) -> Result<Vec<u8>> {
    let mut workbook = Workbook::new();
    let sheet = workbook.add_worksheet();
    sheet.set_name("导入表")?;
    sheet.set_freeze_panes(1, 3)?;
    sheet.set_row_height(0, 42)?;
    let text = Format::new().set_num_format("@");
    for (column, title) in COLUMNS.iter().enumerate() {
        let column = column as u16;
        let color = match column {
            3..=4 | 13..=18 => "#DDEBF7",
            5..=7 | 11..=12 | 19..=26 => "#E2F0D9",
            8 => "#FFF2CC",
            _ => "#E7E6E6",
        };
        let format = Format::new()
            .set_bold()
            .set_text_wrap()
            .set_background_color(color);
        sheet.write_string_with_format(0, column, *title, &format)?;
        sheet.set_column_width(column, if column < 2 { 24 } else { 19 })?;
        sheet.set_column_format(column, &text)?;
    }
    for (column, options, custom, message) in [
        (
            2,
            vec!["件", "包", "全部单位"],
            true,
            "销售单位：常用件、包，也可输入商品档案其他合法单位。全部单位表示不固定单位；请核对预检显示的适用范围。",
        ),
        (
            7,
            vec!["件", "包", "默认单位"],
            true,
            "赠品单位：可输入赠品档案其他合法单位；默认单位随赠品档案，不能填全部单位。",
        ),
        (
            14,
            vec!["客户指定商品", "客户全部商品", "客户类别"],
            false,
            "留空默认客户指定商品；客户全部商品和客户类别只支持正常返利比例。",
        ),
        (
            16,
            vec!["是", "否"],
            false,
            "可留空；空白沿用现有规则状态，新规则默认启用。",
        ),
        (
            19,
            vec!["指定客户", "所有客户"],
            false,
            "可留空，默认指定客户。",
        ),
        (
            20,
            vec!["按本页档位赠送", "不自动搭赠"],
            false,
            "可留空，默认按本页档位赠送；不自动搭赠时清空档位各列。",
        ),
        (
            22,
            vec!["达标只赠一次", "每满门槛赠一次"],
            false,
            "可留空；修改现有档位请核对预检结果。",
        ),
        (
            24,
            vec!["是", "否"],
            false,
            "可留空；空白沿用现有规则状态，新规则默认启用。",
        ),
    ] {
        let validation = DataValidation::new()
            .allow_list_strings(&options)?
            .ignore_blank(true)
            .show_error_message(!custom)
            .set_input_title("填写说明（允许留空）")?
            .set_input_message(message)?
            .set_error_title("请选择下拉选项")?
            .set_error_message("请使用下拉选项或清空此格，详细规则见填写说明页。")?;
        sheet.add_data_validation(1, column, MAX_ROWS as u32, column, &validation)?;
    }
    if !types.is_empty() {
        let validation = DataValidation::new()
            .allow_list_formula(format!("='返利选项'!$A$1:$A${}", types.len()).as_str().into())
            .ignore_blank(true).set_input_title("返利种类")?
            .set_input_message("按下载时的配置提供选项；留空为正常返利。配置变更后请重新下载，导入以预检时配置为准。")?;
        sheet.add_data_validation(1, 13, MAX_ROWS as u32, 13, &validation)?;
        let options = workbook.add_worksheet();
        options.set_name("返利选项")?;
        for (row, name) in types.iter().enumerate() {
            options.write_string(row as u32, 0, name)?;
        }
        options.set_hidden(true);
    }
    let help = workbook.add_worksheet();
    help.set_name("填写说明")?;
    help.set_column_width(0, 110)?;
    let notes = [
        "仅导入名为「导入表」的工作表；第1行27列名称与顺序不可改。第2至1001行为数据区，中间空行保留原行号。",
        "蓝色为返利，绿色为搭赠，黄色为运费，灰色为档案标识。只填写需要的政策，空白与显式0不同；0运费/0返利均有效。",
        "客户和商品填名称或编号，两个都填时须指向同一档案。本模板不包含真实客户或完整客户资料。",
        "销售单位常用件、包，也可手填档案其他合法单位；全部单位表示不固定销售单位。赠品单位可选默认单位，不能选全部单位。请核对预检适用范围。",
        "返利比例填写2.5表示2.5%，也支持Excel百分比单元格2.5%；定额返利和比例每行只填一种，金额单位为元。",
        "返利种类来自下载时本系统配置，留空默认正常返利；客户全部商品、客户类别只支持正常返利比例。",
        "返利启用、搭赠启用可选是/否，空白沿用已有状态，新规则默认启用。日期填写YYYY-MM-DD，截止日含当天；填写不限以清除已有日期。",
        "自动搭赠安排：按本页档位赠送/不自动搭赠；赠送方式：达标只赠一次/每满门槛赠一次；次数上限填整数或不限。",
        "编号列已设文本以保留前导零；请勿先按数字输入长编号。不得包含公式、合并单元格或换行，公式请复制并粘贴为值。",
        "文件最大2 MiB，解压内容最大32 MiB、单个文件8 MiB，最多256个内部文件；转换CSV最大512 KiB，最多1000数据行。",
        "上传只转换，不保存规则。须继续预检并确认；覆盖范围、单位、档位和日期以原有CSV预检结果为准。",
        "虚构示例页仅说明填法，不会被导入。请勿将模拟名称当作真实档案。",
    ];
    for (row, note) in notes.iter().enumerate() {
        help.write_string(row as u32, 0, *note)?;
    }
    let example = workbook.add_worksheet();
    example.set_name("虚构示例（不导入）")?;
    for (column, title) in COLUMNS.iter().enumerate() {
        example.write_string(0, column as u16, *title)?;
        example.set_column_width(column as u16, 19)?;
    }
    for (row, values) in [
        vec![
            (0, "虚构甲商贸"),
            (1, "虚构点心"),
            (2, "包"),
            (3, "1.25"),
            (5, "10"),
            (6, "1"),
            (7, "默认单位"),
            (8, "0.50"),
            (9, "00001"),
            (10, "00002"),
        ],
        vec![
            (0, "虚构乙商贸"),
            (1, "虚构点心"),
            (2, "件"),
            (4, "2.5"),
            (8, "0"),
            (9, "00003"),
        ],
    ]
    .iter()
    .enumerate()
    {
        for (column, value) in values {
            example.write_string(row as u32 + 1, *column, *value)?;
        }
    }
    Ok(workbook.save_to_buffer()?)
}

fn invalid() -> Error {
    Error::bad("Excel 文件无效或不受支持，请使用模板保存为 .xlsx 后重试")
}

fn cell_error(row: usize, column: usize, message: &str) -> Error {
    let name = COLUMNS.get(column).copied().unwrap_or("模板之外");
    Error::bad(&format!(
        "Excel 第 {row} 行第 {} 列（{name}）：{message}",
        column + 1
    ))
}

fn xml(archive: &mut zip::ZipArchive<Cursor<&[u8]>>, name: &str) -> Result<String> {
    let mut entry = archive.by_name(name).map_err(|_| invalid())?;
    let mut text = String::new();
    entry
        .by_ref()
        .take(MAX_XML_BYTES + 1)
        .read_to_string(&mut text)
        .map_err(|_| invalid())?;
    if text.len() as u64 > MAX_XML_BYTES {
        return Err(invalid());
    }
    Ok(text)
}

fn document(text: &str) -> Result<Document<'_>> {
    Document::parse_with_options(
        text,
        roxmltree::ParsingOptions {
            nodes_limit: 200_000,
            ..Default::default()
        },
    )
    .map_err(|_| invalid())
}

fn child_text(node: Node<'_, '_>, tag: &str) -> String {
    node.descendants()
        .filter(|node| node.has_tag_name(tag))
        .filter_map(|node| node.text())
        .collect()
}

fn coordinate(reference: &str) -> Option<(usize, usize)> {
    let split = reference.find(|ch: char| ch.is_ascii_digit())?;
    let (letters, digits) = reference.split_at(split);
    if letters.is_empty() || !letters.bytes().all(|ch| ch.is_ascii_uppercase()) {
        return None;
    }
    let mut column = 0usize;
    for letter in letters.bytes() {
        column = column
            .checked_mul(26)?
            .checked_add((letter - b'A' + 1) as usize)?;
    }
    let row = digits.parse::<usize>().ok()?;
    if row == 0 || column == 0 {
        return None;
    }
    Some((row, column - 1))
}

fn decimal(raw: &str, shift: i32) -> Option<String> {
    let (mantissa, exponent) = raw.split_once(['e', 'E']).unwrap_or((raw, "0"));
    let exponent = exponent.parse::<i32>().ok()?.checked_add(shift)?;
    let negative = mantissa.starts_with('-');
    let mantissa = mantissa.strip_prefix(['-', '+']).unwrap_or(mantissa);
    let (whole, fraction) = mantissa.split_once('.').unwrap_or((mantissa, ""));
    let digits = format!("{whole}{fraction}");
    if digits.is_empty()
        || !digits.bytes().all(|byte| byte.is_ascii_digit())
        || !(-100..=100).contains(&exponent)
    {
        return None;
    }
    let position = (whole.len() as i32).checked_add(exponent)?;
    let value = if position <= 0 {
        format!("0.{}{digits}", "0".repeat((-position) as usize))
    } else if position as usize >= digits.len() {
        format!("{digits}{}", "0".repeat(position as usize - digits.len()))
    } else {
        format!(
            "{}.{}",
            &digits[..position as usize],
            &digits[position as usize..]
        )
    };
    let value = if value.contains('.') {
        value.trim_end_matches('0').trim_end_matches('.')
    } else {
        &value
    };
    let value = value.trim_start_matches('0');
    let value = if value.is_empty() {
        "0".to_owned()
    } else if value.starts_with('.') {
        format!("0{value}")
    } else {
        value.to_owned()
    };
    Some(format!(
        "{}{value}",
        if negative && value != "0" { "-" } else { "" }
    ))
}

fn convert(bytes: &[u8]) -> Result<String> {
    if bytes.len() > MAX_XLSX_BYTES {
        return Err(Error::bad("Excel 文件最大 2 MiB"));
    }
    let mut archive = zip::ZipArchive::new(Cursor::new(bytes)).map_err(|_| invalid())?;
    if archive.len() > 256 {
        return Err(Error::bad("Excel 文件内部文件过多，最多256个"));
    }
    let mut total = 0u64;
    let mut names = HashSet::new();
    for index in 0..archive.len() {
        let entry = archive.by_index(index).map_err(|_| invalid())?;
        total = total.checked_add(entry.size()).ok_or_else(invalid)?;
        if entry.size() > MAX_XML_BYTES || total > MAX_EXPANDED_BYTES {
            return Err(Error::bad(
                "Excel 解压内容过大，单个文件最大8 MiB，合计最大32 MiB",
            ));
        }
        let name = entry.name().map_err(|_| invalid())?;
        if !names.insert(name.to_string())
            || name.starts_with('/')
            || name.contains("..")
            || name.contains('\\')
            || name.ends_with("vbaProject.bin")
        {
            return Err(invalid());
        }
    }
    let content = xml(&mut archive, "[Content_Types].xml")?;
    let content = document(&content)?;
    if !content.descendants().any(|node| {
        node.attribute("ContentType")
            == Some("application/vnd.openxmlformats-officedocument.spreadsheetml.sheet.main+xml")
    }) {
        return Err(invalid());
    }
    let workbook = xml(&mut archive, "xl/workbook.xml")?;
    let workbook = document(&workbook)?;
    let date1904 = workbook.descendants().any(|node| {
        node.has_tag_name("workbookPr") && matches!(node.attribute("date1904"), Some("1" | "true"))
    });
    let sheets: Vec<_> = workbook
        .descendants()
        .filter(|node| node.has_tag_name("sheet") && node.attribute("name") == Some("导入表"))
        .collect();
    if sheets.len() != 1 {
        return Err(Error::bad(
            "Excel 必须包含唯一的「导入表」工作表，第1行须为模板27列",
        ));
    }
    let id = sheets[0]
        .attributes()
        .find(|attr| attr.name() == "id")
        .ok_or_else(invalid)?
        .value();
    let relationships = xml(&mut archive, "xl/_rels/workbook.xml.rels")?;
    let relationships = document(&relationships)?;
    let relationship = relationships
        .descendants()
        .find(|node| node.has_tag_name("Relationship") && node.attribute("Id") == Some(id))
        .ok_or_else(invalid)?;
    if relationship.attribute("TargetMode").is_some()
        || !relationship
            .attribute("Type")
            .is_some_and(|kind| kind.ends_with("/worksheet"))
    {
        return Err(invalid());
    }
    let target = relationship.attribute("Target").ok_or_else(invalid)?;
    let path = if let Some(path) = target.strip_prefix("/xl/") {
        format!("xl/{path}")
    } else {
        format!("xl/{target}")
    };
    if path.contains("..") || path.contains('\\') {
        return Err(invalid());
    }
    let shared_xml = if names.contains("xl/sharedStrings.xml") {
        xml(&mut archive, "xl/sharedStrings.xml")?
    } else {
        "<sst/>".into()
    };
    let shared_doc = document(&shared_xml)?;
    let strings: Vec<_> = shared_doc
        .descendants()
        .filter(|node| node.has_tag_name("si"))
        .map(|node| child_text(node, "t"))
        .collect();
    let styles_xml = if names.contains("xl/styles.xml") {
        xml(&mut archive, "xl/styles.xml")?
    } else {
        "<styleSheet/>".into()
    };
    let styles_doc = document(&styles_xml)?;
    let styles: Vec<_> = styles_doc
        .descendants()
        .find(|node| node.has_tag_name("cellXfs"))
        .into_iter()
        .flat_map(|node| node.children().filter(|node| node.has_tag_name("xf")))
        .map(|node| {
            node.attribute("numFmtId")
                .unwrap_or("0")
                .parse::<u32>()
                .map_err(|_| invalid())
        })
        .collect::<Result<_>>()?;
    let sheet_xml = xml(&mut archive, &path)?;
    let sheet = document(&sheet_xml)?;
    if sheet
        .descendants()
        .any(|node| node.has_tag_name("mergeCell"))
    {
        return Err(Error::bad("Excel 导入表不支持合并单元格，请取消合并"));
    }
    let mut rows = vec![vec![String::new(); COLUMNS.len()]; MAX_ROWS + 1];
    let mut seen = HashSet::new();
    let mut last = 1;
    let mut decoded_bytes = 0usize;
    for cell in sheet.descendants().filter(|node| node.has_tag_name("c")) {
        let (row, column) =
            coordinate(cell.attribute("r").ok_or_else(invalid)?).ok_or_else(invalid)?;
        let parent = cell
            .parent()
            .filter(|node| node.has_tag_name("row"))
            .ok_or_else(invalid)?;
        if parent
            .attribute("r")
            .and_then(|value| value.parse::<usize>().ok())
            != Some(row)
        {
            return Err(cell_error(
                row,
                column,
                "单元格行号与所在行不一致，请重新保存文件",
            ));
        }
        if !seen.insert((row, column)) {
            return Err(cell_error(row, column, "重复的单元格"));
        }
        if cell.children().any(|node| node.has_tag_name("f")) {
            return Err(cell_error(row, column, "不支持公式，请复制并粘贴为值"));
        }
        let raw = child_text(cell, "v");
        let style = cell
            .attribute("s")
            .map(|value| value.parse::<usize>().map_err(|_| invalid()))
            .transpose()?;
        let format_id = match style {
            Some(index) => *styles.get(index).ok_or_else(invalid)?,
            None => 0,
        };
        let custom_format = styles_doc
            .descendants()
            .find(|node| {
                node.has_tag_name("numFmt")
                    && node
                        .attribute("numFmtId")
                        .and_then(|id| id.parse::<u32>().ok())
                        == Some(format_id)
            })
            .and_then(|node| node.attribute("formatCode"));
        let mut value = match cell.attribute("t").unwrap_or("n") {
            "s" => strings
                .get(
                    raw.parse::<usize>()
                        .map_err(|_| cell_error(row, column, "文本索引无效"))?,
                )
                .ok_or_else(invalid)?
                .clone(),
            "inlineStr" => child_text(cell, "t"),
            "str" => raw,
            "d" if matches!(column, 17 | 18 | 25 | 26) => {
                let day = raw
                    .strip_suffix("T00:00:00")
                    .or_else(|| raw.strip_suffix("T00:00:00Z"))
                    .unwrap_or(&raw);
                NaiveDate::parse_from_str(day, "%Y-%m-%d")
                    .map_err(|_| cell_error(row, column, "日期须为YYYY-MM-DD且不含时间"))?
                    .to_string()
            }
            "n" if raw.is_empty() => String::new(),
            "n" => numeric(&raw, column, format_id, custom_format, date1904)
                .ok_or_else(|| cell_error(row, column, "数字、日期或格式有歧义，请改用文本填写"))?,
            _ => {
                return Err(cell_error(
                    row,
                    column,
                    "不支持错误值或布尔单元格，请按模板填写文本或数字",
                ));
            }
        };
        if column == 4
            && let Some(percent) = value.strip_suffix('%')
        {
            value = decimal(percent, 0)
                .ok_or_else(|| cell_error(row, column, "百分比无效，请填写2.5或2.5%"))?;
        }
        if value.is_empty() {
            continue;
        }
        decoded_bytes = decoded_bytes.checked_add(value.len()).ok_or_else(invalid)?;
        if decoded_bytes > MAX_CSV_BYTES {
            return Err(Error::bad("Excel 转换后的 CSV 最大 512 KiB，请分批导入"));
        }
        if row > MAX_ROWS + 1 {
            return Err(cell_error(
                row,
                column,
                "每次最多导入1000数据行，请移至第2至1001行",
            ));
        }
        if column >= COLUMNS.len() {
            return Err(cell_error(row, column, "超出模板27列，请删除多余内容"));
        }
        if value.chars().any(char::is_control) {
            return Err(cell_error(
                row,
                column,
                "不支持换行或控制字符，请在单个单元格内填写",
            ));
        }
        rows[row - 1][column] = value;
        last = last.max(row);
    }
    for (column, expected) in COLUMNS.iter().enumerate() {
        if rows[0][column] != *expected {
            return Err(cell_error(
                1,
                column,
                "列名或顺序与模板不一致，请重新下载模板",
            ));
        }
    }
    let mut writer = csv::WriterBuilder::new()
        .terminator(csv::Terminator::Any(b'\n'))
        .from_writer(Vec::new());
    for row in rows.iter().take(last) {
        writer.write_record(row).map_err(|_| invalid())?;
    }
    let csv = writer.into_inner().map_err(|_| invalid())?;
    if csv.len() > MAX_CSV_BYTES {
        return Err(Error::bad("Excel 转换后的 CSV 最大 512 KiB，请分批导入"));
    }
    String::from_utf8(csv).map_err(|_| invalid())
}

fn numeric(
    raw: &str,
    column: usize,
    format_id: u32,
    format: Option<&str>,
    date1904: bool,
) -> Option<String> {
    if format.is_some_and(|format| {
        format.contains('%') && (format.contains('"') || format.contains('\\'))
    }) {
        return None;
    }
    let percent = matches!(format_id, 9 | 10) || format.is_some_and(|format| format.contains('%'));
    let date = matches!(format_id, 14..=17 | 22 | 27..=36 | 50..=58)
        || format.is_some_and(|format| {
            let lower = format.to_ascii_lowercase();
            lower.contains('y') && lower.contains('d')
        });
    if percent {
        return (column == 4).then(|| decimal(raw, 2)).flatten();
    }
    if date {
        if !matches!(column, 17 | 18 | 25 | 26) {
            return None;
        }
        let serial = decimal(raw, 0)?.parse::<i64>().ok()?;
        if !(0..=2_958_465).contains(&serial) || (!date1904 && serial == 60) {
            return None;
        }
        let base = if date1904 {
            NaiveDate::from_ymd_opt(1904, 1, 1)?
        } else {
            NaiveDate::from_ymd_opt(1899, 12, 31)?
        };
        let days = if !date1904 && serial > 60 {
            serial - 1
        } else {
            serial
        };
        return Some(base.checked_add_signed(Duration::days(days))?.to_string());
    }
    let number = decimal(raw, 0)?;
    if matches!(column, 9 | 10 | 12) {
        if number.contains('.') || number.trim_start_matches('-').len() > 15 {
            return None;
        }
        if let Some(format) =
            format.filter(|format| !format.is_empty() && format.bytes().all(|byte| byte == b'0'))
        {
            return Some(format!("{number:0>width$}", width = format.len().min(100)));
        }
        if !matches!(format_id, 0 | 1 | 49) && format != Some("General") && format != Some("@") {
            return None;
        }
    }
    Some(number)
}

#[cfg(test)]
#[path = "policy_import_xlsx_tests.rs"]
mod tests;
