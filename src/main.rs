mod accounts;
mod audit;
mod auth;
mod base_quantity;
mod catalog;
mod contract_write;
mod default_rules;
mod directory;
mod drafts;
mod freight;
mod fulfillment;
mod launch;
mod manual;
mod manual_terms;
mod policy_import;
mod policy_remarks;
mod price_schemes;
mod rebate_gift_rules;
mod rebate_types;
use auth::{Auth, Identity};
mod reports;
mod rules;
#[cfg(test)]
mod tests;
mod zhibang_settings;

use axum::{
    Json, Router,
    extract::{FromRef, Path, Query, Request, State},
    http::{HeaderValue, StatusCode, header},
    middleware::Next,
    response::{IntoResponse, Response},
    routing::{get, post},
};
use catalog::Catalog;
use chrono::{FixedOffset, Utc};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use sqlx::{FromRow, SqliteConnection, SqlitePool, sqlite::SqliteConnectOptions};
use std::{
    net::{IpAddr, Ipv4Addr},
    path::PathBuf,
    time::Duration,
};
use tower_http::services::ServeDir;
use uuid::Uuid;

/// 行级错误：试算/提交被拒绝时指出具体明细行，供前端定位。
/// `index` 是 `items` 数组下标（从 0 开始），`code` 供程序分支，`message` 是中文提示。
#[derive(Clone, Debug, Serialize, Deserialize, PartialEq)]
struct LineError {
    index: usize,
    product_id: i64,
    code: String,
    message: String,
}

impl LineError {
    fn new(index: usize, product_id: i64, code: &str, message: &str) -> Self {
        Self {
            index,
            product_id,
            code: code.to_owned(),
            message: message.to_owned(),
        }
    }
}

/// 错误正文：`message` 保持旧前端使用的顶层 `error` 字段语义，
/// `line_errors` 补充行级定位（空数组不输出）。
#[derive(Debug, Default)]
struct ErrorDetails {
    message: String,
    line_errors: Vec<LineError>,
    /// 组合保存的字段定位（如 `rebates.0` / `gift` / `freight`）；旧错误留空。
    path: Option<String>,
}

impl From<&str> for ErrorDetails {
    fn from(message: &str) -> Self {
        Self {
            message: message.to_owned(),
            line_errors: Vec::new(),
            path: None,
        }
    }
}

impl From<String> for ErrorDetails {
    fn from(message: String) -> Self {
        Self {
            message,
            line_errors: Vec::new(),
            path: None,
        }
    }
}

impl From<ErrorDetails> for String {
    fn from(details: ErrorDetails) -> Self {
        details.message
    }
}

impl std::fmt::Display for ErrorDetails {
    fn fmt(&self, formatter: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        formatter.write_str(&self.message)
    }
}

impl std::error::Error for ErrorDetails {}

impl ErrorDetails {
    /// 测试断言用：判断提示是否包含某段文字。
    #[cfg(test)]
    fn contains(&self, pattern: &str) -> bool {
        self.message.contains(pattern)
    }
}

impl PartialEq<&str> for ErrorDetails {
    fn eq(&self, other: &&str) -> bool {
        self.message == *other
    }
}

impl PartialEq<ErrorDetails> for ErrorDetails {
    fn eq(&self, other: &ErrorDetails) -> bool {
        self.message == other.message
            && self.line_errors.is_empty()
            && other.line_errors.is_empty()
            && self.path.is_none()
            && other.path.is_none()
    }
}

#[derive(Debug)]
struct Error(StatusCode, ErrorDetails);

impl Error {
    fn bad(message: &str) -> Self {
        Self(StatusCode::BAD_REQUEST, message.into())
    }
    fn missing(message: &str) -> Self {
        Self(StatusCode::NOT_FOUND, message.into())
    }
    fn conflict(message: &str) -> Self {
        Self(StatusCode::CONFLICT, message.into())
    }
    /// 给错误补字段定位：组合保存的 400/409 用 `path` 指明 `rebates.0` / `gift` / `freight`。
    fn at(mut self, path: &str) -> Self {
        self.1.path = Some(path.to_owned());
        self
    }
    /// 提交路径遇到未计价行：全部行错误一起返回，顶层文案兼容旧前端。
    fn lines(line_errors: Vec<LineError>) -> Self {
        let message = match line_errors.as_slice() {
            [only] => only.message.clone(),
            errors => format!("有 {} 行明细无法计价，请先修复后再提交", errors.len()),
        };
        Self(
            StatusCode::BAD_REQUEST,
            ErrorDetails {
                message,
                line_errors,
                path: None,
            },
        )
    }
}

impl From<sqlx::Error> for Error {
    fn from(error: sqlx::Error) -> Self {
        eprintln!("database error: {error}");
        Self(StatusCode::INTERNAL_SERVER_ERROR, "数据库操作失败".into())
    }
}

impl From<serde_json::Error> for Error {
    fn from(error: serde_json::Error) -> Self {
        eprintln!("serialization error: {error}");
        Self(StatusCode::INTERNAL_SERVER_ERROR, "订单数据无法读取".into())
    }
}

impl IntoResponse for Error {
    fn into_response(self) -> Response {
        let mut body = json!({ "error": self.1.message });
        if let Some(path) = self.1.path.as_deref() {
            body["path"] = json!(path);
        }
        if !self.1.line_errors.is_empty() {
            body["line_errors"] = json!(self.1.line_errors);
        }
        (self.0, Json(body)).into_response()
    }
}
type Result<T> = std::result::Result<T, Error>;

#[derive(Clone, Serialize)]
struct Customer {
    id: i64,
    name: String,
    address: String,
    category: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    code: Option<String>,
}

#[derive(Clone, Serialize)]
struct Product {
    id: i64,
    code: String,
    name: String,
    unit: String,
    /// 当前生效销售单位 ID（来自智邦 unitjb；0 表示未配置）。
    #[serde(skip_serializing_if = "is_zero_unit_id")]
    unit_id: i64,
    /// 可选销售单位与按单位档案价；未配置单位字典时为空。
    units: Vec<catalog::ProductUnit>,
    price_cents: i64,
    /// 默认单位价格缺失或非法（缺键/解析失败/负数/超限）。这不是显式的 0 价：
    /// 开单必须按「没有价格」拒绝并提示改选单位，不能按 0 元赠送兜底。
    price_missing: bool,
    /// 价格来源："scheme"（客户专属价方案）或 "catalog"（档案价）。
    #[serde(skip_serializing_if = "Option::is_none")]
    price_source: Option<&'static str>,
    /// 命中的客户专属价方案信息（price_source=scheme 时有值）。
    #[serde(skip_serializing_if = "Option::is_none")]
    scheme: Option<catalog::SchemeQuote>,
    /// 显示档案价的原因（方案未命中/已过期/单位不符），供开单页提示。
    #[serde(skip_serializing_if = "Option::is_none")]
    price_note: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    model: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    stock: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    auxiliary_unit: Option<String>,
    minimum_quantity: i64,
    quantity_multiple: i64,
}

#[derive(Clone, Deserialize, Serialize, Default, PartialEq)]
#[serde(rename_all = "snake_case")]
enum DiscountMode {
    #[default]
    Amount,
    Rate,
}

#[derive(Clone, Copy, Deserialize, Serialize, Default, PartialEq)]
#[serde(rename_all = "snake_case")]
enum InvoicePlan {
    #[default]
    Immediate,
    Deferred,
}

#[derive(Clone, Deserialize, Serialize, PartialEq)]
#[serde(default)]
struct ContractHeader {
    date: String,
    department: String,
    salesperson: String,
    business_type: String,
    recipient: String,
    recipient_phone: String,
    discount_mode: DiscountMode,
    discount_value: i64,
    invoice_plan: InvoicePlan,
    invoice_type: Option<String>,
    invoice_tax_rate: Option<u8>,
}

impl Default for ContractHeader {
    fn default() -> Self {
        Self {
            date: String::new(),
            department: String::new(),
            salesperson: String::new(),
            business_type: String::new(),
            recipient: String::new(),
            recipient_phone: String::new(),
            discount_mode: DiscountMode::Amount,
            discount_value: 0,
            invoice_plan: InvoicePlan::Immediate,
            invoice_type: None,
            invoice_tax_rate: None,
        }
    }
}

#[derive(Clone, Deserialize, Serialize, Default, PartialEq)]
#[serde(default)]
pub(crate) struct Item {
    product_id: i64,
    quantity: i64,
    /// 草稿携带的商品展示字段；订单提交不使用，统一 DTO 后保留以兼容旧草稿。
    #[serde(skip_serializing_if = "String::is_empty")]
    name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    code: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    unit: String,
    /// 按单位开单：指定销售单位 ID；未传时沿用商品默认单位。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    unit_id: Option<i64>,
    auxiliary_quantity: String,
    warehouse: String,
    storage_location: String,
    outbound_method: String,
    note: String,
    points: i64,
    /// 本行业务类型（智邦明细 4102 的文本值）；未传时正常行回退「正常」。
    /// 选项由 `GET /api/business-type-options` 实时从智邦读取，这里只留行值。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    business_type: Option<String>,
    /// 手填明细运费（整数分/单位，0 表示免运费）；未传时按客户运费规则。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    freight_unit_cents: Option<ManualCents>,
    /// 前端行的稳定标识：同一商品允许正常行 + 多条赠品行，试算/快照按行回传，
    /// 表格据此把每行与自己的试算结果对上，不按 product_id 猜测。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    row_key: Option<String>,
    /// 旧 `manual_terms.gifts` 展开成 items 行时带上的显式赠送来源。
    /// 旧手工搭赠的业务类型可能是「补损」等自定义值，不能只靠业务类型判断赠送。
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    legacy_gift: bool,
    /// 旧手工搭赠行保留的政策/来源商品；新行不写。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    policy: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    source_product_id: Option<i64>,
}

/// 行身份归一化：显式 `row_key` 去空白后必须非空、不超过 100 字且互不重复；
/// 缺省行按原顺序补 `item-<index>`，避让已有/已生成的 key。旧 `manual_terms.gifts`
/// 在这里单向展开成 items 赠品行，并清空 gifts；重复执行不会二次展开。
pub(crate) fn normalize_items_and_terms(
    items: &mut Vec<Item>,
    terms: &mut Option<manual_terms::Terms>,
) -> Result<()> {
    let mut reserved = std::collections::HashSet::new();
    for item in items.iter_mut() {
        let key = item
            .row_key
            .as_deref()
            .map(str::trim)
            .filter(|key| !key.is_empty());
        if let Some(key) = key {
            if key.chars().count() > 100 || key.chars().any(char::is_control) {
                return Err(Error::bad("明细行标识无效或重复，请刷新后重试"));
            }
            if !reserved.insert(key.to_owned()) {
                return Err(Error::bad("明细行标识无效或重复，请刷新后重试"));
            }
            item.row_key = Some(key.to_owned());
        } else {
            item.row_key = None;
        }
    }
    // 先在现有行上补齐身份，保证插入/删除/重排时未带 key 的旧行仍有稳定序号。
    for (index, item) in items.iter_mut().enumerate() {
        if item.row_key.is_some() {
            continue;
        }
        let mut key = format!("item-{index}");
        while reserved.contains(&key) {
            key.push('_');
        }
        reserved.insert(key.clone());
        item.row_key = Some(key);
    }
    if let Some(terms) = terms.as_mut() {
        let gifts = std::mem::take(&mut terms.gifts);
        for (index, gift) in gifts.into_iter().enumerate() {
            let mut key = format!("legacy-gift-{index}");
            while reserved.contains(&key) {
                key.push('_');
            }
            reserved.insert(key.clone());
            items.push(Item {
                product_id: gift.product_id,
                quantity: gift.quantity,
                unit_id: gift.unit_id,
                auxiliary_quantity: gift.auxiliary_quantity,
                warehouse: gift.warehouse,
                storage_location: gift.storage_location,
                outbound_method: gift.outbound_method,
                note: gift.note,
                points: gift.points,
                business_type: gift.business_type,
                freight_unit_cents: gift.freight_unit_cents.map(ManualCents::Int),
                row_key: Some(key),
                legacy_gift: true,
                policy: gift.policy.or_else(|| Some("手工搭赠".into())),
                source_product_id: gift.source_product_id,
                ..Default::default()
            });
        }
    }
    if terms.as_ref().is_some_and(|terms| terms.prices.is_empty()) {
        *terms = None;
    }
    if items.len() > 100 {
        return Err(Error::bad("商品明细须为 1 至 100 行"));
    }
    Ok(())
}

fn normalized_order_input(input: &OrderInput) -> Result<OrderInput> {
    let mut normalized = input.clone();
    normalize_items_and_terms(&mut normalized.items, &mut normalized.manual_terms)?;
    Ok(normalized)
}

/// 手填运费的网络入参：JSON 整数是正常形态，小数/字符串留着在 `validate` 里
/// 给出中文原因，避免 serde 直接拒绝时只回英文 422。
#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
#[serde(untagged)]
enum ManualCents {
    Int(i64),
    Float(f64),
    Text(String),
}

/// 把手填入参折算成「整数分/单位」；错误文案直接面向开单人。
fn manual_freight_cents(
    value: Option<&ManualCents>,
) -> std::result::Result<Option<i64>, &'static str> {
    let Some(value) = value else {
        return Ok(None);
    };
    let cents = match value {
        ManualCents::Int(cents) => *cents,
        ManualCents::Float(cents) => {
            if !cents.is_finite() || cents.fract() != 0.0 {
                return Err("每单位运费须为整数分");
            }
            *cents as i64
        }
        ManualCents::Text(text) => text
            .trim()
            .parse::<i64>()
            .map_err(|_| "每单位运费须为整数分")?,
    };
    if !(0..=1_000_000).contains(&cents) {
        return Err(if cents < 0 {
            "每单位运费不可为负数"
        } else {
            "每单位运费不可超过 10000 元"
        });
    }
    Ok(Some(cents))
}

/// 智邦合同「运费承担方式」下拉字段的可选值，必须与智邦实例的选项文本一致。
const FREIGHT_MODES: [&str; 4] = [
    "公司承担公司自付",
    "公司承担客户代付",
    "客户承担公司代付",
    "客户承担客户自付",
];

#[derive(Clone, Deserialize, Serialize)]
struct OrderInput {
    request_id: Uuid,
    customer_id: i64,
    #[serde(default)]
    order_number: Option<String>,
    #[serde(default)]
    header: ContractHeader,
    items: Vec<Item>,
    #[serde(default)]
    remark: String,
    #[serde(default)]
    address: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    delivery_method: Option<DeliveryMethod>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    freight_mode: Option<String>,
    /// 整单物流公司名称（智邦物流公司档案项）。只对送货单生效，写入合同明细 4023；
    /// 旧请求/旧草稿没有该字段时为 None。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    logistics_company: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    draft: Option<drafts::Reference>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    manual_terms: Option<manual_terms::Terms>,
    expected: Option<Snapshot>,
}

#[derive(Clone, Copy, Serialize, Deserialize, PartialEq)]
#[serde(rename_all = "snake_case")]
enum DeliveryMethod {
    Delivery,
    Pickup,
}

#[derive(Clone, Serialize, Deserialize, PartialEq)]
struct Line {
    #[serde(default, skip_serializing_if = "Option::is_none")]
    base_quantity: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    base_unit_name: Option<String>,
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    purchase_main_quantity: bool,
    product_id: i64,
    code: String,
    name: String,
    unit: String,
    /// 按单位开单留档：行的销售单位 ID（旧快照缺省为 0，沿用 unit 文本；
    /// unit_name 字段已被价格方案单位名占用）。
    #[serde(default, skip_serializing_if = "is_zero_unit_id")]
    unit_id: i64,
    quantity: i64,
    price_cents: i64,
    #[serde(default)]
    discount_cents: i64,
    gift: bool,
    /// 由旧 manual_terms.gifts 展开的赠品行；复制时要继续按赠品提交，
    /// 即使它的业务类型是「促销」等自定义值。
    #[serde(default, skip_serializing_if = "std::ops::Not::not")]
    legacy_gift: bool,
    /// 合同明细 4089「优惠政策」文本（只在本系统与合同明细使用）：
    /// 搭赠行为规则名，手工赠送行为「手工赠送」，正常销售行为触发的返利类型名。
    /// 旧快照没有该字段；合同组装回退到 `policy` 保持旧行为。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    discount_policy: Option<String>,
    policy: Option<String>,
    source_product_id: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    rule_source: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    catalog_price_cents: Option<i64>,
    /// 价格来源与方案留档：快照可追溯每行价格来自方案价还是档案价。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    price_source: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    price_note: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    scheme_title: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    effect_from: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    effect_to: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    unit_name: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    refreshed_at: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    model: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    stock: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    auxiliary_unit: Option<String>,
    #[serde(default)]
    auxiliary_quantity: String,
    #[serde(default)]
    warehouse: String,
    #[serde(default)]
    storage_location: String,
    #[serde(default)]
    outbound_method: String,
    #[serde(default)]
    note: String,
    #[serde(default)]
    points: i64,
    /// 本行业务类型（智邦明细 4102 的文本值）：优先用输入行值，未传时由
    /// 合同写入按正常/赠送默认值回退；旧快照没有该字段，读回仍走默认值。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    business_type: Option<String>,
    /// 服务端在生成快照时记录「该值已通过智邦选项校验」的原值。审核/补建与
    /// 退回重提只对与它一致的历史值免于再次校验，改过的值仍要对照当前选项；
    /// 旧快照没有该字段，按普通显式值处理。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    business_type_verified: Option<String>,
    #[serde(default)]
    freight_cents: i64,
    /// 手填运费留档：只有手填行才有值（整数分/单位）；规则价与无运费都是 null。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    freight_unit_cents: Option<i64>,
    /// 该行运费来源：manual 手填 / rule 客户运费规则 / none 无运费（旧快照缺省为 none）。
    #[serde(default = "freight_source_none")]
    freight_source: String,
    /// 行返利（分）：按快照时的返利规则计算并留档，合同明细按行取用；旧快照缺省为 None。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    rebate_cents: Option<i64>,
    /// 前端行标识：同一商品多行时用于恢复和表格对位；旧快照没有该字段。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    row_key: Option<String>,
    /// 快照行来源：items 输入行 / 规则自动搭赠 / 旧 manual_terms.gifts 序列化行。
    /// 旧快照没有该字段，前端只能按 row_key 与字段特征做一次兼容识别。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    line_origin: Option<String>,
    /// 开单页预览：这一行将写入智邦合同的明细字段值（派生值，不参与价格快照与比较）。
    #[serde(default, skip_deserializing, skip_serializing_if = "Option::is_none")]
    contract_detail: Option<contract_write::ContractDetail>,
}

