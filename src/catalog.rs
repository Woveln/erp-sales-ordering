use super::{Customer, Error, Product, Result};
use axum::http::{StatusCode, Uri};
use serde_json::{Value, json};
use std::{
    collections::HashMap,
    io::Write,
    process::{Command, Stdio},
    sync::{Arc, RwLock},
};
use uuid::Uuid;
mod query_cache;
mod shipment;

const CUSTOMERS: &str = "/sysa/mobilephone/salesmanage/custom/list.asp";
const CUSTOMER_DETAIL: &str = "/sysa/mobilephone/salesmanage/custom/add.asp?edit=1";
const PRODUCTS: &str = "/sysa/mobilephone/salesmanage/product/billlist.asp";
const CONTRACTS: &str = "/sysa/mobilephone/salesmanage/contract/billlist.asp";
const CONTRACT_ADD: &str = "/webapi/v3/sale/contract/add";
const CONTRACT_DETAIL: &str = "/webapi/v3/sales/contract/detail";
const CONTRACT_PAGE_SIZE: usize = 50;
/// 商品列表取价镜像查询的并发上限：每商品一次 lookup，按批并发避免放大 Bridge 压力。
const PRICE_LOOKUP_CONCURRENCY: usize = 4;
/// 连接测试打受鉴权的只读端点：既能证明接口连通，也能真正校验 Bridge 令牌。
const PROBE_PATH: &str = "/v1/session";
/// 智邦合同明细「业务类型」下拉选项：Bridge 从合同添加页实时解析，
/// 本进程内短缓存 60 秒，避免开单页每次交互都打 Bridge。
const BUSINESS_TYPE_OPTIONS_PATH: &str = "/v1/fields/sysIcusIInheritIdIidI4102/options";
const BUSINESS_TYPE_OPTIONS_TTL_SECS: u64 = 60;
/// 从没成功过的失败结果短暂缓存：冷启动/上游故障时避免并发请求串行重复抓取。
const BUSINESS_TYPE_OPTIONS_FAILURE_TTL_SECS: u64 = 15;
/// 智邦物流公司档案：Bridge 读「物流公司档案」页，只取启用中的公司。
/// 档案在智邦侧变动不频繁，进程内缓存 300 秒；`refresh=1` 绕过缓存立即重取。
const LOGISTICS_COMPANIES_PATH: &str = "/v1/logistics-companies";
const LOGISTICS_COMPANIES_TTL_SECS: u64 = 300;
/// 从没成功过的失败结果短暂缓存：Bridge 未部署该接口时避免每次开单页都打一次 404。
const LOGISTICS_COMPANIES_FAILURE_TTL_SECS: u64 = 15;
/// Bridge 抓物流公司档案要翻页抓智邦页面，比普通接口慢，单独给更长的超时。
const LOGISTICS_COMPANIES_TIMEOUT_SECS: u64 = 30;
/// `refresh=1` 的最小间隔：更密的强制刷新按普通读处理，避免被拿来刷上游。
const LOGISTICS_COMPANIES_REFRESH_MIN_INTERVAL_SECS: u64 = 15;

/// 档案读请求统一以 gateway 身份发出：移动端接口约定的空字符串 session 表示
/// 由 zhibang-bridge 代入网关凭据；员工会话只用于合同新增及其回查。
pub(super) const GATEWAY_SESSION: &str = "";
/// 智邦/网关普通请求超时（秒）。合同明细保存要多走一次页面读取与表单提交，
/// 单独使用更长的超时。
const REQUEST_TIMEOUT_SECS: u64 = 12;
const CONTRACT_DETAIL_SAVE_TIMEOUT_SECS: u64 = 30;

#[derive(Clone, Default)]
struct CustomerDetail {
    address: Option<String>,
    code: Option<String>,
}

#[derive(serde::Deserialize)]
struct ContractColumns {
    number: String,
    customer: String,
    id: String,
}

#[derive(serde::Deserialize)]
struct ContractPolicyFields {
    rebate_amount: String,
    gift_summary: String,
    #[serde(default)]
    freight_amount: Option<String>,
    #[serde(default)]
    freight_mode: Option<String>,
}

#[derive(serde::Serialize)]
#[serde(tag = "status", rename_all = "snake_case")]
pub(super) enum ContractLookup {
    Found { number: String, id: String },
    NotFound,
    Ambiguous,
    CustomerMismatch,
    Incomplete,
}

#[derive(serde::Serialize)]
pub(super) struct ConnectionTest {
    pub(super) reachable: bool,
    pub(super) token_valid: bool,
    pub(super) http_status: u16,
    pub(super) endpoint: String,
}

/// curl `--config` 值转义：与注入 ZBAPI-Token 的写法保持一致，避免令牌含引号
/// 或反斜杠时把 config 语法写坏。
fn escape_curl_config_value(value: &str) -> String {
    value.replace('\\', "\\\\").replace('"', "\\\"")
}

/// 连接测试的 curl 参数与 stdin config 文本（`--config -`）。令牌只拼进 stdin
/// config，绝不进入 argv；返回两部分便于单测直接断言。
pub(super) fn probe_request_args(token: Option<&str>) -> (Vec<String>, String) {
    let args: Vec<String> = [
        "-q",
        "--silent",
        "--show-error",
        "--noproxy",
        "*",
        "--proto",
        "=http,https",
        "--connect-timeout",
        "4",
        "--max-time",
        "12",
        "--max-filesize",
        "8388608",
        "--get",
        "--write-out",
        "\n%{http_code}",
        "--config",
        "-",
    ]
    .iter()
    .map(|arg| (*arg).to_owned())
    .collect();
    let mut config = String::new();
    if let Some(token) = token {
        config.push_str(&format!(
            "header = \"Authorization: Bearer {}\"\n",
            escape_curl_config_value(token)
        ));
    }
    (args, config)
}

#[derive(Clone)]
pub(super) enum Catalog {
    Demo,
    Live(Arc<LiveCatalog>),
    Unconfigured,
}

#[derive(Clone, Copy)]
pub(super) enum CatalogRead {
    Cached,
    Fresh,
}

impl Catalog {
    pub(super) fn shipment_interval(&self) -> Option<std::time::Duration> {
        match self {
            Self::Live(live) => live.shipment.as_ref().map(|config| config.interval),
            _ => None,
        }
    }

    pub(super) async fn shipped_for(
        &self,
        contract: &str,
    ) -> Result<Vec<super::fulfillment::Shipment>> {
        if let Self::Live(live) = self
            && let Some(config) = &live.shipment
        {
            return config.read(live, contract).await;
        }
        Err(unconfigured())
    }

    /// 按指定销售单位查询客户专属价方案：命中返回报价，未命中返回原因
    /// （供改选单位时优先走方案价、再回退单位档案价，并向界面解释原因）。
    /// Demo 档案没有取价镜像，恒按「未命中方案」处理。
    pub(super) async fn unit_scheme_lookup(
        &self,
        customer_id: i64,
        product_id: i64,
        unit_id: i64,
    ) -> Result<UnitSchemeLookup> {
        let Self::Live(live) = self else {
            return Ok(UnitSchemeLookup::Miss(PriceMiss::NoScheme));
        };
        Ok(
            match live.lookup_price(customer_id, product_id, unit_id).await? {
                PriceLookup::Hit(quote) => UnitSchemeLookup::Hit(quote),
                PriceLookup::Miss(reason) => UnitSchemeLookup::Miss(reason),
            },
        )
    }

    pub(super) fn contract_write_settings(&self) -> Option<&super::contract_write::Settings> {
        match self {
            Self::Live(live) if live.url() == live.contract_write_origin => {
                live.contract_write.as_ref()
            }
            _ => None,
        }
    }

    /// 业务类型下拉选项：优先本进程 60 秒缓存，其次实时读 Bridge
    /// `GET /v1/fields/{dbname}/options`；Bridge 失败时按上次成功值/固定兜底降级，
    /// 不返回错误状态，避免挡开单。`refresh` 透传 Bridge 的管理员手工刷新。
    pub(super) async fn business_type_options(&self, refresh: bool) -> BusinessTypeOptions {
        match self {
            Self::Live(live) => live.business_type_options(refresh).await,
            // Demo/未配置没有 Bridge：直接给出现状默认两项，开单页仍能展示下拉。
            _ => BusinessTypeOptions::degraded(),
        }
    }

    /// 物流公司下拉选项：优先本进程 300 秒缓存，其次实时读 Bridge
    /// `GET /v1/logistics-companies?enabled_only=1`。Bridge 失败时按上次成功值/
    /// 空列表降级（`degraded`），不返回错误状态，避免挡开单。
    pub(super) async fn logistics_companies(&self, refresh: bool) -> LogisticsCompanies {
        match self {
            Self::Live(live) => live.logistics_companies(refresh).await,
            _ => LogisticsCompanies::degraded(),
        }
    }

    #[cfg(test)]
    pub(super) fn set_logistics_companies_ttl(&self, seconds: u64) {
        if let Self::Live(live) = self {
            live.logistics_companies_ttl_secs
                .store(seconds, std::sync::atomic::Ordering::Relaxed);
        }
    }

    #[cfg(test)]
    pub(super) fn set_logistics_companies_failure_ttl(&self, seconds: u64) {
        if let Self::Live(live) = self {
            live.logistics_companies_failure_ttl_secs
                .store(seconds, std::sync::atomic::Ordering::Relaxed);
        }
    }

    #[cfg(test)]
    pub(super) fn set_logistics_companies_refresh_interval(&self, seconds: u64) {
        if let Self::Live(live) = self {
            live.logistics_companies_refresh_interval_secs
                .store(seconds, std::sync::atomic::Ordering::Relaxed);
        }
    }

    #[cfg(test)]
    pub(super) fn set_business_type_options_ttl(&self, seconds: u64) {
        if let Self::Live(live) = self {
            live.business_type_options_ttl_secs
                .store(seconds, std::sync::atomic::Ordering::Relaxed);
        }
    }

    #[cfg(test)]
    pub(super) fn set_business_type_options_failure_ttl(&self, seconds: u64) {
        if let Self::Live(live) = self {
            live.business_type_options_failure_ttl_secs
                .store(seconds, std::sync::atomic::Ordering::Relaxed);
        }
    }

    #[cfg(test)]
    pub(super) fn set_directory_ttl(&self, seconds: u64) {
        if let Self::Live(live) = self {
            live.directory().set_ttl_secs(seconds);
        }
    }

    #[cfg(test)]
    pub(super) fn set_directory_rebuild_timeout(&self, seconds: u64) {
        if let Self::Live(live) = self {
            live.directory().set_rebuild_timeout_secs(seconds);
        }
    }

    #[cfg(test)]
    pub(super) fn set_directory_refresh_backoff(&self, seconds: u64) {
        if let Self::Live(live) = self {
            live.directory().set_refresh_backoff_secs(seconds);
        }
    }

    #[cfg(test)]
    pub(super) async fn clear_directory_snapshots(&self) {
        if let Self::Live(live) = self {
            live.directory().clear_snapshots().await;
        }
    }

    pub(super) fn zhibang_url(&self) -> Option<String> {
        match self {
            Self::Live(live) => live.url(),
            _ => None,
        }
    }

    pub(super) async fn set_zhibang_url(&self, value: &str) -> Result<()> {
        match self {
            Self::Live(live) => {
                live.set_url(value)?;
                live.directory.clear_snapshots().await;
                live.clear_business_type_options().await;
                live.clear_logistics_companies().await;
                Ok(())
            }
            _ => Err(unconfigured()),
        }
    }

    pub(super) async fn test_zhibang_url(&self, value: &str) -> Result<ConnectionTest> {
        let Self::Live(live) = self else {
            return Err(unconfigured());
        };
        LiveCatalog::validate_url(value)?;
        live.probe_url(value).await
    }

    pub(super) async fn add_contract(&self, token: Option<&str>, payload: Value) -> Result<()> {
        self.contract_document(token, CONTRACT_ADD, payload).await?;
        Ok(())
    }

    pub(super) async fn contract_detail(&self, token: Option<&str>, id: &str) -> Result<Value> {
        let id = id
            .parse::<i64>()
            .map_err(|_| upstream("智邦合同内部 ID 无效"))?;
        let doc = self
            .contract_document(token, CONTRACT_DETAIL, json!({"ord":id}))
            .await?;
        Ok(doc["Data"].clone())
    }

    /// 保存合同明细自定义列（业务类型、返利/运费、运费支付方式）：OpenAPI 没有
    /// 可用的合同修改接口，只能经 Bridge 复现智邦老版「合同修改」页保存。
    /// 调用方负责回读核对。
    pub(super) async fn save_contract_detail_rows(
        &self,
        ord: &str,
        rows: &[super::contract_write::DetailRowWrite],
    ) -> Result<Value> {
        let Self::Live(live) = self else {
            return Err(unconfigured());
        };
        if live.url() != live.contract_write_origin {
            return Err(Error::conflict(
                "智邦连接地址已变更，请重启开单服务后再提交合同",
            ));
        }
        let ord = ord
            .parse::<i64>()
            .map_err(|_| upstream("智邦合同内部 ID 无效"))?;
        live.save_contract_detail_rows(ord, rows).await
    }

