import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { write } from './contracts.mjs'
import { dumpDb } from './normalize.mjs'

async function fulfillment(client) {
  const { order } = await write(client, 'live', client.input(0, 3))
  const path = `/api/orders/${order.id}/fulfillment`
  const updates = JSON.parse(readFileSync(new URL('fulfillment.json', import.meta.url), 'utf8').replaceAll('$ord', order.zhibang_id))
  const at = offset => new Date(client.start - offset * 1000).toISOString()
  const submit = (step, data, status, actor = 'local') => client.post(step, actor, path, data, status)
  for (const update of updates) {
    const name = update.section
    const data = { update, contract_number: order.zhibang_number, contract_id: order.zhibang_id, observed_at: at(30), source: '模拟导出' }
    await submit(name, data, 204)
    const saved = client.checkpoint(name).fulfillment_snapshots
    await submit(name + '-replay', data, 204)
    await submit(name + '-denied', data, 403, 'customer')
    await submit(name + '-old', { ...data, observed_at: at(60) }, 409)
    await submit(name + '-conflict', { ...data, source: '不同来源' }, 409)
    await submit(name + '-wrong', { ...data, contract_number: 'WRONG', observed_at: at(20) }, 409)
    assert.deepEqual(dumpDb(client.stack.db).fulfillment_snapshots, saved)
  }
  const internal = await client.get('internal', 'local', path)
  const customer = await client.get('customer', 'customer', path)
  const saved = client.checkpoint('both').fulfillment_snapshots
  assert.equal(saved.length, 2)
  for (const [section, quantity] of [['production', 2500], ['shipment', 1750]]) {
    const row = saved.find(item => item.section === section)
    assert.equal(row.order_id, order.id)
    assert.equal(row.verified_at, Math.floor(Date.parse(at(30)) / 1000))
    assert.deepEqual(row.entries, internal[section].entries)
    assert.equal(row.entries[0].lines[0].contract_id, order.zhibang_id)
    for (const result of [internal, customer]) {
      assert.equal(result[section].status, 'available')
      assert.deepEqual(result[section].entries.flatMap(item => item.lines.map(line => line.quantity_millis)), [quantity])
    }
    assert.doesNotMatch(JSON.stringify(customer[section]), /"(id|number|title|contract_ids?|issue|last_attempt_at|preplan_numbers|approval_status)"/)
  }
  await client.post('deny-refresh', 'customer', path + '/refresh-shipment', {}, 403)
  client.evidence.fulfillment = saved.map(row => [row.section, row.entries[0].number, row.entries[0].lines[0].quantity_millis])
}

async function cold(client) {
  const { stack } = client
  const path = '/v1/fields/sysIcusIInheritIdIidI4102/options'
  const read = async (base, status) => {
    const response = await fetch(base + path, { headers: { Authorization: 'Bearer mock-bridge-token' }, signal: stack.signal, redirect: 'error' })
    assert.equal(response.status, status)
    return response.json()
  }
  const warm = await read(stack.bridge, 200)
  const empty = await stack.bridgeServer('cold', true)
  const damaged = result => {
    assert.equal(result.error.code, 'upstream_error')
    assert.match(result.error.message, /PageInitParams/)
  }
  try {
    assert.equal((await stack.hook('add-page-broken', true)).broken, true)
    const first = await read(empty, 502)
    damaged(first)
    assert.deepEqual((await read(stack.bridge, 200)).options, warm.options)
    client.evidence.dependency = { status: 502, code: first.error.code, message: first.error.message, warm: 200 }
    const start = stack.events.length
    const result = await client.get('degraded', 'staff', '/api/business-type-options')
    const call = stack.events.slice(start).find(event => event.layer === 'sales' && event.path.startsWith(path))
    assert.equal(call.status, 502)
    damaged(call.response)
    assert.equal(result.degraded, true)
    assert.deepEqual(result.options.map(item => item.value), ['正常', '赠送'])
    client.evidence.sales = { bridge: call.status, degraded: result.degraded, options: result.options }
  } finally { assert.equal((await stack.hook('add-page-broken', false)).broken, false) }
  const restored = await client.get('restored', 'staff', '/api/business-type-options?refresh=1')
  assert.ok(restored.options.some(option => option.value === '促销'))
}

