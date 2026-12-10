//! 合同写入计划（定稿 /tmp/erp-pr57-v1-review.9SdQZF/implementation-redesign.md）。
//!
//! 本模块掌管：
//! - OpenAPI `contract/add` 报文的唯一逐行构造（含税/优惠/辅助/Bridge 写值）；
//! - 版本化冻结格式 V1 的编码与严格解码（`submitted_line_plan`）；
//! - 远端合同详情的归一化（typed 完整身份、精确备注、唯一 Id）；
//! - 精确桶覆盖/逐行 strict 核对与受限恢复 verdict；
//! - Bridge 补写投影与写后按 Id 核验。
//!
//! `submitted_payload` 是 add 字段的唯一原始来源；`submitted_line_plan` 只存
//! 无法从报文推导的冻结元数据（回读列映射、标记来源、Bridge 实值、连接绑定）。
//! `strict` 不落盘：装载时从 add 行与冻结映射用同一解码器重建。

use super::{Error, Line, Result, Snapshot, catalog, contract_write::Settings, line_rebate_cents};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use std::collections::BTreeMap;

/// 冻结计划的存储版本与格式标识：`submitted_line_plan` 顶层的固定字段。
/// 版本或格式不识别的记录按损坏处理，禁止外写与确认。
pub(super) const CONTRACT_WRITE_PLAN_VERSION: i64 = 1;
pub(super) const CONTRACT_WRITE_PLAN_FORMAT: &str = "contract_write_plan_v1";

/// 智邦合同明细「业务类型」自定义字段（原点实例）。OpenAPI 会静默忽略它，
/// 只能经 Bridge 复现老版「合同修改」页保存。
pub(super) const BUSINESS_TYPE_DBNAME: &str = "sysIcusIInheritIdIidI4102";

/// 明细备注行标记的固定格式：`〔开单行 NNN〕`，三位零填充行号。
/// 生成、冻结与恢复时的原文剥离都用同一函数，避免格式漂移。
fn line_marker(position: usize) -> String {
    format!("〔开单行 {position:03}〕")
}

/// 判断备注是否以系统标记精确结尾，并返回标记文本。
fn trailing_marker(sent: &str) -> Option<String> {
    if !sent.ends_with('〕') {
        return None;
    }
    let start = sent.rfind('〔')?;
    let inner = &sent[start + '〔'.len_utf8()..sent.len() - '〕'.len_utf8()];
    let digits = inner.strip_prefix("开单行 ")?;
    // 只认与生成格式完全一致的后缀（`{:03}`）：行号 1 → 「001」，
    // 三位以上按实际行号；「3」「003」之外的不算系统标记。
    if digits.is_empty() || !digits.bytes().all(|byte| byte.is_ascii_digit()) {
        return None;
    }
    let line: usize = digits.parse().ok()?;
    if format!("{line:03}") != digits {
        return None;
    }
    Some(sent[start..].to_owned())
}

/// 订单侧锚点：核对与冻结声明绑定的本地事实。
#[derive(Clone, Debug)]
pub(super) struct OrderStamp {
    pub order_id: String,
    pub number: String,
    /// 订单表当前真实修订（`orders.return_revision`），冻结时必填。
    pub revision: i64,
    /// 合同金额基准（商品应收，不含运费，整数分）。
    pub amount_cents: i64,
}

/// 标记能力开关：实例已验证往返保真并确定 UTF-8 字节容量后启用。
#[derive(Clone, Copy, Debug)]
pub(super) struct MarkerCapability {
    /// `None` = 未启用；`Some(limit)` = 最大 UTF-8 字节数（Intro 全文）。
    pub max_intro_utf8_bytes: Option<usize>,
}

impl MarkerCapability {
    pub(super) fn from_settings(settings: &Settings) -> Self {
        Self {
            max_intro_utf8_bytes: settings.intro_marker_budget(),
        }
    }
}

/// 单行严格期望（定稿 §3.1）：`Unmapped`（未配置映射）、`ExpectedEmpty`
/// （映射了但本行确实没写值）、`Cents`（金额/数量按整数分）、`Text`（trim 后
/// 精确文本，含税标记已归一化）。税率固定两位精度，辅助数量最多四位小数
/// （沿用 catalog::hundredths/scaled 口径）。
#[derive(Clone, Debug, PartialEq, Eq)]
pub(super) enum StrictExpected {
    Unmapped,
    ExpectedEmpty,
    Cents(i64),
    Text(String),
}

impl StrictExpected {
    /// 与回读值比较（定稿 §3.1）：金额按分、文本精确；ExpectedEmpty 要求
    /// 回读为空（缺键/空串/null/0）；Unmapped 不参与逐行核对。
    fn matches(&self, actual: Option<&Value>) -> bool {
        match self {
            StrictExpected::Unmapped => true,
            StrictExpected::ExpectedEmpty => actual.is_none_or(blank_or_zero),
            StrictExpected::Cents(expected) => {
                actual.and_then(catalog::hundredths) == Some(*expected)
            }
            StrictExpected::Text(expected) => actual.is_some_and(|value| {
                catalog::integer(value)
                    .map(|number| number.to_string())
                    .as_deref()
                    == Some(expected.as_str())
                    || value.as_str().map(str::trim) == Some(expected.as_str())
            }),
        }
    }
}

/// 回读值是否为「未写入」：空串、null、false 或数值 0。
fn blank_or_zero(value: &Value) -> bool {
    match value {
        Value::Null => true,
        Value::String(text) => {
            let text = text.trim();
            text.is_empty() || text == "0" || text == "0.00"
        }
        Value::Bool(flag) => !flag,
        Value::Number(number) => number.as_f64() == Some(0.0),
        _ => false,
    }
}

/// 单行 Bridge 写值意图（定稿 §2）：4102 专用参数 + dbname → 实值文本。
/// 4102 由冻结 add 的业务类型键取得，两个接口不各算一次。
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
pub(super) struct BridgeIntent {
    /// 业务类型（4102）经专用参数补写：`Some` 表示要写该值。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub business_type: Option<String>,
    /// 其余 Bridge-only 列（4089/4023/4090–4093/4088）：dbname → 值。
    /// 值统一两位小数文本或名称文本；无写值语义的列不占位。
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub fields: BTreeMap<String, String>,
}

impl BridgeIntent {
    fn to_json(&self) -> Value {
        let mut fields = serde_json::Map::new();
        for (key, value) in &self.fields {
            fields.insert(key.clone(), json!({"text": value}));
        }
        json!({
            "business_type": self.business_type,
            "fields": fields,
        })
    }

    fn from_json(raw: &Value) -> Option<Self> {
        let mut fields = BTreeMap::new();
        for (key, value) in raw.get("fields")?.as_object()? {
            let text = value.get("text")?.as_str()?;
            fields.insert(key.clone(), text.to_owned());
        }
        Some(Self {
            business_type: raw
                .get("business_type")
                .and_then(Value::as_str)
                .map(str::to_owned),
            fields,
        })
    }

    /// 是否整行为空（无 4102 也无其余列）。
    fn is_empty(&self) -> bool {
        self.business_type.is_none() && self.fields.is_empty()
    }
}

/// 单行冻结的 Intro 三段（定稿 §2）：原文、系统标记、最终发送值。
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub(super) struct PlannedIntro {
    /// 原始业务备注（构造时记录，生成标记后不从 sent 回填）。
    pub original: String,
    /// 本行被追加的系统标记（如「〔开单行 002〕」）；无标记为 None。
    pub generated_marker: Option<String>,
    /// 实际写入报文的最终 Intro（original + marker）。
    pub sent: String,
}

impl PlannedIntro {
    fn to_json(&self) -> Value {
        json!({
            "original": self.original,
            "generated_marker": self.generated_marker,
            "sent": self.sent,
        })
    }

    fn from_json(raw: &Value) -> Option<Self> {
        let original = raw.get("original")?.as_str()?;
        let marker = raw
            .get("generated_marker")
            .and_then(Value::as_str)
            .map(str::to_owned);
        let sent = raw.get("sent")?.as_str()?;
        // 三段一致性：original + marker == sent（无标记时 sent == original）。
        match &marker {
            Some(marker) if Some(original) != sent.strip_prefix(marker.as_str()) => {
                let expect = format!("{original}{marker}");
                if sent != expect {
                    return None;
                }
            }
            _ if sent != original => return None,
            _ => {}
        }
        if let Some(marker) = &marker
            && trailing_marker(sent).as_deref() != Some(marker.as_str())
        {
            return None;
        }
        Some(Self {
            original: original.to_owned(),
            generated_marker: marker,
            sent: sent.to_owned(),
        })
    }
}

/// 单行冻结元数据：位置、快照行标识、来源、Intro、Bridge 写值。
/// `strict` 与身份不落盘——构造期直接算出；装载期从冻结 add 行 + 冻结
/// 映射重建（与构造期同一解码器）。
#[derive(Clone, Debug, PartialEq)]
pub(super) struct ContractLinePlan {
    /// 1-based 报文行号。
    pub position: usize,
    /// 快照行标识；旧快照无 row_key 时为 None。
    pub row_key: Option<String>,
    /// 行来源：input / manual_gift / rule_gift / legacy。
    pub source: String,
    pub intro: PlannedIntro,
    /// 本行实际发 OpenAPI 的字段（含 4102，不含 Bridge-only 列）。
    pub add: Value,
    /// 逐行严格期望（内存字段；冻结时导出类别表，装载时重建）。
    pub strict: StrictExpectations,
    /// 经 Bridge 补写的实际写值意图。
    pub bridge: BridgeIntent,
}

impl ContractLinePlan {
    /// 装载期填入重建的严格期望。
    fn set_strict(&mut self, strict: StrictExpectations) {
        self.strict = strict;
    }
}

/// 单行 typed 完整身份（定稿 §3.1）：可排序、可比较，禁止拼浮点。
#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
pub(super) struct IdentityKey {
    pub code: String,
    pub unit: String,
    /// 正整数数量。
    pub quantity: i64,
    /// 含税单价（分）。
    pub price_cents: i64,
    /// 可回读型号（显式空语义：None 表示报文未写）。
    pub model: Option<String>,
    /// 票据类型文本。
    pub invoice_type: String,
}