    async fn contract_document(
        &self,
        token: Option<&str>,
        path: &str,
        data: Value,
    ) -> Result<Value> {
        let Self::Live(live) = self else {
            return Err(unconfigured());
        };
        // 员工会话仅用于合同新增（caller 身份）及其回查；没有员工会话时
        // （客户门户、本地管理员）回查与详情退回 gateway 身份。
        let token = if path == CONTRACT_ADD {
            Some(require_token(token)?)
        } else {
            Some(token.unwrap_or(GATEWAY_SESSION))
        };
        let base = live.url();
        if path == CONTRACT_ADD && base != live.contract_write_origin {
            return Err(Error::conflict(
                "智邦连接地址已变更，请重启开单服务后再提交合同",
            ));
        }
        let (status, doc) = live.post_at(base.as_deref(), path, data, token).await?;
        match integer(&doc["Code"]) {
            Some(200) if status.is_success() => Ok(doc),
            Some(4001) if path == CONTRACT_ADD && status.is_success() => {
                let message = doc["Msg"]
                    .as_str()
                    .unwrap_or("")
                    .chars()
                    .filter(|c| !c.is_control())
                    .take(200)
                    .collect::<String>();
                let hint = if message.contains("产品不支持的票据类型") {
                    "。请在智邦商品档案核对报错行的「可开票据类型」，销售商品和搭赠商品均须支持本单票据"
                } else if message.contains("票据类型不存在或已停用") {
                    "。请核对所选票据类型在智邦是否启用"
                } else {
                    ""
                };
                Err(Error(
                    StatusCode::UNPROCESSABLE_ENTITY,
                    format!("智邦校验拒绝新增合同：{message}{hint}").into(),
                ))
            }
            Some(400) => Err(Error(
                StatusCode::UNAUTHORIZED,
                "智邦会话失效，请重新登录".into(),
            )),
            _ if status == StatusCode::UNAUTHORIZED => Err(Error(
                StatusCode::UNAUTHORIZED,
                "智邦会话失效，请重新登录".into(),
            )),
            _ if status == StatusCode::FORBIDDEN => {
                Err(Error(StatusCode::FORBIDDEN, "智邦拒绝该合同操作".into()))
            }
            _ => Err(upstream("智邦未确认合同操作成功")),
        }
    }

    pub(super) fn fill_contract_policy_fields(
        &self,
        contract: &mut Value,
        rebate_cents: i64,
        gift_summary: &str,
        freight_cents: i64,
        freight_mode: Option<&str>,
    ) {
        if let Self::Live(live) = self
            && let Some(fields) = &live.contract_policy_fields
        {
            contract[&fields.rebate_amount] = json!(rebate_cents as f64 / 100.);
            contract[&fields.gift_summary] = json!(gift_summary);
            if freight_cents > 0
                && let Some(freight_amount) = &fields.freight_amount
            {
                contract[freight_amount] = json!(freight_cents as f64 / 100.);
            }
            if let (Some(mode), Some(freight_mode)) = (freight_mode, &fields.freight_mode) {
                contract[freight_mode] = json!(mode);
            }
        }
    }

    pub(super) fn contract_policy_keys(&self) -> Option<(&str, &str, Option<&str>, Option<&str>)> {
        let Self::Live(live) = self else {
            return None;
        };
        let fields = live.contract_policy_fields.as_ref()?;
        Some((
            &fields.rebate_amount,
            &fields.gift_summary,
            fields.freight_amount.as_deref(),
            fields.freight_mode.as_deref(),
        ))
    }

    pub(super) fn require_contract_freight_mapping(&self, freight_cents: i64) -> Result<()> {
        if freight_cents == 0
            || self
                .contract_policy_keys()
                .is_some_and(|(_, _, freight, _)| freight.is_some())
        {
            return Ok(());
        }
        Err(Error::bad("智邦合同尚未映射运费自定义字段"))
    }

    pub(super) fn require_contract_freight_mode_mapping(
        &self,
        freight_mode: Option<&str>,
    ) -> Result<()> {
        if freight_mode.is_none() {
            return Ok(());
        }
        // 整个策略字段映射未启用时，承担方式只随订单保存在本系统；管理员显式配置了
        // 策略字段却漏掉 freight_mode 时仍拒绝，避免已启用的合同留痕被静默丢弃。
        match self.contract_policy_keys() {
            None | Some((_, _, _, Some(_))) => Ok(()),
            Some(_) => Err(Error::bad("智邦合同尚未映射运费承担方式自定义字段")),
        }
    }

    pub(super) fn can_lookup_contracts(&self) -> bool {
        matches!(self, Self::Live(live) if live.contract_columns.is_some())
    }

    pub(super) async fn lookup_contract(
        &self,
        token: Option<&str>,
        number: &str,
        customer: &str,
    ) -> Result<ContractLookup> {
        if let Self::Live(live) = self
            && let Some(columns) = &live.contract_columns
        {
            let token = token.unwrap_or(GATEWAY_SESSION);
            return live.lookup_contract(token, number, customer, columns).await;
        }
        Err(Error(
            StatusCode::SERVICE_UNAVAILABLE,
            "智邦合同回查尚未配置".into(),
        ))
    }

    pub(super) async fn login(&self, username: &str, password: &str) -> Result<String> {
        match self {
            Self::Live(live) => live.login(username, password).await,
            _ => Err(unconfigured()),
        }
    }

    pub(super) fn configure(
        settings: &impl Fn(&str) -> Option<String>,
        launch_catalog_fields: Option<String>,
    ) -> Result<Self> {
        match settings("SALES_CATALOG").as_deref() {
            Some("demo") => Ok(Self::Demo),
            Some("zhibang") => {
                let mut live = LiveCatalog::configure_for_startup(settings)?;
                live.launch_catalog_fields = launch_catalog_fields;
                Ok(Self::Live(Arc::new(live)))
            }
            Some(other) if other != "unconfigured" => Err(Error::bad("SALES_CATALOG 值无效")),
            _ => Ok(Self::Unconfigured),
        }
    }

    pub(super) async fn customers(&self, id: Option<i64>, query: &str) -> Result<Vec<Customer>> {
        match self {
            Self::Demo => Ok([
                Customer {
                    id: 1,
                    code: Some("C001".into()),
                    category: Some("经销商".into()),
                    name: "禾川商贸（演示）".into(),
                    address: "演示地址 · 苏州市工业园区".into(),
                },
                Customer {
                    id: 2,
                    code: Some("C002".into()),
                    category: Some("零售客户".into()),
                    name: "南浦食品（演示）".into(),
                    address: "演示地址 · 上海市浦东新区".into(),
                },
                Customer {
                    id: 3,
                    code: Some("C003".into()),
                    name: "北辰商贸（演示）".into(),
                    address: "演示地址 · 杭州市".into(),
                    category: Some("经销商".into()),
                },
            ]
            .into_iter()
            .filter(|c| {
                id.is_none_or(|wanted| wanted == c.id)
                    && (c.name.contains(query)
                        || c.code.as_deref().is_some_and(|code| {
                            code.to_lowercase().contains(&query.to_lowercase())
                        }))
            })
            .collect()),
            Self::Live(live) => {
                live.cached_customers(GATEWAY_SESSION, id, query, CatalogRead::Cached)
                    .await
            }
            Self::Unconfigured => Err(unconfigured()),
        }
    }

    pub(super) async fn order_customer(
        &self,
        id: i64,
        read: CatalogRead,
    ) -> Result<Option<Customer>> {
        if let Self::Live(live) = self {
            let token = GATEWAY_SESSION;
            let mut customer = live
                .cached_customers(token, Some(id), "", read)
                .await?
                .into_iter()
                .next();
            if let Some(customer) = &mut customer
                && ["customer_detail_address", "customer_detail_code"]
                    .iter()
                    .any(|key| live.fields.contains_key(*key))
            {
                let detail = live
                    .query_cache()
                    .customer_details
                    .get(
                        (token.to_owned(), id),
                        live.directory.interval(),
                        matches!(read, CatalogRead::Fresh),
                        live.customer_detail(token, id),
                    )
                    .await?;
                if let Some(address) = detail.address {
                    customer.address = address;
                }
                if detail.code.is_some() {
                    customer.code = detail.code;
                }
            }
            return Ok(customer);
        }
        Ok(self.customers(Some(id), "").await?.into_iter().next())
    }

    pub(super) async fn products(
        &self,
        customer: i64,
        ids: &[i64],
        query: &str,
        read: CatalogRead,
    ) -> Result<Vec<Product>> {
        match self {
            Self::Demo => Ok([
                demo_product(
                    1,
                    "DEMO-001",
                    "荞麦窝窝头",
                    if customer == 1 { 9200 } else { 9800 },
                ),
                demo_product(2, "DEMO-002", "红糖馒头", 8600),
                demo_product(3, "DEMO-003", "杂粮发糕", 11200),
            ]
            .into_iter()
            .filter(|p| {
                (ids.is_empty() || ids.contains(&p.id))
                    && (p.name.contains(query)
                        || p.code.to_lowercase().contains(&query.to_lowercase()))
            })
            .collect()),
            Self::Live(live) => {
                let token = GATEWAY_SESSION;
                let mut key_ids = ids.to_vec();
                key_ids.sort_unstable();
                key_ids.dedup();
                live.query_cache()
                    .products
                    .get(
                        (
                            token.to_owned(),
                            customer,
                            key_ids.clone(),
                            query.to_owned(),
                        ),
                        live.directory.interval(),
                        matches!(read, CatalogRead::Fresh),
                        Arc::clone(live).products(token, customer, &key_ids, query),
                    )
                    .await
            }
            Self::Unconfigured => Err(unconfigured()),
        }
    }

    /// 检索下拉与批量导入共用的档案快照；Bridge 部署下固定以 gateway 身份读取。
    pub(super) async fn directory_snapshot(
        &self,
        _token: Option<&str>,
    ) -> Result<Arc<super::directory::Snapshot>> {
        match self {
            Self::Live(live) => live.directory().load(Arc::clone(live)).await,
            Self::Demo => Ok(Arc::new(super::directory::Snapshot {
                customers: self.customers(None, "").await?,
                products: self
                    .products(1, &[], "", CatalogRead::Cached)
                    .await?
                    .into_iter()
                    .map(super::directory::ProductChoice::from)
                    .collect(),
            })),
            Self::Unconfigured => Err(unconfigured()),
        }
    }

    pub(super) async fn directory_for_import(&self) -> Result<Arc<super::directory::Snapshot>> {
        match self {
            Self::Live(live) => live.directory().load_for_import(live).await,
            _ => self.directory_snapshot(None).await,
        }
    }
}

fn require_token(token: Option<&str>) -> Result<&str> {
    token.ok_or_else(|| {
        Error(
            StatusCode::FORBIDDEN,
            "查询真实智邦资料需要用智邦账号登录".into(),
        )
    })
}

fn demo_product(id: i64, code: &str, name: &str, price_cents: i64) -> Product {
    Product {
        id,
        code: code.into(),
        name: name.into(),
        unit: "箱".into(),
        unit_id: 1,
        units: vec![ProductUnit {
            unit_id: 1,
            name: "箱".into(),
            price_cents: Some(price_cents),
        }],
        price_cents,
        price_missing: false,
        price_source: Some("catalog"),
        scheme: None,
        price_note: None,
        model: None,
        stock: None,
        auxiliary_unit: None,
        minimum_quantity: 1,
        quantity_multiple: 1,
    }
}

pub(super) fn unconfigured() -> Error {
    Error(
        StatusCode::SERVICE_UNAVAILABLE,
        "请配置智邦档案接口或启动演示模式".into(),
    )
}

pub(super) fn upstream(message: &str) -> Error {
    Error(StatusCode::BAD_GATEWAY, message.into())
}

/// 未命中方案时的档案价说明：区分「方案未覆盖该单位」「方案已过期」
/// 「方案按其它单位定价」三种可操作情形，不写死具体单位名。
pub(super) fn scheme_note(reason: &PriceMiss, other_unit_hint: bool) -> String {
    match (reason, other_unit_hint) {
        (PriceMiss::NoScheme, true) => "未命中客户专属价方案；可改选其它销售单位".to_owned(),
        (PriceMiss::NoScheme, false) => reason.note().to_owned(),
        (PriceMiss::Expired, _) => "客户专属价方案已过期，按档案价成交".to_owned(),
        (PriceMiss::UnitMismatch, true) => "方案未覆盖该销售单位；可改选其它销售单位".to_owned(),
        (PriceMiss::UnitMismatch, false) => reason.note().to_owned(),
    }
}

/// 把 zhibang-bridge 的 ok 信封错误翻译为面向用户的中文错误；不区分重试语义，
/// 因为 Bridge 对上游已自行重试，开单侧写操作更不允许叠加重试。
fn bridge_envelope_error(code: &str, error: &Value) -> Error {
    let message = error["message"]
        .as_str()
        .unwrap_or("")
        .chars()
        .filter(|c| !c.is_control())
        .take(200)
        .collect::<String>();
    match code {
        "upstream_error" => upstream("智邦返回 HTTP 错误"),
        "unauthorized" => Error(
            StatusCode::BAD_GATEWAY,
            "Bridge 鉴权失败，请核对 ZHIBANG_BRIDGE_TOKEN".into(),
        ),
        "bad_request" => Error(
            StatusCode::BAD_GATEWAY,
            format!("智邦 Bridge 拒绝该请求：{message}").into(),
        ),
        "not_found" => Error(
            StatusCode::BAD_GATEWAY,
            format!("智邦 Bridge 未提供该接口：{message}").into(),
        ),
        "config_error" => Error(
            StatusCode::SERVICE_UNAVAILABLE,
            format!("智邦 Bridge 配置错误：{message}").into(),
        ),
        _ => Error(
            StatusCode::BAD_GATEWAY,
            format!("智邦 Bridge 返回错误（{code}）：{message}").into(),
        ),
    }
}

/// 解析 Bridge `GET /v1/fields/{dbname}/options` 的 200 响应：
/// `{ok:true, options:[{value,label}], fetched_at, stale}`。选项为空或形状不符按失败处理，
/// 由调用方决定回退上次成功值还是固定兜底。
fn parse_business_type_options(
    value: &Value,
) -> Result<(Vec<BusinessTypeOption>, Option<String>, bool)> {
    let Some(rows) = value.get("options").and_then(Value::as_array) else {
        return Err(upstream("Bridge 业务类型选项响应缺少 options"));
    };
    let mut options = Vec::new();
    for row in rows {
        let Some(value) = row
            .get("value")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|value| !value.is_empty() && value.chars().count() <= 50)
        else {
            continue;
        };
        let label = row
            .get("label")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|label| !label.is_empty())
            .unwrap_or(value);
        options.push(BusinessTypeOption {
            value: value.to_owned(),
            label: label.to_owned(),
        });
    }
    if options.is_empty() {
        return Err(upstream("Bridge 业务类型选项为空"));
    }
    let fetched_at = value
        .get("fetched_at")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|text| !text.is_empty())
        .map(str::to_owned);
    let stale = value.get("stale").and_then(Value::as_bool).unwrap_or(false);
    Ok((options, fetched_at, stale))
}

