use super::{
    AppState, ContractHeader, Error, Identity, Line, Result, Snapshot, catalog,
    check_contract_manager, contract_payload, local_time, read_order, visible_order,
};
use axum::{
    Json,
    extract::{Path, State},
    http::StatusCode,
};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};

const EMBEDDED_DEFAULTS_INVALID: &str =
    "内置合同默认配置无效：请检查 zhibang-contract-defaults.json 的必需字段与票种表";

#[derive(Default, Deserialize)]
#[serde(default, deny_unknown_fields)]
struct HeaderFields {
    department: Option<String>,
    salesperson: Option<String>,
    business_type: Option<String>,
    recipient: Option<String>,
    recipient_phone: Option<String>,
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
}

impl Settings {
    pub(super) fn configure(value: Option<String>) -> Result<Option<Self>> {
        let Some(value) = value else {
            return Ok(None);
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
                settings.header_fields.business_type.as_deref(),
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
        {
            return Err(Error::bad("合同写入配置包含无效的计划、类别或字段"));
        }
        Ok(Some(settings))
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
            (
                self.header_fields.business_type.as_ref(),
                &header.business_type,
            ),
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

    pub(super) fn fill_detail_fields(&self, payload: &mut Value, line: &Line) {
        if let (Some(field), Some(value)) = (
            self.detail_fields.auxiliary_unit.as_ref(),
            line.auxiliary_unit.as_deref(),
        ) {
            if !value.trim().is_empty() {
                payload[field] = json!(value.trim());
            }
        }
        if let Some(field) = &self.detail_fields.auxiliary_quantity
            && !line.auxiliary_quantity.is_empty()
        {
            payload[field] = json!(line.auxiliary_quantity.parse::<f64>().unwrap_or_default());
        }
        for (field, value) in [
            (
                self.detail_fields.warehouse.as_ref(),
                line.warehouse.as_str(),
            ),
            (
                self.detail_fields.storage_location.as_ref(),
                line.storage_location.as_str(),
            ),
            (
                self.detail_fields.outbound_method.as_ref(),
                line.outbound_method.as_str(),
            ),
        ] {
            if let Some(field) = field
                && !value.trim().is_empty()
            {
                payload[field] = json!(value.trim());
            }
        }
        if let Some(field) = &self.detail_fields.points {
            payload[field] = json!(line.points);
        }
    }

    pub(super) fn validate_order_mappings(&self, snapshot: &Snapshot) -> Result<()> {
        let header = &snapshot.header;
        super::require_invoice_type(header)?;
        if self.invoice_name(header).is_none() {
            return Err(Error::bad("本单票据类型和税率不在智邦配置中，请重新选择"));
        }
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
                &header.business_type,
                self.header_fields.business_type.as_ref(),
                "业务类型",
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
            self.header_fields.business_type.as_deref(),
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
        if let (Some(sent_lines), Some(saved_lines)) = (sent_lines, saved_lines) {
            if sent_lines.len() != saved_lines.len()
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
                })
            {
                return Err(Error::conflict(
                    "智邦合同辅助明细与开单内容不一致，暂不关联",
                ));
            }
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
                clean_text(&line[unit]).or_else(|| clean_text(&line["Unit"]))?,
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
                clean_text(&line["productUnitName"]).or_else(|| clean_text(&line["Unit"]))?,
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
    let payload = if let Some(saved) = &saved_payload {
        serde_json::from_str(saved)?
    } else {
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
    use super::Settings;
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
                "Order1": "TEST-A", "Unit": "公斤", "Type1": "测试型号",
                "num1": "1.000000000000", "priceAfterTax": "12.000000000000",
                "InvoiceType": "不开票", "taxRate": "0.000000000000",
                "concessions": "0.000000000000", "Jf": "2.00000000"
            }]
        })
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