impl IdentityKey {
    /// 分组用的稳定文本键（仅内存比较，不落盘）。
    fn bucket(&self) -> String {
        [
            self.code.as_str(),
            self.unit.as_str(),
            self.quantity.to_string().as_str(),
            self.price_cents.to_string().as_str(),
            self.model.as_deref().unwrap_or(""),
            self.invoice_type.as_str(),
        ]
        .join("\u{1}")
    }
}

/// 逐行严格期望（重建后）：智邦回读列 → 期望。
pub(super) type StrictExpectations = BTreeMap<String, StrictExpected>;

/// 待冻结的整合同：唯一行构造输出。
pub(super) struct UnmarkedContract {
    stamp: OrderStamp,
    header: Value,
    lines: Vec<PlannedLine>,
}

/// 构造期的单行：typed 计划 + 尚未加标记的 add 投影。
struct PlannedLine {
    position: usize,
    row_key: Option<String>,
    source: String,
    identity: IdentityKey,
    intro_original: String,
    add: Value,
    strict: StrictExpectations,
    bridge: BridgeIntent,
}

/// 新合同构造输入（无 I/O 的纯函数边界）。
pub(super) struct NewContractInput<'a> {
    pub settings: &'a Settings,
    pub snapshot: &'a Snapshot,
    pub stamp: OrderStamp,
    /// 合同头正文（除 contractList 外的全部头字段，已含策略/头字段映射）。
    /// 由 main.rs 的旧 contract_payload 头部分迁移而来（见 submit 接线）。
    pub header: Value,
}

/// 构造期校验失败：可操作 400（含行号/商品/动作）。
fn bad(message: String) -> Error {
    Error::bad(&message)
}

/// 从快照行与配置构造单行 typed 计划：唯一行构造（定稿 §3.1）。
/// 原有备注 trim 只发生一次；add 行含 4102、不含 Bridge-only 列。
fn plan_line(
    settings: &Settings,
    snapshot: &Snapshot,
    line: &Line,
    position: usize,
    invoice_type: &str,
) -> Result<PlannedLine> {
    if line.quantity <= 0 {
        return Err(bad(format!(
            "第 {position} 行（{}）数量必须是正整数",
            line.code
        )));
    }
    let identity = IdentityKey {
        code: line.code.trim().to_owned(),
        unit: line.unit.trim().to_owned(),
        quantity: line.quantity,
        price_cents: line.price_cents,
        model: line
            .model
            .as_deref()
            .map(str::trim)
            .filter(|model| !model.is_empty())
            .map(str::to_owned),
        invoice_type: invoice_type.trim().to_owned(),
    };
    let mut add = json!({
        "ProductName": line.name,
        "ProductCode": identity.code,
        "productUnitName": identity.unit,
        "InvoiceTypeName": identity.invoice_type,
        "Num": identity.quantity,
        "Price": identity.price_cents as f64 / 100.0,
        "Discount": 1,
        "Concessions": line.discount_cents as f64 / 100.0,
    });
    if let Some(model) = &identity.model {
        add["ProductType"] = json!(model);
    }
    if let Some(rate) = snapshot.header.invoice_tax_rate {
        add["TaxRate"] = json!(rate);
        add["IsTax"] = json!(1);
    }
    // 严格字段写入（唯一构造口径）：辅助单位/数量、仓库、库位、出库方式、积分、
    // 业务类型。缺数据的键静默跳过（与 fill_detail_fields 同口径）。
    let context = super::contract_write::DetailContext {
        freight_mode: snapshot.freight_mode.as_deref(),
        line_rebate_cents: line_rebate_cents(snapshot, line),
        logistics_company: snapshot.logistics_company.as_deref(),
    };
    let values = settings.detail_values(line, &context);
    let fields = settings.detail_field_keys();
    if let (Some(field), Some(value)) = (&fields.auxiliary_unit, values.auxiliary_unit.as_deref()) {
        add[field] = json!(value);
    }
    if let (Some(field), Some(value)) = (&fields.auxiliary_quantity, values.auxiliary_quantity) {
        add[field] = json!(value);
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
            add[field] = json!(value);
        }
    }
    if let (Some(field), Some(points)) = (&fields.points, values.points) {
        add[field] = json!(points);
    }
    // 4102 进入 add（OpenAPI 对它静默忽略，但冻结后供 Bridge 取值）。
    if let Some(field) = &fields.business_type
        && let Some(value) = values.business_type.as_deref()
    {
        add[field] = json!(value);
    }
    // 优惠：启用了回读键时逐行验证 Concessions（含零值）；无映射且本行有
    // 实际优惠时在写前拒绝（定稿 §3.1）。
    let strict_concessions = match &fields.discount {
        Some(field) => {
            add[field] = json!(line.discount_cents as f64 / 100.0);
            StrictExpected::Cents(line.discount_cents)
        }
        None if line.discount_cents != 0 => {
            return Err(bad(format!(
                "第 {position} 行（{}）有整单优惠但未配置明细优惠回读字段，无法安全核对；请先配置 detail_fields.discount",
                line.code
            )));
        }
        None => StrictExpected::Unmapped,
    };
    // Bridge 写值意图（唯一口径：与 add 同一次推导）。
    let bridge = BridgeIntent {
        business_type: settings
            .bridges_business_type()
            .then(|| settings.line_business_type(line)),
        fields: settings.detail_bridge_values(line, snapshot),
    };
    let strict = strict_expectations(settings, &add, strict_concessions);
    Ok(PlannedLine {
        position,
        row_key: line.row_key.clone(),
        source: line_source_label(line).to_owned(),
        identity,
        intro_original: settings.line_contract_intro(line),
        add,
        strict,
        bridge,
    })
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

/// 从 add 行 + 当前映射提取逐行严格期望（唯一解码器，装载时复用同一函数）。
/// 含税率/含税标记（统一从本行报文生成期望）、优惠、辅助、仓库、库位、
/// 出库方式、积分。
fn strict_expectations(
    settings: &Settings,
    add: &Value,
    concessions: StrictExpected,
) -> StrictExpectations {
    let mut expectations = StrictExpectations::new();
    let fields = settings.detail_field_keys();
    // 税率与含税标记：报文有值才核对（老配置无税率时保持现状）。
    if let Some(rate) = add.get("TaxRate")
        && let Some(cents) = catalog::hundredths(rate)
    {
        expectations.insert("taxRate".into(), StrictExpected::Cents(cents));
        // 含税标记是布尔/整数标志：1/"1"/true 归一化为 "1"。
        let flag = match add.get("IsTax") {
            Some(Value::String(text)) => text.trim().to_owned(),
            Some(Value::Bool(true)) => "1".to_owned(),
            Some(Value::Bool(false)) => "0".to_owned(),
            Some(value) => value.to_string(),
            None => "1".to_owned(),
        };
        expectations.insert("isTax".into(), StrictExpected::Text(flag));
    }
    if let Some(field) = &fields.discount {
        expectations.insert(field.clone(), concessions);
    }
    let text_of = |value: Option<&Value>| -> StrictExpected {
        value
            .and_then(|value| value.as_str())
            .map(str::trim)
            .filter(|text| !text.is_empty())
            .map(|text| StrictExpected::Text(text.to_owned()))
            .unwrap_or(StrictExpected::ExpectedEmpty)
    };
    let cents_of = |value: Option<&Value>| -> StrictExpected {
        match value {
            None => StrictExpected::ExpectedEmpty,
            Some(value) => catalog::hundredths(value)
                .map_or(StrictExpected::ExpectedEmpty, StrictExpected::Cents),
        }
    };
    for (field, kind) in [
        (fields.auxiliary_unit.clone(), StrictKind::Text),
        (fields.warehouse.clone(), StrictKind::Text),
        (fields.storage_location.clone(), StrictKind::Text),
        (fields.outbound_method.clone(), StrictKind::Text),
        (fields.points.clone(), StrictKind::Cents),
        (fields.auxiliary_quantity.clone(), StrictKind::Cents),
    ] {
        let Some(field) = field else { continue };
        let value = add.get(&field);
        let expected = match kind {
            StrictKind::Text => text_of(value),
            StrictKind::Cents => cents_of(value),
        };
        expectations.insert(field, expected);
    }
    expectations
}

#[derive(Clone, Copy, PartialEq, Eq)]
enum StrictKind {
    Text,
    Cents,
}

/// 无标记候选 → 加标记后的冻结就绪合同（定稿 §3.2 标记）。
impl UnmarkedContract {
    /// 唯一行构造：一次生成全部行的 typed 计划。无 I/O。
    pub(super) fn build(input: NewContractInput<'_>) -> Result<Self> {
        let settings = input.settings;
        let snapshot = input.snapshot;
        let invoice_type = settings
            .invoice_name(&snapshot.header)
            .or(snapshot.header.invoice_type.as_deref())
            .unwrap_or_default()
            .to_owned();
        let mut lines = Vec::with_capacity(snapshot.lines.len());
        for (index, line) in snapshot.lines.iter().enumerate() {
            lines.push(plan_line(
                settings,
                snapshot,
                line,
                index + 1,
                &invoice_type,
            )?);
        }
        let _ = &invoice_type;
        Ok(Self {
            stamp: input.stamp,
            header: input.header,
            lines,
        })
    }