impl Line {
    /// 手工赠送：由「赠送」业务类型加入的赠品行，提交时写入 `rule_source = "manual"`；
    /// 规则自动搭赠保留规则来源。界面和合同文案据此区分两类赠品，统计口径不变。
    pub(crate) fn is_manual_gift(&self) -> bool {
        self.gift && self.rule_source.as_deref() == Some("manual")
    }

    /// 赠送来源标签：网页报表、Excel 导出和合同文案共用同一判定。
    pub(crate) fn gift_origin_label(&self) -> &'static str {
        if self.is_manual_gift() {
            "手工赠送"
        } else {
            "搭赠"
        }
    }

    /// 合同明细 4089 文本：新快照按行留档（赠品规则名/手工赠送/返利类型名），
    /// 旧快照没有该字段时回退到原 `policy`，保持升级前的合同行为。
    pub(crate) fn discount_policy_text(&self) -> Option<&str> {
        self.discount_policy
            .as_deref()
            .map(str::trim)
            .filter(|text| !text.is_empty())
            .or_else(|| {
                self.policy
                    .as_deref()
                    .map(str::trim)
                    .filter(|text| !text.is_empty())
            })
    }

    /// 返利与搭赠只对业务类型「正常」的行生效；赠送、促销、样品等其它类型都不参与。
    /// 未指定业务类型按「正常」处理（客户视图不下发内部业务类型）。
    fn is_normal_for_rules(&self, normal_business_type: &str) -> bool {
        !self.gift
            && self
                .business_type
                .as_deref()
                .unwrap_or(normal_business_type)
                == normal_business_type
    }

    fn new(product: &Product, quantity: i64, gift: bool, unit_id: i64) -> Self {
        let chosen = product
            .units
            .iter()
            .find(|unit| unit.unit_id == unit_id)
            .map(|unit| unit.name.clone());
        Self {
            product_id: product.id,
            base_quantity: None,
            base_unit_name: None,
            purchase_main_quantity: false,
            code: product.code.clone(),
            name: product.name.clone(),
            unit: chosen.clone().unwrap_or_else(|| product.unit.clone()),
            unit_id,
            quantity,
            price_cents: if gift { 0 } else { product.price_cents },
            discount_cents: 0,
            gift,
            legacy_gift: false,
            discount_policy: None,
            policy: None,
            source_product_id: None,
            rule_source: None,
            catalog_price_cents: None,
            price_source: product.price_source.map(str::to_owned),
            price_note: product.price_note.clone(),
            scheme_title: product.scheme.as_ref().and_then(|q| q.scheme_title.clone()),
            effect_from: product.scheme.as_ref().and_then(|q| q.effect_from.clone()),
            effect_to: product.scheme.as_ref().and_then(|q| q.effect_to.clone()),
            unit_name: product.scheme.as_ref().and_then(|q| q.unit_name.clone()),
            refreshed_at: product.scheme.as_ref().and_then(|q| q.refreshed_at.clone()),
            model: product.model.clone(),
            stock: product.stock.clone(),
            auxiliary_unit: product.auxiliary_unit.clone(),
            auxiliary_quantity: String::new(),
            warehouse: String::new(),
            storage_location: String::new(),
            outbound_method: String::new(),
            note: String::new(),
            points: 0,
            business_type: None,
            business_type_verified: None,
            freight_cents: 0,
            freight_unit_cents: None,
            freight_source: "none".into(),
            rebate_cents: None,
            row_key: None,
            line_origin: None,
            contract_detail: None,
        }
    }
}

#[derive(Clone, Serialize, Deserialize, PartialEq)]
struct Snapshot {
    customer_name: String,
    zhibang_name: String,
    address: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    delivery_method: Option<DeliveryMethod>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    freight_mode: Option<String>,
    /// 整单物流公司名称：送货时取智邦物流公司档案项，自提时为空；
    /// 旧快照没有该字段时为 None。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    logistics_company: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    manual_terms: Option<manual_terms::Terms>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    customer_category: Option<String>,
    rebate_bps: i64,
    #[serde(default)]
    header: ContractHeader,
    #[serde(default)]
    discount_cents: i64,
    #[serde(default)]
    rebate_cents: Option<i64>,
    #[serde(default, skip_serializing_if = "rebate_types::Amounts::is_empty")]
    rebate_by_type: rebate_types::Amounts,
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    product_rebate_bps: std::collections::BTreeMap<i64, i64>,
    #[serde(default, skip_serializing_if = "std::collections::BTreeMap::is_empty")]
    product_rebate_per_unit_cents: std::collections::BTreeMap<i64, i64>,
    total_cents: i64,
    #[serde(default)]
    freight_cents: i64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    contract_remark: Option<String>,
    lines: Vec<Line>,
    /// 逐行降级：试算里无法计价的行单独列出，其余行照常返回价格与合同明细。
    /// 正常订单快照不写该字段（空数组不序列化），旧快照读回时默认为空。
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    line_errors: Vec<LineError>,
}

impl Snapshot {
    fn confirmed_rebate(&self) -> i64 {
        self.rebate_cents
            .unwrap_or_else(|| (self.total_cents * self.rebate_bps + 5000) / 10_000)
    }

    /// 智邦合同金额只含商品应收，运费通过「运费参考」自定义字段单独传递。
    fn contract_total_cents(&self) -> i64 {
        self.total_cents
    }

    fn contract_remark<'a>(&'a self, order_remark: &'a str) -> &'a str {
        self.contract_remark.as_deref().unwrap_or(order_remark)
    }

    fn validate_new_contract_remark(&self, order_remark: &str) -> Result<()> {
        policy_remarks::validate_contract_length(self.contract_remark(order_remark))
    }

    fn validate_frozen_contract_remark(&self) -> Result<()> {
        self.contract_remark
            .as_deref()
            .map_or(Ok(()), policy_remarks::validate_contract_length)
    }

    fn for_viewer(mut self, identity: &Identity) -> Self {
        self.contract_remark = None;
        if identity.customer().is_some() {
            self.manual_terms = None;
            self.rebate_bps = 0;
            self.rebate_cents = None;
            self.rebate_by_type.clear();
            self.product_rebate_bps.clear();
            self.product_rebate_per_unit_cents.clear();
            self.customer_category = None;
            for line in &mut self.lines {
                line.policy = None;
                // 4089 政策文本含内部规则名/返利类型名，客户视图不下发。
                line.discount_policy = None;
                line.rule_source = None;
                line.rebate_cents = None;
                line.catalog_price_cents = None;
                // 内部业务类型只用于员工写合同/预览，客户视图不暴露。
                line.business_type = None;
                line.business_type_verified = None;
                line.contract_detail = None;
                line.base_quantity = None;
                line.base_unit_name = None;
                line.purchase_main_quantity = false;
                // 方案内部信息（名称与有效期窗口）只属员工视图；
                // 客户保留 price_source/price_note/unit_name 用于徽标展示。
                line.scheme_title = None;
                line.effect_from = None;
                line.effect_to = None;
                line.refreshed_at = None;
            }
        }
        self
    }

    /// 补上每行「将写入智邦合同的明细字段」预览（Issue #14）。
    /// 派生值：只在返回给开单页的视图里填充，不写回订单快照。
    fn attach_contract_detail(&mut self, settings: Option<&contract_write::Settings>) {
        let freight_mode = self.freight_mode.clone();
        let logistics_company = self.logistics_company.clone();
        let rebates = self
            .lines
            .iter()
            .map(|line| line_rebate_cents(self, line))
            .collect::<Vec<_>>();
        for (line, rebate) in self.lines.iter_mut().zip(rebates) {
            let context = contract_write::DetailContext {
                freight_mode: freight_mode.as_deref(),
                line_rebate_cents: rebate,
                logistics_company: logistics_company.as_deref(),
            };
            line.contract_detail = Some(contract_write::ContractDetail::derive(
                settings, line, &context,
            ));
        }
    }
}

#[derive(Serialize, FromRow)]
struct Order {
    return_revision: i64,
    id: String,
    number: String,
    customer_id: i64,
    state: String,
    created_at: String,
    approved_at: Option<String>,
    #[serde(skip_serializing)]
    snapshot: String,
    total_cents: i64,
    remark: String,
    zhibang_number: Option<String>,
    zhibang_id: Option<String>,
    contract_submitted: bool,
    created_by: Option<String>,
    source: String,
}

const ORDER_FIELDS: &str =
    "SELECT o.*, e.zhibang_number, e.zhibang_id, e.submitted_payload IS NOT NULL AS contract_submitted
     FROM orders o LEFT JOIN contract_exports e ON e.order_id = o.id";

fn local_time() -> chrono::DateTime<FixedOffset> {
    Utc::now().with_timezone(&FixedOffset::east_opt(8 * 3600).expect("valid UTC+8 offset"))
}

fn validate(input: &OrderInput) -> Result<()> {
    if input.items.is_empty() || input.items.len() > 100 {
        return Err(Error::bad("商品明细须为 1 至 100 行"));
    }
    if input.address.chars().count() > 200 {
        return Err(Error::bad("收货地址不可超过 200 字"));
    }
    if input.remark.chars().count() > 200 {
        return Err(Error::bad("备注不可超过 200 字"));
    }
    if let Some(mode) = &input.freight_mode
        && !FREIGHT_MODES.contains(&mode.as_str())
    {
        return Err(Error::bad("运费承担方式无效，请重新选择"));
    }
    if let Some(company) = &input.logistics_company
        && company.trim().chars().count() > 50
    {
        return Err(Error::bad("物流公司不可超过 50 字"));
    }
    if let Some(company) = &input.logistics_company
        && company.chars().any(char::is_control)
    {
        return Err(Error::bad("物流公司包含控制字符，请重新选择"));
    }
    // 订单编号由系统按日生成，客户端传入的 order_number 仅为旧请求体兼容而保留。
    let header = &input.header;
    // 合同头业务类型已从产品口径移除：字段保留只为旧快照/旧草稿反序列化，
    // 不再校验、不写合同；这里也不再检查它的长度或白名单。
    for (value, limit, label) in [
        (&header.department, 100, "所属部门"),
        (&header.salesperson, 100, "销售人员"),
        (&header.recipient, 100, "收货人"),
        (&header.recipient_phone, 50, "收货电话"),
    ] {
        if value.chars().count() > limit || value.chars().any(char::is_control) {
            return Err(Error::bad(&format!(
                "{label}不可超过 {limit} 字或包含控制字符"
            )));
        }
    }
    if !header.date.is_empty()
        && chrono::NaiveDate::parse_from_str(&header.date, "%Y-%m-%d").is_err()
    {
        return Err(Error::bad("开单日期格式须为 YYYY-MM-DD"));
    }
    if header.discount_value < 0
        || (header.discount_mode == DiscountMode::Rate && header.discount_value > 10_000)
        || (header.discount_mode == DiscountMode::Amount && header.discount_value > 100_000_000_000)
    {
        return Err(Error::bad("整单优惠金额或折扣比例超出范围"));
    }
    Ok(())
}

/// 该行是否会在快照里成为赠品：只由业务类型「赠送」或旧 gifts 迁移标记决定。
/// 0 元不是赠送信号（样品也可以是 0 元）；用于跳过已赠送行的自动搭赠校验。
fn line_becomes_gift(item: &Item) -> bool {
    item.legacy_gift
        || item
            .business_type
            .as_deref()
            .map(str::trim)
            .is_some_and(|value| value == "赠送")
}

/// 输入行是否声明为赠送（业务类型「赠送」或旧 gifts 迁移行）。
fn declares_gift(identity: &Identity, item: &Item, gift_business_type: &str) -> bool {
    identity.customer().is_none()
        && (item.legacy_gift
            || normalized_business_type(item.business_type.as_deref()).as_deref()
                == Some(gift_business_type))
}

/// 只有业务类型「正常」的行参与返利与自动搭赠：其它类型既不生成搭赠，
/// 也不把自己的数量计入满赠/阶梯门槛，更不参与返利。客户视图按「正常」处理。
fn item_participates_in_rules(
    identity: &Identity,
    item: &Item,
    gift_business_type: &str,
    normal_business_type: &str,
) -> bool {
    if declares_gift(identity, item, gift_business_type) {
        return false;
    }
    let business_type = if identity.customer().is_some() {
        None
    } else {
        normalized_business_type(item.business_type.as_deref())
    };
    business_type.as_deref().unwrap_or(normal_business_type) == normal_business_type
}

/// 行级校验：只和某一条明细有关的输入错误降级为 `line_errors`，
/// 由试算跳过该行、其余行照常计价；提交路径再用这些错误整体拦截。
/// 每条明细只取第一个问题，提示保持可操作。
fn validate_lines(input: &OrderInput) -> Vec<LineError> {
    let mut errors = Vec::new();
    for (index, item) in input.items.iter().enumerate() {
        // 明细级校验同样带行号，前端可定位到具体行。
        if item.quantity < 1 || item.quantity > 100_000 {
            errors.push(LineError::new(
                index,
                item.product_id,
                "quantity_invalid",
                "数量须为 1 至 100000 的整数",
            ));
            continue;
        }
        // 同一商品可以出现任意多行，业务类型各行独立；数量、文本、价格、
        // 业务类型成员和 row_key 唯一性仍逐行校验。
        let mut text_problem = None;
        for (value, limit, label) in [
            (&item.warehouse, 100, "仓库"),
            (&item.storage_location, 100, "库位"),
            (&item.outbound_method, 100, "出库方式"),
            (&item.note, 200, "商品备注"),
        ] {
            if value.chars().count() > limit || value.chars().any(char::is_control) {
                text_problem = Some(format!("{label}不可超过 {limit} 字或包含控制字符"));
                break;
            }
        }
        if let Some(message) = text_problem {
            errors.push(LineError::new(
                index,
                item.product_id,
                "item_text_invalid",
                &message,
            ));
            continue;
        }
        if !item.auxiliary_quantity.is_empty() && !valid_decimal_quantity(&item.auxiliary_quantity)
        {
            errors.push(LineError::new(
                index,
                item.product_id,
                "auxiliary_quantity_invalid",
                "辅助数量须为大于零且不超过 100000 的数字",
            ));
            continue;
        }
        if !(0..=1_000_000_000).contains(&item.points) {
            errors.push(LineError::new(
                index,
                item.product_id,
                "points_invalid",
                "积分数量超出范围",
            ));
            continue;
        }
        // 手填运费只校验形态与范围，不要求该客户已有运费规则。
        if let Err(message) = manual_freight_cents(item.freight_unit_cents.as_ref()) {
            errors.push(LineError::new(
                index,
                item.product_id,
                "freight_unit_invalid",
                message,
            ));
        }
    }
    errors
}

fn supported_invoice_rate(rate: u8) -> bool {
    matches!(rate, 0 | 1 | 3 | 6 | 9 | 10 | 13)
}

fn require_invoice_type(header: &ContractHeader) -> Result<()> {
    if header.invoice_type.as_ref().is_none_or(|kind| {
        kind.trim().is_empty() || kind.chars().count() > 100 || kind.chars().any(char::is_control)
    }) {
        return Err(Error::bad("请选择本单票据类型"));
    }
    if !header.invoice_tax_rate.is_some_and(supported_invoice_rate) {
        return Err(Error::bad("请选择本单适用的增值税税率或征收率"));
    }
    if header.invoice_tax_rate == Some(1) {
        let date = if header.date.is_empty() {
            local_time().date_naive()
        } else {
            chrono::NaiveDate::parse_from_str(&header.date, "%Y-%m-%d")
                .map_err(|_| Error::bad("开单日期无效"))?
        };
        let start = chrono::NaiveDate::from_ymd_opt(2026, 1, 1).unwrap();
        let end = chrono::NaiveDate::from_ymd_opt(2027, 12, 31).unwrap();
        if !(start..=end).contains(&date) {
            return Err(Error::bad(
                "1% 征收率选项仅适用于 2026 至 2027 年符合政策条件的交易",
            ));
        }
    }
    Ok(())
}

fn valid_decimal_quantity(value: &str) -> bool {
    let value = value.trim();
    let mut parts = value.split('.');
    let whole = parts.next().unwrap_or_default();
    let fraction = parts.next();
    if whole.is_empty()
        || !whole.bytes().all(|byte| byte.is_ascii_digit())
        || fraction.is_some_and(|digits| {
            digits.is_empty()
                || digits.len() > 4
                || !digits.bytes().all(|byte| byte.is_ascii_digit())
        })
        || parts.next().is_some()
    {
        return false;
    }
    value
        .parse::<f64>()
        .is_ok_and(|quantity| quantity > 0.0 && quantity <= 100_000.0)
}

