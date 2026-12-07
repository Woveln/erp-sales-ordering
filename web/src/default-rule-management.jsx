import { useEffect, useRef, useState } from 'react'
import { CatalogSelect } from './catalog-select.jsx'
import { PolicyImport } from './policy-import.jsx'
import { unitIdValue, unitNameOf } from './rule-units.js'
import { UnitSelect, useUnitNames } from './rule-units.jsx'

const windowDefaults = { enabled: true, starts_on: '', ends_on: '' }
const newTier = {
  buy_quantity: '', buy_unit_id: '', gift_product_id: '', gift_unit_id: '',
  gift_quantity: '', label: '', repeat: false, max_uses: '',
}
const emptyCategory = { category: '', rate: '0', ...windowDefaults }
const emptyProduct = { product_id: '', tiers: [newTier], ...windowDefaults }
const dateRange = row => (row.starts_on || '不限起日') + ' 至 ' + (row.ends_on || '不限截止日')

export function WindowFields({ value, change }) {
  return <div className="report-fields">
    <label className="check-field"><input type="checkbox" checked={value.enabled}
      onChange={e => change('enabled', e.target.checked)} />启用规则</label>
    <label>生效日<input type="date" value={value.starts_on} max={value.ends_on || undefined}
      onChange={e => change('starts_on', e.target.value)} /></label>
    <label>截止日（含）<input type="date" value={value.ends_on} min={value.starts_on || undefined}
      onChange={e => change('ends_on', e.target.value)} /></label>
  </div>
}

function numberField(label, value, onChange, max, optional = false) {
  return <label>{label}<input type="number" min="1" max={max} step="1" required={!optional}
    value={value} onChange={e => onChange(e.target.value)} /></label>
}

