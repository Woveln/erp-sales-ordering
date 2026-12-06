import { cloneElement, useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react'

/* ------------------------------------------------------------------ *
 * 日期工具：全部按 Asia/Shanghai 的自然日计算，格式 YYYY-MM-DD
 * ------------------------------------------------------------------ */

const DAY_MS = 86400000

function pad2(value) {
  return String(value).padStart(2, '0')
}

export function todayISO() {
  // sv-SE 输出 YYYY-MM-DD，与后端日期区间契约一致
  return new Intl.DateTimeFormat('sv-SE', {
    timeZone: 'Asia/Shanghai',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).format(new Date())
}

export function shiftIsoDate(value, days) {
  const [year, month, day] = value.split('-').map(Number)
  const date = new Date(Date.UTC(year, month - 1, day) + days * DAY_MS)
  return date.getUTCFullYear() + '-' + pad2(date.getUTCMonth() + 1) + '-' + pad2(date.getUTCDate())
}

function lastDayOfMonth(year, month) {
  return new Date(Date.UTC(year, month, 0)).getUTCDate()
}

export function quickDateRange(kind) {
  const today = todayISO()
  const [year, month] = today.split('-').map(Number)
  if (kind === 'thisMonth') {
    return { from: year + '-' + pad2(month) + '-01', to: year + '-' + pad2(month) + '-' + pad2(lastDayOfMonth(year, month)) }
  }
  if (kind === 'lastMonth') {
    const prevYear = month === 1 ? year - 1 : year
    const prevMonth = month === 1 ? 12 : month - 1
    return {
      from: prevYear + '-' + pad2(prevMonth) + '-01',
      to: prevYear + '-' + pad2(prevMonth) + '-' + pad2(lastDayOfMonth(prevYear, prevMonth)),
    }
  }
  if (kind === 'last7') return { from: shiftIsoDate(today, -6), to: today }
  if (kind === 'last30') return { from: shiftIsoDate(today, -29), to: today }
  return { from: '', to: '' }
}

/* ------------------------------------------------------------------ *
 * 气泡定位：position: fixed，避开表格滚动容器与弹窗的裁剪；
 * 气泡留在 React 树内（不 portal），因此在 <dialog> 顶层也能显示。
 * ------------------------------------------------------------------ */

function useBubble(options) {
  const placement = (options && options.placement) || 'top'
  const align = (options && options.align) || 'center'
  const wrapRef = useRef(null)
  const bubbleRef = useRef(null)
  const [open, setOpen] = useState(false)
  const [pos, setPos] = useState(null)
  const showTimer = useRef(0)
  const hideTimer = useRef(0)

  const place = useCallback(() => {
    const anchor = wrapRef.current
    if (!anchor) return
    const rect = anchor.getBoundingClientRect()
    const bubble = bubbleRef.current
    const width = bubble ? bubble.offsetWidth : 240
    const height = bubble ? bubble.offsetHeight : 44
    const gap = 8
    let left = rect.left + rect.width / 2 - width / 2
    if (align === 'start') left = rect.left
    if (align === 'end') left = rect.right - width
    left = Math.max(8, Math.min(left, window.innerWidth - width - 8))
    let top = placement === 'bottom' ? rect.bottom + gap : rect.top - height - gap
    if (top < 8) top = rect.bottom + gap
    if (top + height > window.innerHeight - 8) top = rect.top - height - gap
    setPos({ top: Math.max(8, top), left: left })
  }, [placement, align])

  const cancelHide = useCallback(() => {
    window.clearTimeout(hideTimer.current)
    hideTimer.current = 0
  }, [])

  const show = useCallback(
    (delay) => {
      cancelHide()
      window.clearTimeout(showTimer.current)
      showTimer.current = window.setTimeout(function () {
        place()
        setOpen(true)
      }, delay || 0)
    },
    [cancelHide, place],
  )

  const hide = useCallback(
    (delay) => {
      window.clearTimeout(showTimer.current)
      cancelHide()
      hideTimer.current = window.setTimeout(function () {
        setOpen(false)
      }, delay === undefined ? 70 : delay)
    },
    [cancelHide],
  )

  const hideNow = useCallback(() => {
    window.clearTimeout(showTimer.current)
    cancelHide()
    setOpen(false)
  }, [cancelHide])

  useEffect(function () {
    return function () {
      window.clearTimeout(showTimer.current)
      window.clearTimeout(hideTimer.current)
    }
  }, [])

  useEffect(
    function () {
      if (!open) return undefined
      const reposition = function () {
        place()
      }
      window.addEventListener('scroll', reposition, true)
      window.addEventListener('resize', reposition)
      const onKeyDown = function (event) {
        if (event.key !== 'Escape') return
        // 先关提示，避免同一个 Esc 把外层 <dialog> 也关掉
        event.preventDefault()
        event.stopPropagation()
        hideNow()
      }
      document.addEventListener('keydown', onKeyDown, true)
      return function () {
        window.removeEventListener('scroll', reposition, true)
        window.removeEventListener('resize', reposition)
        document.removeEventListener('keydown', onKeyDown, true)
      }
    },
    [open, place, hideNow],
  )

  useLayoutEffect(
    function () {
      if (open) place()
    },
    [open, place],
  )

  return { wrapRef: wrapRef, bubbleRef: bubbleRef, open: open, pos: pos, show: show, hide: hide, hideNow: hideNow, place: place, setOpen: setOpen }
}

function withDescription(children, id) {
  const existing = children && children.props ? children.props['aria-describedby'] : undefined
  return existing ? existing + ' ' + id : id
}

/**
 * Tooltip：hover / focus 显示、Esc 关闭、气泡本身可悬停（WCAG 1.4.13）。
 * 触发器自动获得 aria-describedby。
 */
export function Tooltip(props) {
  const id = useId()
  const tip = useBubble({ placement: props.placement || 'top', align: props.align || 'center' })
  const delay = props.delay === undefined ? 120 : props.delay
  const trigger = cloneElement(props.children, { 'aria-describedby': withDescription(props.children, id) })

  return (
    <span
      className="tip"
      ref={tip.wrapRef}
      onMouseEnter={function () {
        tip.show(delay)
      }}
      onMouseLeave={function () {
        tip.hide()
      }}
      onFocus={function () {
        tip.show(0)
      }}
      onBlur={function (event) {
        if (!tip.wrapRef.current || !tip.wrapRef.current.contains(event.relatedTarget)) tip.hide(0)
      }}
    >
      {trigger}
      <span
        ref={tip.bubbleRef}
        id={id}
        role="tooltip"
        className="tip-bubble"
        data-open={tip.open ? 'true' : 'false'}
        style={tip.pos ? { top: tip.pos.top + 'px', left: tip.pos.left + 'px' } : undefined}
        onMouseEnter={function () {
          tip.show(0)
        }}
        onMouseLeave={function () {
          tip.hide()
        }}
      >
        {props.content}
      </span>
    </span>
  )
}

/**
 * InfoTip：带“?”按钮的 toggletip，点击/键盘展开，同时支持悬停。
 */
export function InfoTip(props) {
  const id = useId()
  const tip = useBubble({ placement: props.placement || 'top', align: props.align || 'center' })

  useEffect(
    function () {
      if (!tip.open) return undefined
      const onPointerDown = function (event) {
        if (!tip.wrapRef.current || !tip.wrapRef.current.contains(event.target)) tip.setOpen(false)
      }
      document.addEventListener('pointerdown', onPointerDown)
      return function () {
        document.removeEventListener('pointerdown', onPointerDown)
      }
    },
    [tip.open],
  )

  return (
    <span
      className="tip infotip"
      ref={tip.wrapRef}
      onMouseEnter={function () {
        tip.show(150)
      }}
      onMouseLeave={function () {
        tip.hide()
      }}
      onBlur={function (event) {
        if (!tip.wrapRef.current || !tip.wrapRef.current.contains(event.relatedTarget)) tip.hide(0)
      }}
    >
      <button
        type="button"
        className="infotip-button"
        aria-label={props.label}
        aria-expanded={tip.open}
        aria-controls={id}
        onClick={function () {
          if (tip.open) {
            tip.setOpen(false)
          } else {
            tip.place()
            tip.setOpen(true)
          }
        }}
      >
        ?
      </button>
      <span
        ref={tip.bubbleRef}
        id={id}
        role="tooltip"
        className="tip-bubble"
        data-open={tip.open ? 'true' : 'false'}
        style={tip.pos ? { top: tip.pos.top + 'px', left: tip.pos.left + 'px' } : undefined}
        onMouseEnter={function () {
          tip.show(0)
        }}
        onMouseLeave={function () {
          tip.hide()
        }}
      >
        {props.children}
      </span>
    </span>
  )
}

/* ------------------------------------------------------------------ *
 * 表单字段：可见 label + 控件 + 可选单位/说明
 * ------------------------------------------------------------------ */

export function Field(props) {
  const autoId = useId()
  const labelId = autoId + '-label'
  return (
    <div className={('field ' + (props.className || '')).trim()}>
      <span className="field-label" id={labelId}>
        <label htmlFor={props.htmlFor}>{props.label}</label>
        {props.tip ? (
          <InfoTip label={props.tipLabel || props.label + '说明'}>{props.tip}</InfoTip>
        ) : null}
      </span>
      {props.children}
      {props.unit ? <span className="field-unit">{props.unit}</span> : null}
      {props.hint ? <span className="field-hint">{props.hint}</span> : null}
    </div>
  )
}

function SearchGlyph() {
  return (
    <svg className="search-glyph" viewBox="0 0 20 20" aria-hidden="true" focusable="false">
      <circle cx="8.5" cy="8.5" r="5.25" fill="none" stroke="currentColor" strokeWidth="1.7" />
      <path d="M12.4 12.4 16 16" fill="none" stroke="currentColor" strokeWidth="1.7" strokeLinecap="round" />
    </svg>
  )
}

export function SearchField(props) {
  const autoId = useId()
  const inputId = props.id || autoId
  return (
    <div className={('field search-field ' + (props.className || '')).trim()}>
      <span className="field-label">
        <label htmlFor={inputId}>{props.label || '搜索'}</label>
        {props.tip ? <InfoTip label={props.tipLabel || (props.label || '搜索') + '说明'}>{props.tip}</InfoTip> : null}
      </span>
      <span className="search-control">
        <SearchGlyph />
        <input
          id={inputId}
          type="search"
          value={props.value}
          placeholder={props.placeholder}
          autoComplete="off"
          onChange={function (event) {
            props.onChange(event.target.value)
          }}
        />
      </span>
    </div>
  )
}

/* ------------------------------------------------------------------ *
 * 日期区间：两个 date input + 快捷区间 + 闭区间说明 + 行内错误
 * ------------------------------------------------------------------ */

const QUICK_RANGES = [
  { kind: 'thisMonth', label: '本月' },
  { kind: 'lastMonth', label: '上月' },
  { kind: 'last7', label: '近7天' },
  { kind: 'last30', label: '近30天' },
]

export function DateRange(props) {
  const autoId = useId()
  const base = props.idPrefix || autoId
  const fromId = base + '-from'
  const toId = base + '-to'
  const errorId = base + '-error'
  const from = props.from || ''
  const to = props.to || ''
  const invalid = Boolean(from && to && from > to)

  return (
    <div className={('field date-range ' + (props.className || '')).trim()}>
      <span className="field-label">
        <span className="date-range-title">{props.label || '日期区间'}</span>
        <InfoTip label="日期区间说明">{props.tip || '按开单日期筛选，包含开始与结束当天；留空表示不限制。'}</InfoTip>
      </span>
      <div className="date-range-controls">
        <label className="date-range-part" htmlFor={fromId}>
          <span className="date-range-part-label">开始日期</span>
          <input
            id={fromId}
            type="date"
            value={from}
            max={to || undefined}
            aria-invalid={invalid ? 'true' : undefined}
            aria-describedby={invalid ? errorId : undefined}
            onChange={function (event) {
              props.onChange({ from: event.target.value, to: to })
            }}
          />
        </label>
        <span className="date-range-sep" aria-hidden="true">
          至
        </span>
        <label className="date-range-part" htmlFor={toId}>
          <span className="date-range-part-label">结束日期</span>
          <input
            id={toId}
            type="date"
            value={to}
            min={from || undefined}
            aria-invalid={invalid ? 'true' : undefined}
            aria-describedby={invalid ? errorId : undefined}
            onChange={function (event) {
              props.onChange({ from: from, to: event.target.value })
            }}
          />
        </label>
      </div>
      <p className="date-range-error" id={errorId} aria-live="polite">
        {invalid ? '开始日期不能晚于结束日期' : ''}
      </p>
      <div className="date-range-quick">
        {QUICK_RANGES.map(function (range) {
          return (
            <button
              key={range.kind}
              type="button"
              className="chip-button"
              onClick={function () {
                props.onChange(quickDateRange(range.kind))
              }}
            >
              {range.label}
            </button>
          )
        })}
        <Tooltip content="清空日期区间" align="start">
          <button
            type="button"
            className="chip-button ghost"
            aria-label="清空日期区间"
            onClick={function () {
              props.onChange({ from: '', to: '' })
            }}
          >
            清空
          </button>
        </Tooltip>
        <span className="date-range-hint">{props.hint || '包含起止当天，可留空'}</span>
      </div>
    </div>
  )
}

/* ------------------------------------------------------------------ *
 * 小型展示组件
 * ------------------------------------------------------------------ */

export function Chip(props) {
  return (
    <span className="filter-chip">
      <span className="filter-chip-text">{props.children}</span>
      <button
        type="button"
        className="filter-chip-remove"
        aria-label={props.removeLabel || '移除筛选：' + props.children}
        onClick={props.onRemove}
      >
        <svg viewBox="0 0 12 12" aria-hidden="true" focusable="false">
          <path d="M2.5 2.5 9.5 9.5M9.5 2.5 2.5 9.5" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" />
        </svg>
      </button>
    </span>
  )
}

export function ResultSummary(props) {
  return (
    <p className="result-summary" role="status">
      {props.children}
    </p>
  )
}

export function Icon({ name }) {
  const paths = {
    plus: 'M12 5v14M5 12h14',
    orders: 'M6 4h12v16H6zM9 8h6m-6 4h6m-6 4h4',
    draft: 'M14 3H6v18h12v-6M14 3v5h5M14 3l5 5M9 11h4m-4 4h2m3 2 1-4 4-4 2 2-4 4-3 2Z',
    rules: 'M4 7h16M4 17h16M8 4v6m8 4v6',
    menu: 'M4 6h16M4 12h16M4 18h16',
    user: 'M20 21v-2a4 4 0 0 0-4-4H8a4 4 0 0 0-4 4v2m12-14a4 4 0 1 1-8 0 4 4 0 0 1 8 0Z',
    gift: 'M4 11h16v9H4zM3 7h18v4H3zm9 0v13M12 7c-6 0-6-5-3-5 2 0 3 3 3 5Zm0 0c6 0 6-5 3-5-2 0-3 3-3 5Z',
    chart: 'M4 4v16h16M8 16v-4m5 4V9m5 7V6',
    arrow: 'M6 12h12m-5-5 5 5-5 5',
    search: 'M16 16l4 4M18 11a7 7 0 1 1-14 0 7 7 0 0 1 14 0Z',
    close: 'm6 6 12 12M18 6 6 18',
    boxes: 'm12 3 8 4.5v9L12 21l-8-4.5v-9L12 3ZM4 7.5l8 4.5 8-4.5M12 12v9M8 5.2l8 4.6',
    settings: 'M12 8.2a3.8 3.8 0 1 0 0 7.6 3.8 3.8 0 0 0 0-7.6Zm0-5 1 .2.7 2.2 2 .8 2-1.1.8.7-.5 2.2 1.4 1.6-1.4 1.6.5 2.2-.8.7-2-1.1-2 .8-.7 2.2-1 .2-1-.2-.7-2.2-2-.8-2 1.1-.8-.7.5-2.2-1.4-1.6 1.4-1.6-.5-2.2.8-.7 2 1.1 2-.8.7-2.2Z',
    refresh: 'M20 12a8 8 0 1 1-2.34-5.66M20 4v4h-4',
  }
  return <svg width="19" height="19" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="1.55"
    strokeLinecap="round" strokeLinejoin="round" aria-hidden="true"><path d={paths[name]} /></svg>
}