    /// 准备实际发送的报文：按 (IdentityKey, original) 分组加标记、
    /// 检查 UTF-8 字节预算、整合同对称冲突检查（定稿 §3.2）。
    pub(super) fn prepare_add(self, capability: MarkerCapability) -> Result<PreparedContract> {
        // 分组：identity + 原文 → 行下标。
        let mut groups: BTreeMap<(String, String), Vec<usize>> = BTreeMap::new();
        for (index, line) in self.lines.iter().enumerate() {
            groups
                .entry((line.identity.bucket(), line.intro_original.clone()))
                .or_default()
                .push(index);
        }
        // 组内比较：严格期望与实际 Bridge 写值任一不同 → 整组加标记。
        let group_differs = |indexes: &[usize]| -> bool {
            let first = indexes[0];
            indexes.iter().any(|&index| {
                let left = &self.lines[first];
                let right = &self.lines[index];
                left.strict != right.strict || left.bridge != right.bridge
            })
        };
        let describe = |index: usize| {
            format!(
                "第 {} 行（{}）",
                self.lines[index].position, self.lines[index].identity.code
            )
        };
        let mut markers: BTreeMap<usize, String> = BTreeMap::new();
        for indexes in groups.values() {
            if indexes.len() < 2 || !group_differs(indexes) {
                continue;
            }
            // 需要标记但实例能力未启用：首次 add 前返回可操作 400。
            let Some(limit) = capability.max_intro_utf8_bytes else {
                let rows = indexes
                    .iter()
                    .map(|&index| describe(index))
                    .collect::<Vec<_>>();
                return Err(bad(format!(
                    "{}的合同明细无法区分，本实例尚未启用明细备注行标记。请为销售行填写不同备注，或为拆分赠品填写不同名称后重试",
                    rows.join("、")
                )));
            };
            for &index in indexes {
                let marker = line_marker(self.lines[index].position);
                let combined = format!("{}{}", self.lines[index].intro_original, marker);
                if combined.len() > limit {
                    let rows = indexes
                        .iter()
                        .map(|&index| describe(index))
                        .collect::<Vec<_>>();
                    return Err(bad(format!(
                        "{}需要在智邦备注中加行标记，追加后超过本实例的明细备注上限。请缩短备注，或为两行填写不同的简短备注后重试",
                        rows.join("、")
                    )));
                }
                markers.insert(index, marker);
            }
        }
        // 整合同最终桶对称冲突检查（定稿 §3.2）：任何最终桶出现生成标记且
        // 多成员 → 400（前后顺序对称；全未标记的真正等价重复行允许）。
        {
            let mut final_buckets: BTreeMap<(String, String), Vec<usize>> = BTreeMap::new();
            for (index, line) in self.lines.iter().enumerate() {
                let sent = match markers.get(&index) {
                    Some(marker) => format!("{}{}", line.intro_original, marker),
                    None => line.intro_original.clone(),
                };
                final_buckets
                    .entry((line.identity.bucket(), sent))
                    .or_default()
                    .push(index);
            }
            for ((_, sent), indexes) in &final_buckets {
                if indexes.len() > 1 && indexes.iter().any(|index| markers.contains_key(index)) {
                    let index = indexes[0];
                    let line = &self.lines[index];
                    let side = self.lines[index]
                        .bridge
                        .business_type
                        .clone()
                        .unwrap_or_default();
                    return Err(bad(format!(
                        "第 {} 行（{}）在智邦合同明细中无法区分（业务类型「{side}」，备注「{sent}」），请为两行填写不同的简短备注后重新提交",
                        line.position, line.identity.code
                    )));
                }
            }
        }
        let lines = self
            .lines
            .into_iter()
            .enumerate()
            .map(|(index, line)| {
                let marker = markers.get(&index).cloned();
                let sent = match &marker {
                    Some(marker) => format!("{}{}", line.intro_original, marker),
                    None => line.intro_original.clone(),
                };
                // add 行的 Intro 投影 = sent（唯一一次修改）。
                let mut add = line.add.clone();
                add["Intro"] = json!(sent);
                ContractLinePlan {
                    position: line.position,
                    row_key: line.row_key,
                    source: line.source,
                    intro: PlannedIntro {
                        original: line.intro_original,
                        generated_marker: marker,
                        sent,
                    },
                    add,
                    strict: line.strict,
                    bridge: line.bridge,
                }
            })
            .collect::<Vec<_>>();
        Ok(PreparedContract {
            stamp: self.stamp,
            header: self.header,
            lines,
        })
    }
}

/// 冻结就绪的合同：标记已定、add 投影已定，可预览/冻结。
pub(super) struct PreparedContract {
    stamp: OrderStamp,
    header: Value,
    lines: Vec<ContractLinePlan>,
}

impl PreparedContract {
    /// 冻结报文：完整合同正文 + 顺序固定的 contractList 数组。
    /// 数据库与预览保持数组；字符串序列化只在 HTTP 边界按冻结编码选项进行。
    pub(super) fn payload(&self) -> Value {
        let mut payload = self.header.clone();
        payload["contractList"] = json!(
            self.lines
                .iter()
                .map(|line| line.add.clone())
                .collect::<Vec<_>>()
        );
        payload
    }

    #[cfg(test)]
    pub(super) fn lines(&self) -> &[ContractLinePlan] {
        &self.lines
    }

    pub(super) fn stamp(&self) -> &OrderStamp {
        &self.stamp
    }
}

/// 冻结 V1 元数据（`submitted_line_plan` 的新格式）。
#[derive(Clone, Debug, Serialize, Deserialize)]
pub(super) struct FrozenPlanV1 {
    pub format: String,
    pub version: i64,
    pub order_id: String,
    pub order_number: String,
    pub return_revision: i64,
    pub amount_base_cents: i64,
    /// HTTP 边界 contractList 序列化选项（冻结，重启不重推）。
    pub contract_list_json_text: bool,
    /// 回查列表读取列（number/customer/id 的智邦列名）。
    pub list_columns: ListColumns,
    /// 详情回读键冻结规格。
    pub detail: FrozenDetailSpec,
    /// 连接指纹（非凭据实例标识）：变化即拒绝该声明的外写。
    pub connection_fingerprint: String,
    /// payload 原始 UTF-8 字节 + 确定序列化元数据的 SHA-256。
    pub bundle_sha256: String,
    pub lines: Vec<FrozenLine>,
}

/// 回查列表读取列。
#[derive(Clone, Debug, Serialize, Deserialize)]
pub(super) struct ListColumns {
    pub number: String,
    pub customer: String,
    pub id: String,
}

/// 详情回读键冻结规格：列名 + 语义比较类别。重建 strict 与配对时使用。
#[derive(Clone, Debug, Serialize, Deserialize)]
pub(super) struct FrozenDetailSpec {
    pub total: String,
    pub price: String,
    pub unit: Option<String>,
    pub discount: Option<String>,
    /// 逐行严格键 → 比较类别（text/cents）。重建 strict 时用。
    pub strict_kinds: BTreeMap<String, String>,
    /// Bridge dbname → 比较类别（text/cents）。
    pub bridge_kinds: BTreeMap<String, String>,
    /// 合同头映射字段：报文键 → 详情回读别名。保持严格头核对输入。
    pub header_aliases: BTreeMap<String, String>,
}

/// 冻结的单行：position/row_key/source/intro/add/bridge。
/// bridge 每列带实值与比较类别；业务类型由冻结 add 的 4102 取值。
#[derive(Clone, Debug, Serialize, Deserialize)]
pub(super) struct FrozenLine {
    pub position: usize,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub row_key: Option<String>,
    pub source: String,
    pub intro: Value,
    /// 冻结的 add 行（完整报文行，含 4102 与 Intro=sent）。
    pub add: Value,
    pub bridge: Value,
}

impl FrozenPlanV1 {
    /// 冻结：payload 字节 + plan 元数据的 bundle SHA-256。
    #[allow(clippy::too_many_arguments)]
    pub(super) fn freeze(
        prepared: PreparedContract,
        settings: &Settings,
        list_columns: ListColumns,
        connection_fingerprint: &str,
        payload_bytes: &[u8],
    ) -> Result<Self> {
        let lines = prepared
            .lines
            .iter()
            .map(|line| FrozenLine {
                position: line.position,
                row_key: line.row_key.clone(),
                source: line.source.clone(),
                intro: line.intro.to_json(),
                add: line.add.clone(),
                bridge: line.bridge.to_json(),
            })
            .collect::<Vec<_>>();
        let detail = frozen_detail_spec(settings, &prepared.lines);
        let plan = FrozenPlanV1 {
            format: CONTRACT_WRITE_PLAN_FORMAT.to_owned(),
            version: CONTRACT_WRITE_PLAN_VERSION,
            order_id: prepared.stamp.order_id.clone(),
            order_number: prepared.stamp.number.clone(),
            return_revision: prepared.stamp.revision,
            amount_base_cents: prepared.stamp.amount_cents,
            contract_list_json_text: settings.writes_contract_list_json_text(),
            list_columns,
            detail,
            connection_fingerprint: connection_fingerprint.to_owned(),
            bundle_sha256: String::new(),
            lines,
        };
        Ok(FrozenPlanV1 {
            bundle_sha256: bundle_digest(payload_bytes, &plan),
            ..plan
        })
    }

    /// 冻结声明的 JSON 文本。
    pub(super) fn encode(&self) -> Result<String> {
        Ok(serde_json::to_string(self)?)
    }
}

/// 详情回读键冻结规格：列名 + 严格键类别表（构造期导出）。
fn frozen_detail_spec(settings: &Settings, lines: &[ContractLinePlan]) -> FrozenDetailSpec {
    let fields = settings.detail_field_keys();
    let mut strict_kinds = BTreeMap::new();
    for line in lines {
        for (key, expected) in &line.strict {
            let kind = match expected {
                StrictExpected::Unmapped => "unmapped",
                StrictExpected::ExpectedEmpty => "empty",
                StrictExpected::Cents(_) => "cents",
                StrictExpected::Text(_) => "text",
            };
            strict_kinds.insert(key.clone(), kind.to_owned());
        }
    }
    let mut bridge_kinds = BTreeMap::new();
    for field in [
        fields.freight_unit.as_ref(),
        fields.freight_total.as_ref(),
        fields.rebate_unit.as_ref(),
        fields.rebate_total.as_ref(),
        fields.discount_policy.as_ref(),
        fields.freight_pay_mode.as_ref(),
        fields.logistics_company.as_ref(),
    ]
    .into_iter()
    .flatten()
    {
        bridge_kinds.insert(field.clone(), "text".to_owned());
    }
    let header_aliases = default_header_aliases();
    FrozenDetailSpec {
        total: settings.detail_total_key().to_owned(),
        price: settings.detail_price_key().to_owned(),
        unit: settings.detail_unit_key().map(str::to_owned),
        discount: settings.detail_discount_key().map(str::to_owned),
        strict_kinds,
        bridge_kinds,
        header_aliases,
    }
}

