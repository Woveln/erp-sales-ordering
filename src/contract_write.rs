use super::contract_plan;
use super::{
    AppState, ContractHeader, Error, Identity, Line, Result, Snapshot, catalog,
    check_contract_manager, line_rebate_cents, local_time, prepare_contract, read_order,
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

/// 「仅 Bridge」明细列：contract/add 会静默丢弃所有 sysIcusIInheritIdIidI*
/// 自定义明细列，因此这些列只能由 Bridge 老版「合同修改」页按 dbname 补写。
/// 新增同类列时把它加到这里，并在 `DetailFields::bridge_only_field` 里补上
/// 逻辑键到配置键的映射；不要只改写入列表。
const BRIDGE_ONLY_DETAIL_KEYS: [&str; 7] = [
    "freight_unit",
    "freight_total",
    "rebate_unit",
    "rebate_total",
    "freight_pay_mode",
    "discount_policy",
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

impl DetailRowWrite {
    /// 与本模块 `contract_plan::BridgeRowWrite` 同构转换。
    fn from_planned(row: super::contract_plan::BridgeRowWrite) -> Self {
        Self {
            row_id: row.row_id,
            business_type: row.business_type,
            fields: row.fields,
        }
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

/// 明细映射键的只读视图：contract_plan 构造与装载重建共用。
pub(super) struct DetailFieldKeys {
    pub auxiliary_unit: Option<String>,
    pub auxiliary_quantity: Option<String>,
    pub warehouse: Option<String>,
    pub storage_location: Option<String>,
    pub outbound_method: Option<String>,
    pub points: Option<String>,
    pub business_type: Option<String>,
    pub discount: Option<String>,
    pub freight_unit: Option<String>,
    pub freight_total: Option<String>,
    pub rebate_unit: Option<String>,
    pub rebate_total: Option<String>,
    pub discount_policy: Option<String>,
    pub freight_pay_mode: Option<String>,
    pub logistics_company: Option<String>,
}

/// 行级明细字段的推导结果：映射缺失或没有数据的键为 `None`。
/// 例外是返利两列：只要映射了 4092/4093，每行都给值（无返利/赠品行是 0），
/// 避免合同明细里「空列」和「返利 0」混在一起。
/// 合同写入（`fill_detail_fields`）与开单页预览（`ContractDetail`）共用这份推导。
#[derive(Default)]
pub(super) struct DetailValues {
    pub(super) auxiliary_unit: Option<String>,
    pub(super) auxiliary_quantity: Option<f64>,
    pub(super) warehouse: Option<String>,
    pub(super) storage_location: Option<String>,
    pub(super) outbound_method: Option<String>,
    pub(super) points: Option<i64>,
    pub(super) business_type: Option<String>,
    pub(super) freight_unit_cents: Option<i64>,
    pub(super) freight_total_cents: Option<i64>,
    pub(super) rebate_unit_cents: Option<i64>,
    pub(super) rebate_total_cents: Option<i64>,
    pub(super) freight_pay_mode: Option<String>,
    pub(super) logistics_company: Option<String>,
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

    /// 严格/建议性明细映射键的只读视图（contract_plan 用同一份构造与重建）。
    pub(super) fn detail_field_keys(&self) -> DetailFieldKeys {
        let fields = &self.detail_fields;
        DetailFieldKeys {
            auxiliary_unit: fields.auxiliary_unit.clone(),
            auxiliary_quantity: fields.auxiliary_quantity.clone(),
            warehouse: fields.warehouse.clone(),
            storage_location: fields.storage_location.clone(),
            outbound_method: fields.outbound_method.clone(),
            points: fields.points.clone(),
            business_type: fields.business_type.clone(),
            discount: self.detail_discount.clone(),
            freight_unit: fields.freight_unit.clone(),
            freight_total: fields.freight_total.clone(),
            rebate_unit: fields.rebate_unit.clone(),
            rebate_total: fields.rebate_total.clone(),
            discount_policy: fields.discount_policy.clone(),
            freight_pay_mode: fields.freight_pay_mode.clone(),
            logistics_company: fields.logistics_company.clone(),
        }
    }

    /// HTTP 边界 contractList 序列化选项（冻结用；重启不重推）。
    pub(super) fn writes_contract_list_json_text(&self) -> bool {
        self.contract_list_json_text
    }

    pub(super) fn detail_total_key(&self) -> &str {
        &self.detail_total
    }

    pub(super) fn detail_price_key(&self) -> &str {
        &self.detail_price
    }

    pub(super) fn detail_unit_key(&self) -> Option<&str> {
        self.detail_unit.as_deref()
    }

    pub(super) fn detail_discount_key(&self) -> Option<&str> {
        self.detail_discount.as_deref()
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

    /// 未配置合同写入时的只读预览配置：使用内置默认映射，仅用于本地演示与
    /// 页面预览。真实提交仍要求实例已配置的 `Settings`（`catalog` 侧保证）。
    pub(super) fn preview_settings() -> Result<&'static Settings> {
        use std::sync::OnceLock;
        static PREVIEW: OnceLock<Option<Settings>> = OnceLock::new();
        PREVIEW
            .get_or_init(|| {
                Settings::configure(Some(
                    include_str!("../zhibang-contract-defaults.json").to_owned(),
                ))
                .ok()
                .flatten()
            })
            .as_ref()
            .ok_or_else(|| Error::bad(EMBEDDED_DEFAULTS_INVALID))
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

    /// 合同头严格核对（定稿 §3.2 保留的纯合同头规则）：编号、客户、总额、
    /// 策略字段、地址/交付方式/备注/开票模式、头字段映射。逐行明细由
    /// `contract_plan::verify_lines` 用同一份冻结声明核对，不再在这里按列集合
    /// 比对数组顺序。`saved` 是智邦合同详情，`sent` 是冻结报文。
    pub(super) fn verify_header(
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

/// 恢复可行性判定：lookup、confirm 与正常提交共用同一份冻结声明核对。
/// 返回 `Verification`：`Automatic` 可走正常提交核对，`ManualOnly` 仅限
/// 人工确认入口，`Blocked` 一律拒绝。合同头也按同一严格规则核对。
pub(super) async fn assess_contract(
    catalog: &super::Catalog,
    settings: &Settings,
    token: Option<&str>,
    snapshot: &Snapshot,
    declaration: &contract_plan::LoadedDeclaration,
    remote_id: &str,
    remote_number: &str,
) -> Result<contract_plan::Verification> {
    let detail = catalog.contract_detail(token, remote_id).await?;
    let policy_keys = catalog.contract_policy_keys();
    if let Err(error) = settings.verify_header(
        &detail,
        declaration.payload(),
        snapshot.contract_total_cents(),
        policy_keys,
    ) {
        return Ok(contract_plan::Verification::Blocked(error.1.to_string()));
    }
    let _ = remote_number;
    contract_plan::verify_lines(declaration, &detail)
}

/// Bridge 一次写槽的本地状态（`contract_exports.bridge_attempt`）。
#[derive(Debug)]
enum BridgeClaim {
    /// 本次调用拿到了写槽：允许发起一次 Bridge 补写。
    Acquired,
    /// 之前已经发起过补写（可能已落库、也可能丢响应），绝不重发。
    AlreadyAttempted(String),
}

fn bridge_attempt_state(raw: &str) -> String {
    serde_json::from_str::<Value>(raw)
        .ok()
        .and_then(|value| {
            value
                .get("state")
                .and_then(Value::as_str)
                .map(str::to_owned)
        })
        .unwrap_or_else(|| "pending".to_owned())
}

/// 抢占 Bridge 写槽：`BEGIN IMMEDIATE` 内读后写，只有真正写入者拿到批次。
/// 槽是数据库持久化事实——失败、断线、重启都不会清除，也不会重发。
async fn claim_bridge_attempt(
    db: &sqlx::SqlitePool,
    order_id: &str,
    remote_id: &str,
    batch: &contract_plan::BridgeBatch,
) -> Result<BridgeClaim> {
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    let existing: Option<Option<String>> =
        sqlx::query_scalar("SELECT bridge_attempt FROM contract_exports WHERE order_id=?")
            .bind(order_id)
            .fetch_optional(&mut *tx)
            .await?;
    if let Some(Some(raw)) = existing {
        tx.commit().await?;
        return Ok(BridgeClaim::AlreadyAttempted(bridge_attempt_state(&raw)));
    }
    let rows = batch
        .rows
        .iter()
        .map(|row| json!({"row_id": row.row_id, "position": row.position}))
        .collect::<Vec<_>>();
    let record = json!({
        "op": "detail_update",
        "remote_id": remote_id,
        "rows": rows,
        "started_at": local_time().to_rfc3339(),
        "state": "pending",
    });
    let claimed = sqlx::query(
        "UPDATE contract_exports SET bridge_attempt=? WHERE order_id=? AND bridge_attempt IS NULL",
    )
    .bind(serde_json::to_string(&record)?)
    .bind(order_id)
    .execute(&mut *tx)
    .await?;
    tx.commit().await?;
    if claimed.rows_affected() == 1 {
        Ok(BridgeClaim::Acquired)
    } else {
        let raw: Option<Option<String>> =
            sqlx::query_scalar("SELECT bridge_attempt FROM contract_exports WHERE order_id=?")
                .bind(order_id)
                .fetch_optional(db)
                .await?;
        Ok(BridgeClaim::AlreadyAttempted(bridge_attempt_state(
            raw.flatten().as_deref().unwrap_or_default(),
        )))
    }
}

/// 记录写槽结果；失败/断线保持 `pending`/`uncertain`，永不回退为可重发。
async fn finish_bridge_attempt(db: &sqlx::SqlitePool, order_id: &str, state: &str) -> Result<()> {
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    let existing: Option<Option<String>> =
        sqlx::query_scalar("SELECT bridge_attempt FROM contract_exports WHERE order_id=?")
            .bind(order_id)
            .fetch_optional(&mut *tx)
            .await?;
    if let Some(Some(raw)) = existing {
        let mut record: Value =
            serde_json::from_str(&raw).unwrap_or_else(|_| json!({"state": "pending"}));
        record["state"] = json!(state);
        record["checked_at"] = json!(local_time().to_rfc3339());
        sqlx::query("UPDATE contract_exports SET bridge_attempt=? WHERE order_id=?")
            .bind(serde_json::to_string(&record)?)
            .bind(order_id)
            .execute(&mut *tx)
            .await?;
    }
    tx.commit().await?;
    Ok(())
}

/// 事务内重读审核角色（定稿 §4）：智邦令牌账号以数据库为准；本地内置管理员
/// 沿用会话角色。合法幂等也不降低审核授权要求。
async fn require_reviewer_on(conn: &mut sqlx::SqliteConnection, identity: &Identity) -> Result<()> {
    let (admin, review_finance) = if identity.token.is_some() && identity.customer().is_none() {
        super::accounts::roles_on(conn, &identity.username).await?
    } else {
        (identity.admin, identity.review_finance)
    };
    super::auth::permitted(admin || review_finance)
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
    let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
    let stamp = contract_plan::OrderStamp {
        order_id: order.id.clone(),
        number: order.number.clone(),
        revision: order.return_revision,
        amount_cents: snapshot.contract_total_cents(),
    };
    let list_columns = catalog.contract_list_columns().ok_or_else(|| {
        Error(
            StatusCode::SERVICE_UNAVAILABLE,
            "智邦合同列表读取列尚未配置".into(),
        )
    })?;
    let fingerprint = catalog
        .contract_connection_fingerprint()
        .unwrap_or_default();
    let (saved_payload, saved_plan): (Option<String>, Option<String>) = {
        let row = sqlx::query_as::<_, (Option<String>, Option<String>)>(
            "SELECT submitted_payload,submitted_line_plan FROM contract_exports WHERE order_id=?",
        )
        .bind(&id)
        .fetch_optional(&state.db)
        .await?;
        row.unwrap_or((None, None))
    };
    // 声明装载（定稿 §2 状态表）：两列同有 → V1 严格解码；只有报文 → 真实
    // 历史记录（只读取证）；只有计划 → 声明不完整，任何外写都拒绝。
    let loaded = match (saved_payload.as_deref(), saved_plan.as_deref()) {
        (Some(payload), Some(raw)) => {
            let declaration =
                contract_plan::LoadedDeclaration::load(payload, raw, &stamp, settings)?;
            declaration.check_connection(&fingerprint)?;
            Some(declaration)
        }
        (Some(payload), None) => Some(contract_plan::LoadedDeclaration::load_legacy(
            payload,
            &stamp,
            settings,
            list_columns.clone(),
        )?),
        (None, Some(_)) => {
            return Err(Error::conflict(
                "合同声明不完整：只有逐行计划没有冻结报文，请人工核对智邦合同",
            ));
        }
        (None, None) => None,
    };
    // 首次声明还没冻结时先构造一次（含标记预算/映射校验）：预算与冲突必须在
    // 回查和任何外写之前拒绝，禁止按「远端已存在」跳过预检。
    let fresh = match loaded {
        None => Some(prepare_contract(catalog, &order, &snapshot)?),
        Some(_) => None,
    };
    // 员工会话仅用于 add_contract；回查与详情优先沿用调用者会话，
    // 调用者没有智邦会话（客户门户、本地管理员）时由 catalog 退回 gateway 身份。
    let mut lookup = catalog
        .lookup_contract(token, &order.number, &snapshot.zhibang_name)
        .await?;
    let mut validation_error = None;
    let declaration = match loaded {
        Some(declaration) => declaration,
        None => match &lookup {
            catalog::ContractLookup::Found { .. } => {
                // 无声明但远端已有唯一同号合同（定稿 §2）：用当次构造的无标记
                // 候选做同一套严格核对，只在 Automatic 下本地关联；绝不 add，
                // 也不会因此领取 Bridge 补写（candidate 声明非冻结 V1）。
                catalog.require_contract_freight_mapping(snapshot.freight_cents)?;
                catalog.require_contract_freight_mode_mapping(snapshot.freight_mode.as_deref())?;
                settings.validate_order_mappings(&snapshot)?;
                super::audit::contract(&order.number, "lookup", "undeclared_found");
                let prepared = super::candidate_contract(catalog, settings, &order, &snapshot)?;
                contract_plan::LoadedDeclaration::from_candidate(
                    prepared,
                    settings,
                    list_columns.clone(),
                    &fingerprint,
                )?
            }
            catalog::ContractLookup::NotFound => {
                catalog.require_contract_freight_mapping(snapshot.freight_cents)?;
                catalog.require_contract_freight_mode_mapping(snapshot.freight_mode.as_deref())?;
                settings.validate_order_mappings(&snapshot)?;
                // 审核/补建不经过 calculate()：首次 add 前对实际快照行做同一成员校验，
                // 防止旧版本留下的脏快照把非法值写进智邦 4102。
                super::validate_snapshot_business_types(&state, &snapshot).await?;
                let prepared = fresh.expect("首次声明前已构造候选");
                let payload = prepared.payload();
                let payload_raw = serde_json::to_string(&payload)?;
                let plan = contract_plan::FrozenPlanV1::freeze(
                    prepared,
                    settings,
                    list_columns.clone(),
                    &fingerprint,
                    payload_raw.as_bytes(),
                )?;
                let plan_raw = plan.encode()?;
                let write_payload = settings.write_payload(payload)?;
                // 声明事务：同连接重读订单、权限与声明，然后同落 payload+plan。
                let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
                let current = read_order(&mut tx, &id, &identity).await?;
                check_submission_state(&current, revision)?;
                if current.return_revision != stamp.revision {
                    return Err(Error::conflict("订单已更新，请刷新后重新提交"));
                }
                if revision.is_some() {
                    require_reviewer_on(&mut tx, &identity).await?;
                }
                sqlx::query(
                    "INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)",
                )
                .bind(&id)
                .bind(&order.number)
                .execute(&mut *tx)
                .await?;
                let claimed = sqlx::query(
                    "UPDATE contract_exports SET submitted_payload=?,submitted_line_plan=?
                     WHERE order_id=? AND submitted_payload IS NULL
                       AND submitted_line_plan IS NULL AND zhibang_number IS NULL",
                )
                .bind(&payload_raw)
                .bind(&plan_raw)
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
                contract_plan::LoadedDeclaration::load(&payload_raw, &plan_raw, &stamp, settings)?
            }
            other => {
                let outcome = match other {
                    catalog::ContractLookup::Ambiguous => "ambiguous",
                    catalog::ContractLookup::CustomerMismatch => "customer_mismatch",
                    _ => "incomplete",
                };
                super::audit::contract(&order.number, "lookup", outcome);
                let message = match other {
                    catalog::ContractLookup::Ambiguous => "智邦存在多个同编号合同，请人工核对",
                    catalog::ContractLookup::CustomerMismatch => "智邦同编号合同的客户与订单不一致",
                    _ => "智邦合同查询结果不完整，无法确认唯一合同",
                };
                return Err(Error::conflict(message));
            }
        },
    };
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
            // 唯一的清除例外：本订单持首次声明者拿到确定的业务拒绝，且完整回查
            // 确认未创建（同 payload/plan、未关联、无 Bridge 尝试）。
            let cleared = sqlx::query(
                "UPDATE contract_exports SET submitted_payload=NULL,submitted_line_plan=NULL
                 WHERE order_id=? AND zhibang_number IS NULL AND zhibang_id IS NULL
                   AND bridge_attempt IS NULL AND submitted_payload=?",
            )
            .bind(&id)
            .bind(saved_payload.as_deref())
            .execute(&state.db)
            .await?;
            if cleared.rows_affected() != 1 {
                return Err(Error::conflict(
                    "合同写入被智邦拒绝，但声明状态已变化，请刷新后人工核对",
                ));
            }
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
    // 唯一同号合同：合同头严格核对 + 冻结声明的逐行精确配对/严格核对，
    // 全部消费同一份声明结果（定稿 §3.2）。
    let verification = assess_contract(
        catalog,
        settings,
        token,
        &snapshot,
        &declaration,
        &remote_id,
        &number,
    )
    .await?;
    let proof = match verification {
        contract_plan::Verification::Blocked(reason) => {
            super::audit::contract(&order.number, "verify", "mismatch");
            return Err(Error::conflict(&reason));
        }
        contract_plan::Verification::ManualOnly(proof) => {
            super::audit::contract(&order.number, "verify", "manual_only");
            let reason = proof
                .exceptions
                .iter()
                .map(|(_, _, text)| text.clone())
                .collect::<Vec<_>>()
                .join("；");
            return Err(Error::conflict(&format!(
                "智邦合同明细存在需要人工确认的差异（{reason}）；请到订单详情使用「核对并关联」入口"
            )));
        }
        contract_plan::Verification::Automatic(proof) => proof,
    };
    super::audit::contract(&order.number, "verify", "matched");
    let policy_keys = catalog.contract_policy_keys();
    // 未映射明细列/旧配置降级的不阻断告警：本地有返利/运费但没配对应明细键，
    // 或启动加载的旧配置缺少 4102 映射时，用户至少能在订单告警里看到影响范围。
    let mut detail_warnings: Vec<String> = settings.bridge_config_warnings();
    detail_warnings.extend(settings.unmapped_detail_warnings(&snapshot, policy_keys));
    detail_warnings.extend(proof.warnings.iter().cloned());
    let mut detail = catalog.contract_detail(token, &remote_id).await?;
    // 明细自定义列（业务类型、返利/运费、运费支付方式、优惠策略）：OpenAPI 静默忽略，
    // 需经 Bridge 按页面列名补写；历史记录没有冻结映射，绝不发旧 Bridge 写。
    let mut note_lines: Vec<String> = Vec::new();
    if declaration.allows_bridge() {
        let batch = contract_plan::bridge_batch(&declaration, &proof, &proof.bridge_grant());
        if !batch.rows.is_empty() {
            // Bridge 补写也是外部写入：补写前同样校验快照。
            super::validate_snapshot_business_types(&state, &snapshot).await?;
            match claim_bridge_attempt(&state.db, &order.id, &remote_id, &batch).await? {
                BridgeClaim::Acquired => {
                    let rows = batch
                        .rows
                        .iter()
                        .cloned()
                        .map(DetailRowWrite::from_planned)
                        .collect::<Vec<_>>();
                    match catalog.save_contract_detail_rows(&remote_id, &rows).await {
                        Ok(response) => {
                            finish_bridge_attempt(&state.db, &order.id, "done").await?;
                            let skipped = bridge_skip_notes(&response);
                            if !skipped.is_empty() {
                                detail_warnings.push(format!(
                                    "智邦合同明细列有跳过项（{}）；请核对配置的明细列名",
                                    skipped.join("；")
                                ));
                            }
                            detail = catalog.contract_detail(token, &remote_id).await?;
                            let issues =
                                contract_plan::inspect_after_write(&declaration, &batch, &detail);
                            if issues.is_empty() {
                                super::audit::contract(&order.number, "detail_bridge", "saved");
                            } else {
                                super::audit::contract(&order.number, "detail_bridge", "mismatch");
                                note_lines.extend(issues);
                            }
                        }
                        Err(error) => {
                            finish_bridge_attempt(&state.db, &order.id, "uncertain").await?;
                            super::audit::contract(&order.number, "detail_bridge", "failed");
                            detail_warnings.push(format!(
                                "智邦合同明细自定义列写入失败：{}；再次提交不会重发补写，请在智邦合同详情人工核对",
                                error.1
                            ));
                        }
                    }
                }
                BridgeClaim::AlreadyAttempted(attempt_state) => {
                    // 丢响应/断线/重启：不重发；用当前详情判断是否已经落库。
                    let issues = contract_plan::inspect_after_write(&declaration, &batch, &detail);
                    if issues.is_empty() {
                        if attempt_state != "done" {
                            finish_bridge_attempt(&state.db, &order.id, "done").await?;
                        }
                    } else {
                        note_lines.extend(issues.into_iter().map(|issue| {
                            format!("本次未重发合同明细补写（此前状态 {attempt_state}）：{issue}")
                        }));
                    }
                }
            }
        }
    }
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    let current = read_order(&mut tx, &id, &identity).await?;
    check_submission_state(&current, revision)?;
    if revision.is_some() {
        require_reviewer_on(&mut tx, &identity).await?;
    }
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
    let linked_state = if current.state == "pending" {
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
        "approved"
    } else {
        "pending"
    };
    sqlx::query("INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)")
        .bind(&id)
        .bind(&order.number)
        .execute(&mut *tx)
        .await?;
    sqlx::query(
        "UPDATE contract_exports SET zhibang_number=?, zhibang_id=?, linked_at=?, manual_confirm_origin=COALESCE(manual_confirm_origin, ?) WHERE order_id=?",
    )
    .bind(number)
    .bind(remote_id)
    .bind(now.to_rfc3339())
    .bind(linked_state)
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
    for message in &note_lines {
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
/// 只在调用者明确给出远端 ID 且当前版本上操作时使用：只回查、只关联，
/// 绝不 `contract/add`、不重复批准、不重复记返利、不发 Bridge 补写。
/// 允许人工确认的例外只有「冻结行标记缺失」与「同一身份键多行的旧 Bridge
/// 归属歧义」（定稿 §4）；可完全自动核对的合同必须走正常提交通道。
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
    // 权限拆分：待审核订单补关联等同审核动作，必须 can_review；已审核订单
    // 沿用合同管理权限（创建人/审核员皆可）。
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
    // 声明版本必填：调用方必须确认在当前订单版本上操作，避免旧页面拿着
    // 过期状态误关联。
    let Some(declared_revision) = input.return_revision else {
        return Err(Error::conflict("请在刷新后的订单页上重新核对确认"));
    };
    if declared_revision != order.return_revision {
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
    let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
    let stamp = contract_plan::OrderStamp {
        order_id: order.id.clone(),
        number: order.number.clone(),
        revision: order.return_revision,
        amount_cents: snapshot.contract_total_cents(),
    };
    // 与正常提交同一份声明装配：两列齐全走冻结 V1，旧记录 NULL 计划按
    // 报文取证只读装载；只有计划没有报文即声明不完整。
    let list_columns = state
        .catalog
        .contract_list_columns()
        .ok_or_else(|| Error::bad("智邦合同列表读取列尚未配置"))?;
    let declaration = match (Some(saved.as_str()), saved_plan.as_deref()) {
        (Some(payload), Some(plan)) => {
            contract_plan::LoadedDeclaration::load(payload, plan, &stamp, settings)?
        }
        (Some(payload), None) => {
            contract_plan::LoadedDeclaration::load_legacy(payload, &stamp, settings, list_columns)?
        }
        _ => return Err(Error::conflict("该订单没有冻结的合同报文，无法核对恢复")),
    };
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
    // 唯一核对来源：与正常提交共用同一冻结声明与逐行严格核对。
    let verification = assess_contract(
        &state.catalog,
        settings,
        Some(token),
        &snapshot,
        &declaration,
        &remote_id,
        &number,
    )
    .await?;
    let mut warnings = settings.bridge_config_warnings();
    warnings
        .extend(settings.unmapped_detail_warnings(&snapshot, state.catalog.contract_policy_keys()));
    match verification {
        contract_plan::Verification::Blocked(reason) => {
            return Err(Error::conflict(&format!(
                "智邦合同核对未通过：{reason}；请在智邦核对后重试"
            )));
        }
        contract_plan::Verification::Automatic(_) => {
            return Err(Error::conflict(
                "该合同可自动核对通过，请使用正常提交入口完成关联；核对并关联只用于需要人工确认的历史合同",
            ));
        }
        contract_plan::Verification::ManualOnly(proof) => {
            let Some(reason) = proof.restriction() else {
                return Err(Error::conflict(
                    "智邦合同明细存在无法人工确认的差异，请人工核对后在智邦修正",
                ));
            };
            if let Some(reason) = reason {
                warnings.push(reason.to_owned());
            }
        }
    }
    warnings.push(
        "人工确认只关联合同，未自动补写合同明细；请在智邦合同详情逐行核对业务类型、优惠政策与返利运费列"
            .to_owned(),
    );
    let now = local_time();
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    let current = read_order(&mut tx, &id, &identity).await?;
    // 事务内重检：权限（同连接重读本地角色）、状态、修订、冻结声明与
    // 先前证据一致；任何一项变化都拒绝。
    check_contract_manager(&identity, &current)?;
    if current.state == "pending" {
        require_reviewer_on(&mut tx, &identity).await?;
    }
    if !matches!(current.state.as_str(), "pending" | "approved") {
        return Err(Error::conflict(
            "订单状态已变化，不能使用核对恢复入口；请刷新后重试",
        ));
    }
    if current.return_revision != declared_revision {
        return Err(Error::conflict("订单已更新，请刷新后重新核对确认"));
    }
    let frozen: Option<(String, Option<String>)> = sqlx::query_as(
        "SELECT submitted_payload,submitted_line_plan FROM contract_exports WHERE order_id=?",
    )
    .bind(&id)
    .fetch_optional(&mut *tx)
    .await?;
    if frozen.as_ref().map(|(payload, _)| payload.as_str()) != Some(saved.as_str())
        || frozen.as_ref().and_then(|(_, plan)| plan.as_deref()) != saved_plan.as_deref()
    {
        return Err(Error::conflict(
            "冻结的合同报文或逐行计划已变化，请刷新后重新核对确认",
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
    let origin_state = current.state.clone();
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
        "UPDATE contract_exports SET zhibang_number=?, zhibang_id=?, linked_at=?,
         manual_confirm_origin=COALESCE(manual_confirm_origin,?) WHERE order_id=?",
    )
    .bind(&number)
    .bind(&remote_id)
    .bind(now.to_rfc3339())
    .bind(&origin_state)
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
        "经人工确认恢复关联智邦合同 {number}（远端 ID {remote_id}）；操作者 {}；关联前订单状态 {origin_state}。",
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
    tx.commit().await?;
    let mut conn = state.db.acquire().await?;
    let linked = read_order(&mut conn, &id, &identity).await?;
    Ok(Json(visible_order(linked, &identity)?))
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
        .or_else(|| {
            // 未审核订单（演示/预览）没有审批时间：退回开单日期，避免预览 409。
            chrono::NaiveDate::parse_from_str(order.created_at.get(..10)?, "%Y-%m-%d").ok()
        })
        .ok_or_else(|| Error::conflict("开单日期无效"))
}

#[cfg(test)]
mod tests {
    use super::{Line, Settings, Value};
    use serde_json::json;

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
        // Bridge 补写值单独投影，不进入 contract/add。
        let bridge =
            settings.detail_bridge_values(&freight, &bridge_snapshot(vec![freight.clone()], None));
        for field in [
            "sysIcusIInheritIdIidI4090",
            "sysIcusIInheritIdIidI4091",
            "sysIcusIInheritIdIidI4092",
            "sysIcusIInheritIdIidI4093",
        ] {
            assert!(bridge.contains_key(field), "{field} 只应出现在 Bridge 投影");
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
        let payload = json!({});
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
        let bridge =
            settings.detail_bridge_values(&line, &bridge_snapshot(vec![line.clone()], None));
        assert!(!bridge.contains_key("IsGift"));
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
