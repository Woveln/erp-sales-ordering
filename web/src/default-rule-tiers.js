import { giftSplitTotal, splitPayload, splitToForm } from './rebate-gift-rules.jsx'

export function defaultGiftTierPayload(tier) {
  const split = splitPayload(tier.split)
  return {
    label: tier.label,
    buy_quantity: Number(tier.buy_quantity),
    gift_product_id: Number(tier.gift_product_id),
    gift_quantity: giftSplitTotal(tier.split),
    split: split ?? undefined,
    repeat: tier.repeat,
    max_uses: tier.repeat && tier.max_uses ? Number(tier.max_uses) : null,
  }
}

export function defaultGiftTierForm(tier) {
  const giftQuantity = tier?.gift_quantity ?? 1
  const split = Array.isArray(tier?.split) && tier.split.length
    ? splitToForm(tier.split)
    : [{ quantity: String(giftQuantity), business_type: '赠送' }]
  return {
    ...tier,
    gift_quantity: String(giftQuantity),
    gift_product_id: String(tier.gift_product_id),
    split,
    max_uses: tier.max_uses ?? '',
  }
}
