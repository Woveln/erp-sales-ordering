import { giftSplitTotal, splitPayload } from './rebate-gift-rules.jsx'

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
