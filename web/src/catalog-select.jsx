import { useId, useState } from 'react'

// 档案冷启动可能触发全量分页重建；这里只给档案下拉设置 30 秒超时，
// 后端重建任务在客户端断开后仍会继续，重试不会从头整拉。
const CATALOG_LOAD_TIMEOUT_MS = 30000

export function CatalogSelect({
  useResource, kind, label, value = '', onChange, disabled = false,
  placeholder = '输入名称或编码检索', exclude = [], required = false,
}) {
  const id = useId()
  const [open, setOpen] = useState(false)
  const [query, setQuery] = useState('')
  const [active, setActive] = useState(-1)
  const [recent, setRecent] = useState(null)
  const params = new URLSearchParams({ kind })
  if (open && query.trim()) params.set('search', query.trim())
  if (value) params.set('selected', value)
  const { value: response, error, refresh } = useResource(
    open || value ? '/catalog?' + params : null, 0, CATALOG_LOAD_TIMEOUT_MS)
  const options = (response ?? []).filter(choice => !exclude.includes(choice.id) &&
    (choice.id !== value || query.trim().toLowerCase().split(/\s+/).every(term =>
      [choice.id, choice.label, choice.detail].some(text => text?.toLowerCase().includes(term)))))
  const selected = response?.find(choice => choice.id === value) ?? (recent?.id === value ? recent : null)
  const visible = disabled ? false : open
  const activeIndex = options.length ? Math.min(active, options.length - 1) : -1
  const labelText = selected?.label ?? (value && response ? `档案不可用（${value}）` : '')

  function close() {
    setOpen(false)
    setQuery('')
    setActive(-1)
  }
  function select(choice) {
    setRecent(choice)
    onChange(choice)
    close()
  }
  function keyDown(event) {
    if (event.nativeEvent.isComposing) return
    switch (event.key) {
      case 'ArrowDown':
      case 'ArrowUp': {
        event.preventDefault()
        setOpen(true)
        if (options.length) {
          const index = event.key === 'ArrowDown'
            ? (activeIndex + 1) % options.length
            : (activeIndex <= 0 ? options.length - 1 : activeIndex - 1)
          setActive(index)
        }
        break
      }
      case 'Enter':
        if (visible) {
          event.preventDefault()
          const choice = options[Math.max(0, activeIndex)]
          if (choice) select(choice)
        }
        break
      case 'Escape':
        if (visible) {
          event.preventDefault()
          close()
        }
        break
    }
  }

  return <div className="catalog-select">
    <label htmlFor={id}><span>{label}{required && <span className="required-mark" aria-hidden="true">*</span>}</span></label>
    <div className="catalog-select-control">
      <input id={id} role="combobox" aria-autocomplete="list" aria-expanded={visible}
        aria-required={required || undefined}
        aria-controls={visible ? id + '-list' : undefined}
        aria-activedescendant={visible && activeIndex >= 0 ? id + '-' + activeIndex : undefined}
        autoComplete="off" maxLength={80} placeholder={placeholder} disabled={disabled}
        value={visible ? query : labelText}
        onFocus={() => setOpen(true)} onClick={() => setOpen(true)} onBlur={close} onKeyDown={keyDown}
        onChange={event => { setOpen(true); setQuery(event.target.value); setActive(-1) }} />
      {value && <button type="button" className="text-button catalog-select-clear"
        aria-label={'清除' + label} disabled={disabled} onMouseDown={event => event.preventDefault()}
        onClick={() => { onChange(null); close() }}>清除</button>}
    </div>
    {visible && <div className="catalog-select-menu">
      <ul id={id + '-list'} role="listbox" aria-label={label}>
        {options.map((choice, index) => <li id={id + '-' + index} key={choice.id}
          ref={index === activeIndex ? node => node?.scrollIntoView({ block: 'nearest' }) : undefined}
          role="option" aria-selected={index === activeIndex} onMouseDown={event => event.preventDefault()}
          onClick={() => select(choice)}>
          <strong>{choice.label}</strong>{choice.detail && <small>{choice.detail}</small>}
        </li>)}
      </ul>
      {!options.length && <p role="status">{error
        ? <>{error} <button type="button" className="text-button" onMouseDown={event => event.preventDefault()}
          onClick={refresh}>重试</button></>
        : response ? '未找到匹配档案' : '正在读取智邦档案…'}</p>}
    </div>}
    {!visible && error && value && <small className="error">{error} <button type="button" className="text-button"
      onMouseDown={event => event.preventDefault()} onClick={refresh}>重试</button></small>}
  </div>
}