fn allocate_discount(lines: &mut [Line], discount_cents: i64, total_cents: i64) {
    if discount_cents <= 0 || total_cents <= 0 {
        return;
    }
    let mut shares = Vec::<(usize, i64, i128)>::new();
    let mut assigned = 0i64;
    for (index, line) in lines.iter().enumerate().filter(|(_, line)| !line.gift) {
        let amount = line.price_cents * line.quantity;
        let numerator = i128::from(discount_cents) * i128::from(amount);
        let share = (numerator / i128::from(total_cents)) as i64;
        let remainder = numerator % i128::from(total_cents);
        assigned += share;
        shares.push((index, share, remainder));
    }
    let mut remaining = discount_cents - assigned;
    shares.sort_by(|a, b| b.2.cmp(&a.2).then_with(|| a.0.cmp(&b.0)));
    for (index, share, _) in &mut shares {
        if remaining > 0 {
            *share += 1;
            remaining -= 1;
        }
        lines[*index].discount_cents = *share;
    }
}

#[derive(Clone)]
struct AppState {
    db: SqlitePool,
    catalog: Catalog,
    auth: Auth,
    order_number_prefix: String,
}

fn is_zero_unit_id(unit_id: &i64) -> bool {
    *unit_id == 0
}

/// 旧快照没有 `freight_source` 字段，读回后按「无运费」处理。
fn freight_source_none() -> String {
    "none".into()
}

/// 规范化业务类型：去掉首尾空白后为空按「未指定」处理，写入时回退正常/赠送默认值。
fn normalized_business_type(value: Option<&str>) -> Option<String> {
    value.and_then(|value| {
        let value = value.trim();
        (!value.is_empty()).then(|| value.to_owned())
    })
}

/// 业务类型最近成功选项的持久化键：进程重启/切 Bridge 丢失内存缓存后，
/// 仍能用服务端上次核验过的列表做 stale 校验，而不是直接信任客户端声明。
const BUSINESS_TYPE_OPTIONS_SETTING_KEY: &str = "zhibang_business_type_options";

#[derive(Deserialize, Serialize)]
struct StoredBusinessTypeOptions {
    options: Vec<catalog::BusinessTypeOption>,
    #[serde(default)]
    fetched_at: Option<String>,
}

/// 读选项：优先进程内缓存；成功抓取后把列表持久化到 system_settings。
/// 没拿到成功值（degraded）时回退上次持久化的成功列表并标 stale，
/// 这样重启/切换 Bridge 后历史合法值仍可校验。持久化失败不影响开单。
async fn business_type_options_for_state(
    state: &AppState,
    refresh: bool,
) -> catalog::BusinessTypeOptions {
    let mut options = state.catalog.business_type_options(refresh).await;
    if !options.degraded {
        if options.from_upstream {
            let stored = StoredBusinessTypeOptions {
                options: options.options.clone(),
                fetched_at: options.fetched_at.clone(),
            };
            if let Ok(raw) = serde_json::to_string(&stored) {
                let _ =
                    zhibang_settings::persist(&state.db, BUSINESS_TYPE_OPTIONS_SETTING_KEY, &raw)
                        .await;
            }
        }
        return options;
    }
    if let Ok(Some(raw)) =
        zhibang_settings::stored(&state.db, BUSINESS_TYPE_OPTIONS_SETTING_KEY).await
        && let Ok(stored) = serde_json::from_str::<StoredBusinessTypeOptions>(&raw)
        && !stored.options.is_empty()
    {
        options.options = stored.options;
        options.fetched_at = stored.fetched_at;
        options.stale = true;
        options.degraded = false;
    }
    options
}

/// 物流公司最近成功选项的持久化键：进程重启/切 Bridge 丢失内存缓存后，
/// 仍能用服务端上次核验过的档案列表做 stale 校验，而不是直接信任客户端声明。
const LOGISTICS_COMPANIES_SETTING_KEY: &str = "zhibang_logistics_companies";

#[derive(Deserialize, Serialize)]
struct StoredLogisticsCompanies {
    options: Vec<catalog::LogisticsCompanyOption>,
    #[serde(default)]
    fetched_at: Option<String>,
    /// 抓取时的 Bridge 地址：切换实例后旧列表不能当作新实例的合法值。
    #[serde(default)]
    bridge_url: Option<String>,
}

/// 读物流公司选项：优先进程内缓存；成功抓取后把列表持久化到 system_settings。
/// 没拿到成功值（degraded）时回退上次持久化的成功列表并标 stale，
/// 这样重启/切换 Bridge 后历史合法值仍可校验。持久化失败不影响开单。
async fn logistics_companies_for_state(
    state: &AppState,
    refresh: bool,
) -> catalog::LogisticsCompanies {
    let mut companies = state.catalog.logistics_companies(refresh).await;
    if !companies.degraded {
        if companies.from_upstream {
            let stored = StoredLogisticsCompanies {
                options: companies.options.clone(),
                fetched_at: companies.fetched_at.clone(),
                bridge_url: state.catalog.zhibang_url(),
            };
            if let Ok(raw) = serde_json::to_string(&stored) {
                let _ = zhibang_settings::persist(&state.db, LOGISTICS_COMPANIES_SETTING_KEY, &raw)
                    .await;
            }
        }
        return companies;
    }
    if let Ok(Some(raw)) =
        zhibang_settings::stored(&state.db, LOGISTICS_COMPANIES_SETTING_KEY).await
        && let Ok(stored) = serde_json::from_str::<StoredLogisticsCompanies>(&raw)
        && !stored.options.is_empty()
        && stored.bridge_url == state.catalog.zhibang_url()
    {
        companies.options = stored.options;
        companies.fetched_at = stored.fetched_at;
        companies.stale = true;
        companies.degraded = false;
    }
    companies
}

/// 物流公司取值校验：选项列表可用时，非空值必须属于智邦当前启用的公司；
/// 列表降级（Bridge 未部署/未配好）时允许不选也允许保留已选值，不阻断开单。
async fn validate_logistics_company_value(state: &AppState, value: Option<&str>) -> Result<()> {
    let Some(value) = value.map(str::trim).filter(|value| !value.is_empty()) else {
        return Ok(());
    };
    let companies = logistics_companies_for_state(state, false).await;
    if companies.degraded {
        return Ok(());
    }
    if !companies.options.iter().any(|option| option.value == value) {
        return Err(Error::bad(&format!(
            "物流公司「{value}」不在智邦当前档案内，请重新选择"
        )));
    }
    Ok(())
}

/// 送货单写入口的服务端必选校验：列表可用（非降级、非空）时必须选物流公司。
/// 只读试算与审核不拦（避免老单卡死）；列表降级/为空时放行。
/// 客户账号没有物流公司下拉（选项接口仅员工可读），不在这里阻断，仍由员工审核把关。
async fn require_logistics_company_for_delivery(
    state: &AppState,
    identity: &Identity,
    snapshot: &Snapshot,
) -> Result<()> {
    if identity.customer().is_some() || snapshot.delivery_method != Some(DeliveryMethod::Delivery) {
        return Ok(());
    }
    if snapshot
        .logistics_company
        .as_deref()
        .map(str::trim)
        .is_some_and(|company| !company.is_empty())
    {
        return Ok(());
    }
    let companies = logistics_companies_for_state(state, false).await;
    if companies.degraded || companies.options.is_empty() {
        return Ok(());
    }
    Err(Error::bad("请选择物流公司"))
}

/// 快照带物流公司时提前校验 4023 映射：建单/重提就报 400，不能等审核才发现
/// 合同写不进去（否则订单会停在待审核且重提也无法推进）。
fn validate_logistics_company_mapping(state: &AppState, snapshot: &Snapshot) -> Result<()> {
    if snapshot
        .logistics_company
        .as_deref()
        .map(str::trim)
        .is_none_or(str::is_empty)
    {
        return Ok(());
    }
    if let Some(settings) = state.catalog.contract_write_settings()
        && !settings.maps_logistics_company()
    {
        return Err(Error::bad("智邦合同尚未映射物流公司明细字段"));
    }
    Ok(())
}

/// 业务类型选项校验：只校验显式传入的行值（销售行与手工搭赠行）。
///
/// - 与快照 `business_type_verified` 一致的**历史已校验值**直接放行（审核/
///   补建/退回重提不因当前选项服务暂时不可用而改变业务语义）；
/// - 其它值必须属于最近一次成功的智邦选项列表（含 stale/持久化旧值）；
/// - 从未成功（degraded）时只允许配置里的正常/赠送默认值，其它值直接 400，
///   避免把未经验证的文本写进智邦 4102 造成业务数据污染。
///
/// 客户身份传入的值一律忽略（也不参与校验），由快照视图裁剪。
async fn validate_business_type_values(
    state: &AppState,
    identity: &Identity,
    input: &OrderInput,
    historical: &std::collections::BTreeSet<String>,
) -> Result<()> {
    if identity.customer().is_some() {
        return Ok(());
    }
    let requested = input
        .items
        .iter()
        .filter_map(|item| item.business_type.as_deref())
        .chain(input.manual_terms.iter().flat_map(|terms| {
            terms
                .gifts
                .iter()
                .filter_map(|gift| gift.business_type.as_deref())
        }))
        .map(str::trim)
        .filter(|value| !value.is_empty())
        .map(str::to_owned)
        .collect::<Vec<_>>();
    validate_business_type_value_list(state, &requested, historical).await
}

/// 同一成员校验的共享实现：输入已去空白、只含显式值。
async fn validate_business_type_value_list(
    state: &AppState,
    requested: &[String],
    historical: &std::collections::BTreeSet<String>,
) -> Result<()> {
    if requested.is_empty() {
        return Ok(());
    }
    for value in requested {
        if value.chars().count() > 50 || value.chars().any(char::is_control) {
            return Err(Error::bad(&format!(
                "业务类型「{value}」不合法，请重新选择"
            )));
        }
    }
    let options = business_type_options_for_state(state, false).await;
    if options.degraded {
        let settings = state.catalog.contract_write_settings();
        let normal = settings
            .map(|settings| settings.normal_business_type_value().to_owned())
            .unwrap_or_else(|| "正常".into());
        let gift = settings
            .map(|settings| settings.gift_business_type_value().to_owned())
            .unwrap_or_else(|| "赠送".into());
        if let Some(value) = requested
            .iter()
            .find(|value| **value != normal && **value != gift && !historical.contains(*value))
        {
            return Err(Error::bad(&format!(
                "当前无法校验业务类型选项，业务类型「{value}」暂不可用，请稍后重试或选择{normal}/{gift}"
            )));
        }
        return Ok(());
    }
    if let Some(value) = requested.iter().find(|value| {
        !historical.contains(*value)
            && !options.options.iter().any(|option| option.value == **value)
    }) {
        return Err(Error::bad(&format!(
            "业务类型「{value}」不在智邦当前可选项内，请重新选择"
        )));
    }
    Ok(())
}

/// 拆分档位启用前校验：启用状态（含编辑已启用、再次启用、未来生效）须用真实选项
/// 做成员校验；接受最近一次成功的 stale 列表，degraded/空列表拒绝启用并提示重试。
/// 停用状态只校验结构（由 Tier::validate 负责），失效成员可原样保存。
/// 调用方必须在获取 SQLite 写连接之前调用本函数（选项 helper 会经连接池读写 system_settings）。
pub(crate) async fn validate_gift_split_options(
    state: &AppState,
    tiers: &[rebate_gift_rules::Tier],
    enabled: bool,
) -> Result<()> {
    if !enabled {
        return Ok(());
    }
    let requested = rebate_gift_rules::split_business_types(tiers);
    if requested.is_empty() {
        return Ok(());
    }
    let options = business_type_options_for_state(state, false).await;
    if options.degraded || options.options.is_empty() {
        return Err(Error::bad(
            "当前无法校验拆分业务类型选项，选项服务暂不可用，请稍后重试后再启用拆分档位",
        ));
    }
    if let Some(value) = requested
        .iter()
        .find(|value| !options.options.iter().any(|option| option.value == **value))
    {
        return Err(Error::bad(&format!(
            "拆分业务类型「{value}」不在智邦当前可选项内，请修正后重试或停用该规则"
        )));
    }
    Ok(())
}

/// 审核/补建合同前校验**实际快照**里的显式行值：与快照记录的已校验原值一致
/// 的历史值放行，其余按当前/持久化选项校验。返回 400 时不进入 add 或 Bridge 补写。
pub(crate) async fn validate_snapshot_business_types(
    state: &AppState,
    snapshot: &Snapshot,
) -> Result<()> {
    let mut requested = Vec::new();
    for line in &snapshot.lines {
        let Some(value) = line
            .business_type
            .as_deref()
            .map(str::trim)
            .filter(|value| !value.is_empty())
        else {
            continue;
        };
        if line.business_type_verified.as_deref() == Some(value) {
            continue;
        }
        requested.push(value.to_owned());
    }
    validate_business_type_value_list(state, &requested, &Default::default()).await
}

fn order_number_prefix(value: Option<String>) -> Result<String> {
    let prefix = value.unwrap_or_else(|| "SO-".into());
    let label = prefix.strip_suffix('-').unwrap_or("");
    if label.is_empty() || label.chars().count() > 8 || !label.chars().all(char::is_alphanumeric) {
        return Err(Error::bad(
            "订单号前缀须为 1 至 8 个字母、汉字或数字，末尾加短横线",
        ));
    }
    Ok(prefix)
}

impl FromRef<AppState> for SqlitePool {
    fn from_ref(state: &AppState) -> Self {
        state.db.clone()
    }
}

/// 试算里的行级降级：该行不参与金额计算，只把原因记进 `line_errors`。
fn push_line_error(
    errors: &mut Vec<LineError>,
    failed: &mut std::collections::BTreeSet<usize>,
    index: usize,
    product_id: i64,
    code: &'static str,
    message: &str,
) {
    failed.insert(index);
    errors.push(LineError::new(index, product_id, code, message));
}

/// 赠品行标识：`gift-<规则行 ID>-<来源行 key>[-sN][~N]`，同桶避让且保证唯一。
/// 同一商品命中多条规则时，规则行 ID 保证每行赠品有稳定且唯一的行标识。
/// 未拆分行保持 `gift-<规则行 ID>-<来源行 key>`（先无后缀候选，冲突时加 `~N`），
/// 与旧版未拆分键完全一致（含 100 字截断上限）；拆分段键按
/// 「前缀（含 `-sN` 段序号）+ 避碰后缀（首次空，其后 `~1`、`~2`…）」的实际总长度
/// 为前缀预留预算截断来源行键，每次直接构造**最终候选键**试插入 `used`，
/// 成功即返回——不会出现「先生成无后缀候选、下一轮又换候选」的空转循环。
fn gift_row_key(
    rule_id: i64,
    source: &str,
    segment: Option<usize>,
    used: &mut std::collections::HashSet<String>,
) -> String {
    const MAX_LEN: usize = 100;
    let segment_suffix = segment
        .map(|index| format!("-s{index}"))
        .unwrap_or_default();
    let mut attempt = 0usize;
    loop {
        // 本次候选的避碰后缀（首次无后缀尝试不占编号，其后 `~1`、`~2`…）：
        // 预算按「段后缀 + 避碰后缀」的实际总长预留。
        let collision_suffix = if attempt == 0 {
            String::new()
        } else {
            format!("~{attempt}")
        };
        let suffix_budget = segment_suffix.chars().count() + collision_suffix.chars().count();
        let prefix_budget = MAX_LEN.saturating_sub(suffix_budget);
        let prefix = format!("gift-{rule_id}-{source}");
        let prefix = prefix.chars().take(prefix_budget).collect::<String>();
        let candidate = format!("{prefix}{segment_suffix}{collision_suffix}");
        if used.insert(candidate.clone()) {
            return candidate;
        }
        attempt += 1;
    }
}

/// 合同明细 4089 的返利政策文本：按返利种类 ID 稳定排序，取类型名去重后
/// 用英文逗号连接；没有命中任何返利种类时返回 None（4089 留空）。
fn rebate_policy_text(
    hits: &std::collections::HashMap<i64, rebate_gift_rules::RebateHit>,
    names: &std::collections::BTreeMap<i64, String>,
) -> Option<String> {
    let mut seen = std::collections::BTreeSet::new();
    let text = names
        .iter()
        .filter(|(type_id, _)| hits.contains_key(type_id))
        .filter_map(|(_, name)| {
            let name = name.trim();
            (!name.is_empty() && seen.insert(name.to_owned())).then_some(name)
        })
        .collect::<Vec<_>>()
        .join(",");
    (!text.is_empty()).then_some(text)
}

/// 提交路径不允许未计价行：试算可以逐行降级用于展示，但提交必须全部行可计价。
fn ensure_all_lines_priced(snapshot: &Snapshot) -> Result<()> {
    if snapshot.line_errors.is_empty() {
        return Ok(());
    }
    Err(Error::lines(snapshot.line_errors.clone()))
}

async fn calculate(
    state: &AppState,
    identity: &Identity,
    input: &OrderInput,
    read: catalog::CatalogRead,
) -> Result<Snapshot> {
    let historical = std::collections::BTreeSet::new();
    calculate_with_history(state, identity, input, read, &historical).await
}

