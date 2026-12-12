use super::{Duration, NaiveDate, decimal};
use roxmltree::{Document, Node};
use std::collections::HashMap;

type FormatResult<T> = std::result::Result<T, &'static str>;

#[derive(Clone, Debug, PartialEq)]
enum Kind {
    General,
    Text,
    Number,
    Zeros(usize),
    Percent,
    Date,
    DateTime,
    Time,
}

#[derive(Clone)]
struct NumberFormat(Vec<FormatResult<Kind>>);

pub(super) struct Styles {
    formats: HashMap<u32, FormatResult<NumberFormat>>,
    cells: Vec<FormatResult<u32>>,
    columns: Vec<(usize, usize, FormatResult<usize>)>,
    present: bool,
    conflict: bool,
}

fn direct<'a, 'input>(node: Node<'a, 'input>, name: &str) -> Option<Node<'a, 'input>> {
    node.children().find(|child| child.has_tag_name(name))
}

fn index(value: Option<&str>) -> FormatResult<usize> {
    value
        .ok_or("缺少样式引用，请改用文本填写")?
        .parse()
        .map_err(|_| "样式索引无效，请改用文本填写")
}

fn number_format(node: Node<'_, '_>) -> FormatResult<u32> {
    node.attribute("numFmtId")
        .unwrap_or("0")
        .parse()
        .map_err(|_| "数字格式引用无效，请改用文本填写")
}

impl Styles {
    pub(super) fn new(styles: &Document<'_>, sheet: &Document<'_>, present: bool) -> Self {
        let root = styles.root_element();
        let conflict = ["numFmts", "cellXfs", "cellStyleXfs"].iter().any(|name| {
            root.children()
                .filter(|node| node.has_tag_name(*name))
                .count()
                > 1
        }) || sheet
            .root_element()
            .children()
            .filter(|node| node.has_tag_name("cols"))
            .count()
            > 1;
        let mut formats = HashMap::new();
        if let Some(custom) = direct(root, "numFmts") {
            for node in custom.children().filter(|node| node.has_tag_name("numFmt")) {
                if let Ok(id) = number_format(node) {
                    let parsed = node
                        .attribute("formatCode")
                        .ok_or("缺少自定义数字格式，请改用文本填写")
                        .and_then(parse_format);
                    if formats.insert(id, parsed).is_some() {
                        formats.insert(id, Err("数字格式编号重复，请改用文本填写"));
                    }
                }
            }
        }
        let parents: Vec<_> = direct(root, "cellStyleXfs")
            .into_iter()
            .flat_map(|node| node.children().filter(|node| node.has_tag_name("xf")))
            .map(number_format)
            .collect();
        let cells = direct(root, "cellXfs")
            .into_iter()
            .flat_map(|node| node.children().filter(|node| node.has_tag_name("xf")))
            .map(|node| match node.attribute("applyNumberFormat") {
                None | Some("1" | "true") => number_format(node),
                Some("0" | "false") => parents
                    .get(index(node.attribute("xfId"))?)
                    .copied()
                    .unwrap_or(Err("父样式引用不存在，请改用文本填写")),
                _ => Err("样式应用标志无效，请改用文本填写"),
            })
            .collect();
        let columns = direct(sheet.root_element(), "cols")
            .into_iter()
            .flat_map(|node| node.children().filter(|node| node.has_tag_name("col")))
            .filter(|node| node.attribute("style").is_some())
            .map(|node| {
                let start = index(node.attribute("min")).unwrap_or(0);
                let end = index(node.attribute("max")).unwrap_or(usize::MAX);
                (start, end, index(node.attribute("style")))
            })
            .collect();
        Self {
            formats,
            cells,
            columns,
            present,
            conflict,
        }
    }

