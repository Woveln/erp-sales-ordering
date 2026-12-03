use super::{GATEWAY_SESSION, LiveCatalog, Table, integer, scaled_decimal, string, upstream};
use crate::zhibang_settings;
use crate::{
    Error, Result,
    fulfillment::{FulfillmentLine, Shipment},
};
use chrono::NaiveDate;
use serde::Deserialize;
use serde_json::{Value, json};
use std::time::Duration;

const LIST: &str = "/sysa/mobilephone/storemanage/sent/list.asp";
const LINES: &str = "/sysa/mobilephone/storemanage/sent/moresendlist.asp";

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct Columns {
    id: String,
    number: String,
    actual_date: String,
    line_id: String,
    line_contract_id: String,
    product_code: String,
    product_name: String,
    unit: String,
    quantity: String,
}

pub(super) struct Configuration {
    user: String,
    password: String,
    columns: Columns,
    pub(super) interval: Duration,
}

fn field<'a>(table: &Table, row: &'a [Value], key: &str) -> Result<&'a Value> {
    if table.columns.iter().filter(|column| *column == key).count() == 1
        && let Some(value) = table.read(row, key)
    {
        return Ok(value);
    }
    Err(upstream("智邦发货响应缺少已配置的列或列重复"))
}

fn read_text(table: &Table, row: &[Value], key: &str) -> Result<String> {
    string(field(table, row, key)?)
        .map(|text| text.trim().to_owned())
        .filter(|text| !text.is_empty())
        .ok_or_else(|| upstream("智邦发货响应存在空字段"))
}

fn positive_id(table: &Table, row: &[Value], key: &str) -> Result<i64> {
    integer(field(table, row, key)?)
        .filter(|id| *id > 0)
        .ok_or_else(|| upstream("智邦发货响应的 ID 无效"))
}

fn quantity_millis(value: &Value) -> Option<i64> {
    let normalized;
    let value = if let Some(text) = value.as_str().filter(|text| text.contains(',')) {
        let (whole, fraction) = text.split_once('.').unwrap_or((text, ""));
        let mut groups = whole.split(',');
        let first = groups.next()?;
        if !(1..=3).contains(&first.len())
            || !first.bytes().all(|c| c.is_ascii_digit())
            || groups.any(|part| part.len() != 3 || !part.bytes().all(|c| c.is_ascii_digit()))
            || !fraction.bytes().all(|c| c.is_ascii_digit())
        {
            return None;
        }
        normalized = Value::String(text.replace(',', ""));
        &normalized
    } else {
        value
    };
    scaled_decimal(value, 3).filter(|count| (1..=1_000_000_000_000).contains(count))
}

impl Configuration {
    pub(super) fn configure(
        fields: Option<String>,
        seconds: Option<String>,
    ) -> Result<Option<Self>> {
        let seconds = seconds
            .as_deref()
            .unwrap_or("900")
            .parse::<u64>()
            .ok()
            .filter(|value| (60..=86_400).contains(value))
            .ok_or_else(|| Error::bad("智邦发货同步间隔须为 60 至 86400 秒"))?;
        let Some(raw) = fields else {
            return Ok(None);
        };
        let columns: Columns = serde_json::from_str(&raw)
            .map_err(|_| Error::bad("ZHIBANG_SHIPMENT_FIELDS 缺少有效的列映射"))?;
        // Bridge 模式发货查询走 gateway 身份；直连模式沿用独立发货账号。
        let (user, password) = if zhibang_settings::via_bridge() {
            (String::new(), String::new())
        } else {
            let user = std::env::var("ZHIBANG_SHIPMENT_USER")
                .ok()
                .map(|value| value.trim().to_owned())
                .filter(|value| !value.is_empty())
                .ok_or_else(|| Error::bad("请配置 ZHIBANG_SHIPMENT_USER"))?;
            let password = std::env::var("ZHIBANG_SHIPMENT_PASSWORD")
                .ok()
                .map(|value| value.trim().to_owned())
                .filter(|value| !value.is_empty())
                .ok_or_else(|| Error::bad("请配置 ZHIBANG_SHIPMENT_PASSWORD"))?;
            (user, password)
        };
        for mapping in [
            vec![&columns.id, &columns.number, &columns.actual_date],
            vec![
                &columns.line_id,
                &columns.line_contract_id,
                &columns.product_code,
                &columns.product_name,
                &columns.unit,
                &columns.quantity,
            ],
        ] {
            let mut unique = std::collections::HashSet::new();
            if mapping
                .into_iter()
                .any(|key| key.trim().is_empty() || !unique.insert(key))
            {
                return Err(Error::bad("智邦发货字段映射须非空且同一个表内不可重复"));
            }
        }
        Ok(Some(Self {
            user,
            password,
            columns,
            interval: Duration::from_secs(seconds),
        }))
    }

    pub(super) async fn read(&self, live: &LiveCatalog, contract: &str) -> Result<Vec<Shipment>> {
        // Bridge 模式用 gateway 身份（Bridge 对空 session 代入网关凭据）；
        // 直连模式沿用独立发货账号登录。
        let session = if live.gateway_reads {
            GATEWAY_SESSION
        } else {
            &live.login(&self.user, &self.password).await?
        };
        let c = &self.columns;
        let docs = live
            .list_all(
                session,
                LIST,
                &[("datatype", json!("contract")), ("ord", json!(contract))],
                Some(100),
                |table| {
                    table
                        .rows
                        .iter()
                        .map(|row| {
                            let id = positive_id(table, row, &c.id)?;
                            let number = read_text(table, row, &c.number)?;
                            let raw_date = read_text(table, row, &c.actual_date)?;
                            let date = raw_date
                                .get(..10)
                                .ok_or_else(|| upstream("智邦实发日期无效"))?;
                            let shipped_date = NaiveDate::parse_from_str(date, "%Y-%m-%d")
                                .map_err(|_| upstream("智邦实发日期无效"))?;
                            Ok((id, (id, number, shipped_date)))
                        })
                        .collect()
                },
            )
            .await?;
        let mut shipments = Vec::new();
        for (id, number, shipped_date) in docs {
            let lines = live
                .list_all(
                    session,
                    LINES,
                    &[("ord", json!(id.to_string()))],
                    Some(1000),
                    |table| {
                        table
                            .rows
                            .iter()
                            .map(|row| {
                                let line_id = positive_id(table, row, &c.line_id)?;
                                let contract_id =
                                    positive_id(table, row, &c.line_contract_id)?.to_string();
                                if contract_id != contract {
                                    return Ok((line_id, None));
                                }
                                let quantity_millis =
                                    quantity_millis(field(table, row, &c.quantity)?)
                                        .ok_or_else(|| upstream("智邦实发数量超出精度或范围"))?;
                                Ok((
                                    line_id,
                                    Some(FulfillmentLine {
                                        id: line_id.to_string(),
                                        contract_id: Some(contract_id),
                                        product_code: read_text(table, row, &c.product_code)?,
                                        product_name: read_text(table, row, &c.product_name)?,
                                        unit: read_text(table, row, &c.unit)?,
                                        quantity_millis,
                                        delivery_date: None,
                                    }),
                                ))
                            })
                            .collect()
                    },
                )
                .await?
                .into_iter()
                .flatten()
                .collect::<Vec<_>>();
            if lines.is_empty() {
                return Err(upstream("智邦发货单缺少明确属于该合同的发货行"));
            }
            shipments.push(Shipment {
                id: id.to_string(),
                number,
                shipped_date,
                lines,
            });
        }
        Ok(shipments)
    }
}