async fn calculate_with_history(
    state: &AppState,
    identity: &Identity,
    input: &OrderInput,
    read: catalog::CatalogRead,
    historical_business_types: &std::collections::BTreeSet<String>,
) -> Result<Snapshot> {
    validate(input)?;
    identity.check_customer(input.customer_id)?;
    manual_terms::validate_order(identity, input)?;
    let customer = state
        .catalog
        .order_customer(input.customer_id, read)
        .await?
        .ok_or_else(|| Error::bad("智邦没有该客户或当前账号不可查看"))?;
    let address = match input.delivery_method {
        Some(DeliveryMethod::Pickup) => String::new(),
        _ if input.address.trim().is_empty() => customer.address.trim().into(),
        _ => input.address.trim().into(),
    };
    if input.delivery_method == Some(DeliveryMethod::Delivery)
        && (address.is_empty() || address.chars().count() > 200)
    {
        return Err(Error::bad("送货订单须填写 1 至 200 字的收货地址"));
    }
    // 自提单不保留物流公司：不显示、不提交，快照也不留存（返回重提/复制仍一致）。
    let logistics_company = match input.delivery_method {
        Some(DeliveryMethod::Pickup) => None,
        _ => input
            .logistics_company
            .as_deref()
            .map(str::trim)
            .filter(|company| !company.is_empty())
            .map(str::to_owned),
    };
    // 选项列表可用时，非空值必须属于智邦当前启用的物流公司；列表降级时只保留
    // 长度/控制字符校验，不因 Bridge 不可用而阻断开单。
    validate_logistics_company_value(state, logistics_company.as_deref()).await?;
    // 生成快照前先校验每行业务类型是否属于智邦最近成功的选项列表。
    validate_business_type_values(state, identity, input, historical_business_types).await?;
    // 所有入口（试算/开单/合同/退回重提）都经过这里：旧 gifts 单向展开为 items，
    // 缺省行补唯一 row_key。后续只认 items 一种编辑表示。
    let normalized = normalized_order_input(input)?;
    let input = &normalized;
    let mut header = input.header.clone();
    if header.date.trim().is_empty() {
        header.date = local_time().date_naive().to_string();
    }
    if header.salesperson.trim().is_empty() {
        header.salesperson.clone_from(&identity.username);
    }
    if header.business_type.trim().is_empty() {
        header.business_type = "正常".into();
    }
    let day = local_time().date_naive();
    // 返利与搭赠只看业务类型：只有「正常」行参与，赠送/促销/样品等其它类型既不生成
    // 自动搭赠、不把数量计入档位门槛，也不参与返利。先按输入行算出归属，
    // 让规则解析和行生成共用同一判断，试算/下单/草稿/复制/退回重提自然一致。
    let (gift_business_type, normal_business_type) = match state.catalog.contract_write_settings() {
        Some(settings) => (
            settings.gift_business_type_value().to_owned(),
            settings.normal_business_type_value().to_owned(),
        ),
        None => ("赠送".to_owned(), "正常".to_owned()),
    };
    let rule_eligible = input
        .items
        .iter()
        .map(|item| {
            item_participates_in_rules(identity, item, &gift_business_type, &normal_business_type)
        })
        .collect::<Vec<_>>();
    // 返利和搭赠都按「行」判断：规则绑定的单位必须与这行的销售单位一致，同单位数量才可比，
    // 不做单位换算。先取本次明细商品，未指定单位时按商品默认单位判断。
    let input_ids = input
        .items
        .iter()
        .map(|item| item.product_id)
        .collect::<Vec<_>>();
    let keyed = state
        .catalog
        .products(customer.id, &input_ids, "", read)
        .await?
        .into_iter()
        .map(|product| (product.id, product))
        .collect::<std::collections::HashMap<_, _>>();
    let mut line_refs = Vec::with_capacity(input.items.len());
    for item in &input.items {
        let unit_id = item
            .unit_id
            .filter(|id| *id > 0)
            .unwrap_or_else(|| keyed.get(&item.product_id).map_or(0, |p| p.unit_id));
        line_refs.push((item.product_id, unit_id));
    }
    let gift_refs = input
        .items
        .iter()
        .zip(&line_refs)
        .zip(&rule_eligible)
        .map(|((item, (product_id, unit_id)), eligible)| {
            (*product_id, *unit_id, item.quantity, *eligible)
        })
        .collect::<Vec<_>>();
    let mut policy_read = state.db.begin().await?;
    let rebates = rebate_gift_rules::resolve_rebates(
        &mut policy_read,
        customer.id,
        customer.category.as_deref(),
        &line_refs,
        day,
    )
    .await?;
    let gifts =
        rebate_gift_rules::resolve_gifts(&mut policy_read, customer.id, &gift_refs, day).await?;
    let rebate_type_names = rebate_types::types(&mut policy_read)
        .await?
        .into_iter()
        .map(|item| (item.id, item.name))
        .collect::<std::collections::BTreeMap<_, _>>();
    let freight_rates = freight::for_customer(&mut policy_read, customer.id).await?;
    let remarks = policy_remarks::for_customer(&mut policy_read, customer.id).await?;
    policy_read.commit().await?;
    // 命中拆分档后在事务外汇总类型、一次取真实选项校验：该 helper 会经池读写
    // system_settings，放在 policy_read 事务内可能与持有连接互相等待耗尽连接池。
    {
        // 拆分类型 → 首个使用该类型的规则（用于报错指向真正失效的那条规则，
        // 而不是 blindly 取 split_rules.first()）；类型保持首次出现顺序，仍只取一次选项。
        let mut split_types: Vec<String> = Vec::new();
        let mut type_rules: std::collections::BTreeMap<String, (i64, String)> =
            std::collections::BTreeMap::new();
        for hit in gifts.iter().flatten() {
            if let Some(split) = &hit.split {
                for segment in split {
                    let value = segment.business_type.trim().to_owned();
                    if value.is_empty() {
                        continue;
                    }
                    if !split_types.contains(&value) {
                        split_types.push(value.clone());
                    }
                    type_rules
                        .entry(value)
                        .or_insert_with(|| (hit.rule_id, hit.label.clone()));
                }
            }
        }
        if !split_types.is_empty() {
            let options = business_type_options_for_state(state, false).await;
            if options.degraded || options.options.is_empty() {
                let (rule_id, label) = type_rules
                    .values()
                    .next()
                    .map(|(id, label)| (*id, label.clone()))
                    .unwrap_or((0, String::new()));
                let rule_desc = format!("规则 {rule_id}「{label}」");
                return Err(Error::bad(&format!(
                    "拆分搭赠{rule_desc}的业务类型当前无法校验，选项服务暂不可用，请稍后重试或请管理员修正规则并停用拆分"
                )));
            }
            if let Some(value) = split_types
                .iter()
                .find(|value| !options.options.iter().any(|option| option.value == **value))
            {
                let (rule_id, label) = type_rules
                    .get(value)
                    .map(|(id, label)| (*id, label.clone()))
                    .unwrap_or((0, String::new()));
                let rule_desc = format!("规则 {rule_id}「{label}」");
                return Err(Error::bad(&format!(
                    "拆分搭赠{rule_desc}的业务类型「{value}」不在智邦当前可选项内，请管理员修正规则或停用该规则后重试"
                )));
            }
        }
    }
    let rebate_bps = rebates.fallback_bps;
    // 先做输入行级校验：销售商品仍按输入批量读取，失败行不再追加加载它的自动赠品；
    // 缺失的销售商品/赠品在下面按所属行降级，不能把整单拖成 400（Issue #16 复审 P2-2）。
    let mut line_errors = validate_lines(input);
    let mut failed = line_errors
        .iter()
        .map(|error| error.index)
        .collect::<std::collections::BTreeSet<_>>();
    let mut ids = Vec::new();
    for (index, item) in input.items.iter().enumerate() {
        if !failed.contains(&index) {
            ids.push(item.product_id);
            ids.extend(gifts[index].iter().map(|rule| rule.gift_product_id));
        }
    }
    if let Some(terms) = &input.manual_terms {
        ids.extend(terms.gifts.iter().map(|gift| gift.product_id));
    }
    ids.sort_unstable();
    ids.dedup();
    let mut products = keyed;
    let missing = ids
        .iter()
        .copied()
        .filter(|id| !products.contains_key(id))
        .collect::<Vec<_>>();
    if !missing.is_empty() {
        for product in state
            .catalog
            .products(customer.id, &missing, "", read)
            .await?
        {
            products.insert(product.id, product);
        }
    }
    // 缺失的销售商品 / 自动赠品按所属输入行降级；手工赠品没有行归属，单独给整单说明。
    for (index, item) in input.items.iter().enumerate() {
        if failed.contains(&index) {
            continue;
        }
        if !products.contains_key(&item.product_id) {
            if item.legacy_gift {
                return Err(Error::bad(&format!(
                    "手工搭赠的商品（ID {}）在智邦档案中已不存在，请移除后重试",
                    item.product_id
                )));
            }
            push_line_error(
                &mut line_errors,
                &mut failed,
                index,
                item.product_id,
                "product_missing",
                "该商品在智邦档案中已下架或不可见，请移除或重新选择",
            );
            continue;
        }
        // 已按赠送处理的行不会再套自动搭赠，自动赠品缺失不应把这一行降级。
        if !line_becomes_gift(item) {
            for rule in &gifts[index] {
                if !products.contains_key(&rule.gift_product_id) {
                    push_line_error(
                        &mut line_errors,
                        &mut failed,
                        index,
                        item.product_id,
                        "gift_product_missing",
                        &format!(
                            "搭赠规则指定的赠品（ID {}）在智邦档案中已不存在，请调整搭赠规则或移除此行",
                            rule.gift_product_id
                        ),
                    );
                    break;
                }
            }
        }
    }
    let mut total = 0;
    let mut freight_cents = 0;
    let mut product_rebate_bps = std::collections::BTreeMap::new();
    let mut product_rebate_per_unit_cents = std::collections::BTreeMap::new();
    let mut lines = Vec::new();
    // 旧快照的手工调价只有 product_id：每件商品最多应用到一条未单独调价的行，
    // 不能像过去那样扩散到同商品的所有明细行。
    let mut legacy_priced_products = std::collections::HashSet::new();
    // 与 lines 一一对应的返利命中，整单优惠分摊、成交价确定后再落行返利。
    let mut line_hits: Vec<Option<rebate_gift_rules::RebateHit>> = Vec::new();
    // 与 lines 一一对应：该行是否按业务类型参与返利/搭赠规则。
    let mut line_rule_eligible: Vec<bool> = Vec::new();
    // 赠品行标识：gift-<规则行 ID>-<来源行 key>；先收齐输入行标识，保证生成后仍唯一。
    let mut used_row_keys = input
        .items
        .iter()
        .filter_map(|item| item.row_key.clone())
        .collect::<std::collections::HashSet<_>>();
    let mut triggered_remarks = std::collections::HashSet::new();
    let mut remark_rebate_lines = Vec::new();
    for (index, item) in input.items.iter().enumerate() {
        if failed.contains(&index) {
            continue;
        }
        let p = &products[&item.product_id];
        // 业务类型显式「赠送」的行是赠品，不需要商品价格；缺价只拦正常销售行。
        let declared_gift = declares_gift(identity, item, &gift_business_type);
        // 只有「赠送」业务类型/旧迁移行可以绕过商品缺价；0 元不代表赠送。
        let gift_intent = declared_gift;
        // 按单位开单：行价格取所选单位的档案价；指定单位价缺失或为零时只降级该行。
        let chosen_unit_id = item.unit_id.filter(|id| *id > 0).unwrap_or(p.unit_id);
        let mut sale = if chosen_unit_id != p.unit_id {
            let Some(unit) = p.units.iter().find(|unit| unit.unit_id == chosen_unit_id) else {
                push_line_error(
                    &mut line_errors,
                    &mut failed,
                    index,
                    item.product_id,
                    "unit_unknown",
                    "所选单位不在该商品的销售单位中",
                );
                continue;
            };
            // 客户专属价方案按单位命中：优先取所选单位的方案价，未命中再回退该单位档案价。
            let other_unit_price = p.units.iter().any(|unit| {
                unit.unit_id != chosen_unit_id && unit.price_cents.is_some_and(|cents| cents > 0)
            });
            match state
                .catalog
                .unit_scheme_lookup(input.customer_id, p.id, chosen_unit_id)
                .await?
            {
                catalog::UnitSchemeLookup::Hit(quote) => {
                    let mut line = Line::new(p, item.quantity, false, chosen_unit_id);
                    line.price_cents = quote.price_cents;
                    line.price_source = Some("scheme".to_owned());
                    line.price_note = None;
                    line.scheme_title = quote.scheme_title.clone();
                    line.effect_from = quote.effect_from.clone();
                    line.effect_to = quote.effect_to.clone();
                    line.unit_name = quote.unit_name.clone();
                    line.refreshed_at = quote.refreshed_at.clone();
                    line
                }
                catalog::UnitSchemeLookup::Miss(reason) => {
                    if unit.price_cents.is_none() && !gift_intent {
                        push_line_error(
                            &mut line_errors,
                            &mut failed,
                            index,
                            item.product_id,
                            "unit_price_missing",
                            "该单位暂无价格，请改选单位",
                        );
                        continue;
                    }
                    let mut line = Line::new(p, item.quantity, false, chosen_unit_id);
                    // 档案单位价成交：该行并未按默认单位的方案价计价，
                    // 即使数值恰好相等也按档案价来源留档并清空方案元数据，
                    // 同时带上「未覆盖该单位/已过期」的可操作说明。
                    // 单位档案价为 0 时先落 0，随后按业务类型判断：正常/促销 400，
                    // 样品/赠送放行。
                    line.price_cents = unit.price_cents.unwrap_or(0);
                    line.price_source = Some("catalog".to_owned());
                    line.price_note = Some(catalog::scheme_note(&reason, other_unit_price));
                    line.scheme_title = None;
                    line.effect_from = None;
                    line.effect_to = None;
                    line.unit_name = None;
                    line.refreshed_at = None;
                    line
                }
            }
        } else {
            // 默认单位价格缺失/非法：正常销售行保持原来的拒绝，提示改选单位；
            // 显式赠送行不需要价格，其它类型的 0 价在下方按业务类型判定。
            if p.price_missing && !gift_intent {
                push_line_error(
                    &mut line_errors,
                    &mut failed,
                    index,
                    item.product_id,
                    "unit_price_missing",
                    "该单位暂无价格，请改选单位",
                );
                continue;
            }
            Line::new(p, item.quantity, false, chosen_unit_id)
        };
        sale.row_key = item.row_key.clone();
        sale.line_origin = Some("items".into());
        let legacy_gift = item.legacy_gift && identity.customer().is_none();
        sale.legacy_gift = legacy_gift;
        if legacy_gift {
            // 旧手工搭赠迁移到 items：保留原业务类型/政策/来源，避免变成正常销售行。
            sale.policy = item.policy.clone();
            sale.source_product_id = item.source_product_id;
        }
        if declared_gift {
            sale.price_cents = 0;
        }
        if sale.price_cents < 0 {
            push_line_error(
                &mut line_errors,
                &mut failed,
                index,
                item.product_id,
                "unit_price_invalid",
                "销售商品成交价不能为负数",
            );
            continue;
        }
        if !item.legacy_gift
            && (item.quantity < p.minimum_quantity || item.quantity % p.quantity_multiple != 0)
        {
            push_line_error(
                &mut line_errors,
                &mut failed,
                index,
                item.product_id,
                "quantity_rule",
                &format!(
                    "{}起订 {} {}，订购数量须为 {} 的倍数",
                    p.name, p.minimum_quantity, p.unit, p.quantity_multiple
                ),
            );
            continue;
        }
        let manual_price = if declared_gift {
            None
        } else if let Some(terms) = input.manual_terms.as_ref() {
            // 新请求按 row_key 精确定位；同一商品的多行互不影响。
            let row_price = item.row_key.as_deref().and_then(|row_key| {
                terms
                    .prices
                    .iter()
                    .find(|price| price.row_key.as_deref() == Some(row_key))
            });
            match row_price {
                Some(price) => Some(price),
                // 旧格式仍可读：只落到第一条没有自己调价的同商品行。
                None if legacy_priced_products.insert(item.product_id) => terms
                    .prices
                    .iter()
                    .find(|price| price.row_key.is_none() && price.product_id == item.product_id),
                None => None,
            }
        } else {
            None
        };
        if let Some(price) = manual_price {
            sale.catalog_price_cents = Some(sale.price_cents);
            sale.price_cents = price.price_cents;
            // 手工调价后成交价来自调价授权，不再代表客户专属价方案。
            sale.price_source = Some("catalog".into());
            sale.price_note = None;
            sale.scheme_title = None;
            sale.effect_from = None;
            sale.effect_to = None;
            sale.unit_name = None;
            sale.refreshed_at = None;
        }
        sale.auxiliary_quantity.clone_from(&item.auxiliary_quantity);
        // 客户视图不暴露、也不接受内部业务类型配置；只由员工在行上指定。
        if identity.customer().is_none() {
            let business_type = normalized_business_type(item.business_type.as_deref());
            sale.business_type_verified = business_type.clone();
            sale.business_type = business_type;
        }
        // 0 元只允许「样品」或「赠送」：赠品稍后归一到 0；样品保留 0 且不是 gift。
        let sample_line = sale.business_type.as_deref() == Some("样品");
        if sale.price_cents == 0 && !declared_gift && !sample_line {
            return Err(Error::bad(
                "成交价需大于 0；如需 0 元请选择业务类型「样品」或「赠送」",
            ));
        }
        // 「赠送」由业务类型表达。行保持在 items 里，
        // 不再搬到 manual_terms.gifts：同一商品的正常行和赠品行各自独立。
        if declared_gift {
            sale.gift = true;
            sale.price_cents = 0;
            // 旧手工搭赠的自定义业务类型（如「补损」）保留；新赠品行统一写「赠送」。
            let business_type = if item.legacy_gift {
                sale.business_type
                    .clone()
                    .or_else(|| Some(gift_business_type.clone()))
            } else {
                Some(gift_business_type.clone())
            };
            sale.business_type = business_type.clone();
            sale.business_type_verified = business_type;
            // 业务类型「赠送」由员工手工决定，报表按人工搭赠归类；
            // 自动搭赠行在下面单独生成，仍保留规则来源。
            sale.rule_source = Some("manual".into());
            // 4089 只写来源，不写历史 policy（旧数据可能是「手工搭赠」）。
            sale.discount_policy = Some("手工赠送".into());
            // 新手工赠送行不再默认「0 元搭赠」：0 元只由业务类型「赠送」决定，
            // 政策留空时合同只显示来源前缀，避免把价格和来源混成一个误导性政策。
            if sale.policy.is_none() && item.legacy_gift {
                sale.policy = Some("手工搭赠".into());
            }
        }
        sale.warehouse.clone_from(&item.warehouse);
        sale.storage_location.clone_from(&item.storage_location);
        sale.outbound_method.clone_from(&item.outbound_method);
        sale.note.clone_from(&item.note);
        sale.points = item.points;
        // 手填运费优先于客户运费规则；都没命中时记为「无运费」。
        // 搭赠行不继承来源行的手填值：赠品按赠品商品自己的规则计费。
        let manual_unit = match manual_freight_cents(item.freight_unit_cents.as_ref()) {
            Ok(unit) => unit,
            Err(message) => {
                push_line_error(
                    &mut line_errors,
                    &mut failed,
                    index,
                    item.product_id,
                    "freight_unit_invalid",
                    message,
                );
                continue;
            }
        };
        let (unit_cents, freight_source) = if let Some(unit) = manual_unit {
            (unit, "manual")
        } else if let Some(unit) = freight_rates.get(&item.product_id).copied() {
            (unit, "rule")
        } else {
            (0, "none")
        };
        sale.freight_unit_cents = manual_unit;
        sale.freight_source = freight_source.into();
        sale.freight_cents = unit_cents * item.quantity;
        // 搭赠行先算好再和销售行一起提交：搭赠规则本身不合法时整行降级，
        // 不能留下「有金额、没赠品」的半行结果。已经是赠品的行不再套自动搭赠。
        // 同一商品可能同时命中多条搭赠规则：每条规则各生成一行赠品，行标识按
        // 「gift-<规则行 ID>-<来源行 key>」区分，合同 4089 与各自规则名对应。
        let mut gift_lines = Vec::new();
        let mut gift_failed = false;
        if !sale.gift && rule_eligible[index] {
            for rule in &gifts[index] {
                let uses = if rule.repeat {
                    (item.quantity / rule.buy_quantity).min(rule.max_uses.unwrap_or(i64::MAX))
                } else {
                    1
                };
                let Some(quantity) = uses
                    .checked_mul(rule.gift_quantity)
                    .filter(|n| *n <= 100_000)
                else {
                    push_line_error(
                        &mut line_errors,
                        &mut failed,
                        index,
                        item.product_id,
                        "gift_quantity",
                        "搭赠数量超出上限",
                    );
                    gift_failed = true;
                    break;
                };
                let gift_product = &products[&rule.gift_product_id];
                // 赠品行用档位指定的礼品单位；没指定时跟随赠品商品自身的默认单位。
                let gift_unit_id = match rule.gift_unit_id {
                    Some(unit_id) => {
                        if !gift_product
                            .units
                            .iter()
                            .any(|unit| unit.unit_id == unit_id)
                        {
                            push_line_error(
                                &mut line_errors,
                                &mut failed,
                                index,
                                item.product_id,
                                "gift_unit_invalid",
                                &format!(
                                    "搭赠规则指定的赠品单位（ID {}）不属于赠品「{}」的销售单位",
                                    unit_id, gift_product.name
                                ),
                            );
                            gift_failed = true;
                            break;
                        }
                        unit_id
                    }
                    None => gift_product.unit_id,
                };
                // 拆分档按配置顺序逐段生成：每段 quantity × uses，仍是规则赠品、0 元、
                // 不计整单金额与返利/搭赠基数，4089 沿用档位规则名，运费按段数量计。
                let segments: Vec<(i64, Option<String>, Option<usize>)> = match &rule.split {
                    Some(split) => split
                        .iter()
                        .enumerate()
                        .map(|(segment_index, segment)| {
                            (
                                segment.quantity * uses,
                                Some(segment.business_type.trim().to_owned()),
                                Some(segment_index),
                            )
                        })
                        .collect(),
                    None => vec![(quantity, None, None)],
                };
                for (segment_quantity, segment_business_type, segment_index) in segments {
                    let mut line = Line::new(gift_product, segment_quantity, true, gift_unit_id);
                    line.policy = Some(rule.label.clone());
                    line.discount_policy = Some(rule.label.clone());
                    line.source_product_id = Some(item.product_id);
                    line.rule_source = Some(rule.source.clone());
                    line.line_origin = Some("rule_gift".into());
                    line.row_key = Some(gift_row_key(
                        rule.rule_id,
                        item.row_key.as_deref().unwrap_or("row"),
                        segment_index,
                        &mut used_row_keys,
                    ));
                    if let Some(business_type) = segment_business_type {
                        line.business_type = Some(business_type.clone());
                        line.business_type_verified = Some(business_type);
                    }
                    line.warehouse.clone_from(&item.warehouse);
                    line.storage_location.clone_from(&item.storage_location);
                    line.outbound_method.clone_from(&item.outbound_method);
                    line.note = format!("搭赠｜{}", rule.label);
                    line.freight_source = if freight_rates.contains_key(&rule.gift_product_id) {
                        "rule".into()
                    } else {
                        "none".into()
                    };
                    line.freight_cents = freight_rates
                        .get(&rule.gift_product_id)
                        .copied()
                        .unwrap_or(0)
                        * segment_quantity;
                    gift_lines.push(line);
                }
            }
        }
        // 任一规则不合法时整行降级，不能留下「有金额、没赠品」的半行结果。
        if gift_failed {
            continue;
        }
        let amount = sale.price_cents * item.quantity;
        // 赠品行（业务类型「赠送」/旧 gifts 迁移）不计金额与返利；
        // 只有业务类型「正常」的行参与返利与自动搭赠，其它类型留 0。
        let line_eligible = sale.is_normal_for_rules(&normal_business_type);
        // 4089 政策文本：正常行写本行触发的返利类型名，按类型 ID 稳定排序并去重；
        // 赠品行在上方按规则名/手工赠送单独写入。
        if line_eligible {
            sale.discount_policy = rebate_policy_text(&rebates.lines[index], &rebate_type_names);
        }
        let normal = if line_eligible {
            rebates.lines[index].get(&rebate_types::NORMAL)
        } else {
            None
        };
        total += amount;
        if let Some(hit) = normal {
            // 商品级兜底只由「全部单位」的规则写入：指定单位规则不能代表商品其它单位。
            if hit.unit_id.is_none() {
                if let Some(per_unit) = hit.per_unit_cents {
                    product_rebate_per_unit_cents.insert(item.product_id, per_unit);
                } else {
                    product_rebate_bps.insert(item.product_id, hit.rate_bps);
                }
            }
            sale.rule_source = Some(hit.source.clone());
        }
        freight_cents += sale.freight_cents;
        line_hits.push(normal.cloned());
        line_rule_eligible.push(line_eligible);
        if remarks.contains_key(&item.product_id) {
            if gift_lines.iter().any(|line| {
                line.quantity > 0
                    && line.rule_source.as_deref() == Some(rebate_gift_rules::SOURCE_GIFT_CUSTOMER)
            }) {
                triggered_remarks.insert(item.product_id);
            }
            if line_eligible {
                remark_rebate_lines.push((index, lines.len()));
            }
        }
        lines.push(sale);
        for line in gift_lines {
            freight_cents += line.freight_cents;
            line_hits.push(None);
            line_rule_eligible.push(false);
            lines.push(line);
        }
    }
    if lines.len() > 200 {
        return Err(Error::bad("销售和搭赠明细合计不可超过 200 行"));
    }
    if total > 100_000_000_000 {
        return Err(Error::bad("订单金额超出上限"));
    }
    if freight_cents > 100_000_000_000 {
        return Err(Error::bad("订单运费超出上限"));
    }
    let mut discount_cents = match header.discount_mode {
        DiscountMode::Amount => header.discount_value,
        DiscountMode::Rate => {
            ((i128::from(total) * i128::from(header.discount_value) + 5_000) / 10_000) as i64
        }
    };
    if line_errors.is_empty() {
        // 全部行都能计价时才按整单金额判断优惠上限；有未计价行时金额不完整，
        // 只能先按已计价金额封顶、返回可展示的占位数字，等修复后重新试算再判。
        if discount_cents > total {
            return Err(Error::bad("整单优惠不可超过商品金额"));
        }
    } else if discount_cents > total {
        discount_cents = total;
    }
    allocate_discount(&mut lines, discount_cents, total);
    // 行返利必须在整单优惠分摊之后算：返利口径是「成交价×数量 − 分摊优惠」。
    for ((line, hit), eligible) in lines.iter_mut().zip(line_hits).zip(line_rule_eligible) {
        if let Some(hit) = hit {
            line.rebate_cents = Some(match hit.per_unit_cents {
                Some(amount) => amount * line.quantity,
                None => {
                    (line.price_cents * line.quantity - line.discount_cents) * hit.rate_bps / 10_000
                }
            });
        } else if !line.gift && !eligible {
            // 非「正常」类型不参与返利：留 Some(0)，合同 4092/4093 写 0.00；
            // 不能留 None，否则同商品正常行的商品级兜底会把这行也带出返利。
            line.rebate_cents = Some(0);
        }
    }
    let mut rebate_policies = Vec::new();
    // 同一商品同一种类同一单位只保留一条，避免重复行把返利算两遍。
    let mut seen = std::collections::BTreeSet::new();
    for (index, entries) in rebates.lines.iter().enumerate() {
        // 已降级的行没有成交金额，不把它的规则带进整单返利统计；
        // 非「正常」类型也不参与返利，规则不进入统计。
        if failed.contains(&index) || !rule_eligible[index] {
            continue;
        }
        let product_id = line_refs[index].0;
        for (type_id, hit) in entries {
            // 正常返利也要作为行级策略传入：商品级兜底表没法表达「只对某个单位生效的规则」。
            if seen.insert((product_id, *type_id, hit.unit_id)) {
                rebate_policies.push(rebate_types::Policy {
                    customer_id: customer.id,
                    product_id,
                    rate: rebate_types::Rate {
                        type_id: *type_id,
                        rate_bps: hit.rate_bps,
                        per_unit_cents: hit.per_unit_cents,
                        unit_id: hit.unit_id,
                    },
                });
            }
        }
    }
    let rebate_by_type = rebate_types::calculate(
        &lines,
        &rebate_policies,
        &normal_business_type,
        &mut product_rebate_bps,
        &mut product_rebate_per_unit_cents,
    );
    let mut customer_rebate_numerators = std::collections::HashMap::new();
    for (input_index, line_index) in remark_rebate_lines {
        let line = &lines[line_index];
        for (kind, hit) in &rebates.lines[input_index] {
            if hit.source == rebate_gift_rules::SOURCE_CUSTOMER_PRODUCT {
                *customer_rebate_numerators
                    .entry((line.product_id, *kind))
                    .or_default() +=
                    rebate_types::numerator(line, hit.rate_bps, hit.per_unit_cents);
            }
        }
    }
    triggered_remarks.extend(
        customer_rebate_numerators
            .into_iter()
            .filter(|(_, numerator)| rebate_types::round_cents(*numerator) > 0)
            .map(|((product_id, _), _)| product_id),
    );
    let contract_remark = if triggered_remarks.is_empty() {
        None
    } else {
        let parts = std::iter::once(input.remark.as_str())
            .filter(|remark| !remark.is_empty())
            .chain(
                input
                    .items
                    .iter()
                    .filter(|item| triggered_remarks.remove(&item.product_id))
                    .map(|item| remarks[&item.product_id].as_str()),
            )
            .collect::<Vec<_>>();
        Some(parts.join("\n"))
    };
    line_errors.sort_by_key(|error| error.index);
    if state
        .catalog
        .contract_write_settings()
        .is_some_and(|settings| settings.writes_base_quantity())
    {
        base_quantity::fill(&state.catalog, &products, &mut lines).await?;
    }
    Ok(Snapshot {
        customer_name: customer.name.clone(),
        zhibang_name: customer.name,
        customer_category: customer.category,
        address,
        delivery_method: input.delivery_method,
        freight_mode: input.freight_mode.clone(),
        logistics_company,
        manual_terms: input.manual_terms.clone(),
        rebate_bps,
        header,
        discount_cents,
        rebate_cents: Some(rebate_by_type.values().sum()),
        rebate_by_type,
        product_rebate_bps,
        product_rebate_per_unit_cents,
        total_cents: total - discount_cents,
        freight_cents,
        contract_remark,
        lines,
        line_errors,
    })
}

