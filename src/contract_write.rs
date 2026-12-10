use super::{
    AppState, ContractHeader, Error, Identity, Line, Result, Snapshot, catalog,
    check_contract_manager, contract_payload, line_rebate_cents, local_time, read_order,
    visible_order,
};
use axum::{
    Json,
    extract::{Path, State},
    http::StatusCode,
};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

/// 智邦合同明细「业务类型」自定义字段（原点实例）。OpenAPI 会静默忽略它，
/// 只能经 Bridge 复现老版「合同修改」页保存。
pub(super) const BUSINESS_TYPE_DBNAME: &str = "sysIcusIInheritIdIidI4102";

/// 冻结逐行计划的存储版本号：`submitted_line_plan` JSON 的 `version` 字段。
/// 版本不识别、计划与报文行数/编号不一致时按冲突处理，禁止外部写入。
pub(super) const CONTRACT_WRITE_PLAN_VERSION: i64 = 1;

/// 旧记录只有 submitted_payload、没有冻结计划时的兼容规则：从冻结报文
/// 原样重建一个「无标记、无逐行严格期望」的计划壳（version 1）。报文里
/// 有什么就用什么，不猜写映射期望；配对与核对退回报文锚定口径。
/// 恢复回查的判定预览（定稿 §4）：读取冻结计划并尝试按报文重放配对结论。
/// 返回 `Ok(None)` 表示计划完整可自动核对；`Ok(Some(reason))` 表示存在已知
/// 冻结标记缺失或补写歧义，显式确认仍可用但要人工补填；`Err(())` 表示计划
/// 无法识别或与报文不一致，恢复被阻断。只读，不做外部写入。
pub(super) fn plan_recovery_preview(
    raw_plan: &str,
) -> std::result::Result<Option<&'static str>, ()> {
    let Ok(plan) = serde_json::from_str::<ContractWritePlanV1>(raw_plan) else {
        return Err(());
    };
    if plan.version != CONTRACT_WRITE_PLAN_VERSION {
        return Err(());
    }
    // 有计划且版本可识别：标记缺失/补写歧义属于逐行字段，恢复入口本身
    // 总是可用（逐行核对在确认请求内重新执行）；这里只区分提示文案。
    let unmarked = plan
        .lines
        .iter()
        .filter(|line| line.intro.generated_marker.is_none())
        .count();
    if unmarked > 0 {
        Ok(Some(
            "部分行缺少冻结行标记，确认后请在智邦逐行核对业务类型与优惠政策",
        ))
    } else {
        Ok(None)
    }
}

pub(super) fn plan_from_frozen_payload(payload: &Value) -> Result<ContractWritePlanV1> {
    let rows = payload
        .get("contractList")
        .and_then(Value::as_array)
        .ok_or_else(|| Error::conflict("冻结的合同报文缺少明细，无法安全核对"))?;
    let lines = rows
        .iter()
        .enumerate()
        .map(|(index, row)| ContractLinePlan {
            position: index + 1,
            row_key: None,
            source: "legacy".into(),
            identity_key: String::new(),
            intro: PlannedIntro {
                original: clean_text(&row["Intro"]).unwrap_or_default().to_owned(),
                generated_marker: None,
                sent: clean_text(&row["Intro"]).unwrap_or_default().to_owned(),
            },
            add: row.clone(),
            strict: Vec::new(),
            bridge: BridgeIntent::default(),
        })
        .collect();
    Ok(ContractWritePlanV1 {
        version: CONTRACT_WRITE_PLAN_VERSION,
        lines,
        return_revision: 0,
    })
}

/// 只经 Bridge 补写、绝不能进入 `contract/add` 报文明细的逻辑键。
///
/// 智邦 OpenAPI 对 4102（业务类型）与 4089（优惠政策）是静默忽略；但对单件/合计运费、
/// 单件/合计返利和运费支付方式不是忽略，而是直接抛 NRE（生产实测 `Code 500`
/// 「未将对象引用设置到对象的实例。」，78 字节，23ms）。因此这些列只能由
/// Bridge 老版「合同修改」页按 dbname 补写，add 报文中一律剔除。
///
/// 新增同类“仅 Bridge”列时，把它加到这里，并在 `DetailFields::bridge_only_field`
/// 里补上逻辑键到配置键的映射；不要只改写入列表。
const BRIDGE_ONLY_DETAIL_KEYS: [&str; 7] = [
    "freight_unit",
    "freight_total",
    "rebate_unit",
    "rebate_total",
    "freight_pay_mode",
    // 4089「优惠政策」已改为单行文本，但 contract/add 仍会静默丢弃所有
    // sysIcusIInheritIdIidI* 明细列，只能经 Bridge 合同修改页补写。
    "discount_policy",
    // 4023「物流公司」：整单一个值逐行写入，同样只能经 Bridge 合同修改页补写。
    "logistics_company",
];

/// 保存新配置时的严格错误：Bridge 合同修改页要求每行业务类型非空。
const BRIDGE_BUSINESS_TYPE_ERROR: &str = "配置了返利/运费等 Bridge 补写明细列，但明细业务类型未映射到 sysIcusIInheritIdIidI4102；\
     请同时配置 detail_fields.business_type，否则 Bridge 会拒绝整批明细补写";

/// 启动加载旧配置时的降级告警：先让服务起起来，跳过 Bridge 明细补写，等管理员修复。
pub(super) const BRIDGE_BUSINESS_TYPE_WARNING: &str = "智邦合同明细配置不完整：已配置返利/运费等 Bridge 补写列，但业务类型未映射到 sysIcusIInheritIdIidI4102；\
     当前配置下将跳过 Bridge 明细补写，请到「智邦高级设置」补配 detail_fields.business_type 后重启";

const EMBEDDED_DEFAULTS_INVALID: &str =
    "内置合同默认配置无效：请检查 zhibang-contract-defaults.json 的必需字段与票种表";

#[derive(Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
struct HeaderFields {
    department: Option<String>,
    salesperson: Option<String>,
    /// 合同头业务类型已从产品口径移除：保留字段只为旧配置可反序列化，
    /// 不再写入合同、不再做回读告警。
    #[serde(default, rename = "business_type")]
    _business_type: Option<String>,
    recipient: Option<String>,
    recipient_phone: Option<String>,
}

/// 经 Bridge 补写的单行明细：业务类型为必填（Bridge 页面模型要求），其余列按需。
#[derive(Debug)]
pub(super) struct DetailRowWrite {
    pub row_id: i64,
    pub business_type: String,
    pub fields: std::collections::BTreeMap<String, String>,
}

/// 冻结逐行计划的单行严格期望：映射后的智邦键 → 期望值与比较口径。
/// `expected` 与 `absent` 至少一个成立：有值时按 `cents`/`text` 比较，
/// 无期望值（映射了但本次没写）按既定兼容规则放空项。
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq)]
pub(super) struct StrictExpectation {
    pub field: String,
    /// 数值型期望（分）：税率、优惠、积分、辅助数量等用整数分口径比较。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub cents: Option<i64>,
    /// 文本型期望：仓库、库位、出库方式、含税标记等按 trim 后文本比较。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub text: Option<String>,
    /// `true` 表示本行该键「映射了但没写值」：回读为空/缺键均按未写处理，
    /// 回读到实值反而拒绝（不能拿别行的值冒充本行）。
    #[serde(default)]
    pub absent: bool,
}

impl StrictExpectation {
    /// 与回读值比较：口径与现有严格校验一致（数值按分、文本按 trim）。
    fn matches_value(&self, actual: Option<&Value>) -> bool {
        if let Some(expected) = self.cents {
            return actual.and_then(catalog::hundredths) == Some(expected);
        }
        if let Some(expected) = &self.text {
            if actual.is_none() || actual.is_some_and(is_blank_value) {
                return false;
            }
            // 回读可能是数字/布尔/文本（含税标记 1、"1"、true、"是"）：数字读法
            // 优先，再按 trim 文本比较。
            let as_number = actual
                .and_then(catalog::integer)
                .map(|value| value.to_string());
            return as_number.as_deref() == Some(expected.as_str())
                || actual.and_then(clean_text) == Some(expected.as_str());
        }
        // absent：回读为空或缺键都算「未写」，与预期一致；实值反而拒绝。
        actual.is_none_or(is_blank_value)
    }
}

/// 冻结逐行计划的单行 Bridge 写值意图：dbname → 记录值（两位小数文本/名称）。
/// 保存请求与回读检查都从同一份值投影，返利零值保持 `"0.00"`。
#[derive(Clone, Debug, Serialize, Deserialize, Default, PartialEq)]
pub(super) struct BridgeIntent {
    /// 业务类型（4102，经专用参数补写）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub business_type: Option<String>,
    /// 按原 dbname 的其余补写字段（4089/4023/4090–4093/4088）。
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    pub fields: std::collections::BTreeMap<String, String>,
}

/// 冻结逐行计划的单行 `Intro` 三段：原始业务备注、系统生成标记、最终发送值。
#[derive(Clone, Debug, Serialize, Deserialize, Default, PartialEq)]
pub(super) struct PlannedIntro {
    /// 原始业务备注（contract_line_intro 的输出，未加标记前）。
    #[serde(default)]
    pub original: String,
    /// 本行被冻结报文追加的系统标记（如「〔开单行 002〕」）；无标记为 None。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub generated_marker: Option<String>,
    /// 实际写入合同报文的最终 Intro（original + marker）。
    #[serde(default)]
    pub sent: String,
}

/// 冻结逐行计划的单行：预览、发送、标记、配对、严格核对、Bridge 补写、
/// 告警共用的同一份期望。`add` 是本行实际发 OpenAPI 的字段（不含 Bridge-only
/// 列，`Intro` 已含标记），`strict` 是绑定到行的逐行严格期望，`bridge` 是
/// 经 Bridge 补写的实际写值意图。
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq)]
pub(super) struct ContractLinePlan {
    /// 1-based 合同报文行号（冻结 payload 中 contractList 的序号）。
    pub position: usize,
    /// 快照行标识；旧快照无 row_key 时为 None（用冻结行号代替）。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub row_key: Option<String>,
    /// 行来源：input（输入行）/ manual_gift（手工赠送）/ rule_gift（规则搭赠）。
    pub source: String,
    /// 可回读行身份：商品编码、单位名称、数量、含税单价分、型号、票据类型，
    /// 用 \u{1} 连接的稳定文本；禁止拼浮点。
    pub identity_key: String,
    pub intro: PlannedIntro,
    /// 本行实际发 OpenAPI 的字段（排除 Bridge-only 列）。
    pub add: Value,
    /// 期望的逐行严格字段（含税标记/税率/优惠/辅助/仓库/库位/出库/积分）。
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub strict: Vec<StrictExpectation>,
    /// 经 Bridge 补写的实际写值意图；无映射字段时为空。
    #[serde(default)]
    pub bridge: BridgeIntent,
}

/// 冻结逐行计划（版本化）：与 submitted_payload 同事务写入、同条件清除。
/// 失败重试读冻结 payload 与冻结计划；当前字段映射、规则、备注、开关都不重推。
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq)]
pub(super) struct ContractWritePlanV1 {
    pub version: i64,
    pub lines: Vec<ContractLinePlan>,
    /// 冻结时订单的 return_revision（待审核/已审核确认版本）。
    pub return_revision: i64,
}

impl ContractWritePlanV1 {
    pub(super) fn parse(raw: &str) -> Result<Option<Self>> {
        if raw.trim().is_empty() {
            return Ok(None);
        }
        let plan: Self = serde_json::from_str(raw).map_err(|_| {
            Error::conflict("冻结的合同逐行计划版本无法识别，请人工核对智邦合同后重试")
        })?;
        if plan.version != CONTRACT_WRITE_PLAN_VERSION {
            return Err(Error::conflict(
                "冻结的合同逐行计划版本无法识别，请人工核对智邦合同后重试",
            ));
        }
        Ok(Some(plan))
    }

    /// 校验计划与冻结报文一致：行数、行号、Intro 必须一一对应，否则禁止外部写入。
    pub(super) fn check_against_payload_public(&self, payload: &Value) -> Result<()> {
        self.check_against_payload(payload)
    }

    /// 校验计划与冻结报文一致：行数、行号、Intro 必须一一对应，否则禁止外部写入。
    fn check_against_payload(&self, payload: &Value) -> Result<()> {
        let rows = payload
            .get("contractList")
            .and_then(Value::as_array)
            .ok_or_else(|| Error::conflict("冻结的合同报文缺少明细，无法安全核对"))?;
        if rows.len() != self.lines.len() {
            return Err(Error::conflict(
                "冻结的合同逐行计划与报文行数不一致，请人工核对智邦合同后重试",
            ));
        }
        for (line, row) in self.lines.iter().zip(rows) {
            if line.position == 0 || line.position > self.lines.len() {
                return Err(Error::conflict(
                    "冻结的合同逐行计划行号非法，请人工核对智邦合同后重试",
                ));
            }
            let sent = clean_text(&row["Intro"]).unwrap_or_default();
            if sent != line.intro.sent {
                return Err(Error::conflict(
                    "冻结的合同逐行计划与报文备注不一致，请人工核对智邦合同后重试",
                ));
            }
        }
        Ok(())
    }
}

/// 行级建议性字段的数据来源：由 contract_payload 按快照组装。
pub(super) struct DetailContext<'a> {
    /// 整单运费承担方式（freight_pay_mode）。
    pub freight_mode: Option<&'a str>,
    /// 行级返利（分）：按快照返利口径计算；搭赠行为 None。
    pub line_rebate_cents: Option<i64>,
    /// 整单物流公司名称（4023）：送货时来自智邦档案，自提为 None；
    /// 合同明细每行写同一个值。
    pub logistics_company: Option<&'a str>,
}

/// Bridge 明细保存里被跳过或需留意的列：列名写错时没有这条信息，回读只会
/// 剩下「键缺失」这种模糊告警。参数是 `Catalog::save_contract_detail_rows`
/// 返回的 report 本身（`{"saved":true,"notes":[...]}`），不是外层信封。
pub(super) fn bridge_skip_notes(report: &Value) -> Vec<String> {
    report
        .get("notes")
        .and_then(Value::as_array)
        .into_iter()
        .flatten()
        .filter_map(Value::as_str)
        .map(str::to_owned)
        .collect()
}

/// 金额（分）转两位小数文本；纯整数运算，不经过浮点。
fn cents_text(cents: i64) -> String {
    let sign = if cents < 0 { "-" } else { "" };
    let abs = cents.unsigned_abs();
    format!("{sign}{}.{:02}", abs / 100, abs % 100)
}

/// 单件金额（分）：总额 ÷ 数量，四舍五入到分；`quantity` 必须大于 0。
pub(super) fn unit_cents(total_cents: i64, quantity: i64) -> i64 {
    let sign = if total_cents < 0 { -1 } else { 1 };
    let abs = total_cents.abs();
    sign * ((abs + quantity / 2) / quantity)
}

/// 合同明细 Intro：来源前缀（「手工赠送」/「搭赠」）+ 政策只出现一次，用户
/// 的真实备注接在后面。开单写合同与回读配对共用同一口径。
pub(super) fn contract_line_intro(settings: Option<&Settings>, line: &Line) -> String {
    if !line.gift {
        return line.note.trim().to_owned();
    }
    let prefix = if line.is_manual_gift() {
        "手工赠送"
    } else {
        settings.map(Settings::gift_intro_prefix).unwrap_or("搭赠")
    };
    gift_intro(prefix, line.policy.as_deref(), &line.note)
}

/// 合同明细 Intro：来源前缀 + 政策只出现一次，用户的真实备注接在后面。
///
/// 规则搭赠行的快照 `note` 固定是「搭赠｜<政策>」（见 `calculate()`），整段
/// 塞进 Intro 会把前缀和政策写两遍；手工赠送行的备注也可能被用户写成
/// 「手工赠送…」。两种情况都先剥掉备注里自带的来源前缀。行上没有政策、
/// 备注里却写了「前缀｜政策」时沿用备注的政策。
/// 首次提交前为合同明细建立可回读身份：同一商品编码、单位、数量、价格的
/// 多行若备注相同但写回内容不同，就在 `Intro` 末尾追加本次报文的行号标记
/// （例如「〔开单行 002〕」）。标记写入冻结报文后不再变化，重试沿用原报文，
/// 因此详情换序也能按备注精确配对。无法构造唯一身份时返回可操作的 400。
/// 行身份键：商品编码、单位名称、数量、含税单价分、可回读型号、票据类型，
/// 用 \u{1} 连接的稳定文本；数值都是整数口径，禁止拼浮点。
fn line_identity_key(line: &Line, invoice_type: &str) -> String {
    let model = line
        .model
        .as_deref()
        .map(str::trim)
        .unwrap_or_default()
        .to_owned();
    [
        line.code.trim().to_owned(),
        line.unit.trim().to_owned(),
        line.quantity.to_string(),
        line.price_cents.to_string(),
        model,
        invoice_type.trim().to_owned(),
    ]
    .join("\u{1}")
}

/// 行来源标签：输入行 / 手工赠送 / 规则搭赠。
fn line_source_label(line: &Line) -> &'static str {
    if line.is_manual_gift() {
        "manual_gift"
    } else if line.gift {
        "rule_gift"
    } else {
        "input"
    }
}

/// 快照行的 add 投影（与 contract_payload 的逐行构造同口径）：
/// 核心字段 + 严格字段映射，不含 Bridge-only 列与 Intro。供标记分组的
/// 严格期望对比复用，保证「决定标记」与「冻结计划」用同一份推导。
fn plan_add_row(settings: &Settings, line: &Line, snapshot: &Snapshot) -> Value {
    let invoice_type = settings
        .invoice_name(&snapshot.header)
        .or(snapshot.header.invoice_type.as_deref())
        .unwrap_or_default();
    let mut item = json!({
        "ProductCode": line.code,
        "productUnitName": line.unit,
        "InvoiceTypeName": invoice_type,
        "Num": line.quantity,
        "Price": line.price_cents as f64 / 100.0,
        "Discount": 1,
        "Concessions": line.discount_cents as f64 / 100.0,
    });
    if let Some(model) = &line.model {
        item["ProductType"] = json!(model);
    }
    if let Some(rate) = snapshot.header.invoice_tax_rate {
        item["TaxRate"] = json!(rate);
        item["IsTax"] = json!(1);
    }
    let context = DetailContext {
        freight_mode: snapshot.freight_mode.as_deref(),
        line_rebate_cents: line_rebate_cents(snapshot, line),
        logistics_company: snapshot.logistics_company.as_deref(),
    };
    settings.fill_detail_fields(&mut item, line, &context);
    item
}

/// 从本行实际发 OpenAPI 的报文行提取逐行严格期望（定稿 §1 `strict`）：
/// 含税标记、税率、优惠、辅助单位/数量、仓库、库位、出库方式、积分。
/// 只规范化一次；区分「写了空值」（absent）与「写了实值」。
fn line_strict_expectations(settings: &Settings, add: &Value) -> Vec<StrictExpectation> {
    let mut expectations = Vec::new();
    let fields = &settings.detail_fields;
    let text_of = |value: &Value| -> Option<String> {
        clean_text(value)
            .filter(|text| !text.is_empty())
            .map(str::to_owned)
    };
    let cents_of = |value: &Value| -> Option<i64> { catalog::hundredths(value) };
    // 税率与含税标记：报文里有值才进入严格核对（老配置无税率时保持现状）。
    if let Some(rate) = add.get("TaxRate") {
        expectations.push(StrictExpectation {
            field: "taxRate".into(),
            cents: cents_of(rate),
            text: None,
            absent: cents_of(rate).is_none(),
        });
        // 含税标记是布尔/整数标志（1/"1"/true/"是"），不是金额：不能用分口
        // 径解析，否则 1 会被读成 100。报文缺省时按 plan_add_row 写入的 1 处理。
        let tax_flag = match add.get("IsTax") {
            Some(Value::String(text)) => text.trim().to_owned(),
            Some(Value::Bool(true)) => "1".to_owned(),
            Some(Value::Bool(false)) => "0".to_owned(),
            Some(value) => value.to_string(),
            None => "1".to_owned(),
        };
        expectations.push(StrictExpectation {
            field: "isTax".into(),
            cents: None,
            text: Some(tax_flag),
            absent: false,
        });
    }
    for (field, use_cents) in [
        (fields.auxiliary_unit.clone(), false),
        (fields.warehouse.clone(), false),
        (fields.storage_location.clone(), false),
        (fields.outbound_method.clone(), false),
        (fields.points.clone(), true),
        (fields.auxiliary_quantity.clone(), true),
    ] {
        let Some(field) = field else { continue };
        let value = add.get(&field);
        expectations.push(StrictExpectation {
            field,
            cents: use_cents.then(|| value.and_then(cents_of)).flatten(),
            text: (!use_cents).then(|| value.and_then(text_of)).flatten(),
            absent: value.is_none_or(is_absent_value),
        });
    }
    expectations
}

/// 首次提交的合同报文与冻结逐行计划一次构造：
/// 按身份键 + 原始 Intro 分组，仅组内 `strict` 或实际 Bridge 写值有差异时才加
/// 「〔开单行 NNN〕」精确后缀标记（定稿 §2）；标记能力未启用/超预算时返回
/// 可操作 400。构造成功返回带标记的报文和与之一一对应的版本化计划。
pub(super) fn build_contract_write_plan(
    settings: Option<&Settings>,
    payload: &mut Value,
    snapshot: &Snapshot,
) -> Result<ContractWritePlanV1> {
    let Some(rows) = payload
        .get_mut("contractList")
        .and_then(Value::as_array_mut)
    else {
        return Err(Error::conflict("合同报文缺少明细，请刷新后重新提交"));
    };
    if rows.len() != snapshot.lines.len() {
        return Err(Error::conflict(
            "合同明细行数与订单快照不一致，请刷新后重新提交",
        ));
    }
    let invoice_type = settings
        .and_then(|settings| settings.invoice_name(&snapshot.header).map(str::to_owned))
        .or_else(|| snapshot.header.invoice_type.clone())
        .unwrap_or_default();
    // 每行先记录原始业务备注（未加标记前的 Intro），这是配对的原文锚点。
    let originals: Vec<String> = rows
        .iter()
        .map(|row| clean_text(&row["Intro"]).unwrap_or_default().to_owned())
        .collect();
    // 按 identity_key + 原始 Intro 分组：组内写值意图完全一致时不加标记。
    let mut groups: std::collections::BTreeMap<(String, String), Vec<usize>> =
        std::collections::BTreeMap::new();
    for (index, line) in snapshot.lines.iter().enumerate() {
        let key = (
            line_identity_key(line, &invoice_type),
            originals[index].clone(),
        );
        groups.entry(key).or_default().push(index);
    }
    // 组内判断：严格字段（含税率/含税标记/优惠/辅助/仓库/库位/出库/积分）与
    // bridge（4102/4089/4090–4093/4088/4023 实际写值）任一有差异 → 整组加标记。
    // 设计定稿 §2：只对比 4090/4091 或 4089 不同同样触发，不能比较剔除
    // Bridge-only 列后的 add JSON。
    let group_differs = |indexes: &[usize]| -> bool {
        let Some(settings) = settings else {
            return false;
        };
        let first = indexes[0];
        indexes.iter().any(|&index| {
            let left = &snapshot.lines[first];
            let right = &snapshot.lines[index];
            let strict_left =
                line_strict_expectations(settings, &plan_add_row(settings, left, snapshot));
            let strict_right =
                line_strict_expectations(settings, &plan_add_row(settings, right, snapshot));
            strict_left != strict_right
                || settings.line_business_type(left) != settings.line_business_type(right)
                || settings.detail_bridge_values(left, snapshot)
                    != settings.detail_bridge_values(right, snapshot)
        })
    };
    let budget = settings.and_then(Settings::intro_marker_budget);
    let mut markers: std::collections::BTreeMap<usize, String> = std::collections::BTreeMap::new();
    for indexes in groups.values() {
        if indexes.len() < 2 || !group_differs(indexes) {
            continue;
        }
        // 需要标记但实例能力未启用：首次 add 前返回可操作 400，不写外部请求。
        let Some(limit) = budget else {
            let rows_text: Vec<String> = indexes
                .iter()
                .map(|index| format!("第 {} 行（{}）", index + 1, snapshot.lines[*index].code))
                .collect();
            return Err(Error::bad(&format!(
                "{}的合同明细无法区分，本实例尚未启用明细备注行标记。请为销售行填写不同备注，或为拆分赠品填写不同名称后重试",
                rows_text.join("、")
            )));
        };
        for index in indexes {
            let marker = format!("〔开单行 {:03}〕", index + 1);
            let combined = format!("{}{}", originals[*index], marker);
            let bytes = combined.len();
            if bytes > limit {
                let rows_text: Vec<String> = indexes
                    .iter()
                    .map(|index| format!("第 {} 行（{}）", index + 1, snapshot.lines[*index].code))
                    .collect();
                return Err(Error::bad(&format!(
                    "{}需要在智邦备注中加行标记，追加后超过本实例的明细备注上限。请缩短备注，或为两行填写不同的简短备注后重试",
                    rows_text.join("、")
                )));
            }
            markers.insert(*index, marker);
        }
    }
    // 冻结后的整合同检查：同键下最终 Intro（含标记）仍然相同 → 直接 400。
    // 冻结后的标记占用检查：需要标记的组内，用户备注已占用同组将要生成的
    // 精确标记文本（或组内两行加标记后完全相同）→ 无法构造可回读身份，400。
    // 等价重复行（组内 strict/bridge 全同、不加标记）不算冲突：配对时整组
    // 严格值一致，可等价配对（定稿 §2/§3.2）。
    {
        let mut seen: std::collections::BTreeMap<(String, String), usize> =
            std::collections::BTreeMap::new();
        for (index, line) in snapshot.lines.iter().enumerate() {
            let sent = match markers.get(&index) {
                Some(marker) => format!("{}{}", originals[index], marker),
                None => originals[index].clone(),
            };
            if let Some(previous) = seen.insert(
                (line_identity_key(line, &invoice_type), sent.clone()),
                index,
            ) && markers.contains_key(&previous)
            {
                let side = settings
                    .map(|settings| settings.line_business_type(line))
                    .unwrap_or_default();
                return Err(Error::bad(&format!(
                    "第 {} 行（{}）在智邦合同明细中无法区分（业务类型「{}」），请为两行填写不同的简短备注后重新提交",
                    index + 1,
                    line.code,
                    side
                )));
            }
        }
    }
    // 应用标记并逐行构造计划：add 行剔除 Bridge-only 列后冻结。
    let mut lines = Vec::with_capacity(snapshot.lines.len());
    for (index, row) in rows.iter_mut().enumerate() {
        let line = &snapshot.lines[index];
        let marker = markers.get(&index).cloned();
        let sent = match &marker {
            Some(marker) => format!("{}{}", originals[index], marker),
            None => originals[index].clone(),
        };
        row["Intro"] = json!(sent);
        let mut add = row.clone();
        if let Some(object) = add.as_object_mut() {
            for key in BRIDGE_ONLY_DETAIL_KEYS {
                if let Some(field) =
                    settings.and_then(|settings| settings.detail_fields.bridge_only_field(key))
                {
                    object.remove(field);
                }
                object.remove(key);
            }
            object.remove("sysIcusIInheritIdIidI4102");
        }
        let bridge = settings
            .map(|settings| {
                let values = settings.detail_bridge_values(line, snapshot);
                BridgeIntent {
                    business_type: settings
                        .bridges_business_type()
                        .then(|| settings.line_business_type(line)),
                    fields: values,
                }
            })
            .unwrap_or_default();
        let strict = settings
            .map(|settings| line_strict_expectations(settings, &add))
            .unwrap_or_default();
        lines.push(ContractLinePlan {
            position: index + 1,
            row_key: line.row_key.clone(),
            source: line_source_label(line).to_owned(),
            identity_key: line_identity_key(line, &invoice_type),
            intro: PlannedIntro {
                original: originals[index].clone(),
                generated_marker: marker,
                sent: sent.clone(),
            },
            add,
            strict,
            bridge,
        });
    }
    let plan = ContractWritePlanV1 {
        version: CONTRACT_WRITE_PLAN_VERSION,
        lines,
        return_revision: snapshot_return_revision(snapshot),
    };
    plan.check_against_payload(payload)?;
    Ok(plan)
}