/// 失败负缓存是否仍然有效：基础窗口 15s，连续失败翻倍到 60s 封顶。
fn negative_cache_active(state: &LogisticsCompaniesState, base: std::time::Duration) -> bool {
    let Some(failed_at) = state.failed_at else {
        return false;
    };
    let shift = state.consecutive_failures.saturating_sub(1).min(2);
    let window = std::time::Duration::from_secs(base.as_secs().saturating_mul(1 << shift).min(60));
    failed_at.elapsed() < window
}

fn cached_result(cached: &LogisticsCompaniesCache) -> LogisticsCompanies {
    LogisticsCompanies {
        options: cached.options.clone(),
        fetched_at: cached.fetched_at.clone(),
        stale: cached.stale,
        degraded: false,
        from_upstream: false,
    }
}

/// 抓取失败/被单飞挡住时的返回：有上次成功值就标 stale，否则降级为空列表。
fn stale_or_degraded(state: &mut LogisticsCompaniesState) -> LogisticsCompanies {
    if let Some(cached) = state.cache.as_mut() {
        cached.stale = true;
        return LogisticsCompanies {
            options: cached.options.clone(),
            fetched_at: cached.fetched_at.clone(),
            stale: true,
            degraded: false,
            from_upstream: false,
        };
    }
    LogisticsCompanies::degraded()
}

/// 解析 Bridge `GET /v1/logistics-companies?enabled_only=1` 的 200 响应：
/// `{ok:true, companies:[{id,name,code,importance,enabled,manual,connected}], fetched_at, stale}`。
/// 只保留启用中、名称非空且不超过 50 字的公司，名称即 4023 的写入值；
/// 没有可用公司或形状不符按失败处理，由调用方决定回退上次成功值还是降级。
fn parse_logistics_companies(
    value: &Value,
) -> Result<(Vec<LogisticsCompanyOption>, Option<String>, bool)> {
    let Some(rows) = value.get("companies").and_then(Value::as_array) else {
        return Err(upstream("Bridge 物流公司档案响应缺少 companies"));
    };
    let mut options = Vec::new();
    let mut seen = std::collections::HashSet::new();
    for row in rows {
        if row.get("enabled").and_then(Value::as_bool) == Some(false) {
            continue;
        }
        let Some(name) = row
            .get("name")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|name| {
                !name.is_empty()
                    && name.chars().count() <= 50
                    && !name
                        .chars()
                        .any(|c| c.is_control() || c == '\u{feff}' || c == '\u{a0}')
            })
        else {
            continue;
        };
        if !seen.insert(name.to_owned()) {
            continue;
        }
        options.push(LogisticsCompanyOption {
            value: name.to_owned(),
            label: name.to_owned(),
        });
    }
    if options.is_empty() {
        return Err(upstream("Bridge 物流公司档案为空"));
    }
    let fetched_at = value
        .get("fetched_at")
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|text| !text.is_empty())
        .map(str::to_owned);
    let stale = value.get("stale").and_then(Value::as_bool).unwrap_or(false);
    Ok((options, fetched_at, stale))
}

pub(super) struct LiveCatalog {
    base: RwLock<String>,
    pub(super) launch_catalog_fields: Option<String>,
    fields: HashMap<String, String>,
    contract_columns: Option<ContractColumns>,
    contract_policy_fields: Option<ContractPolicyFields>,
    contract_write: Option<super::contract_write::Settings>,
    contract_write_origin: Option<String>,
    pub(super) connection_settings: tokio::sync::Mutex<()>,
    query_cache: RwLock<Arc<CatalogQueryCache>>,
    /// 价格方案展平结果缓存（60 秒 TTL），避免关键字输入时反复抓取明细。
    pub(super) scheme_rows_cache:
        tokio::sync::RwLock<Option<crate::price_schemes::SchemeRowsCache>>,
    /// 业务类型下拉选项状态：成功值 60 秒 TTL，冷启动失败另做短暂负缓存。
    business_type_options: tokio::sync::Mutex<BusinessTypeOptionsState>,
    /// 缓存 TTL 秒数：生产固定 60，单测可调小以验证过期重取。
    business_type_options_ttl_secs: std::sync::atomic::AtomicU64,
    /// 无成功值时的失败负缓存秒数：生产固定 15，单测可调小。
    business_type_options_failure_ttl_secs: std::sync::atomic::AtomicU64,
    /// 物流公司下拉选项状态：成功值 300 秒 TTL，冷启动失败另做短暂负缓存。
    logistics_companies: tokio::sync::Mutex<LogisticsCompaniesState>,
    /// 单飞抓取锁：抓取期间不持有状态锁，读请求仍能拿到缓存/降级结果。
    logistics_companies_fetch: tokio::sync::Mutex<()>,
    /// 缓存 TTL 秒数：生产固定 300，单测可调小以验证过期重取。
    logistics_companies_ttl_secs: std::sync::atomic::AtomicU64,
    /// 无成功值时的失败负缓存秒数：生产固定 15，单测可调小。
    logistics_companies_failure_ttl_secs: std::sync::atomic::AtomicU64,
    /// 强制刷新最小间隔秒数：生产固定 15，单测可调小。
    logistics_companies_refresh_interval_secs: std::sync::atomic::AtomicU64,
    directory: super::directory::Directory,
    shipment: Option<shipment::Configuration>,
    bridge_token: Option<String>,
    #[cfg(test)]
    transport: Option<TestTransport>,
}

type CustomerQuery = (String, Option<i64>, String);
type CustomerDetailQuery = (String, i64);
/// 商品可选销售单位及其档案单位价（price_cents 为 None 表示该单位无价）。
#[derive(Clone, serde::Serialize, serde::Deserialize, PartialEq)]
pub(super) struct ProductUnit {
    pub(super) unit_id: i64,
    pub(super) name: String,
    pub(super) price_cents: Option<i64>,
}

/// Bridge 手动刷新价格方案镜像的结果摘要（POST /v1/price-schemes/refresh）。
#[derive(Clone, serde::Serialize, serde::Deserialize)]
pub(super) struct SchemeSyncSummary {
    pub(super) reason: String,
    pub(super) scanned: usize,
    pub(super) parsed: usize,
    pub(super) skipped: usize,
    pub(super) failures: usize,
    pub(super) schemes: usize,
    pub(super) duration_ms: u64,
    pub(super) refreshed_at: Option<String>,
}

/// 一客一价命中结果：价格之外保留方案信息供开单页展示来源。
#[derive(Clone, serde::Serialize, serde::Deserialize, PartialEq)]
pub(super) struct SchemeQuote {
    pub(super) price_cents: i64,
    pub(super) scheme_title: Option<String>,
    pub(super) effect_from: Option<String>,
    pub(super) effect_to: Option<String>,
    pub(super) unit_name: Option<String>,
    pub(super) refreshed_at: Option<String>,
}

/// 取价镜像未命中原因：仅在 Bridge 正常应答（ok:true）时产生，
/// 用于开单页解释「为何显示档案价」；接口失败仍按上游错误中止。
#[derive(Clone, Copy, PartialEq)]
pub(super) enum PriceMiss {
    NoScheme,
    Expired,
    UnitMismatch,
}

impl PriceMiss {
    fn note(self) -> &'static str {
        match self {
            Self::NoScheme => "未命中客户专属价方案",
            Self::Expired => "方案已过期",
            Self::UnitMismatch => "方案单位与商品单位不一致",
        }
    }
}

/// 按单位取价的结果：命中方案报价，或带原因的未命中。
pub(super) enum UnitSchemeLookup {
    Hit(SchemeQuote),
    Miss(PriceMiss),
}

/// 一次取价镜像查询的结果：命中方案价或带原因回退档案价。
pub(super) enum PriceLookup {
    Hit(SchemeQuote),
    Miss(PriceMiss),
}

/// Bridge 取价镜像（GET /v1/price-schemes/lookup）的响应结构；price_e4 为
/// 万分之一元整数，换算整数分时按现有 hundredths 定长截断规则丢弃不足一分部分。
#[derive(serde::Deserialize)]
struct PriceSchemeLookup {
    found: bool,
    #[serde(default)]
    effective_now: bool,
    #[serde(default)]
    price_e4: Option<i64>,
    /// 返回命中的单位；与请求单位不一致时按未命中回退档案价。
    #[serde(default)]
    unit_id: Option<i64>,
    /// 方案名称与有效期，用于开单页展示「客户专属价」来源。
    #[serde(default)]
    scheme_title: Option<String>,
    #[serde(default)]
    effect_from: Option<String>,
    #[serde(default)]
    effect_to: Option<String>,
    /// 方案里的单位名（如「盒」），与命中的 unit_id 同源。
    #[serde(default)]
    unit_name: Option<String>,
    /// 取价镜像刷新时间，标识价格快照的新鲜度。
    #[serde(default)]
    refreshed_at: Option<String>,
}

#[derive(serde::Deserialize, Default)]
#[allow(dead_code)] // ok 信封标志：反序列化校验用，解析结果只取 lookup。
struct PriceSchemeEnvelope {
    ok: bool,
    #[serde(default)]
    lookup: Option<PriceSchemeLookup>,
}

type ProductQuery = (String, i64, Vec<i64>, String);

/// 一个业务类型下拉选项：`value` 写入智邦 4102，`label` 给界面展示。
#[derive(Clone, Debug, PartialEq, serde::Serialize, serde::Deserialize)]
pub(super) struct BusinessTypeOption {
    pub(super) value: String,
    pub(super) label: String,
}

/// `GET /api/business-type-options` 的响应：
/// - 正常/上次成功值：`options` + `fetched_at`，后者可能标注 `stale: true`；
/// - 从未成功：`options` 只含正常/赠送兜底，并带 `degraded: true`，HTTP 仍为 200。
#[derive(Clone, Debug, Default, PartialEq, serde::Serialize)]
pub(super) struct BusinessTypeOptions {
    pub(super) options: Vec<BusinessTypeOption>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(super) fetched_at: Option<String>,
    #[serde(skip_serializing_if = "is_false")]
    pub(super) stale: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub(super) degraded: bool,
    /// 本次结果是否直接来自 Bridge（不是进程内缓存/负缓存）；用于只在真正
    /// 抓取成功后持久化最近成功列表，避免每次试算都写设置表。
    #[serde(skip)]
    pub(super) from_upstream: bool,
}

fn is_false(value: &bool) -> bool {
    !*value
}

impl BusinessTypeOptions {
    /// Bridge 从没成功过的兜底：只保留现状默认两项，保证开单不被 5xx 挡住。
    pub(super) fn degraded() -> Self {
        Self {
            options: ["正常", "赠送"]
                .into_iter()
                .map(|value| BusinessTypeOption {
                    value: value.to_owned(),
                    label: value.to_owned(),
                })
                .collect(),
            fetched_at: None,
            stale: false,
            degraded: true,
            from_upstream: false,
        }
    }
}

#[derive(Default)]
struct BusinessTypeOptionsState {
    cache: Option<BusinessTypeOptionsCache>,
    /// 最近一次抓取失败时间；无成功值时的负缓存依据。
    failed_at: Option<tokio::time::Instant>,
}

#[derive(Clone)]
struct BusinessTypeOptionsCache {
    options: Vec<BusinessTypeOption>,
    fetched_at: Option<String>,
    /// 最近一次 Bridge 应答本身是否标记 stale（它自己保留了上次好值）。
    stale: bool,
    stored_at: tokio::time::Instant,
}

#[derive(Clone, Debug, PartialEq, serde::Serialize, serde::Deserialize)]
pub(super) struct LogisticsCompanyOption {
    pub(super) value: String,
    pub(super) label: String,
}

/// `GET /api/logistics-companies` 的响应：
/// - 正常/上次成功值：`options` + `fetched_at`，后者可能标注 `stale: true`；
/// - 从未成功：`options` 为空并带 `degraded: true`，HTTP 仍为 200，
///   页面据此允许「不选物流公司」直接开单。
#[derive(Clone, Debug, Default, PartialEq, serde::Serialize)]
pub(super) struct LogisticsCompanies {
    pub(super) options: Vec<LogisticsCompanyOption>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub(super) fetched_at: Option<String>,
    #[serde(skip_serializing_if = "is_false")]
    pub(super) stale: bool,
    #[serde(skip_serializing_if = "is_false")]
    pub(super) degraded: bool,
    /// 本次结果是否直接来自 Bridge；用于只在真正抓取成功后持久化最近成功列表。
    #[serde(skip)]
    pub(super) from_upstream: bool,
}

impl LogisticsCompanies {
    /// Bridge 从没成功过的兜底：空列表 + degraded，页面不阻断开单。
    pub(super) fn degraded() -> Self {
        Self {
            options: Vec::new(),
            fetched_at: None,
            stale: false,
            degraded: true,
            from_upstream: false,
        }
    }
}

#[derive(Default)]
struct LogisticsCompaniesState {
    cache: Option<LogisticsCompaniesCache>,
    /// 最近一次抓取失败时间；无成功值时的负缓存依据。
    failed_at: Option<tokio::time::Instant>,
    /// 连续失败次数：负缓存按 15 → 30 → 60 秒退避，避免 Bridge 挂起时串行请求反复等满超时。
    consecutive_failures: u32,
    /// 最近一次真正打到 Bridge 的强制刷新时间；用于限制 `refresh=1` 的频率。
    last_refresh_at: Option<tokio::time::Instant>,
}

#[derive(Clone)]
struct LogisticsCompaniesCache {
    options: Vec<LogisticsCompanyOption>,
    fetched_at: Option<String>,
    /// 最近一次 Bridge 应答本身是否标记 stale。
    stale: bool,
    stored_at: tokio::time::Instant,
}

#[derive(Default)]
struct CatalogQueryCache {
    customers: query_cache::QueryCache<CustomerQuery, Vec<Customer>>,
    customer_details: query_cache::QueryCache<CustomerDetailQuery, CustomerDetail>,
    products: query_cache::QueryCache<ProductQuery, Vec<Product>>,
}

#[cfg(test)]
pub(super) type TestTransport = fn(&str, Value) -> Result<(StatusCode, Value)>;