#[derive(Deserialize)]
struct Search {
    search: Option<String>,
    customer_id: Option<i64>,
    product_id: Option<i64>,
}

fn search_text(value: Option<&str>) -> Result<&str> {
    let q = value.unwrap_or_default().trim();
    if q.chars().count() > 80 {
        return Err(Error::bad("检索长度最多 80 字"));
    }
    Ok(q)
}

async fn customers(
    identity: Identity,
    State(state): State<AppState>,
    Query(q): Query<Search>,
) -> Result<Json<Vec<Customer>>> {
    if let Some(id) = q.customer_id {
        identity.check_customer(id)?;
    }
    let query = search_text(q.search.as_deref())?;
    let id = identity.customer().or(q.customer_id);
    let detailed = id.is_some() && query.is_empty();
    let mut result = if let Some(id) = id.filter(|_| detailed) {
        state
            .catalog
            .order_customer(id, catalog::CatalogRead::Cached)
            .await?
            .into_iter()
            .collect()
    } else {
        state.catalog.customers(id, query).await?
    };
    if identity.customer().is_some() {
        for customer in &mut result {
            customer.category = None;
            customer.code = None;
        }
    }
    Ok(Json(result))
}

async fn products(
    identity: Identity,
    State(state): State<AppState>,
    Query(q): Query<Search>,
) -> Result<Json<Vec<Product>>> {
    if q.product_id.is_some_and(|id| !rules::valid_id(id)) {
        return Err(Error::bad("商品 ID 无效"));
    }
    let id = q
        .customer_id
        .filter(|i| *i > 0)
        .ok_or_else(|| Error::bad("请先选择客户"))?;
    identity.check_customer(id)?;
    if state.catalog.customers(Some(id), "").await?.is_empty() {
        return Err(Error::missing("智邦没有该客户或当前账号不可查看"));
    }
    let rows = state
        .catalog
        .products(
            id,
            q.product_id.as_slice(),
            search_text(q.search.as_deref())?,
            catalog::CatalogRead::Cached,
        )
        .await?;
    // 客户身份不返回方案内部信息，保留价格来源与原因供徽标展示。
    let customer = identity.customer();
    Ok(Json(
        rows.into_iter()
            .map(|mut p| {
                if customer.is_some() {
                    p.scheme = None;
                }
                p
            })
            .filter(|p| customer.is_none() || p.price_cents > 0)
            .collect(),
    ))
}

#[derive(Deserialize)]
struct UnitQuery {
    product_id: Option<i64>,
}

#[derive(Serialize)]
struct UnitOption {
    unit_id: i64,
    name: String,
}

#[derive(Serialize)]
struct ProductUnits {
    product_id: i64,
    units: Vec<UnitOption>,
    default_unit_id: Option<i64>,
}

/// 商品销售单位字典：与客户无关（价格方案才按客户），规则编辑器要在没有客户上下文时也能列出单位。
async fn product_units(
    _identity: Identity,
    State(state): State<AppState>,
    Query(q): Query<UnitQuery>,
) -> Result<Json<ProductUnits>> {
    let product_id = q
        .product_id
        .filter(|id| rules::valid_id(*id))
        .ok_or_else(|| Error::bad("商品 ID 无效"))?;
    let rows = state
        .catalog
        .products(0, &[product_id], "", catalog::CatalogRead::Cached)
        .await?;
    let product = rows
        .into_iter()
        .find(|product| product.id == product_id)
        .ok_or_else(|| Error::missing("智邦没有该商品或当前账号不可查看"))?;
    Ok(Json(ProductUnits {
        product_id,
        default_unit_id: (product.unit_id > 0).then_some(product.unit_id),
        units: product
            .units
            .into_iter()
            .map(|unit| UnitOption {
                unit_id: unit.unit_id,
                name: unit.name,
            })
            .collect(),
    }))
}

async fn quote(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<OrderInput>,
) -> Result<Json<Snapshot>> {
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Cached).await?;
    if snapshot.line_errors.is_empty() {
        snapshot.validate_new_contract_remark(&input.remark)?;
    }
    let mut snapshot = snapshot.for_viewer(&identity);
    snapshot.attach_contract_detail(state.catalog.contract_write_settings());
    if identity.customer().is_some() {
        // 派生预览也会按行值回填业务类型；客户视图同样裁掉，避免绕过快照裁剪。
        for line in &mut snapshot.lines {
            if let Some(detail) = &mut line.contract_detail {
                detail.business_type = None;
                detail.mapped.retain(|key| *key != "base_quantity");
            }
        }
    }
    Ok(Json(snapshot))
}

const ORDER_SCOPE: &str =
    "o.deleted_at IS NULL AND (? OR (CASE WHEN ? IS NOT NULL THEN o.customer_id=?
    ELSE o.created_by=? END))";

async fn read_order(conn: &mut SqliteConnection, id: &str, identity: &Identity) -> Result<Order> {
    sqlx::query_as::<_, Order>(&format!("{ORDER_FIELDS} WHERE o.id=? AND {ORDER_SCOPE}"))
        .bind(id)
        .bind(identity.all_orders())
        .bind(identity.customer())
        .bind(identity.customer())
        .bind(identity.owner())
        .fetch_optional(conn)
        .await?
        .ok_or_else(|| Error::missing("订单不存在"))
}

fn visible_order(order: Order, identity: &Identity) -> Result<Value> {
    let snapshot = serde_json::from_str::<Snapshot>(&order.snapshot)?.for_viewer(identity);
    let can_edit = identity.can_access(order.created_by.as_deref());
    let can_review = identity.can_review(order.customer_id);
    let can_manage_contract = identity.customer().is_none() && (can_edit || can_review);
    let can_delete = order.state == "pending"
        && !order.contract_submitted
        && order.zhibang_number.is_none()
        && (can_edit || can_review);
    let mut value = json!({
        "order": order, "snapshot": snapshot,
        "can_edit": can_edit, "can_review": can_review, "can_manage_contract": can_manage_contract,
        "can_delete": can_delete
    });
    if identity.customer().is_some() {
        let fields = value["order"].as_object_mut().expect("serialized order");
        for key in [
            "created_by",
            "source",
            "zhibang_number",
            "zhibang_id",
            "contract_submitted",
        ] {
            fields.remove(key);
        }
    }
    Ok(value)
}

