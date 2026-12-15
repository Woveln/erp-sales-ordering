import { after, test } from 'node:test'
import assert from 'node:assert/strict'
import { buildPages, stop } from './pages-smoke.helper.mjs'

const [bundle] = await buildPages(['customer-policy-details.render.jsx'])
const { rebate, gift, renderDetails, renderRebates, renderFailedFreight } = await import(bundle)
after(stop)

function activePanel(html) {
  const panels = [...html.matchAll(/<div role="tabpanel"[^>]*data-policy-panel="(\w+)"[^>]*>/g)]
  assert.equal(panels.length, 3)
  const visible = panels.filter(([tag]) => !tag.includes('hidden=""'))
  assert.equal(visible.length, 1)
  return visible[0][1]
}

test('首开优先已有返利、搭赠或运费，只有一个分区可见', () => {
  for (const [baseline, expected] of [
    [{ rebates: [rebate], gift, freight: { 368: { unit_cents: 250, revision: 1, unit_name: '包' } } }, 'rebate'],
    [{ gift, freight: { 368: { unit_cents: 250, revision: 1, unit_name: '包' } } }, 'gift'],
    [{ freight: { 368: { unit_cents: 0, revision: 1, unit_name: '包' } } }, 'freight'],
    [{}, 'rebate'],
  ]) {
    const html = renderDetails({ baseline })
    assert.equal(activePanel(html), expected)
    assert.match(html, new RegExp(`aria-selected="true" aria-controls="[^"]+-panel-${expected}" tabindex="0"`))
    assert.match(html, /本商品各销售单位行共用此编辑区/)
  }
})

test('返利单位展示档案名称，已有坐标锁定且新增规则仍能选不同单位', () => {
  const html = renderRebates()
  const [, saved, staged] = html.split('class="rg-tier"')
  assert.match(saved, /正常返利 · 件/)
  assert.match(saved, /<select[^>]* disabled=""><option value="">全部单位/)
  assert.match(staged, /<select[^>]*><option value="">全部单位<\/option><option value="10" selected="">包<\/option><option value="11">件/)
  assert.match(saved, /有效期与启停/)
  assert.match(saved, /版本 <!-- -->2/)
})

test('保存错误优先打开对应分区，字段标注与错误说明关联', () => {
  const invalidDate = renderDetails({ baseline: { rebates: [rebate] }, errors: { 'draft:saved-103': '截止日不能早于生效日。' } })
  assert.equal(activePanel(invalidDate), 'rebate')
  assert.match(invalidDate, /id="policy-rebate-0-ends_on"[^>]*aria-invalid="true" aria-describedby="policy-rebate-error-0"/)
  const giftError = renderDetails({ baseline: { rebates: [rebate], gift }, errors: { gift: '截止日不能早于生效日。' } })
  assert.equal(activePanel(giftError), 'gift')
  assert.match(giftError, /id="policy-gift-ends_on"[^>]*aria-invalid="true" aria-describedby="policy-gift-error"/)
  assert.match(giftError, /拆分赠品行/)
  assert.match(giftError, /单订单最多触发次数/)
  const freightError = renderDetails({ baseline: { gift, freight: { 368: { unit_cents: 0, revision: 1 } } }, errors: { 'freight:368': '模拟金额错误' } })
  assert.equal(activePanel(freightError), 'freight')
  assert.match(freightError, /id="policy-freight-368"[^>]*aria-invalid="true" aria-describedby="policy-freight-368-error"/)
})

test('未读取运费保持锁定并提供重试，成功读取的零元可回显', () => {
  const failed = renderFailedFreight()
  assert.match(failed, /模拟运费读取失败/)
  assert.match(failed, /重试读取/)
  assert.match(failed, /id="policy-freight-368"[^>]* disabled=""/)
  assert.match(failed, /到「客户商品运费」删除规则或采纳手动录入/)
  const zero = renderDetails({ baseline: { freight: { 368: { unit_cents: 0, revision: 1, unit_name: '包' } } }, sources: { allGift: 'error' }, locked: true })
  assert.equal(activePanel(zero), 'freight')
  assert.match(zero, /¥0\.00\/包/)
  assert.match(zero, /来源读取失败/)
  assert.match(zero, /id="policy-freight-368"[^>]* disabled=""/)
})

test('待删除规则继续显示恢复入口与原版本，未配置搭赠只显示添加入口', () => {
  const deleted = renderDetails({ baseline: { rebates: [rebate], gift }, editDraft(draft) {
    draft.rebates = []
    draft.gift.state = 'deleted'
  } })
  assert.match(deleted, /撤销删除 <!-- -->正常返利 · 单位 11/)
  assert.match(deleted, /1 待删/)
  assert.match(deleted, /待删除/)
  assert.match(deleted, /版本 <!-- -->3/)
  const empty = renderDetails()
  assert.match(empty, /添加搭赠规则/)
  assert.doesNotMatch(empty, /请至少添加一个搭赠档位|请选择赠品商品/)
})