#[cfg(test)]
pub(super) fn test_catalog_unit_fields(transport: TestTransport) -> Catalog {
    test_catalog_policy_fields(
        transport,
        None,
        &["unit_names", "unit_prices", "customer_code"],
    )
}

/// 给测试目录挂上合同明细映射：开单页预览（Issue #14）需要真实 Settings。
#[cfg(test)]
pub(super) fn with_contract_write(mut catalog: Catalog, detail_fields: Value) -> Catalog {
    let Catalog::Live(live) = &mut catalog else {
        unreachable!("测试目录固定为 Live");
    };
    let live = std::sync::Arc::get_mut(live).expect("测试目录刚构造，只有一份引用");
    let origin = "http://mock.invalid";
    live.base = std::sync::RwLock::new(origin.to_owned());
    live.contract_write_origin = Some(origin.to_owned());
    let mut config: Value = serde_json::from_str(include_str!("../zhibang-contract-defaults.json"))
        .expect("内置合同默认配置");
    config["detail_fields"] = detail_fields;
    live.contract_write = super::contract_write::Settings::configure(Some(config.to_string()))
        .expect("测试写入配置应有效");
    catalog
}

#[cfg(test)]
pub(super) fn with_legacy_contract_write(
    mut catalog: Catalog,
    detail_fields: Value,
) -> (Catalog, String) {
    let Catalog::Live(live) = &mut catalog else {
        unreachable!("测试目录固定为 Live");
    };
    let live = std::sync::Arc::get_mut(live).expect("测试目录刚构造，只有一份引用");
    let origin = "http://mock.invalid";
    live.base = std::sync::RwLock::new(origin.to_owned());
    live.contract_write_origin = Some(origin.to_owned());
    let mut config: Value = serde_json::from_str(include_str!("../zhibang-contract-defaults.json"))
        .expect("内置合同默认配置");
    config["detail_fields"] = detail_fields;
    let (settings, warning) =
        super::contract_write::Settings::configure_for_startup(Some(config.to_string()))
            .expect("旧配置启动加载应成功");
    live.contract_write = settings;
    (catalog, warning.expect("旧配置必须返回降级告警"))
}

#[cfg(test)]
pub(super) fn test_catalog(transport: TestTransport) -> Catalog {
    test_catalog_policy(
        transport,
        Some("!B__SysCusmf_0_11001_9003_0"),
        Some("!B__SysCusmf_0_11001_9004_0"),
    )
}

#[cfg(test)]
pub(super) fn test_catalog_without_freight(transport: TestTransport) -> Catalog {
    test_catalog_policy(transport, None, None)
}

#[cfg(test)]
pub(super) fn test_catalog_without_freight_mode(transport: TestTransport) -> Catalog {
    test_catalog_policy(transport, Some("!B__SysCusmf_0_11001_9003_0"), None)
}

#[cfg(test)]
pub(super) fn test_catalog_without_policy(transport: TestTransport) -> Catalog {
    test_catalog_policy_fields(transport, None, &[])
}

#[cfg(test)]
fn test_catalog_policy(
    transport: TestTransport,
    freight_amount: Option<&str>,
    freight_mode: Option<&str>,
) -> Catalog {
    test_catalog_policy_fields(
        transport,
        Some(ContractPolicyFields {
            rebate_amount: "!B__SysCusmf_0_11001_9001_0".into(),
            gift_summary: "!B__SysCusmf_0_11001_9002_0".into(),
            freight_amount: freight_amount.map(str::to_owned),
            freight_mode: freight_mode.map(str::to_owned),
        }),
        &[],
    )
}

#[cfg(test)]
fn test_catalog_policy_fields(
    transport: TestTransport,
    contract_policy_fields: Option<ContractPolicyFields>,
    extra_product_fields: &[&str],
) -> Catalog {
    Catalog::Live(Arc::new(LiveCatalog {
        base: RwLock::new(String::new()),
        launch_catalog_fields: None,
        fields: [
            "customer_id",
            "customer_name",
            "product_id",
            "product_code",
            "product_name",
            "unit",
            "price",
            "unit_id",
        ]
        .into_iter()
        .chain(extra_product_fields.iter().copied())
        .map(|k| (k.into(), k.into()))
        .collect(),
        contract_columns: Some(ContractColumns {
            number: "htbh".into(),
            customer: "CompanyName".into(),
            id: "ord".into(),
        }),
        contract_policy_fields,
        contract_write: None,
        contract_write_origin: None,
        connection_settings: Default::default(),
        query_cache: Default::default(),
        scheme_rows_cache: Default::default(),
        business_type_options: Default::default(),
        logistics_companies: Default::default(),
        logistics_companies_fetch: Default::default(),
        logistics_companies_ttl_secs: std::sync::atomic::AtomicU64::new(
            LOGISTICS_COMPANIES_TTL_SECS,
        ),
        logistics_companies_failure_ttl_secs: std::sync::atomic::AtomicU64::new(
            LOGISTICS_COMPANIES_FAILURE_TTL_SECS,
        ),
        logistics_companies_refresh_interval_secs: std::sync::atomic::AtomicU64::new(
            LOGISTICS_COMPANIES_REFRESH_MIN_INTERVAL_SECS,
        ),
        business_type_options_ttl_secs: std::sync::atomic::AtomicU64::new(
            BUSINESS_TYPE_OPTIONS_TTL_SECS,
        ),
        business_type_options_failure_ttl_secs: std::sync::atomic::AtomicU64::new(
            BUSINESS_TYPE_OPTIONS_FAILURE_TTL_SECS,
        ),
        directory: super::directory::Directory::default(),
        shipment: None,
        bridge_token: None,
        transport: Some(transport),
    }))
}

/// 校验 Bridge 明细保存信封并取出 report：调用方拿到的是 report 本身
/// （`{"saved":true,"notes":[...]}`），不是外层 `{"ok":true,"report":{...}}`。
/// 换层形状时这里和 `bridge_skip_notes` 一起改，不做双形状兼容。
pub(super) fn detail_fields_report(value: Value) -> Result<Value> {
    if value["ok"] != json!(true) || value["report"]["saved"] != json!(true) {
        return Err(upstream("Bridge 未确认合同明细保存结果"));
    }
    Ok(value["report"].clone())
}

impl LiveCatalog {
    /// 保存新配置：严格校验，不允许缺 Bridge 补写前置条件。
    pub(super) fn configure(settings: &impl Fn(&str) -> Option<String>) -> Result<Self> {
        Self::configure_with(settings, false)
    }

    /// 启动加载：允许旧配置先把服务起起来，返回并打印降级告警。
    pub(super) fn configure_for_startup(
        settings: &impl Fn(&str) -> Option<String>,
    ) -> Result<Self> {
        Self::configure_with(settings, true)
    }

    fn configure_with(settings: &impl Fn(&str) -> Option<String>, startup: bool) -> Result<Self> {
        let required = |name| {
            settings(name)
                .filter(|s| !s.is_empty())
                .ok_or_else(|| Error::bad("智邦客户及商品字段映射不能为空"))
        };
        let base = settings("ZHIBANG_URL")
            .unwrap_or_default()
            .trim_end_matches('/')
            .to_owned();
        if base.is_empty() {
            return Err(Error::bad(
                "智邦地址未配置：请把 ZHIBANG_URL 设为 zhibang-bridge 的服务地址",
            ));
        }
        Self::validate_url(&base)?;
        let fields: HashMap<String, String> =
            serde_json::from_str(&required("ZHIBANG_CATALOG_FIELDS")?)
                .map_err(|_| Error::bad("智邦档案字段配置不是 JSON 对象"))?;
        for key in [
            "customer_id",
            "customer_name",
            "product_id",
            "product_code",
            "product_name",
            "unit",
            "price",
        ] {
            if fields.get(key).is_none_or(|v| v.trim().is_empty()) {
                return Err(Error::bad(&format!("智邦档案字段配置缺少 {key}")));
            }
        }
        if ["unit_names", "unit_prices"]
            .iter()
            .any(|key| fields.contains_key(*key))
            && fields.get("unit_id").is_none_or(|id| id.trim().is_empty())
        {
            return Err(Error::bad("智邦销售单位字典配置需要 unit_id"));
        }
        let contract_columns = settings("ZHIBANG_CONTRACT_LIST_FIELDS")
            .map(|value| {
                let columns: ContractColumns = serde_json::from_str(&value)
                    .map_err(|_| Error::bad("智邦合同列表列映射需要 number、customer 和 id"))?;
                let mut names = [&columns.number, &columns.customer, &columns.id];
                names.sort_unstable();
                if names.iter().any(|name| name.trim().is_empty())
                    || names.windows(2).any(|pair| pair[0] == pair[1])
                {
                    return Err(Error::bad("智邦合同列表列 ID 须非空且互不相同"));
                }
                Ok(columns)
            })
            .transpose()?;
        let contract_policy_fields = settings("ZHIBANG_CONTRACT_POLICY_FIELDS")
            .map(|value| {
                let fields: ContractPolicyFields = serde_json::from_str(&value).map_err(|_| {
                    Error::bad(
                        "智邦合同政策映射需要 rebate_amount、gift_summary 和可选的 freight_amount、freight_mode",
                    )
                })?;
                let valid = |field: &str| {
                    field.strip_prefix("!B__SysCusmf_").is_some_and(|suffix| {
                        !suffix.is_empty()
                            && suffix.len() <= 80
                            && suffix.bytes().all(|c| c.is_ascii_digit() || c == b'_')
                    })
                };
                let mut names = vec![fields.rebate_amount.as_str(), fields.gift_summary.as_str()];
                for field in [
                    fields.freight_amount.as_deref(),
                    fields.freight_mode.as_deref(),
                ]
                .into_iter()
                .flatten()
                {
                    names.push(field);
                }
                if names.iter().any(|name| !valid(name)) {
                    return Err(Error::bad("合同政策映射须填写合法的智邦自定义字段键"));
                }
                names.sort_unstable();
                if names.windows(2).any(|pair| pair[0] == pair[1]) {
                    return Err(Error::bad("合同政策映射须填写互不相同的智邦自定义字段键"));
                }
                Ok(fields)
            })
            .transpose()?;
        let (mut contract_write, bridge_warning) = if startup {
            let (settings, warning) = super::contract_write::Settings::configure_for_startup(
                settings("ZHIBANG_CONTRACT_WRITE"),
            )?;
            (settings, warning)
        } else {
            (
                super::contract_write::Settings::configure(settings("ZHIBANG_CONTRACT_WRITE"))?,
                None,
            )
        };
        if let Some(warning) = &bridge_warning {
            eprintln!("警告：{warning}");
        }
        // 部署恒为经 Bridge 接入的原点实例：已保存的高级设置按内置默认值做一次升级兼容归一。
        if let Some(write) = &mut contract_write {
            write.apply_origin_invoice_defaults()?;
            let base_quantity_columns = [
                ("product_id", "ord"),
                ("unit_id", "unitjb"),
                ("unit_names", "units"),
            ];
            if write.writes_base_quantity()
                && base_quantity_columns
                    .iter()
                    .any(|(key, column)| fields.get(*key).is_none_or(|field| field != column))
            {
                return Err(Error::bad(
                    "常用单位数量需要商品映射 product_id=ord、unit_id=unitjb、unit_names=units",
                ));
            }
        }
        if contract_write.is_some() && contract_columns.is_none() {
            return Err(Error::bad("启用智邦合同写入前须配置合同回查列"));
        }
        let contract_write_origin = (!base.is_empty()).then(|| base.clone());
        let bridge_token = std::env::var("ZHIBANG_BRIDGE_TOKEN")
            .ok()
            .map(|token| token.trim().to_owned())
            .filter(|token| !token.is_empty());
        if let Some(token) = &bridge_token
            && !token.bytes().all(|byte| (33..=126).contains(&byte))
        {
            return Err(Error::bad("ZHIBANG_BRIDGE_TOKEN 须为可打印 ASCII 字符"));
        }
        Ok(Self {
            base: RwLock::new(base),
            launch_catalog_fields: None,
            fields,
            contract_columns,
            contract_policy_fields,
            contract_write,
            contract_write_origin,
            connection_settings: Default::default(),
            query_cache: Default::default(),
            scheme_rows_cache: Default::default(),
            business_type_options: Default::default(),
            logistics_companies: Default::default(),
            logistics_companies_fetch: Default::default(),
            logistics_companies_ttl_secs: std::sync::atomic::AtomicU64::new(
                LOGISTICS_COMPANIES_TTL_SECS,
            ),
            logistics_companies_failure_ttl_secs: std::sync::atomic::AtomicU64::new(
                LOGISTICS_COMPANIES_FAILURE_TTL_SECS,
            ),
            logistics_companies_refresh_interval_secs: std::sync::atomic::AtomicU64::new(
                LOGISTICS_COMPANIES_REFRESH_MIN_INTERVAL_SECS,
            ),
            business_type_options_ttl_secs: std::sync::atomic::AtomicU64::new(
                BUSINESS_TYPE_OPTIONS_TTL_SECS,
            ),
            business_type_options_failure_ttl_secs: std::sync::atomic::AtomicU64::new(
                BUSINESS_TYPE_OPTIONS_FAILURE_TTL_SECS,
            ),
            directory: super::directory::Directory::default(),
            shipment: shipment::Configuration::configure(
                settings("ZHIBANG_SHIPMENT_FIELDS"),
                settings("ZHIBANG_SHIPMENT_SYNC_SECONDS"),
            )?,
            bridge_token,
            #[cfg(test)]
            transport: None,
        })
    }

    async fn post(&self, path: &str, data: Value) -> Result<(StatusCode, Value)> {
        self.post_authenticated(path, data, None).await
    }

    async fn post_authenticated(
        &self,
        path: &str,
        data: Value,
        token: Option<&str>,
    ) -> Result<(StatusCode, Value)> {
        self.post_at(None, path, data, token).await
    }

    async fn post_at(
        &self,
        base: Option<&str>,
        path: &str,
        data: Value,
        token: Option<&str>,
    ) -> Result<(StatusCode, Value)> {
        let started = std::time::Instant::now();
        let mut http_status = None;
        let response = self
            .send_at(
                base,
                path,
                data,
                token,
                &mut http_status,
                false,
                REQUEST_TIMEOUT_SECS,
            )
            .await;
        match &response {
            Ok((status, body)) => super::audit::zhibang(
                path,
                Some(status.as_u16()),
                integer(&body["Code"]).or_else(|| integer(&body["header"]["status"])),
                "received",
                started,
            ),
            Err(error) => super::audit::zhibang(path, http_status, None, &error.1.message, started),
        }
        response
    }

