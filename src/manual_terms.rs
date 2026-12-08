use super::{Error, Identity, OrderInput, Result, auth, rules};
use serde::{Deserialize, Serialize};
use std::collections::HashSet;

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
}

#[derive(Clone, Deserialize, Serialize, PartialEq)]
#[serde(deny_unknown_fields)]
pub(super) struct Gift {
    pub(super) product_id: i64,
    pub(super) quantity: i64,
    pub(super) source_product_id: Option<i64>,
    /// 手工搭赠行的业务类型；未传时按搭赠默认「赠送」，允许手工改成其它智邦选项。
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub(super) business_type: Option<String>,
}

impl Terms {
    pub(super) fn validate(
        &self,
        identity: &Identity,
        sale_ids: impl IntoIterator<Item = i64>,
    ) -> Result<()> {
        auth::permitted(identity.can_use_manual_terms())?;
        let sale_ids: HashSet<_> = sale_ids.into_iter().collect();
        let mut repriced = HashSet::new();
        let mut gifted = HashSet::new();
        if self.reason.trim().is_empty()
            || self.reason.chars().count() > 200
            || self.prices.is_empty() && self.gifts.is_empty()
            || self.prices.len() > 100
            || self.gifts.len() > 20
            || self.prices.iter().any(|price| {
                !sale_ids.contains(&price.product_id)
                    || !repriced.insert(price.product_id)
                    || !(1..=100_000_000).contains(&price.price_cents)
            })
            || self.gifts.iter().any(|gift| {
                !rules::valid_id(gift.product_id)
                    || !gifted.insert((gift.product_id, gift.source_product_id))
                    || !(1..=100_000).contains(&gift.quantity)
                    || gift
                        .source_product_id
                        .is_some_and(|id| !sale_ids.contains(&id))
                    || gift.business_type.as_deref().is_some_and(|value| {
                        value.trim().chars().count() > 50 || value.chars().any(char::is_control)
                    })
            })
        {
            return Err(Error::bad("手工调价或搭赠明细无效，请填写原因、商品与数量"));
        }
        Ok(())
    }
}

pub(super) fn validate_order(identity: &Identity, input: &OrderInput) -> Result<()> {
    if let Some(terms) = &input.manual_terms {
        terms.validate(identity, input.items.iter().map(|item| item.product_id))?;
    }
    Ok(())
}