/// 快照的订单修订号：旧快照缺省 0；只作冻结记录，恢复时比对当前订单。
fn snapshot_return_revision(snapshot: &Snapshot) -> i64 {
    snapshot.return_revision.unwrap_or(0)
}

/// 兼容入口：旧行为版标记预检。新实现直接构造完整计划后丢弃，
/// 保证预检失败路径（未启用/超预算/标记冲突）与真实提交一致。
pub(super) fn prepare_contract_detail_identity(
    settings: Option<&Settings>,
    payload: &mut Value,
    snapshot: &Snapshot,
) -> Result<()> {
    build_contract_write_plan(settings, payload, snapshot)?;
    Ok(())
}

pub(super) fn gift_intro(prefix: &str, policy: Option<&str>, note: &str) -> String {
    let note = note.trim();
    let (note_policy, note_tail) = split_source_prefix(prefix, policy, note);
    let policy = policy
        .map(str::trim)
        .filter(|policy| !policy.is_empty())
        .or(note_policy);
    let mut intro = match policy {
        Some(policy) => format!("{prefix}｜{policy}"),
        None => prefix.to_owned(),
    };
    let mut extra = String::new();
    // 备注里的政策与行上的政策不一致时保留备注原文，不丢信息。
    if let Some(note_policy) = note_policy.filter(|note_policy| Some(*note_policy) != policy) {
        extra.push_str(note_policy);
        if !note_tail.is_empty() {
            extra.push('；');
        }
    }
    extra.push_str(note_tail);
    if !extra.is_empty() {
        intro.push('；');
        intro.push_str(&extra);
    }
    intro
}

/// 从备注里剥掉来源标记，返回（备注里的政策, 其余备注）。
///
/// 只有真正的标记才算：「前缀」「前缀；备注」「前缀｜政策」。行上有政策时用
/// 完整的「前缀｜<政策>」匹配边界（政策自己可能含「；」），匹配不上才退回按
/// 第一个「；」拆；「搭赠品需单独装袋」这类只是以来源词开头的普通备注原样保留。
fn split_source_prefix<'a>(
    prefix: &str,
    policy: Option<&'a str>,
    note: &'a str,
) -> (Option<&'a str>, &'a str) {
    let Some(rest) = note.strip_prefix(prefix) else {
        return (None, note);
    };
    if rest.is_empty() {
        return (None, "");
    }
    // 「前缀；备注」：前缀单独作为来源标记。
    if let Some(tail) = rest.strip_prefix('；') {
        return (None, tail.trim());
    }
    let Some(rest) = rest.strip_prefix('｜') else {
        // 「搭赠品需单独装袋」这类只是以来源词开头的普通备注，原样保留。
        return (None, note);
    };
    if let Some(policy) = policy.map(str::trim).filter(|policy| !policy.is_empty())
        && let Some(tail) = rest.strip_prefix(policy)
    {
        if tail.is_empty() {
            return (Some(policy), "");
        }
        if let Some(tail) = tail.strip_prefix('；') {
            return (Some(policy), tail.trim());
        }
    }
    // 行上没政策，或备注里的政策与行上不一致：退回按第一个「；」拆。
    match rest.split_once('；') {
        Some((policy, tail)) => (Some(policy.trim()), tail.trim()),
        None => (Some(rest.trim()), ""),
    }
}

/// 单件返利与合计返利的偏差是否超出四舍五入可能造成的最大误差（数量 × 1 分）。
pub(super) fn rebate_advisory_mismatch(unit_cents: i64, quantity: i64, total_cents: i64) -> bool {
    (unit_cents * quantity - total_cents).abs() > quantity
}

/// 合同头是否真的记录了返利/运费，取决于 `ZHIBANG_CONTRACT_POLICY_FIELDS`；
/// 告警不能无条件保证「合同头已记录」。
fn header_recorded_text(header_mapped: bool) -> &'static str {
    if header_mapped {
        "已写入智邦合同头并在本系统记录"
    } else {
        "仅在本系统记录，合同头是否记录取决于合同策略字段配置"
    }
}

/// 单件/合计两列都未映射：明细不会写入，按实际合同头策略映射说明留痕位置。
fn unmapped_pair_warning(subject: &str, columns: &str, keys: &str, header_mapped: bool) -> String {
    format!(
        "智邦合同明细未映射{columns}列：该明细列不会写入智邦明细，本单{subject}{}；如需写入明细请配置 {keys}",
        header_recorded_text(header_mapped)
    )
}

/// 只缺其中一列：另一列虽已映射，但补写仍可能失败，不能保证它已落库。
fn unmapped_single_warning(
    subject: &str,
    column: &str,
    counterpart: &str,
    key: &str,
    header_mapped: bool,
) -> String {
    format!(
        "智邦合同明细未映射{column}列：该列不会写入智邦明细；本单{subject}{}，{counterpart}列已映射但补写/落库结果以订单回读告警为准；如需写入该列请配置 {key}",
        header_recorded_text(header_mapped)
    )
}

#[derive(Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
struct DetailFields {
    auxiliary_unit: Option<String>,
    auxiliary_quantity: Option<String>,
    warehouse: Option<String>,
    storage_location: Option<String>,
    outbound_method: Option<String>,
    points: Option<String>,
    // 建议性（advisory）键：写入但不参与严格核对；回查不一致只产生告警，不拒绝关联。
    business_type: Option<String>,
    /// 赠送标记已不再上传（智邦没有可用落点，业务类型即表达赠送）：
    /// 保留字段只为旧配置可反序列化，不再映射、不再写入或告警。
    #[serde(default, rename = "gift_flag")]
    _gift_flag: Option<String>,
    freight_unit: Option<String>,
    freight_total: Option<String>,
    rebate_unit: Option<String>,
    rebate_total: Option<String>,
    discount_policy: Option<String>,
    freight_pay_mode: Option<String>,
    logistics_company: Option<String>,
    /// 历史配置兼容：只曾用于 `contract/add` 的数值型金额列（4090–4093）。
    /// 这些列现在只走 Bridge，按字符串补写，配置仍接受但不再影响 add 报文；
    /// 保留字段名是为了旧部署升级时不被 `deny_unknown_fields` 拒绝。
    #[serde(default, rename = "number_fields")]
    _number_fields: Vec<String>,
}

impl DetailFields {
    /// 桥接专用逻辑键对应的智邦键；键名与 [`BRIDGE_ONLY_DETAIL_KEYS`] 对应。
    fn bridge_only_field(&self, key: &str) -> Option<&str> {
        match key {
            "freight_unit" => self.freight_unit.as_deref(),
            "freight_total" => self.freight_total.as_deref(),
            "rebate_unit" => self.rebate_unit.as_deref(),
            "rebate_total" => self.rebate_total.as_deref(),
            "freight_pay_mode" => self.freight_pay_mode.as_deref(),
            "discount_policy" => self.discount_policy.as_deref(),
            "logistics_company" => self.logistics_company.as_deref(),
            _ => None,
        }
    }

    /// 是否配置了任一明细字段映射：开单页据此区分「未配置」与「已配置但本行无值」。
    fn configured(&self) -> bool {
        [
            self.auxiliary_unit.as_deref(),
            self.auxiliary_quantity.as_deref(),
            self.warehouse.as_deref(),
            self.storage_location.as_deref(),
            self.outbound_method.as_deref(),
            self.points.as_deref(),
            self.business_type.as_deref(),
            self.freight_unit.as_deref(),
            self.freight_total.as_deref(),
            self.rebate_unit.as_deref(),
            self.rebate_total.as_deref(),
            self.discount_policy.as_deref(),
            self.freight_pay_mode.as_deref(),
            self.logistics_company.as_deref(),
        ]
        .iter()
        .any(Option::is_some)
    }

    /// 建议性明细键列表：写入合同报文但不参与严格核对。
    fn advisory_keys(&self) -> [Option<&str>; 8] {
        [
            self.business_type.as_deref(),
            self.freight_unit.as_deref(),
            self.freight_total.as_deref(),
            self.rebate_unit.as_deref(),
            self.rebate_total.as_deref(),
            self.discount_policy.as_deref(),
            self.freight_pay_mode.as_deref(),
            self.logistics_company.as_deref(),
        ]
    }
}

#[derive(Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub(super) struct InvoiceOption {
    name: String,
    label: String,
    api_name: String,
    rate: u8,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
pub(super) struct Settings {
    sort_name: String,
    status_name: String,
    currency: String,
    payment_status: i64,
    payback_mode: i64,
    reconciliation_mode: Option<i64>,
    invoice_status: i64,
    invoice_mode: i64,
    invoice_options: Option<Vec<InvoiceOption>>,
    detail_total: String,
    detail_price: String,
    #[serde(default, rename = "detail_tax_rate")]
    _legacy_detail_tax_rate: Option<String>,
    detail_unit: Option<String>,
    #[serde(default)]
    deferred_invoice_mode: Option<i64>,
    #[serde(default)]
    deferred_invoice_status: Option<i64>,
    #[serde(default)]
    detail_discount: Option<String>,
    #[serde(default)]
    header_fields: HeaderFields,
    #[serde(default)]
    detail_fields: DetailFields,
    // Accept old deployment settings, but never use this retired custom field.
    #[serde(default, rename = "carrier_field")]
    _legacy_carrier_field: Option<String>,
    #[serde(default)]
    contract_list_json_text: bool,
    // 规则搭赠行 Intro 前缀（R4-C）：默认「搭赠」，配置为空串时回退默认值；
    // 手工赠送行固定写「手工赠送」，不使用该前缀。
    #[serde(default)]
    gift_intro_prefix: Option<String>,
    // 赠送行/正常行的业务类型写入值（R4-B）：默认「赠送」/「正常」。
    #[serde(default)]
    gift_business_type_value: Option<String>,
    #[serde(default)]
    normal_business_type_value: Option<String>,
    // 明细备注行标记能力开关：仅当实例已验证「完整后缀与原备注往返保真」并
    // 确定保守 UTF-8 字节容量后才配置；缺省/未配置即禁用新标记，需要标记的
    // 同键订单在首次 add 前得到可操作的 400（定稿 §2）。
    #[serde(default)]
    detail_intro_marker_max_utf8_bytes: Option<usize>,
}

/// 行级明细字段的推导结果：映射缺失或没有数据的键为 `None`。
/// 例外是返利两列：只要映射了 4092/4093，每行都给值（无返利/赠品行是 0），
/// 避免合同明细里「空列」和「返利 0」混在一起。
/// 合同写入（`fill_detail_fields`）与开单页预览（`ContractDetail`）共用这份推导。
#[derive(Default)]
pub(super) struct DetailValues {
    auxiliary_unit: Option<String>,
    auxiliary_quantity: Option<f64>,
    warehouse: Option<String>,
    storage_location: Option<String>,
    outbound_method: Option<String>,
    points: Option<i64>,
    business_type: Option<String>,
    freight_unit_cents: Option<i64>,
    freight_total_cents: Option<i64>,
    rebate_unit_cents: Option<i64>,
    rebate_total_cents: Option<i64>,
    freight_pay_mode: Option<String>,
    logistics_company: Option<String>,
}

/// 开单页「这一行将写入智邦合同」的明细字段预览（Issue #14）。
/// 只暴露有映射且有数据的键；未配置映射时 `configured=false`，其余全为 `null`。
#[derive(Clone, Debug, Default, PartialEq, Serialize)]
pub(super) struct ContractDetail {
    pub configured: bool,
    /// 已配置智邦映射的逻辑键（值帧字段名）：前端据此区分「未映射」与「本行无值」。
    pub mapped: Vec<&'static str>,
    /// 业务类型：未映射/客户视图裁剪时省略该键，不返回 null 暴露内部字段。
    #[serde(skip_serializing_if = "Option::is_none")]
    pub business_type: Option<String>,
    pub rebate_unit_cents: Option<i64>,
    pub rebate_total_cents: Option<i64>,
    pub freight_unit_cents: Option<i64>,
    pub freight_total_cents: Option<i64>,
    pub freight_pay_mode: Option<String>,
    pub logistics_company: Option<String>,
}

impl ContractDetail {
    pub(super) fn derive(
        settings: Option<&Settings>,
        line: &Line,
        context: &DetailContext<'_>,
    ) -> Self {
        let Some(settings) = settings else {
            return Self::default();
        };
        let values = settings.detail_values(line, context);
        Self {
            configured: settings.detail_fields.configured(),
            mapped: settings.contract_detail_mapped_keys(),
            business_type: values.business_type,
            rebate_unit_cents: values.rebate_unit_cents,
            rebate_total_cents: values.rebate_total_cents,
            freight_unit_cents: values.freight_unit_cents,
            freight_total_cents: values.freight_total_cents,
            freight_pay_mode: values.freight_pay_mode,
            logistics_company: values.logistics_company,
        }
    }
}

/// 去掉首尾空白后非空的文本；空串按「没有数据」处理。
fn non_empty_text(value: &str) -> Option<String> {
    let trimmed = value.trim();
    (!trimmed.is_empty()).then(|| trimmed.to_owned())
}

impl Settings {
    /// 保存新配置：严格校验，含「配了 Bridge 补写列必须映射 4102」。
    pub(super) fn configure(value: Option<String>) -> Result<Option<Self>> {
        Self::parse(value, true).map(|(settings, _)| settings)
    }

    /// 启动加载：允许旧版本保存的「桥接列已配、business_type 未映射」配置先把服务
    /// 起起来，返回中文告警；管理员可从设置页修复。新配置保存仍走 `configure` 拒绝。
    pub(super) fn configure_for_startup(
        value: Option<String>,
    ) -> Result<(Option<Self>, Option<String>)> {
        Self::parse(value, false)
    }

    fn parse(
        value: Option<String>,
        require_bridge_business_type: bool,
    ) -> Result<(Option<Self>, Option<String>)> {
        let Some(value) = value else {
            return Ok((None, None));
        };
        let settings: Self = serde_json::from_str(&value)
            .map_err(|_| Error::bad("ZHIBANG_CONTRACT_WRITE 缺少写入参数或详情列映射"))?;
        if [
            &settings.sort_name,
            &settings.status_name,
            &settings.currency,
            &settings.detail_total,
            &settings.detail_price,
        ]
        .into_iter()
        .any(|value| {
            value.trim().is_empty()
                || value.chars().count() > 100
                || value.chars().any(char::is_control)
        }) || !matches!(settings.payment_status, 0 | 1 | 3 | 4 | 5 | 6)
            || !matches!(settings.payback_mode, 1 | 2)
            || (settings.payment_status == 6
                && !matches!(settings.reconciliation_mode, Some(1..=4)))
            || (settings.payment_status != 6 && settings.reconciliation_mode.is_some())
            || !matches!(settings.invoice_status, 1..=5)
            || !matches!(settings.invoice_mode, 0..=2)
            || settings.invoice_options.as_ref().is_some_and(|options| {
                options.is_empty()
                    || options.iter().enumerate().any(|(index, option)| {
                        option.name.trim().is_empty()
                            || option.name.trim() != option.name
                            || option.name.chars().count() > 100
                            || option.name.chars().any(char::is_control)
                            || option.label.trim().is_empty()
                            || option.label.chars().count() > 120
                            || option.label.chars().any(char::is_control)
                            || option.api_name.trim().is_empty()
                            || option.api_name.chars().count() > 120
                            || option.api_name.chars().any(char::is_control)
                            || !super::supported_invoice_rate(option.rate)
                            || options[..index]
                                .iter()
                                .any(|previous| previous.name == option.name)
                    })
            })
            || settings
                .deferred_invoice_mode
                .is_some_and(|mode| !matches!(mode, 0..=2))
            || settings
                .deferred_invoice_status
                .is_some_and(|status| !matches!(status, 1..=5))
            || [
                settings.detail_discount.as_deref(),
                settings.header_fields.department.as_deref(),
                settings.header_fields.salesperson.as_deref(),
                settings.header_fields.recipient.as_deref(),
                settings.header_fields.recipient_phone.as_deref(),
                settings.detail_fields.auxiliary_unit.as_deref(),
                settings.detail_fields.auxiliary_quantity.as_deref(),
                settings.detail_fields.warehouse.as_deref(),
                settings.detail_fields.storage_location.as_deref(),
                settings.detail_fields.outbound_method.as_deref(),
                settings.detail_fields.points.as_deref(),
            ]
            .into_iter()
            .flatten()
            .any(|field| !valid_field_key(field))
            || settings
                .detail_fields
                .advisory_keys()
                .into_iter()
                .flatten()
                .any(|field| !valid_field_key(field))
        {
            return Err(Error::bad("合同写入配置包含无效的计划、类别或字段"));
        }
        // 标记能力开关必须是经过验证的保守 UTF-8 字节容量：智邦行 Intro 无实测
        // 上限证据时不得启用；配置 0 或过小值没有意义，直接拒绝（定稿 §2）。
        if settings
            .detail_intro_marker_max_utf8_bytes
            .is_some_and(|limit| limit < 64)
        {
            return Err(Error::bad(
                "detail_intro_marker_max_utf8_bytes 至少为 64 字节，且只能配置经过验证的实例明细备注容量",
            ));
        }
        settings.check_duplicate_field_mappings()?;
        if settings.bridged_detail_fields() && !settings.bridges_business_type() {
            if require_bridge_business_type {
                settings.check_bridged_detail_fields()?;
            }
            return Ok((
                Some(settings),
                Some(BRIDGE_BUSINESS_TYPE_WARNING.to_owned()),
            ));
        }
        Ok((Some(settings), None))
    }

    /// 配置了任一 Bridge 补写列时，业务类型必须映射到 4102：Bridge 合同修改页
    /// 要求每行业务类型非空，未映射时主系统只能回传页面值，页面为空就整批被拒。
    /// 在保存配置时拦截，避免运行时才发现一列都写不进去。
    fn check_bridged_detail_fields(&self) -> Result<()> {
        if self.bridged_detail_fields() && !self.bridges_business_type() {
            return Err(Error::bad(BRIDGE_BUSINESS_TYPE_ERROR));
        }
        Ok(())
    }