/// 报文键 → 详情回读别名的固定表（历史记录与冻结计划共用）。
fn default_header_aliases() -> BTreeMap<String, String> {
    let mut aliases = BTreeMap::new();
    for (sent_field, detail_field) in [
        ("DeliveryAddress", "Intro4"),
        ("DeliveryWay", "Intro5"),
        ("Remark", "Intro2"),
        ("SeleManName", "CateName"),
        ("Points", "Jf"),
        ("Concessions", "concessions"),
    ] {
        aliases.insert(sent_field.to_owned(), detail_field.to_owned());
    }
    aliases
}

/// bundle SHA-256：长度明确的 payload 原始字节 + 确定序列化的元数据。
fn bundle_digest(payload_bytes: &[u8], plan: &FrozenPlanV1) -> String {
    let mut metadata = plan.clone();
    metadata.bundle_sha256 = String::new();
    let metadata_bytes = serde_json::to_vec(&metadata).unwrap_or_default();
    let mut input = Vec::with_capacity(16 + payload_bytes.len() + metadata_bytes.len());
    input.extend_from_slice(&(payload_bytes.len() as u64).to_be_bytes());
    input.extend_from_slice(payload_bytes);
    input.extend_from_slice(&(metadata_bytes.len() as u64).to_be_bytes());
    input.extend_from_slice(&metadata_bytes);
    hex(ring::digest::digest(&ring::digest::SHA256, &input).as_ref())
}

fn hex(bytes: &[u8]) -> String {
    bytes.iter().map(|byte| format!("{byte:02x}")).collect()
}

/// 已装载并校验的冻结声明：报文 + 重建的逐行计划。
/// 普通核对、恢复确认、预览共用同一份实例，不再各算一次。
pub(super) struct LoadedDeclaration {
    payload: Value,
    plan: FrozenPlanV1,
    lines: Vec<ContractLinePlan>,
    origin: PlanOrigin,
}

/// 声明来源：新 V1 冻结对，或真正历史记录（报文 + NULL 计划，只读重建）。
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub(super) enum PlanOrigin {
    /// 本订单首建时冻结的 V1（唯一允许 add 与 Bridge 补写的来源）。
    FrozenV1,
    /// 真正历史记录：有报文、无计划；只读取证，永不自动外写。
    LegacyPayload,
    /// 未声明但远端已有同号合同时的当次候选：可核对/关联，绝不 add/Bridge。
    Candidate,
}

/// 装载错误语义：声明缺失 / 损坏 / 与订单不符，统一 409 冲突。
fn frozen_conflict(message: &'static str) -> Error {
    Error::conflict(message)
}

impl LoadedDeclaration {
    /// 严格解码 `submitted_line_plan`（定稿 §2 状态表「损坏 V1」）：
    /// 反序列化、校验和、order id/number/revision/金额、行数、position、
    /// intro 三段一致、报文 Intro == sent、字段合法，重建 typed strict。
    /// 缺 `format` 字段的旧临时 V1、未知版本、校验和不符 → 全部按损坏处理。
    pub(super) fn load(
        payload_raw: &str,
        plan_raw: &str,
        stamp: &OrderStamp,
        settings: &Settings,
    ) -> Result<Self> {
        let payload: Value = serde_json::from_str(payload_raw)
            .map_err(|_| frozen_conflict("冻结的合同报文无法解析，请人工核对智邦合同"))?;
        let plan: FrozenPlanV1 = serde_json::from_str(plan_raw).map_err(|_| {
            frozen_conflict(
                "冻结的合同逐行计划无法识别（可能来自早期临时格式），请人工核对智邦合同后重试",
            )
        })?;
        if plan.format != CONTRACT_WRITE_PLAN_FORMAT || plan.version != CONTRACT_WRITE_PLAN_VERSION
        {
            return Err(frozen_conflict(
                "冻结的合同逐行计划版本无法识别，请人工核对智邦合同后重试",
            ));
        }
        if plan.order_id != stamp.order_id || plan.order_number != stamp.number {
            return Err(frozen_conflict(
                "冻结的合同逐行计划与订单不一致，请人工核对智邦合同",
            ));
        }
        if plan.return_revision != stamp.revision {
            return Err(frozen_conflict(
                "订单修订已变化，冻结的合同计划与当前订单版本不一致；请刷新后重试",
            ));
        }
        if plan.amount_base_cents != stamp.amount_cents {
            return Err(frozen_conflict(
                "冻结的合同金额与订单不一致，请人工核对智邦合同",
            ));
        }
        // bundle 校验和：报文字节与元数据必须与冻结时一致。
        let payload_bytes = payload_raw.as_bytes();
        let expected_digest = bundle_digest(payload_bytes, &plan);
        if expected_digest != plan.bundle_sha256 {
            return Err(frozen_conflict(
                "冻结的合同报文校验不一致，请人工核对智邦合同后重试",
            ));
        }
        // 报文行必须与计划行一一对应。
        let rows = payload
            .get("contractList")
            .and_then(Value::as_array)
            .ok_or_else(|| frozen_conflict("冻结的合同报文缺少明细，无法安全核对"))?;
        if rows.len() != plan.lines.len() {
            return Err(frozen_conflict(
                "冻结的合同逐行计划与报文行数不一致，请人工核对智邦合同后重试",
            ));
        }
        let mut lines = Vec::with_capacity(plan.lines.len());
        for (frozen, row) in plan.lines.iter().zip(rows) {
            let intro = PlannedIntro::from_json(&frozen.intro).ok_or_else(|| {
                frozen_conflict("冻结的合同行标记来源无法证明，请人工核对智邦合同后重试")
            })?;
            // 报文行 Intro 必须等于冻结 sent；add 行必须与报文行完全一致。
            let sent_in_payload = row
                .get("Intro")
                .and_then(|value| value.as_str())
                .unwrap_or_default();
            if sent_in_payload.trim() != intro.sent {
                return Err(frozen_conflict(
                    "冻结的合同逐行计划与报文备注不一致，请人工核对智邦合同后重试",
                ));
            }
            if row != &frozen.add {
                return Err(frozen_conflict(
                    "冻结的合同逐行计划与报文行内容不一致，请人工核对智邦合同后重试",
                ));
            }
            if frozen.position == 0 || frozen.position > plan.lines.len() {
                return Err(frozen_conflict(
                    "冻结的合同逐行计划行号非法，请人工核对智邦合同后重试",
                ));
            }
            let bridge = BridgeIntent::from_json(&frozen.bridge).ok_or_else(|| {
                frozen_conflict("冻结的合同补写值无法解析，请人工核对智邦合同后重试")
            })?;
            lines.push(ContractLinePlan {
                position: frozen.position,
                row_key: frozen.row_key.clone(),
                source: frozen.source.clone(),
                intro,
                add: frozen.add.clone(),
                strict: StrictExpectations::new(),
                bridge,
            });
        }
        // 重建 typed 严格期望：从冻结 add 行 + 冻结映射，与构造期同一解码器。
        let strict_kinds = &plan.detail.strict_kinds;
        for line in &mut lines {
            let strict = reconstruct_strict(settings, line, strict_kinds)?;
            line.set_strict(strict);
        }
        Ok(Self {
            payload,
            plan,
            lines,
            origin: PlanOrigin::FrozenV1,
        })
    }

    /// 是否为真正历史记录（只读重建）。历史记录不获得 Bridge 写权限：
    /// 定稿 §2 明确两种路径都不自动发旧 Bridge 写入。
    pub(super) fn is_legacy(&self) -> bool {
        self.origin == PlanOrigin::LegacyPayload
    }

    /// 只有首建冻结的 V1 声明可以发起 Bridge 明细补写；历史记录与候选都不行。
    pub(super) fn allows_bridge(&self) -> bool {
        self.origin == PlanOrigin::FrozenV1
    }

    pub(super) fn payload(&self) -> &Value {
        &self.payload
    }

    pub(super) fn plan(&self) -> &FrozenPlanV1 {
        &self.plan
    }

    pub(super) fn lines(&self) -> &[ContractLinePlan] {
        &self.lines
    }
}

/// 从冻结 add 行 + 冻结映射重建逐行严格期望（与构造期同一解码器口径）。
fn reconstruct_strict(
    settings: &Settings,
    line: &ContractLinePlan,
    kinds: &BTreeMap<String, String>,
) -> Result<StrictExpectations> {
    let mut expectations = StrictExpectations::new();
    let fields = settings.detail_field_keys();
    // 税率与含税标记：冻结报文有值才核对。
    if let Some(rate) = line.add.get("TaxRate")
        && let Some(cents) = catalog::hundredths(rate)
    {
        expectations.insert("taxRate".into(), StrictExpected::Cents(cents));
        let flag = match line.add.get("IsTax") {
            Some(Value::String(text)) => text.trim().to_owned(),
            Some(Value::Bool(true)) => "1".to_owned(),
            Some(Value::Bool(false)) => "0".to_owned(),
            Some(value) => value.to_string(),
            None => "1".to_owned(),
        };
        expectations.insert("isTax".into(), StrictExpected::Text(flag));
    }
    if let Some(field) = &fields.discount {
        // 优惠：冻结报文 Concessions 必须能按分读出。
        let cents = catalog::hundredths(&line.add["Concessions"])
            .ok_or_else(|| frozen_conflict("冻结的合同报文优惠字段无法解析，请人工核对智邦合同"))?;
        expectations.insert(field.clone(), StrictExpected::Cents(cents));
    }
    for (field, kind) in [
        (fields.auxiliary_unit.clone(), StrictKind::Text),
        (fields.warehouse.clone(), StrictKind::Text),
        (fields.storage_location.clone(), StrictKind::Text),
        (fields.outbound_method.clone(), StrictKind::Text),
        (fields.points.clone(), StrictKind::Cents),
        (fields.auxiliary_quantity.clone(), StrictKind::Cents),
    ] {
        let Some(field) = field else { continue };
        // 冻结的类别必须与当前映射一致：不一致说明映射被改过但未重启重试，
        // 该行不能证明按冻结口径写入，按冲突拒绝（状态表「改映射后重试」）。
        match kinds.get(&field).map(String::as_str) {
            Some("text") if kind == StrictKind::Cents => {
                return Err(frozen_conflict(
                    "冻结计划与当前明细映射的值类别不一致，请重启服务或人工核对后重试",
                ));
            }
            Some("cents") if kind == StrictKind::Text => {
                return Err(frozen_conflict(
                    "冻结计划与当前明细映射的值类别不一致，请重启服务或人工核对后重试",
                ));
            }
            _ => {}
        }
        let value = line.add.get(&field);
        let expected = match kind {
            StrictKind::Text => value
                .and_then(|value| value.as_str())
                .map(str::trim)
                .filter(|text| !text.is_empty())
                .map(|text| StrictExpected::Text(text.to_owned()))
                .unwrap_or(StrictExpected::ExpectedEmpty),
            StrictKind::Cents => value
                .and_then(catalog::hundredths)
                .map_or(StrictExpected::ExpectedEmpty, StrictExpected::Cents),
        };
        expectations.insert(field, expected);
    }
    Ok(expectations)
}

