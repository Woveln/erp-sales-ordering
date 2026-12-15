use super::{
    AppState, ContractHeader, Error, Identity, Line, Result, Snapshot, base_quantity, catalog,
    check_contract_manager, contract_payload, local_time, read_order, visible_order,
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

/// 智邦合同明细「优惠政策」自定义字段（原点实例）：拆分行必须能经 Bridge 回读该列。
pub(super) const DISCOUNT_POLICY_DBNAME: &str = "sysIcusIInheritIdIidI4089";

/// 是否为拆分档位生成的规则赠品行：`gift && line_origin == rule_gift && business_type.is_some()`。
/// 旧自动赠品行没有显式业务类型，不算拆分行。
pub(super) fn is_split_gift_line(line: &Line) -> bool {
    line.gift
        && line.line_origin.as_deref() == Some("rule_gift")
        && line
            .business_type
            .as_deref()
            .map(str::trim)
            .is_some_and(|value| !value.is_empty())
}

pub(super) fn snapshot_has_split_gift(snapshot: &Snapshot) -> bool {
    snapshot.lines.iter().any(is_split_gift_line)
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
const BRIDGE_ONLY_DETAIL_KEYS: [&str; 8] = [
    "base_quantity",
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
pub(super) struct DetailRowWrite {
    pub row_id: i64,
    /// 配对到的快照行下标（按 add 报文原序），回读核验按行 ID 与该下标取用。
    pub line_index: usize,
    pub business_type: String,
    pub fields: std::collections::BTreeMap<String, String>,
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
    base_quantity: Option<String>,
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
            "base_quantity" => self.base_quantity.as_deref(),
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
            self.base_quantity.as_deref(),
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

/// 智邦合同明细行：唯一正整数 Id 与回读原文，配对桶内按 Id 排序后 1 对 1 消费。
#[derive(Clone)]
#[cfg_attr(test, derive(Debug))]
struct DetailEntry {
    row_id: i64,
    row: Value,
}

/// 碰撞桶区分字段子分组返回：`(区分字段, 发送侧子组键→下标, 详情侧子组键→明细行)`。
type DiscriminatingGroups = (
    Vec<String>,
    std::collections::BTreeMap<Vec<(String, String)>, Vec<usize>>,
    std::collections::BTreeMap<Vec<(String, String)>, Vec<DetailEntry>>,
);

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
    #[serde(skip_serializing_if = "Option::is_none")]
    pub base_quantity: Option<String>,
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
            base_quantity: settings
                .detail_fields
                .base_quantity
                .as_ref()
                .and(line.base_quantity.clone()),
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
    /// 合同详情回读单位键：未配置或空白时用升级后的默认 `UnitName`。
    fn detail_unit_key(&self) -> &str {
        self.detail_unit
            .as_deref()
            .map(str::trim)
            .filter(|key| !key.is_empty())
            .unwrap_or(DEFAULT_DETAIL_UNIT_KEY)
    }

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
        settings.check_duplicate_field_mappings()?;
        if settings.writes_base_quantity()
            && settings.detail_fields.base_quantity.as_deref() != Some(base_quantity::FIELD)
        {
            return Err(Error::bad("常用单位数量须映射到 sysIcusIInheritIdIidI4637"));
        }
        if settings.bridged_detail_fields() && !settings.bridges_business_type() {
            if require_bridge_business_type || settings.writes_base_quantity() {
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
            (self.detail_fields.base_quantity.as_deref(), "常用单位数量"),
        ] {
            if field == Some(base_quantity::FIELD) && label != "常用单位数量" {
                return Err(Error::bad("明细 4637 仅可配置为常用单位数量 base_quantity"));
            }
            duplicate(field, label)?;
        }
        Ok(())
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

    /// 合同详情行 Id 与快照行的旧式配对（仅测试适配与 business_type_updates 用）：
    /// 优先用商品编码+单位+数量，其次只按编码；匹配不到的行留给回读告警，不猜测。
    /// 生产配对走 `detail_row_updates` 的五元组分桶，此函数不再参与生产路径。
    #[cfg(test)]
    fn detail_row_matches(&self, detail: &Value, snapshot: &Snapshot) -> Vec<(i64, usize)> {
        let Some(rows) = detail.get("contractlist").and_then(Value::as_array) else {
            return Vec::new();
        };
        let mut used = vec![false; snapshot.lines.len()];
        let mut matches = Vec::new();
        for row in rows {
            let Some(row_id) =
                catalog::integer(&row["Id"]).or_else(|| catalog::integer(&row["id"]))
            else {
                continue;
            };
            let Some(code) = clean_text(&row["ProductCode"]).or_else(|| clean_text(&row["Order1"]))
            else {
                continue;
            };
            // 单位键与回读核对共用：升级后 Unit 是单位 ID，单位名称在 UnitName。
            let unit = unit_text(row, UnitKey::Detail(self.detail_unit_key()));
            let quantity = catalog::whole_quantity(&row["Num"])
                .or_else(|| catalog::whole_quantity(&row["num1"]));
            let index = snapshot
                .lines
                .iter()
                .enumerate()
                .position(|(index, line)| {
                    !used[index]
                        && line.code == code
                        // 与签名核对同一口径：两侧都 trim 后再比较，避免快照单位带
                        // 首尾空白时签名通过、这里却配不上行。
                        && unit.is_none_or(|unit| line.unit.trim() == unit)
                        && quantity.is_none_or(|quantity| line.quantity == quantity)
                })
                .or_else(|| {
                    snapshot
                        .lines
                        .iter()
                        .enumerate()
                        .position(|(index, line)| !used[index] && line.code == code)
                });
            let Some(index) = index else {
                continue;
            };
            used[index] = true;
            matches.push((row_id, index));
        }
        matches
    }

    /// 经 Bridge 补写的明细列（OpenAPI 静默忽略的自定义列）。
    /// 是否映射了物流公司明细列（4023）。建单/重提时据此提前报错，
    /// 避免订单停在待审核后才发现合同写不进去。
    pub(super) fn maps_logistics_company(&self) -> bool {
        self.detail_fields.logistics_company.is_some()
    }

    pub(super) fn writes_base_quantity(&self) -> bool {
        self.detail_fields.base_quantity.is_some()
    }

    pub(super) fn base_quantity_warning(&self, snapshot: &Snapshot) -> Result<Option<String>> {
        let enabled = self.writes_base_quantity();
        let frozen = base_quantity::validate_snapshot(&snapshot.lines, enabled)?;
        Ok((enabled && !frozen)
            .then(|| "历史订单未留存常用单位数量，跳过明细 4637，请在智邦核对".to_owned()))
    }

    fn bridged_detail_fields(&self) -> bool {
        self.detail_fields.rebate_unit.is_some()
            || self.writes_base_quantity()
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
        let rebate = super::line_rebate_cents(snapshot, line).unwrap_or(0);
        let rebate_unit = if line.quantity > 0 {
            unit_cents(rebate, line.quantity)
        } else {
            0
        };
        for (field, value) in [
            (
                self.detail_fields.base_quantity.as_ref(),
                line.base_quantity.clone(),
            ),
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

    /// 详情单位文本：按配置的 `detail_unit`（默认 UnitName）读，与 PR #58 的
    /// `unit_text` 同一口径：显式自定义键只读该键，默认 `UnitName` 已存在且为字符串
    /// 时只读它（空白不回退），仅缺失/非字符串时回退旧实例的 `Unit` 文本。
    fn detail_unit_text(&self, row: &Value) -> Option<String> {
        unit_text(row, UnitKey::Detail(self.detail_unit_key())).map(str::to_owned)
    }

    /// 已用于 verify 的逻辑 add 行：支持 contractList 数组或 JSON 文本两种形态。
    fn sent_contract_rows(sent: &Value) -> Result<Vec<Value>> {
        match sent.get("contractList") {
            Some(Value::Array(rows)) => Ok(rows.clone()),
            Some(Value::String(text)) => serde_json::from_str(text).map_err(|_| {
                Error::conflict("已提交合同报文无法配对合同详情，请按原订单号在智邦核查")
            }),
            _ => Err(Error::conflict(
                "已提交合同报文无法配对合同详情，请按原订单号在智邦核查",
            )),
        }
    }

    /// 原生字段值表（add 侧）：只取已知可回读字段的规范化值，供碰撞桶内子分组。
    /// 返回按字段名排序的「字段 → 规范化值」表；缺失字段不出现在表里。
    fn native_values_sent(&self, sent: &Value) -> std::collections::BTreeMap<String, String> {
        let mut values = std::collections::BTreeMap::new();
        value_push(
            &mut values,
            "name",
            clean_text(&sent["ProductName"]).map(str::to_owned),
        );
        value_push(
            &mut values,
            "model",
            clean_text(&sent["ProductType"]).map(str::to_owned),
        );
        value_push(
            &mut values,
            "invoice",
            clean_text(&sent["InvoiceTypeName"]).map(str::to_owned),
        );
        if let Some(cents) = sent.get("Concessions").and_then(catalog::hundredths) {
            values.insert("concessions".into(), cents.to_string());
        }
        if let Some(rate) = sent.get("TaxRate").and_then(catalog::hundredths) {
            values.insert("tax_rate".into(), rate.to_string());
        }
        if let Some(tax) = sent.get("IsTax") {
            values.insert("is_tax".into(), norm_native_value(tax));
        }
        let fields = &self.detail_fields;
        for (label, field) in [
            ("auxiliary_unit", fields.auxiliary_unit.as_deref()),
            ("warehouse", fields.warehouse.as_deref()),
            ("storage_location", fields.storage_location.as_deref()),
            ("outbound_method", fields.outbound_method.as_deref()),
        ] {
            if let Some(field) = field {
                value_push(
                    &mut values,
                    label,
                    clean_text(&sent[field]).map(str::to_owned),
                );
            }
        }
        if let Some(field) = fields.auxiliary_quantity.as_deref()
            && let Some(value) = sent.get(field)
        {
            values.insert("auxiliary_quantity".into(), norm_native_value(value));
        }
        if let Some(field) = fields.points.as_deref()
            && let Some(value) = sent.get(field)
        {
            values.insert("points".into(), norm_native_value(value));
        }
        values
    }

    /// 原生字段值表（详情侧）：与 add 侧同一组已知可回读字段、同一规范化口径。
    fn native_values_detail(&self, row: &Value) -> std::collections::BTreeMap<String, String> {
        let mut values = std::collections::BTreeMap::new();
        value_push(
            &mut values,
            "name",
            clean_text(&row["Title"])
                .or_else(|| clean_text(&row["ProductName"]))
                .map(str::to_owned),
        );
        value_push(
            &mut values,
            "model",
            clean_text(&row["Type1"])
                .or_else(|| clean_text(&row["ProductType"]))
                .map(str::to_owned),
        );
        value_push(
            &mut values,
            "invoice",
            clean_text(&row["InvoiceType"])
                .or_else(|| clean_text(&row["InvoiceTypeName"]))
                .map(str::to_owned),
        );
        let discount_key = self.detail_discount.as_deref().unwrap_or("Concessions");
        if let Some(value) = contract_detail_value(row, discount_key)
            && let Some(cents) = catalog::hundredths(value)
        {
            values.insert("concessions".into(), cents.to_string());
        }
        if let Some(value) = row.get("taxRate").or_else(|| row.get("TaxRate"))
            && let Some(rate) = catalog::hundredths(value)
        {
            values.insert("tax_rate".into(), rate.to_string());
        }
        if let Some(value) = row.get("isTax").or_else(|| row.get("IsTax")) {
            values.insert("is_tax".into(), norm_native_value(value));
        }
        let fields = &self.detail_fields;
        for (label, field) in [
            ("auxiliary_unit", fields.auxiliary_unit.as_deref()),
            ("warehouse", fields.warehouse.as_deref()),
            ("storage_location", fields.storage_location.as_deref()),
            ("outbound_method", fields.outbound_method.as_deref()),
        ] {
            if let Some(field) = field {
                value_push(
                    &mut values,
                    label,
                    clean_text(&row[field]).map(str::to_owned),
                );
            }
        }
        if let Some(field) = fields.auxiliary_quantity.as_deref()
            && let Some(value) = row.get(field)
        {
            values.insert("auxiliary_quantity".into(), norm_native_value(value));
        }
        if let Some(field) = fields.points.as_deref()
            && let Some(value) = contract_detail_value(row, field)
        {
            values.insert("points".into(), norm_native_value(value));
        }
        values
    }

    /// 碰撞桶内子分组：只投影发送桶内**实际存在差异**的已知可回读字段。
    ///
    /// 详情端与 add 端对同一字段的序列化常常不同（`isTax` "1"/"是"、零优惠
    /// 省略等），整行指纹比对会把未变化的公共字段也当成差异，把已唯一分组的
    /// 仓库误判成歧义。这里先用值表找出发送桶内有差异的字段，只拿这些字段
    /// 在两侧建子分组键：详情端等价写法经同一规范化（`norm_native_value` /
    /// `hundredths` / 别名回退）折算后不参与分组。返回
    /// `(区分字段, 发送侧子组, 详情侧子组)`；区分字段为空表示发送侧其实完全
    /// 一致，调用方走真克隆配对。任何一侧关键字段解析失败返回 `None`，
    /// 调用方返回 409（无法唯一归组）。
    fn discriminating_groups(
        &self,
        sent_rows: &[Value],
        indices: &[usize],
        details: &[DetailEntry],
    ) -> Option<DiscriminatingGroups> {
        let mut sent_values = std::collections::BTreeMap::new();
        for &index in indices {
            sent_values.insert(index, self.native_values_sent(&sent_rows[index]));
        }
        // 发送桶内各字段取值是否真的不同；字段在部分行缺失也视为有差异（保守）。
        let mut differs = std::collections::BTreeSet::new();
        let first = indices[0];
        for &index in indices.iter().skip(1) {
            let base = &sent_values[&first];
            let other = &sent_values[&index];
            for key in base.keys().chain(other.keys()) {
                if base.get(key) != other.get(key) {
                    differs.insert(key.clone());
                }
            }
        }
        let discriminators: Vec<String> = differs.into_iter().collect();
        if discriminators.is_empty() {
            return Some((Vec::new(), Default::default(), Default::default()));
        }
        let project = |values: &std::collections::BTreeMap<String, String>| {
            discriminators
                .iter()
                .map(|key| (key.clone(), values.get(key).cloned()))
                .collect::<Vec<(String, Option<String>)>>()
        };
        // 详情侧同一字段的值表：按桶内**所有**发送子组判断缺键是否可匹配。
        // 发送桶本身确有子组省略某区分字段时，详情行缺该字段可归入那个子组；
        // 只有没有任何发送子组缺该字段、详情行却缺值时区分值才真正丢失，归组
        // 不可靠。全部详情行都缺值导致基数/键对不上时，下游键集比较同样 409。
        let missing_allowed: std::collections::BTreeSet<&String> = discriminators
            .iter()
            .filter(|key| {
                sent_values
                    .values()
                    .any(|values| !values.contains_key(*key))
            })
            .collect();
        let mut detail_values = std::collections::BTreeMap::new();
        for entry in details {
            let values = self.native_values_detail(&entry.row);
            let projection = project(&values);
            for (key, value) in &projection {
                if value.is_none() && !missing_allowed.contains(key) {
                    return None;
                }
            }
            detail_values.insert(entry.row_id, values);
        }
        let project_key = |projection: Vec<(String, Option<String>)>| {
            projection
                .into_iter()
                .map(|(key, value)| (key, value.unwrap_or_default()))
                .collect::<Vec<(String, String)>>()
        };
        let mut sent_groups: std::collections::BTreeMap<Vec<(String, String)>, Vec<usize>> =
            Default::default();
        for (&index, values) in &sent_values {
            sent_groups
                .entry(project_key(project(values)))
                .or_default()
                .push(index);
        }
        let mut detail_groups: std::collections::BTreeMap<Vec<(String, String)>, Vec<DetailEntry>> =
            Default::default();
        for entry in details {
            let values = &detail_values[&entry.row_id];
            detail_groups
                .entry(project_key(project(values)))
                .or_default()
                .push(entry.clone());
        }
        Some((discriminators, sent_groups, detail_groups))
    }

    /// 按合同详情行 Id 生成 Bridge 明细写入列表。
    ///
    /// 配对契约：接收已经用于 `verify` 的逻辑 add JSON（`sent`，重试时为已存的
    /// `submitted_payload`，不按当前设置重拼备注/单价）与原订单快照。发送侧以
    /// `contractList` 原序下标索引 `snapshot.lines`。先按
    /// `(code, unit, qty, price_cents, intro)` 五元组分桶，再在碰撞桶内按已知
    /// 可回读原生字段子分组，同组按发送下标与 `row_id` 升序 1 对 1 配对，整组
    /// 写给同一行 ID。任何基数不符、缺/重复行 ID、无法唯一归组或稀疏列残值
    /// 一律返回 409，调用方据此整单零 Bridge 写入。
    /// 启动加载的旧配置缺少 4102 映射则整批跳过，避免 Bridge 拒绝。
    pub(super) fn detail_row_updates(
        &self,
        detail: &Value,
        sent: &Value,
        snapshot: &Snapshot,
    ) -> Result<Vec<DetailRowWrite>> {
        if self.bridged_detail_fields() && !self.bridges_business_type() {
            return Ok(Vec::new());
        }
        if !self.bridges_business_type() && !self.bridged_detail_fields() {
            return Ok(Vec::new());
        }
        let conflict = |message: &str| {
            Error::conflict(&format!(
                "{message}，请按原订单号在智邦核查合同明细后再重试"
            ))
        };
        let sent_rows = Self::sent_contract_rows(sent)?;
        if sent_rows.len() != snapshot.lines.len() {
            return Err(conflict("已提交合同报文与订单快照行数不一致"));
        }
        let detail_rows = detail
            .get("contractlist")
            .and_then(Value::as_array)
            .ok_or_else(|| conflict("智邦合同明细无法读取，无法配对补写"))?;
        if detail_rows.len() != sent_rows.len() {
            return Err(conflict("智邦合同明细行数与订单不一致"));
        }
        type BucketKey = (String, String, i64, i64, String);
        let mut sent_buckets: std::collections::BTreeMap<BucketKey, Vec<usize>> =
            std::collections::BTreeMap::new();
        for (index, row) in sent_rows.iter().enumerate() {
            let code = clean_text(&row["ProductCode"])
                .filter(|text| !text.is_empty())
                .ok_or_else(|| conflict("已提交合同报文缺少商品编码"))?;
            let unit = clean_text(&row["productUnitName"])
                .filter(|text| !text.is_empty())
                .ok_or_else(|| conflict("已提交合同报文缺少销售单位"))?;
            let quantity = catalog::whole_quantity(&row["Num"])
                .ok_or_else(|| conflict("已提交合同报文数量无法配对"))?;
            let price_cents = catalog::hundredths(&row["Price"])
                .ok_or_else(|| conflict("已提交合同报文单价无法配对"))?;
            let intro = clean_text(&row["Intro"]).unwrap_or_default().to_owned();
            sent_buckets
                .entry((
                    code.to_owned(),
                    unit.to_owned(),
                    quantity,
                    price_cents,
                    intro,
                ))
                .or_default()
                .push(index);
        }
        let mut detail_buckets: std::collections::BTreeMap<BucketKey, Vec<DetailEntry>> =
            std::collections::BTreeMap::new();
        let mut seen_ids = std::collections::BTreeSet::new();
        let price_key = self.detail_price.as_str();
        for row in detail_rows {
            let row_id = catalog::integer(&row["Id"])
                .or_else(|| catalog::integer(&row["id"]))
                .filter(|id| *id > 0)
                .ok_or_else(|| conflict("智邦合同明细缺少有效行 ID"))?;
            if !seen_ids.insert(row_id) {
                return Err(conflict("智邦合同明细行 ID 重复"));
            }
            let code = clean_text(&row["Order1"])
                .or_else(|| clean_text(&row["ProductCode"]))
                .filter(|text| !text.is_empty())
                .ok_or_else(|| conflict("智邦合同明细缺少商品编码"))?;
            let unit = self
                .detail_unit_text(row)
                .ok_or_else(|| conflict("智邦合同明细缺少销售单位"))?;
            let quantity = catalog::whole_quantity(&row["num1"])
                .or_else(|| catalog::whole_quantity(&row["Num"]))
                .ok_or_else(|| conflict("智邦合同明细数量无法配对"))?;
            let price_cents = catalog::hundredths(&row[price_key])
                .or_else(|| catalog::hundredths(&row["Price"]))
                .or_else(|| catalog::hundredths(&row["priceAfterTax"]))
                .ok_or_else(|| conflict("智邦合同明细单价无法配对"))?;
            let intro = clean_text(&row["Intro"]).unwrap_or_default().to_owned();
            detail_buckets
                .entry((code.to_owned(), unit, quantity, price_cents, intro))
                .or_default()
                .push(DetailEntry {
                    row_id,
                    row: row.clone(),
                });
        }
        if sent_buckets.keys().collect::<Vec<_>>() != detail_buckets.keys().collect::<Vec<_>>() {
            return Err(conflict(
                "智邦合同明细与订单商品、单位、数量、单价或备注不一致",
            ));
        }
        let mut planned: Vec<(usize, DetailRowWrite, Value)> = Vec::new();
        for (key, sent_indices) in &sent_buckets {
            let details = detail_buckets
                .get(key)
                .ok_or_else(|| conflict("智邦合同明细与订单不一致"))?;
            if sent_indices.len() != details.len() {
                return Err(conflict("智邦合同明细行数与订单不一致"));
            }
            if sent_indices.len() == 1 {
                let index = sent_indices[0];
                let entry = &details[0];
                let line = &snapshot.lines[index];
                planned.push((
                    index,
                    DetailRowWrite {
                        row_id: entry.row_id,
                        line_index: index,
                        business_type: self.paired_business_type(line, &entry.row),
                        fields: self.detail_bridge_values(line, snapshot),
                    },
                    entry.row.clone(),
                ));
                continue;
            }
            // 碰撞桶先比较发送侧（排除 4102 的）add 行：真正克隆（原生字段完全一致）
            // 的行直接按发送下标升序与唯一正整数 ID 升序 1 对 1 整组配对，
            // 不要求详情镜像每个 add 字段的序列化形式（如 isTax="1"/"是"、
            // 零优惠省略等详情端等价写法）。发送侧确有差异时，只拿发送桶内
            // 实际存在差异的已知可回读字段做子分组——公共字段（如整单相同的
            // isTax 写法）不参与指纹，避免详情端等价序列化被误判成归组差异。
            let sent_is_uniform = sent_indices.windows(2).all(|pair| {
                self.native_values_sent(&sent_rows[pair[0]])
                    == self.native_values_sent(&sent_rows[pair[1]])
            }) && !self.unknown_native_differs(&sent_rows, sent_indices);
            if sent_is_uniform {
                let mut sorted_indices = sent_indices.clone();
                sorted_indices.sort_unstable();
                let mut group_details = details.clone();
                group_details.sort_by_key(|entry| entry.row_id);
                let group_planned =
                    self.plan_uniform_group(snapshot, &sorted_indices, &group_details)?;
                self.check_sparse_column_residuals(&group_planned)?;
                planned.extend(group_planned);
                continue;
            }
            if self.unknown_native_differs(&sent_rows, sent_indices) {
                return Err(conflict("智邦合同明细同组行存在无法核对的原生字段差异"));
            }
            let Some((_discriminators, sent_groups, detail_groups)) =
                self.discriminating_groups(&sent_rows, sent_indices, details)
            else {
                return Err(conflict(
                    "智邦合同明细同组行的区分字段无法回读，无法唯一配对",
                ));
            };
            if sent_groups.keys().collect::<Vec<_>>() != detail_groups.keys().collect::<Vec<_>>() {
                return Err(conflict("智邦合同明细同组行原生字段不一致，无法唯一配对"));
            }
            for (_projection, indices) in &sent_groups {
                let mut group_details = detail_groups
                    .get(_projection)
                    .ok_or_else(|| conflict("智邦合同明细同组行无法唯一配对"))?
                    .clone();
                if indices.len() != group_details.len() {
                    return Err(conflict("智邦合同明细同组行基数不一致"));
                }
                group_details.sort_by_key(|entry| entry.row_id);
                let mut sorted_indices = indices.clone();
                sorted_indices.sort_unstable();
                let group_planned =
                    self.plan_uniform_group(snapshot, &sorted_indices, &group_details)?;
                self.check_sparse_column_residuals(&group_planned)?;
                planned.extend(group_planned);
            }
        }
        planned.sort_by_key(|(index, _, _)| *index);
        Ok(planned.into_iter().map(|(_, write, _)| write).collect())
    }

    /// 同一原生子组按发送下标与 `row_id` 分别升序逐个配对，每个 ID 拿整组写值。
    fn plan_uniform_group(
        &self,
        snapshot: &Snapshot,
        sorted_indices: &[usize],
        group_details: &[DetailEntry],
    ) -> Result<Vec<(usize, DetailRowWrite, Value)>> {
        let mut group_planned: Vec<(usize, DetailRowWrite, Value)> = Vec::new();
        for (&index, entry) in sorted_indices.iter().zip(group_details.iter()) {
            let line = &snapshot.lines[index];
            group_planned.push((
                index,
                DetailRowWrite {
                    row_id: entry.row_id,
                    line_index: index,
                    business_type: self.paired_business_type(line, &entry.row),
                    fields: self.detail_bridge_values(line, snapshot),
                },
                entry.row.clone(),
            ));
        }
        Ok(group_planned)
    }

    /// 稀疏列重放保护：同子组内某列只对部分计划行写入时，省略该列的详情行
    /// 已有非空残值会留在旧值上，返回 409 请人工核查。
    /// 空值判定用 `is_detail_residual_value`：数字 `0` 是已有非空值（与
    /// 「未填写」有业务区别），只有 null/空串/纯空白视为未填。
    fn check_sparse_column_residuals(
        &self,
        group_planned: &[(usize, DetailRowWrite, Value)],
    ) -> Result<()> {
        let mut all_fields = std::collections::BTreeSet::new();
        for (_, write, _) in group_planned {
            all_fields.extend(write.fields.keys().cloned());
        }
        for field in &all_fields {
            let sometimes_written = group_planned
                .iter()
                .any(|(_, write, _)| write.fields.contains_key(field));
            let sometimes_omitted = group_planned
                .iter()
                .any(|(_, write, _)| !write.fields.contains_key(field));
            if sometimes_written && sometimes_omitted {
                for (_, write, detail_row) in group_planned {
                    if !write.fields.contains_key(field)
                        && detail_row
                            .get(field)
                            .is_some_and(|value| !is_detail_residual_value(value))
                    {
                        return Err(Error::conflict(&format!(
                            "智邦合同明细行 {} 的「{field}」列已有值而本次计划未写入，重放会残留旧值，请人工核查，请按原订单号在智邦核查合同明细后再重试",
                            write.row_id
                        )));
                    }
                }
            }
        }
        Ok(())
    }

    /// 配对后的业务类型：4102 已映射时按行值，未映射时回传页面当前值。
    fn paired_business_type(&self, line: &Line, detail_row: &Value) -> String {
        if self.bridges_business_type() {
            self.line_business_type(line)
        } else {
            clean_text(&detail_row[BUSINESS_TYPE_DBNAME])
                .map(str::to_owned)
                .unwrap_or_else(|| self.line_business_type(line))
        }
    }

    /// 碰撞桶内未知原生字段检查：排除五元组、4102、Bridge-only 列与已知可回读字段后，
    /// 若剩余 add 字段在桶内取值不一致，详情无法唯一归组，直接拒绝。
    fn unknown_native_differs(&self, sent_rows: &[Value], indices: &[usize]) -> bool {
        let known: std::collections::BTreeSet<&str> = [
            "ProductCode",
            "productUnitName",
            "Num",
            "Price",
            "Intro",
            "ProductName",
            "ProductType",
            "InvoiceTypeName",
            "Concessions",
            "TaxRate",
            "IsTax",
            "Discount",
        ]
        .into_iter()
        .collect();
        let mut mapped: std::collections::BTreeSet<&str> = std::collections::BTreeSet::new();
        for field in [
            self.detail_fields.business_type.as_deref(),
            self.detail_fields.auxiliary_unit.as_deref(),
            self.detail_fields.auxiliary_quantity.as_deref(),
            self.detail_fields.warehouse.as_deref(),
            self.detail_fields.storage_location.as_deref(),
            self.detail_fields.outbound_method.as_deref(),
            self.detail_fields.points.as_deref(),
        ]
        .into_iter()
        .flatten()
        {
            mapped.insert(field);
        }
        for key in BRIDGE_ONLY_DETAIL_KEYS {
            if let Some(field) = self.detail_fields.bridge_only_field(key) {
                mapped.insert(field);
            }
        }
        let mut values_by_key: std::collections::BTreeMap<String, Vec<Option<String>>> =
            std::collections::BTreeMap::new();
        for &index in indices {
            let Some(object) = sent_rows[index].as_object() else {
                continue;
            };
            for (key, value) in object {
                if known.contains(key.as_str()) || mapped.contains(key.as_str()) {
                    continue;
                }
                if is_absent_value(value) {
                    continue;
                }
                values_by_key
                    .entry(key.clone())
                    .or_default()
                    .push(Some(norm_native_value(value)));
            }
        }
        values_by_key.values().any(|values| {
            values.len() != indices.len() || values.windows(2).any(|pair| pair[0] != pair[1])
        })
    }

    /// 仅测试适配：旧测试夹具只有详情行、没有真实 add 报文时，按快照合成逻辑 add 并
    /// 补齐详情五元组缺失字段后走同一配对核心。生产路径必须传真实 submitted_payload。
    #[cfg(test)]
    pub(super) fn detail_row_updates_for_test(
        &self,
        detail: &Value,
        snapshot: &Snapshot,
    ) -> Vec<DetailRowWrite> {
        if self.bridged_detail_fields() && !self.bridges_business_type() {
            return Vec::new();
        }
        if !self.bridges_business_type() && !self.bridged_detail_fields() {
            return Vec::new();
        }
        let mut sent_rows = Vec::new();
        for line in &snapshot.lines {
            let intro = if line.gift {
                let prefix = if line.is_manual_gift() {
                    "手工赠送".to_owned()
                } else {
                    self.gift_intro_prefix().to_owned()
                };
                super::gift_intro(&prefix, line.policy.as_deref(), &line.note)
            } else {
                line.note.trim().to_owned()
            };
            let mut row = json!({
                "ProductCode": line.code,
                "productUnitName": line.unit,
                "Num": line.quantity,
                "Price": line.price_cents as f64 / 100.0,
                "Intro": intro,
                "ProductName": line.name,
                "Concessions": line.discount_cents as f64 / 100.0,
            });
            if let Some(model) = &line.model {
                row["ProductType"] = json!(model);
            }
            sent_rows.push(row);
        }
        let sent = json!({"contractList": sent_rows.clone()});
        let mut augmented = detail.clone();
        if let Some(out) = augmented
            .get_mut("contractlist")
            .and_then(Value::as_array_mut)
        {
            let matches = self.detail_row_matches(detail, snapshot);
            let mut by_position: std::collections::HashMap<usize, usize> =
                std::collections::HashMap::new();
            if let Some(rows) = detail.get("contractlist").and_then(Value::as_array) {
                for (position, row) in rows.iter().enumerate() {
                    let row_id =
                        catalog::integer(&row["Id"]).or_else(|| catalog::integer(&row["id"]));
                    if let Some((_, line_index)) =
                        matches.iter().find(|(rid, _)| Some(*rid) == row_id)
                    {
                        by_position.insert(position, *line_index);
                    }
                }
            }
            for (position, row) in out.iter_mut().enumerate() {
                let Some(&line_index) = by_position.get(&position) else {
                    continue;
                };
                let line = &snapshot.lines[line_index];
                let object = row.as_object_mut().expect("detail row object");
                object
                    .entry("Order1".to_owned())
                    .or_insert_with(|| json!(line.code));
                object
                    .entry("UnitName".to_owned())
                    .or_insert_with(|| json!(line.unit));
                if !object.contains_key("num1") && !object.contains_key("Num") {
                    object.insert("num1".to_owned(), json!(line.quantity));
                }
                if !object.contains_key(&self.detail_price)
                    && !object.contains_key("Price")
                    && !object.contains_key("priceAfterTax")
                {
                    object.insert(
                        self.detail_price.clone(),
                        json!(line.price_cents as f64 / 100.0),
                    );
                }
                if !object.contains_key("Intro") {
                    object.insert("Intro".to_owned(), sent_rows[line_index]["Intro"].clone());
                }
            }
        }
        self.detail_row_updates(&augmented, &sent, snapshot)
            .expect("test detail pairing should succeed")
    }

    /// 按合同详情行 Id 生成业务类型写入列表：优先用商品编码+单位+数量匹配快照行，
    /// 其次只按编码；匹配不到的行留给回读告警，不猜测。
    #[cfg(test)]
    pub(super) fn business_type_updates(
        &self,
        detail: &Value,
        snapshot: &Snapshot,
    ) -> Vec<(i64, String)> {
        if !self.bridges_business_type() {
            return Vec::new();
        }
        self.detail_row_matches(detail, snapshot)
            .into_iter()
            .map(|(row_id, index)| (row_id, self.line_business_type(&snapshot.lines[index])))
            .collect()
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
            ("常用单位数量", self.detail_fields.base_quantity.as_deref()),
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
            ("base_quantity", fields.base_quantity.as_ref()),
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
    /// 补写后的详情行 ID 索引：一次性把 `contractlist` 变成「唯一正整数 ID → 行」。
    /// 重复 ID、缺失/非正整数 ID 或详情不可读都直接返回可读 409（保留 submitted），
    /// 绝不取首个同 ID 行蒙混：重复 ID 的错误副本会掩盖正确的 4102/4089 回读。
    pub(super) fn detail_rows_by_id<'a>(
        &self,
        detail: &'a Value,
    ) -> Result<std::collections::BTreeMap<i64, &'a Value>> {
        let rows = detail
            .get("contractlist")
            .and_then(Value::as_array)
            .ok_or_else(|| {
                Error::conflict("智邦合同明细无法读取，无法核对补写结果，请按原订单号在智邦核查合同明细后再重试")
            })?;
        let mut index = std::collections::BTreeMap::new();
        for row in rows {
            let row_id = catalog::integer(&row["Id"])
                .or_else(|| catalog::integer(&row["id"]))
                .filter(|id| *id > 0)
                .ok_or_else(|| {
                    Error::conflict("智邦合同明细缺少有效行 ID，无法核对补写结果，请按原订单号在智邦核查合同明细后再重试")
                })?;
            if index.insert(row_id, row).is_some() {
                return Err(Error::conflict(&format!(
                    "智邦合同明细行 ID {} 重复，无法核对补写结果，请按原订单号在智邦核查合同明细后再重试",
                    row_id
                )));
            }
        }
        Ok(index)
    }

    fn verify_quantity_rows(
        &self,
        plan: &[DetailRowWrite],
        before: &Value,
        saved: &std::collections::BTreeMap<i64, &Value>,
    ) -> Result<()> {
        let original = self.detail_rows_by_id(before)?;
        let signature = |row| {
            line_signature(
                row,
                ["Order1", "Type1", "num1", &self.detail_price, "InvoiceType"],
                UnitKey::Detail(self.detail_unit_key()),
            )
        };
        for write in plan {
            let expected = original.get(&write.row_id).and_then(|row| signature(row));
            let actual = saved.get(&write.row_id).and_then(|row| signature(row));
            if expected.is_none() || actual != expected {
                return Err(base_quantity::unconfirmed(&format!(
                    "明细行 {} 回读的商品、单位、数量或其他原生字段与补写前不一致",
                    write.row_id
                )));
            }
        }
        base_quantity::verify(plan, saved)
    }

    pub(super) fn bridged_detail_conflicts(
        &self,
        saved_rows: &std::collections::BTreeMap<i64, &Value>,
        rows: &[DetailRowWrite],
    ) -> Vec<(&'static str, &'static str, &str)> {
        let labels = self.mapped_detail_labels();
        let mut conflicts = Vec::new();
        for row in rows {
            let Some(saved_row) = saved_rows.get(&row.row_id) else {
                continue;
            };
            for &(label, field) in &labels {
                if field == base_quantity::FIELD {
                    continue;
                }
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
        // 拆分订单首次 add 前必须已配置可桥接的 4102 和目标 4089，否则拆分行
        // 的业务类型/优惠政策无法在合同明细落库，提前返回 400 而不是写出残缺合同。
        self.require_split_gift_mappings(snapshot)?;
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

    /// 拆分行映射门槛：业务类型须映射到 4102、优惠政策须映射到 4089，二者均须可经 Bridge 补写。
    pub(super) fn require_split_gift_mappings(&self, snapshot: &Snapshot) -> Result<()> {
        if !snapshot_has_split_gift(snapshot) {
            return Ok(());
        }
        if !self.bridges_business_type() {
            return Err(Error::bad(&format!(
                "拆分搭赠订单需要在智邦合同明细中写入各自的业务类型，但明细业务类型未映射到 {BUSINESS_TYPE_DBNAME}（4102）；请配置 detail_fields.business_type 后重试"
            )));
        }
        if self.detail_fields.discount_policy.as_deref() != Some(DISCOUNT_POLICY_DBNAME) {
            return Err(Error::bad(&format!(
                "拆分搭赠订单需要在智邦合同明细中写入优惠政策，但明细优惠政策未映射到 {DISCOUNT_POLICY_DBNAME}（4089）；请配置 detail_fields.discount_policy 后重试"
            )));
        }
        Ok(())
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
                        if expected.as_str().is_some_and(|value| {
                            if field == "Remark" {
                                value.is_empty()
                            } else {
                                value.trim().is_empty()
                            }
                        }) {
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
        // 详情单位键优先用配置（升级后默认 UnitName）：`line_signatures` 与优惠核对
        // 必须共用同一个键与同一套回退口径，避免一处按单位名称、另一处按 Unit 的
        // 单位 ID 比较，或对自定义键缺失/空白各目回退别名。
        let detail_unit = self.detail_unit_key();
        let expected = line_signatures(
            &sent["contractList"],
            [
                "ProductCode",
                "ProductType",
                "Num",
                "Price",
                "InvoiceTypeName",
            ],
            UnitKey::Sent,
        );
        let actual = line_signatures(
            &saved["contractlist"],
            ["Order1", "Type1", "num1", &self.detail_price, "InvoiceType"],
            UnitKey::Detail(detail_unit),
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
        let expected = discount_signatures(&sent["contractList"], "Concessions", UnitKey::Sent);
        if let Some(field) = self.detail_discount.as_deref()
            && expected
                .as_ref()
                .is_none_or(|lines| lines.iter().any(|line| line.3 != 0))
        {
            let expected =
                expected.ok_or_else(|| Error::conflict("合同预览中的优惠明细无法核对"))?;
            let actual =
                discount_signatures(&saved["contractlist"], field, UnitKey::Detail(detail_unit))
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

fn value_push(
    values: &mut std::collections::BTreeMap<String, String>,
    label: &str,
    value: Option<String>,
) {
    if let Some(value) = value.filter(|value| !value.is_empty()) {
        values.insert(label.to_owned(), value);
    }
}

/// 原生字段规范化文本：数字按数值比较（2 与 "2.00000000" 同值），
/// 其余取去空白字符串；布尔转小写文本。供碰撞桶指纹与未知字段比较共用。
fn norm_native_value(value: &Value) -> String {
    if let Some(number) = value.as_f64() {
        return norm_decimal_text(number);
    }
    if let Some(text) = value.as_str() {
        let trimmed = text.trim();
        if let Ok(number) = trimmed.parse::<f64>() {
            return norm_decimal_text(number);
        }
        return trimmed.to_owned();
    }
    if let Some(flag) = value.as_bool() {
        return if flag {
            "true".to_owned()
        } else {
            "false".to_owned()
        };
    }
    String::new()
}

fn norm_decimal_text(number: f64) -> String {
    if !number.is_finite() {
        return String::new();
    }
    if number.fract() == 0.0 && number.abs() < 9007199254740992.0f64 {
        return format!("{}", number as i64);
    }
    let text = format!("{number:.10}");
    text.trim_end_matches('0').trim_end_matches('.').to_owned()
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

/// 详情列残值判定（稀疏列重放保护专用）：只有 null、空串或纯空白字符串视为
/// 「未填写」；数字 `0`（含 `"0"`/`"0.00"` 等可解析为零的文本之外的数字型零）
/// 与布尔都是已有非空值，重放不能静默覆盖。写值零与未填写有业务区别。
fn is_detail_residual_value(value: &Value) -> bool {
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

/// 合同详情明细里单位名称的默认键：智邦升级后 `Unit` 是单位 ID（如 `358`），
/// 单位名称只在 `UnitName`；旧实例可能仍把单位名称放在 `Unit`。
const DEFAULT_DETAIL_UNIT_KEY: &str = "UnitName";
/// `contract/add` 报文里单位名称的固定键：发送侧只写、也只读这个键。
const SENT_DETAIL_UNIT_KEY: &str = "productUnitName";

/// 明细单位的读取口径：发送报文与详情回读语义不同，不能共用一条回退链。
#[derive(Clone, Copy)]
enum UnitKey<'a> {
    /// `contract/add` 报文：单位名称固定写在 [`SENT_DETAIL_UNIT_KEY`]。
    Sent,
    /// `contract/detail` 回读：默认 `UnitName`（仅缺失/非字符串时回退旧实例的
    /// `Unit` 文本）；显式自定义列只读该键。
    Detail(&'a str),
}

/// 读取明细行的单位名称，首尾空白统一 `trim`（与签名核对、行配对共用）。
///
/// 显式配置的自定义 `detail_unit`（非空且非默认 `UnitName`）只读该键：缺失、`null`、
/// 非字符串（数字/布尔/对象/数组）、空串或纯空白一律返回 `None`，由调用方保持
/// 严格核对的 409 门禁。**禁止**回退到 `UnitName` / `productUnitName` / `Unit`——
/// 别名恰好等于发送单位时，回退会把父提交的拒绝关联放宽成通过。
///
/// 默认映射（未配置或配置为 `UnitName`）：`UnitName` 已存在且为字符串时只读它，
/// 空串/纯空白返回 `None` 保持 409，不回退 `Unit`（与基线门禁一致）；仅当
/// `UnitName` 缺失或非字符串（`null`/数字等）才回退旧实例的 `Unit` 文本。
fn unit_text<'a>(line: &'a Value, key: UnitKey<'_>) -> Option<&'a str> {
    match key {
        UnitKey::Sent => clean_text(&line[SENT_DETAIL_UNIT_KEY]).filter(|text| !text.is_empty()),
        UnitKey::Detail(unit_key) => {
            let unit_key = unit_key.trim();
            if !unit_key.is_empty() && unit_key != DEFAULT_DETAIL_UNIT_KEY {
                return clean_text(&line[unit_key]).filter(|text| !text.is_empty());
            }
            // 默认/遗留详情映射：`UnitName` 已存在且为字符串时只读它（空串/纯空白
            // 返回 None，不回退 `Unit`，保持 409 门禁）；仅缺失或非字符串时才回退
            // 旧实例只有 `Unit` 文本的读法（与基线 `and_then(Value::as_str)` 一致）。
            match line.get(DEFAULT_DETAIL_UNIT_KEY) {
                Some(Value::String(text)) => {
                    let text = text.trim();
                    (!text.is_empty()).then_some(text)
                }
                _ => clean_text(&line["Unit"]).filter(|text| !text.is_empty()),
            }
        }
    }
}

fn line_signature<'a>(
    line: &'a Value,
    [code, model, qty, price, invoice_type]: [&str; 5],
    unit: UnitKey<'_>,
) -> Option<ContractLineSignature<'a>> {
    Some((
        clean_text(&line[code])?,
        unit_text(line, unit)?,
        clean_text(&line[model])
            .or_else(|| clean_text(&line["ProductType"]))
            .unwrap_or_default(),
        catalog::whole_quantity(&line[qty])?,
        catalog::hundredths(&line[price])?,
        clean_text(&line[invoice_type]).or_else(|| clean_text(&line["InvoiceTypeName"]))?,
        clean_text(&line["Intro"]).unwrap_or_default(),
    ))
}

fn line_signatures<'a>(
    rows: &'a Value,
    keys: [&str; 5],
    unit: UnitKey<'_>,
) -> Option<Vec<ContractLineSignature<'a>>> {
    let mut lines = rows
        .as_array()?
        .iter()
        .map(|line| line_signature(line, keys, unit))
        .collect::<Option<Vec<_>>>()?;
    lines.sort_unstable();
    Some(lines)
}

fn discount_signatures<'a>(
    rows: &'a Value,
    discount_key: &str,
    unit: UnitKey<'_>,
) -> Option<Vec<(&'a str, &'a str, i64, i64)>> {
    let mut lines = rows
        .as_array()?
        .iter()
        .map(|line| {
            Some((
                clean_text(&line["ProductCode"]).or_else(|| clean_text(&line["Order1"]))?,
                unit_text(line, unit)?,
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
    let saved_payload: Option<String> =
        sqlx::query_scalar("SELECT submitted_payload FROM contract_exports WHERE order_id=?")
            .bind(&id)
            .fetch_optional(&state.db)
            .await?
            .flatten();
    let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
    if snapshot
        .lines
        .iter()
        .any(|line| line.base_quantity.is_some() && !line.purchase_main_quantity)
    {
        return Err(Error::conflict(
            "旧订单按基本单位计算，已暂停提交，请核对原单及智邦合同明细 4637",
        ));
    }
    let quantity_warning = settings.base_quantity_warning(&snapshot)?;
    let check_quantity = settings.writes_base_quantity() && quantity_warning.is_none();
    let payload = if let Some(saved) = &saved_payload {
        serde_json::from_str(saved)?
    } else {
        snapshot.validate_frozen_contract_remark()?;
        catalog.require_contract_freight_mapping(snapshot.freight_cents)?;
        catalog.require_contract_freight_mode_mapping(snapshot.freight_mode.as_deref())?;
        settings.validate_order_mappings(&snapshot)?;
        let (mut payload, _, _) = contract_payload(catalog, &order, &snapshot);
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
        let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
        let current = read_order(&mut tx, &id, &identity).await?;
        check_submission_state(&current, revision)?;
        sqlx::query("INSERT OR IGNORE INTO contract_exports(order_id,external_number) VALUES(?,?)")
            .bind(&id)
            .bind(&order.number)
            .execute(&mut *tx)
            .await?;
        let claimed = sqlx::query(
            "UPDATE contract_exports SET submitted_payload=? WHERE order_id=?
             AND submitted_payload IS NULL AND zhibang_number IS NULL",
        )
        .bind(serde_json::to_string(&payload)?)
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
            sqlx::query("UPDATE contract_exports SET submitted_payload=NULL WHERE order_id=? AND zhibang_number IS NULL AND submitted_payload=?")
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
    let detail = catalog.contract_detail(token, &remote_id).await?;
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
    detail_warnings.extend(quantity_warning);
    detail_warnings.extend(settings.unmapped_detail_warnings(&snapshot, policy_keys));
    // 明细自定义列（业务类型、返利/运费、运费支付方式）：OpenAPI 静默忽略，
    // 需经 Bridge 按页面列名补写后再回读核对。配对失败（409）时整单零 Bridge 写入，
    // 已存 submitted_payload 保留原查回入口，后续重试不再重复 add。
    let split_order = snapshot_has_split_gift(&snapshot);
    let detail_rows = settings.detail_row_updates(&detail, &payload, &snapshot)?;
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
                if check_quantity && skipped.iter().any(|note| base_quantity::skipped(note)) {
                    return Err(base_quantity::unconfirmed("被 Bridge 跳过"));
                }
                if !skipped.is_empty() {
                    detail_warnings.push(format!(
                        "智邦合同明细列有跳过项（{}）；请核对配置的明细列名",
                        skipped.join("；")
                    ));
                }
                // 补写成功但详情回读请求失败时，4637 或拆分搭赠订单返回 409 和原单号核查指引。
                // 其余订单原样传播详情错误，保留提交待核对状态。
                let refreshed = match catalog.contract_detail(token, &remote_id).await {
                    Ok(refreshed) => refreshed,
                    Err(error) => {
                        if check_quantity {
                            return Err(base_quantity::unconfirmed(&format!(
                                "回读失败（{}）",
                                error.1
                            )));
                        }
                        if !split_order {
                            return Err(error);
                        }
                        super::audit::contract(&order.number, "detail_split", "re_read_failed");
                        return Err(Error::conflict(&format!(
                            "拆分搭赠行已提交但回读合同详情失败（{}）；暂不自动关联，请按原订单号在智邦核查合同明细后再重试",
                            error.1
                        )));
                    }
                };
                // 补写后的详情一次性构建唯一正整数行 ID 索引：重复/无效 ID 或拆分
                // 目标丢失都不能靠「取第一个同 ID 行」蒙混过关（否则错误副本的
                // 4102/4089 会被正确副本掩盖后自动关联），直接返回可读 409 并保留
                // submitted 状态与原查回入口。拆分 4102/4089 回读与一般 Bridge
                // 回读共用同一索引。
                let saved_rows = settings.detail_rows_by_id(&refreshed)?;
                if check_quantity {
                    settings.verify_quantity_rows(&detail_rows, &detail, &saved_rows)?;
                }
                let find_saved = |row_id: i64| saved_rows.get(&row_id);
                if split_order {
                    let mut split_problem: Option<String> = None;
                    for row in &detail_rows {
                        let line = &snapshot.lines[row.line_index];
                        if !is_split_gift_line(line) {
                            continue;
                        }
                        let Some(saved_row) = find_saved(row.row_id) else {
                            split_problem =
                                Some(format!("拆分搭赠行 {} 在智邦合同详情中丢失", row.row_id));
                            break;
                        };
                        let actual_type =
                            clean_text(&saved_row[BUSINESS_TYPE_DBNAME]).map(str::trim);
                        if actual_type != Some(row.business_type.as_str()) {
                            split_problem = Some(format!(
                                "拆分搭赠行 {} 业务类型回读不一致（应为「{}」，实际「{}」）",
                                row.row_id,
                                row.business_type,
                                actual_type.unwrap_or_default()
                            ));
                            break;
                        }
                        let expected_policy = row
                            .fields
                            .get(DISCOUNT_POLICY_DBNAME)
                            .map(|value| value.trim())
                            .filter(|value| !value.is_empty());
                        let actual_policy =
                            clean_text(&saved_row[DISCOUNT_POLICY_DBNAME]).map(str::trim);
                        if expected_policy.is_some() && actual_policy != expected_policy {
                            split_problem = Some(format!(
                                "拆分搭赠行 {} 优惠政策（4089）回读不一致（应为「{}」，实际「{}」）",
                                row.row_id,
                                expected_policy.unwrap_or_default(),
                                actual_policy.unwrap_or_default()
                            ));
                            break;
                        }
                    }
                    if let Some(problem) = split_problem {
                        super::audit::contract(&order.number, "detail_split", "mismatch");
                        return Err(Error::conflict(&format!(
                            "{problem}，暂不自动关联；请按原订单号在智邦核查合同明细后再重试"
                        )));
                    }
                }
                let mismatched: Vec<String> = detail_rows
                    .iter()
                    .filter(|row| {
                        let wanted = &row.business_type;
                        let saved = find_saved(row.row_id)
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
                advisory = settings.advisory_conflicts(&refreshed, &payload);
                advisory.retain(|(_, _, field)| *field != BUSINESS_TYPE_DBNAME);
                advisory.extend(settings.bridged_detail_conflicts(&saved_rows, &detail_rows));
            }
            Err(error) => {
                super::audit::contract(&order.number, "detail_business_type", "failed");
                if check_quantity {
                    return Err(base_quantity::unconfirmed(&format!(
                        "补写失败（{}）",
                        error.1
                    )));
                }
                if split_order {
                    return Err(Error::conflict(&format!(
                        "智邦合同明细自定义列写入失败：{}；拆分搭赠行无法确认，暂不自动关联，请按原订单号在智邦核查合同明细后再重试",
                        error.1
                    )));
                }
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
mod split_pairing_tests {
    use crate::contract_write::{
        BUSINESS_TYPE_DBNAME, DISCOUNT_POLICY_DBNAME, DetailRowWrite, Settings, Snapshot, Value,
    };
    use crate::{Error, Result};
    use serde_json::json;

    fn conflict_of<T>(result: Result<T>) -> Error {
        match result {
            Ok(_) => panic!("应拒绝并返回 409"),
            Err(error) => error,
        }
    }

    fn settings() -> Settings {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({
            "points": "Points",
            "business_type": BUSINESS_TYPE_DBNAME,
            "warehouse": "Warehouse",
            "freight_unit": "sysIcusIInheritIdIidI4090",
            "freight_total": "sysIcusIInheritIdIidI4091",
            "rebate_unit": "sysIcusIInheritIdIidI4092",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "discount_policy": DISCOUNT_POLICY_DBNAME,
            "freight_pay_mode": "sysIcusIInheritIdIidI4088",
            "logistics_company": "sysIcusIInheritIdIidI4023"
        });
        Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap()
    }

    fn snapshot() -> Snapshot {
        let sale = json!({
            "product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
            "quantity": 10, "price_cents": 120000, "gift": false, "freight_cents": 1000
        });
        let gift0 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "赠送",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 300
        });
        let gift1 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "促销",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 300
        });
        serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "freight_mode": "客户承担公司代付", "rebate_bps": 0, "total_cents": 1200000,
            "header": {"invoice_type": "不开票", "invoice_tax_rate": 0},
            "lines": [sale, gift0, gift1]
        }))
        .unwrap()
    }

    fn sent_rows() -> Vec<Value> {
        vec![
            json!({"ProductCode": "SKU-A", "productUnitName": "箱", "Num": 10,
                "Price": 1200.0, "Intro": "", "ProductName": "销售商品",
                "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1}),
            json!({"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1,
                "Price": 0.0, "Intro": "搭赠｜买10送2", "ProductName": "赠品商品",
                "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1}),
            json!({"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1,
                "Price": 0.0, "Intro": "搭赠｜买10送2", "ProductName": "赠品商品",
                "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1}),
        ]
    }

    fn detail_reversed(unit_id: i64) -> Value {
        json!({"contractlist": [
            {"Id": 66, "Order1": "SKU-B", "Unit": unit_id.to_string(), "UnitName": "盒",
             "num1": "1.000000000000", "priceAfterTax": "0.000000000000",
             "Title": "赠品商品", "InvoiceType": "不开票",
             "concessions": "0.000000000000", "taxRate": "0.000000000000", "isTax": 1,
             "Intro": "搭赠｜买10送2", BUSINESS_TYPE_DBNAME: "促销",
             DISCOUNT_POLICY_DBNAME: "买10送2"},
            {"Id": 65, "Order1": "SKU-B", "Unit": unit_id.to_string(), "UnitName": "盒",
             "num1": "1.000000000000", "priceAfterTax": "0.000000000000",
             "Title": "赠品商品", "InvoiceType": "不开票",
             "concessions": "0.000000000000", "taxRate": "0.000000000000", "isTax": 1,
             "Intro": "搭赠｜买10送2", BUSINESS_TYPE_DBNAME: "赠送",
             DISCOUNT_POLICY_DBNAME: "买10送2"},
            {"Id": 64, "Order1": "SKU-A", "Unit": unit_id.to_string(), "UnitName": "箱",
             "num1": "10.000000000000", "priceAfterTax": "1200.000000000000",
             "Title": "销售商品", "InvoiceType": "不开票",
             "concessions": "0.000000000000", "taxRate": "0.000000000000", "isTax": 1,
             "Intro": "", BUSINESS_TYPE_DBNAME: "", DISCOUNT_POLICY_DBNAME: ""}
        ]})
    }

    fn assert_rows(rows: &[DetailRowWrite]) {
        assert_eq!(rows.len(), 3);
        // 按 add 发送下标排序：销售行、拆分段 0、拆分段 1。
        assert_eq!(rows[0].row_id, 64);
        assert_eq!(rows[0].business_type, "正常");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4090"], "1.00");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4091"], "10.00");
        assert_eq!(
            rows[0].fields["sysIcusIInheritIdIidI4088"],
            "客户承担公司代付"
        );
        assert_eq!(rows[1].row_id, 65);
        assert_eq!(rows[1].business_type, "赠送");
        assert_eq!(rows[1].line_index, 1);
        assert_eq!(rows[1].fields[DISCOUNT_POLICY_DBNAME], "买10送2");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4090"], "3.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4091"], "3.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4092"], "0.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4093"], "0.00");
        assert_eq!(rows[2].row_id, 66);
        assert_eq!(rows[2].business_type, "促销");
        assert_eq!(rows[2].line_index, 2);
        assert_eq!(rows[2].fields[DISCOUNT_POLICY_DBNAME], "买10送2");
    }

    /// 换序 + UnitName/数字 Unit：详情整体反序返回时仍按同子组升序 1 对 1 配对，
    /// 每个预期 ID 拿到整组值（4102/4089/4090–4093/4088）。
    #[test]
    fn split_rows_pair_stably_when_detail_rows_are_reversed() {
        let settings = settings();
        let snapshot = snapshot();
        let sent = json!({"contractList": sent_rows()});
        let rows = settings
            .detail_row_updates(&detail_reversed(358), &sent, &snapshot)
            .unwrap();
        assert_rows(&rows);
        // 旧实例 Unit=单位名 的详情同样配对成功。
        let rows = settings
            .detail_row_updates(&detail_reversed(0), &sent, &snapshot)
            .unwrap();
        assert_rows(&rows);
        // 重复提交（重放）：同一份报文、同一详情（已写部分 4102 且顺序又变）配对结果一致。
        let rows_again = settings
            .detail_row_updates(&detail_reversed(358), &sent, &snapshot)
            .unwrap();
        assert_eq!(
            rows_again
                .iter()
                .map(|row| (row.row_id, row.business_type.clone()))
                .collect::<Vec<_>>(),
            rows.iter()
                .map(|row| (row.row_id, row.business_type.clone()))
                .collect::<Vec<_>>()
        );
    }

    /// 真正克隆（同五元组同原生字段）各拿一套整组值；仅备注不同时分到不同桶各自配对；
    /// 同五元组但仓库不同时按原生字段子组归位，不串行。
    #[test]
    fn clone_and_native_subgroups_pair_one_to_one() {
        let settings = settings();
        let sale0 = json!({
            "product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
            "quantity": 5, "price_cents": 120000, "gift": false, "freight_cents": 0,
            "warehouse": "一号仓"
        });
        let sale1 = json!({
            "product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
            "quantity": 5, "price_cents": 120000, "gift": false, "freight_cents": 0,
            "warehouse": "二号仓"
        });
        let snapshot: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 1200000,
            "lines": [sale0, sale1]
        }))
        .unwrap();
        let sent = json!({"contractList": [
            {"ProductCode": "SKU-A", "productUnitName": "箱", "Num": 5, "Price": 1200.0,
             "Intro": "", "Warehouse": "一号仓"},
            {"ProductCode": "SKU-A", "productUnitName": "箱", "Num": 5, "Price": 1200.0,
             "Intro": "", "Warehouse": "二号仓"}
        ]});
        let detail = json!({"contractlist": [
            {"Id": 71, "Order1": "SKU-A", "UnitName": "箱", "num1": "5.000000000000",
             "priceAfterTax": "1200.000000000000", "Intro": "", "Warehouse": "二号仓"},
            {"Id": 70, "Order1": "SKU-A", "UnitName": "箱", "num1": "5.000000000000",
             "priceAfterTax": "1200.000000000000", "Intro": "", "Warehouse": "一号仓"}
        ]});
        let rows = settings
            .detail_row_updates(&detail, &sent, &snapshot)
            .unwrap();
        assert_eq!(rows.len(), 2);
        assert_eq!(rows[0].row_id, 70, "一号仓行应配到一号仓详情");
        assert_eq!(rows[0].line_index, 0);
        assert_eq!(rows[1].row_id, 71);
        assert_eq!(rows[1].line_index, 1);
    }

    /// 二轮复审 P1：两条同 SKU/单位/数量/单价/备注但仓库不同（一号仓/二号仓、
    /// 手填运费不同）的正价行与两条拆分赠品同单，补写前倒序详情在
    /// `isTax="是"` 或省略全零 `concessions` 等价写法下仍按仓库归组配对
    /// 返回 200；仓库丢失时仍 409 零补写。
    #[test]
    fn warehouse_buckets_pair_with_equivalent_detail_serializations() {
        let settings = settings();
        let sale0 = json!({
            "product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
            "quantity": 5, "price_cents": 120000, "gift": false, "freight_cents": 100,
            "warehouse": "一号仓"
        });
        let sale1 = json!({
            "product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
            "quantity": 5, "price_cents": 120000, "gift": false, "freight_cents": 200,
            "warehouse": "二号仓"
        });
        let gift0 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "赠送",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 300
        });
        let gift1 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "促销",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 300
        });
        let snapshot: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "freight_mode": "客户承担公司代付", "rebate_bps": 0, "total_cents": 1200000,
            "header": {"invoice_type": "不开票", "invoice_tax_rate": 0},
            "lines": [sale0, sale1, gift0, gift1]
        }))
        .unwrap();
        let sale_sent = |warehouse: &str| {
            json!({"ProductCode": "SKU-A", "productUnitName": "箱", "Num": 5,
                "Price": 1200.0, "Intro": "", "ProductName": "销售商品",
                "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1,
                "Warehouse": warehouse})
        };
        let gift_sent = json!({"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1,
            "Price": 0.0, "Intro": "搭赠｜买10送2", "ProductName": "赠品商品",
            "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1});
        let sent = json!({"contractList": [
            sale_sent("一号仓"), sale_sent("二号仓"), gift_sent.clone(), gift_sent
        ]});
        // 详情倒序（补写前回读），isTax 用中文别名 "是"，赠品行省略全零 concessions。
        let sale_detail = |id: i64, warehouse: &str| {
            json!({"Id": id, "Order1": "SKU-A", "UnitName": "箱", "num1": "5.000000000000",
                "priceAfterTax": "1200.000000000000", "Title": "销售商品",
                "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是",
                "Intro": "", "Warehouse": warehouse})
        };
        let gift_detail = |id: i64, business_type: &str| {
            json!({"Id": id, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
                "priceAfterTax": "0.000000000000", "Title": "赠品商品",
                "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是",
                "Intro": "搭赠｜买10送2", BUSINESS_TYPE_DBNAME: business_type,
                DISCOUNT_POLICY_DBNAME: "买10送2"})
        };
        let detail = json!({"contractlist": [
            gift_detail(74, "促销"), gift_detail(73, "赠送"),
            sale_detail(72, "二号仓"), sale_detail(71, "一号仓")
        ]});
        let rows = settings
            .detail_row_updates(&detail, &sent, &snapshot)
            .expect("仓库唯一分组在详情等价写法下不应 409");
        let pairs = rows
            .iter()
            .map(|row| (row.row_id, row.line_index))
            .collect::<Vec<_>>();
        assert_eq!(pairs.len(), 4, "{pairs:?}");
        assert_eq!(rows[0].row_id, 71, "一号仓行按仓库归组配到 ID 71");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4091"], "1.00");
        assert_eq!(rows[1].row_id, 72, "二号仓行按仓库归组配到 ID 72");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4091"], "2.00");
        assert_eq!(rows[2].row_id, 73);
        assert_eq!(rows[2].business_type, "赠送");
        assert_eq!(rows[3].row_id, 74);
        assert_eq!(rows[3].business_type, "促销");

        // 仓库丢失：详情无法区分两条正价行 → 409 零补写。
        let warehouse_lost = json!({"contractlist": [
            gift_detail(74, "促销"), gift_detail(73, "赠送"),
            {"Id": 72, "Order1": "SKU-A", "UnitName": "箱", "num1": "5.000000000000",
             "priceAfterTax": "1200.000000000000", "Title": "销售商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是", "Intro": ""},
            {"Id": 71, "Order1": "SKU-A", "UnitName": "箱", "num1": "5.000000000000",
             "priceAfterTax": "1200.000000000000", "Title": "销售商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是", "Intro": ""}
        ]});
        let error = conflict_of(settings.detail_row_updates(&warehouse_lost, &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
    }

    /// 三轮复核 P1：一有仓库、一空仓库（同 SKU/单位/数量/原价/备注、不同单件运费）
    /// 与拆分赠品同单时，两种提交顺序都按 row_id 精确配对；详情仓库全部丢失
    /// （无法区分）仍 409。发送桶包含省略仓库的子组时不得只参照首行判缺键。
    #[test]
    fn warehouse_set_and_unset_rows_pair_in_both_input_orders() {
        let settings = settings();
        let with_warehouse = json!({
            "product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
            "quantity": 1, "price_cents": 120000, "gift": false, "freight_cents": 100,
            "warehouse": "一号仓"
        });
        let without_warehouse = json!({
            "product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
            "quantity": 1, "price_cents": 120000, "gift": false, "freight_cents": 200,
            "warehouse": ""
        });
        let gift0 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "赠送",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 300
        });
        let gift1 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "促销",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 300
        });
        let make_snapshot = |lines: Vec<Value>| -> Snapshot {
            serde_json::from_value(json!({
                "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
                "freight_mode": "客户承担公司代付", "rebate_bps": 0, "total_cents": 240000,
                "header": {"invoice_type": "不开票", "invoice_tax_rate": 0},
                "lines": lines
            }))
            .unwrap()
        };
        let sale_with = json!({"ProductCode": "SKU-A", "productUnitName": "箱", "Num": 1,
            "Price": 1200.0, "Intro": "", "ProductName": "销售商品",
            "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1,
            "Warehouse": "一号仓"});
        let sale_without = json!({"ProductCode": "SKU-A", "productUnitName": "箱", "Num": 1,
            "Price": 1200.0, "Intro": "", "ProductName": "销售商品",
            "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1});
        let gift_sent = json!({"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1,
            "Price": 0.0, "Intro": "搭赠｜买10送2", "ProductName": "赠品商品",
            "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1});
        // 详情含一仓一行（ID 81）、缺仓库一行（ID 82），顺序颠倒给出。
        let detail = json!({"contractlist": [
            {"Id": 82, "Order1": "SKU-A", "UnitName": "箱", "num1": "1.000000000000",
             "priceAfterTax": "1200.000000000000", "Title": "销售商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是", "Intro": ""},
            {"Id": 81, "Order1": "SKU-A", "UnitName": "箱", "num1": "1.000000000000",
             "priceAfterTax": "1200.000000000000", "Title": "销售商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是",
             "Intro": "", "Warehouse": "一号仓"},
            {"Id": 84, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是",
             "Intro": "搭赠｜买10送2", BUSINESS_TYPE_DBNAME: "促销",
             DISCOUNT_POLICY_DBNAME: "买10送2"},
            {"Id": 83, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是",
             "Intro": "搭赠｜买10送2", BUSINESS_TYPE_DBNAME: "赠送",
             DISCOUNT_POLICY_DBNAME: "买10送2"}
        ]});
        fn assert_order(rows: &[DetailRowWrite], with_first: bool, label: &str) {
            assert_eq!(rows.len(), 4, "{label}");
            // rows 按发送下标排序：前两行是两条正价行（顺序随提交顺序）。
            let (first, second) = if with_first {
                (&rows[0], &rows[1])
            } else {
                (&rows[1], &rows[0])
            };
            // first = 有仓库行（运费 1.00，详情 ID 81）；second = 空仓库行（2.00，ID 82）。
            assert_eq!(first.row_id, 81, "{label} 有仓行应配到一号仓详情");
            assert_eq!(first.fields["sysIcusIInheritIdIidI4090"], "1.00", "{label}");
            assert_eq!(first.fields["sysIcusIInheritIdIidI4091"], "1.00", "{label}");
            assert_eq!(second.row_id, 82, "{label} 空仓行应配到缺仓库详情");
            assert_eq!(
                second.fields["sysIcusIInheritIdIidI4090"], "2.00",
                "{label}"
            );
            assert_eq!(
                second.fields["sysIcusIInheritIdIidI4091"], "2.00",
                "{label}"
            );
            assert_eq!(rows[2].row_id, 83, "{label}");
            assert_eq!(rows[2].business_type, "赠送", "{label}");
            assert_eq!(rows[3].row_id, 84, "{label}");
            assert_eq!(rows[3].business_type, "促销", "{label}");
        }
        // 有仓在前。
        let snapshot = make_snapshot(vec![
            with_warehouse.clone(),
            without_warehouse.clone(),
            gift0.clone(),
            gift1.clone(),
        ]);
        let sent = json!({"contractList": [
            sale_with.clone(), sale_without.clone(), gift_sent.clone(), gift_sent.clone()
        ]});
        let rows = settings
            .detail_row_updates(&detail, &sent, &snapshot)
            .expect("有仓在前不得 409");
        assert_order(&rows, true, "有仓在前");
        // 空仓在前。
        let snapshot = make_snapshot(vec![
            without_warehouse,
            with_warehouse,
            gift0.clone(),
            gift1.clone(),
        ]);
        let sent = json!({"contractList": [
            sale_without, sale_with, gift_sent.clone(), gift_sent
        ]});
        let rows = settings
            .detail_row_updates(&detail, &sent, &snapshot)
            .expect("空仓在前不得 409");
        assert_order(&rows, false, "空仓在前");
        // 负例：详情仓库全部丢失 → 无法区分 → 409（detail_row_updates 无计划行返回）。
        let warehouse_lost = json!({"contractlist": [
            {"Id": 82, "Order1": "SKU-A", "UnitName": "箱", "num1": "1.000000000000",
             "priceAfterTax": "1200.000000000000", "Title": "销售商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是", "Intro": ""},
            {"Id": 81, "Order1": "SKU-A", "UnitName": "箱", "num1": "1.000000000000",
             "priceAfterTax": "1200.000000000000", "Title": "销售商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是", "Intro": ""},
            {"Id": 84, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是",
             "Intro": "搭赠｜买10送2", BUSINESS_TYPE_DBNAME: "促销",
             DISCOUNT_POLICY_DBNAME: "买10送2"},
            {"Id": 83, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品",
             "InvoiceType": "不开票", "taxRate": "0.000000000000", "isTax": "是",
             "Intro": "搭赠｜买10送2", BUSINESS_TYPE_DBNAME: "赠送",
             DISCOUNT_POLICY_DBNAME: "买10送2"}
        ]});
        let error = conflict_of(settings.detail_row_updates(&warehouse_lost, &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
    }

    /// 稀疏列残值：同子组内运费只写部分行、省略行 ID 已有非空 4090 → 409 拒绝重放。
    #[test]
    fn sparse_column_residual_is_rejected_with_conflict() {
        let settings = settings();
        let gift0 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "赠送",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 300
        });
        let gift1 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "促销",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 0
        });
        let snapshot: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 0,
            "lines": [gift0, gift1]
        }))
        .unwrap();
        let sent = json!({"contractList": [
            {"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买10送2"},
            {"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买10送2"}
        ]});
        let detail = json!({"contractlist": [
            {"Id": 65, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
            {"Id": 66, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2",
             "sysIcusIInheritIdIidI4090": "9.99"}
        ]});
        let error = conflict_of(settings.detail_row_updates(&detail, &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        assert!(error.1.contains("66"), "{}", error.1);
        assert!(error.1.contains("4090"), "{}", error.1);
    }

    /// 缺/重 ID、数量不符、备注异常：一律 409 且不产生任何计划行。
    #[test]
    fn broken_details_are_rejected_without_partial_plans() {
        let settings = settings();
        let snapshot = snapshot();
        let sent = json!({"contractList": sent_rows()});
        // 缺 ID。
        let missing_id = json!({"contractlist": [
            {"Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
            {"Id": 65, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
            {"Id": 64, "Order1": "SKU-A", "UnitName": "箱", "num1": "10.000000000000",
             "priceAfterTax": "1200.000000000000", "Intro": ""}
        ]});
        let error = conflict_of(settings.detail_row_updates(&missing_id, &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        // 重复 ID。
        let duplicate_id = json!({"contractlist": [
            {"Id": 65, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
            {"Id": 65, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
            {"Id": 64, "Order1": "SKU-A", "UnitName": "箱", "num1": "10.000000000000",
             "priceAfterTax": "1200.000000000000", "Intro": ""}
        ]});
        let error = conflict_of(settings.detail_row_updates(&duplicate_id, &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        // 数量不符（克隆行其一数量被改）。
        let quantity_mismatch = json!({"contractlist": [
            {"Id": 66, "Order1": "SKU-B", "UnitName": "盒", "num1": "2.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
            {"Id": 65, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
            {"Id": 64, "Order1": "SKU-A", "UnitName": "箱", "num1": "10.000000000000",
             "priceAfterTax": "1200.000000000000", "Intro": ""}
        ]});
        let error = conflict_of(settings.detail_row_updates(&quantity_mismatch, &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        // 备注异常（正价行备注被改成非提交值）。
        let note_anomaly = json!({"contractlist": [
            {"Id": 66, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
            {"Id": 65, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
            {"Id": 64, "Order1": "SKU-A", "UnitName": "箱", "num1": "10.000000000000",
             "priceAfterTax": "1200.000000000000", "Intro": "被人工改过的备注"}
        ]});
        let error = conflict_of(settings.detail_row_updates(&note_anomaly, &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
    }

    /// 拆分订单映射门槛：未配 4089 / 未配 4102 时 validate_order_mappings 400。
    #[test]
    fn split_order_requires_bridgable_4102_and_4089_before_first_add() {
        let snapshot = snapshot();
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({"business_type": BUSINESS_TYPE_DBNAME});
        let (no_policy, _) = Settings::configure_for_startup(Some(config.to_string())).unwrap();
        let no_policy = no_policy.unwrap();
        let error = no_policy
            .validate_order_mappings(&snapshot)
            .expect_err("拆分订单缺 4089 必须拒绝");
        assert_eq!(error.0, axum::http::StatusCode::BAD_REQUEST, "{}", error.1);
        assert!(error.1.contains("4089"), "{}", error.1);

        config["detail_fields"] = json!({"discount_policy": DISCOUNT_POLICY_DBNAME});
        let (no_type, _) = Settings::configure_for_startup(Some(config.to_string())).unwrap();
        let no_type = no_type.unwrap();
        let error = no_type
            .validate_order_mappings(&snapshot)
            .expect_err("拆分订单缺 4102 必须拒绝");
        assert_eq!(error.0, axum::http::StatusCode::BAD_REQUEST, "{}", error.1);
        assert!(error.1.contains("4102"), "{}", error.1);

        // 齐备时放行；无拆分行的普通订单不受门槛影响。
        assert!(settings().validate_order_mappings(&snapshot).is_ok());
        let plain: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 100,
            "header": {"invoice_type": "不开票", "invoice_tax_rate": 0},
            "lines": [{"product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
                "quantity": 1, "price_cents": 100, "gift": false}]
        }))
        .unwrap();
        assert!(no_policy.validate_order_mappings(&plain).is_ok());
    }

    /// 旧快照未拆分（business_type 为 None 的 rule_gift 行）不触发拆分门槛与拆分回读。
    #[test]
    fn legacy_rule_gift_lines_are_not_split_lines() {
        let legacy: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 0,
            "lines": [{"product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
                "quantity": 2, "price_cents": 0, "gift": true,
                "policy": "买10送2", "source_product_id": 1}]
        }))
        .unwrap();
        assert!(!crate::contract_write::snapshot_has_split_gift(&legacy));
    }

    /// P1-2 真克隆等价写法：详情含税标志用 "是"（发送侧 "1"）、零优惠省略，
    /// 真正克隆的拆分行按发送下标与 ID 升序整组配对，不再被详情端等价格式误拦。
    #[test]
    fn true_clones_accept_detail_equivalent_serializations() {
        let settings = settings();
        let snapshot = snapshot();
        let sent = json!({"contractList": sent_rows()});
        // 详情含税标志换成中文别名 "是"；两条克隆赠品行完全同五元组。
        let istax_alias = json!({"contractlist": [
            {"Id": 66, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品", "InvoiceType": "不开票",
             "taxRate": "0.000000000000", "isTax": "是", "Intro": "搭赠｜买10送2",
             BUSINESS_TYPE_DBNAME: "促销", DISCOUNT_POLICY_DBNAME: "买10送2"},
            {"Id": 65, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品", "InvoiceType": "不开票",
             "taxRate": "0.000000000000", "isTax": "是", "Intro": "搭赠｜买10送2",
             BUSINESS_TYPE_DBNAME: "赠送", DISCOUNT_POLICY_DBNAME: "买10送2"},
            {"Id": 64, "Order1": "SKU-A", "UnitName": "箱", "num1": "10.000000000000",
             "priceAfterTax": "1200.000000000000", "Title": "销售商品", "InvoiceType": "不开票",
             "taxRate": "0.000000000000", "isTax": 1, "Intro": "",
             BUSINESS_TYPE_DBNAME: "", DISCOUNT_POLICY_DBNAME: ""}
        ]});
        let rows = settings
            .detail_row_updates(&istax_alias, &sent, &snapshot)
            .expect("克隆行 isTax=\"是\" 是详情端等价写法，不应 409");
        assert_rows(&rows);

        // 零优惠省略：详情对 0 元赠品行不投影 concessions 列。
        let without_zero = json!({"contractlist": [
            {"Id": 66, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品", "InvoiceType": "不开票",
             "taxRate": "0.000000000000", "isTax": 1, "Intro": "搭赠｜买10送2",
             BUSINESS_TYPE_DBNAME: "促销", DISCOUNT_POLICY_DBNAME: "买10送2"},
            {"Id": 65, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品", "InvoiceType": "不开票",
             "taxRate": "0.000000000000", "isTax": 1, "Intro": "搭赠｜买10送2",
             BUSINESS_TYPE_DBNAME: "赠送", DISCOUNT_POLICY_DBNAME: "买10送2"},
            {"Id": 64, "Order1": "SKU-A", "UnitName": "箱", "num1": "10.000000000000",
             "priceAfterTax": "1200.000000000000", "Title": "销售商品", "InvoiceType": "不开票",
             "taxRate": "0.000000000000", "isTax": 1, "Intro": "",
             BUSINESS_TYPE_DBNAME: "", DISCOUNT_POLICY_DBNAME: ""}
        ]});
        let rows = settings
            .detail_row_updates(&without_zero, &sent, &snapshot)
            .expect("克隆行省略零优惠是详情端等价写法，不应 409");
        assert_rows(&rows);

        // 非克隆碰撞（发送侧原生字段确有差异）仍须分子组：一行有仓库另一行没有。
        let differing_sent = json!({"contractList": [
            sent_rows()[0].clone(),
            {"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1,
             "Price": 0.0, "Intro": "搭赠｜买10送2", "ProductName": "赠品商品",
             "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1,
             "Warehouse": "一号仓"},
            sent_rows()[2].clone(),
        ]});
        // 发送侧有一行带仓库，详情三行都无法提供可区分归组的原生字段 → 409。
        let error =
            conflict_of(settings.detail_row_updates(&istax_alias, &differing_sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
    }

    /// P1-3 补写后详情回读的唯一正整数 ID 索引：重复 ID、非正整数 ID、缺 ID、
    /// 详情不可读都 409，且取行按 ID 唯一（不取首个同 ID 行）。
    #[test]
    fn detail_rows_by_id_rejects_duplicate_and_invalid_ids() {
        let settings = settings();
        // 正常详情：唯一正整数 ID 建立索引。
        let ok = json!({"contractlist": [
            {"Id": 64, "Order1": "SKU-A"}, {"id": "65", "Order1": "SKU-B"}
        ]});
        let index = settings.detail_rows_by_id(&ok).unwrap();
        assert_eq!(index.len(), 2);
        assert!(index.contains_key(&64) && index.contains_key(&65));
        // 重复 ID → 409。
        let duplicate = json!({"contractlist": [
            {"Id": 64, "Order1": "SKU-A"}, {"Id": 64, "Order1": "SKU-B"}
        ]});
        let error = conflict_of(settings.detail_rows_by_id(&duplicate));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        assert!(error.1.contains("重复"), "{}", error.1);
        // 非正整数 ID（0/负数/缺失/非数字）→ 409。
        for bad in [
            json!({"contractlist": [{"Id": 0, "Order1": "A"}]}),
            json!({"contractlist": [{"Id": -1, "Order1": "A"}]}),
            json!({"contractlist": [{"Order1": "A"}]}),
            json!({"contractlist": [{"Id": "not-a-number", "Order1": "A"}]}),
        ] {
            let error = conflict_of(settings.detail_rows_by_id(&bad));
            assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        }
        // contractlist 缺失/不是数组 → 409。
        for bad in [json!({}), json!({"contractlist": "not-array"})] {
            let error = conflict_of(settings.detail_rows_by_id(&bad));
            assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        }
    }

    /// P1-1 显式自定义 detail_unit 只读该键：缺失/null/数字/布尔/空串/纯空白一律
    /// 409 零补写，绝不回退别名；默认 UnitName 空白不回退 Unit，缺失/非字符串才回退。
    #[test]
    fn detail_unit_explicit_key_reads_only_itself() {
        let snapshot = snapshot();
        let sent = json!({"contractList": sent_rows()});
        // 与 settings() 相同的完整配置，只把 detail_unit 改成自定义键。
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({
            "points": "Points",
            "business_type": BUSINESS_TYPE_DBNAME,
            "warehouse": "Warehouse",
            "freight_unit": "sysIcusIInheritIdIidI4090",
            "freight_total": "sysIcusIInheritIdIidI4091",
            "rebate_unit": "sysIcusIInheritIdIidI4092",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "discount_policy": DISCOUNT_POLICY_DBNAME,
            "freight_pay_mode": "sysIcusIInheritIdIidI4088",
            "logistics_company": "sysIcusIInheritIdIidI4023"
        });
        config["detail_unit"] = json!("UnitCustom");
        let custom = Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap();
        // 详情列缺失：409。
        let missing = detail_reversed(358);
        let error = conflict_of(custom.detail_row_updates(&missing, &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        assert!(error.1.contains("销售单位"), "{}", error.1);
        // null / 数字 / 布尔 / 空串 / 纯空白：一律 409，不回退 UnitName/Unit。
        for bad in [
            json!(null),
            json!(358),
            json!(true),
            json!(""),
            json!("  \t "),
        ] {
            let mut detail = detail_reversed(358);
            for row in detail["contractlist"].as_array_mut().unwrap() {
                row["UnitCustom"] = bad.clone();
            }
            let error = conflict_of(custom.detail_row_updates(&detail, &sent, &snapshot));
            assert_eq!(
                error.0,
                axum::http::StatusCode::CONFLICT,
                "{bad}: {}",
                error.1
            );
            assert!(error.1.contains("销售单位"), "{bad}: {}", error.1);
        }
        // 对照：显式键给了正确单位名则配对成功。
        let mut valid = detail_reversed(358);
        for row in valid["contractlist"].as_array_mut().unwrap() {
            row["UnitCustom"] = json!(row["UnitName"].clone());
        }
        let rows = custom
            .detail_row_updates(&valid, &sent, &snapshot)
            .expect("显式自定义键有正确单位名时配对成功");
        assert_rows(&rows);

        // 默认 UnitName：存在但纯空白 → 409 不回退 Unit（即使 Unit 是正确单位名）。
        let default = settings();
        let mut blank = detail_reversed(358);
        for row in blank["contractlist"].as_array_mut().unwrap() {
            row["Unit"] = json!(row["UnitName"].clone());
            row["UnitName"] = json!(" \t");
        }
        let error = conflict_of(default.detail_row_updates(&blank, &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        // UnitName 缺失/非字符串（旧实例只有 Unit 单位名）→ 回退 Unit 配对成功。
        // 注意 Unit 必须是单位名文本（旧实例形状），不能是数字 ID。
        for value in [json!(null), json!(358)] {
            let mut legacy = detail_reversed(0);
            for row in legacy["contractlist"].as_array_mut().unwrap() {
                let name = row["UnitName"].clone();
                row["Unit"] = name;
                row["UnitName"] = value.clone();
            }
            let rows = default
                .detail_row_updates(&legacy, &sent, &snapshot)
                .expect("UnitName 缺失/非字符串时回退 Unit 单位名");
            assert_rows(&rows);
        }
        // 整个 UnitName 键删除（旧实例无该键）同样回退 Unit。
        let mut legacy = detail_reversed(0);
        for row in legacy["contractlist"].as_array_mut().unwrap() {
            let name = row["UnitName"].clone();
            row["Unit"] = name;
            row.as_object_mut().unwrap().remove("UnitName");
        }
        let rows = default
            .detail_row_updates(&legacy, &sent, &snapshot)
            .expect("旧实例无 UnitName 时回退 Unit");
        assert_rows(&rows);
    }

    /// P2 稀疏列重放保护：残值判定不用 is_absent_value，数字 0 是已有非空值
    /// （409 零补写），文本 "0.00" 同样 409，null/空串/纯空白才视为未填。
    #[test]
    fn sparse_number_zero_residual_is_rejected_but_blank_is_ignored() {
        let settings = settings();
        let gift0 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "赠送",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 300
        });
        let gift1 = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "促销",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 0
        });
        let snapshot: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 0,
            "lines": [gift0, gift1]
        }))
        .unwrap();
        let sent = json!({"contractList": [
            {"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买10送2"},
            {"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买10送2"}
        ]});
        let residual_for = |value: Value| {
            json!({"contractlist": [
                {"Id": 65, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
                 "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2"},
                {"Id": 66, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
                 "priceAfterTax": "0.000000000000", "Intro": "搭赠｜买10送2",
                 "sysIcusIInheritIdIidI4090": value}
            ]})
        };
        // 数字 0：已有非空值 → 409（不能当未填写放行重放覆盖）。
        let error =
            conflict_of(settings.detail_row_updates(&residual_for(json!(0)), &sent, &snapshot));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        assert!(error.1.contains("4090"), "{}", error.1);
        // 文本 "0.00"：同样 409。
        let error = conflict_of(settings.detail_row_updates(
            &residual_for(json!("0.00")),
            &sent,
            &snapshot,
        ));
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT, "{}", error.1);
        // null / 空串：未填写，照常配对。
        for blank in [json!(null), json!("")] {
            let rows = settings
                .detail_row_updates(&residual_for(blank), &sent, &snapshot)
                .expect("空白残值不算已有值");
            assert_eq!(rows.len(), 2);
        }
    }

    /// 同五元组但优惠/仓库等原生字段不同时，子组各自配对并拿到各自不同的整组
    /// Bridge 值（分组不是只摆样子：整组 4090–4093/4088 跟着子组走）。
    #[test]
    fn native_subgroups_receive_their_own_bridge_values() {
        let settings = settings();
        let sale0 = json!({
            "product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
            "quantity": 5, "price_cents": 120000, "gift": false, "freight_cents": 500,
            "rebate_cents": 1000, "warehouse": "一号仓"
        });
        let sale1 = json!({
            "product_id": 1, "code": "SKU-A", "name": "销售商品", "unit": "箱",
            "quantity": 5, "price_cents": 120000, "gift": false, "freight_cents": 700,
            "rebate_cents": 3000, "warehouse": "二号仓"
        });
        let snapshot: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "freight_mode": "客户承担公司代付", "rebate_bps": 0, "total_cents": 1200000,
            "lines": [sale0, sale1]
        }))
        .unwrap();
        let sent = json!({"contractList": [
            {"ProductCode": "SKU-A", "productUnitName": "箱", "Num": 5, "Price": 1200.0,
             "Intro": "", "Warehouse": "一号仓"},
            {"ProductCode": "SKU-A", "productUnitName": "箱", "Num": 5, "Price": 1200.0,
             "Intro": "", "Warehouse": "二号仓"}
        ]});
        let detail = json!({"contractlist": [
            {"Id": 71, "Order1": "SKU-A", "UnitName": "箱", "num1": "5.000000000000",
             "priceAfterTax": "1200.000000000000", "Intro": "", "Warehouse": "二号仓"},
            {"Id": 70, "Order1": "SKU-A", "UnitName": "箱", "num1": "5.000000000000",
             "priceAfterTax": "1200.000000000000", "Intro": "", "Warehouse": "一号仓"}
        ]});
        let rows = settings
            .detail_row_updates(&detail, &sent, &snapshot)
            .unwrap();
        assert_eq!(rows.len(), 2);
        // 一号仓行（下标 0）拿自己子组的整组值：运费 5 元（4090=1.00/4091=5.00）、
        // 返利 10 元（4092=2.00/4093=10.00）、4088。二号仓行同理不同值。
        assert_eq!(rows[0].row_id, 70);
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4090"], "1.00");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4091"], "5.00");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4092"], "2.00");
        assert_eq!(rows[0].fields["sysIcusIInheritIdIidI4093"], "10.00");
        assert_eq!(
            rows[0].fields["sysIcusIInheritIdIidI4088"],
            "客户承担公司代付"
        );
        assert_eq!(rows[1].row_id, 71);
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4090"], "1.40");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4091"], "7.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4092"], "6.00");
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4093"], "30.00");
    }

    /// 已存报文备注行为：重试传已有 submitted_payload 时用报文里的最终 Intro
    /// 配对，不从当前设置重拼备注（同备注零价样品行也按完整字段组处理）。
    #[test]
    fn pairing_uses_the_saved_payload_intro_verbatim() {
        let settings = settings();
        // 同备注零价样品行：正常行价格 0、与赠品同备注，仍按五元组桶与完整字段组处理。
        let sample = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": false,
            "business_type": "样品", "note": "搭赠｜买10送2",
            "freight_cents": 0
        });
        let gift = json!({
            "product_id": 2, "code": "SKU-B", "name": "赠品商品", "unit": "盒",
            "quantity": 1, "price_cents": 0, "gift": true,
            "line_origin": "rule_gift", "business_type": "赠送",
            "policy": "买10送2", "discount_policy": "买10送2", "source_product_id": 1,
            "freight_cents": 0
        });
        let snapshot: Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 0,
            "lines": [sample, gift]
        }))
        .unwrap();
        // 已存报文：样品行与赠品行同备注「搭赠｜买10送2」、同 0 元；详情倒序。
        let sent = json!({"contractList": [
            {"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买10送2", "ProductName": "赠品商品",
             "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1},
            {"ProductCode": "SKU-B", "productUnitName": "盒", "Num": 1, "Price": 0.0,
             "Intro": "搭赠｜买10送2", "ProductName": "赠品商品",
             "Concessions": 0.0, "InvoiceTypeName": "不开票", "TaxRate": 0, "IsTax": 1}
        ]});
        let detail = json!({"contractlist": [
            {"Id": 81, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品", "InvoiceType": "不开票",
             "taxRate": "0.000000000000", "isTax": 1, "Intro": "搭赠｜买10送2",
             BUSINESS_TYPE_DBNAME: "赠送", DISCOUNT_POLICY_DBNAME: "买10送2"},
            {"Id": 80, "Order1": "SKU-B", "UnitName": "盒", "num1": "1.000000000000",
             "priceAfterTax": "0.000000000000", "Title": "赠品商品", "InvoiceType": "不开票",
             "taxRate": "0.000000000000", "isTax": 1, "Intro": "搭赠｜买10送2",
             BUSINESS_TYPE_DBNAME: "样品", DISCOUNT_POLICY_DBNAME: ""}
        ]});
        let rows = settings
            .detail_row_updates(&detail, &sent, &snapshot)
            .expect("同备注零价样品行按原生桶整组配对，不以 0 元推断身份");
        assert_eq!(rows.len(), 2);
        // 发送下标升序：样品行（0）→ ID 80，赠品行（1）→ ID 81；各拿自己的业务类型。
        assert_eq!(rows[0].row_id, 80);
        assert_eq!(rows[0].line_index, 0);
        assert_eq!(rows[0].business_type, "样品");
        assert_eq!(rows[1].row_id, 81);
        assert_eq!(rows[1].line_index, 1);
        assert_eq!(rows[1].business_type, "赠送");
        assert_eq!(rows[1].fields[DISCOUNT_POLICY_DBNAME], "买10送2");
    }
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
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        config["detail_fields"] = json!({
            "points": "Points",
            "business_type": "sysIcusIInheritIdIidI4102",
            "gift_flag": "IsGift",
            "freight_unit": "sysIcusIInheritIdIidI4090",
            "freight_total": "sysIcusIInheritIdIidI4091",
            "rebate_unit": "sysIcusIInheritIdIidI4092",
            "rebate_total": "sysIcusIInheritIdIidI4093",
            "discount_policy": "sysIcusIInheritIdIidI4089",
            "freight_pay_mode": "sysIcusIInheritIdIidI4088",
            "logistics_company": "sysIcusIInheritIdIidI4023"
        });
        Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap()
    }

    fn snapshot_line(value: serde_json::Value) -> Line {
        serde_json::from_value(value).unwrap()
    }

    /// 以默认合同配置为底，按需覆盖 `detail_unit`；`None` 表示配置里不写该键。
    fn contract_settings(detail_unit: Option<&str>) -> Settings {
        let mut config: Value =
            serde_json::from_str(include_str!("../zhibang-contract-defaults.json")).unwrap();
        match detail_unit {
            Some(unit) => config["detail_unit"] = json!(unit),
            None => {
                config.as_object_mut().unwrap().remove("detail_unit");
            }
        }
        Settings::configure(Some(config.to_string()))
            .unwrap()
            .unwrap()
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
             "sysIcusIInheritIdIidI4102": ""},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 3,
             "sysIcusIInheritIdIidI4102": ""}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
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

        let bridge_missing = settings.bridged_detail_conflicts(
            &settings
                .detail_rows_by_id(&json!({"contractlist": [{"Id": 64}, {"Id": 65}]}))
                .unwrap(),
            &rows,
        );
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
            &settings
                .detail_rows_by_id(&json!({"contractlist": [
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
                ]}))
                .unwrap(),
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
            {"Id": 64, "ProductCode": "TEST-M", "productUnitName": "件", "Num": 1}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
        assert_eq!(rows.len(), 1);
        let saved = json!({"contractlist": [{
            "Id": 64, "sysIcusIInheritIdIidI4090": "9.00", "sysIcusIInheritIdIidI4091": "9.00"
        }]});
        let conflicts =
            settings.bridged_detail_conflicts(&settings.detail_rows_by_id(&saved).unwrap(), &rows);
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
            {"Id": 64, "ProductCode": "TEST-E", "productUnitName": "件", "Num": 1}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
        assert_eq!(rows.len(), 1);
        // 样本合同证明：未填的列是「键在、值为空串」，不是缺键。
        let saved = json!({"contractlist": [{
            "Id": 64,
            "sysIcusIInheritIdIidI4090": "", "sysIcusIInheritIdIidI4091": "",
            "sysIcusIInheritIdIidI4102": "正常", "IsGift": "否"
        }]});
        let conflicts =
            settings.bridged_detail_conflicts(&settings.detail_rows_by_id(&saved).unwrap(), &rows);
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
            {"Id": 64, "ProductCode": "TEST-U", "productUnitName": "件", "Num": 1}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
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
        assert!(
            settings
                .bridged_detail_conflicts(&settings.detail_rows_by_id(&saved).unwrap(), &rows)
                .is_empty()
        );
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
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "公斤", "Num": 2},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 3}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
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
        assert!(
            settings
                .bridged_detail_conflicts(&settings.detail_rows_by_id(&saved).unwrap(), &rows)
                .is_empty()
        );

        let missing = json!({"contractlist": [
            {"Id": 64, "sysIcusIInheritIdIidI4102": "正常"},
            {"Id": 65, "sysIcusIInheritIdIidI4102": "赠送",
             "sysIcusIInheritIdIidI4023": "顺丰速运"}
        ]});
        assert!(
            settings
                .bridged_detail_conflicts(&settings.detail_rows_by_id(&missing).unwrap(), &rows)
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
        assert!(
            settings
                .bridged_detail_conflicts(&settings.detail_rows_by_id(&empty).unwrap(), &rows)
                .contains(&(
                    "detail_field_empty",
                    "物流公司",
                    "sysIcusIInheritIdIidI4023"
                ))
        );

        let different = json!({"contractlist": [
            {"Id": 64, "sysIcusIInheritIdIidI4102": "正常",
             "sysIcusIInheritIdIidI4023": "京东物流"},
            {"Id": 65, "sysIcusIInheritIdIidI4102": "赠送",
             "sysIcusIInheritIdIidI4023": "顺丰速运"}
        ]});
        assert!(
            settings
                .bridged_detail_conflicts(&settings.detail_rows_by_id(&different).unwrap(), &rows)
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
        let rows = settings.detail_row_updates_for_test(
            &json!({"contractlist": [
                {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "公斤", "Num": 2}
            ]}),
            &without,
        );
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
             "sysIcusIInheritIdIidI4102": ""},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1,
             "sysIcusIInheritIdIidI4102": ""},
            {"Id": 66, "ProductCode": "UNKNOWN", "productUnitName": "箱", "Num": 1}
        ]});
        assert_eq!(
            settings.business_type_updates(&detail, &snapshot),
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
        assert!(plain.business_type_updates(&detail, &snapshot).is_empty());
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
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
        assert_eq!(rows[0].business_type, "促销");
        assert_eq!(rows[1].business_type, "样品");
    }

    /// 老快照没有 business_type 字段：读回为 None，写入按正常/赠送默认值回退；
    /// 重新序列化也不补字段，避免把派生默认值写死进历史快照。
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
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "箱", "Num": 2},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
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
            {"Id": 64, "ProductCode": "TEST-A", "productUnitName": "公斤", "Num": 2},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
        assert_eq!(rows.len(), 2);
        assert_eq!(
            rows[0].fields["sysIcusIInheritIdIidI4089"],
            "正常返利,陈列费"
        );
        assert_eq!(rows[1].fields["sysIcusIInheritIdIidI4089"], "满5赠1");

        let missing =
            settings.bridged_detail_conflicts(&settings.detail_rows_by_id(&detail).unwrap(), &rows);
        assert!(missing.contains(&(
            "detail_field_missing",
            "优惠政策",
            "sysIcusIInheritIdIidI4089"
        )));
        let saved = json!({"contractlist": [
            {"Id": 64, "sysIcusIInheritIdIidI4089": "正常返利,陈列费"},
            {"Id": 65, "sysIcusIInheritIdIidI4089": "满5赠1"}
        ]});
        let conflicts =
            settings.bridged_detail_conflicts(&settings.detail_rows_by_id(&saved).unwrap(), &rows);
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
             "sysIcusIInheritIdIidI4102": ""},
            {"Id": 65, "ProductCode": "TEST-B", "productUnitName": "箱", "Num": 1,
             "sysIcusIInheritIdIidI4102": ""}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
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
             "sysIcusIInheritIdIidI4102": ""}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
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
             "sysIcusIInheritIdIidI4102": ""}
        ]});
        let rows = settings.detail_row_updates_for_test(&detail, &snapshot);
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
             "sysIcusIInheritIdIidI4102": "正常"}
        ]});
        assert!(
            settings
                .detail_row_updates_for_test(&detail, &snapshot)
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
    fn verifies_entire_contract_remark_including_appended_lines() {
        let settings = Settings::configure(Some(
            include_str!("../zhibang-contract-defaults.json").into(),
        ))
        .unwrap()
        .unwrap();
        let mut request = contract_request();
        request["Remark"] = json!("  开单原文  \n商品一备注\n商品二备注");
        let mut detail = contract_detail("12.000000000000");
        detail["Intro2"] = json!("  开单原文  \n商品一备注");
        let error = settings.verify(&detail, &request, 1200, None).unwrap_err();
        assert_eq!(error.0, axum::http::StatusCode::CONFLICT);
        detail["Intro2"] = request["Remark"].clone();
        assert!(settings.verify(&detail, &request, 1200, None).is_ok());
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

    /// 回归：升级后合同详情明细没有 `productUnitName`，`Unit` 是单位 ID（如 `358`），
    /// 单位名称在 `UnitName`。优惠明细核对曾只读 `productUnitName` → `Unit`，
    /// 把单位 ID 当成单位名与发送侧的单位名称比较，非零整单优惠的订单固定 409。
    #[test]
    fn discount_verification_reads_unit_name_after_zhibang_upgrade() {
        let settings = Settings::configure(Some(
            include_str!("../zhibang-contract-defaults.json").into(),
        ))
        .unwrap()
        .unwrap();
        let mut request = contract_request();
        request["contractList"][0]["Concessions"] = json!(1.2);
        // 升级后的真实形状：`Unit` 是单位 ID，没有 `productUnitName`，名称只在 `UnitName`。
        let mut detail = contract_detail("10.800000000000");
        detail["contractlist"][0]["concessions"] = json!("1.200000000000");
        assert!(
            settings.verify(&detail, &request, 1080, None).is_ok(),
            "整单优惠回读应按 UnitName 的单位名称核对，不能拿 Unit 的单位 ID 比较"
        );

        // 优惠金额不一致仍拒绝关联，修复单位键不能放宽金额核对。
        detail["contractlist"][0]["concessions"] = json!("1.100000000000");
        let error = settings.verify(&detail, &request, 1080, None).unwrap_err();
        assert_eq!(error.0.as_u16(), 409);
        assert_eq!(error.1, "智邦合同整单优惠与开单内容不一致，暂不关联");

        // 单位名称确实不一致时同样拒绝，不能因为优惠金额一致就放行。
        detail["contractlist"][0]["concessions"] = json!("1.200000000000");
        detail["contractlist"][0]["UnitName"] = json!("箱");
        let error = settings.verify(&detail, &request, 1080, None).unwrap_err();
        assert_eq!(error.0.as_u16(), 409);
        assert!(error.1.contains("商品、单位"), "{}", error.1);
    }

    /// 默认/遗留详情映射：升级后读 `UnitName`（`Unit` 已变成单位 ID），旧实例只有
    /// `Unit` 文本时回退 `Unit`；不得混入发送侧固定键 `productUnitName`。
    /// 单位名不一致或非零整单优惠金额不一致都必须保持 409。
    #[test]
    fn default_detail_unit_reads_unit_name_then_legacy_unit() {
        for configured in [None, Some("UnitName")] {
            let settings = contract_settings(configured);
            let mut request = contract_request();
            let mut detail = contract_detail("12.000000000000");
            assert!(
                settings.verify(&detail, &request, 1200, None).is_ok(),
                "{configured:?} 升级后形状（Unit=358、UnitName=公斤）应通过"
            );

            // 旧实例形状：没有 UnitName，Unit 直接是单位名称。
            {
                let row = detail["contractlist"][0].as_object_mut().unwrap();
                row.remove("UnitName");
                row.insert("Unit".to_owned(), json!("公斤"));
            }
            assert!(
                settings.verify(&detail, &request, 1200, None).is_ok(),
                "{configured:?} 旧实例只有 Unit 文本时应通过"
            );

            // 单位名不一致（UnitName 与 Unit 都不等于发送单位）→ 409。
            detail["contractlist"][0]["Unit"] = json!("358");
            let error = settings.verify(&detail, &request, 1200, None).unwrap_err();
            assert_eq!(error.0.as_u16(), 409, "{configured:?}");
            assert!(error.1.contains("商品、单位"), "{}", error.1);

            // 默认映射不读发送侧固定键：详情只给 productUnitName 时仍 409。
            let mut alias_only = contract_detail("12.000000000000");
            {
                let row = alias_only["contractlist"][0].as_object_mut().unwrap();
                row.remove("UnitName");
                row.insert("Unit".to_owned(), json!("358"));
                row.insert("productUnitName".to_owned(), json!("公斤"));
            }
            let error = settings
                .verify(&alias_only, &request, 1200, None)
                .unwrap_err();
            assert_eq!(error.0.as_u16(), 409, "{configured:?}");
            assert!(error.1.contains("商品、单位"), "{}", error.1);

            // UnitName 已存在但为空串/纯空白时不回退到 Unit（即使 Unit 等于发送单位
            // 也保持 409 门禁，与基线一致）；行签名与优惠签名都必须拒绝。
            for blank in ["", " \t ", "   "] {
                let mut blank_detail = contract_detail("12.000000000000");
                blank_detail["contractlist"][0]["Unit"] = json!("公斤");
                blank_detail["contractlist"][0]["UnitName"] = json!(blank);
                assert_eq!(
                    super::line_signatures(
                        &blank_detail["contractlist"],
                        ["Order1", "Type1", "num1", "priceAfterTax", "InvoiceType"],
                        super::UnitKey::Detail(settings.detail_unit_key()),
                    ),
                    None,
                    "{configured:?} UnitName={blank:?} 不得回退 Unit"
                );
                assert_eq!(
                    super::discount_signatures(
                        &blank_detail["contractlist"],
                        "concessions",
                        super::UnitKey::Detail(settings.detail_unit_key()),
                    ),
                    None,
                    "{configured:?} UnitName={blank:?} 优惠签名不得回退 Unit"
                );
                let error = settings
                    .verify(&blank_detail, &request, 1200, None)
                    .unwrap_err();
                assert_eq!(error.0.as_u16(), 409, "{configured:?} UnitName={blank:?}");
                assert!(error.1.contains("商品、单位"), "{}", error.1);
            }

            // UnitName 缺失或非字符串时才回退 Unit（基线 as_str 既有行为）；
            // 带首尾空白的正确单位名 trim 后正常通过。缺键回退已在上面覆盖。
            for value in [Value::Null, json!(358), json!(true)] {
                let mut fallback = contract_detail("12.000000000000");
                fallback["contractlist"][0]["Unit"] = json!("公斤");
                fallback["contractlist"][0]["UnitName"] = value;
                assert!(
                    settings.verify(&fallback, &request, 1200, None).is_ok(),
                    "{configured:?} UnitName 非字符串时应回退 Unit"
                );
            }
            {
                let mut spaced = contract_detail("12.000000000000");
                spaced["contractlist"][0]["UnitName"] = json!(" 公斤 ");
                assert!(
                    settings.verify(&spaced, &request, 1200, None).is_ok(),
                    "{configured:?} UnitName 带首尾空白应 trim 后通过"
                );
            }

            // 非零整单优惠：单位按 UnitName 命中时通过，金额不一致仍 409。
            request["contractList"][0]["Concessions"] = json!(1.2);
            let mut discounted = contract_detail("10.800000000000");
            discounted["contractlist"][0]["concessions"] = json!("1.200000000000");
            assert!(
                settings.verify(&discounted, &request, 1080, None).is_ok(),
                "{configured:?} 非零整单优惠应按 UnitName 核对通过"
            );
            discounted["contractlist"][0]["concessions"] = json!("1.100000000000");
            let error = settings
                .verify(&discounted, &request, 1080, None)
                .unwrap_err();
            assert_eq!(error.0.as_u16(), 409, "{configured:?}");
            assert_eq!(error.1, "智邦合同整单优惠与开单内容不一致，暂不关联");
        }
    }

    /// 显式自定义 `detail_unit` 只读该键：缺失、`null`、数字、布尔、对象、空串或
    /// 纯空白一律 409，不得回退到 `UnitName` / `productUnitName` / `Unit`。
    /// 别名恰好等于发送单位时，旧回退链会让商品签名和非零整单优惠签名都误通过。
    #[test]
    fn explicit_custom_detail_unit_never_falls_back_to_aliases() {
        let settings = contract_settings(Some("SalesUnitLabel"));
        let mut request = contract_request();
        request["contractList"][0]["Concessions"] = json!(1.2);
        let mut detail = contract_detail("10.800000000000");
        detail["contractlist"][0]["concessions"] = json!("1.200000000000");
        // 别名键都等于发送单位：只要允许回退，签名就会误通过。
        detail["contractlist"][0]["UnitName"] = json!("公斤");
        detail["contractlist"][0]["Unit"] = json!("358");
        detail["contractlist"][0]["productUnitName"] = json!("公斤");

        let invalid_values = [
            ("缺失", None),
            ("null", Some(Value::Null)),
            ("数字", Some(json!(123))),
            ("布尔", Some(json!(true))),
            ("对象", Some(json!({}))),
            ("空串", Some(json!(""))),
            ("空白", Some(json!("   "))),
        ];
        for (label, value) in invalid_values {
            let mut rejected = detail.clone();
            let row = rejected["contractlist"][0].as_object_mut().unwrap();
            match value {
                Some(value) => {
                    row.insert("SalesUnitLabel".to_owned(), value);
                }
                None => {
                    row.remove("SalesUnitLabel");
                }
            }
            // 商品核对：配置键读不出单位名称 → 商品签名无法成立 → 409。
            let error = settings
                .verify(&rejected, &request, 1080, None)
                .unwrap_err();
            assert_eq!(error.0.as_u16(), 409, "{label}");
            assert!(error.1.contains("商品、单位"), "{label}: {}", error.1);
            // 非零整单优惠核对共用同一口径：别名单位名不得让它通过。
            assert_eq!(
                super::discount_signatures(
                    &rejected["contractlist"],
                    "concessions",
                    super::UnitKey::Detail("SalesUnitLabel"),
                ),
                None,
                "{label}"
            );
        }

        // 对照：配置键给出正确单位名时通过，证明上面的 409 来自配置键而不是其它字段。
        detail["contractlist"][0]["SalesUnitLabel"] = json!("公斤");
        assert!(settings.verify(&detail, &request, 1080, None).is_ok());
        // 配置键值与发送单位不同时仍 409，即使别名都是正确的单位名。
        detail["contractlist"][0]["SalesUnitLabel"] = json!("箱");
        let error = settings.verify(&detail, &request, 1080, None).unwrap_err();
        assert_eq!(error.0.as_u16(), 409);
        assert!(error.1.contains("商品、单位"), "{}", error.1);
    }

    /// 显式 `detail_unit = "Unit"` 只读 `Unit`：升级后 `Unit` 是单位 ID，
    /// 即使 `UnitName` 等于发送单位也必须 409，不得回退。
    #[test]
    fn explicit_detail_unit_reads_only_the_configured_key() {
        let settings = contract_settings(Some("Unit"));
        let request = contract_request();
        let mut detail = contract_detail("12.000000000000");
        // 升级后形状：Unit=358（ID）、UnitName=公斤（名称）→ 显式 Unit 判不一致。
        let error = settings.verify(&detail, &request, 1200, None).unwrap_err();
        assert_eq!(error.0.as_u16(), 409);
        assert!(error.1.contains("商品、单位"), "{}", error.1);

        // 旧实例形状：Unit 就是单位名称 → 通过。
        {
            let row = detail["contractlist"][0].as_object_mut().unwrap();
            row.remove("UnitName");
            row.insert("Unit".to_owned(), json!("公斤"));
        }
        assert!(settings.verify(&detail, &request, 1200, None).is_ok());

        // 配置键缺失时不能回退到 UnitName / productUnitName。
        {
            let row = detail["contractlist"][0].as_object_mut().unwrap();
            row.remove("Unit");
            row.insert("UnitName".to_owned(), json!("公斤"));
            row.insert("productUnitName".to_owned(), json!("公斤"));
        }
        let error = settings.verify(&detail, &request, 1200, None).unwrap_err();
        assert_eq!(error.0.as_u16(), 409);
    }

    /// 同一处单位键读取也用于合同详情行与快照行的配对：升级后若仍优先读 `Unit`
    /// （单位 ID），单位+数量条件永远不命中，只能按编码回退，遇到同商品多行时会错配
    /// Bridge 补写的业务类型。
    #[test]
    fn detail_row_matches_uses_unit_name_when_unit_is_an_id() {
        let settings = advisory_settings();
        let snapshot: super::Snapshot = serde_json::from_value(json!({
            "customer_name": "测试客户", "zhibang_name": "测试客户", "address": "测试地址",
            "rebate_bps": 0, "total_cents": 2400,
            "lines": [
                // 快照单位带首尾空白：签名和 Bridge 配对都要先 trim 再比较。
                {"product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": " 公斤 ",
                 "quantity": 2, "price_cents": 1200, "gift": false},
                {"product_id": 1, "code": "TEST-A", "name": "测试商品", "unit": "公斤",
                 "quantity": 1, "price_cents": 0, "gift": true}
            ]
        }))
        .unwrap();
        // 升级后形状：详情行顺序与快照相反，`Unit` 是单位 ID，名称在 `UnitName`。
        // 只有按 UnitName 单位名 + 数量匹配才能对上行。
        let detail = json!({"contractlist": [
            {"Id": 65, "ProductCode": "TEST-A", "Unit": "358", "UnitName": "公斤", "Num": 1},
            {"Id": 64, "ProductCode": "TEST-A", "Unit": "358", "UnitName": "公斤", "Num": 2}
        ]});
        assert_eq!(
            settings.business_type_updates(&detail, &snapshot),
            vec![(65, "赠送".to_owned()), (64, "正常".to_owned())]
        );

        // 旧实例形状（只有 `Unit` 文本单位名）同样按单位名 + 数量配对，不倒序错配。
        let legacy = json!({"contractlist": [
            {"Id": 65, "ProductCode": "TEST-A", "Unit": "公斤", "Num": 1},
            {"Id": 64, "ProductCode": "TEST-A", "Unit": "公斤", "Num": 2}
        ]});
        assert_eq!(
            settings.business_type_updates(&legacy, &snapshot),
            vec![(65, "赠送".to_owned()), (64, "正常".to_owned())]
        );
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