    /// 同一个智邦键不得映射到两个逻辑键；建议性键也不得与严格键重复。
    fn check_duplicate_field_mappings(&self) -> Result<()> {
        let mut seen = std::collections::BTreeMap::<String, &'static str>::new();
        let mut duplicate = |field: Option<&str>, label: &'static str| {
            let Some(field) = field else {
                return Ok(());
            };
            let trimmed = field.trim();
            if let Some(previous) = seen.get(trimmed) {
                return Err(Error::bad(&format!(
                    "智邦明细字段 {trimmed} 同时映射到 {previous} 与 {label}，请修正 ZHIBANG_CONTRACT_WRITE 后重试"
                )));
            }
            seen.insert(trimmed.to_owned(), label);
            Ok(())
        };
        for (field, label) in [
            (self.detail_fields.auxiliary_unit.as_deref(), "辅助单位"),
            (self.detail_fields.auxiliary_quantity.as_deref(), "辅助数量"),
            (self.detail_fields.warehouse.as_deref(), "仓库"),
            (self.detail_fields.storage_location.as_deref(), "库位"),
            (self.detail_fields.outbound_method.as_deref(), "出库方式"),
            (self.detail_fields.points.as_deref(), "积分"),
            (self.detail_fields.business_type.as_deref(), "业务类型"),
            (self.detail_fields.freight_unit.as_deref(), "单件运费"),
            (self.detail_fields.freight_total.as_deref(), "合计运费"),
            (self.detail_fields.rebate_unit.as_deref(), "单件返利"),
            (self.detail_fields.rebate_total.as_deref(), "合计返利"),
            (self.detail_fields.discount_policy.as_deref(), "优惠政策"),
            (
                self.detail_fields.freight_pay_mode.as_deref(),
                "运费支付方式",
            ),
            (self.detail_fields.logistics_company.as_deref(), "物流公司"),
        ] {
            duplicate(field, label)?;
        }
        Ok(())
    }

    /// 明细备注行标记能力：返回经过验证的 UTF-8 字节容量；未配置即禁用。
    pub(super) fn intro_marker_budget(&self) -> Option<usize> {
        self.detail_intro_marker_max_utf8_bytes
    }

    /// 规则搭赠行 Intro 前缀：未配置或配置为空时回退默认「搭赠」。
    /// 手工赠送行不使用该配置，固定以「手工赠送」开头。
    pub(super) fn gift_intro_prefix(&self) -> &str {
        let prefix = self.gift_intro_prefix.as_deref().unwrap_or("搭赠").trim();
        if prefix.is_empty() { "搭赠" } else { prefix }
    }

    /// 赠送行/正常行写入业务类型明细字段的值。
    pub(super) fn gift_business_type_value(&self) -> &str {
        let value = self
            .gift_business_type_value
            .as_deref()
            .unwrap_or("赠送")
            .trim();
        if value.is_empty() { "赠送" } else { value }
    }

    pub(super) fn normal_business_type_value(&self) -> &str {
        let value = self
            .normal_business_type_value
            .as_deref()
            .unwrap_or("正常")
            .trim();
        if value.is_empty() { "正常" } else { value }
    }

    /// 快照行在合同明细 `Intro` 里的文本。规则搭赠/手工赠送复用同一口径，
    /// 合同详情回读时据此消歧同商品、同单位、同数量的多行。
    pub(super) fn line_contract_intro(&self, line: &Line) -> String {
        contract_line_intro(Some(self), line)
    }

    /// 一行实际写入智邦 4102 的业务类型：显式行值优先；未传或空白时按
    /// 搭赠「赠送」/ 正常「正常」默认值回退（旧快照没有该字段也走这里）。
    pub(super) fn line_business_type(&self, line: &Line) -> String {
        line.business_type
            .as_deref()
            .map(str::trim)
            .filter(|value| !value.is_empty())
            .map(str::to_owned)
            .unwrap_or_else(|| {
                if line.gift {
                    self.gift_business_type_value()
                } else {
                    self.normal_business_type_value()
                }
                .to_owned()
            })
    }

    /// 智邦明细字段标签（含建议性键），用于告警与预览。
    /// 明细「业务类型」是否映射到原点实例的 4102 键：只有这个键能经 Bridge 补写，
    /// 其它自定义键仍按 advisory 告警处理。
    pub(super) fn bridges_business_type(&self) -> bool {
        self.detail_fields
            .business_type
            .as_deref()
            .map(str::trim)
            .is_some_and(|field| field == BUSINESS_TYPE_DBNAME)
    }

    /// 合同详情行与快照行的配对（定稿 §3.2 精确桶）：先把快照行按
    /// `identity_key + 期望 Intro` 建完整桶，再把远端行按同样的归一化身份 +
    /// 实际 `Intro` 分桶；先核对键与行数（全部远端行计入覆盖检查），再逐桶
    /// 配对。单行桶唯一映射；多行桶只有组内全部期望 Intro 与严格/补写意图
    /// 一致才可等价配对，按远端 Id 升序对应。字段缺失不扩候选、备注不匹配
    /// 不退回商品或价格、不边遍历边贪心占用候选，也不按商品编码单键回退。
    fn detail_row_matches(
        &self,
        detail: &Value,
        snapshot: &Snapshot,
        expected_intros: Option<&[String]>,
    ) -> Result<Vec<(i64, usize)>> {
        let Some(rows) = detail.get("contractlist").and_then(Value::as_array) else {
            return Ok(Vec::new());
        };
        let expected = |index: usize| {
            expected_intros
                .and_then(|intros| intros.get(index))
                .cloned()
                .unwrap_or_else(|| self.line_contract_intro(&snapshot.lines[index]))
        };
        // 快照侧桶：identity_key + 期望 Intro → 行下标列表（保持冻结行序）。
        let mut buckets: std::collections::BTreeMap<(String, String), Vec<usize>> =
            std::collections::BTreeMap::new();
        for (index, line) in snapshot.lines.iter().enumerate() {
            buckets
                .entry((self.snapshot_identity_key(line), expected(index)))
                .or_default()
                .push(index);
        }
        // 远端侧桶：同键 + 实际 Intro → (Id, 行) 列表；缺 Id/身份字段直接报错，
        // 全部远端行都计入覆盖检查，没有解析失败后跳过的路径。
        let mut seen_ids = std::collections::BTreeSet::new();
        let mut remote: Vec<(String, String, i64)> = Vec::new();
        for row in rows {
            let row_id = catalog::integer(&row["Id"]).or_else(|| catalog::integer(&row["id"]));
            let Some(row_id) = row_id.filter(|id| *id > 0 && seen_ids.insert(*id)) else {
                return Err(Error::conflict(
                    "智邦合同明细行 ID 缺失、非法或重复，无法安全配对；请刷新合同详情后重试",
                ));
            };
            let code = clean_text(&row["Order1"])
                .or_else(|| clean_text(&row["ProductCode"]))
                .filter(|text| !text.is_empty())
                .ok_or_else(|| {
                    Error::conflict(
                        "智邦合同明细行缺少商品编码，无法安全配对；请刷新合同详情后重试",
                    )
                })?;
            let unit = self
                .detail_unit
                .as_deref()
                .and_then(|field| clean_text(&row[field]))
                .or_else(|| clean_text(&row["UnitName"]))
                .or_else(|| clean_text(&row["productUnitName"]))
                .or_else(|| {
                    clean_text(&row["Unit"]).filter(|text| {
                        !text.is_empty() && !text.bytes().all(|byte| byte.is_ascii_digit())
                    })
                })
                .filter(|text| !text.is_empty())
                .ok_or_else(|| {
                    Error::conflict(
                        "智邦合同明细行缺少单位名称，无法安全配对；请刷新合同详情后重试",
                    )
                })?;
            let quantity = catalog::whole_quantity(&row["num1"])
                .or_else(|| catalog::whole_quantity(&row["Num"]))
                .ok_or_else(|| {
                    Error::conflict("智邦合同明细行缺少数量，无法安全配对；请刷新合同详情后重试")
                })?;
            let price = catalog::hundredths(&row[self.detail_price.as_str()])
                .or_else(|| catalog::hundredths(&row["priceAfterTax"]))
                .or_else(|| catalog::hundredths(&row["Price"]))
                .ok_or_else(|| {
                    Error::conflict("智邦合同明细行缺少价格，无法安全配对；请刷新合同详情后重试")
                })?;
            let intro = clean_text(&row["Intro"]).or_else(|| clean_text(&row["intro"]));
            let identity = [code, unit, &quantity.to_string(), &price.to_string()].join("\u{1}");
            remote.push((identity, intro.unwrap_or_default().to_owned(), row_id));
        }
        if remote.len() != snapshot.lines.len() {
            return Err(Error::conflict(&format!(
                "智邦合同明细行数（{}）与订单快照行数（{}）不一致，无法安全配对；请刷新合同详情后重试",
                remote.len(),
                snapshot.lines.len()
            )));
        }
        // 远端行按桶归位：每个远端桶必须恰好对应一个同键同备注的快照桶。
        let mut grouped: std::collections::BTreeMap<(String, String), Vec<i64>> =
            std::collections::BTreeMap::new();
        for (identity, intro, row_id) in remote {
            if !buckets.contains_key(&(identity.clone(), intro.clone())) {
                return Err(Error::conflict(
                    "智邦合同明细存在无法与订单快照按身份和备注精确匹配的行；请人工核对后再提交",
                ));
            }
            grouped.entry((identity, intro)).or_default().push(row_id);
        }
        let mut matched = Vec::new();
        for (key, indexes) in buckets {
            let Some(row_ids) = grouped.get(&key) else {
                return Err(Error::conflict(
                    "智邦合同明细缺少订单快照中的行（按身份和备注核对）；请人工核对后再提交",
                ));
            };
            if row_ids.len() != indexes.len() {
                return Err(Error::conflict(
                    "智邦合同明细与订单快照在同一身份键下的行数不一致；请人工核对后再提交",
                ));
            }
            if indexes.len() == 1 {
                matched.push((row_ids[0], indexes[0]));
                continue;
            }
            // 多行桶：等价配对的前提是组内期望（Intro 已同键）与补写意图完全一致；
            // 严格字段差异（如仓库/库位互换）不能掩盖，必须拒绝（定稿 §3.2：
            // 多行桶只有全部 expected strict 和 bridge 相同才可等价配对）。
            let first = indexes[0];
            let equivalent = indexes.iter().all(|index| {
                let left = &snapshot.lines[*index];
                let right = &snapshot.lines[first];
                left.unit == right.unit
                    && self.line_business_type(left) == self.line_business_type(right)
                    && self.detail_bridge_values(left, snapshot)
                        == self.detail_bridge_values(right, snapshot)
                    && self.line_strict_signature(left, snapshot)
                        == self.line_strict_signature(right, snapshot)
            });
            if !equivalent {
                return Err(Error::conflict(
                    "智邦合同明细同一身份键下有多行且写回内容不同，无法自动配对；请人工核对后再提交",
                ));
            }
            // 稳定映射：远端 Id 升序对应冻结行号顺序（桶内行本身同序）。
            let mut ids = row_ids.clone();
            ids.sort_unstable();
            for (row_id, &index) in ids.into_iter().zip(indexes.iter()) {
                matched.push((row_id, index));
            }
        }
        // 输出按快照行序排列，与旧实现（按远端返回顺序）不同，但消费方只关心
        // 每行的 Id 配对，排序只影响展示稳定。
        matched.sort_by_key(|(_, index)| *index);
        Ok(matched)
    }

    /// 快照行配对身份：商品编码、单位、数量、价格分。与远端归一化口径一致，
    /// 由 `detail_row_matches` 与远端四元组直接比较。
    fn snapshot_identity_key(&self, line: &Line) -> String {
        [
            line.code.trim().to_owned(),
            line.unit.trim().to_owned(),
            line.quantity.to_string(),
            line.price_cents.to_string(),
        ]
        .join("\u{1}")
    }

    /// 快照行的严格字段签名：与 `line_strict_expectations` 同口径投影，
    /// 多行桶等价配对时逐行比较，仓库/库位/优惠互换不能掩盖。
    fn line_strict_signature(
        &self,
        line: &Line,
        snapshot: &Snapshot,
    ) -> Vec<(String, Option<i64>, Option<String>, bool)> {
        let mut item = json!({});
        let context = DetailContext {
            freight_mode: snapshot.freight_mode.as_deref(),
            line_rebate_cents: None,
            logistics_company: snapshot.logistics_company.as_deref(),
        };
        self.fill_detail_fields(&mut item, line, &context);
        line_strict_expectations(self, &item)
            .into_iter()
            .map(|expectation| {
                (
                    expectation.field,
                    expectation.cents,
                    expectation.text,
                    expectation.absent,
                )
            })
            .collect()
    }

    /// 经 Bridge 补写的明细列（OpenAPI 静默忽略的自定义列）。
    /// 是否映射了物流公司明细列（4023）。建单/重提时据此提前报错，
    /// 避免订单停在待审核后才发现合同写不进去。
    pub(super) fn maps_logistics_company(&self) -> bool {
        self.detail_fields.logistics_company.is_some()
    }

    fn bridged_detail_fields(&self) -> bool {
        self.detail_fields.rebate_unit.is_some()
            || self.detail_fields.rebate_total.is_some()
            || self.detail_fields.freight_unit.is_some()
            || self.detail_fields.freight_total.is_some()
            || self.detail_fields.freight_pay_mode.is_some()
            || self.detail_fields.discount_policy.is_some()
            || self.detail_fields.logistics_company.is_some()
    }

    /// 该智邦明细键是否经 Bridge 老版「合同修改」页补写。
    /// 业务类型只有映射到 4102 时才走 Bridge；五个桥接专用列由
    /// `BRIDGE_ONLY_DETAIL_KEYS` 统一识别，避免新增列时只改一处。
    pub(super) fn is_bridged_detail_field(&self, field: &str) -> bool {
        (self.bridges_business_type() && self.detail_fields.business_type.as_deref() == Some(field))
            || BRIDGE_ONLY_DETAIL_KEYS
                .iter()
                .any(|key| self.detail_fields.bridge_only_field(key) == Some(field))
    }

    /// 启动加载的旧配置缺少 Bridge 补写前置条件时，需要在预览/订单上明确告警。
    pub(super) fn bridge_config_warnings(&self) -> Vec<String> {
        if self.bridged_detail_fields() && !self.bridges_business_type() {
            vec![BRIDGE_BUSINESS_TYPE_WARNING.to_owned()]
        } else {
            Vec::new()
        }
    }

    /// 行级 Bridge 写入值：与 `detail_values` 同一口径的两位小数文本。
    /// 物流公司是整单一个值（名称），映射后每行写同一个值。
    ///
    /// 合计列不是智邦公式列：生产实测 4091/4093 写入什么就回读什么，智邦不会
    /// 按「数量 × 单件」重算。因此 4091 必须由本系统按快照行运费写全，
    /// 4093 按行返利合计写全，不能只写单件值等智邦自己算。
    /// 返利两列映射后每行都写，无返利/赠品行写 "0.00"。
    pub(super) fn detail_bridge_values(
        &self,
        line: &Line,
        snapshot: &Snapshot,
    ) -> std::collections::BTreeMap<String, String> {
        let mut fields = std::collections::BTreeMap::new();
        let rebate = line_rebate_cents(snapshot, line).unwrap_or(0);
        let rebate_unit = if line.quantity > 0 {
            unit_cents(rebate, line.quantity)
        } else {
            0
        };
        for (field, value) in [
            // 没有运费就不占位：写 "0.00" 会让 ERP 里「未收运费」和「收 0 元」混在一起。
            (
                self.detail_fields.freight_unit.as_ref(),
                (line.quantity > 0 && line.freight_cents > 0)
                    .then(|| cents_text(unit_cents(line.freight_cents, line.quantity))),
            ),
            (
                self.detail_fields.freight_total.as_ref(),
                (line.freight_cents > 0).then(|| cents_text(line.freight_cents)),
            ),
            // 返利两列映射后每行都写：无返利/赠品行写 "0.00"，不能留空；
            // 单件 = 行返利 ÷ 数量，数量为 0 时给 0。
            (
                self.detail_fields.rebate_unit.as_ref(),
                self.detail_fields
                    .rebate_unit
                    .as_ref()
                    .map(|_| cents_text(rebate_unit)),
            ),
            (
                self.detail_fields.rebate_total.as_ref(),
                self.detail_fields
                    .rebate_total
                    .as_ref()
                    .map(|_| cents_text(rebate)),
            ),
            (
                self.detail_fields.freight_pay_mode.as_ref(),
                snapshot
                    .freight_mode
                    .as_deref()
                    .map(str::trim)
                    .filter(|mode| !mode.is_empty())
                    .map(str::to_owned),
            ),
            // 4089 单行文本：赠品行写规则名/手工赠送，正常行写返利类型名；
            // 无内容的行不占位，避免把「没有政策」写成空串覆盖页面的旧值。
            (
                self.detail_fields.discount_policy.as_ref(),
                line.discount_policy_text().map(str::to_owned),
            ),
            // 4023 物流公司：整单一个值，每行写同一个名称；没选就不占位。
            (
                self.detail_fields.logistics_company.as_ref(),
                snapshot
                    .logistics_company
                    .as_deref()
                    .map(str::trim)
                    .filter(|company| !company.is_empty())
                    .map(str::to_owned),
            ),
        ] {
            if let (Some(field), Some(value)) = (field, value) {
                fields.insert(field.clone(), value);
            }
        }
        fields
    }

    /// 按合同详情行 Id 生成 Bridge 明细写入列表：业务类型沿用既有口径
    /// （其它转换场景下未映射业务类型时回传页面当前值），返利两列映射后每行必写，
    /// 其余列按需补写。
    /// 启动加载的旧配置若缺少 4102 映射则整批跳过，避免 Bridge 拒绝。
    #[cfg(test)]
    pub(super) fn detail_row_updates(
        &self,
        detail: &Value,
        snapshot: &Snapshot,
    ) -> Result<Vec<DetailRowWrite>> {
        self.detail_row_updates_with_expected(detail, snapshot, None)
    }

    /// 使用首次提交冻结合同报文生成配对期望值：`Intro` 里的
    /// 「〔开单行 NNN〕」标记在重试时必须沿用原报文，不能按当前配置重新生成。
    pub(super) fn detail_row_updates_with_expected(
        &self,
        detail: &Value,
        snapshot: &Snapshot,
        expected_payload: Option<&Value>,
    ) -> Result<Vec<DetailRowWrite>> {
        // 旧配置缺少 4102 映射：Bridge 会拒绝整批，直接跳过补写，等管理员修复配置。
        if self.bridged_detail_fields() && !self.bridges_business_type() {
            return Ok(Vec::new());
        }
        if !self.bridges_business_type() && !self.bridged_detail_fields() {
            return Ok(Vec::new());
        }
        let expected_intros = expected_payload.and_then(|payload| {
            payload.get("contractList")?.as_array().map(|rows| {
                rows.iter()
                    .map(|row| clean_text(&row["Intro"]).unwrap_or_default().to_owned())
                    .collect::<Vec<_>>()
            })
        });
        let rows = detail.get("contractlist").and_then(Value::as_array);
        let matches = self.detail_row_matches(detail, snapshot, expected_intros.as_deref())?;
        if expected_payload.is_some() && matches.len() != snapshot.lines.len() {
            return Err(Error::conflict(
                "智邦合同明细行数与订单快照不一致，无法安全配对；请刷新合同详情后重试",
            ));
        }
        let mut updates = Vec::new();
        for (row_id, index) in matches {
            let line = &snapshot.lines[index];
            let business_type = if self.bridges_business_type() {
                Some(self.line_business_type(line))
            } else {
                rows.and_then(|rows| {
                    rows.iter()
                        .find(|row| catalog::integer(&row["Id"]) == Some(row_id))
                        .and_then(|row| clean_text(&row[BUSINESS_TYPE_DBNAME]))
                        .map(str::to_owned)
                })
            };
            let Some(business_type) = business_type else {
                continue;
            };
            updates.push(DetailRowWrite {
                row_id,
                business_type,
                fields: self.detail_bridge_values(line, snapshot),
            });
        }
        Ok(updates)
    }

    /// 按合同详情行 Id 生成业务类型写入列表：优先用商品编码+单位+数量匹配快照行，
    /// 其次只按编码；匹配不到的行留给回读告警，不猜测。
    #[cfg(test)]
    pub(super) fn business_type_updates(
        &self,
        detail: &Value,
        snapshot: &Snapshot,
    ) -> Result<Vec<(i64, String)>> {
        if !self.bridges_business_type() {
            return Ok(Vec::new());
        }
        Ok(self
            .detail_row_matches(detail, snapshot, None)?
            .into_iter()
            .map(|(row_id, index)| (row_id, self.line_business_type(&snapshot.lines[index])))
            .collect())
    }

    pub(super) fn mapped_detail_labels(&self) -> Vec<(&'static str, &str)> {
        [
            ("业务类型", self.detail_fields.business_type.as_deref()),
            ("单件运费", self.detail_fields.freight_unit.as_deref()),
            ("合计运费", self.detail_fields.freight_total.as_deref()),
            ("单件返利", self.detail_fields.rebate_unit.as_deref()),
            ("合计返利", self.detail_fields.rebate_total.as_deref()),
            ("优惠政策", self.detail_fields.discount_policy.as_deref()),
            (
                "运费支付方式",
                self.detail_fields.freight_pay_mode.as_deref(),
            ),
            ("物流公司", self.detail_fields.logistics_company.as_deref()),
        ]
        .into_iter()
        .filter_map(|(label, field)| field.map(|field| (label, field)))
        .collect()
    }

    /// 开单页合同明细预览的已映射逻辑键（字段名与 `ContractDetail` 一致）：
    /// 前端据此区分「这一列没配映射」和「配了但本行没值」。
    pub(super) fn contract_detail_mapped_keys(&self) -> Vec<&'static str> {
        let fields = &self.detail_fields;
        [
            ("business_type", fields.business_type.as_ref()),
            ("rebate_unit_cents", fields.rebate_unit.as_ref()),
            ("rebate_total_cents", fields.rebate_total.as_ref()),
            ("freight_unit_cents", fields.freight_unit.as_ref()),
            ("freight_total_cents", fields.freight_total.as_ref()),
            ("freight_pay_mode", fields.freight_pay_mode.as_ref()),
            ("logistics_company", fields.logistics_company.as_ref()),
        ]
        .into_iter()
        .filter_map(|(key, field)| field.map(|_| key))
        .collect()
    }

    /// 建议性明细字段回查核对：与严格键不同，不一致只返回告警（标签+键），不拒绝关联。
    pub(super) fn advisory_conflicts(
        &self,
        saved: &Value,
        sent: &Value,
    ) -> Vec<(&'static str, &'static str, &str)> {
        let mut conflicts = Vec::new();
        // 合同头业务类型已从产品口径移除，不再写入也不做回读告警。
        let Some(sent_rows) = sent.get("contractList").and_then(Value::as_array) else {
            return conflicts;
        };
        let Some(saved_rows) = saved.get("contractlist").and_then(Value::as_array) else {
            return conflicts;
        };
        for (label, field) in self.mapped_detail_labels() {
            // 本次报文没有为这一列写入任何值（例如物流公司暂无数据源）：不参与判断。
            // 样本合同证明未填的列回读是「键在、值为空串」，既不是缺键，也不算异常。
            let written = sent_rows
                .iter()
                .any(|row| row.get(field).is_some_and(|value| !is_absent_value(value)));
            if !written {
                continue;
            }
            let mut mismatched = sent_rows.len() != saved_rows.len();
            let mut unwritten = false;
            let mut empty = false;
            if !mismatched {
                for (sent, saved) in sent_rows.iter().zip(saved_rows.iter()) {
                    let Some(expected) = sent.get(field) else {
                        continue;
                    };
                    match contract_detail_value(saved, field) {
                        // 回读是「键在、值为空串」：键被实例接受，只是值没落库；
                        // 与「缺键」区分开，不能报成实例不接受该列。
                        Some(actual) if is_blank_value(actual) && !is_absent_value(expected) => {
                            empty = true;
                            break;
                        }
                        Some(actual) if !equivalent_value(actual, expected) => {
                            mismatched = true;
                            break;
                        }
                        Some(_) => {}
                        None if !is_absent_value(expected) => {
                            // 回读的明细行里根本没有这个键：与「键在值为空」区分开。
                            unwritten = true;
                            break;
                        }
                        None => {}
                    }
                }
            }
            if unwritten {
                conflicts.push(("detail_field_missing", label, field));
            } else if empty {
                conflicts.push(("detail_field_empty", label, field));
            } else if mismatched {
                conflicts.push(("detail_field", label, field));
            }
        }
        conflicts
    }

    /// Bridge 补写列的回读三态核对：这些列不再进 `contract/add`，不能靠
    /// `advisory_conflicts(saved, payload)` 判断「本次写了什么」。改为按合同详情
    /// 行 Id 对上 Bridge 实际补写的值（`DetailRowWrite.fields`），逐列区分
    /// 缺键 / 回读为空 / 值不一致，只告警不阻断关联。
    pub(super) fn bridged_detail_conflicts(
        &self,
        saved: &Value,
        rows: &[DetailRowWrite],
    ) -> Vec<(&'static str, &'static str, &str)> {
        let Some(saved_rows) = saved.get("contractlist").and_then(Value::as_array) else {
            return Vec::new();
        };
        let labels = self.mapped_detail_labels();
        let mut conflicts = Vec::new();
        for row in rows {
            let Some(saved_row) = saved_rows.iter().find(|saved| {
                catalog::integer(&saved["Id"]).or_else(|| catalog::integer(&saved["id"]))
                    == Some(row.row_id)
            }) else {
                continue;
            };
            for &(label, field) in &labels {
                let Some(expected) = row.fields.get(field) else {
                    continue;
                };
                let expected = Value::String(expected.clone());
                match saved_row.get(field) {
                    None => conflicts.push(("detail_field_missing", label, field)),
                    Some(actual) if is_blank_value(actual) => {
                        conflicts.push(("detail_field_empty", label, field));
                    }
                    Some(actual) if !equivalent_value(actual, &expected) => {
                        conflicts.push(("detail_field", label, field));
                    }
                    Some(_) => {}
                }
            }
        }
        conflicts
    }

    pub(super) fn invoice_options(&self) -> Option<&[InvoiceOption]> {
        self.invoice_options.as_deref()
    }

    /// 兼容升级前保存的高级设置：把与原点实例不兼容的汇总票据模式归一为明细模式，
    /// 并按内置票种表规范化票种文本。
    pub(super) fn apply_origin_invoice_defaults(&mut self) -> Result<()> {
        let defaults = Self::configure(Some(
            include_str!("../zhibang-contract-defaults.json").to_owned(),
        ))
        .map_err(|_| Error::bad(EMBEDDED_DEFAULTS_INVALID))?
        .ok_or_else(|| Error::bad(EMBEDDED_DEFAULTS_INVALID))?;
        // 原点智邦只启用了明细和不开票。旧配置中保存的汇总模式与该实例不兼容。
        if self.invoice_mode == 1 {
            self.invoice_mode = defaults.invoice_mode;
        }
        if self.deferred_invoice_mode == Some(1) {
            self.deferred_invoice_mode = Some(defaults.invoice_mode);
        }
        let canonical = defaults
            .invoice_options()
            .ok_or_else(|| Error::bad(EMBEDDED_DEFAULTS_INVALID))?;
        if let Some(options) = &mut self.invoice_options {
            for option in options {
                if let Some(matched) =
                    match_invoice_option(canonical, &option.api_name, option.rate)
                        .or_else(|| match_invoice_option(canonical, &option.name, option.rate))
                {
                    option.api_name.clone_from(&matched.api_name);
                }
            }
        } else {
            self.invoice_options = Some(canonical.to_vec());
        }
        Ok(())
    }

    pub(super) fn invoice_name<'a>(&'a self, header: &'a ContractHeader) -> Option<&'a str> {
        let name = header.invoice_type.as_deref()?.trim();
        let Some(options) = self.invoice_options() else {
            return Some(name);
        };
        let rate = header.invoice_tax_rate?;
        match_invoice_option(options, name, rate).map(|option| option.api_name.as_str())
    }

    pub(super) fn fill(
        &self,
        payload: &mut Value,
        approved_on: chrono::NaiveDate,
        header: &ContractHeader,
    ) {
        let date = approved_on.format("%Y-%m-%d").to_string();
        payload["SignDate"] = json!(date);
        payload["BeginDate"] = json!(date);
        payload["SortName"] = json!(self.sort_name);
        payload["StatusName"] = json!(self.status_name);
        payload["Currency"] = json!(self.currency);
        payload["PaymentStatus"] = json!(self.payment_status);
        payload["PaybackMode"] = json!(self.payback_mode);
        if let Some(mode) = self.reconciliation_mode {
            payload["CKAccModel"] = json!(mode);
        }
        let deferred = header.invoice_plan == super::InvoicePlan::Deferred;
        payload["InvoiceStatus"] = json!(if deferred {
            self.deferred_invoice_status.unwrap_or(self.invoice_status)
        } else {
            self.invoice_status
        });
        payload["InvoiceMode"] = json!(if self.invoice_name(header) == Some("不开票") {
            0
        } else {
            match header.invoice_plan {
                super::InvoicePlan::Immediate => self.invoice_mode,
                super::InvoicePlan::Deferred => {
                    self.deferred_invoice_mode.unwrap_or(self.invoice_mode)
                }
            }
        });
        payload["AutoCreateType"] = json!(0);
    }

    fn write_payload(&self, mut payload: Value) -> Result<Value> {
        if self.contract_list_json_text {
            payload["contractList"] = json!(serde_json::to_string(&payload["contractList"])?);
        }
        Ok(payload)
    }

    pub(super) fn fill_header_fields(&self, payload: &mut Value, header: &ContractHeader) {
        for (field, value) in [
            (self.header_fields.department.as_ref(), &header.department),
            (self.header_fields.salesperson.as_ref(), &header.salesperson),
            (self.header_fields.recipient.as_ref(), &header.recipient),
            (
                self.header_fields.recipient_phone.as_ref(),
                &header.recipient_phone,
            ),
        ] {
            if let (Some(field), value) = (field, value.trim())
                && !value.is_empty()
            {
                payload[field] = json!(value);
            }
        }
    }

    /// 行级明细字段的推导结果：映射缺失或没有数据的键为 `None`。
    /// 返利两列例外：映射后每行都有值，无返利/赠品行给 0。
    /// 合同写入与开单页预览（`ContractDetail`）共用这一份推导，避免两处口径漂移。
    pub(super) fn detail_values(&self, line: &Line, context: &DetailContext<'_>) -> DetailValues {
        let fields = &self.detail_fields;
        let rebate = context.line_rebate_cents;
        DetailValues {
            auxiliary_unit: fields
                .auxiliary_unit
                .as_ref()
                .and(line.auxiliary_unit.as_deref())
                .and_then(non_empty_text),
            auxiliary_quantity: fields.auxiliary_quantity.as_ref().and_then(|_| {
                (!line.auxiliary_quantity.trim().is_empty())
                    .then(|| line.auxiliary_quantity.parse::<f64>().unwrap_or_default())
            }),
            warehouse: fields
                .warehouse
                .as_ref()
                .and_then(|_| non_empty_text(&line.warehouse)),
            storage_location: fields
                .storage_location
                .as_ref()
                .and_then(|_| non_empty_text(&line.storage_location)),
            outbound_method: fields
                .outbound_method
                .as_ref()
                .and_then(|_| non_empty_text(&line.outbound_method)),
            points: fields.points.as_ref().map(|_| line.points),
            business_type: fields
                .business_type
                .as_ref()
                .map(|_| self.line_business_type(line)),
            freight_unit_cents: fields.freight_unit.as_ref().and_then(|_| {
                (line.quantity > 0 && line.freight_cents > 0)
                    .then(|| unit_cents(line.freight_cents, line.quantity))
            }),
            freight_total_cents: fields
                .freight_total
                .as_ref()
                .and_then(|_| (line.freight_cents > 0).then_some(line.freight_cents)),
            // 返利两列映射后每行都写：没有返利（含赠品行）写 0，不写成 null；
            // 单件 = 行返利 ÷ 数量，数量为 0 时给 0，不做除零。
            rebate_unit_cents: fields.rebate_unit.as_ref().map(|_| {
                if line.quantity > 0 {
                    unit_cents(rebate.unwrap_or(0), line.quantity)
                } else {
                    0
                }
            }),
            rebate_total_cents: fields.rebate_total.as_ref().map(|_| rebate.unwrap_or(0)),
            freight_pay_mode: fields
                .freight_pay_mode
                .as_ref()
                .and(context.freight_mode)
                .and_then(non_empty_text),
            // 物流公司是整单值：映射了 4023 且有值才显示/写入。
            logistics_company: fields
                .logistics_company
                .as_ref()
                .and(context.logistics_company)
                .and_then(non_empty_text),
        }
    }

    /// 把行级建议性字段写入合同报文；与严格键不同，缺少数据时静默跳过。
    pub(super) fn fill_detail_fields(
        &self,
        payload: &mut Value,
        line: &Line,
        context: &DetailContext<'_>,
    ) {
        let fields = &self.detail_fields;
        let values = self.detail_values(line, context);
        if let (Some(field), Some(value)) =
            (&fields.auxiliary_unit, values.auxiliary_unit.as_deref())
        {
            payload[field] = json!(value);
        }
        if let (Some(field), Some(value)) = (&fields.auxiliary_quantity, values.auxiliary_quantity)
        {
            payload[field] = json!(value);
        }
        for (field, value) in [
            (fields.warehouse.as_ref(), values.warehouse.as_deref()),
            (
                fields.storage_location.as_ref(),
                values.storage_location.as_deref(),
            ),
            (
                fields.outbound_method.as_ref(),
                values.outbound_method.as_deref(),
            ),
        ] {
            if let (Some(field), Some(value)) = (field, value) {
                payload[field] = json!(value);
            }
        }
        if let (Some(field), Some(points)) = (&fields.points, values.points) {
            payload[field] = json!(points);
        }
        if let (Some(field), Some(value)) = (&fields.business_type, values.business_type.as_deref())
        {
            payload[field] = json!(value);
        }
        // 赠送标记（IsGift）不再上传：智邦没有可用落点，赠送由业务类型表达。
        // 单件/合计运费、单件/合计返利、运费支付方式只经 Bridge 补写，不能进入
        // contract/add：生产实测智邦会对这些明细列抛 NRE（Code 500），不是静默忽略。
        // 下方统一剔除按 BRIDGE_ONLY_DETAIL_KEYS 配置的键，作为新增同类列时的兜底。
        if let Some(rebate) = context.line_rebate_cents
            && self.detail_fields.rebate_unit.is_some()
            && line.quantity > 0
            && rebate_advisory_mismatch(unit_cents(rebate, line.quantity), line.quantity, rebate)
        {
            eprintln!(
                "合同明细返利分摊超出四舍五入误差：商品 {} 数量 {} 合计返利 {} 分，单件返利按分四舍五入后与合计相差 {} 分，已按快照写入",
                line.product_id,
                line.quantity,
                rebate,
                unit_cents(rebate, line.quantity) * line.quantity - rebate
            );
        }
        // 优惠政策（4089）同样只经 Bridge 补写，不再写入 contract/add：
        // 老版修改页能回读文本，OpenAPI 新增则静默丢弃所有自定义明细列。
        if let Some(object) = payload.as_object_mut() {
            for key in BRIDGE_ONLY_DETAIL_KEYS {
                if let Some(field) = fields.bridge_only_field(key) {
                    object.remove(field);
                }
            }
        }
    }

    /// 本地有返利/运费、但对应明细列未映射时的不阻断告警：每单每列最多一条。
    /// 合同头只会按 `ZHIBANG_CONTRACT_POLICY_FIELDS` 的实际映射写入，文案随
    /// `policy_keys` 区分「已记录」与「取决于配置」，不写成数据丢失或无条件保证。
    pub(super) fn unmapped_detail_warnings(
        &self,
        snapshot: &Snapshot,
        policy_keys: Option<(&str, &str, Option<&str>, Option<&str>)>,
    ) -> Vec<String> {
        let mut warnings = Vec::new();
        let rebate_header = policy_keys.is_some();
        let freight_header = policy_keys.is_some_and(|(_, _, freight, _)| freight.is_some());
        // 非「正常」行统一记 0 返利，全单返利都是 0 时不应因未映射列发出返利提醒。
        let has_rebate = snapshot
            .lines
            .iter()
            .any(|line| super::line_rebate_cents(snapshot, line).is_some_and(|cents| cents != 0));
        if has_rebate {
            match (
                self.detail_fields.rebate_unit.is_none(),
                self.detail_fields.rebate_total.is_none(),
            ) {
                (true, true) => warnings.push(unmapped_pair_warning(
                    "返利",
                    "单件返利与合计返利",
                    "rebate_unit/rebate_total",
                    rebate_header,
                )),
                (true, false) => warnings.push(unmapped_single_warning(
                    "返利",
                    "单件返利",
                    "合计返利",
                    "rebate_unit",
                    rebate_header,
                )),
                (false, true) => warnings.push(unmapped_single_warning(
                    "返利",
                    "合计返利",
                    "单件返利",
                    "rebate_total",
                    rebate_header,
                )),
                (false, false) => {}
            }
        }
        let has_freight = snapshot.lines.iter().any(|line| line.freight_cents > 0);
        if has_freight {
            match (
                self.detail_fields.freight_unit.is_none(),
                self.detail_fields.freight_total.is_none(),
            ) {
                (true, true) => warnings.push(unmapped_pair_warning(
                    "运费",
                    "单件运费与合计运费",
                    "freight_unit/freight_total",
                    freight_header,
                )),
                (true, false) => warnings.push(unmapped_single_warning(
                    "运费",
                    "单件运费",
                    "合计运费",
                    "freight_unit",
                    freight_header,
                )),
                (false, true) => warnings.push(unmapped_single_warning(
                    "运费",
                    "合计运费",
                    "单件运费",
                    "freight_total",
                    freight_header,
                )),
                (false, false) => {}
            }
        }
        warnings
    }

    pub(super) fn validate_order_mappings(&self, snapshot: &Snapshot) -> Result<()> {
        let header = &snapshot.header;
        super::require_invoice_type(header)?;
        if self.invoice_name(header).is_none() {
            return Err(Error::bad("本单票据类型和税率不在智邦配置中，请重新选择"));
        }
        // 业务类型为建议性键：未映射不再拒绝写入（映射后仅做回查告警）。
        for (value, field, label) in [
            (
                &header.department,
                self.header_fields.department.as_ref(),
                "所属部门",
            ),
            (
                &header.salesperson,
                self.header_fields.salesperson.as_ref(),
                "销售人员",
            ),
            (
                &header.recipient,
                self.header_fields.recipient.as_ref(),
                "收货人",
            ),
            (
                &header.recipient_phone,
                self.header_fields.recipient_phone.as_ref(),
                "收货电话",
            ),
        ] {
            if !value.trim().is_empty() && field.is_none() {
                return Err(Error::bad(&format!("智邦合同尚未映射{label}字段")));
            }
        }
        if snapshot.discount_cents > 0 && self.detail_discount.is_none() {
            return Err(Error::bad("智邦合同尚未映射明细优惠字段"));
        }
        // 选了物流公司就必须配置 4023 映射：不能静默丢掉这个整单值。
        if snapshot
            .logistics_company
            .as_deref()
            .map(str::trim)
            .is_some_and(|company| !company.is_empty())
            && !self.maps_logistics_company()
        {
            return Err(Error::bad("智邦合同尚未映射物流公司明细字段"));
        }
        if header.invoice_plan == super::InvoicePlan::Deferred
            && self.deferred_invoice_mode.is_none()
            && self.deferred_invoice_status.is_none()
        {
            return Err(Error::bad("智邦合同尚未配置延后开票对应值"));
        }
        for line in &snapshot.lines {
            for (value, field, label) in [
                (
                    &line.warehouse,
                    self.detail_fields.warehouse.as_ref(),
                    "仓库",
                ),
                (
                    &line.storage_location,
                    self.detail_fields.storage_location.as_ref(),
                    "库位",
                ),
                (
                    &line.outbound_method,
                    self.detail_fields.outbound_method.as_ref(),
                    "出库方式",
                ),
            ] {
                if !value.trim().is_empty() && field.is_none() {
                    return Err(Error::bad(&format!("智邦合同尚未映射明细{label}字段")));
                }
            }
            if !line.auxiliary_quantity.is_empty()
                && (self.detail_fields.auxiliary_quantity.is_none()
                    || self.detail_fields.auxiliary_unit.is_none())
            {
                return Err(Error::bad("智邦合同尚未映射辅助单位和辅助数量字段"));
            }
            if line.points > 0 && self.detail_fields.points.is_none() {
                return Err(Error::bad("智邦合同尚未映射积分字段"));
            }
        }
        Ok(())
    }

    /// 恢复已创建未关联的合同时，允许明细备注缺少首次提交冻结的
    /// 「〔开单行 NNN〕」标记：核心字段仍逐项严格核对，只有 `Intro` 不参与。
    pub(super) fn verify_recovery_with_plan(
        &self,
        saved: &Value,
        sent: &Value,
        plan: &ContractWritePlanV1,
        total_cents: i64,
        policy_keys: Option<(&str, &str, Option<&str>, Option<&str>)>,
    ) -> Result<()> {
        self.verify_recovery(saved, sent, total_cents, policy_keys)?;
        // 逐行严格核对（定稿 §3.2 第 3 条）：按冻结 Intro（精确或仅缺标记）
        // 把远端行定位到计划行，再核对绑定在该行的 strict 期望。定位不到的
        // 计划行不跳过：没有可证明的逐行核对就拒绝恢复。
        let rows = saved
            .get("contractlist")
            .and_then(Value::as_array)
            .ok_or_else(|| Error::conflict("智邦合同详情缺少明细行，无法核对恢复"))?;
        let mut used = vec![false; rows.len()];
        for line in &plan.lines {
            if line.strict.is_empty() {
                continue;
            }
            let candidates = [line.intro.sent.as_str(), line.intro.original.as_str()];
            let found = rows.iter().enumerate().find(|(row_index, row)| {
                !used[*row_index]
                    && candidates.iter().any(|intro| {
                        Some(*intro)
                            == clean_text(&row["Intro"]).or_else(|| clean_text(&row["intro"]))
                    })
            });
            let Some((row_index, row)) = found else {
                return Err(Error::conflict(&format!(
                    "智邦合同明细无法按冻结备注定位第 {} 行，不能证明逐行严格字段一致；请在智邦核对后重试",
                    line.position
                )));
            };
            used[row_index] = true;
            for expectation in &line.strict {
                // 回读列名与报文列名可能不同（Points→Jf、TaxRate/isTax 小写等）。
                let actual = row
                    .get(&expectation.field)
                    .or_else(|| contract_detail_value(row, &expectation.field));
                if !expectation.matches_value(actual) {
                    return Err(Error::conflict(&format!(
                        "智邦合同明细第 {} 行（{}）的「{}」与订单快照不一致，暂不关联",
                        line.position,
                        line.identity_key.split('\u{1}').next().unwrap_or(""),
                        expectation.field
                    )));
                }
            }
        }
        Ok(())
    }

    pub(super) fn verify_recovery(
        &self,
        saved: &Value,
        sent: &Value,
        total_cents: i64,
        policy_keys: Option<(&str, &str, Option<&str>, Option<&str>)>,
    ) -> Result<()> {
        fn without_intro(value: &Value) -> Value {
            let mut value = value.clone();
            for key in ["contractList", "contractlist"] {
                if let Some(rows) = value.get_mut(key).and_then(Value::as_array_mut) {
                    for row in rows {
                        if let Some(object) = row.as_object_mut() {
                            object.remove("Intro");
                            object.remove("intro");
                        }
                    }
                }
            }
            value
        }
        self.verify(
            &without_intro(saved),
            &without_intro(sent),
            total_cents,
            policy_keys,
        )
    }

    fn verify(
        &self,
        saved: &Value,
        sent: &Value,
        total_cents: i64,
        policy_keys: Option<(&str, &str, Option<&str>, Option<&str>)>,
    ) -> Result<()> {
        let policy_matches = policy_keys.is_none_or(|(rebate, gifts, freight, freight_mode)| {
            catalog::hundredths(&saved[rebate])
                .zip(catalog::hundredths(&sent[rebate]))
                .is_some_and(|(actual, expected)| actual == expected)
                && clean_text(&saved[gifts])
                    .zip(clean_text(&sent[gifts]))
                    .is_some_and(|(actual, expected)| actual == expected)
                && freight.is_none_or(|field| {
                    sent.get(field).is_none_or(|_| {
                        catalog::hundredths(&saved[field])
                            .zip(catalog::hundredths(&sent[field]))
                            .is_some_and(|(actual, expected)| actual == expected)
                    })
                })
                && freight_mode.is_none_or(|field| {
                    sent.get(field).is_none_or(|_| {
                        clean_text(&saved[field])
                            .zip(clean_text(&sent[field]))
                            .is_some_and(|(actual, expected)| actual == expected)
                    })
                })
        });
        let delivery_and_invoice_match =
            ["DeliveryAddress", "DeliveryWay", "Remark", "InvoiceMode"]
                .into_iter()
                .all(|field| {
                    sent.get(field).is_none_or(|expected| {
                        if expected
                            .as_str()
                            .is_some_and(|value| value.trim().is_empty())
                        {
                            return true;
                        }
                        contract_detail_value(saved, field)
                            .is_some_and(|actual| equivalent_value(actual, expected))
                    })
                });
        if !delivery_and_invoice_match {
            return Err(Error::conflict(
                "智邦合同地址、交付方式、备注或开票计划与开单内容不一致，暂不关联",
            ));
        }
        let saved_total = catalog::hundredths(&saved[&self.detail_total]);
        let mut total_matches = saved_total == Some(total_cents);
        if let Some(expected_freight) = sent.get("Extras").and_then(catalog::hundredths) {
            // 旧版本把运费写进原生 Extras 并计入合同金额，回查旧合同时按旧口径核对。
            if saved
                .get("Extras")
                .or_else(|| saved.get("extras"))
                .and_then(catalog::hundredths)
                .is_some_and(|saved_freight| saved_freight != expected_freight)
            {
                return Err(Error::conflict("智邦合同运杂费与订单运费不一致，暂不关联"));
            }
            total_matches |= saved_total == Some(total_cents + expected_freight);
        }
        if clean_text(&saved["Htid"]) != clean_text(&sent["HTId"])
            || saved
                .get("CompanyName")
                .is_some_and(|customer| clean_text(customer) != clean_text(&sent["CompanyName"]))
            || !total_matches
            || !policy_matches
        {
            return Err(Error::conflict(
                "智邦合同编号、客户、总额、返利搭赠或运费承担方式与订单不一致，暂不关联",
            ));
        }
        let expected = line_signatures(
            &sent["contractList"],
            [
                "ProductCode",
                "productUnitName",
                "ProductType",
                "Num",
                "Price",
                "InvoiceTypeName",
            ],
        );
        let actual = line_signatures(
            &saved["contractlist"],
            [
                "Order1",
                self.detail_unit.as_deref().unwrap_or("UnitName"),
                "Type1",
                "num1",
                &self.detail_price,
                "InvoiceType",
            ],
        );
        if actual
            .zip(expected)
            .is_none_or(|(actual, expected)| actual != expected)
        {
            return Err(Error::conflict(
                "智邦合同商品、单位、数量、单价、票据类型或搭赠备注与订单不一致，暂不关联",
            ));
        }
        if let Some(rate) = sent["contractList"]
            .as_array()
            .and_then(|lines| lines.first())
            .and_then(|line| catalog::hundredths(&line["TaxRate"]))
            && saved["contractlist"].as_array().is_none_or(|lines| {
                lines.iter().any(|line| {
                    let actual = line.get("taxRate").or_else(|| line.get("TaxRate"));
                    let tax_included = line.get("isTax").or_else(|| line.get("IsTax"));
                    actual.and_then(catalog::hundredths) != Some(rate)
                        || tax_included.is_some_and(|value| {
                            !matches!(value.as_bool(), Some(true))
                                && !matches!(value.as_str(), Some("是" | "含税"))
                                && catalog::integer(value) != Some(1)
                        })
                })
            })
        {
            return Err(Error::conflict(
                "智邦合同税率或含税标记与订单不一致，暂不关联",
            ));
        }
        let expected = discount_signatures(&sent["contractList"], "Concessions");
        if let Some(field) = self.detail_discount.as_deref()
            && expected
                .as_ref()
                .is_none_or(|lines| lines.iter().any(|line| line.3 != 0))
        {
            let expected =
                expected.ok_or_else(|| Error::conflict("合同预览中的优惠明细无法核对"))?;
            let actual = discount_signatures(&saved["contractlist"], field)
                .ok_or_else(|| Error::conflict("智邦合同未返回优惠明细，暂不关联"))?;
            if actual != expected {
                return Err(Error::conflict(
                    "智邦合同整单优惠与开单内容不一致，暂不关联",
                ));
            }
        }
        let mapped_header_fields = [
            self.header_fields.department.as_deref(),
            self.header_fields.salesperson.as_deref(),
            self.header_fields.recipient.as_deref(),
            self.header_fields.recipient_phone.as_deref(),
        ];
        if mapped_header_fields.into_iter().flatten().any(|field| {
            sent.get(field).is_some_and(|expected| {
                contract_detail_value(saved, field)
                    .is_none_or(|actual| !equivalent_value(actual, expected))
            })
        }) {
            return Err(Error::conflict(
                "智邦合同业务字段与开单内容不一致，暂不关联",
            ));
        }
        let mapped_detail_fields = [
            self.detail_fields.auxiliary_unit.as_deref(),
            self.detail_fields.auxiliary_quantity.as_deref(),
            self.detail_fields.warehouse.as_deref(),
            self.detail_fields.storage_location.as_deref(),
            self.detail_fields.outbound_method.as_deref(),
            self.detail_fields.points.as_deref(),
        ];
        let sent_lines = sent["contractList"].as_array();
        let saved_lines = saved["contractlist"].as_array();
        if let (Some(sent_lines), Some(saved_lines)) = (sent_lines, saved_lines)
            && (sent_lines.len() != saved_lines.len()
                || mapped_detail_fields.into_iter().flatten().any(|field| {
                    let sent_values = sent_lines
                        .iter()
                        .map(|line| line.get(field).cloned().unwrap_or(Value::Null))
                        .collect::<Vec<_>>();
                    let saved_values = saved_lines
                        .iter()
                        .map(|line| {
                            contract_detail_value(line, field)
                                .cloned()
                                .unwrap_or(Value::Null)
                        })
                        .collect::<Vec<_>>();
                    !equivalent_values(&sent_values, &saved_values)
                }))
        {
            return Err(Error::conflict(
                "智邦合同辅助明细与开单内容不一致，暂不关联",
            ));
        }
        Ok(())
    }
}

