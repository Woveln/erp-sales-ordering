import React from 'react'
import { renderToString } from 'react-dom/server'
import { PriceSchemes, buildSchemeQuery } from './src/price-schemes.jsx'
import { PersonnelPage } from './src/personnel.jsx'
import { PolicyImport } from './src/policy-import.jsx'
import { ZhibangSettings, connectionTestText } from './src/zhibang-settings.jsx'

const identity = { role: 'admin', staff: true, customer_id: null }
const api = async () => ({})
const okResource = value => () => ({ value, error: null, refresh: () => {} })
const failedResource = () => ({ value: null, error: '智邦返回 HTTP 错误', refresh: () => {} })
const schemePage = rows => ({ rows, total: rows.length, page: 1, page_size: 50, refreshed_at: '2026-12-03T22:00:00Z' })

const sampleRow = {
  row_key: '1:0:1', scheme_id: 1, scheme_title: '年度协议', customer_id: 1,
  customer_name: '禾川商贸（模拟）', customer_code: 'C001', product_id: 1,
  product_name: '模拟商品1', product_code: 'P001', product_model: 'M1',
  unit_id: 7, unit_name: '盒', price: '12345.67', price_cents: 1234567,
  order_index: 0, ladder_price: null, effect_from: '2026-01-01', effect_to: '2026-12-31',
  refreshed_at: '2026-12-03T22:00:00Z',
}
const failedRow = { ...sampleRow, row_key: '1:1:2', product_name: '模拟商品2', price: 'abc', price_cents: null, parse_error: '价格「abc」不是有效的十进制数，无法换算为分' }

export function renderPriceSchemesData() {
  return renderToString(<PriceSchemes identity={identity} api={api} useResource={okResource(schemePage([sampleRow, failedRow]))} />)
}

export function renderPriceSchemesEmpty() {
  return renderToString(<PriceSchemes identity={identity} api={api} useResource={okResource(schemePage([]))} />)
}

export function renderPriceSchemesError() {
  return renderToString(<PriceSchemes identity={identity} api={api} useResource={failedResource} />)
}

export function renderPriceSchemesDemo() {
  return renderToString(<PriceSchemes identity={identity} api={api} useResource={okResource({ demo: true, rows: [], total: 0, page: 1, page_size: 50, refreshed_at: null })} />)
}

export function renderPriceSchemesStaff() {
  return renderToString(<PriceSchemes identity={{ role: 'staff', staff: true }} api={api} useResource={okResource(schemePage([sampleRow]))} />)
}

export { buildSchemeQuery }

export function renderPersonnel() {
  return renderToString(<PersonnelPage identity={identity} api={api} useResource={okResource([])} />)
}

export function renderPolicyImport() {
  return renderToString(<PolicyImport kind="product" api={api} onImported={() => {}} showNotice={true} />)
}

export function renderZhibangSettings() {
  return renderToString(<ZhibangSettings api={api} useResource={okResource({ environment: {}, overrides: {} })} />)
}

// 连接测试结果文案在 SSR 中不会出现（初始为 null），单独导出供冒烟断言三种结果。
export function zhibangTestText(testResult) {
  return connectionTestText(testResult)
}