    /// `raw_envelope` 为 true 时不预翻译 Bridge ok 信封，把状态码与原始响应
    /// 交给调用方解析（如价格方案同步需要保留 Bridge 的失败原因）。
    async fn send_at(
        &self,
        base: Option<&str>,
        path: &str,
        data: Value,
        token: Option<&str>,
        http_status: &mut Option<u16>,
        raw_envelope: bool,
        timeout_secs: u64,
    ) -> Result<(StatusCode, Value)> {
        #[cfg(test)]
        if let Some(transport) = self.transport {
            // 与生产 curl 一样放到阻塞池，避免测试替身同步阻塞 async worker，
            // 也让超时/取消测试能观察真实的任务边界。
            let path = path.to_owned();
            return tokio::task::spawn_blocking(move || transport(&path, data))
                .await
                .map_err(|error| upstream(&format!("测试传输任务失败：{error}")))?;
        }
        let base = base
            .map(str::to_owned)
            .or_else(|| self.url())
            .filter(|base| !base.is_empty())
            .ok_or_else(|| {
                Error(
                    StatusCode::SERVICE_UNAVAILABLE,
                    "请先在系统设置中配置智邦地址".into(),
                )
            })?;
        let url = format!("{}{path}", base);
        let payload = serde_json::to_string(&data)?;
        let mut config = String::new();
        if let Some(token) = token {
            if token.is_empty() || !token.bytes().all(|byte| (33..=126).contains(&byte)) {
                return Err(upstream("智邦会话格式无效"));
            }
            config.push_str(&format!(
                "header = \"ZBAPI-Token: {}\"\n",
                escape_curl_config_value(token)
            ));
        }
        // Bridge 部署下统一注入 Bearer 令牌；凭据仍只经 curl stdin 的 --config 通道，
        // 不进命令行参数或日志。
        if let Some(bridge_token) = self.bridge_token.as_deref() {
            config.push_str(&format!(
                "header = \"Authorization: Bearer {}\"\n",
                escape_curl_config_value(bridge_token)
            ));
        }
        let (input, stdin_args) = if config.is_empty() {
            (payload, ["--data-binary", "@-"])
        } else {
            config.push_str(&format!(
                "data-binary = \"{}\"\n",
                escape_curl_config_value(&payload)
            ));
            (config, ["--config", "-"])
        };
        let (status, body) = tokio::task::spawn_blocking(move || {
            // Pass credentials and session data through stdin; never expose them in arguments.
            let mut child = Command::new("curl")
                .args([
                    "-q",
                    "--silent",
                    "--noproxy",
                    "*",
                    "--proto",
                    "=http,https",
                    "--connect-timeout",
                    "4",
                ])
                .arg("--max-time")
                .arg(timeout_secs.to_string())
                .args([
                    "--max-filesize",
                    "8388608",
                    "--header",
                    "Content-Type: application/json",
                    "--write-out",
                    "\n%{http_code}",
                ])
                .args(stdin_args)
                .arg(&url)
                .stdin(Stdio::piped())
                .stdout(Stdio::piped())
                .stderr(Stdio::null())
                .spawn()
                .map_err(|_| upstream("智邦适配器需要可执行的 curl"))?;
            let sent = child
                .stdin
                .take()
                .expect("piped stdin")
                .write_all(input.as_bytes());
            let output = child
                .wait_with_output()
                .map_err(|_| upstream("无法读取智邦响应"))?;
            if sent.is_err() || !output.status.success() {
                return Err(upstream("无法连接智邦、查询超时或响应超限"));
            }
            let separator = output
                .stdout
                .iter()
                .rposition(|b| *b == b'\n')
                .ok_or_else(|| upstream("智邦响应缺少 HTTP 状态"))?;
            let status = StatusCode::from_bytes(&output.stdout[separator + 1..])
                .map_err(|_| upstream("智邦响应状态无效"))?;
            let mut body = output.stdout;
            body.truncate(separator);
            Ok::<_, Error>((status, body))
        })
        .await
        .map_err(|_| upstream("智邦档案读取失败"))??;
        *http_status = Some(status.as_u16());
        // Bridge 自身错误使用 ok 信封（{ok:false,error:{code,message,hint}}）；兼容别名透传
        // 智邦原文时不会出现该形态。信封错误按固定文案翻译为一次确定结果，一律不自动重试。
        // 401 unauthorized 译为配置错误而非会话失效，避免触发本地会话登出。
        let parsed = serde_json::from_slice::<Value>(&body);
        if let Ok(value) = &parsed
            && value["ok"] == json!(false)
            && let Some(code) = value["error"]["code"].as_str()
            && !raw_envelope
        {
            return Err(bridge_envelope_error(code, &value["error"]));
        }
        if matches!(status, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
            return Ok((status, Value::Null));
        }
        if !status.is_success() {
            if raw_envelope {
                // 调用方自行解析信封，保留 Bridge 的原始失败原因。
                return Ok((status, parsed.unwrap_or(Value::Null)));
            }
            return Err(upstream("智邦返回 HTTP 错误"));
        }
        let mut value = parsed.map_err(|_| upstream("智邦返回不是有效的 JSON"))?;
        if path == CONTRACT_DETAIL
            && self
                .contract_write
                .as_ref()
                .is_some_and(|settings| settings.writes_base_quantity())
            && value["Data"]["contractlist"].is_array()
        {
            super::base_quantity::restore_numbers(&body, &mut value)?;
        }
        Ok((status, value))
    }

    /// Bridge 取价镜像的 GET 通道：无请求体，仅查询参数；鉴权与信封翻译同 send_at。
    pub(super) async fn get_at(&self, path: &str, query: &str) -> Result<Value> {
        self.get_at_with_timeout(path, query, REQUEST_TIMEOUT_SECS)
            .await
    }

    /// 同 `get_at`，但允许调用方指定 curl 总超时（物流公司档案抓取较慢）。
    async fn get_at_with_timeout(
        &self,
        path: &str,
        query: &str,
        timeout_secs: u64,
    ) -> Result<Value> {
        #[cfg(test)]
        if let Some(transport) = self.transport {
            // 复用 POST 传输桩：把查询串并进路径，body 用 Null 占位。
            let (status, value) = transport(&format!("{path}?{query}"), Value::Null)?;
            if value["ok"] == json!(false)
                && let Some(code) = value["error"]["code"].as_str()
            {
                return Err(bridge_envelope_error(code, &value["error"]));
            }
            if matches!(status, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
                return Ok(Value::Null);
            }
            if !status.is_success() {
                return Err(upstream("智邦返回 HTTP 错误"));
            }
            return Ok(value);
        }
        let base = self.url().filter(|base| !base.is_empty()).ok_or_else(|| {
            Error(
                StatusCode::SERVICE_UNAVAILABLE,
                "请先在系统设置中配置智邦地址".into(),
            )
        })?;
        let url = format!("{}{path}?{query}", base);
        // 鉴权头仍只经 curl stdin 的 --config 通道传递。
        let mut config = String::new();
        if let Some(bridge_token) = self.bridge_token.as_deref() {
            config.push_str(&format!(
                "header = \"Authorization: Bearer {}\"\n",
                escape_curl_config_value(bridge_token)
            ));
        }
        let input = config;
        let stdin_args = ["--config", "-"];
        let timeout = timeout_secs.to_string();
        let (status, body) = tokio::task::spawn_blocking(move || {
            let mut child = Command::new("curl")
                .args([
                    "-q",
                    "--silent",
                    "--noproxy",
                    "*",
                    "--proto",
                    "=http,https",
                    "--connect-timeout",
                    "4",
                    "--max-time",
                    timeout.as_str(),
                    "--max-filesize",
                    "8388608",
                    "--get",
                    "--write-out",
                    "
%{http_code}",
                ])
                .args(stdin_args)
                .arg(&url)
                .stdin(Stdio::piped())
                .stdout(Stdio::piped())
                .stderr(Stdio::null())
                .spawn()
                .map_err(|_| upstream("智邦适配器需要可执行的 curl"))?;
            let sent = child
                .stdin
                .take()
                .expect("piped stdin")
                .write_all(input.as_bytes());
            let output = child
                .wait_with_output()
                .map_err(|_| upstream("无法读取智邦响应"))?;
            if sent.is_err() || !output.status.success() {
                return Err(upstream("无法连接智邦、查询超时或响应超限"));
            }
            let separator = output
                .stdout
                .iter()
                .rposition(|b| *b == b'\n')
                .ok_or_else(|| upstream("智邦响应缺少 HTTP 状态"))?;
            let status = StatusCode::from_bytes(&output.stdout[separator + 1..])
                .map_err(|_| upstream("智邦响应状态无效"))?;
            let mut body = output.stdout;
            body.truncate(separator);
            Ok::<_, Error>((status, body))
        })
        .await
        .map_err(|_| upstream("智邦档案读取失败"))??;
        // Bridge 自身错误使用 ok 信封；鉴权失败译为配置错误而非会话失效，一律不自动重试。
        let parsed = serde_json::from_slice::<Value>(&body);
        if let Ok(value) = &parsed
            && value["ok"] == json!(false)
            && let Some(code) = value["error"]["code"].as_str()
        {
            return Err(bridge_envelope_error(code, &value["error"]));
        }
        if matches!(status, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
            return Ok(Value::Null);
        }
        if !status.is_success() {
            return Err(upstream("智邦返回 HTTP 错误"));
        }
        if path == "/v1/raw" {
            return String::from_utf8(body)
                .map(Value::String)
                .map_err(|_| upstream("智邦商品详情不是 UTF-8 页面"));
        }
        parsed.map_err(|_| upstream("智邦返回不是有效的 JSON"))
    }

    /// 业务类型下拉选项：优先本进程缓存（默认 60 秒），过期或 `refresh` 时实时读
    /// Bridge。任何失败都降级为上次成功值（stale:true）或固定两项兜底（degraded:true），
    /// 绝不把 5xx 透给开单页。没有成功值时的失败结果做 15 秒负缓存，避免冷启动或
    /// 上游故障时并发请求串行重复抓取；`refresh=1` 始终强制重试。
    async fn business_type_options(&self, refresh: bool) -> BusinessTypeOptions {
        let mut state = self.business_type_options.lock().await;
        let ttl = std::time::Duration::from_secs(
            self.business_type_options_ttl_secs
                .load(std::sync::atomic::Ordering::Relaxed),
        );
        let failure_ttl = std::time::Duration::from_secs(
            self.business_type_options_failure_ttl_secs
                .load(std::sync::atomic::Ordering::Relaxed),
        );
        if !refresh
            && let Some(cached) = state.cache.as_ref()
            && cached.stored_at.elapsed() < ttl
        {
            return BusinessTypeOptions {
                options: cached.options.clone(),
                fetched_at: cached.fetched_at.clone(),
                stale: cached.stale,
                degraded: false,
                from_upstream: false,
            };
        }
        // 刚失败过且负缓存未过期：有成功值就给 stale 旧值，没有就直接 degraded，
        // 不再为每个并发请求各等一次上游超时。
        if !refresh
            && state
                .failed_at
                .is_some_and(|failed_at| failed_at.elapsed() < failure_ttl)
        {
            if let Some(cached) = state.cache.as_mut() {
                cached.stale = true;
                return BusinessTypeOptions {
                    options: cached.options.clone(),
                    fetched_at: cached.fetched_at.clone(),
                    stale: true,
                    degraded: false,
                    from_upstream: false,
                };
            }
            return BusinessTypeOptions::degraded();
        }
        let query = if refresh { "refresh=1" } else { "" };
        match self
            .get_at(BUSINESS_TYPE_OPTIONS_PATH, query)
            .await
            .and_then(|value| parse_business_type_options(&value))
        {
            Ok((options, fetched_at, stale)) => {
                state.cache = Some(BusinessTypeOptionsCache {
                    options: options.clone(),
                    fetched_at: fetched_at.clone(),
                    stale,
                    stored_at: tokio::time::Instant::now(),
                });
                state.failed_at = None;
                BusinessTypeOptions {
                    options,
                    fetched_at,
                    stale,
                    degraded: false,
                    from_upstream: true,
                }
            }
            Err(_) => {
                state.failed_at = Some(tokio::time::Instant::now());
                if let Some(cached) = state.cache.as_mut() {
                    cached.stale = true;
                    cached.stored_at = tokio::time::Instant::now();
                    return BusinessTypeOptions {
                        options: cached.options.clone(),
                        fetched_at: cached.fetched_at.clone(),
                        stale: true,
                        degraded: false,
                        from_upstream: false,
                    };
                }
                BusinessTypeOptions::degraded()
            }
        }
    }

    /// 热切换 Bridge 地址后清空选项缓存，避免旧实例的选项被当作新实例的 stale 值。
    pub(super) async fn clear_business_type_options(&self) {
        *self.business_type_options.lock().await = BusinessTypeOptionsState::default();
    }