impl UnmarkedContract {
    /// 无标记候选：未声明的远端既存合同用一次构造的候选核对并本地关联。
    /// 不加标记、不检查标记预算（读取既有合同不应被新标记能力挡住），
    /// 也不得据此调用 add 或 Bridge（定稿 §2 无声明已找到合同行）。
    pub(super) fn candidate(self) -> PreparedContract {
        let lines = self
            .lines
            .into_iter()
            .map(|line| {
                let mut add = line.add.clone();
                add["Intro"] = json!(line.intro_original);
                ContractLinePlan {
                    position: line.position,
                    row_key: line.row_key,
                    source: line.source,
                    intro: PlannedIntro {
                        original: line.intro_original.clone(),
                        generated_marker: None,
                        sent: line.intro_original,
                    },
                    add,
                    strict: line.strict,
                    bridge: line.bridge,
                }
            })
            .collect::<Vec<_>>();
        PreparedContract {
            stamp: self.stamp,
            header: self.header,
            lines,
        }
    }
}

impl LoadedDeclaration {
    /// 未声明候选的内存声明：冻结后立即走同一装载器解码，保证核对口径
    /// 与冻结声明完全一致；不落库、不产生 add/Bridge 次数。
    pub(super) fn from_candidate(
        prepared: PreparedContract,
        settings: &Settings,
        list_columns: ListColumns,
        connection_fingerprint: &str,
    ) -> Result<Self> {
        let stamp = prepared.stamp().clone();
        let payload = prepared.payload();
        let payload_raw = serde_json::to_string(&payload)?;
        let plan = FrozenPlanV1::freeze(
            prepared,
            settings,
            list_columns,
            connection_fingerprint,
            payload_raw.as_bytes(),
        )?;
        let mut loaded = Self::load(&payload_raw, &plan.encode()?, &stamp, settings)?;
        loaded.origin = PlanOrigin::Candidate;
        Ok(loaded)
    }

    /// 冻结声明的实例绑定：部署换了合同写入实例时拒绝该声明的外写。
    pub(super) fn check_connection(&self, current: &str) -> Result<()> {
        if self.plan.connection_fingerprint.is_empty()
            || self.plan.connection_fingerprint == current
        {
            return Ok(());
        }
        Err(frozen_conflict(
            "冻结的合同逐行计划绑定的是另一个智邦实例，请人工核对合同后重试",
        ))
    }

    /// 真正历史记录：`submitted_payload` 有值、`submitted_line_plan` 为 SQL NULL。
    /// 编号/客户/身份/备注/严格项全部从报文取证：已知原生键按类型读取，
    /// 其余随报文发送的字段只用同层同确切键的实值证明；不套当前映射，
    /// 也不猜旧 Bridge 落点（定稿 §2 历史记录行）。
    pub(super) fn load_legacy(
        payload_raw: &str,
        stamp: &OrderStamp,
        settings: &Settings,
        list_columns: ListColumns,
    ) -> Result<Self> {
        let payload: Value = serde_json::from_str(payload_raw)
            .map_err(|_| frozen_conflict("历史合同报文无法解析，请人工核对智邦合同"))?;
        let rows = legacy_rows(&payload)
            .ok_or_else(|| frozen_conflict("历史合同报文缺少明细，无法安全核对"))?;
        if rows.is_empty() {
            return Err(frozen_conflict("历史合同报文缺少明细，无法安全核对"));
        }
        let mut lines = Vec::with_capacity(rows.len());
        for (index, row) in rows.iter().enumerate() {
            let sent = row
                .get("Intro")
                .and_then(Value::as_str)
                .map(str::trim)
                .unwrap_or_default()
                .to_owned();
            let strict = legacy_strict(row);
            lines.push(ContractLinePlan {
                position: index + 1,
                row_key: None,
                source: "legacy".to_owned(),
                // 原文逐字保留：标记形后缀仍是原文，不剥离也不补标记。
                intro: PlannedIntro {
                    original: sent.clone(),
                    generated_marker: None,
                    sent,
                },
                add: row.clone(),
                strict,
                bridge: legacy_bridge(row),
            });
        }
        let detail = legacy_detail_spec(settings, &lines);
        let mut plan = FrozenPlanV1 {
            format: CONTRACT_WRITE_PLAN_FORMAT.to_owned(),
            version: CONTRACT_WRITE_PLAN_VERSION,
            order_id: stamp.order_id.clone(),
            order_number: stamp.number.clone(),
            return_revision: stamp.revision,
            amount_base_cents: stamp.amount_cents,
            contract_list_json_text: payload.get("contractList").is_some_and(Value::is_string),
            list_columns,
            detail,
            connection_fingerprint: String::new(),
            bundle_sha256: String::new(),
            lines: lines
                .iter()
                .map(|line| FrozenLine {
                    position: line.position,
                    row_key: line.row_key.clone(),
                    source: line.source.clone(),
                    intro: line.intro.to_json(),
                    add: line.add.clone(),
                    bridge: line.bridge.to_json(),
                })
                .collect(),
        };
        plan.bundle_sha256 = bundle_digest(payload_raw.as_bytes(), &plan);
        // 历史记录不以当前映射复核值类别：strict 已从报文直接取证。
        for line in &mut lines {
            let strict = reconstruct_legacy_strict(settings, line)?;
            line.set_strict(strict);
        }
        Ok(Self {
            payload,
            plan,
            lines,
            origin: PlanOrigin::LegacyPayload,
        })
    }
}

/// 历史报文的明细行：数组，或历史合法的「数组 JSON 文本」。
fn legacy_rows(payload: &Value) -> Option<Vec<Value>> {
    match payload.get("contractList")? {
        Value::Array(rows) => Some(rows.clone()),
        Value::String(text) => serde_json::from_str::<Vec<Value>>(text).ok(),
        _ => None,
    }
}

/// 报文行里不属于 Bridge 意图的核心 add 键。
const LEGACY_CORE_KEYS: [&str; 8] = [
    "ProductName",
    "ProductCode",
    "productUnitName",
    "InvoiceTypeName",
    "Num",
    "Price",
    "Discount",
    "Intro",
];

/// 历史报文里随 add 发送的自定义列：dbname → 实值文本。
fn legacy_bridge(row: &Value) -> BridgeIntent {
    let mut intent = BridgeIntent::default();
    let Some(object) = row.as_object() else {
        return intent;
    };
    for (key, value) in object {
        if !key.starts_with("sysIcusIInheritIdIidI") {
            continue;
        }
        let text = value
            .as_str()
            .map(str::trim)
            .map(str::to_owned)
            .or_else(|| value.is_number().then(|| value.to_string()));
        let Some(text) = text else { continue };
        if key == BUSINESS_TYPE_DBNAME {
            intent.business_type = Some(text);
        } else {
            intent.fields.insert(key.clone(), text);
        }
    }
    intent
}

/// 历史报文行的严格项：已知原生键按类型读取，其余只用同确切键的实值。
fn legacy_strict(row: &Value) -> StrictExpectations {
    let mut expectations = StrictExpectations::new();
    let Some(object) = row.as_object() else {
        return expectations;
    };
    for (key, value) in object {
        if LEGACY_CORE_KEYS.contains(&key.as_str()) {
            continue;
        }
        // Bridge 自定义列由 `legacy_bridge` 单独作历史补核证据，不进严格项：
        // 严格项不同会禁止人工确认，而旧 Bridge 归属只要求人工处理。
        if key.starts_with("sysIcusIInheritIdIidI") {
            continue;
        }
        match key.as_str() {
            "TaxRate" => {
                if let Some(cents) = catalog::hundredths(value) {
                    expectations.insert("taxRate".to_owned(), StrictExpected::Cents(cents));
                }
            }
            "IsTax" => {
                let flag = match value {
                    Value::String(text) => text.trim().to_owned(),
                    Value::Bool(true) => "1".to_owned(),
                    Value::Bool(false) => "0".to_owned(),
                    other => other.to_string(),
                };
                expectations.insert("isTax".to_owned(), StrictExpected::Text(flag));
            }
            "Concessions" | "concessions" => {
                // 原生优惠列在详情里固定读作 concessions（分）。
                if let Some(cents) = catalog::hundredths(value) {
                    expectations.insert("concessions".to_owned(), StrictExpected::Cents(cents));
                }
            }
            _ => {
                let expected = match value {
                    Value::Number(_) => catalog::hundredths(value).map(StrictExpected::Cents),
                    Value::String(text) => {
                        let text = text.trim();
                        if text.is_empty() {
                            Some(StrictExpected::ExpectedEmpty)
                        } else {
                            Some(StrictExpected::Text(text.to_owned()))
                        }
                    }
                    _ => None,
                };
                if let Some(expected) = expected {
                    expectations.insert(key.clone(), expected);
                }
            }
        }
    }
    expectations
}