fn match_invoice_option<'a>(
    options: &'a [InvoiceOption],
    name: &str,
    rate: u8,
) -> Option<&'a InvoiceOption> {
    let name = name.trim();
    let matching_rate = || options.iter().filter(|option| option.rate == rate);
    if let Some(exact) = matching_rate().find(|option| option.name == name) {
        return Some(exact);
    }
    let normalized = name
        .replace('(', "（")
        .replace(')', "）")
        .replace('％', "%");
    let legacy_name = match normalized.as_str() {
        "增值税专用发票" | "增值税普通发票" => format!("{normalized}（{rate}%）"),
        _ => normalized,
    };
    let mut matches = matching_rate().filter(|option| {
        let canonical = option.api_name.as_str();
        option.name == legacy_name
            || canonical == legacy_name
            || option.label == legacy_name
            || [format!("{rate}.00%"), format!("{rate}%")]
                .iter()
                .any(|suffix| {
                    legacy_name
                        .strip_suffix(suffix)
                        .is_some_and(|prefix| prefix.trim_end() == canonical)
                })
    });
    let matched = matches.next()?;
    matches.next().is_none().then_some(matched)
}

fn equivalent_values(sent: &[Value], saved: &[Value]) -> bool {
    if sent.len() != saved.len() {
        return false;
    }
    let mut unmatched = saved.to_vec();
    for sent in sent {
        let Some(index) = unmatched
            .iter()
            .position(|saved| equivalent_value(saved, sent))
        else {
            return false;
        };
        unmatched.swap_remove(index);
    }
    true
}

fn clean_text(value: &Value) -> Option<&str> {
    value.as_str().map(str::trim)
}

fn valid_field_key(field: &str) -> bool {
    if let Some(suffix) = field.strip_prefix("!B__SysCusmf_") {
        return !suffix.is_empty()
            && suffix.len() <= 80
            && suffix
                .bytes()
                .all(|byte| byte.is_ascii_digit() || byte == b'_');
    }
    let mut bytes = field.bytes();
    bytes
        .next()
        .is_some_and(|byte| byte.is_ascii_alphabetic() || byte == b'_')
        && bytes.all(|byte| byte.is_ascii_alphanumeric() || byte == b'_')
}

fn contract_detail_value<'a>(saved: &'a Value, field: &str) -> Option<&'a Value> {
    let native = match field {
        "DeliveryAddress" => "Intro4",
        "DeliveryWay" => "Intro5",
        "Remark" => "Intro2",
        "SeleManName" => "CateName",
        "Points" => "Jf",
        "Concessions" => "concessions",
        _ => field,
    };
    saved.get(native).or_else(|| saved.get(field))
}

/// 判定本次合同报文某行某字段是否处于「已映射但未写入值」状态：
/// 已映射的键在报文中存在但值为空（空串/null/false/0）。
pub(super) fn is_absent_sent_value(sent_line: &Value, field: &str) -> bool {
    match sent_line.get(field) {
        Some(value) => is_absent_value(value),
        None => true,
    }
}

/// 判定合同报文中期望写入的值是否等于「未写入」（空值）：
/// 空串、null、false 或数值 0，视为智邦未回写该明细字段。
/// 回读值为空（空串、null 或只有空白）：说明该列页面没填或保存没落库。
fn is_blank_value(value: &Value) -> bool {
    match value {
        Value::Null => true,
        Value::String(text) => text.trim().is_empty(),
        _ => false,
    }
}

fn is_absent_value(expected: &Value) -> bool {
    match expected {
        Value::Null => true,
        Value::String(text) => text.trim().is_empty(),
        Value::Bool(flag) => !flag,
        Value::Number(number) => number.as_f64() == Some(0.0),
        _ => false,
    }
}

fn equivalent_value(actual: &Value, expected: &Value) -> bool {
    if let Some(expected) = expected.as_f64() {
        return actual
            .as_f64()
            .or_else(|| actual.as_str()?.trim().parse().ok())
            == Some(expected);
    }
    actual == expected
}

type ContractLineSignature<'a> = (&'a str, &'a str, &'a str, i64, i64, &'a str, &'a str);

fn line_signatures<'a>(rows: &'a Value, keys: [&str; 6]) -> Option<Vec<ContractLineSignature<'a>>> {
    let [code, unit, model, qty, price, invoice_type] = keys;
    let mut lines = rows
        .as_array()?
        .iter()
        .map(|line| {
            Some((
                clean_text(&line[code])?,
                clean_text(&line[unit])
                    .filter(|text| !text.bytes().all(|byte| byte.is_ascii_digit()))
                    .or_else(|| clean_text(&line["UnitName"]))
                    .or_else(|| clean_text(&line["productUnitName"]))
                    .or_else(|| {
                        clean_text(&line["Unit"]).filter(|text| {
                            !text.is_empty() && !text.bytes().all(|byte| byte.is_ascii_digit())
                        })
                    })?,
                clean_text(&line[model])
                    .or_else(|| clean_text(&line["ProductType"]))
                    .unwrap_or_default(),
                catalog::whole_quantity(&line[qty])?,
                catalog::hundredths(&line[price])?,
                clean_text(&line[invoice_type]).or_else(|| clean_text(&line["InvoiceTypeName"]))?,
                clean_text(&line["Intro"]).unwrap_or_default(),
            ))
        })
        .collect::<Option<Vec<_>>>()?;
    lines.sort_unstable();
    Some(lines)
}

fn discount_signatures<'a>(
    rows: &'a Value,
    discount_key: &str,
) -> Option<Vec<(&'a str, &'a str, i64, i64)>> {
    let mut lines = rows
        .as_array()?
        .iter()
        .map(|line| {
            Some((
                clean_text(&line["ProductCode"]).or_else(|| clean_text(&line["Order1"]))?,
                clean_text(&line["productUnitName"])
                    .or_else(|| clean_text(&line["UnitName"]))
                    .or_else(|| {
                        clean_text(&line["Unit"]).filter(|text| {
                            !text.is_empty() && !text.bytes().all(|byte| byte.is_ascii_digit())
                        })
                    })?,
                catalog::whole_quantity(&line["Num"])
                    .or_else(|| catalog::whole_quantity(&line["num1"]))?,
                catalog::hundredths(contract_detail_value(line, discount_key)?)?,
            ))
        })
        .collect::<Option<Vec<_>>>()?;
    lines.sort_unstable();
    Some(lines)
}

pub(super) async fn submit(
    identity: Identity,
    State(state): State<AppState>,
    Path(id): Path<String>,
) -> Result<Json<Value>> {
    super::audit::order(
        "contract_submit",
        id.clone(),
        submit_order(identity, state, id, None),
    )
    .await
}

pub(super) async fn approve_and_submit(
    identity: Identity,
    state: AppState,
    id: String,
    revision: i64,
) -> Result<Json<Value>> {
    submit_order(identity, state, id, Some(revision)).await
}

fn check_submission_state(order: &super::Order, revision: Option<i64>) -> Result<()> {
    if order.state == "approved" && (revision.is_none() || order.zhibang_id.is_some()) {
        return Ok(());
    }
    if order.state == "pending" && revision == Some(order.return_revision) {
        return Ok(());
    }
    Err(Error::conflict("订单状态已变化，请刷新后重新操作"))
}