    /// 物流公司下拉选项：优先进程内缓存（默认 300 秒），过期或 `refresh` 时实时读
    /// Bridge。失败降级为上次成功值（stale:true）或空列表（degraded:true），
    /// 绝不把 5xx 透给开单页。没有成功值时的失败结果做 15 秒负缓存。
    ///
    /// 抓取期间不持有状态锁：读请求（尤其开单校验）只短暂取锁读缓存，抓取本身由
    /// 单独的单飞锁串行化；拿不到抓取权时直接返回现有值，绝不排队等上游。
    async fn logistics_companies(&self, refresh: bool) -> LogisticsCompanies {
        let ttl = std::time::Duration::from_secs(
            self.logistics_companies_ttl_secs
                .load(std::sync::atomic::Ordering::Relaxed),
        );
        let failure_ttl = std::time::Duration::from_secs(
            self.logistics_companies_failure_ttl_secs
                .load(std::sync::atomic::Ordering::Relaxed),
        );
        let refresh_interval = std::time::Duration::from_secs(
            self.logistics_companies_refresh_interval_secs
                .load(std::sync::atomic::Ordering::Relaxed),
        );
        let mut refresh = refresh;
        {
            let mut state = self.logistics_companies.lock().await;
            if refresh
                && state
                    .last_refresh_at
                    .is_some_and(|at| at.elapsed() < refresh_interval)
            {
                // 限频：刚强制刷新过，本次按普通读处理。
                refresh = false;
            }
            if !refresh
                && let Some(cached) = state.cache.as_ref()
                && cached.stored_at.elapsed() < ttl
            {
                return cached_result(cached);
            }
            if !refresh && negative_cache_active(&state, failure_ttl) {
                return stale_or_degraded(&mut state);
            }
        }
        // 单飞：另一请求正在抓取时直接返回现有值，不排队等上游。
        let Ok(_fetch) = self.logistics_companies_fetch.try_lock() else {
            let mut state = self.logistics_companies.lock().await;
            return stale_or_degraded(&mut state);
        };
        {
            // 拿到抓取权后复查：可能刚有人抓完，或失败负缓存已生效。
            let mut state = self.logistics_companies.lock().await;
            if refresh
                && state
                    .last_refresh_at
                    .is_some_and(|at| at.elapsed() < refresh_interval)
            {
                refresh = false;
            }
            if !refresh
                && let Some(cached) = state.cache.as_ref()
                && cached.stored_at.elapsed() < ttl
            {
                return cached_result(cached);
            }
            if !refresh && negative_cache_active(&state, failure_ttl) {
                return stale_or_degraded(&mut state);
            }
            if refresh {
                state.last_refresh_at = Some(tokio::time::Instant::now());
            }
        }
        let query = if refresh {
            "enabled_only=1&refresh=1"
        } else {
            "enabled_only=1"
        };
        let fetched = self
            .get_at_with_timeout(
                LOGISTICS_COMPANIES_PATH,
                query,
                LOGISTICS_COMPANIES_TIMEOUT_SECS,
            )
            .await
            .and_then(|value| parse_logistics_companies(&value));
        let mut state = self.logistics_companies.lock().await;
        match fetched {
            Ok((options, fetched_at, stale)) => {
                state.cache = Some(LogisticsCompaniesCache {
                    options: options.clone(),
                    fetched_at: fetched_at.clone(),
                    stale,
                    stored_at: tokio::time::Instant::now(),
                });
                state.failed_at = None;
                state.consecutive_failures = 0;
                LogisticsCompanies {
                    options,
                    fetched_at,
                    stale,
                    degraded: false,
                    from_upstream: true,
                }
            }
            Err(_) => {
                // 失败不续缓存 TTL：靠负缓存挡住重复抓取，连续失败时逐步拉长窗口。
                state.failed_at = Some(tokio::time::Instant::now());
                state.consecutive_failures = state.consecutive_failures.saturating_add(1);
                stale_or_degraded(&mut state)
            }
        }
    }

    /// 热切换 Bridge 地址后清空物流公司缓存，避免旧实例的公司被当作新实例的 stale 值。
    pub(super) async fn clear_logistics_companies(&self) {
        *self.logistics_companies.lock().await = LogisticsCompaniesState::default();
    }

    /// 通过 Bridge 的既有 Web 会话保存合同明细自定义列（OpenAPI 无法写入）：
    /// 业务类型 + 返利/运费四列 + 运费支付方式，按页面 dbname 批量 patch。
    /// 返回 Bridge 的保存报告；调用方仍需回读合同详情确认实际写入。
    async fn save_contract_detail_rows(
        &self,
        ord: i64,
        rows: &[super::contract_write::DetailRowWrite],
    ) -> Result<Value> {
        let body = json!({
            "rows": rows
                .iter()
                .map(|row| {
                    let mut value = json!({
                        "row_id": row.row_id,
                        "business_type": row.business_type,
                    });
                    if !row.fields.is_empty() {
                        value["fields"] = json!(row.fields);
                    }
                    value
                })
                .collect::<Vec<_>>()
        });
        let mut http_status = None;
        let (status, value) = self
            .send_at(
                None,
                &format!("/v1/contracts/{ord}/detail-fields"),
                body,
                None,
                &mut http_status,
                false,
                CONTRACT_DETAIL_SAVE_TIMEOUT_SECS,
            )
            .await?;
        if matches!(status, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
            return Err(Error(
                StatusCode::BAD_GATEWAY,
                "Bridge 鉴权失败，请核对 ZHIBANG_BRIDGE_TOKEN".into(),
            ));
        }
        detail_fields_report(value)
    }

    /// 取价镜像查询：Bridge 正常应答（ok:true）时返回命中方案报价，或带原因的
    /// 未命中（供前端解释为何显示档案价）；接口或传输失败返回 Err（不静默回退，
    /// 保持既有失败即中止语义）。
    async fn lookup_price(
        &self,
        customer_id: i64,
        product_id: i64,
        unit_id: i64,
    ) -> Result<PriceLookup> {
        // 三个参数都是数字，无需 URL 编码；unit_id=0 表示不限单位。
        let query = format!("customer_id={customer_id}&product_id={product_id}&unit_id={unit_id}");
        let value = self.get_at("/v1/price-schemes/lookup", &query).await?;
        let envelope: PriceSchemeEnvelope =
            serde_json::from_value(value).map_err(|_| upstream("智邦 Bridge 取价响应格式无效"))?;
        let Some(lookup) = envelope.lookup else {
            return Ok(PriceLookup::Miss(PriceMiss::NoScheme));
        };
        if !lookup.found {
            return Ok(PriceLookup::Miss(PriceMiss::NoScheme));
        }
        if !lookup.effective_now {
            return Ok(PriceLookup::Miss(PriceMiss::Expired));
        }
        if lookup.unit_id.is_some_and(|returned| returned != unit_id) {
            return Ok(PriceLookup::Miss(PriceMiss::UnitMismatch));
        }
        let Some(price_e4) = lookup.price_e4 else {
            return Ok(PriceLookup::Miss(PriceMiss::NoScheme));
        };
        if price_e4 < 0 || price_e4 / 100 > 100_000_000 {
            return Err(upstream("智邦 Bridge 取价数值超出可用范围"));
        }
        // 万分之一元 → 整数分：整数除法即现有 hundredths 定长截断语义。
        Ok(PriceLookup::Hit(SchemeQuote {
            price_cents: price_e4 / 100,
            scheme_title: lookup.scheme_title,
            effect_from: lookup.effect_from,
            effect_to: lookup.effect_to,
            unit_name: lookup.unit_name,
            refreshed_at: lookup.refreshed_at,
        }))
    }

    /// 手动刷新价格方案镜像：代理 Bridge `POST /v1/price-schemes/refresh`。
    /// Bridge 失败保留旧镜像；`upstream_error` 保留 Bridge 的原始原因（多为智邦
    /// Web 账号权限或网络问题），并补充排查提示；401 属于 Bridge 令牌配置错误。
    pub(super) async fn refresh_price_schemes(&self) -> Result<SchemeSyncSummary> {
        let mut http_status = None;
        let (status, body) = self
            .send_at(
                None,
                "/v1/price-schemes/refresh",
                json!({}),
                None,
                &mut http_status,
                true,
                REQUEST_TIMEOUT_SECS,
            )
            .await?;
        if matches!(status, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) {
            return Err(Error(
                StatusCode::BAD_GATEWAY,
                "Bridge 鉴权失败，请核对 ZHIBANG_BRIDGE_TOKEN".into(),
            ));
        }
        if !status.is_success() {
            let reason = body["error"]["message"]
                .as_str()
                .map(str::trim)
                .filter(|reason| !reason.is_empty())
                .unwrap_or("Bridge 未返回原因");
            return Err(Error(
                StatusCode::BAD_GATEWAY,
                format!(
                    "价格方案同步失败：{reason}。请检查智邦 Web 账号权限与网络，同步期间旧镜像仍可查询"
                ).into(),
            ));
        }
        let summary: SchemeSyncSummary = serde_json::from_value(body["sync"].clone())
            .map_err(|_| upstream("智邦 Bridge 同步响应格式无效"))?;
        // 同步成功后镜像已变化，失效展平缓存让下次查询重新抓取明细。
        *self.scheme_rows_cache.write().await = None;
        Ok(summary)
    }

    pub(super) fn validate_url(value: &str) -> Result<String> {
        let base = value.trim().trim_end_matches('/');
        let uri: Uri = base.parse().map_err(|_| Error::bad("智邦地址无效"))?;
        if base.is_empty()
            || !matches!(uri.scheme_str(), Some("http" | "https"))
            || uri.host().is_none()
            || uri.authority().is_some_and(|a| a.as_str().contains('@'))
            || uri.path() != "/"
            || uri.query().is_some()
        {
            return Err(Error::bad(
                "智邦地址须是 HTTP 或 HTTPS 服务根地址，不能包含接口路径或查询参数",
            ));
        }
        Ok(base.to_owned())
    }

    pub(super) fn url(&self) -> Option<String> {
        self.base
            .read()
            .ok()
            .map(|value| value.clone())
            .filter(|value| !value.is_empty())
    }

    fn set_url(&self, value: &str) -> Result<()> {
        let normalized = Self::validate_url(value)?;
        *self
            .base
            .write()
            .map_err(|_| upstream("智邦连接配置写入失败"))? = normalized;
        self.invalidate_query_cache();
        Ok(())
    }

    fn query_cache(&self) -> Arc<CatalogQueryCache> {
        self.query_cache.read().expect("catalog cache lock").clone()
    }

    pub(super) fn invalidate_query_cache(&self) {
        *self.query_cache.write().expect("catalog cache lock") = Arc::default();
    }

    /// 连接测试打 Bridge 的**受鉴权**只读端点 `GET {base}/v1/session`。Bridge 的
    /// `/healthz` 是免鉴权白名单，任何令牌都返回 200，无法校验令牌，因此不能用作
    /// 连接测试。这里 200 表示接口连通且令牌有效；401/403 表示可达但令牌无效；
    /// 404 表示 Bridge 版本过旧或地址不对；其它状态一律按不可达处理。超时和连接
    /// 失败由传输层直接报错。令牌只经 curl stdin 的 --config 通道传递，不进入
    /// argv、错误消息或日志。
    async fn probe_url(&self, value: &str) -> Result<ConnectionTest> {
        let base = Self::validate_url(value)?;
        let (status, _) = self.probe_get(&base).await?;
        Ok(Self::connection_test(status))
    }

    /// 连接测试的原始 GET 通道：返回 curl/传输桩给出的状态与响应体，三态解释统一
    /// 交给 `connection_test`，测试不再复制一份映射逻辑。
    async fn probe_get(&self, base: &str) -> Result<(StatusCode, Value)> {
        #[cfg(test)]
        if let Some(transport) = self.transport {
            return transport(PROBE_PATH, Value::Null);
        }
        let url = format!("{base}{PROBE_PATH}");
        let (args, config) = probe_request_args(self.bridge_token.as_deref());
        tokio::task::spawn_blocking(move || {
            let mut child = Command::new("curl")
                .args(&args)
                .arg(&url)
                .stdin(Stdio::piped())
                .stdout(Stdio::piped())
                .stderr(Stdio::null())
                .spawn()
                .map_err(|_| upstream("智邦适配器需要可执行的 curl"))?;
            let sent = child
                .stdin
                .take()
                .expect("piped stdin")
                .write_all(config.as_bytes());
            let output = child
                .wait_with_output()
                .map_err(|_| upstream("无法读取智邦连接测试结果"))?;
            if sent.is_err() || !output.status.success() {
                return Err(upstream("无法连接智邦、连接测试超时或响应超限"));
            }
            let separator = output
                .stdout
                .iter()
                .rposition(|byte| *byte == b'\n')
                .ok_or_else(|| upstream("智邦连接测试未返回 HTTP 状态"))?;
            let status = StatusCode::from_bytes(&output.stdout[separator + 1..])
                .map_err(|_| upstream("智邦连接测试未返回 HTTP 状态"))?;
            let mut body = output.stdout;
            body.truncate(separator);
            Ok::<_, Error>((
                status,
                serde_json::from_slice::<Value>(&body).unwrap_or(Value::Null),
            ))
        })
        .await
        .map_err(|_| upstream("智邦连接测试失败"))?
    }

    /// 连接测试三态映射：200 令牌有效；401/403 可达但令牌无效；其余不可达。
    fn connection_test(status: StatusCode) -> ConnectionTest {
        let (reachable, token_valid) = match status {
            StatusCode::OK => (true, true),
            StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN => (true, false),
            _ => (false, false),
        };
        ConnectionTest {
            reachable,
            token_valid,
            http_status: status.as_u16(),
            endpoint: PROBE_PATH.into(),
        }
    }

    pub(super) async fn login(&self, username: &str, password: &str) -> Result<String> {
        self.login_at(None, username, password).await
    }

    pub(super) async fn login_at(
        &self,
        base: Option<&str>,
        username: &str,
        password: &str,
    ) -> Result<String> {
        let serial = Uuid::new_v4().simple().to_string();
        let (status, doc) = self
            .post_at(
                base,
                "/webapi/v3/ov1/login",
                json!({"datas":[
                    {"id":"user","val":format!("txt:{username}")},
                    {"id":"password","val":format!("txt:{password}")},
                    {"id":"serialnum","val":format!("txt:{}", &serial[..16])}
                ]}),
                None,
            )
            .await?;
        match integer(&doc["header"]["status"]) {
            Some(0) if status.is_success() => doc["header"]["session"]
                .as_str()
                .filter(|s| !s.is_empty())
                .map(str::to_owned)
                .ok_or_else(|| upstream("智邦登录未返回会话")),
            Some(_) => Err(Error(
                StatusCode::UNAUTHORIZED,
                "智邦拒绝登录，请核对账号或在智邦检查验证码要求".into(),
            )),
            None if matches!(status, StatusCode::UNAUTHORIZED | StatusCode::FORBIDDEN) => {
                Err(Error(StatusCode::UNAUTHORIZED, "智邦拒绝登录".into()))
            }
            None => Err(upstream("智邦登录响应格式无效")),
        }
    }