    fn effective(&self, cell: Node<'_, '_>, row: Node<'_, '_>, column: usize) -> FormatResult<u32> {
        if self.conflict {
            return Err("样式定义重复且有歧义，请改用文本填写");
        }
        let selected = if cell.attribute("s").is_some() {
            Some(index(cell.attribute("s"))?)
        } else if matches!(row.attribute("customFormat"), Some("1" | "true")) {
            Some(index(row.attribute("s"))?)
        } else {
            let mut selected = None;
            for (start, end, style) in &self.columns {
                if *start == 0 || *start > *end || *end > 16384 {
                    return Err("列样式范围无效，请改用文本填写");
                }
                if *start <= column + 1 && column < *end {
                    let style = (*style)?;
                    if selected.is_some_and(|previous| previous != style) {
                        return Err("列样式重叠且冲突，请改用文本填写");
                    }
                    selected = Some(style);
                }
            }
            selected
        };
        if !self.present && selected.is_none() {
            return Ok(0);
        }
        self.cells
            .get(selected.unwrap_or(0))
            .copied()
            .unwrap_or(Err("单元格样式引用不存在，请改用文本填写"))
    }

    pub(super) fn convert(
        &mut self,
        cell: Node<'_, '_>,
        row: Node<'_, '_>,
        column: usize,
        raw: &str,
        date1904: bool,
    ) -> FormatResult<String> {
        let id = self.effective(cell, row, column)?;
        let format = self.formats.entry(id).or_insert_with(|| builtin(id));
        let format = format.as_ref().map_err(|message| *message)?;
        convert_number(raw, column, format, date1904)
    }
}

fn builtin(id: u32) -> FormatResult<NumberFormat> {
    let kind = match id {
        0 => Kind::General,
        1 => Kind::Zeros(1),
        2..=4 => Kind::Number,
        9 | 10 => Kind::Percent,
        14..=17 => Kind::Date,
        22 => Kind::DateTime,
        18..=21 | 45..=47 => Kind::Time,
        49 => Kind::Text,
        _ => return Err("未知或地区相关数字格式，请改用文本填写"),
    };
    Ok(NumberFormat(vec![Ok(kind)]))
}

fn parse_format(code: &str) -> FormatResult<NumberFormat> {
    if code.len() > 1024 {
        return Err("数字格式过长，请改用文本填写");
    }
    let mut sections = vec![String::new()];
    let mut quoted = false;
    let mut bracket = false;
    let mut consumed = false;
    for character in code.chars() {
        if consumed {
            sections.last_mut().unwrap().push(character);
            consumed = false;
            continue;
        }
        if !quoted && !bracket && matches!(character, '\\' | '_' | '*') {
            consumed = true;
        } else if !bracket && character == '"' {
            quoted = !quoted;
        } else if !quoted && character == '[' {
            if bracket {
                return Err("数字格式方括号不完整，请改用文本填写");
            }
            bracket = true;
        } else if !quoted && character == ']' {
            if !bracket {
                return Err("数字格式方括号不完整，请改用文本填写");
            }
            bracket = false;
        } else if !quoted && !bracket && character == ';' {
            if sections.len() == 4 {
                return Err("数字格式超过四段，请改用文本填写");
            }
            sections.push(String::new());
            continue;
        }
        sections.last_mut().unwrap().push(character);
    }
    if quoted || bracket || consumed {
        return Err("数字格式结构不完整，请改用文本填写");
    }
    for section in &sections {
        let mut chars = section.chars().peekable();
        while let Some(character) = chars.next() {
            if character == '"' {
                for character in chars.by_ref() {
                    if character == '"' {
                        break;
                    }
                }
            } else if matches!(character, '\\' | '_' | '*') {
                chars.next();
            } else if character == '[' {
                let directive: String = chars
                    .by_ref()
                    .take_while(|character| *character != ']')
                    .collect();
                if directive.contains(['<', '>', '=']) {
                    return Err("不支持条件数字格式，请改用文本填写");
                }
            }
        }
    }
    Ok(NumberFormat(
        sections.iter().map(|section| classify(section)).collect(),
    ))
}

