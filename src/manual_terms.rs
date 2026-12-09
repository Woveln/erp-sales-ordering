use super::{Error, Identity, OrderInput, Result, auth, rules};
use serde::{Deserialize, Serialize};
use std::collections::{HashMap, HashSet};

#[derive(Clone, Deserialize, Serialize, PartialEq)]
#[serde(deny_unknown_fields)]
pub(super) struct Terms {
    pub(super) reason: String,
    pub(super) prices: Vec<Price>,
    pub(super) gifts: Vec<Gift>,
}

#[derive(Clone, Deserialize, Serialize, PartialEq)]
#[serde(deny_unknown_fields)]
pub(super) struct Price {
    pub(super) product_id: i64,
    pub(super) price_cents: i64,
    /// 调价对应的明细行；新请求按行唯一定位，旧快照没有该字段时仍按商品兜底。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(super) row_key: Option<String>,
}

#[derive(Clone, Default, Deserialize, Serialize, PartialEq)]
#[serde(deny_unknown_fields)]
pub(super) struct Gift {
    pub(super) product_id: i64,
    pub(super) quantity: i64,
    pub(super) source_product_id: Option<i64>,
    /// 手工搭赠行的业务类型；未传时按搭赠默认「赠送」，允许手工改成其它智邦选项。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(super) business_type: Option<String>,
    /// 以下字段用于「items 转成赠品」后恢复时保留原行口径；普通手工搭赠不传。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(super) unit_id: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(super) freight_unit_cents: Option<i64>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub(super) note: String,
    #[serde(default, skip_serializing_if = "is_zero")]
    pub(super) points: i64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub(super) warehouse: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub(super) storage_location: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub(super) outbound_method: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub(super) auxiliary_quantity: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(super) policy: Option<String>,
}

fn is_zero(value: &i64) -> bool {
    *value == 0
}

fn valid_text(value: &str, limit: usize) -> bool {
    value.chars().count() <= limit && !value.chars().any(char::is_control)
}

impl Terms {
    pub(super) fn validate(&self, identity: &Identity, items: &[super::Item]) -> Result<()> {
        auth::permitted(identity.can_use_manual_terms())?;
        let sale_ids: HashSet<_> = items.iter().map(|item| item.product_id).collect();
        let row_products: HashMap<&str, i64> = items
            .iter()
            .filter_map(|item| {
                let key = item.row_key.as_deref()?.trim();
                (!key.is_empty()).then_some((key, item.product_id))
            })
            .collect();
        let mut repriced_rows = HashSet::new();
        let mut repriced_products = HashSet::new();
        let mut gifted = HashSet::new();
        if self.reason.trim().is_empty()
            || self.reason.chars().count() > 200
            || self.prices.is_empty() && self.gifts.is_empty()
            || self.prices.len() > 100
            || self.gifts.len() > 200
            || self.prices.iter().any(|price| {
                !(0..=100_000_000).contains(&price.price_cents)
                    || match price.row_key.as_deref() {
                        // 新格式按行定位：同一商品的多行可以各自有不同调价。
                        Some(row_key) => {
                            let key = row_key.trim();
                            key.is_empty()
                                || key != row_key
                                || !valid_text(row_key, 100)
                                || row_products.get(key) != Some(&price.product_id)
                                || !repriced_rows.insert(key)
                        }
                        // 旧格式只有商品 ID：仍按商品唯一，继续兼容旧快照。
                        None => {
                            !sale_ids.contains(&price.product_id)
                                || !repriced_products.insert(price.product_id)
                        }
                    }
            })
            || self.gifts.iter().any(|gift| {
                !rules::valid_id(gift.product_id)
                    || !gifted.insert((gift.product_id, gift.source_product_id))
                    || !(1..=100_000).contains(&gift.quantity)
                    || gift
                        .source_product_id
                        .is_some_and(|id| !sale_ids.contains(&id))
                    || gift.unit_id.is_some_and(|id| !rules::valid_id(id))
                    || gift
                        .freight_unit_cents
                        .is_some_and(|cents| !(0..=1_000_000).contains(&cents))
                    || !valid_text(&gift.note, 200)
                    || !(0..=1_000_000_000).contains(&gift.points)
                    || !valid_text(&gift.warehouse, 100)
                    || !valid_text(&gift.storage_location, 100)
                    || !valid_text(&gift.outbound_method, 100)
                    || !(gift.auxiliary_quantity.is_empty()
                        || super::valid_decimal_quantity(&gift.auxiliary_quantity))
                    || gift
                        .policy
                        .as_deref()
                        .is_some_and(|policy| !valid_text(policy, 100))
            })
        {
            return Err(Error::bad("手工调价或搭赠明细无效，请填写原因、商品与数量"));
        }
        Ok(())
    }
}

pub(super) fn validate_order(identity: &Identity, input: &OrderInput) -> Result<()> {
    if let Some(terms) = &input.manual_terms {
        terms.validate(identity, &input.items)?;
    }
    Ok(())
}