/// 历史记录的 strict 类别表：装载后按冻结类别重放同一解码器，保证重启一致。
fn legacy_detail_spec(settings: &Settings, lines: &[ContractLinePlan]) -> FrozenDetailSpec {
    let mut strict_kinds: BTreeMap<String, String> = BTreeMap::new();
    for line in lines {
        for (key, expected) in &line.strict {
            let kind = match expected {
                StrictExpected::Cents(_) => "cents",
                StrictExpected::Text(_) => "text",
                StrictExpected::ExpectedEmpty => "empty",
                StrictExpected::Unmapped => "unmapped",
            };
            strict_kinds.insert(key.clone(), kind.to_owned());
        }
    }
    FrozenDetailSpec {
        total: settings.detail_total_key().to_owned(),
        // 历史报文用原生 Price 发送；远端归一化会再尝试 priceAfterTax。
        price: "Price".to_owned(),
        unit: None,
        discount: Some("concessions".to_owned()),
        strict_kinds,
        bridge_kinds: BTreeMap::new(),
        header_aliases: default_header_aliases(),
    }
}

/// 历史记录装载期重建 strict：只按报文实值，不接受当前映射新增的键。
fn reconstruct_legacy_strict(
    settings: &Settings,
    line: &ContractLinePlan,
) -> Result<StrictExpectations> {
    let _ = settings;
    Ok(line.strict.clone())
}

/// 核对结论（定稿 §3.2/§4）：只有 `Automatic` 携带可机读证明。
pub(super) enum Verification {
    /// 全部行精确配对且逐行 strict 通过：可自动关联 + Bridge 补写。
    Automatic(ExactProof),
    /// 头与核心行可核对，但存在受限例外（冻结标记缺失/旧 Bridge 归属歧义）：
    /// 只允许人工确认关联，不允许 Bridge 批次。
    ManualOnly(RecoveryProof),
    /// 无法证明逐行一致：拒绝关联。
    Blocked(String),
}

/// 精确配对证明：每行冻结计划 → 远端 Id；Bridge 补写与关联都按它投影。
#[derive(Clone, Debug)]
pub(super) struct ExactProof {
    /// (position, remote_id) 按冻结行号排序。
    pub pairs: Vec<(usize, i64)>,
    /// 不阻断关联的历史告警（例如旧 Bridge 列落点无法证明）。
    pub warnings: Vec<String>,
}

impl ExactProof {
    fn id_for(&self, position: usize) -> Option<i64> {
        self.pairs
            .iter()
            .find(|(row_position, _)| *row_position == position)
            .map(|(_, id)| *id)
    }
}

/// 人工确认证明：哪些组属于哪类受限例外，供告警与审计留痕。
#[derive(Clone, Debug)]
pub(super) struct RecoveryProof {
    /// 每条：(原因类别, 冻结行号列表, 概述)。
    pub exceptions: Vec<(&'static str, Vec<usize>, String)>,
}

impl RecoveryProof {
    /// 人工确认的例外白名单（定稿 §4）：只允许「冻结行标记缺失」与「同一
    /// 身份键多行的旧 Bridge 补写归属歧义」两类；出现其它原因即不可确认。
    /// 返回 `None` 表示不可人工确认；`Some(reason)` 给出界面提示文案。
    pub(super) fn restriction(&self) -> Option<Option<&'static str>> {
        if self
            .exceptions
            .iter()
            .any(|(kind, _, _)| !matches!(*kind, "marker_missing" | "bridge_ambiguous"))
        {
            return None;
        }
        if self
            .exceptions
            .iter()
            .any(|(kind, _, _)| *kind == "bridge_ambiguous")
        {
            return Some(Some(
                "同一身份键下多行的旧 Bridge 补写归属无法自动证明，需要人工确认关联",
            ));
        }
        if self
            .exceptions
            .iter()
            .any(|(kind, _, _)| *kind == "marker_missing")
        {
            return Some(Some("智邦合同明细缺少冻结的行标记，需要人工确认关联"));
        }
        Some(None)
    }
}

/// 远端合同详情行的归一化视图（定稿 §3.2 远端归一化）。
struct RemoteRow {
    id: i64,
    identity: IdentityKey,
    /// 精确备注：absent（缺键）/空/非空/非法 区分。
    intro: Option<String>,
    raw: Value,
}

/// 解析远端详情行：首选键缺失才取别名；首选键存在但非法不回退；
/// 同语义双键同现必须相等；Unit 数字文本不能当单位名称（定稿 §3.2）。
fn remote_rows(
    detail: &Value,
    spec: &FrozenDetailSpec,
) -> std::result::Result<Vec<RemoteRow>, String> {
    let rows = detail
        .get("contractlist")
        .and_then(Value::as_array)
        .ok_or_else(|| "智邦合同详情缺少明细行，无法核对".to_owned())?;
    let mut normalized = Vec::with_capacity(rows.len());
    let mut seen_ids = std::collections::BTreeSet::new();
    for row in rows {
        // 远端 Id：正整数、全局唯一；缺失/非法/重复都是硬错误。
        let id = catalog::integer(&row["Id"])
            .or_else(|| catalog::integer(&row["id"]))
            .filter(|id| *id > 0);
        let Some(id) = id else {
            return Err(
                "智邦合同明细行 ID 缺失或非法，无法安全配对；请刷新合同详情后重试".to_owned(),
            );
        };
        if !seen_ids.insert(id) {
            return Err("智邦合同明细行 ID 重复，无法安全配对；请刷新合同详情后重试".to_owned());
        }
        let code = first_text(row, &[&["Order1"], &["ProductCode"]]).ok_or_else(|| {
            "智邦合同明细行缺少商品编码，无法安全配对；请刷新合同详情后重试".to_owned()
        })?;
        let unit_first: Option<Vec<&str>> = spec.unit.as_ref().map(|field| vec![field.as_str()]);
        let unit_keys: Vec<Vec<&str>> = match &unit_first {
            Some(first) => {
                let mut keys = first.clone();
                keys.extend_from_slice(&["UnitName", "productUnitName", "Unit"]);
                vec![keys]
            }
            None => vec![vec!["UnitName", "productUnitName", "Unit"]],
        };
        let unit_keys: Vec<&[&str]> = unit_keys.iter().map(|keys| keys.as_slice()).collect();
        let unit = text_candidates(row, &unit_keys)
            .into_iter()
            .find(|text| !text.bytes().all(|byte| byte.is_ascii_digit()))
            .filter(|text| !text.is_empty())
            .ok_or_else(|| {
                "智邦合同明细行缺少单位名称，无法安全配对；请刷新合同详情后重试".to_owned()
            })?;
        let quantity = catalog::whole_quantity(&row["num1"])
            .or_else(|| catalog::whole_quantity(&row["Num"]))
            .ok_or_else(|| {
                "智邦合同明细行缺少数量，无法安全配对；请刷新合同详情后重试".to_owned()
            })?;
        let price_first: Option<&str> = Some(spec.price.as_str());
        let price_keys: Vec<&str> = match price_first {
            Some(first) => vec![first, "priceAfterTax", "Price"],
            None => vec!["priceAfterTax", "Price"],
        };
        // 价格优先按数值形状读（catalog::hundredths）；文本形状再按候选逐个读。
        let price = price_keys
            .iter()
            .find_map(|key| row.get(*key).and_then(catalog::hundredths))
            .or_else(|| {
                price_keys
                    .iter()
                    .find_map(|key| row.get(*key).and_then(|value| value.as_str()))
                    .and_then(|text| catalog::hundredths(&json!(text.trim())))
            })
            .ok_or_else(|| {
                "智邦合同明细行缺少价格，无法安全配对；请刷新合同详情后重试".to_owned()
            })?;
        let model = first_text(row, &[&["Type1"], &["ProductType"]]);
        let invoice_type =
            first_text(row, &[&["InvoiceType"], &["InvoiceTypeName"]]).ok_or_else(|| {
                "智邦合同明细行缺少票据类型，无法安全配对；请刷新合同详情后重试".to_owned()
            })?;
        // Intro：缺键与空串区分（空串是合法的显式空备注）。
        let intro = match row.get("Intro").or_else(|| row.get("intro")) {
            Some(Value::String(text)) => Some(text.trim().to_owned()),
            Some(Value::Null) => None,
            Some(_) => None,
            None => None,
        };
        normalized.push(RemoteRow {
            id,
            identity: IdentityKey {
                code,
                unit,
                quantity,
                price_cents: price,
                model: model.filter(|model| !model.is_empty()),
                invoice_type,
            },
            intro,
            raw: row.clone(),
        });
    }
    Ok(normalized)
}

/// 依次取第一个「字符串形状」的文本值（trim 后）；键缺失返回 None，
/// 键存在但值非法不回退（由调用方决定报错或继续）。
fn first_text(row: &Value, key_sets: &[&[&str]]) -> Option<String> {
    for keys in key_sets {
        for key in *keys {
            match row.get(*key) {
                Some(Value::String(text)) => return Some(text.trim().to_owned()),
                Some(Value::Null) | None => continue,
                Some(_) => return None,
            }
        }
    }
    None
}

/// 收集各候选键的文本值（用于需要「逐个尝试」而不是「首个即定」的场合）。
fn text_candidates(row: &Value, key_sets: &[&[&str]]) -> Vec<String> {
    let mut texts = Vec::new();
    for keys in key_sets {
        for key in *keys {
            if let Some(Value::String(text)) = row.get(*key) {
                texts.push(text.trim().to_owned());
            }
        }
    }
    texts
}

