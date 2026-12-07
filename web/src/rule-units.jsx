import { useEffect, useId, useState } from 'react'
import { Field } from './ui.jsx'

// 单位字典：GET /api/products/units?product_id= 返回 { product_id, units, default_unit_id }。
// 单位来自商品档案，与客户无关，也不返回价格；这里只做标签展示。

function positiveId(value) {
  const id = Number(value)
  return Number.isInteger(id) && id > 0 ? id : 0
}

export function useProductUnits(api, productId) {
  const id = positiveId(productId)
  const [state, setState] = useState({ productId: 0, units: [], loading: false, error: '' })
  useEffect(() => {
    if (!id) {
      setState({ productId: 0, units: [], loading: false, error: '' })
      return undefined
    }
    let alive = true
    setState({ productId: id, units: [], loading: true, error: '' })
    api('/products/units?product_id=' + id)
      .then(data => {
        if (!alive) return
        setState({
          productId: id,
          units: Array.isArray(data?.units) ? data.units : [],
          loading: false,
          error: '',
        })
      })
      .catch(error => {
        if (!alive) return
        setState({
          productId: id,
          units: [],
          loading: false,
          error: error?.message || '单位加载失败',
        })
      })
    return () => { alive = false }
  }, [api, id])
  return state
}

// 规则列表用：一次取多个商品的单位字典，返回 { 商品ID: units[] }；失败的商品按空字典处理。
export function useUnitNames(api, productIds) {
  const [names, setNames] = useState({})
  const key = [...new Set((productIds ?? []).map(positiveId).filter(Boolean))]
    .sort((a, b) => a - b).join(',')
  useEffect(() => {
    if (!key) return undefined
    let alive = true
    const ids = key.split(',').map(Number)
    Promise.all(ids.map(id => api('/products/units?product_id=' + id)
      .then(data => [id, Array.isArray(data?.units) ? data.units : []])
      .catch(() => [id, []])))
      .then(pairs => {
        if (!alive) return
        setNames(previous => {
          const next = { ...previous }
          for (const [id, units] of pairs) next[id] = units
          return next
        })
      })
    return () => { alive = false }
  }, [api, key])
  return names
}

export function UnitSelect({
  label, units = [], value = '', onChange, disabled = false,
  loading = false, error = '', placeholder, hint,
}) {
  const id = useId()
  const options = Array.isArray(units) ? units : []
  const text = value === null || value === undefined ? '' : String(value)
  // 字典还在加载时不能把已配置的单位判成「档案中已不存在」，那是照成误报。
  const missing = !loading && text !== '' && !options.some(unit => String(unit.unit_id) === text)
  return <Field label={label} htmlFor={id} hint={error || hint}>
    <select id={id} value={text} disabled={disabled || loading}
      onChange={event => onChange(event.target.value)}>
      <option value="">{placeholder}</option>
      {options.map(unit => <option key={unit.unit_id} value={String(unit.unit_id)}>{unit.name}</option>)}
      {missing && <option value={text}>单位 {text}（档案中已不存在）</option>}
    </select>
    {error && <span className="field-error">{error}</span>}
  </Field>
}