async fn existing_request(
    db: &mut SqliteConnection,
    id: &str,
    request_body: &str,
    identity: &Identity,
) -> Result<Option<Value>> {
    let existing = sqlx::query_as::<_, (String, Option<String>)>(
        "SELECT request_body,created_by FROM orders WHERE id=?",
    )
    .bind(id)
    .fetch_optional(&mut *db)
    .await?;
    match existing {
        Some((_, owner)) if !identity.can_access(owner.as_deref()) => {
            Err(Error::missing("订单不存在"))
        }
        Some((body, _)) if body != request_body => {
            Err(Error::conflict("该请求编号已用于不同的订单"))
        }
        Some(_) => Ok(Some(visible_order(
            read_order(db, id, identity).await?,
            identity,
        )?)),
        None => Ok(None),
    }
}

async fn create(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<OrderInput>,
) -> Result<Json<Value>> {
    audit::order(
        "create",
        input.request_id.to_string(),
        create_order(identity, state, input),
    )
    .await
}

/// 需要留痕的手填运费行：(product_id, unit_cents, quantity)，在订单事务内写库。
fn manual_freight_entries(snapshot: &Snapshot) -> Vec<(i64, i64, i64)> {
    snapshot
        .lines
        .iter()
        .filter(|line| line.freight_source == "manual")
        .map(|line| {
            (
                line.product_id,
                line.freight_unit_cents.unwrap_or(0),
                line.quantity,
            )
        })
        .collect()
}

async fn create_order(
    identity: Identity,
    state: AppState,
    input: OrderInput,
) -> Result<Json<Value>> {
    require_invoice_type(&input.header)?;
    let id = input.request_id.to_string();
    let request_body = serde_json::to_string(&input)?;
    {
        let mut conn = state.db.acquire().await?;
        if let Some(order) = existing_request(&mut conn, &id, &request_body, &identity).await? {
            return Ok(Json(order));
        }
    }
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Fresh).await?;
    // 试算可以逐行降级，但提交必须全部行可计价：服务端重新算过，不信任客户端的部分价格。
    ensure_all_lines_priced(&snapshot)?;
    snapshot.validate_new_contract_remark(&input.remark)?;
    require_logistics_company_for_delivery(&state, &identity, &snapshot).await?;
    validate_logistics_company_mapping(&state, &snapshot)?;
    if input.expected.as_ref() != Some(&snapshot.clone().for_viewer(&identity)) {
        return Err(Error::conflict(
            "价格、赠品或客户资料已变化，正在更新试算；请等待更新后重试",
        ));
    }
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    if let Some(order) = existing_request(&mut tx, &id, &request_body, &identity).await? {
        return Ok(Json(order));
    }
    if let Some(reference) = &input.draft {
        drafts::remove(&mut tx, &identity, reference).await?;
    }
    let now = local_time();
    let number = next_order_number(&mut tx, &state.order_number_prefix, &now).await?;
    sqlx::query("INSERT INTO orders(id,number,customer_id,state,created_at,snapshot,total_cents,remark,request_body,created_by,source)
                 VALUES(?,?,?,'pending',?,?,?,?,?,?,?)")
        .bind(&id).bind(number.as_str()).bind(input.customer_id).bind(now.to_rfc3339())
        .bind(serde_json::to_string(&snapshot)?).bind(snapshot.contract_total_cents()).bind(&input.remark)
        .bind(request_body).bind(Some(identity.username.as_str()))
        .bind(if identity.customer().is_some() { "customer" } else { "staff" })
        .execute(&mut *tx).await?;
    let manual_entries = manual_freight_entries(&snapshot);
    freight::record_manual_entries(
        &mut tx,
        &id,
        &number,
        input.customer_id,
        &manual_entries,
        Some(&identity.username),
        &now.to_rfc3339(),
    )
    .await?;
    let order = read_order(&mut tx, &id, &identity).await?;
    tx.commit().await?;
    Ok(Json(visible_order(order, &identity)?))
}

/// 在订单事务内按 Asia/Shanghai 自然日取下一个订单编号。
///
/// 计数表用 UPSERT ... RETURNING 原子递增；递增与订单写入同属一个事务，
/// 事务回滚不会消耗序号。历史手工编号已占用时继续向后取号，最多尝试 1000 次。
async fn next_order_number(
    db: &mut SqliteConnection,
    prefix: &str,
    now: &chrono::DateTime<FixedOffset>,
) -> Result<String> {
    let day = now.format("%Y%m%d").to_string();
    for _ in 0..1000 {
        let seq: i64 = sqlx::query_scalar(
            "INSERT INTO order_number_counters(day,last_seq) VALUES(?,1)
             ON CONFLICT(day) DO UPDATE SET last_seq=last_seq+1
             RETURNING last_seq",
        )
        .bind(&day)
        .fetch_one(&mut *db)
        .await?;
        let number = format!("{prefix}{day}-{seq:04}");
        let taken =
            sqlx::query_scalar::<_, bool>("SELECT EXISTS(SELECT 1 FROM orders WHERE number=?)")
                .bind(&number)
                .fetch_one(&mut *db)
                .await?;
        if !taken {
            return Ok(number);
        }
    }
    Err(Error::conflict("今日订单编号已全部占用，请次日再试"))
}

async fn create_contract_order(
    identity: Identity,
    State(state): State<AppState>,
    Json(input): Json<OrderInput>,
) -> Result<Json<Value>> {
    audit::order(
        "create_contract",
        input.request_id.to_string(),
        create_and_submit(identity, state, input),
    )
    .await
}

async fn create_and_submit(
    identity: Identity,
    state: AppState,
    input: OrderInput,
) -> Result<Json<Value>> {
    identity.require_staff()?;
    require_invoice_type(&input.header)?;
    if identity.token.is_none() || state.catalog.contract_write_settings().is_none() {
        return Err(Error(
            StatusCode::SERVICE_UNAVAILABLE,
            "请使用已启用合同写入的智邦账号开单".into(),
        ));
    }
    let id = input.request_id.to_string();
    let request_body = serde_json::to_string(&input)?;
    {
        let mut conn = state.db.acquire().await?;
        if let Some(existing) = existing_request(&mut conn, &id, &request_body, &identity).await? {
            if existing["order"]["state"] != "approved" {
                return Err(Error::conflict("该请求编号已用于尚未确认的本地订单"));
            }
            return contract_write::submit(identity, State(state), Path(id)).await;
        }
    }
    let snapshot = calculate(&state, &identity, &input, catalog::CatalogRead::Fresh).await?;
    // 试算可以逐行降级，但提交必须全部行可计价：服务端重新算过，不信任客户端的部分价格。
    ensure_all_lines_priced(&snapshot)?;
    snapshot.validate_new_contract_remark(&input.remark)?;
    require_logistics_company_for_delivery(&state, &identity, &snapshot).await?;
    if input.expected.as_ref() != Some(&snapshot.clone().for_viewer(&identity)) {
        return Err(Error::conflict(
            "价格、优惠、赠品或客户资料已变化，正在更新试算；请等待更新后重试",
        ));
    }
    state
        .catalog
        .contract_write_settings()
        .expect("checked above")
        .validate_order_mappings(&snapshot)?;
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    if let Some(existing) = existing_request(&mut tx, &id, &request_body, &identity).await? {
        if existing["order"]["state"] != "approved" {
            return Err(Error::conflict("该请求编号已用于尚未确认的本地订单"));
        }
        tx.rollback().await?;
        return contract_write::submit(identity, State(state), Path(id)).await;
    }
    let now = local_time();
    let number = next_order_number(&mut tx, &state.order_number_prefix, &now).await?;
    if let Some(reference) = &input.draft {
        drafts::remove(&mut tx, &identity, reference).await?;
    }
    sqlx::query(
        "INSERT INTO orders(id,number,customer_id,state,created_at,approved_at,snapshot,total_cents,remark,request_body,created_by,source)
         VALUES(?,?,?,'approved',?,?,?,?,?,?,?,'staff')",
    )
    .bind(&id)
    .bind(&number)
    .bind(input.customer_id)
    .bind(now.to_rfc3339())
    .bind(now.to_rfc3339())
    .bind(serde_json::to_string(&snapshot)?)
    .bind(snapshot.contract_total_cents())
    .bind(&input.remark)
    .bind(request_body)
    .bind(Some(identity.username.as_str()))
    .execute(&mut *tx)
    .await?;
    let manual_entries = manual_freight_entries(&snapshot);
    freight::record_manual_entries(
        &mut tx,
        &id,
        &number,
        input.customer_id,
        &manual_entries,
        Some(&identity.username),
        &now.to_rfc3339(),
    )
    .await?;
    sqlx::query("INSERT INTO contract_exports(order_id,external_number) VALUES(?,?)")
        .bind(&id)
        .bind(&number)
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
    tx.commit().await?;
    contract_write::submit(identity, State(state), Path(id)).await
}

#[derive(Deserialize, Serialize)]
struct Resubmission {
    return_revision: i64,
    input: OrderInput,
}

async fn resubmission_exists(
    conn: &mut SqliteConnection,
    order: &Order,
    request_id: &str,
    body: &str,
    revision: i64,
) -> Result<bool> {
    let receipt: Option<(String, String)> =
        sqlx::query_as("SELECT order_id,request_body FROM order_resubmissions WHERE request_id=?")
            .bind(request_id)
            .fetch_optional(&mut *conn)
            .await?;
    if let Some((order_id, saved_body)) = receipt {
        if order_id == order.id && saved_body == body {
            return Ok(true);
        }
        return Err(Error::conflict("该请求编号已用于其他修改"));
    }
    if order.state != "returned" || order.return_revision != revision {
        return Err(Error::conflict("订单状态已变化，请刷新后重新打开编辑"));
    }
    Ok(false)
}

async fn resubmit(
    identity: Identity,
    State(state): State<AppState>,
    Path(id): Path<String>,
    Json(edit): Json<Resubmission>,
) -> Result<Json<Value>> {
    audit::order(
        "resubmit",
        id.clone(),
        resubmit_order(identity, state, id, edit),
    )
    .await
}

async fn resubmit_order(
    identity: Identity,
    state: AppState,
    id: String,
    edit: Resubmission,
) -> Result<Json<Value>> {
    if edit.input.draft.is_some() {
        return Err(Error::bad("退回重提请使用原订单"));
    }
    require_invoice_type(&edit.input.header)?;
    let request_id = edit.input.request_id.to_string();
    let body = serde_json::to_string(&edit)?;
    let historical_business_types = {
        let mut conn = state.db.acquire().await?;
        let order = read_order(&mut conn, &id, &identity).await?;
        auth::permitted(identity.can_access(order.created_by.as_deref()))?;
        // 退回重提沿用原订单快照里「服务端当时已校验通过」的行值：只有原值与
        // 校验标记一致的历史值可免于再次校验，客户端新改的值仍对照当前选项。
        let previous: Snapshot = serde_json::from_str(&order.snapshot)?;
        let historical = previous
            .lines
            .iter()
            .filter_map(
                |line| match (&line.business_type, &line.business_type_verified) {
                    (Some(value), Some(verified)) if value == verified => Some(value.clone()),
                    _ => None,
                },
            )
            .collect::<std::collections::BTreeSet<_>>();
        if resubmission_exists(&mut conn, &order, &request_id, &body, edit.return_revision).await? {
            return Ok(Json(visible_order(order, &identity)?));
        }
        historical
    };
    let snapshot = calculate_with_history(
        &state,
        &identity,
        &edit.input,
        catalog::CatalogRead::Fresh,
        &historical_business_types,
    )
    .await?;
    ensure_all_lines_priced(&snapshot)?;
    snapshot.validate_new_contract_remark(&edit.input.remark)?;
    require_logistics_company_for_delivery(&state, &identity, &snapshot).await?;
    validate_logistics_company_mapping(&state, &snapshot)?;
    if edit.input.expected.as_ref() != Some(&snapshot.clone().for_viewer(&identity)) {
        return Err(Error::conflict(
            "价格、赠品或客户资料已变化，正在更新试算；请等待更新后重试",
        ));
    }
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    let order = read_order(&mut tx, &id, &identity).await?;
    auth::permitted(identity.can_access(order.created_by.as_deref()))?;
    if resubmission_exists(&mut tx, &order, &request_id, &body, edit.return_revision).await? {
        return Ok(Json(visible_order(order, &identity)?));
    }
    sqlx::query(
        "INSERT INTO order_resubmissions
         (request_id,order_id,return_revision,request_body,previous_snapshot,previous_remark,submitted_at)
         VALUES(?,?,?,?,?,?,?)",
    )
    .bind(request_id).bind(&id).bind(edit.return_revision).bind(body)
    .bind(order.snapshot).bind(order.remark).bind(local_time().to_rfc3339())
    .execute(&mut *tx).await?;
    sqlx::query("UPDATE orders SET customer_id=?,state='pending',snapshot=?,total_cents=?,remark=? WHERE id=?")
        .bind(edit.input.customer_id).bind(serde_json::to_string(&snapshot)?)
        .bind(snapshot.contract_total_cents()).bind(&edit.input.remark).bind(&id)
        .execute(&mut *tx).await?;
    // 重提会替换快照，手填运费留档跟着换成最近一次提交的口径：先清掉该订单的旧记录，
    // 再按新快照写入；同一订单重复重提不会叠加出重复留档，全部在同一事务内提交或回滚。
    let entries = manual_freight_entries(&snapshot);
    sqlx::query("DELETE FROM freight_manual_entries WHERE order_id=?")
        .bind(&id)
        .execute(&mut *tx)
        .await?;
    if !entries.is_empty() {
        freight::record_manual_entries(
            &mut tx,
            &id,
            &order.number,
            edit.input.customer_id,
            &entries,
            Some(&identity.username),
            &local_time().to_rfc3339(),
        )
        .await?;
    }
    let order = read_order(&mut tx, &id, &identity).await?;
    tx.commit().await?;
    Ok(Json(visible_order(order, &identity)?))
}

#[derive(Deserialize, Default)]
struct Filters {
    month: Option<String>,
    date_from: Option<String>,
    date_to: Option<String>,
    customer_id: Option<i64>,
    state: Option<String>,
    search: Option<String>,
    operator: Option<String>,
    contract_status: Option<ContractStatus>,
    has_gifts: Option<bool>,
    #[serde(skip)]
    approved_month: Option<String>,
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum ContractStatus {
    Linked,
    Pending,
    Uncertain,
}

fn checked_month(value: Option<String>) -> Result<String> {
    let month = value.unwrap_or_else(|| local_time().format("%Y-%m").to_string());
    if month.len() != 7
        || chrono::NaiveDate::parse_from_str(&format!("{month}-01"), "%Y-%m-%d").is_err()
    {
        return Err(Error::bad("月份格式为 YYYY-MM"));
    }
    Ok(month)
}

fn checked_date(value: Option<&str>, label: &str) -> Result<Option<String>> {
    let Some(text) = value.map(str::trim).filter(|text| !text.is_empty()) else {
        return Ok(None);
    };
    let date = chrono::NaiveDate::parse_from_str(text, "%Y-%m-%d")
        .ok()
        .filter(|date| date.format("%Y-%m-%d").to_string() == text)
        .ok_or_else(|| Error::bad(&format!("{label}格式为 YYYY-MM-DD")))?;
    Ok(Some(date.format("%Y-%m-%d").to_string()))
}

fn checked_date_range(
    from: Option<&str>,
    to: Option<&str>,
) -> Result<(Option<String>, Option<String>)> {
    let from = checked_date(from, "开始日期")?;
    let to = checked_date(to, "截止日期")?;
    if let (Some(from), Some(to)) = (&from, &to)
        && from > to
    {
        return Err(Error::bad("开始日期不能晚于截止日期"));
    }
    Ok((from, to))
}

async fn filtered_orders(
    db: &mut SqliteConnection,
    q: Filters,
    owner: Option<&str>,
    identity: Option<&Identity>,
) -> Result<Vec<Order>> {
    let month = q.month.map(|m| checked_month(Some(m))).transpose()?;
    let (date_from, date_to) = checked_date_range(q.date_from.as_deref(), q.date_to.as_deref())?;
    let contract_status = q.contract_status.map(|status| match status {
        ContractStatus::Linked => "linked",
        ContractStatus::Pending => "pending",
        ContractStatus::Uncertain => "uncertain",
    });
    let gift_filter = q.has_gifts;
    let sql = format!(
        "{ORDER_FIELDS} WHERE (? IS NULL OR substr(o.created_at,1,7)=?)
        AND (? IS NULL OR substr(o.created_at,1,10)>=?)
        AND (? IS NULL OR substr(o.created_at,1,10)<=?)
        AND (? IS NULL OR o.customer_id=?) AND (? IS NULL OR o.state=?)
        AND (? IS NULL OR instr(o.number,?)>0 OR (? AND instr(COALESCE(e.zhibang_number,''),?)>0)
             OR instr(json_extract(o.snapshot,'$.customer_name'),?)>0)
        AND {ORDER_SCOPE} AND (? IS NULL OR o.created_by=?)
        AND (? IS NULL OR substr(o.approved_at,1,7)=?)
        AND (? IS NULL OR (o.state='approved' AND CASE
            WHEN e.zhibang_number IS NOT NULL THEN 'linked'
            WHEN e.submitted_payload IS NOT NULL THEN 'uncertain' ELSE 'pending' END=?))
        AND (? IS NULL OR EXISTS (
            SELECT 1 FROM json_each(o.snapshot,'$.lines') AS line WHERE json_extract(line.value,'$.gift')=1
        )=?)
        ORDER BY o.created_at DESC,o.number DESC"
    );
    let search = q.search.as_deref().map(str::trim).filter(|s| !s.is_empty());
    let operator = q
        .operator
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty());
    Ok(sqlx::query_as::<_, Order>(&sql)
        .bind(&month)
        .bind(&month)
        .bind(&date_from)
        .bind(&date_from)
        .bind(&date_to)
        .bind(&date_to)
        .bind(q.customer_id)
        .bind(q.customer_id)
        .bind(&q.state)
        .bind(&q.state)
        .bind(search)
        .bind(search)
        .bind(identity.is_none_or(|user| user.customer().is_none()))
        .bind(search)
        .bind(search)
        .bind(identity.map_or(owner.is_none(), Identity::all_orders))
        .bind(identity.and_then(Identity::customer))
        .bind(identity.and_then(Identity::customer))
        .bind(identity.and_then(Identity::owner).or(owner))
        .bind(operator)
        .bind(operator)
        .bind(&q.approved_month)
        .bind(&q.approved_month)
        .bind(contract_status)
        .bind(contract_status)
        .bind(gift_filter)
        .bind(gift_filter)
        .fetch_all(db)
        .await?)
}