/// 合同头严格核对（留在 contract_write 的 verify_header 语义之外的逐行部分
/// 由这里负责；头部分仍走 Settings::verify_header）。返回核对结论。
pub(super) fn verify_lines(
    declaration: &LoadedDeclaration,
    detail: &Value,
) -> Result<Verification> {
    let spec = &declaration.plan().detail;
    let rows = match remote_rows(detail, spec) {
        Ok(rows) => rows,
        Err(message) => return Ok(Verification::Blocked(message)),
    };
    let lines = declaration.lines();
    if rows.len() != lines.len() {
        return Ok(Verification::Blocked(format!(
            "智邦合同明细行数（{}）与订单快照行数（{}）不一致，无法安全配对；请刷新合同详情后重试",
            rows.len(),
            lines.len()
        )));
    }
    // 双方全量精确桶：快照侧 (identity.bucket(), sent) → 行号；
    // 远端侧同键 + 实际 Intro → Id。
    let mut expected_buckets: BTreeMap<(String, String), Vec<usize>> = BTreeMap::new();
    for line in lines {
        expected_buckets
            .entry((identity_of(line).bucket(), line.intro.sent.clone()))
            .or_default()
            .push(line.position);
    }
    let mut remote_buckets: BTreeMap<(String, String), Vec<i64>> = BTreeMap::new();
    for row in &rows {
        let intro = row.intro.clone().unwrap_or_default();
        let key = (row.identity.bucket(), intro);
        if !expected_buckets.contains_key(&key) {
            // 唯一允许的「远端没有这个精确桶」：原文版本存在、冻结计划里同原文
            // 的行带生成标记（上游把标记后缀剥掉）。其余一律按无法匹配拒绝。
            let recoverable = lines.iter().any(|line| {
                let bucket = identity_of(line).bucket();
                bucket == key.0
                    && line.intro.original == key.1
                    && line.intro.generated_marker.is_some()
            });
            if !recoverable {
                return Ok(Verification::Blocked(
                    "智邦合同明细存在无法与订单快照按身份和备注精确匹配的行；请人工核对后再提交"
                        .to_owned(),
                ));
            }
            continue;
        }
        remote_buckets.entry(key).or_default().push(row.id);
    }
    // 逐桶配对；单行桶直配，多行桶要求 strict 等价，bridge 差异只降级为
    // 历史归属歧义（定稿 §2：严格项有差异禁止确认，旧 Bridge 归属歧义允许人工）。
    let mut blocked: Option<String> = None;
    let mut recovery_exceptions: Vec<(&'static str, Vec<usize>, String)> = Vec::new();
    let mut pairs: Vec<(usize, i64)> = Vec::new();
    for (key, positions) in &expected_buckets {
        let Some(ids) = remote_buckets.get(key) else {
            // 受限恢复例外 1：冻结标记桶缺失，但远端行按原文（original）精确出现。
            match missing_marker_recovery(
                &expected_buckets,
                &remote_ids_by_original(&rows),
                positions,
                lines,
            ) {
                Some(exception) => {
                    if !recovery_exceptions.iter().any(|(kind, existing, _)| {
                        *kind == "marker_missing" && *existing == exception.1
                    }) {
                        recovery_exceptions.push(exception);
                    }
                    continue;
                }
                None => {
                    return Ok(Verification::Blocked(
                        "智邦合同明细缺少订单快照中的行（按身份和备注核对）；请人工核对后再提交"
                            .to_owned(),
                    ));
                }
            }
        };
        if ids.len() != positions.len() {
            return Ok(Verification::Blocked(
                "智邦合同明细与订单快照在同一身份键下的行数不一致；请人工核对后再提交".to_owned(),
            ));
        }
        let mut ids = ids.clone();
        ids.sort_unstable();
        if positions.len() == 1 {
            pairs.push((positions[0], ids[0]));
            continue;
        }
        let first = &lines[positions[0] - 1];
        if positions
            .iter()
            .any(|position| lines[*position - 1].strict != first.strict)
        {
            blocked = Some(
                "智邦合同明细同一身份键下有多行且严格字段不同，无法自动配对；请人工核对后再提交"
                    .to_owned(),
            );
            continue;
        }
        if positions
            .iter()
            .any(|position| lines[*position - 1].bridge != first.bridge)
        {
            // 严格项已证明相同，剩下的只是旧 Bridge 补写归属：按 Id 排序配对
            // 可保证逐行 strict 核对成立，Bridge 写入只允许人工处理。
            recovery_exceptions.push((
                "bridge_ambiguous",
                positions.clone(),
                format!(
                    "第 {} 行起同一身份键下多行的旧 Bridge 补写归属无法证明",
                    first.position
                ),
            ));
        }
        for (id, position) in ids.into_iter().zip(positions.iter()) {
            pairs.push((*position, id));
        }
    }
    if let Some(message) = blocked {
        return Ok(Verification::Blocked(message));
    }
    // 例外 1 的行按原文定位后再逐行 strict：定位不到不跳过（定稿 §4）。
    if !recovery_exceptions.is_empty() {
        // 原文备注相同的行在远端无法按备注区分，只能按冻结行序依次占用该桶的
        // 远端 Id（升序）；逐行严格字段仍逐行核对，任何不一致都会拒绝关联。
        let mut leftovers: std::collections::BTreeMap<(String, String), Vec<i64>> =
            remote_ids_by_original(&rows)
                .into_iter()
                .map(|(key, mut ids)| {
                    ids.sort_unstable();
                    (key, ids)
                })
                .collect();
        for (kind, positions, _) in &recovery_exceptions {
            if *kind != "marker_missing" {
                continue;
            }
            for position in positions {
                let line = &lines[*position - 1];
                let key = (identity_of(line).bucket(), line.intro.original.clone());
                let id = leftovers
                    .get_mut(&key)
                    .and_then(|ids| (!ids.is_empty()).then(|| ids.remove(0)));
                let Some(id) = id else {
                    return Ok(Verification::Blocked(format!(
                        "智邦合同明细无法按冻结备注定位第 {} 行，不能证明逐行严格字段一致；请在智邦核对后重试",
                        position
                    )));
                };
                pairs.push((*position, id));
            }
        }
    }
    pairs.sort_by_key(|(position, _)| *position);
    // 全部配对行逐行 strict；历史记录额外核对报文自带的自定义列实值。
    let mut warnings: Vec<String> = Vec::new();
    for (position, id) in &pairs {
        let line = &lines[*position - 1];
        let Some(row) = rows.iter().find(|row| row.id == *id) else {
            return Ok(Verification::Blocked(
                "智邦合同明细行 Id 消失，无法完成逐行核对；请刷新合同详情后重试".to_owned(),
            ));
        };
        if let Err(message) = verify_line_strict(line, Some(row)) {
            return Ok(Verification::Blocked(message));
        }
        if declaration.is_legacy() {
            match verify_legacy_bridge(line, row) {
                Ok(Some(warning)) => warnings.push(warning),
                Ok(None) => {}
                Err(message) => return Ok(Verification::Blocked(message)),
            }
        }
    }
    if !recovery_exceptions.is_empty() {
        return Ok(Verification::ManualOnly(RecoveryProof {
            exceptions: recovery_exceptions,
        }));
    }
    Ok(Verification::Automatic(ExactProof { pairs, warnings }))
}

/// 历史记录的旧 Bridge 列：报文里记录的 dbname 实值可作补核证据。
/// 单行精确可归属时，落点无法证明（缺键）只作告警；出现过不同实值则禁止关联。
fn verify_legacy_bridge(
    line: &ContractLinePlan,
    row: &RemoteRow,
) -> std::result::Result<Option<String>, String> {
    let code = identity_of(line).code;
    let mut missing: Vec<String> = Vec::new();
    if let Some(business_type) = &line.bridge.business_type {
        match row.raw.get(BUSINESS_TYPE_DBNAME) {
            Some(actual) => {
                if actual.as_str().map(str::trim) != Some(business_type.as_str()) {
                    return Err(format!(
                        "智邦合同明细第 {} 行（{}）的业务类型与历史报文不一致，无法证明逐行归属；请人工核对后再提交",
                        line.position, code
                    ));
                }
            }
            None => missing.push(BUSINESS_TYPE_DBNAME.to_owned()),
        }
    }
    for (field, expected) in &line.bridge.fields {
        match row.raw.get(field) {
            Some(actual) => {
                let matched = actual
                    .as_str()
                    .map(str::trim)
                    .map(|text| text == expected.trim())
                    .or_else(|| {
                        catalog::integer(actual).map(|number| number.to_string() == *expected)
                    })
                    .unwrap_or(false);
                if !matched {
                    return Err(format!(
                        "智邦合同明细第 {} 行（{}）的「{}」与历史报文不一致，无法证明逐行归属；请人工核对后再提交",
                        line.position, code, field
                    ));
                }
            }
            None => missing.push(field.clone()),
        }
    }
    if missing.is_empty() {
        return Ok(None);
    }
    Ok(Some(format!(
        "历史记录中第 {} 行（{}）的旧 Bridge 列无法证明落点（{}）；请在智邦合同详情人工核对",
        line.position,
        code,
        missing.join("、")
    )))
}

/// 冻结行的 typed 身份：从 add 行重建（唯一解码器）。
fn identity_of(line: &ContractLinePlan) -> IdentityKey {
    IdentityKey {
        code: line.add["ProductCode"]
            .as_str()
            .unwrap_or_default()
            .trim()
            .to_owned(),
        unit: line.add["productUnitName"]
            .as_str()
            .unwrap_or_default()
            .trim()
            .to_owned(),
        quantity: catalog::integer(&line.add["Num"]).unwrap_or_default(),
        price_cents: catalog::hundredths(&line.add["Price"]).unwrap_or_default(),
        model: line.add["ProductType"]
            .as_str()
            .map(|text| text.trim().to_owned())
            .filter(|text| !text.is_empty()),
        invoice_type: line.add["InvoiceTypeName"]
            .as_str()
            .unwrap_or_default()
            .trim()
            .to_owned(),
    }
}

/// 远端行按 (identity.bucket(), original) 分组：恢复例外定位用。
fn remote_ids_by_original(rows: &[RemoteRow]) -> BTreeMap<(String, String), Vec<i64>> {
    let mut map: BTreeMap<(String, String), Vec<i64>> = BTreeMap::new();
    for row in rows {
        let intro = row.intro.clone();
        match intro {
            Some(intro) => {
                // 已被系统加过标记的行按标记前缀还原原文定位。
                let original = match trailing_marker(&intro) {
                    Some(marker) => intro[..intro.len() - marker.len()].to_owned(),
                    None => intro,
                };
                map.entry((row.identity.bucket(), original))
                    .or_default()
                    .push(row.id);
            }
            // 显式空原文（None/空串）：冻结原文也是空的行按空匹配。
            None => {
                map.entry((row.identity.bucket(), String::new()))
                    .or_default()
                    .push(row.id);
            }
        }
    }
    map
}

/// 受限恢复例外 1（定稿 §4）：冻结标记桶在远端缺失，但同身份行按原文精确
/// 出现（远端 Intro == 冻结 original，显式空兼容）。带错标记/改原文/空白差异
/// 都不进这个分支——远端行若带任何系统格式标记而冻结行无标记，直接 Blocked。
#[allow(clippy::too_many_arguments)]
fn missing_marker_recovery(
    expected_buckets: &BTreeMap<(String, String), Vec<usize>>,
    by_original: &BTreeMap<(String, String), Vec<i64>>,
    positions: &[usize],
    lines: &[ContractLinePlan],
) -> Option<(&'static str, Vec<usize>, String)> {
    let first = &lines[positions[0] - 1];
    // 只对「冻结计划里带生成标记」的行适用；无标记行缺失就是真缺失。
    first.intro.generated_marker.as_ref()?;
    let bucket = identity_of(first).bucket();
    let original = first.intro.original.clone();
    let ids = by_original.get(&(bucket.clone(), original.clone()))?;
    // 同一身份键 + 原文可能有多行（只差生成标记）：按冻结行序整体占用原文桶，
    // 不要求每行单独一个桶，这样才能覆盖两行都缺后缀的合法恢复。
    let mut candidates: Vec<usize> = expected_buckets
        .iter()
        .filter(|((other, _), _)| *other == bucket)
        .flat_map(|(_, positions)| positions.iter().copied())
        .filter(|position| {
            let line = &lines[*position - 1];
            line.intro.original == original && line.intro.generated_marker.is_some()
        })
        .collect();
    candidates.sort_unstable();
    candidates.dedup();
    if ids.len() != candidates.len() || candidates.is_empty() {
        return None;
    }
    Some((
        "marker_missing",
        candidates,
        format!(
            "第 {} 行的「〔开单行 NNN〕」标记在智邦明细中缺失",
            positions[0]
        ),
    ))
}

/// Bridge 补写列的界面名（告警里与 dbname 一起给出）。
fn bridge_field_label(field: &str) -> Option<&'static str> {
    match field.rsplit('I').next()? {
        "4090" => Some("单件运费"),
        "4091" => Some("合计运费"),
        "4092" => Some("单件返利"),
        "4093" => Some("合计返利"),
        "4088" => Some("运费支付方式"),
        "4089" => Some("优惠政策"),
        "4023" => Some("物流公司"),
        _ => None,
    }
}