async fn submit_order(
    identity: Identity,
    state: AppState,
    id: String,
    revision: Option<i64>,
) -> Result<Json<Value>> {
    identity.require_staff()?;
    let catalog = &state.catalog;
    let settings = catalog.contract_write_settings().ok_or_else(|| {
        Error(
            StatusCode::SERVICE_UNAVAILABLE,
            "智邦合同写入尚未启用".into(),
        )
    })?;
    let token = Some(identity.token.as_deref().ok_or_else(|| {
        Error(
            StatusCode::FORBIDDEN,
            "请用有合同写入权限的智邦账号登录".into(),
        )
    })?);
    let order = {
        let mut conn = state.db.acquire().await?;
        read_order(&mut conn, &id, &identity).await?
    };
    check_contract_manager(&identity, &order)?;
    if revision.is_some() {
        super::auth::permitted(identity.can_review(order.customer_id))?;
    }
    check_submission_state(&order, revision)?;
    super::audit::contract(&order.number, "submit", "started");
    if order.zhibang_id.is_some() {
        return Ok(Json(visible_order(order, &identity)?));
    }
    if order.zhibang_number.is_some() {
        return Err(Error::conflict("订单已有人工登记的合同号码"));
    }
    let (saved_payload, saved_plan): (Option<String>, Option<String>) = {
        let row = sqlx::query_as::<_, (Option<String>, Option<String>)>(
            "SELECT submitted_payload,submitted_line_plan FROM contract_exports WHERE order_id=?",
        )
        .bind(&id)
        .fetch_optional(&state.db)
        .await?;
        row.unwrap_or((None, None))
    };
    let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
    let mut payload = if let Some(saved) = &saved_payload {
        // 旧记录只有报文、没有计划：按定稿兼容规则从冻结报文重建，不猜写。
        // 计划与报文不一致时直接 409，禁止外部写入（定稿 §1 存储定稿）。
        let frozen: Value = serde_json::from_str(saved)?;
        let plan = match &saved_plan {
            Some(raw) => ContractWritePlanV1::parse(raw)?,
            None => Some(plan_from_frozen_payload(&frozen)?),
        }
        .ok_or_else(|| {
            Error::conflict("冻结的合同逐行计划版本无法识别，请人工核对智邦合同后重试")
        })?;
        plan.check_against_payload_public(&frozen)?;
        frozen
    } else {
        catalog.require_contract_freight_mapping(snapshot.freight_cents)?;
        catalog.require_contract_freight_mode_mapping(snapshot.freight_mode.as_deref())?;
        settings.validate_order_mappings(&snapshot)?;
        let (mut payload, _, _) = contract_payload(catalog, &order, &snapshot)?;
        let date = contract_date(&snapshot, &order)?;
        settings.fill(&mut payload, date, &snapshot.header);
        payload
    };
    let mut validation_error = None;
    // 员工会话仅用于 add_contract；回查与详情优先沿用调用者会话，
    // 调用者没有智邦会话（客户门户、本地管理员）时由 catalog 退回 gateway 身份。
    let mut lookup = catalog
        .lookup_contract(token, &order.number, &snapshot.zhibang_name)
        .await?;
    if matches!(lookup, catalog::ContractLookup::NotFound) && saved_payload.is_none() {
        // 审核/补建不经过 calculate()：首次 add 前对实际快照行做同一成员校验，
        // 防止旧版本留下的脏快照把非法值写进智邦 4102。已发起写入的订单仍先
        // 走上面的回查，只有校验通过才会 add。
        super::validate_snapshot_business_types(&state, &snapshot).await?;
        let write_payload = settings.write_payload(payload.clone())?;
        // 首次 add：报文与冻结逐行计划同一次构造、同一个事务写入。
        let plan = build_contract_write_plan(Some(settings), &mut payload, &snapshot)?;
        let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
        let current = read_order(&mut tx, &id, &identity).await?;
        check_submission_state(&current, revision)?;
        sqlx::query("INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)")
            .bind(&id)
            .bind(&order.number)
            .execute(&mut *tx)
            .await?;
        let claimed = sqlx::query(
            "UPDATE contract_exports SET submitted_payload=?,submitted_line_plan=? WHERE order_id=?
             AND submitted_payload IS NULL AND zhibang_number IS NULL",
        )
        .bind(serde_json::to_string(&payload)?)
        .bind(serde_json::to_string(&plan)?)
        .bind(&id)
        .execute(&mut *tx)
        .await?;
        if claimed.rows_affected() != 1 {
            return Err(Error::conflict("合同状态已变化，请刷新订单并回查"));
        }
        tx.commit().await?;
        super::audit::contract(&order.number, "add", "claimed");
        // A lost response may still mean Zhibang saved the contract. Never send another add for this order.
        if let Err(error) = catalog.add_contract(token, write_payload).await {
            match error.0 {
                StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN => return Err(error),
                StatusCode::UNPROCESSABLE_ENTITY => validation_error = Some(error),
                _ => (),
            }
        }
        lookup = catalog
            .lookup_contract(token, &order.number, &snapshot.zhibang_name)
            .await?;
    }
    let catalog::ContractLookup::Found {
        number,
        id: remote_id,
    } = lookup
    else {
        let outcome = match lookup {
            catalog::ContractLookup::NotFound => "not_found",
            catalog::ContractLookup::Ambiguous => "ambiguous",
            catalog::ContractLookup::CustomerMismatch => "customer_mismatch",
            _ => "incomplete",
        };
        super::audit::contract(&order.number, "lookup", outcome);
        if matches!(lookup, catalog::ContractLookup::NotFound)
            && let Some(error) = validation_error
        {
            sqlx::query("UPDATE contract_exports SET submitted_payload=NULL,submitted_line_plan=NULL WHERE order_id=? AND zhibang_number IS NULL AND submitted_payload=?")
                .bind(&id).bind(serde_json::to_string(&payload)?).execute(&state.db).await?;
            return Err(error);
        }
        let message = match lookup {
            catalog::ContractLookup::NotFound => {
                "智邦尚未返回这张合同，状态待确认。再次操作只会回查"
            }
            catalog::ContractLookup::Ambiguous => "智邦存在多个同编号合同，请人工核对",
            catalog::ContractLookup::CustomerMismatch => "智邦同编号合同的客户与订单不一致",
            _ => "智邦合同查询结果不完整，无法确认唯一合同",
        };
        return Err(Error::conflict(message));
    };
    let mut detail = catalog.contract_detail(token, &remote_id).await?;
    let policy_keys = catalog.contract_policy_keys();
    let verified = settings.verify(
        &detail,
        &payload,
        snapshot.contract_total_cents(),
        policy_keys,
    );
    super::audit::contract(
        &order.number,
        "verify",
        if verified.is_ok() {
            "matched"
        } else {
            "mismatch"
        },
    );
    verified?;
    // 建议性明细字段回查不一致：只记录告警，不拒绝关联。
    let mut advisory = settings.advisory_conflicts(&detail, &payload);
    // 未映射明细列/旧配置降级的不阻断告警：本地有返利/运费但没配对应明细键，
    // 或启动加载的旧配置缺少 4102 映射时，用户至少能在订单告警里看到影响范围。
    let mut detail_warnings: Vec<String> = settings.bridge_config_warnings();
    detail_warnings.extend(settings.unmapped_detail_warnings(&snapshot, policy_keys));
    // 明细自定义列（业务类型、返利/运费、运费支付方式）：OpenAPI 静默忽略，
    // 需经 Bridge 按页面列名补写后再回读核对。
    let detail_rows =
        settings.detail_row_updates_with_expected(&detail, &snapshot, Some(&payload))?;
    if !detail_rows.is_empty() {
        // Bridge 补写也是外部写入：合同已存在（无需 add）时同样在补写前校验快照。
        super::validate_snapshot_business_types(&state, &snapshot).await?;
        match catalog
            .save_contract_detail_rows(&remote_id, &detail_rows)
            .await
        {
            Ok(response) => {
                // Bridge 会跳过实例上不存在的列并写在 report.notes 里；列名写错时
                // 不回读就只剩「键缺失」一条模糊告警，这里把原因带进明细告警。
                let skipped = bridge_skip_notes(&response);
                if !skipped.is_empty() {
                    detail_warnings.push(format!(
                        "智邦合同明细列有跳过项（{}）；请核对配置的明细列名",
                        skipped.join("；")
                    ));
                }
                detail = catalog.contract_detail(token, &remote_id).await?;
                let mismatched: Vec<String> = detail_rows
                    .iter()
                    .filter(|row| {
                        let wanted = &row.business_type;
                        let saved = detail
                            .get("contractlist")
                            .and_then(Value::as_array)
                            .and_then(|rows| {
                                rows.iter().find(|saved| {
                                    catalog::integer(&saved["Id"]) == Some(row.row_id)
                                })
                            })
                            .and_then(|saved| clean_text(&saved[BUSINESS_TYPE_DBNAME]));
                        saved != Some(wanted.as_str())
                    })
                    .map(|row| format!("行 {} 应为「{}」", row.row_id, row.business_type))
                    .collect();
                if mismatched.is_empty() {
                    super::audit::contract(&order.number, "detail_business_type", "saved");
                } else {
                    super::audit::contract(&order.number, "detail_business_type", "mismatch");
                    detail_warnings.push(format!(
                        "智邦合同明细业务类型回读不一致（{}）；请在智邦合同详情手工核对",
                        mismatched.join("、")
                    ));
                }
                // 业务类型已用专用回读核对，不再按「智邦未回写明细字段」告警；
                // 其余明细列用回写后的详情重做三态核对：缺键 / 回读为空 / 值不一致。
                // 桥接专用列不在 add 报文里，改按 Bridge 实际补写的值逐行核对。
                advisory = settings.advisory_conflicts(&detail, &payload);
                advisory.retain(|(_, _, field)| *field != BUSINESS_TYPE_DBNAME);
                advisory.extend(settings.bridged_detail_conflicts(&detail, &detail_rows));
            }
            Err(error) => {
                super::audit::contract(&order.number, "detail_business_type", "failed");
                detail_warnings.push(format!(
                    "智邦合同明细自定义列写入失败：{}；请在智邦合同详情手工补填",
                    error.1
                ));
            }
        }
    }
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    let current = read_order(&mut tx, &id, &identity).await?;
    check_submission_state(&current, revision)?;
    if let Some(existing) = &current.zhibang_number {
        if existing == &number && current.zhibang_id.as_deref() == Some(remote_id.as_str()) {
            return Ok(Json(visible_order(current, &identity)?));
        }
        return Err(Error::conflict("订单已关联其他智邦合同"));
    }
    let duplicate: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM contract_exports WHERE zhibang_number=? OR zhibang_id=?)",
    )
    .bind(&number)
    .bind(&remote_id)
    .fetch_one(&mut *tx)
    .await?;
    if duplicate {
        return Err(Error::conflict("该智邦合同已关联其他订单"));
    }
    let now = local_time();
    if current.state == "pending" {
        sqlx::query("UPDATE orders SET state='approved',approved_at=? WHERE id=?")
            .bind(now.to_rfc3339())
            .bind(&id)
            .execute(&mut *tx)
            .await?;
        sqlx::query(
            "INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,?,'approved',?)",
        )
        .bind(&id)
        .bind(&identity.username)
        .bind(now.to_rfc3339())
        .execute(&mut *tx)
        .await?;
    }
    sqlx::query("INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)")
        .bind(&id)
        .bind(&order.number)
        .execute(&mut *tx)
        .await?;
    sqlx::query(
        "UPDATE contract_exports SET zhibang_number=?, zhibang_id=?, linked_at=? WHERE order_id=?",
    )
    .bind(number)
    .bind(remote_id)
    .bind(now.to_rfc3339())
    .bind(&id)
    .execute(&mut *tx)
    .await?;
    sqlx::query(
        "INSERT OR IGNORE INTO rebate_entries(order_id,month,amount_cents,reason) VALUES(?,?,?,'订单确认返利')",
    )
    .bind(&id)
    .bind(now.format("%Y-%m").to_string())
    .bind(snapshot.confirmed_rebate())
    .execute(&mut *tx)
    .await?;
    for (kind, label, field) in &advisory {
        let detail = match *kind {
            "header_field" => format!("智邦未回写合同头字段：{label}（{field}）"),
            "detail_field_missing" => format!(
                "智邦合同明细回读缺键：{label}（{field}）——该明细行里没有这一列，请核对键名是否属于该实例"
            ),
            "detail_field_empty" => {
                format!(
                    "智邦合同明细回读为空串：{label}（{field}）——键已存在但值为空（页面未填或保存未落库），不算缺键"
                )
            }
            _ => format!("智邦已回写明细字段但值与提交不一致：{label}（{field}）"),
        };
        sqlx::query(
            "INSERT INTO contract_write_notes(order_id,kind,detail,created_at) VALUES(?,?,?,?)",
        )
        .bind(&id)
        .bind(if *kind == "detail_field_empty" {
            "detail_field"
        } else {
            kind
        })
        .bind(detail)
        .bind(now.to_rfc3339())
        .execute(&mut *tx)
        .await?;
    }
    for message in &detail_warnings {
        sqlx::query(
            "INSERT INTO contract_write_notes(order_id,kind,detail,created_at) VALUES(?,?,?,?)",
        )
        .bind(&id)
        .bind("detail_field")
        .bind(message)
        .bind(now.to_rfc3339())
        .execute(&mut *tx)
        .await?;
    }
    let response = visible_order(read_order(&mut tx, &id, &identity).await?, &identity)?;
    tx.commit().await?;
    Ok(Json(response))
}

#[derive(Deserialize)]
pub(super) struct ContractConfirm {
    confirmed_remote_id: String,
    #[serde(default)]
    return_revision: Option<i64>,
}

/// 已创建但本地尚未关联的合同恢复入口。
///
/// 只在调用者明确给出远端 ID 时使用；只回查、不触发 contract/add。
/// 核心字段仍按冻结报文严格核对，明细备注里的「〔开单行 NNN〕」标记允许缺失
/// （这正是无法自动配对的常见历史场景）。无法安全补写的明细组跳过并写入
/// 合同告警，要求在智邦页面人工核对补填。
pub(super) async fn confirm(
    identity: Identity,
    State(state): State<AppState>,
    Path(id): Path<String>,
    Json(input): Json<ContractConfirm>,
) -> Result<Json<Value>> {
    super::audit::order(
        "contract_confirm",
        id.clone(),
        confirm_order(identity, state, id, input),
    )
    .await
}

async fn confirm_order(
    identity: Identity,
    state: AppState,
    id: String,
    input: ContractConfirm,
) -> Result<Json<Value>> {
    identity.require_staff()?;
    let settings = state
        .catalog
        .contract_write_settings()
        .ok_or_else(|| Error::bad("智邦合同写入尚未启用"))?;
    let token = identity
        .token
        .as_deref()
        .ok_or_else(|| Error::bad("请用有合同写入权限的智邦账号登录"))?;
    let order = {
        let mut conn = state.db.acquire().await?;
        read_order(&mut conn, &id, &identity).await?
    };
    check_contract_manager(&identity, &order)?;
    // 定稿恢复入口权限拆分：待审核订单补关联等同审核动作，必须 can_review；
    // 已审核订单只沿用合同管理权限（创建人/审核员皆可）。
    if order.state == "pending" {
        super::auth::permitted(identity.can_review(order.customer_id))?;
    }
    if !order.contract_submitted {
        return Err(Error::conflict(
            "该订单尚未发起合同写入，不能使用核对恢复入口",
        ));
    }
    if !matches!(order.state.as_str(), "pending" | "approved") {
        return Err(Error::conflict(
            "订单状态已变化，不能使用核对恢复入口；请刷新后重试",
        ));
    }
    // 声明版本门禁：调用方必须确认在当前订单版本上操作，避免旧页面
    // 拿着过期状态误关联（定稿 §4）。
    if let Some(revision) = input.return_revision
        && revision != order.return_revision
    {
        return Err(Error::conflict("订单已更新，请刷新后重新核对确认"));
    }
    if let (Some(number), Some(remote)) = (&order.zhibang_number, &order.zhibang_id) {
        if remote == input.confirmed_remote_id.trim() {
            return Ok(Json(visible_order(order, &identity)?));
        }
        return Err(Error::conflict(&format!(
            "订单已关联智邦合同 {number}，与确认的远端 ID 不一致"
        )));
    }
    let confirmed_remote_id = input.confirmed_remote_id.trim().to_owned();
    if confirmed_remote_id.is_empty() || confirmed_remote_id.chars().count() > 50 {
        return Err(Error::bad("请提供 50 字以内的智邦合同远端 ID"));
    }
    let (saved, saved_plan): (Option<String>, Option<String>) = {
        let row = sqlx::query_as::<_, (Option<String>, Option<String>)>(
            "SELECT submitted_payload,submitted_line_plan FROM contract_exports WHERE order_id=?",
        )
        .bind(&id)
        .fetch_optional(&state.db)
        .await?;
        row.unwrap_or((None, None))
    };
    let Some(saved) = saved else {
        return Err(Error::conflict("该订单没有冻结的合同报文，无法核对恢复"));
    };
    let payload: Value = serde_json::from_str(&saved)?;
    // 旧记录没有冻结计划：按定稿兼容规则从冻结报文重建，不猜写映射期望。
    let plan = match &saved_plan {
        Some(raw) => ContractWritePlanV1::parse(raw)?,
        None => Some(plan_from_frozen_payload(&payload)?),
    }
    .ok_or_else(|| Error::conflict("冻结的合同逐行计划版本无法识别，请人工核对智邦合同后重试"))?;
    plan.check_against_payload_public(&payload)?;
    let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
    let lookup = state
        .catalog
        .lookup_contract(Some(token), &order.number, &snapshot.zhibang_name)
        .await?;
    let catalog::ContractLookup::Found {
        number,
        id: remote_id,
    } = lookup
    else {
        let message = match lookup {
            catalog::ContractLookup::NotFound => "智邦未找到这张合同，不能确认关联",
            catalog::ContractLookup::Ambiguous => "智邦存在多个同编号合同，请人工核对",
            catalog::ContractLookup::CustomerMismatch => "智邦同编号合同的客户与订单不一致",
            _ => "智邦合同查询结果不完整，无法确认唯一合同",
        };
        return Err(Error::conflict(message));
    };
    if remote_id != confirmed_remote_id {
        return Err(Error::conflict(&format!(
            "智邦返回的合同远端 ID 为 {remote_id}，与确认的 {confirmed_remote_id} 不一致；请刷新后重新核对"
        )));
    }
    let detail = state
        .catalog
        .contract_detail(Some(token), &remote_id)
        .await?;
    let policy_keys = state.catalog.contract_policy_keys();
    // 恢复核对分两层（定稿 §3.2 第 4 条 + §4）：先整体严格核对（含税、总额、
    // 策略字段），再按冻结计划逐行核对严格字段；无法证明逐行一致则拒绝恢复。
    settings.verify_recovery_with_plan(
        &detail,
        &payload,
        &plan,
        snapshot.contract_total_cents(),
        policy_keys,
    )?;
    let mut warnings = settings.bridge_config_warnings();
    warnings.extend(settings.unmapped_detail_warnings(&snapshot, policy_keys));
    // 显式确认只用于人工核对恢复：不再自动补写明细，避免在无法确认配对时
    // 把 4102/4089 写到错误行。可自动配对的行也要求操作者在智邦核对后手工补填。
    match settings.detail_row_updates_with_expected(&detail, &snapshot, Some(&payload)) {
        Ok(rows) if !rows.is_empty() => warnings.push(format!(
            "人工核对恢复未自动补写合同明细（{} 行可配对）；请在智邦合同详情逐行核对业务类型、优惠政策与返利运费列",
            rows.len()
        )),
        Ok(_) => warnings.push(
            "人工核对恢复未自动补写合同明细；请在智邦合同详情逐行核对业务类型、优惠政策与返利运费列"
                .to_owned(),
        ),
        Err(error) => warnings.push(format!(
            "智邦合同明细无法自动配对：{}；请在智邦合同详情人工核对并补填",
            error.1
        )),
    }
    let now = local_time();
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    let current = read_order(&mut tx, &id, &identity).await?;
    // 事务内重检（定稿 §4）：权限、状态、修订、冻结声明与先前证据一致；
    // 权限在当前连接重读本地角色后判定，避免二次取连接。
    check_contract_manager(&identity, &current)?;
    if current.state == "pending" {
        super::auth::permitted(identity.can_review(current.customer_id))?;
    }
    if !matches!(current.state.as_str(), "pending" | "approved") {
        return Err(Error::conflict(
            "订单状态已变化，不能使用核对恢复入口；请刷新后重试",
        ));
    }
    if input
        .return_revision
        .is_some_and(|revision| revision != current.return_revision)
    {
        return Err(Error::conflict("订单已更新，请刷新后重新核对确认"));
    }
    let frozen: Option<String> =
        sqlx::query_scalar("SELECT submitted_payload FROM contract_exports WHERE order_id=?")
            .bind(&id)
            .fetch_optional(&mut *tx)
            .await?
            .flatten();
    if frozen.as_deref() != Some(saved.as_str()) {
        return Err(Error::conflict(
            "冻结的合同报文已变化，请刷新后重新核对确认",
        ));
    }
    if let Some(existing) = &current.zhibang_id {
        if existing == &remote_id {
            return Ok(Json(visible_order(current, &identity)?));
        }
        return Err(Error::conflict("订单已关联其他智邦合同"));
    }
    let duplicate: bool = sqlx::query_scalar(
        "SELECT EXISTS(SELECT 1 FROM contract_exports WHERE zhibang_number=? OR zhibang_id=?)",
    )
    .bind(&number)
    .bind(&remote_id)
    .fetch_one(&mut *tx)
    .await?;
    if duplicate {
        return Err(Error::conflict("该智邦合同已关联其他订单"));
    }
    if current.state == "pending" {
        sqlx::query("UPDATE orders SET state='approved',approved_at=? WHERE id=?")
            .bind(now.to_rfc3339())
            .bind(&id)
            .execute(&mut *tx)
            .await?;
        sqlx::query(
            "INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,?,'approved',?)",
        )
        .bind(&id)
        .bind(&identity.username)
        .bind(now.to_rfc3339())
        .execute(&mut *tx)
        .await?;
    }
    sqlx::query("INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)")
        .bind(&id)
        .bind(&order.number)
        .execute(&mut *tx)
        .await?;
    sqlx::query(
        "UPDATE contract_exports SET zhibang_number=?, zhibang_id=?, linked_at=? WHERE order_id=?",
    )
    .bind(&number)
    .bind(&remote_id)
    .bind(now.to_rfc3339())
    .bind(&id)
    .execute(&mut *tx)
    .await?;
    sqlx::query(
        "INSERT OR IGNORE INTO rebate_entries(order_id,month,amount_cents,reason) VALUES(?,?,?,'订单确认返利')",
    )
    .bind(&id)
    .bind(now.format("%Y-%m").to_string())
    .bind(snapshot.confirmed_rebate())
    .execute(&mut *tx)
    .await?;
    sqlx::query(
        "INSERT INTO contract_write_notes(order_id,kind,detail,created_at) VALUES(?,?,?,?)",
    )
    .bind(&id)
    .bind("recovery")
    .bind(format!(
        "经人工确认恢复关联智邦合同 {number}（远端 ID {remote_id}）；操作者 {}。请在智邦合同详情核对明细行与自定义列。",
        identity.username
    ))
    .bind(now.to_rfc3339())
    .execute(&mut *tx)
    .await?;
    for message in &warnings {
        sqlx::query(
            "INSERT INTO contract_write_notes(order_id,kind,detail,created_at) VALUES(?,?,?,?)",
        )
        .bind(&id)
        .bind("detail_field")
        .bind(message)
        .bind(now.to_rfc3339())
        .execute(&mut *tx)
        .await?;
    }
    let response = visible_order(read_order(&mut tx, &id, &identity).await?, &identity)?;
    tx.commit().await?;
    Ok(Json(response))
}

pub(super) fn contract_date(
    snapshot: &Snapshot,
    order: &super::Order,
) -> Result<chrono::NaiveDate> {
    chrono::NaiveDate::parse_from_str(&snapshot.header.date, "%Y-%m-%d")
        .ok()
        .or_else(|| {
            order
                .approved_at
                .as_deref()
                .and_then(|value| chrono::DateTime::parse_from_rfc3339(value).ok())
                .map(|date| date.date_naive())
        })
        .ok_or_else(|| Error::conflict("开单日期无效"))
}

#[cfg(test)]
mod tests {
    use super::{BUSINESS_TYPE_DBNAME, Line, Settings, Value};
    use serde_json::json;

    fn contract_request() -> serde_json::Value {
        json!({
            "HTId": "TEST-CURL", "DeliveryAddress": "测试地址", "DeliveryWay": "送货",
            "Remark": "测试备注", "SeleManName": "测试销售员", "InvoiceMode": 0,
            "contractList": [{
                "ProductCode": "TEST-A", "productUnitName": "公斤", "ProductType": "测试型号",
                "Num": 1, "Price": 12, "InvoiceTypeName": "不开票", "TaxRate": 0,
                "Concessions": 0, "Points": 2
            }]
        })
    }

    fn contract_detail(total: &str) -> serde_json::Value {
        json!({
            "Htid": "TEST-CURL", "Intro4": "测试地址", "Intro5": "送货", "Intro2": "测试备注",
            "CateName": "测试销售员", "InvoiceMode": "0", "Money1": total,
            "contractlist": [{
                // 智邦升级后的真实形状：Unit 是单位 ID，单位名称在 UnitName。
                "Order1": "TEST-A", "Unit": "358", "UnitName": "公斤", "Type1": "测试型号",
                "num1": "1.000000000000", "priceAfterTax": "12.000000000000",
                "InvoiceType": "不开票", "taxRate": "0.000000000000",
                "concessions": "0.000000000000", "Jf": "2.00000000"
            }]
        })
    }

    fn advisory_settings() -> Settings {
        marked_settings(Some(2048))
    }

    /// 与 advisory_settings 相同的 Bridge 明细列配置，外加可选的明细备注行标记
    /// 能力开关。定稿 §2：Mock/测试显式启用并验证，缺省即禁用。
    fn marked_settings(limit: Option<usize>) -> Settings {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({
            "points": "Points",
            "business_type": "sysIcusIInheritIdIidI4102",
            "gift_flag": "IsGift",
            "warehouse": "WarehouseName",
            "storage_location": "LocationName",
            "freight_unit": "sysIcusIInheritIdIidI4090",
            "freight_total": "sysIcusIInheritIdIidI4091",
            "rebate_unit": "sysIcusIInheritIdIidI4092",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "discount_policy": "sysIcusIInheritIdIidI4089",
            "freight_pay_mode": "sysIcusIInheritIdIidI4088",
            "logistics_company": "sysIcusIInheritIdIidI4023"
        });
        config["detail_intro_marker_max_utf8_bytes"] = json!(limit);
        Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap()
    }

    fn snapshot_line(value: serde_json::Value) -> Line {
        serde_json::from_value(value).unwrap()
    }

    #[test]
    fn rebate_unit_uses_integer_rounding_and_tolerates_rounding_gap() {
        let settings = advisory_settings();
        let three = snapshot_line(json!({
            "product_id": 9, "code": "TEST-C", "name": "测试商品", "unit": "件",
            "quantity": 3, "price_cents": 5000, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": 0
        }));
        let context = super::DetailContext {
            freight_mode: None,
            line_rebate_cents: Some(100),
            logistics_company: None,
        };
        // 3 件、行返利 100 分：单件四舍五入 33 分，合计保留快照原值 100 分。
        let values = settings.detail_values(&three, &context);
        assert_eq!(values.rebate_unit_cents, Some(33));
        assert_eq!(values.rebate_total_cents, Some(100));
        let mut payload = json!({});
        settings.fill_detail_fields(&mut payload, &three, &context);
        // 返利列只走 Bridge，不得进入 contract/add。
        assert!(payload.get("sysIcusIInheritIdIidI4092").is_none());
        assert!(payload.get("sysIcusIInheritIdIidI4093").is_none());
        assert!(!super::rebate_advisory_mismatch(
            super::unit_cents(100, 3),
            3,
            100
        ));

        let two = snapshot_line(json!({
            "product_id": 10, "code": "TEST-D", "name": "测试商品", "unit": "件",
            "quantity": 2, "price_cents": 15000, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": 0
        }));
        let context = super::DetailContext {
            freight_mode: None,
            line_rebate_cents: Some(3000),
            logistics_company: None,
        };
        let values = settings.detail_values(&two, &context);
        assert_eq!(values.rebate_unit_cents, Some(1500));
        assert_eq!(values.rebate_total_cents, Some(3000));
        let mut payload = json!({});
        settings.fill_detail_fields(&mut payload, &two, &context);
        assert!(payload.get("sysIcusIInheritIdIidI4092").is_none());
        assert!(payload.get("sysIcusIInheritIdIidI4093").is_none());

        // 超出「数量 × 1 分」的偏差才告警。
        assert!(super::rebate_advisory_mismatch(100, 3, 100));
        assert_eq!(super::cents_text(0), "0.00");
        assert_eq!(super::cents_text(5), "0.05");
        assert_eq!(super::cents_text(123456), "1234.56");
    }

    fn settings_with_detail_fields(detail_fields: Value) -> Settings {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = detail_fields;
        Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap()
    }

    fn detail_line(quantity: i64, freight_cents: i64, gift: bool) -> Line {
        snapshot_line(json!({
            "product_id": 9, "code": "TEST-C", "name": "测试商品", "unit": "件",
            "quantity": quantity, "price_cents": 5000, "gift": gift,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": freight_cents
        }))
    }