fn classify(section: &str) -> FormatResult<Kind> {
    if section.trim().is_empty() {
        return Err("数字格式命中隐藏段，请改用文本填写");
    }
    let mut semantic = String::new();
    let mut literals = String::new();
    let mut elapsed = false;
    let mut chars = section.chars().peekable();
    while let Some(character) = chars.next() {
        match character {
            '"' => {
                for character in chars.by_ref() {
                    if character == '"' {
                        break;
                    }
                    literals.push(character);
                }
            }
            '\\' => {
                let escaped = chars.next().ok_or("数字格式转义不完整，请改用文本填写")?;
                if matches!(escaped, '-' | '+' | '(' | ')') {
                    semantic.push(escaped);
                } else {
                    literals.push(escaped);
                }
            }
            '_' | '*' => {
                chars.next().ok_or("数字格式填充不完整，请改用文本填写")?;
            }
            '[' => {
                let directive: String = chars
                    .by_ref()
                    .take_while(|character| *character != ']')
                    .collect();
                let directive = directive.to_ascii_lowercase();
                if matches!(directive.as_str(), "h" | "hh" | "m" | "mm" | "s" | "ss") {
                    elapsed = true;
                    semantic.push('h');
                } else if !matches!(
                    directive.as_str(),
                    "black" | "blue" | "cyan" | "green" | "magenta" | "red" | "white" | "yellow"
                ) {
                    return Err("未知数字格式指令，请改用文本填写");
                }
            }
            _ => semantic.push(character),
        }
    }
    if literals.contains('%') {
        return Err("百分号为显示文字而非百分比，请改用文本填写");
    }
    let semantic = semantic.trim().to_ascii_lowercase();
    let simple = semantic
        .trim_start_matches(['+', '-'])
        .trim_start_matches('(')
        .trim_end_matches(')');
    if simple == "general" && literals.trim().is_empty() {
        return Ok(Kind::General);
    }
    if simple == "@" && literals.trim().is_empty() {
        return Ok(Kind::Text);
    }
    let temporal = semantic.contains(['y', 'd', 'h', 's', ':'])
        || semantic.contains("mmm")
        || semantic.contains("m/")
        || semantic.contains("/m");
    if temporal {
        if !literals
            .chars()
            .all(|character| "年月日时分秒-/: .T".contains(character))
        {
            return Err("日期格式含不支持的文字，请改用文本填写");
        }
        let clock = elapsed || semantic.contains(['h', 's', ':']) || semantic.contains("am/pm");
        let calendar = semantic.contains(['y', 'd'])
            || semantic.contains("mmm")
            || (!clock && semantic.contains('m'));
        let stripped = semantic.replace("am/pm", "").replace("a/p", "");
        if !stripped
            .chars()
            .all(|character| "ymdhs-/: .0".contains(character))
        {
            return Err("日期时间格式不受支持，请改用文本填写");
        }
        if semantic.contains('%') {
            return Err("日期与百分比格式混合，请改用文本填写");
        }
        return Ok(match (calendar, clock) {
            (true, true) => Kind::DateTime,
            (true, false) => Kind::Date,
            _ => Kind::Time,
        });
    }
    if !literals.trim().is_empty() {
        return Err("数字格式含不支持的单位或文字，请改用文本填写");
    }
    let percent_count = simple.chars().filter(|character| *character == '%').count();
    if percent_count > 1 {
        return Err("不支持多重百分比，请改用文本填写");
    }
    let number = if percent_count == 1 {
        simple
            .strip_suffix('%')
            .ok_or("百分比格式不受支持，请改用文本填写")?
    } else {
        simple
    };
    if number.is_empty() {
        return Err("数字格式不受支持，请改用文本填写");
    }
    let (whole, fraction) = number.split_once('.').unwrap_or((number, ""));
    if !fraction
        .chars()
        .all(|character| matches!(character, '0' | '#'))
        || (number.contains('.') && fraction.is_empty())
    {
        return Err("小数格式不受支持，请改用文本填写");
    }
    let integer =
        whole == "#,##0" || (!whole.is_empty() && whole.chars().all(|character| character == '0'));
    if !integer {
        return Err("数字格式不受支持，请改用文本填写");
    }
    if percent_count == 1 {
        return Ok(Kind::Percent);
    }
    if !number.contains('.') && whole.bytes().all(|byte| byte == b'0') {
        return Ok(Kind::Zeros(whole.len()));
    }
    Ok(Kind::Number)
}