    async fn list(
        &self,
        token: &str,
        path: &str,
        filters: &[(&str, Value)],
        size: i64,
    ) -> Result<Table> {
        self.list_page(token, path, filters, size, 1).await
    }

    async fn list_page(
        &self,
        token: &str,
        path: &str,
        filters: &[(&str, Value)],
        size: i64,
        page: usize,
    ) -> Result<Table> {
        let mut datas = filters
            .iter()
            .map(|(id, val)| json!({"id":id,"val":val}))
            .collect::<Vec<_>>();
        datas.extend([
            json!({"id":"pagesize","val":size}),
            json!({"id":"pageindex","val":page}),
        ]);
        let (status, doc) = self
            .post(
                path,
                json!({"session":token,"cmdkey":"refresh","datas":datas}),
            )
            .await?;
        if status == StatusCode::UNAUTHORIZED
            || integer(&doc["Code"]) == Some(400)
            || integer(&doc["header"]["status"]) == Some(15)
        {
            return Err(Error(
                StatusCode::UNAUTHORIZED,
                "智邦会话失效，请重新登录".into(),
            ));
        }
        if status == StatusCode::FORBIDDEN {
            return Err(Error(
                StatusCode::FORBIDDEN,
                "当前智邦账号无权查询该档案".into(),
            ));
        }
        if let Some(code) = integer(&doc["header"]["status"]).filter(|code| *code != 0) {
            return Err(upstream(&format!("智邦档案查询失败（状态 {code}）")));
        }
        Table::parse(&doc)
    }

    async fn cached_customers(
        &self,
        token: &str,
        id: Option<i64>,
        query: &str,
        read: CatalogRead,
    ) -> Result<Vec<Customer>> {
        self.query_cache()
            .customers
            .get(
                (token.to_owned(), id, query.to_owned()),
                self.directory.interval(),
                matches!(read, CatalogRead::Fresh),
                self.customers(token, id, query),
            )
            .await
    }

    async fn customers(&self, token: &str, id: Option<i64>, query: &str) -> Result<Vec<Customer>> {
        let filters = [
            ("searchKey", json!(query)),
            (
                "telord",
                json!(id.map(|x| x.to_string()).unwrap_or_default()),
            ),
        ];
        let table = self.list(token, CUSTOMERS, &filters, 50).await?;
        self.customer_rows(&table, id)
    }

    async fn customer_detail(&self, token: &str, customer: i64) -> Result<CustomerDetail> {
        let (status, doc) = self
            .post(
                CUSTOMER_DETAIL,
                json!({
                    "session":token, "datas":[{"id":"ord","val":customer},{"id":"edit","val":"1"}]
                }),
            )
            .await?;
        if status == StatusCode::UNAUTHORIZED || integer(&doc["header"]["status"]) == Some(15) {
            return Err(Error(
                StatusCode::UNAUTHORIZED,
                "智邦会话失效，请重新登录".into(),
            ));
        }
        let bill = &doc["body"]["bill"];
        if status != StatusCode::OK
            || integer(&doc["header"]["status"]) != Some(0)
            || integer(&bill["value"]) != Some(customer)
        {
            return Err(upstream("智邦客户详情未返回同一客户"));
        }
        let groups = bill["groups"]
            .as_array()
            .ok_or_else(|| upstream("智邦客户详情没有字段组"))?;
        let field = |key: &str| {
            let id = self.fields.get(key)?;
            groups
                .iter()
                .filter_map(|group| group["fields"].as_array())
                .flatten()
                .find(|field| field["id"].as_str() == Some(id.as_str()))
                .and_then(|field| {
                    [&field["text"], &field["value"]]
                        .into_iter()
                        .filter_map(string)
                        .map(|value| value.trim().to_owned())
                        .find(|value| !value.is_empty())
                })
        };
        Ok(CustomerDetail {
            address: field("customer_detail_address"),
            code: field("customer_detail_code"),
        })
    }

    fn customer_rows(&self, table: &Table, id: Option<i64>) -> Result<Vec<Customer>> {
        let category_col = self.fields.get("customer_category");
        if !table.rows.is_empty() && category_col.is_some_and(|col| !table.columns.contains(col)) {
            return Err(upstream(
                "智邦客户列表缺少已配置的类别列，请核对 customer_category 映射",
            ));
        }
        let mut customers = Vec::new();
        for row in &table.rows {
            let id_col = self.field(&table, row, "customer_id")?;
            let current = integer(id_col)
                .filter(|i| super::rules::valid_id(*i))
                .ok_or_else(|| upstream("智邦客户 ID 格式无效"))?;
            if id.is_some_and(|wanted| current != wanted) {
                continue;
            }
            let address = self
                .fields
                .get("address")
                .and_then(|col| table.read(row, col))
                .and_then(string)
                .unwrap_or_default();
            customers.push(Customer {
                id: current,
                name: self.text(table, row, "customer_name")?,
                address,
                code: self
                    .fields
                    .get("customer_code")
                    .and_then(|col| table.read(row, col))
                    .and_then(string),
                category: category_col
                    .and_then(|col| table.read(row, col))
                    .and_then(string)
                    .map(|value| value.trim().to_owned())
                    .filter(|value| !value.is_empty()),
            });
        }
        Ok(customers)
    }

    pub(super) fn directory(&self) -> &super::directory::Directory {
        &self.directory
    }

    pub(super) async fn download_directory(
        &self,
        token: &str,
    ) -> Result<super::directory::Snapshot> {
        let customers = self
            .list_all(token, CUSTOMERS, &[], None, |table| {
                self.customer_rows(table, None)
                    .map(|rows| rows.into_iter().map(|row| (row.id, row)).collect())
            })
            .await?;
        let products = self
            .list_all(
                token,
                PRODUCTS,
                &[("company", json!("")), ("ords", json!(""))],
                None,
                |table| {
                    table
                        .rows
                        .iter()
                        .map(|row| {
                            let id = integer(self.field(table, row, "product_id")?)
                                .filter(|id| super::rules::valid_id(*id))
                                .ok_or_else(|| upstream("智邦商品 ID 格式无效"))?;
                            let unit = self.product_unit(table, row)?;
                            let default_unit_id = self
                                .fields
                                .get("unit_id")
                                .and_then(|column| table.read(row, column))
                                .and_then(integer)
                                .filter(|id| *id > 0);
                            let units = self.directory_units(table, row, default_unit_id, &unit);
                            let gift_units = self
                                .checked_product_units(table, row, default_unit_id.unwrap_or(0))
                                .ok()
                                .map(|units| {
                                    units
                                        .into_iter()
                                        .filter(|unit| unit.unit_id > 0)
                                        .map(|unit| (unit.unit_id, unit.name))
                                        .collect()
                                });
                            Ok((
                                id,
                                super::directory::ProductChoice {
                                    id,
                                    // 编码为空只影响这一个商品：先按空值收下，
                                    // 整页分页计数保持准确，随后再统一跳过。
                                    code: self.product_code(table, row)?.unwrap_or_default(),
                                    name: self.text(table, row, "product_name")?,
                                    unit,
                                    default_unit_id,
                                    units,
                                    gift_units,
                                },
                            ))
                        })
                        .collect()
                },
            )
            .await?;
        // 下单依赖商品编码；单行编码缺失不应让整份档案快照失败，跳过后由
        // 运维日志提示上游补全，其它客户和商品照常可用。
        let total_products = products.len();
        let mut skipped = 0;
        let products = products
            .into_iter()
            .filter_map(|product| {
                if product.code.trim().is_empty() {
                    skipped += 1;
                    None
                } else {
                    Some(product)
                }
            })
            .collect();
        if skipped > 0 {
            eprintln!("警告：智邦商品档案有 {skipped}/{total_products} 行缺少商品编码，已跳过");
        }
        Ok(super::directory::Snapshot {
            customers,
            products,
        })
    }

    async fn list_all<T>(
        &self,
        token: &str,
        path: &str,
        filters: &[(&str, Value)],
        strict_limit: Option<usize>,
        parse: impl Fn(&Table) -> Result<Vec<(i64, T)>>,
    ) -> Result<Vec<T>> {
        let mut result = Vec::new();
        let mut seen = std::collections::HashSet::new();
        let mut expected_total = None;
        for page in 1..=1_000 {
            let table = self.list_page(token, path, filters, 50, page).await?;
            if let Some(limit) = strict_limit {
                let total = table
                    .total
                    .filter(|total| *total <= limit)
                    .ok_or_else(|| upstream("智邦履约分页缺少总数或超出单次范围"))?;
                if expected_total
                    .replace(total)
                    .is_some_and(|old| old != total)
                    || table.rows.len() > 50
                {
                    return Err(upstream("智邦履约分页总数已改变"));
                }
            }
            if table.rows.is_empty() {
                return if table.total.is_none_or(|total| total == result.len()) {
                    Ok(result)
                } else {
                    Err(upstream("智邦档案分页提前结束"))
                };
            }
            for (id, row) in parse(&table)? {
                if !seen.insert(id) {
                    return Err(upstream("智邦档案分页出现重复，请核对分页参数"));
                }
                result.push(row);
            }
            if let Some(total) = table.total {
                match result.len().cmp(&total) {
                    std::cmp::Ordering::Equal => return Ok(result),
                    std::cmp::Ordering::Greater => return Err(upstream("智邦档案分页总数不一致")),
                    std::cmp::Ordering::Less => (),
                }
            }
        }
        Err(upstream("智邦档案超过单次同步的分页上限"))
    }

    async fn lookup_contract(
        &self,
        token: &str,
        number: &str,
        customer: &str,
        columns: &ContractColumns,
    ) -> Result<ContractLookup> {
        let table = self
            .list(
                token,
                CONTRACTS,
                &[("htbh", json!(number))],
                CONTRACT_PAGE_SIZE as i64,
            )
            .await?;
        if table.rows.is_empty() {
            return Ok(if table.total == Some(0) {
                ContractLookup::NotFound
            } else {
                ContractLookup::Incomplete
            });
        }
        if [&columns.number, &columns.customer, &columns.id]
            .iter()
            .any(|column| table.columns.iter().filter(|name| *name == *column).count() != 1)
        {
            return Err(upstream("智邦合同列表列缺失或重复，请核对列映射"));
        }
        let mut exact = None;
        for row in &table.rows {
            let row_number = table
                .read(row, &columns.number)
                .and_then(string)
                .filter(|value| !value.trim().is_empty())
                .ok_or_else(|| upstream("智邦合同列表缺少合同编号"))?;
            if row_number.trim() == number && exact.replace(row).is_some() {
                return Ok(ContractLookup::Ambiguous);
            }
        }
        if table.total != Some(table.rows.len()) {
            return Ok(ContractLookup::Incomplete);
        }
        let Some(row) = exact else {
            return Ok(ContractLookup::NotFound);
        };
        let row_customer = table
            .read(row, &columns.customer)
            .and_then(string)
            .filter(|value| !value.trim().is_empty())
            .ok_or_else(|| upstream("智邦合同列表缺少客户名称"))?;
        if row_customer.trim() != customer.trim() {
            return Ok(ContractLookup::CustomerMismatch);
        }
        let id = table
            .read(row, &columns.id)
            .and_then(integer)
            .filter(|id| *id > 0)
            .ok_or_else(|| upstream("智邦合同内部 ID 格式无效"))?;
        Ok(ContractLookup::Found {
            number: number.into(),
            id: id.to_string(),
        })
    }