export function DefaultRuleManagement({ mode, useResource, api }) {
  const category = mode === 'category'
  const initial = category ? emptyCategory : emptyProduct
  const data = useResource('/admin/default-rules')
  const [form, setForm] = useState(initial)
  const [search, setSearch] = useState('')
  const [busy, setBusy] = useState(false)
  const [result, setResult] = useState(null)
  const [dialogOpen, setDialogOpen] = useState(false)
  const [editingProductId, setEditingProductId] = useState(null)
  const dialog = useRef(null)
  useEffect(() => {
    const element = dialog.current
    if (!element) return
    if (dialogOpen && !element.open) element.showModal()
    if (!dialogOpen && element.open) element.close()
  }, [dialogOpen])
  const change = (key, value) => setForm(previous => ({...previous, [key]:value}))
  const unitNames = useUnitNames(api, [
    form.product_id, ...(form.tiers ?? []).map(tier => tier.gift_product_id),
  ])
  const unitsOf = id => unitNames[id] ?? []
  const changeTier = (index, key, value) => setForm(previous => ({
    ...previous, tiers: previous.tiers.map((tier,i) => i === index ? {...tier,[key]:value} : tier),
  }))
  // 换赠品商品后赠品单位字典随之变化，必须重新选择。
  const changeGift = (index, choice) => setForm(previous => ({
    ...previous,
    tiers: previous.tiers.map((tier, i) => i === index
      ? {...tier, gift_product_id: choice?.id ?? '', gift_unit_id: ''}
      : tier),
  }))
  // 换销售商品后购买单位字典随之变化，所有档位的购买单位都要重选。
  const changeProduct = choice => setForm(previous => ({
    ...previous,
    product_id: choice?.id ?? '',
    tiers: previous.tiers.map(tier => ({...tier, buy_unit_id: ''})),
  }))
  const addTier = () => setForm(previous => ({...previous, tiers:[...previous.tiers,newTier]}))
  const removeTier = index => setForm(previous => ({...previous, tiers:previous.tiers.filter((_,i) => i !== index)}))
  const rows = (category ? data.value?.categories : data.value?.products) ?? []
  const visible = rows.filter(row => String(category ? row.category : row.product_id)
    .toLowerCase().includes(search.trim().toLowerCase()))
  function edit(row) {
    setResult(null)
    setForm(category ? {...row,rate:String(row.rate_bps / 100),starts_on:row.starts_on ?? '',ends_on:row.ends_on ?? ''}
      : {...row,product_id:String(row.product_id),starts_on:row.starts_on ?? '',ends_on:row.ends_on ?? '',
        tiers:row.tiers.map(tier => ({...tier,
          buy_unit_id:tier.buy_unit_id ? String(tier.buy_unit_id) : '',
          gift_unit_id:tier.gift_unit_id ? String(tier.gift_unit_id) : '',
          max_uses:tier.max_uses ?? ''}))})
    if (!category) {
      setEditingProductId(row.product_id)
      setDialogOpen(true)
    }
  }
  function createProductRule() {
    setResult(null)
    setForm(emptyProduct)
    setEditingProductId(null)
    setDialogOpen(true)
  }
  async function save(event) {
    event.preventDefault()
    if (category ? !form.category : (!form.product_id || form.tiers.some(tier => !tier.gift_product_id))) {
      setResult({message: category ? '请选择客户类别' : '请选择销售商品与各档赠品', error: true})
      return
    }
    setBusy(true)
    setResult(null)
    const window = {enabled:form.enabled,starts_on:form.starts_on || null,ends_on:form.ends_on || null}
    try {
      if (category) {
        await api('/admin/default-rules/category', {...window,category:form.category,rate_bps:Math.round(Number(form.rate)*100)})
      } else {
        await api('/admin/default-rules/product/' + form.product_id, {...window,tiers:form.tiers.map(tier => ({
          label:tier.label, buy_quantity:Number(tier.buy_quantity), buy_unit_id:unitIdValue(tier.buy_unit_id),
          gift_product_id:Number(tier.gift_product_id), gift_unit_id:unitIdValue(tier.gift_unit_id),
          gift_quantity:Number(tier.gift_quantity),repeat:tier.repeat,max_uses:tier.repeat && tier.max_uses ? Number(tier.max_uses) : null,
        }))})
      }
      setResult({message:'默认规则已保存。'})
      data.refresh()
      if (!category) setDialogOpen(false)
    } catch (err) { setResult({message:err.message,error:true}) }
    finally { setBusy(false) }
  }
  async function removeProduct(row) {
    if (!window.confirm(`删除销售商品 ID ${row.product_id} 的整条默认搭赠规则？`)) return
    setBusy(true)
    setResult(null)
    try {
      await api('/admin/default-rules/product/' + row.product_id, undefined, 'DELETE')
      setResult({message:`已删除销售商品 ID ${row.product_id} 的默认搭赠规则。`})
      data.refresh()
    } catch (err) { setResult({message:err.message,error:true}) }
    finally { setBusy(false) }
  }
  return <div className="column">
    {category ? <section className="card rule-form">
      <div className="card-title"><h2>按客户类别设置默认返利</h2></div>
      <form onSubmit={save}><fieldset disabled={busy}>
        <div className="report-fields">
          <CatalogSelect useResource={useResource} kind="categories" label="智邦客户类别" value={form.category}
            placeholder="输入客户类别检索" onChange={choice => change('category', choice?.id ?? '')} />
          <label>返利比例（%）<input required type="number" min="0" max="100" step="0.01" value={form.rate}
            onChange={e => change('rate', e.target.value)} /></label>
        </div>
        <WindowFields value={form} change={change} />
        <div className="rule-actions"><button className="button primary">{busy ? '保存中…' : '保存默认规则'}</button>
          <button className="button secondary" type="button" onClick={() => {setForm(initial);setResult(null)}}>清空表单</button></div>
      </fieldset>
        {result && <p role="status" className={result.error ? 'error' : 'muted'}>{result.message}</p>}
      </form>
    </section> : <div className="rule-dialog-launch">
      <p className="muted">按销售商品设置搭赠档位，规则达到门槛后会自动加入开单试算。</p>
      <button className="button primary" type="button" onClick={createProductRule}>新增搭赠规则</button>
    </div>}
    <PolicyImport kind={category ? 'category' : 'product'} api={api} onImported={data.refresh} />
    {!category && result && <p role="status" className={'inline-alert ' + (result.error ? 'error' : 'success')}>{result.message}</p>}
    <section className="card">
      <div className="filters"><label>{category ? '筛选客户类别' : '筛选销售商品 ID'}
        <input value={search} onChange={e => setSearch(e.target.value)} /></label></div>
      <div className="table-scroll"><table><thead><tr>
        <th>{category ? '类别标识' : '销售商品 ID'}</th><th>{category ? '默认比例' : '搭赠档位'}</th>
        <th>生效区间</th><th>配置状态</th><th>操作</th>
      </tr></thead><tbody>
        {!visible.length && <tr><td colSpan={5} className="report-empty">{data.error || (data.value ? '暂无匹配规则' : '正在加载…')}</td></tr>}
        {visible.map(row => <tr key={category ? row.category : row.product_id}>
          <td>{category ? row.category : row.product_id}</td>
          <td>{category ? (row.rate_bps/100).toFixed(2) + '%' : row.tiers.length + ' 档'}</td>
          <td>{dateRange(row)}</td><td>{row.enabled ? '已启用' : '已停用'}</td>
          <td className="rule-row-actions"><button className="text-button" type="button" disabled={busy} onClick={() => edit(row)}>编辑</button>
            {!category && <button className="text-button danger-text" type="button" disabled={busy}
              onClick={() => removeProduct(row)}>删除</button>}</td>
        </tr>)}
      </tbody></table></div>
    </section>
    {!category && <dialog ref={dialog} className="rule-dialog" aria-label={editingProductId == null ? '新增搭赠规则' : '编辑搭赠规则'}
      onCancel={event => {event.preventDefault(); if (!busy) setDialogOpen(false)}}
      onClose={() => setDialogOpen(false)} onClick={event => {
        if (event.target === event.currentTarget && !busy) setDialogOpen(false)
      }}>
      <div className="rule-dialog-card">
        <div className="rule-dialog-head"><div><h2>{editingProductId == null ? '新增搭赠规则' : '编辑搭赠规则'}</h2>
          <p className="muted">达到多个档位时只用最高档；循环模式按完整档计算。</p></div>
          <button type="button" className="icon-button" aria-label="关闭" disabled={busy}
            onClick={() => setDialogOpen(false)}>×</button></div>
        <form onSubmit={save}><fieldset disabled={busy}>
          <CatalogSelect useResource={useResource} kind="products" label="销售商品" value={form.product_id}
            disabled={editingProductId != null} onChange={changeProduct} />
          <WindowFields value={form} change={change} />
          <div className="rule-tiers">
            {form.tiers.map((tier,index) => <div className="rule-tier" key={index}>
              <div className="spread"><strong>第 {index + 1} 档</strong>
                <button type="button" className="text-button" disabled={form.tiers.length <= 1}
                  onClick={() => removeTier(index)}>移除档位</button>
              </div>
              <div className="report-fields">
                {numberField('买入门槛',tier.buy_quantity,v=>changeTier(index,'buy_quantity',v),100000)}
                <UnitSelect label="购买单位" units={unitsOf(form.product_id)}
                  value={tier.buy_unit_id} disabled={!form.product_id} placeholder="任意单位"
                  error={tier.buy_unit_id && !unitNameOf(unitsOf(form.product_id), tier.buy_unit_id)
                    ? '该购买单位已不在商品档案中，请重新选择。' : ''}
                  hint="只在该单位的销售行上按数量判断，不做换算。"
                  onChange={value => changeTier(index, 'buy_unit_id', value)} />
                <CatalogSelect useResource={useResource} kind="products" label={`第 ${index + 1} 档赠品`}
                  value={String(tier.gift_product_id ?? '')}
                  onChange={choice => changeGift(index, choice)} />
                <UnitSelect label="赠品单位" units={unitsOf(tier.gift_product_id)}
                  value={tier.gift_unit_id} disabled={!tier.gift_product_id} placeholder="默认单位"
                  error={tier.gift_unit_id && !unitNameOf(unitsOf(tier.gift_product_id), tier.gift_unit_id)
                    ? '该赠品单位已不在商品档案中，请重新选择。' : ''}
                  hint="赠品按该单位生成，不做换算。"
                  onChange={value => changeTier(index, 'gift_unit_id', value)} />
                {numberField('每档赠送数量',tier.gift_quantity,v=>changeTier(index,'gift_quantity',v),100000)}
                <label>规则名称<input required maxLength={120} value={tier.label}
                  onChange={e => changeTier(index,'label',e.target.value)} /></label>
                <label>赠送方式<select value={tier.repeat ? 'repeat' : 'once'}
                  onChange={e => changeTier(index,'repeat',e.target.value === 'repeat')}>
                  <option value="once">仅赠一次</option><option value="repeat">按完整档循环</option>
                </select></label>
                {tier.repeat && numberField('单订单最多触发次数（选填）',tier.max_uses,
                  v=>changeTier(index,'max_uses',v),100000,true)}
              </div>
            </div>)}
          </div>
          <div className="rule-actions"><button className="button secondary" type="button"
            disabled={form.tiers.length === 25} onClick={addTier}>添加数量档位</button></div>
          {result?.error && <p role="alert" className="error">{result.message}</p>}
          <div className="rule-actions"><button className="button primary" type="submit">{busy ? '保存中…' : '保存搭赠规则'}</button>
            <button className="button secondary" type="button" disabled={busy}
              onClick={() => setDialogOpen(false)}>取消</button></div>
        </fieldset></form>
      </div>
    </dialog>}
  </div>
}