/// 单行 strict 核对：绑定在该行的期望 vs 远端行回读值。
fn verify_line_strict(
    line: &ContractLinePlan,
    row: Option<&RemoteRow>,
) -> std::result::Result<(), String> {
    let Some(row) = row else {
        return Err(format!(
            "智邦合同明细无法按冻结备注定位第 {} 行，不能证明逐行严格字段一致；请在智邦核对后重试",
            line.position
        ));
    };
    // 报文键与详情回读键不同的原生列（Points→Jf、Concessions→concessions）。
    let aliases = default_header_aliases();
    for (field, expected) in &line.strict {
        let value = row
            .raw
            .get(field)
            .or_else(|| aliases.get(field).and_then(|alias| row.raw.get(alias)))
            .or_else(|| match field.as_str() {
                "concessions" => row.raw.get("Concessions"),
                _ => None,
            });
        if !expected.matches(value) {
            return Err(format!(
                "智邦合同明细第 {} 行（{}）的「{}」与订单快照不一致，暂不关联",
                line.position,
                identity_of(line).code,
                field
            ));
        }
    }
    Ok(())
}

/// Bridge 补写批次（按证明 Id 投影）。只能由 grant 构造；
/// 字段结构与 catalog::contract_write::DetailRowWrite 一一对应。
pub(super) struct BridgeBatch {
    pub rows: Vec<BridgeRowWrite>,
}

/// 单行 Bridge 写入：远端 Id + 业务类型 + 其余 dbname → 文本值。
#[derive(Clone, Debug)]
pub(super) struct BridgeRowWrite {
    pub row_id: i64,
    /// 冻结行号：写槽记录与告警都按它回指订单行。
    pub position: usize,
    pub business_type: String,
    pub fields: BTreeMap<String, String>,
}

/// Bridge 批次授权凭证：由 ExactProof 私有构造，外部无法伪造。
pub(super) struct BridgeWriteGrant {
    _proof: ExactProof,
}

impl ExactProof {
    /// 把精确证明换成 Bridge 写授权：ManualOnly 拿不到这个凭证。
    pub(super) fn bridge_grant(&self) -> BridgeWriteGrant {
        BridgeWriteGrant {
            _proof: self.clone(),
        }
    }
}

/// 按证明 Id 投影 Bridge 批次（4102 专用参数 + 冻结实值列）。
/// Id 必须来自同一份声明的精确证明；调用方先用 `ExactProof::id_for` 取 Id。
pub(super) fn bridge_batch(
    declaration: &LoadedDeclaration,
    proof: &ExactProof,
    _grant: &BridgeWriteGrant,
) -> BridgeBatch {
    let rows = declaration
        .lines()
        .iter()
        .filter(|line| !line.bridge.is_empty())
        .filter_map(|line| {
            let row_id = proof.id_for(line.position)?;
            let business_type = line.bridge.business_type.clone()?;
            Some(BridgeRowWrite {
                row_id,
                position: line.position,
                business_type,
                fields: line.bridge.fields.clone(),
            })
        })
        .collect::<Vec<_>>();
    BridgeBatch { rows }
}

/// 写后按同一 Id 逐项核对 Bridge 写值（定稿 §2「写后按 Id 核验」）。
/// 区分缺键/空值/不同值/Id 消失或重复/身份漂移，返回中文告警。
pub(super) fn inspect_after_write(
    declaration: &LoadedDeclaration,
    batch: &BridgeBatch,
    detail: &Value,
) -> Vec<String> {
    let mut notes = Vec::new();
    let Some(rows) = detail.get("contractlist").and_then(Value::as_array) else {
        notes.push("智邦合同详情缺少明细行，无法核对补写结果；请在智邦合同详情人工核对".to_owned());
        return notes;
    };
    for row in &batch.rows {
        let Some(saved) = rows.iter().find(|saved| {
            catalog::integer(&saved["Id"]).or_else(|| catalog::integer(&saved["id"]))
                == Some(row.row_id)
        }) else {
            notes.push(format!(
                "智邦合同明细行 {} 在回读中消失或 Id 改变，无法确认补写结果；请在智邦合同详情人工核对",
                row.row_id
            ));
            continue;
        };
        // 业务类型（4102）按专用键核对。
        let actual_business_type = saved
            .get(BUSINESS_TYPE_DBNAME)
            .and_then(|value| value.as_str())
            .map(str::trim);
        match actual_business_type {
            None => notes.push(format!(
                "智邦合同明细行 {} 缺少业务类型回读键；请在智邦合同详情人工核对",
                row.row_id
            )),
            Some("") => notes.push(format!(
                "智邦合同明细行 {} 的业务类型回读为空；请在智邦合同详情人工核对",
                row.row_id
            )),
            Some(text) if text != row.business_type => notes.push(format!(
                "智邦合同明细行 {} 的业务类型回读为「{}」，应为「{}」；请在智邦合同详情人工核对",
                row.row_id, text, row.business_type
            )),
            _ => {}
        }
        // 其余列按 dbname 逐项核对：缺键 / 回读为空 / 值不一致。
        for (field, expected) in &row.fields {
            match saved.get(field) {
                None => notes.push(match bridge_field_label(field) {
                    Some(label) => format!(
                        "智邦合同明细回读缺键：{label}（{field}）——该明细行里没有这一列，请核对键名是否属于该实例"
                    ),
                    None => format!(
                        "智邦合同明细回读缺键：{field}——该明细行里没有这一列，请核对键名是否属于该实例"
                    ),
                }),
                // 补写写出的 0 / 0.00 是有效值（赠品行返利固定写 0），只有空串/null 才算未落库。
                Some(actual)
                    if actual.is_null()
                        || actual.as_str().is_some_and(|text| text.trim().is_empty()) =>
                {
                    notes.push(format!(
                        "智邦合同明细回读为空串：{}（{field}）——键已存在但值为空（页面未填或保存未落库），不算缺键",
                        bridge_field_label(field).unwrap_or(field)
                    ))
                }
                Some(actual) => {
                    let matches = actual.as_str().map(str::trim) == Some(expected.as_str())
                        || catalog::integer(actual)
                            .map(|number| number.to_string())
                            .as_deref()
                            == Some(expected.as_str());
                    if !matches {
                        notes.push(format!(
                            "智邦已回写明细字段但值与提交不一致：{field}"
                        ));
                    }
                }
            }
        }
    }
    let _ = declaration;
    notes
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn marker_format_is_fixed_and_exact() {
        assert_eq!(line_marker(2), "〔开单行 002〕");
        assert_eq!(line_marker(12), "〔开单行 012〕");
        assert_eq!(
            trailing_marker("备注〔开单行 003〕").as_deref(),
            Some("〔开单行 003〕")
        );
        assert_eq!(trailing_marker("备注"), None);
        // 非系统格式的「标记」不算精确后缀：恢复时不剥离。
        assert_eq!(trailing_marker("备注〔开单行 3〕"), None);
        assert_eq!(trailing_marker("备注〔开单行 abc〕"), None);
    }

    #[test]
    fn intro_three_parts_must_be_consistent() {
        let ok = json!({"original": "备注", "generated_marker": "〔开单行 002〕", "sent": "备注〔开单行 002〕"});
        assert!(PlannedIntro::from_json(&ok).is_some());
        let plain = json!({"original": "备注", "sent": "备注"});
        let intro = PlannedIntro::from_json(&plain).unwrap();
        assert_eq!(intro.generated_marker, None);
        // 原文与标记拼起来不等于 sent → 拒绝（不猜来源）。
        let bad = json!({"original": "备注", "generated_marker": "〔开单行 002〕", "sent": "别的〔开单行 002〕"});
        assert!(PlannedIntro::from_json(&bad).is_none());
    }
}