    /// 构造只含给定快照行的 Snapshot，供 Bridge 补写值推导使用。
    fn bridge_snapshot(lines: Vec<Line>, freight_mode: Option<&str>) -> super::Snapshot {
        serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "freight_mode": freight_mode,
            "rebate_bps": 0, "total_cents": 0, "lines": lines
        }))
        .unwrap()
    }

    /// 开单页预览与合同写入必须同源：同一行、同一上下文推导出的分值
    /// 落到报文里必须与预览完全一致（Issue #14）。
    #[test]
    fn contract_detail_previews_exactly_the_written_detail_values() {
        let settings = advisory_settings();
        let line = detail_line(3, 0, false);
        let context = super::DetailContext {
            freight_mode: None,
            line_rebate_cents: Some(100),
            logistics_company: None,
        };
        let detail = super::ContractDetail::derive(Some(&settings), &line, &context);
        assert!(detail.configured, "已配置映射时必须标记 configured");
        assert_eq!(detail.business_type.as_deref(), Some("正常"));
        // 100 分 3 件：单件按分四舍五入 33，合计保留快照原值 100。
        assert_eq!(detail.rebate_unit_cents, Some(33));
        assert_eq!(detail.rebate_total_cents, Some(100));
        assert_eq!(detail.freight_unit_cents, None);
        assert_eq!(detail.freight_total_cents, None);
        assert_eq!(detail.freight_pay_mode, None);
        assert_eq!(detail.logistics_company, None);

        let mut payload = json!({});
        settings.fill_detail_fields(&mut payload, &line, &context);
        // 预览仍显示返利/运费，但 add 报文只保留非桥接键（4102 等）；IsGift 不再上传。
        assert_eq!(payload["sysIcusIInheritIdIidI4102"], "正常");
        assert!(payload.get("IsGift").is_none());
        for field in [
            "sysIcusIInheritIdIidI4090",
            "sysIcusIInheritIdIidI4091",
            "sysIcusIInheritIdIidI4092",
            "sysIcusIInheritIdIidI4093",
            "sysIcusIInheritIdIidI4088",
        ] {
            assert!(
                payload.get(field).is_none(),
                "{field} 只能走 Bridge，不能进 contract/add"
            );
        }

        // 序列化后所有键都在，未命中的键显式为 null（前端据此显示「未配置/无值」）。
        let serialized = serde_json::to_value(&detail).unwrap();
        for key in [
            "configured",
            "mapped",
            "business_type",
            "rebate_unit_cents",
            "rebate_total_cents",
            "freight_unit_cents",
            "freight_total_cents",
            "freight_pay_mode",
            "logistics_company",
        ] {
            assert!(serialized.get(key).is_some(), "预览缺少键 {key}");
        }
    }

    /// 搭赠行、无返利规则行的返利两列按口径写 0（不是 null）；
    /// 运费、承担方式仍是无数据就不占位；规则命中且算出 0 仍写 0。
    #[test]
    fn contract_detail_writes_zero_rebate_for_gift_and_unrebated_rows() {
        let settings = advisory_settings();
        let gift = detail_line(2, 0, true);
        let detail = super::ContractDetail::derive(
            Some(&settings),
            &gift,
            &super::DetailContext {
                freight_mode: None,
                line_rebate_cents: None,
                logistics_company: None,
            },
        );
        assert_eq!(detail.business_type.as_deref(), Some("赠送"));
        // 映射了返利列：赠品行没有返利也要写 0，不能留 null。
        assert_eq!(detail.rebate_unit_cents, Some(0));
        assert_eq!(detail.rebate_total_cents, Some(0));
        assert_eq!(detail.freight_unit_cents, None);
        assert_eq!(detail.freight_total_cents, None);
        // 没选运费承担方式时预览保持 null，不冒充已选。
        assert_eq!(detail.freight_pay_mode, None);
        let gift_bridge =
            settings.detail_bridge_values(&gift, &bridge_snapshot(vec![gift.clone()], None));
        assert_eq!(gift_bridge["sysIcusIInheritIdIidI4092"], "0.00");
        assert_eq!(gift_bridge["sysIcusIInheritIdIidI4093"], "0.00");

        // 无返利规则、且数量为 0 的行：两列仍写 0，不做除法、不 panic。
        let zero_quantity = detail_line(0, 0, false);
        let detail = super::ContractDetail::derive(
            Some(&settings),
            &zero_quantity,
            &super::DetailContext {
                freight_mode: None,
                line_rebate_cents: None,
                logistics_company: None,
            },
        );
        assert_eq!(detail.rebate_unit_cents, Some(0));
        assert_eq!(detail.rebate_total_cents, Some(0));
        let zero_bridge = settings.detail_bridge_values(
            &zero_quantity,
            &bridge_snapshot(vec![zero_quantity.clone()], None),
        );
        assert_eq!(zero_bridge["sysIcusIInheritIdIidI4092"], "0.00");
        assert_eq!(zero_bridge["sysIcusIInheritIdIidI4093"], "0.00");

        let freight = detail_line(3, 1200, false);
        let context = super::DetailContext {
            freight_mode: Some("客户承担公司代付"),
            line_rebate_cents: Some(0),
            logistics_company: None,
        };
        let detail = super::ContractDetail::derive(Some(&settings), &freight, &context);
        assert_eq!(detail.freight_unit_cents, Some(400));
        assert_eq!(detail.freight_total_cents, Some(1200));
        assert_eq!(detail.freight_pay_mode.as_deref(), Some("客户承担公司代付"));
        assert_eq!(detail.rebate_unit_cents, Some(0));
        assert_eq!(detail.rebate_total_cents, Some(0));

        // 合计列不是智邦公式列：3 件 × 400 分单件运费 = 1200 分，按快照写全。
        let values = settings.detail_values(&freight, &context);
        assert_eq!(values.freight_unit_cents, Some(400));
        assert_eq!(values.freight_total_cents, Some(1200));
        let mut payload = json!({});
        settings.fill_detail_fields(&mut payload, &freight, &context);
        for field in [
            "sysIcusIInheritIdIidI4090",
            "sysIcusIInheritIdIidI4091",
            "sysIcusIInheritIdIidI4092",
            "sysIcusIInheritIdIidI4093",
            "sysIcusIInheritIdIidI4088",
        ] {
            assert!(payload.get(field).is_none(), "{field} 不能进 contract/add");
        }
        // Bridge 补写侧仍按数量×单件算合计并写文本。
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "freight_mode": "客户承担公司代付", "rebate_bps": 0, "total_cents": 1200,
            // 规则命中但算出来是零：Bridge 仍写 0.00，不拿占位或缺键混过去。
            "product_rebate_bps": {"9": 0},
            "lines": [freight.clone()]
        }))
        .unwrap();
        let bridge = settings.detail_bridge_values(&freight, &snapshot);
        assert_eq!(bridge["sysIcusIInheritIdIidI4090"], "4.00");
        assert_eq!(bridge["sysIcusIInheritIdIidI4091"], "12.00");
        assert_eq!(bridge["sysIcusIInheritIdIidI4092"], "0.00");
        assert_eq!(bridge["sysIcusIInheritIdIidI4093"], "0.00");
        assert_eq!(bridge["sysIcusIInheritIdIidI4088"], "客户承担公司代付");
    }

    /// 未配置整个 `detail_fields`、或只映射了部分键时，未映射的键必须是 null，
    /// 而不是用默认值冒充（前端据此区分「未配置」）。
    #[test]
    fn contract_detail_marks_unconfigured_mapping_as_null() {
        let line = detail_line(3, 1200, false);
        let context = super::DetailContext {
            freight_mode: Some("公司承担公司自付"),
            line_rebate_cents: Some(100),
            logistics_company: None,
        };
        let unset = super::ContractDetail::derive(None, &line, &context);
        assert!(!unset.configured);
        assert_eq!(unset.business_type, None);
        assert_eq!(unset.rebate_unit_cents, None);
        assert_eq!(unset.rebate_total_cents, None);
        assert_eq!(unset.freight_unit_cents, None);
        assert_eq!(unset.freight_total_cents, None);
        assert_eq!(unset.freight_pay_mode, None);

        let empty = settings_with_detail_fields(json!({}));
        let detail = super::ContractDetail::derive(Some(&empty), &line, &context);
        assert!(!detail.configured);
        assert_eq!(detail.business_type, None);

        let partial = settings_with_detail_fields(json!({
            "business_type": "sysIcusIInheritIdIidI4102",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "freight_unit": "sysIcusIInheritIdIidI4090"
        }));
        let detail = super::ContractDetail::derive(Some(&partial), &line, &context);
        assert!(detail.configured);
        assert_eq!(detail.business_type.as_deref(), Some("正常"));
        assert_eq!(detail.rebate_unit_cents, None);
        assert_eq!(detail.rebate_total_cents, Some(100));
        assert_eq!(detail.freight_unit_cents, Some(400));
        assert_eq!(detail.freight_total_cents, None);
        assert_eq!(detail.freight_pay_mode, None);
    }

    #[test]
    fn contract_detail_mapped_keys_list_only_configured_fields() {
        let line = detail_line(3, 1200, false);
        let context = super::DetailContext {
            freight_mode: Some("公司承担公司自付"),
            line_rebate_cents: Some(100),
            logistics_company: None,
        };
        let partial = settings_with_detail_fields(json!({
            "business_type": "sysIcusIInheritIdIidI4102",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "freight_unit": "sysIcusIInheritIdIidI4090"
        }));
        let detail = super::ContractDetail::derive(Some(&partial), &line, &context);
        assert_eq!(
            detail.mapped,
            vec!["business_type", "rebate_total_cents", "freight_unit_cents"]
        );
        assert!(
            super::ContractDetail::derive(None, &line, &context)
                .mapped
                .is_empty()
        );
    }

    #[test]
    fn advisory_detail_fields_fill_lines_and_warn_when_not_written_back() {
        let settings = advisory_settings();
        assert_eq!(settings.gift_intro_prefix(), "搭赠");
        assert_eq!(settings.gift_business_type_value(), "赠送");
        assert_eq!(settings.normal_business_type_value(), "正常");

        let sale_line = snapshot_line(json!({
            "product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "公斤",
            "quantity": 2, "price_cents": 1200, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": 500, "points": 3
        }));
        let context = super::DetailContext {
            freight_mode: Some("客户承担客户自付"),
            line_rebate_cents: Some(240),
            logistics_company: None,
        };
        let mut payload = json!({});
        settings.fill_detail_fields(&mut payload, &sale_line, &context);
        assert_eq!(payload["sysIcusIInheritIdIidI4102"], "正常");
        assert!(payload.get("IsGift").is_none());
        // 运费/返利/运费支付方式只走 Bridge，不在 add 报文里。
        for field in [
            "sysIcusIInheritIdIidI4090",
            "sysIcusIInheritIdIidI4091",
            "sysIcusIInheritIdIidI4092",
            "sysIcusIInheritIdIidI4093",
            "sysIcusIInheritIdIidI4088",
        ] {
            assert!(payload.get(field).is_none(), "{field} 不能进 contract/add");
        }
        assert!(payload.get("sysIcusIInheritIdIidI4023").is_none());

        let gift_line = snapshot_line(json!({
            "product_id": 2, "code": "TEST-B", "name": "搭赠商品", "unit": "箱",
            "quantity": 3, "price_cents": 0, "gift": true,
            "policy": "买10送1", "source_product_id": 1,
            "freight_cents": 900
        }));
        let gift_context = super::DetailContext {
            freight_mode: None,
            line_rebate_cents: None,
            logistics_company: None,
        };
        let mut gift_payload = json!({});
        settings.fill_detail_fields(&mut gift_payload, &gift_line, &gift_context);
        assert_eq!(gift_payload["sysIcusIInheritIdIidI4102"], "赠送");
        assert!(gift_payload.get("IsGift").is_none());
        // 4089 改为单行文本后只经 Bridge 补写，不能再进 contract/add。
        assert!(gift_payload.get("sysIcusIInheritIdIidI4089").is_none());
        assert!(gift_payload.get("sysIcusIInheritIdIidI4090").is_none());
        assert!(gift_payload.get("sysIcusIInheritIdIidI4091").is_none());
        assert!(gift_payload.get("sysIcusIInheritIdIidI4092").is_none());
        assert!(gift_payload.get("sysIcusIInheritIdIidI4088").is_none());

        let sent = json!({"contractList": [payload, gift_payload]});
        let saved_empty = json!({"contractlist": [{}, {}]});
        let conflicts = settings.advisory_conflicts(&saved_empty, &sent);
        // 回读里没有这些明细列：标记为 detail_field_missing，与「值不一致」区分。
        assert!(conflicts.contains(&(
            "detail_field_missing",
            "业务类型",
            "sysIcusIInheritIdIidI4102"
        )));
        // 赠送标记不再映射、不再写入，因此也不产生回读告警。
        assert!(!conflicts.iter().any(|(_, label, _)| *label == "赠送标记"));
        let saved_written = json!({"contractlist": [
            {"sysIcusIInheritIdIidI4102": "正常",
             "sysIcusIInheritIdIidI4090": "2.50", "sysIcusIInheritIdIidI4091": "5.00",
             "sysIcusIInheritIdIidI4092": "1.20", "sysIcusIInheritIdIidI4093": "2.40",
             "sysIcusIInheritIdIidI4088": "客户承担客户自付"},
            {"sysIcusIInheritIdIidI4102": "赠送",
             "sysIcusIInheritIdIidI4090": "3.00", "sysIcusIInheritIdIidI4091": "9.00",
             "sysIcusIInheritIdIidI4089": "买10送1"}
        ]});
        assert!(
            settings
                .advisory_conflicts(&saved_written, &sent)
                .is_empty()
        );

        // Bridge 侧：按合同详情行 Id 核对实际补写值，三态告警与 add 报文无关。
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "freight_mode": "客户承担客户自付", "rebate_bps": 0, "total_cents": 2400,
            "product_rebate_per_unit_cents": {"1": 120},
            "lines": [sale_line, gift_line]
        }))
        .unwrap();
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "公斤", "Num": 2,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "12.00"},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 3,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "0.00", "Intro": "搭赠｜买10送1"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 2);
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4090"], "2.50");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4091"], "5.00");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4092"], "1.20");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4093"], "2.40");
        assert_eq!(
            rows[0].fields["sysIcusIInheritIdIidI4088"],
            "客户承担客户自付"
        );
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4090"], "3.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4091"], "9.00");
        // 赠品行没有返利，返利两列也按「每行都写」补 0.00。
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4092"], "0.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4093"], "0.00");
        // 旧快照没有 discount_policy：4089 回退到原 policy（规则名）。
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4089"], "买10送1");
        assert!(!rows[0].fields.contains_key("sysIcusIInheritIdIidI4089"));

        let bridge_missing = settings
            .bridged_detail_conflicts(&json!({"contractlist": [{"Id": 64}, {"Id": 65}]}), &rows);
        assert!(bridge_missing.contains(&(
            "detail_field_missing",
            "单件运费",
            "sysIcusIInheritIdIidI4090"
        )));
        assert!(bridge_missing.contains(&(
            "detail_field_missing",
            "合计返利",
            "sysIcusIInheritIdIidI4093"
        )));
        assert!(bridge_missing.contains(&(
            "detail_field_missing",
            "优惠政策",
            "sysIcusIInheritIdIidI4089"
        )));
        let bridge_written = settings.bridged_detail_conflicts(
            &json!({"contractlist": [
                {"Id": 64, "sysIcusIInheritIdIidI4090": "2.50",
                 "sysIcusIInheritIdIidI4091": "5.00",
                 "sysIcusIInheritIdIidI4092": "1.20",
                 "sysIcusIInheritIdIidI4093": "2.40",
                 "sysIcusIInheritIdIidI4088": "客户承担客户自付"},
                {"Id": 65, "sysIcusIInheritIdIidI4090": "3.00",
                 "sysIcusIInheritIdIidI4091": "9.00",
                 "sysIcusIInheritIdIidI4092": "0.00",
                 "sysIcusIInheritIdIidI4093": "0.00",
                 "sysIcusIInheritIdIidI4089": "买10送1",
                 "sysIcusIInheritIdIidI4088": "客户承担客户自付"}
            ]}),
            &rows,
        );
        assert!(bridge_written.is_empty(), "{bridge_written:?}");
    }

    #[test]
    fn number_fields_config_is_accepted_but_bridge_only_columns_stay_out_of_add() {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({
            "business_type": "sysIcusIInheritIdIidI4102",
            "freight_unit": "sysIcusIInheritIdIidI4090",
            "freight_total": "sysIcusIInheritIdIidI4091",
            "rebate_unit": "sysIcusIInheritIdIidI4092",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            // 旧配置兼容：这些金额列已只走 Bridge，number_fields 不再影响 add 报文。
            "number_fields": [
                "sysIcusIInheritIdIidI4090", "sysIcusIInheritIdIidI4091",
                "sysIcusIInheritIdIidI4092", "sysIcusIInheritIdIidI4093"
            ]
        });
        let settings = Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap();
        let line = snapshot_line(json!({
            "product_id": 7, "code": "TEST-N", "name": "数值列商品", "unit": "件",
            "quantity": 2, "price_cents": 5000, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": 500
        }));
        let context = super::DetailContext {
            freight_mode: None,
            line_rebate_cents: Some(480),
            logistics_company: None,
        };
        let mut payload = json!({});
        settings.fill_detail_fields(&mut payload, &line, &context);
        for field in [
            "sysIcusIInheritIdIidI4090",
            "sysIcusIInheritIdIidI4091",
            "sysIcusIInheritIdIidI4092",
            "sysIcusIInheritIdIidI4093",
        ] {
            assert!(payload.get(field).is_none(), "{field} 不能进 contract/add");
        }
        // Bridge 侧固定按两位小数文本补写，不受 number_fields 影响。
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 10000,
            "product_rebate_per_unit_cents": {"7": 240},
            "lines": [line]
        }))
        .unwrap();
        let bridge = settings.detail_bridge_values(&snapshot.lines[0], &snapshot);
        assert_eq!(bridge["sysIcusIInheritIdIidI4090"], "2.50");
        assert_eq!(bridge["sysIcusIInheritIdIidI4091"], "5.00");
        assert_eq!(bridge["sysIcusIInheritIdIidI4092"], "2.40");
        assert_eq!(bridge["sysIcusIInheritIdIidI4093"], "4.80");
    }

    #[test]
    fn written_but_different_value_is_reported_as_value_mismatch() {
        let settings = advisory_settings();
        let line = snapshot_line(json!({
            "product_id": 8, "code": "TEST-M", "name": "对不上商品", "unit": "件",
            "quantity": 1, "price_cents": 5000, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": 300
        }));
        let snapshot = bridge_snapshot(vec![line], None);
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-M", "productUnitName": "件", "Num": 1, "priceAfterTax": "50.00"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 1);
        let saved = json!({"contractlist": [{
            "Id": 64, "sysIcusIInheritIdIidI4090": "9.00", "sysIcusIInheritIdIidI4091": "9.00"
        }]});
        let conflicts = settings.bridged_detail_conflicts(&saved, &rows);
        assert!(conflicts.contains(&("detail_field", "单件运费", "sysIcusIInheritIdIidI4090")));
        assert!(!conflicts.contains(&(
            "detail_field_missing",
            "单件运费",
            "sysIcusIInheritIdIidI4090"
        )));
    }

    #[test]
    fn blank_readback_is_reported_as_empty_not_written() {
        let settings = advisory_settings();
        let line = snapshot_line(json!({
            "product_id": 10, "code": "TEST-E", "name": "空回读商品", "unit": "件",
            "quantity": 1, "price_cents": 5000, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": 150
        }));
        let snapshot = bridge_snapshot(vec![line], None);
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-E", "productUnitName": "件", "Num": 1, "priceAfterTax": "50.00"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 1);
        // 样本合同证明：未填的列是「键在、值为空串」，不是缺键。
        let saved = json!({"contractlist": [{
            "Id": 64,
            "sysIcusIInheritIdIidI4090": "", "sysIcusIInheritIdIidI4091": "",
            "sysIcusIInheritIdIidI4102": "正常", "IsGift": "否"
        }]});
        let conflicts = settings.bridged_detail_conflicts(&saved, &rows);
        assert!(conflicts.contains(&(
            "detail_field_empty",
            "单件运费",
            "sysIcusIInheritIdIidI4090"
        )));
        assert!(conflicts.contains(&(
            "detail_field_empty",
            "合计运费",
            "sysIcusIInheritIdIidI4091"
        )));
        assert!(!conflicts.contains(&(
            "detail_field_missing",
            "单件运费",
            "sysIcusIInheritIdIidI4090"
        )));
    }

    #[test]
    fn unwritten_mapped_column_with_blank_readback_is_not_reported() {
        let settings = advisory_settings();
        let line = snapshot_line(json!({
            "product_id": 11, "code": "TEST-U", "name": "未写列商品", "unit": "件",
            "quantity": 1, "price_cents": 5000, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": 0
        }));
        let mut payload = json!({});
        settings.fill_detail_fields(
            &mut payload,
            &line,
            &super::DetailContext {
                freight_mode: None,
                line_rebate_cents: None,
                logistics_company: None,
            },
        );
        // 物流公司、运费支付方式、运费没有数据源：报文里不出现这些键。
        for field in [
            "sysIcusIInheritIdIidI4023",
            "sysIcusIInheritIdIidI4088",
            "sysIcusIInheritIdIidI4090",
            "sysIcusIInheritIdIidI4091",
            "sysIcusIInheritIdIidI4092",
            "sysIcusIInheritIdIidI4093",
        ] {
            assert!(payload.get(field).is_none(), "{field} 不应写入");
        }
        let snapshot = bridge_snapshot(vec![line], None);
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-U", "productUnitName": "件", "Num": 1, "priceAfterTax": "50.00"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 1);
        // 返利两列映射后每行写 0.00；未写的运费/承担方式仍不出现。
        assert_eq!(rows[0].fields.len(), 2);
        // 未填列回读是「键在、值为空串」，但本次没写就不参与判断；
        // 写了的返利列回读是 0.00，也不应报不一致。
        let saved = json!({"contractlist": [{
            "Id": 64,
            "sysIcusIInheritIdIidI4023": "",
            "sysIcusIInheritIdIidI4088": "",
            "sysIcusIInheritIdIidI4090": "0.00",
            "sysIcusIInheritIdIidI4091": "0.00",
            "sysIcusIInheritIdIidI4092": "0.00",
            "sysIcusIInheritIdIidI4093": "0.00",
            "sysIcusIInheritIdIidI4102": "正常",
            "IsGift": "否"
        }]});
        assert!(settings.bridged_detail_conflicts(&saved, &rows).is_empty());
    }

    fn logistics_settings() -> Settings {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({
            "business_type": "sysIcusIInheritIdIidI4102",
            "logistics_company": "sysIcusIInheritIdIidI4023"
        });
        Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap()
    }

    /// 物流公司 4023：整单一个值写进合同明细每行（销售行与搭赠行同值），
    /// 但只能经 Bridge 合同修改页补写，绝不能出现在 contract/add 报文里。
    #[test]
    fn logistics_company_is_written_to_every_bridge_row_and_never_to_add() {
        let settings = logistics_settings();
        let sale = snapshot_line(json!({
            "product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "公斤",
            "quantity": 2, "price_cents": 1200, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": 0
        }));
        let gift = snapshot_line(json!({
            "product_id": 2, "code": "TEST-B", "name": "搭赠商品", "unit": "箱",
            "quantity": 3, "price_cents": 0, "gift": true,
            "policy": "买10送1", "source_product_id": 1,
            "freight_cents": 0
        }));
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "logistics_company": "顺丰速运",
            "rebate_bps": 0, "total_cents": 2400, "lines": [sale, gift]
        }))
        .unwrap();
        assert_eq!(
            settings.mapped_detail_labels(),
            vec![
                ("业务类型", "sysIcusIInheritIdIidI4102"),
                ("物流公司", "sysIcusIInheritIdIidI4023"),
            ]
        );
        for line in &snapshot.lines {
            let context = super::DetailContext {
                freight_mode: None,
                line_rebate_cents: None,
                logistics_company: snapshot.logistics_company.as_deref(),
            };
            // 开单页预览与写入同源：两行都看到整单的物流公司。
            assert_eq!(
                settings
                    .detail_values(line, &context)
                    .logistics_company
                    .as_deref(),
                Some("顺丰速运")
            );
            let mut payload = json!({});
            settings.fill_detail_fields(&mut payload, line, &context);
            assert!(
                payload.get("sysIcusIInheritIdIidI4023").is_none(),
                "4023 只能走 Bridge，不能进 contract/add"
            );
        }

        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "公斤", "Num": 2, "priceAfterTax": "12.00"},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 3, "priceAfterTax": "0.00", "Intro": "搭赠｜买10送1"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 2);
        for row in &rows {
            assert_eq!(row.fields["sysIcusIInheritIdIidI4023"], "顺丰速运");
        }
        assert_eq!(rows[0].business_type, "正常");
        assert_eq!(rows[1].business_type, "赠送");

        // 回读同值：无告警；缺键/空串/值不一致分别报三态。
        let saved = json!({"contractlist": [
            {"Id": 64, "sysIcusIInheritIdIidI4102": "正常",
             "sysIcusIInheritIdIidI4023": "顺丰速运"},
            {"Id": 65, "sysIcusIInheritIdIidI4102": "赠送",
             "sysIcusIInheritIdIidI4023": "顺丰速运"}
        ]});
        assert!(settings.bridged_detail_conflicts(&saved, &rows).is_empty());

        let missing = json!({"contractlist": [
            {"Id": 64, "sysIcusIInheritIdIidI4102": "正常"},
            {"Id": 65, "sysIcusIInheritIdIidI4102": "赠送",
             "sysIcusIInheritIdIidI4023": "顺丰速运"}
        ]});
        assert!(
            settings
                .bridged_detail_conflicts(&missing, &rows)
                .contains(&(
                    "detail_field_missing",
                    "物流公司",
                    "sysIcusIInheritIdIidI4023"
                ))
        );

        let empty = json!({"contractlist": [
            {"Id": 64, "sysIcusIInheritIdIidI4102": "正常",
             "sysIcusIInheritIdIidI4023": ""},
            {"Id": 65, "sysIcusIInheritIdIidI4102": "赠送",
             "sysIcusIInheritIdIidI4023": "顺丰速运"}
        ]});
        assert!(settings.bridged_detail_conflicts(&empty, &rows).contains(&(
            "detail_field_empty",
            "物流公司",
            "sysIcusIInheritIdIidI4023"
        )));

        let different = json!({"contractlist": [
            {"Id": 64, "sysIcusIInheritIdIidI4102": "正常",
             "sysIcusIInheritIdIidI4023": "京东物流"},
            {"Id": 65, "sysIcusIInheritIdIidI4102": "赠送",
             "sysIcusIInheritIdIidI4023": "顺丰速运"}
        ]});
        assert!(
            settings
                .bridged_detail_conflicts(&different, &rows)
                .contains(&("detail_field", "物流公司", "sysIcusIInheritIdIidI4023"))
        );

        // 没选物流公司：Bridge 行里不出现 4023，也不占位。
        let without: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 0,
            "lines": [{"product_id": 1, "code": "TEST-A", "name": "测试商品",
                       "unit": "公斤", "quantity": 2, "price_cents": 1200, "gift": false}]
        }))
        .unwrap();
        let rows = settings
            .detail_row_updates(
                &json!({"contractlist": [
                    {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "公斤", "Num": 2, "priceAfterTax": "12.00"}
                ]}),
                &without,
            )
            .unwrap();
        assert!(!rows[0].fields.contains_key("sysIcusIInheritIdIidI4023"));
    }

    /// 选了物流公司却没映射 4023：提交前必须明确拒绝，不能静默丢整单值。
    #[test]
    fn unmapped_logistics_company_is_rejected_before_submit() {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({
            "points": "Points",
            "business_type": "sysIcusIInheritIdIidI4102"
        });
        let settings = Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap();
        let mut snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "logistics_company": "顺丰速运",
            "rebate_bps": 0, "total_cents": 1200,
            "header": {"invoice_type": "不开票", "invoice_tax_rate": 0},
            "lines": [{"product_id": 1, "code": "TEST-A", "name": "测试商品",
                       "unit": "公斤", "quantity": 2, "price_cents": 1200, "gift": false}]
        }))
        .unwrap();
        let error = settings
            .validate_order_mappings(&snapshot)
            .expect_err("未映射 4023 必须拒绝");
        assert_eq!(error.1, "智邦合同尚未映射物流公司明细字段");

        // 自提/未选值不触发该检查。
        snapshot.logistics_company = None;
        settings
            .validate_order_mappings(&snapshot)
            .expect("没有物流公司时不应要求 4023 映射");
    }

    #[test]
    fn business_type_updates_map_detail_rows_to_gift_and_normal_lines() {
        let settings = advisory_settings();
        assert!(settings.bridges_business_type());
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 2400,
            "lines": [
                {"product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "箱",
                 "quantity": 2, "price_cents": 1200, "gift": false},
                {"product_id": 2, "code": "TEST-B", "name": "搭赠商品", "unit": "箱",
                 "quantity": 1, "price_cents": 0, "gift": true}
            ]
        }))
        .unwrap();
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "12.00"},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "0.00", "Intro": "搭赠｜买10送1"},
            {"Id": 66, "ProductCode": "UNKNOWN", "productUnitName": "箱", "Num": 1,
             "priceAfterTax": "12.00", "Intro": ""}
        ]});
        // 定稿 §3.2 覆盖检查：任何远端行都要计入，非本单商品直接冲突，不再跳过。
        let error = settings
            .business_type_updates(&detail, &snapshot)
            .expect_err("陌生行必须冲突");
        assert_eq!(error.0, crate::StatusCode::CONFLICT);
        let matched = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "12.00", "Intro": ""},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "0.00", "Intro": "搭赠"}
        ]});
        assert_eq!(
            settings.business_type_updates(&matched, &snapshot).unwrap(),
            vec![(64, "正常".to_owned()), (65, "赠送".to_owned())]
        );

        // 未映射业务类型时不启用 bridge 写入。
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({"points": "Points"});
        let plain = Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap();
        assert!(!plain.bridges_business_type());
        assert!(
            plain
                .business_type_updates(&detail, &snapshot)
                .unwrap()
                .is_empty()
        );
    }

    /// 显式行值（含手工改过的搭赠行）同时进入开单预览、contract/add 与 Bridge 补写；
    /// 行值优先于配置的正常/赠送默认值。
    #[test]
    fn explicit_line_business_type_overrides_defaults_in_preview_and_add() {
        let settings = advisory_settings();
        let snapshot = bridge_snapshot(
            vec![
                snapshot_line(json!({
                    "product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "箱",
                    "quantity": 2, "price_cents": 1200, "gift": false,
                    "business_type": "促销"
                })),
                snapshot_line(json!({
                    "product_id": 2, "code": "TEST-B", "name": "搭赠商品", "unit": "箱",
                    "quantity": 1, "price_cents": 0, "gift": true,
                    "business_type": "样品"
                })),
            ],
            None,
        );
        for (line, expected) in snapshot.lines.iter().zip(["促销", "样品"]) {
            let detail = super::ContractDetail::derive(
                Some(&settings),
                line,
                &super::DetailContext {
                    freight_mode: None,
                    line_rebate_cents: None,
                    logistics_company: None,
                },
            );
            assert_eq!(detail.business_type.as_deref(), Some(expected));
            let mut payload = json!({});
            settings.fill_detail_fields(
                &mut payload,
                line,
                &super::DetailContext {
                    freight_mode: None,
                    line_rebate_cents: None,
                    logistics_company: None,
                },
            );
            assert_eq!(payload[BUSINESS_TYPE_DBNAME], expected);
        }
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2, "priceAfterTax": "12.00"},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1, "priceAfterTax": "0.00", "Intro": "搭赠"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows[0].business_type, "促销");
        assert_eq!(rows[1].business_type, "样品");
    }

    /// 拆分的搭赠行：每行用自己的 business_type 写 4102，用行名写 4089，
    /// 即使两行商品编码、单位、数量完全相同也不能串行。
    #[test]
    fn split_gift_lines_write_their_own_business_type_and_discount_policy() {
        let settings = advisory_settings();
        let gift = |business_type: &str, policy: &str| {
            snapshot_line(json!({
                "product_id": 2, "code": "TEST-GIFT", "name": "搭赠商品", "unit": "箱",
                "quantity": 1, "price_cents": 0, "gift": true,
                "business_type": business_type, "policy": policy
            }))
        };
        let snapshot = bridge_snapshot(vec![gift("赠送", "名A"), gift("促销", "名B")], None);
        let detail = json!({"contractlist": [
            {"Id": 70, "ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1,
             "Intro": "搭赠｜名A", "priceAfterTax": "0.00"},
            {"Id": 71, "ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1,
             "Intro": "搭赠｜名B", "priceAfterTax": "0.00"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 2);
        assert_eq!(rows[0].row_id, 70);
        assert_eq!(rows[0].business_type, "赠送");
        assert_eq!(
            rows[0]
                .fields
                .get("sysIcusIInheritIdIidI4089")
                .map(String::as_str),
            Some("名A")
        );
        assert_eq!(rows[1].row_id, 71);
        assert_eq!(rows[1].business_type, "促销");
        assert_eq!(
            rows[1]
                .fields
                .get("sysIcusIInheritIdIidI4089")
                .map(String::as_str),
            Some("名B")
        );

        // 回归 P1：智邦详情返回顺序交换时，仍按原始 Intro 对应到快照行，
        // 而不是把 4102/4089 写进返回顺序的第一行。
        let swapped = json!({"contractlist": [
            {"Id": 71, "ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1,
             "Intro": "搭赠｜名B", "priceAfterTax": "0.00"},
            {"Id": 70, "ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1,
             "Intro": "搭赠｜名A", "priceAfterTax": "0.00"}
        ]});
        let swapped_rows = settings.detail_row_updates(&swapped, &snapshot).unwrap();
        // 稳定顺序：按快照行号排列（快照 row0=名A/赠送，row1=名B/促销）。
        assert_eq!(swapped_rows[0].row_id, 70);
        assert_eq!(swapped_rows[0].business_type, "赠送");
        assert_eq!(swapped_rows[1].row_id, 71);
        assert_eq!(swapped_rows[1].business_type, "促销");
        assert_eq!(
            swapped_rows[1]
                .fields
                .get("sysIcusIInheritIdIidI4089")
                .map(String::as_str),
            Some("名B")
        );
    }

    /// 同键赠品行没有任何可回读区分字段时，宁可返回冲突错误，也不能按顺序猜行。
    #[test]
    fn ambiguous_same_key_gift_rows_return_a_conflict() {
        let settings = advisory_settings();
        let snapshot = bridge_snapshot(
            vec![
                snapshot_line(json!({
                    "product_id": 2, "code": "TEST-GIFT", "name": "搭赠商品", "unit": "箱",
                    "quantity": 1, "price_cents": 0, "gift": true,
                    "business_type": "赠送", "policy": "名A"
                })),
                snapshot_line(json!({
                    "product_id": 2, "code": "TEST-GIFT", "name": "搭赠商品", "unit": "箱",
                    "quantity": 1, "price_cents": 0, "gift": true,
                    "business_type": "促销", "policy": "名B"
                })),
            ],
            None,
        );
        let detail = json!({"contractlist": [
            {"Id": 70, "ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1, "priceAfterTax": "0.00"},
            {"Id": 71, "ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1, "priceAfterTax": "0.00"}
        ]});
        let error = match settings.detail_row_updates(&detail, &snapshot) {
            Ok(rows) => panic!("应返回冲突，实际生成 {} 行", rows.len()),
            Err(error) => error,
        };
        assert_eq!(error.0, crate::StatusCode::CONFLICT);
        // 定稿 §3.2：备注不匹配不退回商品或价格，缺备注时直接按无法精确匹配拒绝。
        assert!(
            error
                .1
                .message
                .contains("无法与订单快照按身份和备注精确匹配"),
            "{error:?}"
        );
    }

    /// 老快照没有 business_type 字段：读回为 None，写入按正常/赠送默认值回退；
    /// 重新序列化也不补字段，避免把派生默认值写死进历史快照。
    #[test]
    fn recovery_verification_ignores_frozen_intro_markers_only() {
        let settings = advisory_settings();
        let mut request = contract_request();
        request["contractList"][0]["Intro"] = json!("搭赠｜买十赠二〔开单行 002〕");
        let detail = contract_detail("12.00");
        let error = settings
            .verify(&detail, &request, 1200, None)
            .expect_err("缺标记时普通核对应失败");
        assert_eq!(error.0, crate::StatusCode::CONFLICT);
        settings
            .verify_recovery(&detail, &request, 1200, None)
            .expect("恢复核对应忽略标记");
        request["contractList"][0]["Price"] = json!(13.0);
        assert!(
            settings
                .verify_recovery(&detail, &request, 1200, None)
                .is_err(),
            "恢复核对仍须严格核对商品、数量与价格"
        );
    }

    #[test]
    fn empty_named_split_rows_get_frozen_markers_and_pair_after_reorder() {
        let settings = advisory_settings();
        let lines = vec![
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-GIFT", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 0, "gift": false, "note": "",
                "business_type": "正常"
            })),
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-GIFT", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 0, "gift": true, "note": "搭赠｜买十赠二",
                "policy": "买十赠二", "discount_policy": "买十赠二", "business_type": "赠送"
            })),
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-GIFT", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 0, "gift": true, "note": "搭赠｜买十赠二",
                "policy": "买十赠二", "discount_policy": "买十赠二", "business_type": "促销"
            })),
        ];
        let snapshot = bridge_snapshot(lines, None);
        let mut payload = json!({"contractList": [
            {"ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1, "Price": 0.0, "Intro": ""},
            {"ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买十赠二", BUSINESS_TYPE_DBNAME: "赠送"},
            {"ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买十赠二", BUSINESS_TYPE_DBNAME: "促销"}
        ]});
        super::prepare_contract_detail_identity(Some(&settings), &mut payload, &snapshot).unwrap();
        assert_eq!(payload["contractList"][0]["Intro"], "");
        assert!(
            payload["contractList"][1]["Intro"]
                .as_str()
                .unwrap()
                .ends_with("〔开单行 002〕")
        );
        assert!(
            payload["contractList"][2]["Intro"]
                .as_str()
                .unwrap()
                .ends_with("〔开单行 003〕")
        );
        // 详情换序且 Unit 是数字 ID，真实形状只靠 UnitName 配对。
        let detail = json!({"contractlist": [
            {"Id": 71, "Order1": "TEST-GIFT", "Unit": "909", "UnitName": "箱",
             "num1": "1.000000000000", "priceAfterTax": "0.000000000000",
             "Intro": payload["contractList"][2]["Intro"]},
            {"Id": 70, "Order1": "TEST-GIFT", "Unit": "909", "UnitName": "箱",
             "num1": "1.000000000000", "priceAfterTax": "0.000000000000",
             "Intro": payload["contractList"][1]["Intro"]},
            {"Id": 69, "Order1": "TEST-GIFT", "Unit": "909", "UnitName": "箱",
             "num1": "1.000000000000", "priceAfterTax": "0.000000000000",
             "Intro": payload["contractList"][0]["Intro"]}
        ]});
        let updates = settings
            .detail_row_updates_with_expected(&detail, &snapshot, Some(&payload))
            .unwrap();
        assert_eq!(updates.len(), 3);
        // 稳定顺序：按快照行号排列（换序详情按 Intro 归位，不受返回顺序影响）。
        assert_eq!(updates[0].row_id, 69);
        assert_eq!(updates[0].business_type, "正常");
        assert_eq!(updates[1].row_id, 70);
        assert_eq!(updates[1].business_type, "赠送");
        assert!(updates[1].fields.values().any(|value| value == "买十赠二"));
        assert_eq!(updates[2].row_id, 71);
        assert_eq!(updates[2].business_type, "促销");
    }

    #[test]
    fn normal_and_promotion_same_key_rows_are_marked_and_paired() {
        let settings = advisory_settings();
        let lines = vec![
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-N", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 1200, "gift": false, "note": "",
                "business_type": "正常"
            })),
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-N", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 1200, "gift": false, "note": "",
                "business_type": "促销"
            })),
        ];
        let snapshot = bridge_snapshot(lines, None);
        let mut payload = json!({"contractList": [
            {"ProductCode": "TEST-N", "productUnitName": "箱", "Num": 1, "Price": 12.0,
             "Intro": "", BUSINESS_TYPE_DBNAME: "正常"},
            {"ProductCode": "TEST-N", "productUnitName": "箱", "Num": 1, "Price": 12.0,
             "Intro": "", BUSINESS_TYPE_DBNAME: "促销"}
        ]});
        super::prepare_contract_detail_identity(Some(&settings), &mut payload, &snapshot).unwrap();
        assert_eq!(payload["contractList"][0]["Intro"], "〔开单行 001〕");
        assert_eq!(payload["contractList"][1]["Intro"], "〔开单行 002〕");
        let detail = json!({"contractlist": [
            {"Id": 82, "Order1": "TEST-N", "Unit": "909", "UnitName": "箱",
             "num1": "1", "priceAfterTax": "12.0", "Intro": "〔开单行 002〕"},
            {"Id": 81, "Order1": "TEST-N", "Unit": "909", "UnitName": "箱",
             "num1": "1", "priceAfterTax": "12.0", "Intro": "〔开单行 001〕"}
        ]});
        let updates = settings
            .detail_row_updates_with_expected(&detail, &snapshot, Some(&payload))
            .unwrap();
        // 稳定顺序：按快照行号排列（换序详情按 Intro 归位）。
        assert_eq!(updates[0].row_id, 81);
        assert_eq!(updates[0].business_type, "正常");
        assert_eq!(updates[1].row_id, 82);
        assert_eq!(updates[1].business_type, "促销");
    }

    #[test]
    fn unmarkable_same_key_rows_are_rejected_before_contract_add() {
        // 能力开关启用但预算极小：标记追加后超预算，首次 add 前返回可操作 400。
        let settings = marked_settings(Some(64));
        let long_note = "备".repeat(40);
        let lines = vec![
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-GIFT", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 0, "gift": true, "note": long_note,
                "policy": "买十赠二", "discount_policy": "买十赠二", "business_type": "赠送"
            })),
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-GIFT", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 0, "gift": true, "note": long_note,
                "policy": "买十赠二", "discount_policy": "买十赠二", "business_type": "促销"
            })),
        ];
        let snapshot = bridge_snapshot(lines, None);
        let intro = super::contract_line_intro(Some(&settings), &snapshot.lines[0]);
        let mut payload = json!({"contractList": [
            {"ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1, "Price": 0.0,
             "Intro": intro, BUSINESS_TYPE_DBNAME: "赠送"},
            {"ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1, "Price": 0.0,
             "Intro": intro, BUSINESS_TYPE_DBNAME: "促销"}
        ]});
        let error =
            super::prepare_contract_detail_identity(Some(&settings), &mut payload, &snapshot)
                .unwrap_err();
        assert_eq!(error.0, crate::StatusCode::BAD_REQUEST);
        assert!(error.1.message.contains("超过本实例的明细备注上限"));
        assert!(error.1.message.contains("行（TEST-GIFT）"));
    }

    #[test]
    fn marker_capability_disabled_rejects_same_key_rows_before_add() {
        // 能力开关缺省禁用：需要标记的同键行在首次 add 前返回可操作 400。
        let settings = marked_settings(None);
        let lines = vec![
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-GIFT", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 0, "gift": true, "note": "",
                "policy": "买十赠二", "discount_policy": "买十赠二", "business_type": "赠送"
            })),
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-GIFT", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 0, "gift": true, "note": "",
                "policy": "买十赠二", "discount_policy": "买十赠二", "business_type": "促销"
            })),
        ];
        let snapshot = bridge_snapshot(lines, None);
        let mut payload = json!({"contractList": [
            {"ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买十赠二"},
            {"ProductCode": "TEST-GIFT", "productUnitName": "箱", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买十赠二"}
        ]});
        let error =
            super::prepare_contract_detail_identity(Some(&settings), &mut payload, &snapshot)
                .unwrap_err();
        assert_eq!(error.0, crate::StatusCode::BAD_REQUEST);
        assert!(error.1.message.contains("尚未启用明细备注行标记"));
        assert!(error.1.message.contains("第 2 行（TEST-GIFT）"));
    }

    /// 定稿 §6「仓库、库位或优惠互换」：同键两行仓库/库位互换后，多行桶的
    /// 等价配对必须拒绝（严格字段属校验值，不能被身份掩盖），不能静默按
    /// 顺序把仓库值配给另一行。
    #[test]
    fn warehouse_swap_inside_same_identity_bucket_rejects_pairing() {
        let settings = advisory_settings();
        let lines = vec![
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-W", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 1200, "gift": false, "note": "批A",
                "warehouse": "一号仓", "storage_location": "A-01",
                "business_type": "正常"
            })),
            snapshot_line(json!({
                "product_id": 1, "code": "TEST-W", "name": "测试商品", "unit": "箱",
                "quantity": 1, "price_cents": 1200, "gift": false, "note": "批B",
                "warehouse": "二号仓", "storage_location": "B-02",
                "business_type": "正常"
            })),
        ];
        let snapshot = bridge_snapshot(lines, None);
        // 组内 strict 不同：冻结时应加标记（〔开单行 001/002〕）。
        let mut payload = json!({"contractList": [
            {"ProductCode": "TEST-W", "productUnitName": "箱", "Num": 1, "Price": 12.0,
             "InvoiceTypeName": "不开票", "Concessions": 0, "Intro": ""},
            {"ProductCode": "TEST-W", "productUnitName": "箱", "Num": 1, "Price": 12.0,
             "InvoiceTypeName": "不开票", "Concessions": 0, "Intro": ""}
        ]});
        super::prepare_contract_detail_identity(Some(&settings), &mut payload, &snapshot).unwrap();
        assert!(
            payload["contractList"][0]["Intro"]
                .as_str()
                .unwrap()
                .ends_with("〔开单行 001〕")
        );
        assert!(
            payload["contractList"][1]["Intro"]
                .as_str()
                .unwrap()
                .ends_with("〔开单行 002〕")
        );
        // Mock 只交换仓库/库位一个字段（Id、商品、数量、备注不变）：
        // 恢复/普通核对按冻结 Intro 定位每行后逐行核对严格字段，必须 409。
        let request = json!({
            "HTId": "TEST-CURL", "DeliveryAddress": "测试地址", "DeliveryWay": "送货",
            "Remark": "测试备注", "SeleManName": "测试销售员", "InvoiceMode": 0,
            "contractList": payload["contractList"]
        });
        let mut detail = json!({
            "Htid": "TEST-CURL", "Intro4": "测试地址", "Intro5": "送货", "Intro2": "测试备注",
            "CateName": "测试销售员", "InvoiceMode": "0", "Money1": "24.00"
        });
        // 换序详情但仓库/库位值互换：按冻结 Intro 定位每行后逐行核对严格字段，
        // 必须拒绝（普通与恢复入口同一口径，定稿 §6）。
        detail["contractlist"] = json!([
            {"Id": 81, "Order1": "TEST-W", "Unit": "909", "UnitName": "箱",
             "num1": "1.000000000000", "priceAfterTax": "12.000000000000",
             "InvoiceType": "不开票", "taxRate": "0.000000000000",
             "Concessions": 0.0,
             "WarehouseName": "二号仓", "LocationName": "B-02",
             "Intro": payload["contractList"][0]["Intro"]},
            {"Id": 80, "Order1": "TEST-W", "Unit": "909", "UnitName": "箱",
             "num1": "1.000000000000", "priceAfterTax": "12.000000000000",
             "InvoiceType": "不开票", "taxRate": "0.000000000000",
             "Concessions": 0.0,
             "WarehouseName": "一号仓", "LocationName": "A-01",
             "Intro": payload["contractList"][1]["Intro"]}
        ]);
        let plan =
            super::build_contract_write_plan(Some(&settings), &mut payload, &snapshot).unwrap();
        let error = settings
            .verify_recovery_with_plan(&detail, &request, &plan, 2400, None)
            .expect_err("仓库/库位互换必须拒绝逐行严格核对");
        assert_eq!(error.0, crate::StatusCode::CONFLICT);
        assert!(
            error.1.message.contains("与订单快照不一致")
                || error.1.message.contains("辅助明细与开单内容不一致"),
            "{error:?}"
        );
    }

    #[test]
    fn old_snapshot_without_business_type_falls_back_to_normal_and_gift_defaults() {
        let settings = advisory_settings();
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 2400,
            "lines": [
                {"product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "箱",
                 "quantity": 2, "price_cents": 1200, "gift": false},
                {"product_id": 2, "code": "TEST-B", "name": "搭赠商品", "unit": "箱",
                 "quantity": 1, "price_cents": 0, "gift": true}
            ]
        }))
        .unwrap();
        assert!(
            snapshot
                .lines
                .iter()
                .all(|line| line.business_type.is_none())
        );
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2, "priceAfterTax": "12.00"},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1, "priceAfterTax": "0.00", "Intro": "搭赠"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows[0].business_type, "正常");
        assert_eq!(rows[1].business_type, "赠送");
        let serialized = serde_json::to_value(&snapshot).unwrap();
        for line in serialized["lines"].as_array().unwrap() {
            assert!(
                line.get("business_type").is_none(),
                "未显式传值时不写死默认业务类型"
            );
        }
    }

    /// 业务类型回读按行值比对：回读等于所选值不告警，不一致仍走 detail_field 告警口径。
    #[test]
    fn business_type_readback_compares_the_per_line_value() {
        let settings = advisory_settings();
        let line = snapshot_line(json!({
            "product_id": 12, "code": "TEST-BT", "name": "业务类型商品", "unit": "件",
            "quantity": 2, "price_cents": 5000, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null,
            "freight_cents": 0, "business_type": "促销"
        }));
        let mut sent_row = json!({});
        settings.fill_detail_fields(
            &mut sent_row,
            &line,
            &super::DetailContext {
                freight_mode: None,
                line_rebate_cents: None,
                logistics_company: None,
            },
        );
        assert_eq!(sent_row[BUSINESS_TYPE_DBNAME], "促销");
        let payload = json!({"contractList": [sent_row]});
        let matched = json!({"contractlist": [{
            "Id": 64, "sysIcusIInheritIdIidI4102": "促销", "IsGift": "否"
        }]});
        assert!(settings.advisory_conflicts(&matched, &payload).is_empty());
        let mismatched = json!({"contractlist": [{
            "Id": 64, "sysIcusIInheritIdIidI4102": "正常", "IsGift": "否"
        }]});
        assert_eq!(
            settings.advisory_conflicts(&mismatched, &payload),
            vec![("detail_field", "业务类型", BUSINESS_TYPE_DBNAME)]
        );
    }

    #[test]
    fn discount_policy_4089_is_bridge_only_for_normal_and_gift_lines() {
        let settings = advisory_settings();
        let sale = snapshot_line(json!({
            "product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "公斤",
            "quantity": 2, "price_cents": 1200, "gift": false,
            "policy": Value::Null, "discount_policy": "正常返利,陈列费",
            "source_product_id": Value::Null
        }));
        let gift = snapshot_line(json!({
            "product_id": 2, "code": "TEST-B", "name": "搭赠商品", "unit": "箱",
            "quantity": 1, "price_cents": 0, "gift": true,
            "policy": "满5赠1", "discount_policy": "满5赠1", "source_product_id": 1
        }));
        let context = super::DetailContext {
            freight_mode: None,
            line_rebate_cents: Some(0),
            logistics_company: None,
        };
        let mut payload = json!({});
        settings.fill_detail_fields(&mut payload, &sale, &context);
        // 4089 已改为单行文本，只经 Bridge 补写，不能进 contract/add。
        assert!(payload.get("sysIcusIInheritIdIidI4089").is_none());

        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "",
            "rebate_bps": 0, "total_cents": 2400,
            "lines": [sale, gift]
        }))
        .unwrap();
        let bridge =
            |index: usize| settings.detail_bridge_values(&snapshot.lines[index], &snapshot);
        assert_eq!(bridge(0)["sysIcusIInheritIdIidI4089"], "正常返利,陈列费");
        assert_eq!(bridge(1)["sysIcusIInheritIdIidI4089"], "满5赠1");

        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "公斤", "Num": 2, "priceAfterTax": "12.00", "Intro": ""},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1, "priceAfterTax": "0.00", "Intro": "搭赠｜满5赠1"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 2);
        assert_eq!(
            rows[0].fields["sysIcusIInheritIdIidI4089"],
            "正常返利,陈列费"
        );
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4089"], "满5赠1");

        let missing = settings.bridged_detail_conflicts(&detail, &rows);
        assert!(missing.contains(&(
            "detail_field_missing",
            "优惠政策",
            "sysIcusIInheritIdIidI4089"
        )));
        let saved = json!({"contractlist": [
            {"Id": 64, "sysIcusIInheritIdIidI4089": "正常返利,陈列费"},
            {"Id": 65, "sysIcusIInheritIdIidI4089": "满5赠1"}
        ]});
        let conflicts = settings.bridged_detail_conflicts(&saved, &rows);
        assert!(
            !conflicts.iter().any(|(_, label, _)| *label == "优惠政策"),
            "{conflicts:?}"
        );
    }

    #[test]
    fn detail_row_updates_carry_six_bridge_columns_per_line() {
        let settings = advisory_settings();
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "freight_mode": "客户承担客户自付", "rebate_bps": 0, "total_cents": 2400,
            "product_rebate_per_unit_cents": {"1": 50},
            "lines": [
                {"product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "箱",
                 "quantity": 2, "price_cents": 1200, "gift": false, "freight_cents": 300},
                {"product_id": 2, "code": "TEST-B", "name": "搭赠商品", "unit": "箱",
                 "quantity": 1, "price_cents": 0, "gift": true, "freight_cents": 100}
            ]
        }))
        .unwrap();
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "12.00"},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "0.00", "Intro": "搭赠"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 2);
        assert_eq!(rows[0].row_id, 64);
        assert_eq!(rows[0].business_type, "正常");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4090"], "1.50");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4091"], "3.00");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4092"], "0.50");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4093"], "1.00");
        assert_eq!(
            rows[0].fields["sysIcusIInheritIdIidI4088"],
            "客户承担客户自付"
        );
        // 搭赠行不计返利，但返利两列映射后每行都写 0.00；运费照计。
        assert_eq!(rows[1].row_id, 65);
        assert_eq!(rows[1].business_type, "赠送");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4090"], "1.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4091"], "1.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4092"], "0.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4093"], "0.00");
        // 这两行快照都没有 discount_policy/policy：4089 无值，不补写。
        assert!(!rows[0].fields.contains_key("sysIcusIInheritIdIidI4089"));
        assert!(!rows[1].fields.contains_key("sysIcusIInheritIdIidI4089"));
    }

    #[test]
    fn unmapped_rebate_and_freight_columns_warn_once_per_column() {
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 12000,
            "lines": [
                {"product_id": 1, "code": "TEST-A", "name": "销售商品", "unit": "箱",
                 "quantity": 2, "price_cents": 1200, "gift": false,
                 "freight_cents": 300, "rebate_cents": 100},
                {"product_id": 2, "code": "TEST-B", "name": "另一销售商品", "unit": "箱",
                 "quantity": 1, "price_cents": 800, "gift": false,
                 "freight_cents": 200, "rebate_cents": 0},
                {"product_id": 3, "code": "TEST-C", "name": "搭赠商品", "unit": "箱",
                 "quantity": 1, "price_cents": 0, "gift": true, "freight_cents": 100}
            ]
        }))
        .unwrap();
        let policy = Some((
            "!B__SysCusmf_0_11001_3972_0",
            "!B__SysCusmf_0_11001_3973_0",
            Some("!B__SysCusmf_0_11001_510_0"),
            Some("!B__SysCusmf_0_11001_3974_0"),
        ));

        // 两列都没配、合同头策略也未配置：不能保证「合同头已记录」。
        let unmapped = settings_with_detail_fields(json!({"points": "Points"}));
        let warnings = unmapped.unmapped_detail_warnings(&snapshot, None);
        assert_eq!(warnings.len(), 2, "{warnings:?}");
        for warning in &warnings {
            assert!(
                warning.contains("仅在本系统记录，合同头是否记录取决于合同策略字段配置"),
                "{warning}"
            );
            assert!(!warning.contains("已写入智邦合同头"), "{warning}");
        }
        assert!(
            warnings
                .iter()
                .any(|warning| warning.contains("未映射单件返利与合计返利列")
                    && warning.contains("rebate_unit/rebate_total")),
            "{warnings:?}"
        );
        assert!(
            warnings
                .iter()
                .any(|warning| warning.contains("未映射单件运费与合计运费列")
                    && warning.contains("freight_unit/freight_total")),
            "{warnings:?}"
        );

        // 配了合同头策略：文案才可以说已写入合同头。
        let policy_warnings = unmapped.unmapped_detail_warnings(&snapshot, policy);
        assert_eq!(policy_warnings.len(), 2, "{policy_warnings:?}");
        assert!(
            policy_warnings
                .iter()
                .all(|warning| warning.contains("已写入智邦合同头并在本系统记录")),
            "{policy_warnings:?}"
        );

        // 只缺单件列：另一列已映射，但补写仍可能失败，不能保证它已落库。
        let partial = settings_with_detail_fields(json!({
            "business_type": "sysIcusIInheritIdIidI4102",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "freight_total": "sysIcusIInheritIdIidI4091"
        }));
        let warnings = partial.unmapped_detail_warnings(&snapshot, None);
        assert_eq!(warnings.len(), 2, "{warnings:?}");
        assert!(
            warnings
                .iter()
                .any(|warning| warning.contains("未映射单件返利列")
                    && warning
                        .contains("本单返利仅在本系统记录，合同头是否记录取决于合同策略字段配置")
                    && warning.contains("合计返利列已映射但补写/落库结果以订单回读告警为准")
                    && warning.contains("rebate_unit")),
            "{warnings:?}"
        );
        assert!(
            warnings
                .iter()
                .any(|warning| warning.contains("未映射单件运费列")
                    && warning
                        .contains("本单运费仅在本系统记录，合同头是否记录取决于合同策略字段配置")
                    && warning.contains("合计运费列已映射但补写/落库结果以订单回读告警为准")
                    && warning.contains("freight_unit")),
            "{warnings:?}"
        );
        let policy_warnings = partial.unmapped_detail_warnings(&snapshot, policy);
        assert!(
            policy_warnings
                .iter()
                .all(|warning| warning.contains("已写入智邦合同头并在本系统记录")),
            "{policy_warnings:?}"
        );

        // 只配了返利合同头、没配运费合同头：两类文案各按实际映射输出。
        let rebate_policy_only = Some((
            "!B__SysCusmf_0_11001_3972_0",
            "!B__SysCusmf_0_11001_3973_0",
            None,
            None,
        ));
        let mixed = unmapped.unmapped_detail_warnings(&snapshot, rebate_policy_only);
        assert!(
            mixed
                .iter()
                .any(|warning| warning.contains("未映射单件返利与合计返利列")
                    && warning.contains("已写入智邦合同头并在本系统记录")),
            "{mixed:?}"
        );
        assert!(
            mixed
                .iter()
                .any(|warning| warning.contains("未映射单件运费与合计运费列")
                    && warning.contains("合同头是否记录取决于合同策略字段配置")),
            "{mixed:?}"
        );

        // 六列都映射时不告警。
        assert!(
            advisory_settings()
                .unmapped_detail_warnings(&snapshot, policy)
                .is_empty()
        );

        // 本单没有返利规则、没有运费，也不该提示未映射。
        let no_data: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 1200,
            "lines": [
                {"product_id": 1, "code": "TEST-A", "name": "销售商品", "unit": "箱",
                 "quantity": 1, "price_cents": 1200, "gift": false, "freight_cents": 0}
            ]
        }))
        .unwrap();
        assert!(unmapped.unmapped_detail_warnings(&no_data, None).is_empty());
    }

    #[test]
    fn bridge_skip_notes_reads_report_notes() {
        // 参数按函数真实收到的形状写：save_contract_detail_rows 已经拆出 report。
        let report = json!({"saved": true, "notes": ["明细列 sysIcusIInheritIdIidI9999 已跳过"]});
        assert_eq!(
            super::bridge_skip_notes(&report),
            vec!["明细列 sysIcusIInheritIdIidI9999 已跳过".to_owned()]
        );
        assert!(super::bridge_skip_notes(&json!({"saved": true})).is_empty());
        assert!(super::bridge_skip_notes(&json!({})).is_empty());
    }

    #[test]
    fn detail_row_updates_write_zero_rebate_and_skip_absent_freight_columns() {
        let settings = advisory_settings();
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 2400,
            "lines": [
                {"product_id": 1, "code": "TEST-A", "name": "无规则商品", "unit": "箱",
                 "quantity": 2, "price_cents": 1200, "gift": false, "freight_cents": 0}
            ]
        }))
        .unwrap();
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "12.00"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 1);
        // 返利两列映射后每行必写：无返利写 0.00；运费/承担方式没有数据仍不占位。
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4092"], "0.00");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4093"], "0.00");
        for field in [
            "sysIcusIInheritIdIidI4090",
            "sysIcusIInheritIdIidI4091",
            "sysIcusIInheritIdIidI4088",
        ] {
            assert!(!rows[0].fields.contains_key(field), "{field} 不应写入");
        }
        // 业务类型仍按口径写入。
        assert_eq!(rows[0].business_type, "正常");

        // 同样的数据走合同新增报文：Bridge 专属列一个都不能出现。
        let line = snapshot_line(json!({
            "product_id": 1, "code": "TEST-A", "name": "无规则商品", "unit": "箱",
            "quantity": 2, "price_cents": 1200, "gift": false,
            "freight_cents": 0
        }));
        let mut payload = json!({});
        settings.fill_detail_fields(
            &mut payload,
            &line,
            &super::DetailContext {
                freight_mode: None,
                line_rebate_cents: None,
                logistics_company: None,
            },
        );
        assert!(payload.get("sysIcusIInheritIdIidI4090").is_none());
        assert!(payload.get("sysIcusIInheritIdIidI4091").is_none());
        assert!(payload.get("sysIcusIInheritIdIidI4092").is_none());
        assert!(payload.get("sysIcusIInheritIdIidI4093").is_none());
    }

    #[test]
    fn detail_row_updates_write_zero_when_rule_hits_zero() {
        let settings = advisory_settings();
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 2400,
            "product_rebate_bps": {"1": 0},
            "lines": [
                {"product_id": 1, "code": "TEST-A", "name": "零比例返利商品", "unit": "箱",
                 "quantity": 2, "price_cents": 1200, "gift": false, "freight_cents": 0}
            ]
        }))
        .unwrap();
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2,
             "sysIcusIInheritIdIidI4102": "", "priceAfterTax": "12.00"}
        ]});
        let rows = settings.detail_row_updates(&detail, &snapshot).unwrap();
        assert_eq!(rows.len(), 1);
        // 规则命中、算出来是零：仍然写入 0.00，表示「按规则算是零」。
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4092"], "0.00");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4093"], "0.00");
        // 运费仍然没有，不写。
        assert!(!rows[0].fields.contains_key("sysIcusIInheritIdIidI4090"));
    }

    #[test]
    fn contract_write_config_requires_business_type_for_bridged_columns() {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        // 两者都不配：允许（出厂默认只有业务类型，没有 Bridge 补写列）。
        config["detail_fields"] = json!({"points": "Points"});
        assert!(Settings::configure(Some(config.to_string())).is_ok());

        // 两者都配：允许。
        config["detail_fields"] = json!({
            "points": "Points",
            "business_type": "sysIcusIInheritIdIidI4102",
            "freight_unit": "sysIcusIInheritIdIidI4090",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "freight_pay_mode": "sysIcusIInheritIdIidI4088"
        });
        assert!(Settings::configure(Some(config.to_string())).is_ok());

        // 只配桥接列、不配业务类型：保存配置即拒绝，避免运行时整批补写失败。
        for (label, detail_fields) in [
            (
                "单件运费",
                json!({"freight_unit": "sysIcusIInheritIdIidI4090"}),
            ),
            (
                "合计运费",
                json!({"freight_total": "sysIcusIInheritIdIidI4091"}),
            ),
            (
                "单件返利",
                json!({"rebate_unit": "sysIcusIInheritIdIidI4092"}),
            ),
            (
                "合计返利",
                json!({"rebate_total": "sysIcusIInheritIdIidI4093"}),
            ),
            (
                "运费支付方式",
                json!({"freight_pay_mode": "sysIcusIInheritIdIidI4088"}),
            ),
            (
                "业务类型映射到别的键",
                json!({
                    "business_type": "!B__SysCusmf_0_11001_506_0",
                    "freight_unit": "sysIcusIInheritIdIidI4090"
                }),
            ),
        ] {
            config["detail_fields"] = detail_fields;
            let error = Settings::configure(Some(config.to_string()))
                .err()
                .unwrap_or_else(|| panic!("配置 {label} 但未映射 4102 时应拒绝"));
            assert!(
                error.1.contains("业务类型") && error.1.contains("4102"),
                "错误文案应指明业务类型与 4102：{}",
                error.1
            );
        }
    }

    #[test]
    fn startup_load_allows_legacy_bridge_columns_without_business_type_but_skips_bridge() {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({
            "points": "Points",
            "freight_total": "sysIcusIInheritIdIidI4091",
            "rebate_total": "sysIcusIInheritIdIidI4093"
        });
        let value = config.to_string();
        // 保存新配置仍然严格拒绝。
        assert!(Settings::configure(Some(value.clone())).is_err());

        // 启动加载旧配置：允许启动，但返回明确告警。
        let (settings, warning) = Settings::configure_for_startup(Some(value)).unwrap();
        let settings = settings.expect("旧配置应能加载");
        let warning = warning.expect("旧配置启动应带告警");
        assert!(warning.contains("4102"), "{warning}");
        assert!(warning.contains("跳过 Bridge 明细补写"), "{warning}");
        assert_eq!(settings.bridge_config_warnings(), vec![warning]);

        // 不满足前置条件时整批跳过 Bridge 补写，避免 Bridge 拒绝。
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 2400,
            "lines": [
                {"product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "箱",
                 "quantity": 2, "price_cents": 1200, "gift": false, "freight_cents": 300}
            ]
        }))
        .unwrap();
        let detail = json!({"contractlist": [
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2,
             "sysIcusIInheritIdIidI4102": "正常", "priceAfterTax": "12.00"}
        ]});
        assert!(
            settings
                .detail_row_updates(&detail, &snapshot)
                .unwrap()
                .is_empty()
        );

        // 合规配置启动不产生降级告警。
        let (valid, warning) = Settings::configure_for_startup(Some(
            include_str!("../zhibang-contract-defaults.json").to_owned(),
        ))
        .unwrap();
        assert!(valid.is_some());
        assert!(warning.is_none());
    }

    #[test]
    fn legacy_header_business_type_is_accepted_but_never_written_or_flagged() {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["header_fields"]["business_type"] = json!("!B__SysCusmf_0_11001_506_0");
        let settings = Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap();
        let header = super::ContractHeader {
            business_type: "促销".into(),
            ..Default::default()
        };
        let mut payload = json!({});
        settings.fill_header_fields(&mut payload, &header);
        assert!(payload.get("!B__SysCusmf_0_11001_506_0").is_none());
        // 旧配置仍可加载，但不再产生合同头回读告警。
        let mut request = contract_request();
        request["!B__SysCusmf_0_11001_506_0"] = json!("促销");
        let detail = contract_detail("12.000000000000");
        assert!(settings.verify(&detail, &request, 1200, None).is_ok());
        assert!(settings.advisory_conflicts(&detail, &request).is_empty());
    }

    #[test]
    fn legacy_gift_flag_mapping_is_accepted_but_never_written_or_flagged() {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"]["gift_flag"] = json!("IsGift");
        let settings = Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap();
        let line = detail_line(2, 0, true);
        let context = super::DetailContext {
            freight_mode: None,
            line_rebate_cents: None,
            logistics_company: None,
        };
        let mut payload = json!({});
        settings.fill_detail_fields(&mut payload, &line, &context);
        assert!(payload.get("IsGift").is_none());
        // 预览与已映射键都不再暴露赠送标记。
        let detail = super::ContractDetail::derive(Some(&settings), &line, &context);
        assert!(!detail.mapped.contains(&"gift_flag"));
        assert!(
            !settings
                .mapped_detail_labels()
                .iter()
                .any(|(label, _)| *label == "赠送标记")
        );
    }

    #[test]
    fn contract_write_config_rejects_duplicate_detail_field_mappings() {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({"points": "Points", "warehouse": "Points"});
        let error = Settings::configure(Some(config.to_string()))
            .err()
            .expect("重复映射应被拒绝");
        assert!(error.1.contains("同时映射到 仓库 与 积分"));

        config["detail_fields"] = json!({
            "business_type": "sysIcusIInheritIdIidI4102",
            "freight_pay_mode": "sysIcusIInheritIdIidI4102"
        });
        let error = Settings::configure(Some(config.to_string()))
            .err()
            .expect("同一智邦键映射两个逻辑键应被拒绝");
        assert!(error.1.contains("同时映射到 业务类型 与 运费支付方式"));
    }

    #[test]
    fn legacy_snapshot_lines_without_price_source_still_deserialize() {
        let line: Line = serde_json::from_value(json!({
            "product_id": 1, "code": "TEST-A", "name": "旧快照商品", "unit": "箱",
            "quantity": 1, "price_cents": 100, "gift": false,
            "policy": Value::Null, "source_product_id": Value::Null
        }))
        .unwrap();
        assert_eq!(line.price_source, None);
        assert_eq!(line.price_note, None);
        assert_eq!(line.scheme_title, None);
    }

    #[test]
    fn verifies_native_contract_detail_without_freight_in_total() {
        let settings = Settings::configure(Some(
            include_str!("../zhibang-contract-defaults.json").into(),
        ))
        .unwrap()
        .unwrap();
        let request = contract_request();
        let detail = contract_detail("12.000000000000");
        assert!(settings.verify(&detail, &request, 1200, None).is_ok());
        assert!(settings.verify(&detail, &request, 1300, None).is_err());
    }

    #[test]
    fn default_detail_unit_reads_unit_name_after_zhibang_upgrade() {
        let settings = Settings::configure(Some(
            include_str!("../zhibang-contract-defaults.json").into(),
        ))
        .unwrap()
        .unwrap();
        let request = contract_request();
        let mut detail = contract_detail("12.000000000000");
        detail["contractlist"][0]["Unit"] = json!("358");
        detail["contractlist"][0]["UnitName"] = json!("公斤");
        assert!(
            settings.verify(&detail, &request, 1200, None).is_ok(),
            "默认 detail_unit=UnitName 应在 Unit 为单位 ID 时仍按单位名称核对通过"
        );

        // 单位名称确实不一致时仍拒绝关联。
        detail["contractlist"][0]["UnitName"] = json!("箱");
        assert!(settings.verify(&detail, &request, 1200, None).is_err());

        // 详情没有 UnitName 时回退到 Unit；此时 Unit 是 ID，应判为不一致而不是放行。
        detail["contractlist"][0]
            .as_object_mut()
            .unwrap()
            .remove("UnitName");
        assert!(settings.verify(&detail, &request, 1200, None).is_err());
    }

    #[test]
    fn verifies_legacy_contract_that_included_freight_in_extras() {
        let settings = Settings::configure(Some(
            include_str!("../zhibang-contract-defaults.json").into(),
        ))
        .unwrap()
        .unwrap();
        let mut request = contract_request();
        request["Extras"] = json!(1.23);
        let mut detail = contract_detail("13.230000000000");
        detail["Extras"] = json!("1.230000000000");
        // 旧提交快照把运费计入合同总额：按 sent 中的 Extras 还原期望总额与运杂费。
        assert!(settings.verify(&detail, &request, 1200, None).is_ok());
        detail["Extras"] = json!("1.22");
        assert!(settings.verify(&detail, &request, 1200, None).is_err());
        // Money1 只含商品应收、Extras 另计时同样接受，兼容两种历史口径。
        detail["Extras"] = json!("1.230000000000");
        detail["Money1"] = json!("12.000000000000");
        assert!(settings.verify(&detail, &request, 1200, None).is_ok());
    }

    #[test]
    fn verifies_contract_freight_policy_field_numerically() {
        let settings = Settings::configure(Some(
            include_str!("../zhibang-contract-defaults.json").into(),
        ))
        .unwrap()
        .unwrap();
        let keys = (
            "!B__SysCusmf_0_11001_9001_0",
            "!B__SysCusmf_0_11001_9002_0",
            Some("!B__SysCusmf_0_11001_9003_0"),
            Some("!B__SysCusmf_0_11001_9004_0"),
        );
        let freight = keys.2.unwrap();
        let freight_mode = keys.3.unwrap();
        let mut request = contract_request();
        request[keys.0] = json!(12.34);
        request[keys.1] = json!("搭赠 1 行，数量及政策见赠品明细");
        request[freight] = json!(19.52);
        request[freight_mode] = json!("公司承担客户代付");
        let mut detail = contract_detail("12.000000000000");
        detail[keys.0] = json!("12.340000000000");
        detail[keys.1] = json!("搭赠 1 行，数量及政策见赠品明细");
        detail[freight] = json!("19.520000000000");
        detail[freight_mode] = json!("公司承担客户代付");
        assert!(settings.verify(&detail, &request, 1200, Some(keys)).is_ok());
        detail[freight] = json!("19.510000000000");
        assert!(
            settings
                .verify(&detail, &request, 1200, Some(keys))
                .is_err()
        );
        detail[freight] = json!("19.520000000000");
        detail[freight_mode] = json!("客户承担公司代付");
        assert!(
            settings
                .verify(&detail, &request, 1200, Some(keys))
                .is_err()
        );
        detail[freight_mode] = json!("公司承担客户代付");
        // 旧提交快照没有运费或承担方式字段时保持兼容，不因缺少而判不一致。
        request.as_object_mut().unwrap().remove(freight);
        request.as_object_mut().unwrap().remove(freight_mode);
        detail[freight] = json!("0.000000000000");
        detail[freight_mode] = json!("");
        assert!(settings.verify(&detail, &request, 1200, Some(keys)).is_ok());
    }

    #[test]
    fn origin_defaults_use_native_contract_status_and_respect_order_invoicing() {
        let settings = Settings::configure(Some(
            include_str!("../zhibang-contract-defaults.json").into(),
        ))
        .unwrap()
        .unwrap();
        let date = chrono::NaiveDate::from_ymd_opt(2026, 12, 2).unwrap();
        let mut header = super::ContractHeader {
            invoice_type: Some("增值税专用发票".into()),
            invoice_tax_rate: Some(13),
            ..Default::default()
        };
        let mut payload = json!({});
        settings.fill(&mut payload, date, &header);
        assert_eq!(payload["StatusName"], "生效执行中");
        assert_eq!(payload["PaymentStatus"], 0);
        assert_eq!(payload["InvoiceStatus"], 3);
        assert_eq!(payload["InvoiceMode"], 2);
        header.invoice_plan = crate::InvoicePlan::Deferred;
        settings.fill(&mut payload, date, &header);
        assert_eq!(payload["InvoiceStatus"], 2);
        header.invoice_type = Some("不开票".into());
        header.invoice_tax_rate = Some(0);
        settings.fill(&mut payload, date, &header);
        assert_eq!(payload["InvoiceMode"], 0);
        assert_eq!(settings.invoice_name(&header), Some("不开票"));
        header.invoice_type = Some("增值税专用发票".into());
        header.invoice_tax_rate = Some(13);
        assert_eq!(
            settings.invoice_name(&header),
            Some("增值税专用发票（13%）")
        );
        header.invoice_type = Some("增值税专用发票（13%）".into());
        assert_eq!(
            settings.invoice_name(&header),
            Some("增值税专用发票（13%）")
        );
        header.invoice_tax_rate = Some(6);
        assert_eq!(settings.invoice_name(&header), None);
    }

    #[test]
    fn origin_replaces_legacy_summary_mode_and_display_text_in_saved_settings() {
        let mut legacy: serde_json::Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        legacy["invoice_mode"] = json!(1);
        legacy["deferred_invoice_mode"] = json!(1);
        legacy["invoice_options"][0]["api_name"] = json!("增值税专用发票（13%）13.00%");
        let mut settings = Settings::configure(Some(legacy.to_string()))
            .unwrap()
            .unwrap();
        assert_eq!(settings.invoice_mode, 1);
        settings.apply_origin_invoice_defaults().unwrap();
        let date = chrono::NaiveDate::from_ymd_opt(2026, 12, 2).unwrap();
        let mut header = super::ContractHeader {
            invoice_type: Some("增值税专用发票(13％) 13.00%".into()),
            invoice_tax_rate: Some(13),
            ..Default::default()
        };
        let mut payload = json!({});
        settings.fill(&mut payload, date, &header);
        assert_eq!(payload["InvoiceMode"], 2);
        assert_eq!(
            settings.invoice_name(&header),
            Some("增值税专用发票（13%）")
        );
        header.invoice_plan = crate::InvoicePlan::Deferred;
        settings.fill(&mut payload, date, &header);
        assert_eq!(payload["InvoiceMode"], 2);
        header.invoice_tax_rate = Some(9);
        assert_eq!(settings.invoice_name(&header), None);
        header.invoice_type = Some("收款收据0.00%".into());
        header.invoice_tax_rate = Some(0);
        assert_eq!(settings.invoice_name(&header), Some("收款收据"));
        assert_eq!(settings.invoice_mode, 2);

        legacy.as_object_mut().unwrap().remove("invoice_options");
        let mut settings = Settings::configure(Some(legacy.to_string()))
            .unwrap()
            .unwrap();
        settings.apply_origin_invoice_defaults().unwrap();
        assert_eq!(settings.invoice_name(&header), Some("收款收据"));
    }

    #[test]
    fn embedded_contract_defaults_are_canonical_without_saved_advanced_settings() {
        assert!(Settings::configure(None).unwrap().is_none());
        let mut settings = Settings::configure(Some(
            include_str!("../zhibang-contract-defaults.json").to_owned(),
        ))
        .unwrap()
        .unwrap();
        let canonical = settings.invoice_options().unwrap().to_vec();
        settings.apply_origin_invoice_defaults().unwrap();
        assert_eq!(settings.invoice_mode, 2);
        assert_eq!(settings.deferred_invoice_mode, None);
        // 实测 506_0 不回写：内置默认不再映射合同头业务类型。
        assert_eq!(settings.header_fields._business_type, None);
        // 明细业务类型（4102）走 Bridge 老版修改页补写，内置默认开启。
        assert_eq!(
            settings.detail_fields.business_type.as_deref(),
            Some(super::BUSINESS_TYPE_DBNAME)
        );
        let options = settings.invoice_options().unwrap();
        assert_eq!(options.len(), canonical.len());
        for (option, expected) in options.iter().zip(canonical.iter()) {
            assert_eq!(option.name, expected.name);
            assert_eq!(option.label, expected.label);
            assert_eq!(option.api_name, expected.api_name);
            assert_eq!(option.rate, expected.rate);
        }
    }

    #[test]
    fn ignores_retired_carrier_mapping_in_existing_config() {
        let value = json!({
            "sort_name": "产品销售",
            "status_name": "生效执行中",
            "currency": "人民币",
            "payment_status": 0,
            "payback_mode": 1,
            "invoice_status": 3,
            "invoice_mode": 0,
            "detail_total": "Money1",
            "detail_price": "priceAfterTax",
            "detail_tax_rate": "taxRate",
            "carrier_field": "!legacy-carrier-field"
        });
        let settings = Settings::configure(Some(value.to_string()))
            .unwrap()
            .unwrap();
        let mut payload = json!({"contractList": []});
        settings.fill_header_fields(&mut payload, &Default::default());
        assert_eq!(payload.get("!legacy-carrier-field"), None);
        assert_eq!(payload.get("carrier_field"), None);
    }
}