async fn orders(
    identity: Identity,
    State(db): State<SqlitePool>,
    Query(mut q): Query<Filters>,
) -> Result<Json<Vec<Value>>> {
    if identity.customer().is_some() {
        q.contract_status = None;
        q.operator = None;
    }
    let mut conn = db.acquire().await?;
    Ok(Json(
        filtered_orders(&mut conn, q, None, Some(&identity))
            .await?
            .into_iter()
            .map(|order| visible_order(order, &identity))
            .collect::<Result<_>>()?,
    ))
}

async fn order(
    identity: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<String>,
) -> Result<Json<Value>> {
    let mut conn = db.acquire().await?;
    let mut value = visible_order(read_order(&mut conn, &id, &identity).await?, &identity)?;
    if identity.customer().is_none() {
        let events = sqlx::query_as::<_, (String, String, String)>(
            "SELECT actor,action,created_at FROM order_events WHERE order_id=? ORDER BY id",
        )
        .bind(&id)
        .fetch_all(&mut *conn)
        .await?;
        value["events"] = json!(
            events
                .into_iter()
                .map(|(actor, action, time)| { json!({"actor":actor,"action":action,"time":time}) })
                .collect::<Vec<_>>()
        );
    }
    Ok(Json(value))
}

#[derive(Deserialize)]
#[serde(rename_all = "snake_case")]
enum Action {
    Approve,
    Return,
    Cancel,
}

async fn transition(
    identity: Identity,
    State(state): State<AppState>,
    Path(id): Path<String>,
    Json(action): Json<Action>,
) -> Result<Json<Value>> {
    let operation = match action {
        Action::Approve => "approve",
        Action::Return => "return",
        Action::Cancel => "cancel",
    };
    audit::order(
        operation,
        id.clone(),
        transition_order(identity, state, id, action),
    )
    .await
}

async fn delete_order(
    identity: Identity,
    State(state): State<AppState>,
    Path(id): Path<String>,
) -> Result<Json<Value>> {
    audit::order("delete", id.clone(), async {
        let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
        let order = read_order(&mut tx, &id, &identity).await?;
        auth::permitted(
            identity.can_access(order.created_by.as_deref())
                || identity.can_review(order.customer_id),
        )?;
        if order.state != "pending" || order.contract_submitted || order.zhibang_number.is_some() {
            return Err(Error::conflict(
                "只有待审核且未发起智邦合同写入的订单可以删除",
            ));
        }
        sqlx::query("UPDATE orders SET deleted_at=?,deleted_by=? WHERE id=?")
            .bind(local_time().to_rfc3339())
            .bind(&identity.username)
            .bind(&id)
            .execute(&mut *tx)
            .await?;
        tx.commit().await?;
        Ok(Json(
            json!({"order": {"number": order.number, "state": "deleted"}}),
        ))
    })
    .await
}

async fn transition_order(
    identity: Identity,
    state: AppState,
    id: String,
    action: Action,
) -> Result<Json<Value>> {
    let mut tx = state.db.begin_with("BEGIN IMMEDIATE").await?;
    let order = read_order(&mut tx, &id, &identity).await?;
    let event = match action {
        Action::Approve => "approved",
        Action::Return => "returned",
        Action::Cancel => "cancelled",
    };
    auth::permitted(match action {
        Action::Approve | Action::Return => identity.can_review(order.customer_id),
        Action::Cancel => {
            identity.can_access(order.created_by.as_deref())
                || identity.can_review(order.customer_id)
        }
    })?;
    if matches!(action, Action::Approve) && !matches!(&state.catalog, Catalog::Demo) {
        let revision = order.return_revision;
        tx.rollback().await?;
        return contract_write::approve_and_submit(identity, state, id, revision).await;
    }
    if order.state == "pending" && order.contract_submitted {
        return Err(Error::conflict("智邦合同已发起写入，请先核对结果"));
    }
    let now = local_time();
    match action {
        Action::Approve if order.state == "pending" => {
            let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
            let amount = snapshot.confirmed_rebate();
            sqlx::query("UPDATE orders SET state='approved',approved_at=? WHERE id=?")
                .bind(now.to_rfc3339())
                .bind(&id)
                .execute(&mut *tx)
                .await?;
            sqlx::query("INSERT INTO rebate_entries(order_id,month,amount_cents,reason) VALUES(?,?,?,'订单审核')")
                .bind(&id).bind(now.format("%Y-%m").to_string()).bind(amount).execute(&mut *tx).await?;
            sqlx::query("INSERT INTO contract_exports(order_id,external_number) VALUES(?,?)")
                .bind(&id)
                .bind(order.number)
                .execute(&mut *tx)
                .await?;
        }
        Action::Return if order.state == "pending" => {
            sqlx::query(
                "UPDATE orders SET state='returned',return_revision=return_revision+1 WHERE id=?",
            )
            .bind(&id)
            .execute(&mut *tx)
            .await?;
        }
        Action::Cancel if order.state == "pending" || order.state == "returned" => {
            sqlx::query("UPDATE orders SET state='cancelled' WHERE id=?")
                .bind(&id)
                .execute(&mut *tx)
                .await?;
        }
        _ => return Err(Error::conflict("当前订单状态不允许该操作")),
    }
    sqlx::query("INSERT INTO order_events(order_id,actor,action,created_at) VALUES(?,?,?,?)")
        .bind(&id)
        .bind(&identity.username)
        .bind(event)
        .bind(now.to_rfc3339())
        .execute(&mut *tx)
        .await?;
    let response = visible_order(read_order(&mut tx, &id, &identity).await?, &identity)?;
    tx.commit().await?;
    Ok(Json(response))
}

#[derive(Deserialize)]
struct ContractLink {
    number: String,
}

async fn link_contract(
    identity: Identity,
    State(db): State<SqlitePool>,
    Path(id): Path<String>,
    Json(link): Json<ContractLink>,
) -> Result<Json<Value>> {
    identity.require_staff()?;
    let number = link.number.trim();
    if number.is_empty() || number.chars().count() > 50 {
        return Err(Error::bad("请输入 50 字以内的智邦合同编号"));
    }
    let mut tx = db.begin_with("BEGIN IMMEDIATE").await?;
    let order = read_order(&mut tx, &id, &identity).await?;
    check_contract_manager(&identity, &order)?;
    if order.state != "approved" {
        return Err(Error::conflict("只有已审核订单可关联合同"));
    }
    if let Some(current) = order.zhibang_number.as_deref() {
        if current != number {
            return Err(Error::conflict("订单已关联其他合同"));
        }
        return Ok(Json(visible_order(order, &identity)?));
    }
    if order.contract_submitted {
        return Err(Error::conflict("该订单已发起合同写入，请通过回查核对结果"));
    }
    let duplicate: bool =
        sqlx::query_scalar("SELECT EXISTS(SELECT 1 FROM contract_exports WHERE zhibang_number=?)")
            .bind(number)
            .fetch_one(&mut *tx)
            .await?;
    if duplicate {
        return Err(Error::conflict("该智邦合同已关联其他订单"));
    }
    sqlx::query("UPDATE contract_exports SET zhibang_number=?,linked_at=? WHERE order_id=?")
        .bind(number)
        .bind(local_time().to_rfc3339())
        .bind(&id)
        .execute(&mut *tx)
        .await?;
    let out = visible_order(read_order(&mut tx, &id, &identity).await?, &identity)?;
    tx.commit().await?;
    Ok(Json(out))
}

fn check_contract_manager(identity: &Identity, order: &Order) -> Result<()> {
    identity.require_staff()?;
    auth::permitted(
        identity.can_access(order.created_by.as_deref()) || identity.can_review(order.customer_id),
    )
}

async fn invoice_options(_identity: Identity, State(state): State<AppState>) -> Json<Value> {
    Json(json!({
        "options": state.catalog.contract_write_settings().and_then(|settings| settings.invoice_options()),
    }))
}

#[derive(Deserialize)]
struct BusinessTypeOptionsQuery {
    /// `?refresh=1`：管理员手工刷新时透传 Bridge，绕过双方缓存。
    #[serde(default)]
    refresh: Option<u8>,
}

/// 智邦合同明细「业务类型」下拉选项：员工/管理员可调，客户视图不暴露。
/// 选项实时来自 Bridge 的合同添加页解析，Bridge 失败时降级而不返回 5xx。
async fn business_type_options(
    identity: Identity,
    State(state): State<AppState>,
    Query(params): Query<BusinessTypeOptionsQuery>,
) -> Result<Json<catalog::BusinessTypeOptions>> {
    identity.require_staff()?;
    Ok(Json(
        business_type_options_for_state(&state, params.refresh == Some(1)).await,
    ))
}

/// 智邦物流公司下拉选项：与业务类型选项一致，仅员工可读；客户账号没有开单下拉，
/// 也不需要该数据。`refresh=1` 由 catalog 层限频，更密的刷新按普通读处理。
/// 选项实时来自 Bridge 的物流公司档案，Bridge 失败时降级为空列表而不返回 5xx。
async fn logistics_companies(
    identity: Identity,
    State(state): State<AppState>,
    Query(params): Query<BusinessTypeOptionsQuery>,
) -> Result<Json<catalog::LogisticsCompanies>> {
    identity.require_staff()?;
    Ok(Json(
        logistics_companies_for_state(&state, params.refresh == Some(1)).await,
    ))
}