async function reports(client) {
  const orders = []
  for (const [index, quantity] of [10, 20].entries()) {
    orders.push(await write(client, 'sale-' + index, client.input(index, quantity, { customer_id: index + 1 })))
  }
  const paths = ['orders', 'orders?state=approved', 'orders?customer_id=1', 'orders?page=999999&per_page=20', 'gifts', 'reports/gifts', 'rebates']
  for (const actor of ['admin', 'customer']) {
    for (const path of paths) {
      const result = await client.get(actor + '-' + path, actor, '/api/' + path, actor === 'customer' && !path.startsWith('orders') ? 403 : 200)
      if (actor === 'admin' && path.endsWith('gifts')) {
        assert.equal(result.length, 2)
        for (const [index, gift] of result.entries()) {
          const { order } = orders.find(item => item.order.id === gift.order_id)
          assert.deepEqual([gift.number, gift.customer_id, gift.date], [order.number, order.customer_id, order.created_at])
          client.http[actor + '-' + path].body[index].date = order.created_at.slice(0, 10)
        }
      }
      if (path === 'orders') {
        const expected = actor === 'admin' ? orders.toReversed() : orders.slice(0, 1)
        assert.deepEqual(result.map(item => [item.order.customer_id, item.order.id, item.order.number]), expected.map(item => [item.order.customer_id, item.order.id, item.order.number]))
      }
    }
  }
  await client.get('denied', 'customer', '/api/orders/export', 403)
  const sheets = { orders: ['销售订单'], gifts: ['赠送明细'], 'reports/gifts': ['赠送明细'], rebates: ['客户返利汇总', '返利明细'], 'month-end': ['客户返利汇总', '返利明细', '赠送数量汇总', '赠送明细'] }
  for (const [path, names] of Object.entries(sheets)) {
    const step = 'export-' + path
    const { book } = await client.request(step, 'admin', 'GET', `/api/${path}/export`)
    assert.deepEqual(book.sheets.map(sheet => sheet.name), names)
    for (const [index, sheet] of book.sheets.entries()) {
      const { cells, name } = sheet
      const seen = new Set()
      for (const row of [4, 5]) {
        const cell = column => cells[column + row][1]
        const customer = cell(name === '赠送数量汇总' ? 'C' : 'B')
        const { order, snapshot } = orders.find(item => item.snapshot.customer_name === customer)
        seen.add(order.id)
        const gift = snapshot.lines.find(line => line.gift)
        if (name === '销售订单') {
          assert.deepEqual([cell('A'), cell('I'), cell('G')], [order.number, order.zhibang_number, String(order.total_cents / 100)])
          assert.equal(cell('E'), order.created_at.slice(0, 19).replace('T', ' '))
          client.http[step].body.sheets[index].cells['E' + row][1] = order.created_at.slice(0, 10)
        } else if (name === '客户返利汇总') {
          assert.deepEqual([cell('C'), cell('D'), cell('E')], [String(snapshot.rebate_cents / 100), '1', String(snapshot.rebate_cents / 100)])
        } else if (name === '赠送数量汇总') {
          assert.deepEqual([cell('B'), cell('D'), cell('G')], [String(order.customer_id), gift.code, String(gift.quantity)])
        } else {
          assert.deepEqual([cell('C'), cell('D')], [order.number, order.zhibang_number])
          if (name === '赠送明细') assert.deepEqual([cell('F'), cell('H')], [gift.code, String(gift.quantity)])
          else assert.equal(cell('E'), String(snapshot.rebate_cents / 100))
        }
      }
      assert.equal(seen.size, 2)
      assert.ok(!cells.A6)
    }
    client.evidence[step] = names
  }
}

export const flows = {
  'gap-fulfillment-import': { fn: fulfillment },
  'gap-cold-bridge': { role: 'staff', coldSales: true, fn: cold },
  'reports-exports': { fn: reports },
}