fn convert_number(
    raw: &str,
    column: usize,
    format: &NumberFormat,
    date1904: bool,
) -> FormatResult<String> {
    let number = decimal(raw, 0).ok_or("数字无效，请改用文本填写")?;
    let zero = number == "0";
    let negative = number.starts_with('-') && !zero;
    let section = match format.0.len() {
        1 => 0,
        2 => usize::from(negative),
        _ if zero => 2,
        _ => usize::from(negative),
    };
    let kind = format.0[section].as_ref().map_err(|message| *message)?;
    match kind {
        Kind::Time => return Err("不能填写时间或时长，请按本列用途改填文本或数字"),
        Kind::Date | Kind::DateTime => {
            if !matches!(column, 17 | 18 | 25 | 26) {
                return Err("本列不能填写日期，请改用文本或数字填写");
            }
            let serial = number
                .parse::<i64>()
                .map_err(|_| "日期须为整日，不能包含非午夜时间，请改用YYYY-MM-DD文本填写")?;
            let valid = if date1904 {
                (0..=2_957_003).contains(&serial)
            } else {
                (1..=2_958_465).contains(&serial) && serial != 60
            };
            if !valid {
                return Err("日期序列超出支持范围，请改用YYYY-MM-DD文本填写");
            }
            let base = if date1904 {
                NaiveDate::from_ymd_opt(1904, 1, 1)
            } else {
                NaiveDate::from_ymd_opt(1899, 12, 31)
            }
            .unwrap();
            let days = if !date1904 && serial > 60 {
                serial - 1
            } else {
                serial
            };
            return base
                .checked_add_signed(Duration::days(days))
                .map(|day| day.to_string())
                .ok_or("日期超出支持范围，请改用文本填写");
        }
        Kind::Percent => {
            return if column == 4 {
                decimal(raw, 2).ok_or("百分比无效，请改用文本填写")
            } else {
                Err("本列不能填写百分比，请按本列单位填写数字或文本")
            };
        }
        _ => {}
    }
    if matches!(column, 17 | 18 | 25 | 26) {
        return Err("日期列不能填写普通数字，请改用YYYY-MM-DD文本填写");
    }
    if matches!(column, 9 | 10 | 12) {
        if !matches!(kind, Kind::General | Kind::Text | Kind::Zeros(_))
            || negative
            || number.contains('.')
            || number.len() > 15
        {
            return Err("编号须为最多15位非负整数或文本，请按文本填写以保留前导零");
        }
        return match kind {
            Kind::Zeros(width) if *width > 100 => Err("编号补零格式最多100位，请改用文本填写"),
            Kind::Zeros(width) => Ok(format!("{number:0>width$}")),
            _ => Ok(number),
        };
    }
    if !matches!(column, 3..=6 | 8 | 16 | 23 | 24) {
        return Err("名称、单位和选项须按文本填写，请将单元格改为文本");
    }
    if matches!(column, 5 | 6 | 23) && number.contains('.') {
        return Err("数量或次数须为整数，请按整数填写");
    }
    if matches!(column, 16 | 24) && !matches!(number.as_str(), "0" | "1") {
        return Err("启用列只支持0或1，请改填是或否文本");
    }
    Ok(number)
}

#[cfg(test)]
pub(super) fn numeric(
    raw: &str,
    column: usize,
    id: u32,
    code: Option<&str>,
    date1904: bool,
) -> Option<String> {
    let format = match code {
        Some(code) => parse_format(code),
        None => builtin(id),
    }
    .ok()?;
    convert_number(raw, column, &format, date1904).ok()
}