/// 合同明细 Intro：来源前缀（「手工赠送」/「搭赠」）+ 政策只出现一次，用户
/// 的真实备注接在后面。
///
/// 规则搭赠行的快照 `note` 固定是「搭赠｜<政策>」（见 `calculate()`），整段
/// 塞进 Intro 会把前缀和政策写两遍；手工赠送行的备注也可能被用户写成
/// 「手工赠送…」。两种情况都先剥掉备注里自带的来源前缀。行上没有政策、
/// 备注里却写了「前缀｜政策」时沿用备注的政策。
fn gift_intro(prefix: &str, policy: Option<&str>, note: &str) -> String {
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

fn contract_payload(
    catalog: &Catalog,
    order: &Order,
    snapshot: &Snapshot,
) -> (Value, usize, String) {
    let invoice_type = catalog
        .contract_write_settings()
        .and_then(|settings| settings.invoice_name(&snapshot.header))
        .or(snapshot.header.invoice_type.as_deref())
        .unwrap_or_default();
    let manual_gift_count = snapshot
        .lines
        .iter()
        .filter(|line| line.is_manual_gift())
        .count();
    let rule_gift_count = snapshot
        .lines
        .iter()
        .filter(|line| line.gift && !line.is_manual_gift())
        .count();
    let gift_count = manual_gift_count + rule_gift_count;
    let gift_summary = match (manual_gift_count, rule_gift_count) {
        (0, 0) => "无搭赠".into(),
        (manual, 0) => format!("手工赠送 {manual} 行，数量及政策见赠品明细"),
        (0, rule) => format!("搭赠 {rule} 行，数量及政策见赠品明细"),
        (manual, rule) => format!("手工赠送 {manual} 行，搭赠 {rule} 行，数量及政策见赠品明细"),
    };
    let rebate_cents = snapshot.confirmed_rebate();
    let title = if order.number.starts_with("SO-") {
        format!("销售合同 {}", order.number)
    } else {
        format!("{} 销售合同", order.number)
    };
    let contract_settings = catalog.contract_write_settings();
    let mut contract = json!({
        "HTId":order.number,"Title":title,"CompanyName":snapshot.zhibang_name,
        "DeliveryAddress":snapshot.address,"Remark":snapshot.contract_remark(&order.remark),
        "contractList":snapshot.lines.iter().map(|line| {
            let intro = if line.gift {
                let prefix = if line.is_manual_gift() {
                    "手工赠送"
                } else {
                    contract_settings
                        .as_ref()
                        .map(|settings| settings.gift_intro_prefix())
                        .unwrap_or("搭赠")
                };
                // 来源前缀和 policy 始终保留，用户备注只追加在后面，
                // 不能因为填了备注就丢掉「手工赠送」/「搭赠｜policy」。
                gift_intro(prefix, line.policy.as_deref(), &line.note)
            } else {
                line.note.trim().to_owned()
            };
            let mut item = json!({
                "ProductName":line.name,"ProductCode":line.code,"productUnitName":line.unit,
                "InvoiceTypeName":invoice_type,
                "Num":line.quantity,"Price":line.price_cents as f64 / 100.0,"Discount":1,
                "Concessions":line.discount_cents as f64 / 100.0,"Intro":intro,
            });
            if let Some(model) = &line.model { item["ProductType"] = json!(model); }
            if let Some(rate) = snapshot.header.invoice_tax_rate {
                item["TaxRate"] = json!(rate);
                item["IsTax"] = json!(1);
            }
            let context = contract_write::DetailContext {
                freight_mode: snapshot.freight_mode.as_deref(),
                line_rebate_cents: line_rebate_cents(snapshot, line),
                logistics_company: snapshot.logistics_company.as_deref(),
            };
            if let Some(settings) = contract_settings {
                settings.fill_detail_fields(&mut item, line, &context);
            }
            item
        }).collect::<Vec<_>>()
    });
    if let Some(method) = snapshot.delivery_method {
        contract["DeliveryWay"] = json!(match method {
            DeliveryMethod::Delivery => "送货",
            DeliveryMethod::Pickup => "自提",
        });
    }
    catalog.fill_contract_policy_fields(
        &mut contract,
        rebate_cents,
        &gift_summary,
        snapshot.freight_cents,
        snapshot.freight_mode.as_deref(),
    );
    if let Some(settings) = catalog.contract_write_settings() {
        settings.fill_header_fields(&mut contract, &snapshot.header);
    }
    (contract, gift_count, gift_summary)
}

/// 行级返利（分）：按快照返利口径计算；搭赠行不计返利。
/// 优先单件返利（数量 x 单件），其次比例返利（(行应收-行优惠) x 比例）。
fn line_rebate_cents(snapshot: &Snapshot, line: &Line) -> Option<i64> {
    if line.gift {
        return None;
    }
    // 写与不写要分开：无规则返回 None（合同里不出现这一列），
    // 规则命中但算出来是零仍返回 Some(0)，按 0.00 落库。
    if let Some(cents) = line.rebate_cents {
        return Some(cents);
    }
    if let Some(per_unit) = snapshot.product_rebate_per_unit_cents.get(&line.product_id) {
        return Some(per_unit * line.quantity);
    }
    let bps = snapshot.product_rebate_bps.get(&line.product_id)?;
    Some((line.price_cents * line.quantity - line.discount_cents) * bps / 10_000)
}

/// 合同预览的「本地口径 + 智邦回写状态」：每行业务类型/数量/单价/金额/运费/返利，
/// 以及每个已映射明细字段在本次报文中的写入状态（已写入/未写入/未映射）。
/// 经 Bridge 补写的列（4102、4090–4093、4088）只代表报文已提交，回读结果另见
/// `contract_write_notes`，因此文案是「已提交·待补写」而不是「已写入」。
fn contract_detail_status(catalog: &Catalog, snapshot: &Snapshot, contract: &Value) -> Value {
    let settings = catalog.contract_write_settings();
    let mapped = settings.map(|settings| settings.mapped_detail_labels());
    // 启动加载的旧配置缺少 4102 映射时会跳过 Bridge 补写，状态不能写成「已提交」。
    let bridge_skipped =
        settings.is_some_and(|settings| !settings.bridge_config_warnings().is_empty());
    let sent_rows = contract
        .get("contractList")
        .and_then(Value::as_array)
        .cloned()
        .unwrap_or_default();
    let lines = snapshot
        .lines
        .iter()
        .zip(sent_rows.iter())
        .map(|(line, sent)| {
            // 桥接列（运费/返利/运费支付方式/优惠政策）已不再进 contract/add，预览状态
            // 按 Bridge 补写请求里实际会写的值判断，避免显示成「未写入」。
            let bridged = settings
                .map(|settings| settings.detail_bridge_values(line, snapshot))
                .unwrap_or_default();
            let fields = mapped
                .as_deref()
                .unwrap_or(&[])
                .iter()
                .map(|(label, field)| {
                    let bridged_column =
                        settings.is_some_and(|settings| settings.is_bridged_detail_field(field));
                    let status = if bridged.contains_key(*field) || sent.get(field).is_some() {
                        if bridged_column {
                            if bridge_skipped {
                                "未补写"
                            } else {
                                "已提交·待补写"
                            }
                        } else {
                            "已写入"
                        }
                    } else if contract_write::is_absent_sent_value(sent, field) {
                        "未写入"
                    } else {
                        "未映射"
                    };
                    let mut entry = json!({"label": label, "field": field, "status": status});
                    if *field == base_quantity::FIELD
                        && let Some(value) = bridged.get(*field)
                    {
                        entry["value"] = json!(value);
                    }
                    entry
                })
                .collect::<Vec<_>>();
            let rebate = line_rebate_cents(snapshot, line);
            json!({
                "product": line.name,
                "code": line.code,
                "business_type": settings
                    .map(|settings| settings.line_business_type(line))
                    .unwrap_or_else(|| if line.gift { "赠送".into() } else { "正常".into() }),
                "quantity": line.quantity,
                "price_cents": line.price_cents,
                "amount_cents": line.price_cents * line.quantity,
                "freight_cents": line.freight_cents,
                "rebate_cents": rebate,
                "gift": line.gift,
                "gift_origin": if line.is_manual_gift() {
                    "manual"
                } else if line.gift {
                    "rule"
                } else {
                    ""
                },
                "fields": fields,
            })
        })
        .collect::<Vec<_>>();
    json!(lines)
}

async fn contract_preview(
    identity: Identity,
    State(state): State<AppState>,
    Path(id): Path<String>,
) -> Result<Json<Value>> {
    identity.require_staff()?;
    let mut conn = state.db.acquire().await?;
    let order = read_order(&mut conn, &id, &identity).await?;
    if order.state != "approved" {
        return Err(Error::conflict("请先审核订单"));
    }
    let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
    let (mut contract, gift_count, gift_summary) =
        contract_payload(&state.catalog, &order, &snapshot);
    if order.contract_submitted {
        let stored: String =
            sqlx::query_scalar("SELECT submitted_payload FROM contract_exports WHERE order_id=?")
                .bind(&id)
                .fetch_one(&mut *conn)
                .await?;
        contract = serde_json::from_str(&stored)?;
    } else {
        snapshot.validate_frozen_contract_remark()?;
        state
            .catalog
            .require_contract_freight_mapping(snapshot.freight_cents)?;
        state
            .catalog
            .require_contract_freight_mode_mapping(snapshot.freight_mode.as_deref())?;
        if let Some(settings) = state.catalog.contract_write_settings() {
            settings.validate_order_mappings(&snapshot)?;
            let date = contract_write::contract_date(&snapshot, &order)?;
            settings.fill(&mut contract, date, &snapshot.header);
        }
    }
    let mut notes: Vec<String> = sqlx::query_scalar(
        "SELECT detail FROM contract_write_notes WHERE order_id=? ORDER BY created_at, rowid",
    )
    .bind(&id)
    .fetch_all(&mut *conn)
    .await?
    .into_iter()
    .collect();
    // 启动加载的旧配置缺少 Bridge 前置条件时，预览也要明确告警；保存新配置仍会被拒绝。
    if let Some(settings) = state.catalog.contract_write_settings() {
        if let Some(warning) = settings.base_quantity_warning(&snapshot)?
            && !notes.contains(&warning)
        {
            notes.push(warning);
        }
        for warning in settings.bridge_config_warnings() {
            if !notes.contains(&warning) {
                notes.push(warning);
            }
        }
    }
    let detail_status = contract_detail_status(&state.catalog, &snapshot, &contract);
    Ok(Json(json!({
        "contract": contract,
        "local_policy_summary": {
            "order_rebate_cents": snapshot.confirmed_rebate(),
            "gift_line_count": gift_count,
            "gift_summary": gift_summary,
        },
        "detail_status": detail_status,
        "contract_write_notes": notes,
        "pending_verification":["合同分类、状态、日期、收款与开票计划参数","票据类型及 Discount 的值域","零价搭赠对打印、发货与开票的影响"]
    })))
}

async fn contract_lookup(
    identity: Identity,
    State(state): State<AppState>,
    Path(id): Path<String>,
) -> Result<Json<catalog::ContractLookup>> {
    identity.require_staff()?;
    let order = {
        let mut conn = state.db.acquire().await?;
        read_order(&mut conn, &id, &identity).await?
    };
    if order.state != "approved" {
        return Err(Error::conflict("请先审核订单"));
    }
    let snapshot: Snapshot = serde_json::from_str(&order.snapshot)?;
    let number = order.zhibang_number.as_deref().unwrap_or(&order.number);
    let result = state
        .catalog
        .lookup_contract(identity.token.as_deref(), number, &snapshot.zhibang_name)
        .await?;
    Ok(Json(result))
}

/// 仅包裹 ServeDir fallback；已匹配的业务 API 和授权手册路由不经过静态校验。
async fn static_path_guard(request: Request, next: Next) -> Response {
    if manual::unsafe_static_path(request.uri().path()) {
        let mut response = StatusCode::FORBIDDEN.into_response();
        manual::private_headers(&mut response);
        return response;
    }
    next.run(request).await
}

/// 静态入口每次回源校验，哈希产物长期缓存；手册成功与失败均不可共享缓存。
async fn static_cache_control(request: Request, next: Next) -> Response {
    let path = request.uri().path().to_owned();
    let manual_path = path == "/manual" || path.starts_with("/manual/");
    // 保持授权路由在静态 fallback 外；非法编码不交给 Path 提取器造成 400/500。
    if manual_path && manual::noncanonical_path(&path) {
        let mut response = StatusCode::FORBIDDEN.into_response();
        manual::private_headers(&mut response);
        return response;
    }
    let mut response = next.run(request).await;
    if path == "/api/manual" || manual_path {
        manual::private_headers(&mut response);
        return response;
    }
    if path.starts_with("/api/") || response.headers().contains_key(header::CACHE_CONTROL) {
        return response;
    }
    let cache_control = if response.status().is_success() && hashed_asset(&path) {
        "public, max-age=31536000, immutable"
    } else {
        "no-cache, must-revalidate"
    };
    response.headers_mut().insert(
        header::CACHE_CONTROL,
        HeaderValue::from_static(cache_control),
    );
    response
}

/// 文件名形如 `main.<16 进制哈希>.js/css` 时视为内容哈希产物。
fn hashed_asset(path: &str) -> bool {
    let Some(file) = path.rsplit('/').next() else {
        return false;
    };
    let Some((stem, extension)) = file.rsplit_once('.') else {
        return false;
    };
    if extension != "js" && extension != "css" {
        return false;
    }
    let Some((_, hash)) = stem.rsplit_once('.') else {
        return false;
    };
    hash.len() >= 8 && hash.bytes().all(|byte| byte.is_ascii_hexdigit())
}

fn app(state: AppState, web: PathBuf) -> Router {
    let manuals = manual::Manuals::for_web(&web);
    app_with_manuals(state, web, manuals)
}

fn app_with_manuals(state: AppState, web: PathBuf, manuals: manual::Manuals) -> Router {
    Router::new()
        .route(
            "/api/health",
            get(|| async { Json(json!({"status":"ok"})) }),
        )
        .route("/api/auth/login", post(auth::login))
        .route("/api/auth/session", get(auth::current))
        .route("/api/auth/logout", post(auth::logout))
        .route("/api/manual", get(manual::catalog))
        .route("/manual", get(manual::deny_image))
        .route("/manual/", get(manual::deny_image))
        .route("/manual/{*filename}", get(manual::image))
        .route("/api/price-schemes", get(price_schemes::list))
        .route("/api/price-schemes/refresh", post(price_schemes::refresh))
        .route("/api/admin/rules", get(rules::list))
        .route(
            "/api/admin/zhibang-settings",
            get(zhibang_settings::get).put(zhibang_settings::save),
        )
        .route(
            "/api/admin/zhibang-settings/test",
            post(zhibang_settings::test),
        )
        .route(
            "/api/personnel/accounts",
            get(accounts::list_accounts).post(accounts::create_account),
        )
        .route(
            "/api/personnel/accounts/{username}",
            axum::routing::delete(accounts::delete_account),
        )
        .route(
            "/api/personnel/accounts/{username}/password",
            post(accounts::reset_password),
        )
        .route(
            "/api/admin/members",
            get(zhibang_settings::admin_members)
                .post(zhibang_settings::add_admin_member)
                .delete(zhibang_settings::remove_admin_member),
        )
        .route(
            "/api/admin/zhibang-settings/advanced",
            get(zhibang_settings::get_advanced).put(zhibang_settings::save_advanced),
        )
        .route("/api/admin/default-rules", get(default_rules::list))
        .route("/api/admin/freight", get(freight::list))
        .route("/api/admin/freight/manual", get(freight::list_manual))
        .route("/api/admin/freight/manual/{id}/adopt", post(freight::adopt))
        .route(
            "/api/admin/freight/import/template",
            get(freight::import_template),
        )
        .route(
            "/api/admin/freight/import/preview",
            post(freight::import_preview),
        )
        .route(
            "/api/admin/freight/import/confirm",
            post(freight::import_confirm),
        )
        .route(
            "/api/admin/freight/{customer_id}/{product_id}",
            axum::routing::put(freight::save).delete(freight::remove),
        )
        .route(
            "/api/admin/default-rules/category",
            post(default_rules::save_category),
        )
        .route(
            "/api/admin/default-rules/product/{product_id}",
            post(default_rules::save_product).delete(default_rules::remove_product),
        )
        .route(
            "/api/admin/rules/{customer_id}/{product_id}",
            post(rules::save).delete(rules::remove),
        )
        .route(
            "/api/admin/rebate-types",
            get(rebate_types::list).post(rebate_types::add),
        )
        .route(
            "/api/admin/rebate-rules",
            get(rebate_gift_rules::list_rebates).post(rebate_gift_rules::save_rebate),
        )
        .route(
            "/api/admin/rebate-rules/{id}",
            axum::routing::delete(rebate_gift_rules::remove_rebate),
        )
        .route(
            "/api/admin/gift-rules",
            get(rebate_gift_rules::list_gifts).post(rebate_gift_rules::save_gift),
        )
        .route(
            "/api/admin/gift-rules/{id}",
            axum::routing::delete(rebate_gift_rules::remove_gift),
        )
        .route(
            "/api/admin/customer-policies/{customer_id}",
            get(rebate_gift_rules::list_customer_policy_remarks)
                .put(rebate_gift_rules::save_customer_policies),
        )
        .route("/api/admin/rebate-policies", get(rebate_types::policies))
        .route(
            "/api/admin/rebate-policies/{customer_id}/{product_id}/{kind}",
            post(rebate_types::save).delete(rebate_types::remove),
        )
        .route(
            "/api/admin/policy-import/{kind}",
            post(policy_import::import),
        )
        .route(
            "/api/admin/policy-import/{kind}/preview",
            post(policy_import::preview),
        )
        .route(
            "/api/admin/policy-import/customer-policies/template.xlsx",
            get(policy_import::template_xlsx),
        )
        .route(
            "/api/admin/policy-import/customer-policies/parse-xlsx",
            post(policy_import::parse_xlsx)
                .layer(axum::extract::DefaultBodyLimit::max(2 * 1024 * 1024)),
        )
        .route(
            "/api/admin/policy-import/customer-policies/template",
            get(policy_import::template),
        )
        .route(
            "/api/admin/policy-import/{kind}/confirm",
            post(policy_import::confirm),
        )
        .route(
            "/api/admin/policy-import/{kind}/batches/{batch_id}",
            get(policy_import::batch_status),
        )
        .route(
            "/api/admin/policy-import/{kind}/batches/{batch_id}/close",
            post(policy_import::close_batch),
        )
        .route("/api/customers", get(customers))
        .route("/api/products", get(products))
        .route("/api/products/units", get(product_units))
        .route("/api/catalog", get(directory::search))
        .route("/api/quote", post(quote))
        .route("/api/invoice-options", get(invoice_options))
        .route("/api/business-type-options", get(business_type_options))
        .route("/api/logistics-companies", get(logistics_companies))
        .route("/api/rebate-types", get(rebate_types::staff_list))
        .route("/api/sales-contracts", post(create_contract_order))
        .route("/api/order-drafts", get(drafts::list))
        .route("/api/order-drafts/{id}", get(drafts::get).put(drafts::save))
        .route(
            "/api/order-drafts/{id}/{revision}",
            axum::routing::delete(drafts::discard),
        )
        .route("/api/orders", get(orders).post(create))
        .route("/api/orders/export", get(reports::export_orders))
        .route("/api/orders/{id}", get(order).delete(delete_order))
        .route("/api/orders/{id}/fulfillment", fulfillment::routes())
        .route(
            "/api/orders/{id}/fulfillment/refresh-shipment",
            post(fulfillment::refresh_shipment),
        )
        .route("/api/orders/{id}/actions", post(transition))
        .route("/api/orders/{id}/resubmit", post(resubmit))
        .route("/api/orders/{id}/contract-preview", get(contract_preview))
        .route("/api/orders/{id}/contract-lookup", get(contract_lookup))
        .route(
            "/api/orders/{id}/contract-submit",
            post(contract_write::submit),
        )
        .route("/api/orders/{id}/contract-link", post(link_contract))
        .route("/api/gifts", get(reports::gifts))
        .route("/api/gifts/export", get(reports::export_gifts))
        .route("/api/reports/gifts", get(reports::gifts))
        .route("/api/reports/gifts/export", get(reports::export_gifts))
        .route("/api/rebates", get(reports::rebates))
        .route("/api/rebates/export", get(reports::export_rebates))
        .route("/api/month-end/export", get(reports::export_month_end))
        .route_layer(axum::middleware::from_fn_with_state(
            state.clone(),
            auth::private_api,
        ))
        .fallback_service(
            Router::new()
                .fallback_service(ServeDir::new(web))
                .layer(axum::middleware::from_fn(static_path_guard)),
        )
        .layer(axum::middleware::from_fn(static_cache_control))
        .layer(axum::Extension(manuals))
        .with_state(state)
}

#[tokio::main]
async fn main() -> std::result::Result<(), Box<dyn std::error::Error>> {
    eprintln!("source-probe-{}", env!("CARGO_PKG_VERSION"));
    if std::env::args().nth(1).as_deref() == Some("hash-admin-password") {
        use std::io::BufRead;
        let password = std::io::stdin()
            .lock()
            .lines()
            .next()
            .transpose()?
            .ok_or("password required on stdin")?;
        println!("{}", auth::hash_password(&password).map_err(|e| e.1)?);
        return Ok(());
    }
    let Some(launch) = launch::Options::parse()? else {
        return Ok(());
    };
    let mode = launch
        .mode
        .clone()
        .or_else(|| std::env::var("SALES_CATALOG").ok());
    let file = launch
        .db_path
        .clone()
        .or_else(|| {
            launch
                .data_root
                .as_ref()
                .map(|root| root.join("data/sales.sqlite"))
        })
        .or_else(|| std::env::var_os("SALES_DB_PATH").map(PathBuf::from))
        .unwrap_or_else(|| {
            PathBuf::from(if mode.as_deref() == Some("demo") {
                "data/demo.sqlite"
            } else {
                "data/sales.sqlite"
            })
        });
    let catalog_fields = launch
        .catalog_fields
        .as_ref()
        .map(std::fs::read_to_string)
        .transpose()?;
    let admin_hash = launch.password_hash(mode.as_deref() == Some("zhibang"))?;
    let port = match launch.port {
        Some(port) => port,
        None => std::env::var("SALES_PORT")
            .ok()
            .map(|p| p.parse::<u16>())
            .transpose()?
            .unwrap_or(3000),
    };
    let bind = match launch.bind {
        Some(bind) => bind,
        None => std::env::var("SALES_BIND")
            .ok()
            .map(|bind| bind.parse::<IpAddr>())
            .transpose()?
            .unwrap_or(IpAddr::V4(Ipv4Addr::LOCALHOST)),
    };
    if let Some(parent) = file.parent().filter(|p| !p.as_os_str().is_empty()) {
        std::fs::create_dir_all(parent)?;
    }
    let options = SqliteConnectOptions::new()
        .filename(file)
        .create_if_missing(true)
        .foreign_keys(true)
        .busy_timeout(Duration::from_secs(5));
    let db = SqlitePool::connect_with(options).await?;
    sqlx::migrate!().run(&db).await?;
    let overrides = zhibang_settings::startup_overrides(&db)
        .await
        .map_err(|e| e.1)?;
    let zhibang_url = zhibang_settings::saved_url(&db)
        .await
        .map_err(|e| e.1)?
        .or_else(|| launch.zhibang_url.clone())
        .or_else(|| zhibang_settings::configured(&overrides, "ZHIBANG_URL"));
    let settings = |name: &str| match name {
        "SALES_CATALOG" => mode.clone(),
        "ZHIBANG_URL" => zhibang_url.clone(),
        _ => zhibang_settings::configured_with_fields(
            &overrides,
            name,
            catalog_fields.as_deref(),
            zhibang_url.as_deref(),
        ),
    };
    let catalog = Catalog::configure(&settings, catalog_fields.clone()).map_err(|e| e.1)?;
    let auth = Auth::configure(
        matches!(catalog, Catalog::Demo),
        admin_hash,
        launch.insecure_http,
    )
    .map_err(|e| e.1)?;
    if matches!(catalog, Catalog::Demo) {
        sqlx::raw_sql(include_str!("../demo/seed.sql"))
            .execute(&db)
            .await?;
    }
    if !bind.is_loopback() && auth.secure_cookies() {
        eprintln!(
            "警告：已监听 {bind}，但会话 Cookie 仍要求 HTTPS；HTTP 登录将无法保持状态。请改用 HTTPS，或加 --insecure-http / 设置 SALES_COOKIE_SECURE=0。"
        );
    }
    let listener = tokio::net::TcpListener::bind((bind, port)).await?;
    println!("Sales ordering: http://{}", listener.local_addr()?);
    let web = launch
        .web_dist
        .or_else(|| std::env::var_os("SALES_WEB_DIST").map(PathBuf::from))
        .unwrap_or_else(|| PathBuf::from("web/dist"));
    let order_number_prefix =
        order_number_prefix(settings("SALES_ORDER_NUMBER_PREFIX")).map_err(|error| error.1)?;
    let state = AppState {
        db,
        catalog,
        auth,
        order_number_prefix,
    };
    zhibang_settings::load(&state)
        .await
        .map_err(|error| error.1)?;
    fulfillment::start_shipment_refresh(state.clone());
    axum::serve(listener, app(state, web)).await?;
    Ok(())
}
