import { Icon } from './ui.jsx'
import { sidebarToggleLabel } from './sidebar-state.js'

// 主导航与侧栏收起按钮：桌面端收起后只剩 68px 图标栏，用 title / aria-label 和悬浮标签保留名称。
export function WorkspaceNav({ entries, page, labels, collapsed = false, onNavigate }) {
  return <nav className="workspace-nav" aria-label="主导航">
    {entries.map(([key, label, icon]) => {
      const text = labels[key] ?? label
      return <button type="button" aria-current={key === page ? 'page' : undefined}
        key={key} title={collapsed ? text : undefined} aria-label={collapsed ? text : undefined}
        onClick={() => onNavigate(key)}><Icon name={icon} /><span className="nav-label">{text}</span></button>
    })}
  </nav>
}

export function SidebarToggle({ collapsed, onToggle }) {
  return <button type="button" className="icon-button nav-toggle sidebar-toggle"
    aria-controls="workspace-nav-panel" aria-expanded={!collapsed}
    aria-label={sidebarToggleLabel(collapsed)} title={sidebarToggleLabel(collapsed)}
    onClick={onToggle}><Icon name="menu" /></button>
}

// 侧栏顶部品牌区：给了 onToggle 就做成收起/展开按钮（logo 也可点），否则保持普通展示。
export function Brand({ onToggle, collapsed = false }) {
  const content = <><span className="logo" aria-hidden="true">原</span><strong>原点销售开单</strong></>
  if (!onToggle) return <div className="brand">{content}</div>
  const label = sidebarToggleLabel(collapsed)
  return <button type="button" className="brand brand-toggle"
    aria-controls="workspace-nav-panel" aria-expanded={!collapsed}
    aria-label={label} title={label} onClick={onToggle}>{content}</button>
}
