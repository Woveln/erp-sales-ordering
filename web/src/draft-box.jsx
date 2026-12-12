import { useCallback, useEffect, useRef, useState } from 'react'
import { Icon } from './ui.jsx'
import { Modal } from './rebate-gift-rules.jsx'

// 开单页右上角「草稿箱」的唯一入口。草稿与草稿 API 只属于同时具备 staff 与
// can_open_order 的账号；无此权限时组件不发任何 /order-drafts 请求。
export const canUseDrafts = identity => Boolean(identity?.staff && identity?.can_open_order)

/** 每次从草稿箱恢复都用新的编辑实例 key：同一 draft.id 再次打开也会重建表单与 revision。 */
export function draftEditorKey(draft, instance) {
  return 'draft-' + (draft?.id ?? '') + '-' + Number(instance || 0)
}

export function draftCountText(count) {
  // 读取未成功时（count 为 null）只显示「草稿箱」，不用 0 冒充已知数量。
  return count === null || count === undefined ? '草稿箱' : '草稿箱 (' + count + ')'
}

export function draftBoxSummary({ drafts, error, loading }) {
  if (error) return '草稿读取失败：' + error
  if (loading && !drafts) return '正在读取草稿…'
  if (!drafts) return '草稿箱'
  return '草稿箱中有 ' + drafts.length + ' 份草稿'
}

/**
 * owner 草稿列表的唯一状态：初次进入、开箱、保存、删除、带草稿提交都刷新同一份。
 * 每个请求领一张代次号，晚到的旧响应不能覆盖新结果。
 */
export function useOwnerDrafts(api, enabled) {
  const [state, setState] = useState({ drafts: null, error: '', loading: false })
  const generation = useRef(0)
  const alive = useRef(true)
  useEffect(() => {
    alive.current = true
    return () => { alive.current = false; generation.current += 1 }
  }, [])
  const refresh = useCallback(() => {
    if (!enabled) {
      generation.current += 1
      setState({ drafts: null, error: '', loading: false })
      return
    }
    const ticket = ++generation.current
    setState(previous => ({ ...previous, loading: true, error: '' }))
    api('/order-drafts').then(drafts => {
      if (!alive.current || ticket !== generation.current) return
      setState({ drafts: Array.isArray(drafts) ? drafts : [], error: '', loading: false })
    }).catch(error => {
      if (!alive.current || ticket !== generation.current) return
      // 保留上次已知列表与数量，只补错误说明。
      setState(previous => ({ ...previous, error: error.message, loading: false }))
    })
  }, [api, enabled])
  useEffect(() => { refresh() }, [refresh])
  return {
    drafts: state.drafts, error: state.error, loading: state.loading,
    count: state.error && !state.drafts ? null : state.drafts?.length ?? null,
    refresh,
  }
}

/** 箱内列表：客户、商品数、更新时间、继续编辑、删除（带确认）。独立展示空/加载/失败重试。 */
export function DraftList({ drafts = null, error = '', loading = false, busy = false, actionError = '',
  onRetry = () => {}, onContinue = () => {}, onDelete = () => {} }) {
  if (error && !drafts) {
    return <div className="draft-box-status">
      <p className="inline-alert error" role="alert">{error}</p>
      <button type="button" className="button secondary" onClick={onRetry}>重试</button>
    </div>
  }
  if (!drafts) return <p className="rg-loading" role="status">正在读取草稿…</p>
  if (!drafts.length) return <div className="empty" role="status">
    <span className="empty-icon"><Icon name="draft" /></span>
    <p>草稿箱是空的。保存草稿后会出现在这里。</p>
  </div>
  return <div className="draft-box-list">
    {loading && <p className="muted" role="status">正在刷新草稿…</p>}
    {error && <p className="inline-alert error" role="alert">{error}
      <button type="button" className="text-button" onClick={onRetry}>重试</button></p>}
    {actionError && <p className="inline-alert error" role="alert">{actionError}</p>}
    <div className="table-scroll">
      <table>
        <caption className="visually-hidden">我的草稿</caption>
        <thead><tr><th scope="col">客户</th><th scope="col">商品数</th><th scope="col">更新时间</th>
          <th scope="col">操作</th></tr></thead>
        <tbody>{drafts.map(draft => <tr key={draft.id}>
          <td>{draft.customer_name || '未选客户'}</td>
          <td>{draft.item_count}</td>
          <td>{String(draft.updated_at ?? '').slice(0, 19).replace('T', ' ')}</td>
          <td><div className="actions"><button type="button" className="text-button" disabled={busy}
            onClick={() => onContinue(draft)}>继续编辑</button>
            <button type="button" className="text-button danger-text" disabled={busy}
              onClick={() => onDelete(draft)}>删除</button></div></td>
        </tr>)}</tbody>
      </table>
    </div>
  </div>
}

/** 草稿箱弹窗：浏览与关闭保留当前开单输入，恢复动作由调用方处理。 */
export function DraftBox({ open, count, drafts, error, loading, busy, actionError,
  onRetry, onContinue, onDelete, onClose }) {
  if (!open) return null
  return <Modal title={draftCountText(count)} description="草稿只向保存它的账号显示；打开草稿会替换当前开单内容。"
    busy={busy} onClose={onClose} className="draft-box"
    footer={<button type="button" className="button secondary" onClick={onClose}>关闭草稿箱</button>}>
    <DraftList drafts={drafts} error={error} loading={loading} busy={busy} actionError={actionError}
      onRetry={onRetry} onContinue={onContinue} onDelete={onDelete} />
  </Modal>
}