    /// 商品列表：先按批拉取档案行并解析单位，再并发查询 Bridge 取价镜像
    /// （每批上限 PRICE_LOOKUP_CONCURRENCY），最后按行下标回填组装。
    /// 取价完成顺序不定，但输出顺序与商品行顺序一致；任一取价失败整体报错，
    /// 与串行实现语义相同——上游错误不吞成无价，未命中仍回退档案价。
    async fn products(
        self: Arc<Self>,
        token: &str,
        customer: i64,
        ids: &[i64],
        query: &str,
    ) -> Result<Vec<Product>> {
        /// 行元数据：记录档案表与行下标，取价只需商品 ID 与整数单位键。
        struct ProductRow {
            table: usize,
            row: usize,
            id: i64,
            code: String,
            unit_id: i64,
            units: Vec<ProductUnit>,
        }
        // 档案表按批拉取后保留在本地，组装阶段仍按原逻辑从同一行取字段。
        let mut tables: Vec<Table> = Vec::new();
        let mut rows: Vec<ProductRow> = Vec::new();
        let mut skipped = 0;
        let chunks = if ids.is_empty() {
            vec![&[][..]]
        } else {
            ids.chunks(25).collect()
        };
        for chunk in chunks {
            let ords = chunk
                .iter()
                .map(ToString::to_string)
                .collect::<Vec<_>>()
                .join(",");
            // 没有客户上下文（customer <= 0，例如规则编辑器取销售单位字典）时按
            // 「全量」发送 company，与目录快照同一约定；不要发 "0"，那不是合法客户。
            let company = if customer > 0 {
                customer.to_string()
            } else {
                String::new()
            };
            let filters = [
                ("company", json!(company)),
                ("ords", json!(ords)),
                ("searchKey", json!(query)),
            ];
            let table = self.list(token, PRODUCTS, &filters, 50).await?;
            let table_index = tables.len();
            for (row_index, row) in table.rows.iter().enumerate() {
                let id = integer(self.field(&table, row, "product_id")?)
                    .filter(|i| *i > 0)
                    .ok_or_else(|| upstream("智邦商品 ID 格式无效"))?;
                if (!chunk.is_empty() && !chunk.contains(&id)) || rows.iter().any(|p| p.id == id) {
                    continue;
                }
                // 下单需要商品编码；空编码行与档案下拉共用同一容错语义，跳过该行
                // 而不是让整次查询 502。列缺失仍由 product_code 按配置错误报错。
                let Some(code) = self.product_code(&table, row)? else {
                    skipped += 1;
                    continue;
                };
                // Bridge 取价镜像优先；未命中、方案过期或未接入 Bridge 时回退档案价。
                // unit_id 取整数单位键（unitjb），与取价镜像和销售单位字典同源；
                // 未配置或该行缺失时按 0（不限单位）查询。
                let unit_id = self
                    .fields
                    .contains_key("unit_id")
                    .then(|| table.read(row, &self.fields["unit_id"]))
                    .flatten()
                    .and_then(integer)
                    .unwrap_or(0);
                // 销售单位字典：units 提供单位名、unitPrices 提供按单位档案价；
                // 两者与 unit_id 同源配置，缺失时视为单单位商品（units 为空）。
                let units = self.checked_product_units(&table, row, unit_id)?;
                rows.push(ProductRow {
                    table: table_index,
                    row: row_index,
                    id,
                    code,
                    unit_id,
                    units,
                });
            }
            tables.push(table);
        }
        if skipped > 0 {
            eprintln!(
                "警告：智邦商品查询有 {skipped}/{} 行缺少商品编码，已跳过",
                rows.len() + skipped
            );
        }
        // 并发取价：每批上限 PRICE_LOOKUP_CONCURRENCY，结果按行下标回填。
        // 取价任务只持有商品 ID 与单位键，不借用档案表。
        let mut lookups: Vec<Option<Result<PriceLookup>>> = (0..rows.len()).map(|_| None).collect();
        if customer <= 0 {
            // 没有客户就没有客户专属价方案：直接按档案价，省掉每行一次 Bridge 往返。
            for slot in lookups.iter_mut() {
                *slot = Some(Ok(PriceLookup::Miss(PriceMiss::NoScheme)));
            }
        }
        for (chunk_index, chunk) in rows.chunks(PRICE_LOOKUP_CONCURRENCY).enumerate() {
            let mut tasks: tokio::task::JoinSet<(usize, Result<PriceLookup>)> =
                tokio::task::JoinSet::new();
            if customer <= 0 {
                continue;
            }
            for (offset, item) in chunk.iter().enumerate() {
                let index = chunk_index * PRICE_LOOKUP_CONCURRENCY + offset;
                let catalog = Arc::clone(&self);
                let (id, unit_id) = (item.id, item.unit_id);
                tasks.spawn(
                    async move { (index, catalog.lookup_price(customer, id, unit_id).await) },
                );
            }
            while let Some(joined) = tasks.join_next().await {
                let (index, lookup) =
                    joined.map_err(|error| upstream(&format!("商品取价任务失败：{error}")))?;
                lookups[index] = Some(lookup);
            }
        }
        // 按行序组装：命中方案价记录来源与方案信息；正常应答但未命中时回退
        // 档案价并保留原因（开单页解释为何显示档案价）。接口或传输失败仍向上
        // 传播（不静默回退）。
        let mut products = Vec::with_capacity(rows.len());
        for (index, item) in rows.into_iter().enumerate() {
            let table = &tables[item.table];
            let row = &table.rows[item.row];
            let lookup = lookups[index].take().expect("取价结果已按行回填");
            // price_missing 区分「没有价格」与显式 0 价：缺键/解析失败/负数/超限
            // 都是缺失；合法解析出的 0 交由订单层按业务类型判定（样品/赠送可 0）。
            let (price_cents, price_missing, scheme, price_note) = match lookup? {
                PriceLookup::Hit(quote) => (quote.price_cents, false, Some(quote), None),
                PriceLookup::Miss(reason) => {
                    let raw_price = if self.fields.contains_key("unit_prices") {
                        self.unit_value(table, row, "unit_prices").ok()
                    } else {
                        Some(self.field(table, row, "price")?.clone())
                    };
                    let parsed = raw_price
                        .as_ref()
                        .and_then(hundredths)
                        .filter(|n| (0..=100_000_000).contains(n));
                    let price_missing = parsed.is_none();
                    let price_cents = parsed.unwrap_or(0);
                    let hint = price_cents == 0
                        && item.units.iter().any(|unit| {
                            unit.unit_id != item.unit_id
                                && unit.price_cents.is_some_and(|cents| cents > 0)
                        });
                    (
                        price_cents,
                        price_missing,
                        None,
                        Some(scheme_note(&reason, hint)),
                    )
                }
            };
            products.push(Product {
                id: item.id,
                unit_id: item.unit_id,
                units: item.units,
                price_cents,
                price_missing,
                price_source: if scheme.is_some() {
                    Some("scheme")
                } else {
                    Some("catalog")
                },
                scheme,
                price_note,
                code: item.code,
                name: self.text(table, row, "product_name")?,
                unit: self.product_unit(table, row)?,
                model: self
                    .fields
                    .get("product_model")
                    .and_then(|col| table.read(row, col))
                    .and_then(string)
                    .filter(|value| !value.trim().is_empty()),
                stock: self.optional_text(table, row, "product_stock"),
                auxiliary_unit: self.optional_text(table, row, "product_auxiliary_unit"),
                minimum_quantity: self.quantity_term(table, row, "minimum_quantity")?,
                quantity_multiple: self.quantity_term(table, row, "quantity_multiple")?,
            });
        }
        Ok(products)
    }

    fn product_unit(&self, table: &Table, row: &[Value]) -> Result<String> {
        if let Ok(unit) = self.text(table, row, "unit") {
            return Ok(unit);
        }
        if !self.fields.contains_key("unit_names") {
            return Err(upstream("智邦商品缺少销售单位"));
        }
        string(&self.unit_value(table, row, "unit_names")?)
            .filter(|unit| !unit.trim().is_empty())
            .ok_or_else(|| upstream("智邦销售单位名称为空"))
    }

    fn directory_units(
        &self,
        table: &Table,
        row: &[Value],
        default_unit_id: Option<i64>,
        default_name: &str,
    ) -> std::collections::BTreeMap<i64, String> {
        let names = if self.fields.contains_key("unit_names") {
            let Ok(names) = self.unit_dictionary(table, row, "unit_names") else {
                return Default::default();
            };
            names
        } else {
            serde_json::Map::new()
        };
        let mut units: std::collections::BTreeMap<_, _> = names
            .iter()
            .filter_map(|(key, value)| {
                let id = key.parse::<i64>().ok().filter(|id| *id > 0)?;
                let name = value.as_str()?.trim();
                (!name.is_empty()).then(|| (id, name.to_owned()))
            })
            .collect();
        if let Some(id) = default_unit_id {
            units.entry(id).or_insert_with(|| default_name.to_owned());
        }
        units
    }

    fn checked_product_units(
        &self,
        table: &Table,
        row: &[Value],
        default_unit_id: i64,
    ) -> Result<Vec<ProductUnit>> {
        let units = self.product_units(table, row)?;
        if default_unit_id > 0
            && !units.is_empty()
            && !units.iter().any(|unit| unit.unit_id == default_unit_id)
        {
            return Err(upstream("智邦商品默认单位不在销售单位字典中"));
        }
        Ok(units)
    }

    /// 解析商品销售单位字典：units/{单位ID:名称} + unitPrices/{单位ID:单价}，
    /// 两者以键取并集；名称或价格缺失的单位保留为无价单位。
    fn product_units(&self, table: &Table, row: &[Value]) -> Result<Vec<ProductUnit>> {
        if !self.fields.contains_key("unit_names") {
            return Ok(Vec::new());
        }
        let names = self.unit_dictionary(table, row, "unit_names")?;
        let prices = if self.fields.contains_key("unit_prices") {
            self.unit_dictionary(table, row, "unit_prices")?
        } else {
            serde_json::Map::new()
        };
        let mut ids: Vec<i64> = names
            .keys()
            .chain(prices.keys())
            .filter_map(|key| key.parse::<i64>().ok())
            .collect();
        ids.sort_unstable();
        ids.dedup();
        let mut units = Vec::new();
        for id in ids {
            let name = names
                .get(&id.to_string())
                .and_then(|value| value.as_str())
                .map(str::trim)
                .filter(|value| !value.is_empty())
                .ok_or_else(|| upstream("智邦销售单位名称为空"))?;
            let price_cents = prices
                .get(&id.to_string())
                .and_then(hundredths)
                .filter(|n| (0..=100_000_000).contains(n));
            units.push(ProductUnit {
                unit_id: id,
                name: name.to_owned(),
                price_cents,
            });
        }
        Ok(units)
    }

    /// 读取单位字典列并解析为 JSON 对象；列缺失或键不存在时返回空对象。
    fn unit_dictionary(
        &self,
        table: &Table,
        row: &[Value],
        key: &str,
    ) -> Result<serde_json::Map<String, Value>> {
        let raw = match self.field(table, row, key) {
            Ok(value) => value,
            Err(_) => return Ok(serde_json::Map::new()),
        };
        let values: Value = if let Some(text) = raw.as_str() {
            serde_json::from_str(text).map_err(|_| upstream("智邦销售单位字典格式无效"))?
        } else {
            raw.clone()
        };
        Ok(values.as_object().cloned().unwrap_or_default())
    }

    fn unit_value(&self, table: &Table, row: &[Value], key: &str) -> Result<Value> {
        let unit = integer(self.field(table, row, "unit_id")?)
            .filter(|i| *i > 0)
            .ok_or_else(|| upstream("智邦销售单位 ID 无效"))?;
        let raw = self.field(table, row, key)?;
        let values: Value = if let Some(text) = raw.as_str() {
            serde_json::from_str(text).map_err(|_| upstream("智邦销售单位字典格式无效"))?
        } else {
            raw.clone()
        };
        values
            .get(unit.to_string())
            .filter(|value| !value.is_null())
            .cloned()
            .ok_or_else(|| upstream("智邦未返回销售单位对应的值"))
    }

    fn quantity_term(&self, table: &Table, row: &[Value], key: &str) -> Result<i64> {
        if !self.fields.contains_key(key) {
            return Ok(1);
        }
        integer(self.field(table, row, key)?)
            .filter(|n| (1..=100_000).contains(n))
            .ok_or_else(|| upstream(&format!("智邦订购数量字段 {key} 格式无效")))
    }

    fn field<'a>(&self, table: &'a Table, row: &'a [Value], key: &str) -> Result<&'a Value> {
        table
            .read(row, &self.fields[key])
            .ok_or_else(|| upstream(&format!("智邦列表未返回所配置的列 {key}")))
    }

    fn text(&self, table: &Table, row: &[Value], key: &str) -> Result<String> {
        string(self.field(table, row, key)?)
            .filter(|s| !s.trim().is_empty())
            .ok_or_else(|| upstream(&format!("智邦列 {key} 缺少文本值")))
    }

    /// 商品编码允许单元格为空（跳过该行），但配置的列必须真实出现在响应里；
    /// 列缺失说明字段映射配错，不能降级成空商品目录。
    fn product_code(&self, table: &Table, row: &[Value]) -> Result<Option<String>> {
        let column = self
            .fields
            .get("product_code")
            .ok_or_else(|| upstream("智邦商品档案缺少 product_code 列映射"))?;
        if !table.columns.iter().any(|name| name == column) {
            return Err(upstream("智邦列表未返回所配置的列 product_code"));
        }
        Ok(table
            .read(row, column)
            .and_then(string)
            .map(|value| value.trim().to_owned())
            .filter(|value| !value.is_empty()))
    }

    fn optional_text(&self, table: &Table, row: &[Value], key: &str) -> Option<String> {
        self.fields
            .get(key)
            .and_then(|column| table.read(row, column))
            .and_then(string)
            .map(|value| value.trim().to_owned())
            .filter(|value| !value.is_empty())
    }
}

struct Table {
    columns: Vec<String>,
    rows: Vec<Vec<Value>>,
    total: Option<usize>,
}

impl Table {
    fn parse(doc: &Value) -> Result<Self> {
        let table = [doc, &doc["body"], &doc["data"]]
            .into_iter()
            .find_map(|envelope| envelope.get("source")?.get("table"))
            .ok_or_else(|| upstream("智邦响应没有文档声明的 source.table"))?;
        let columns = table["cols"]
            .as_array()
            .ok_or_else(|| upstream("智邦响应缺少表格列"))?
            .iter()
            .map(|c| {
                c["id"]
                    .as_str()
                    .map(str::to_owned)
                    .ok_or_else(|| upstream("智邦响应列缺少 ID"))
            })
            .collect::<Result<Vec<_>>>()?;
        let rows = table["rows"]
            .as_array()
            .ok_or_else(|| upstream("智邦响应缺少表格行"))?
            .iter()
            .map(|r| {
                r.as_array()
                    .cloned()
                    .ok_or_else(|| upstream("智邦响应行格式不匹配"))
            })
            .collect::<Result<Vec<_>>>()?;
        let page = &table["page"];
        let total = integer(&page["recordcount"])
            .or_else(|| integer(&page["total"]))
            .and_then(|n| usize::try_from(n).ok());
        Ok(Self {
            columns,
            rows,
            total,
        })
    }

    fn read<'a>(&self, row: &'a [Value], column: &str) -> Option<&'a Value> {
        let value = row.get(self.columns.iter().position(|name| name == column)?)?;
        Some(
            value
                .get("value")
                .or_else(|| value.get("val"))
                .unwrap_or(value),
        )
    }
}

fn string(value: &Value) -> Option<String> {
    value
        .as_str()
        .map(str::to_owned)
        .or_else(|| value.as_number().map(ToString::to_string))
}

pub(super) fn integer(value: &Value) -> Option<i64> {
    value.as_i64().or_else(|| value.as_str()?.parse().ok())
}

pub(super) fn whole_quantity(value: &Value) -> Option<i64> {
    integer(value).or_else(|| scaled_decimal(value, 0))
}

pub(super) fn hundredths(value: &Value) -> Option<i64> {
    scaled_decimal(value, 2)
}

fn scaled_decimal(value: &Value, digits: usize) -> Option<i64> {
    let text = string(value)?;
    let (whole, fraction) = text.split_once('.').unwrap_or((&text, ""));
    let fraction = fraction.trim_end_matches('0');
    if whole.is_empty()
        || !whole.bytes().all(|c| c.is_ascii_digit())
        || fraction.len() > digits
        || !fraction.bytes().all(|c| c.is_ascii_digit())
    {
        return None;
    }
    let whole: i64 = whole.parse().ok()?;
    let remainder = if fraction.is_empty() {
        0
    } else {
        fraction.parse::<i64>().ok()? * 10_i64.pow((digits - fraction.len()) as u32)
    };
    whole
        .checked_mul(10_i64.pow(digits as u32))?
        .checked_add(remainder)
}
