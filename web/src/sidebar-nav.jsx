import { Icon } from './ui.jsx'
import { sidebarToggleLabel } from './sidebar-state.js'

// 站内悬浮标签：与收起态导航的 .nav-label 同一套样式，右侧浮出、不参与布局。
export function RailTip({ text }) {
  return <span className="rail-tip" aria-hidden="true">{text}</span>
}

function HelpIcon() {
  return <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor"
    strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M12 5C9 3 5 3 3 4v15c3-1 6-1 9 1m0-15c3-2 7-2 9-1v15c-3-1-6-1-9 1V5Z" />
  </svg>
}

// 主导航：按分组渲染，收起后只剩图标与分隔线，用 title / aria-label 和悬浮标签保留名称。
export function WorkspaceNav({ groups = [], page, labels = {}, collapsed = false, onNavigate }) {
  return <nav className="workspace-nav" aria-label="主导航">
    {groups.map(group => <div className="nav-group" role="group" aria-label={group.title} key={group.title}>
      <p className="nav-group-title" aria-hidden="true">{group.title}</p>
      {group.items.map(([key, label, icon]) => {
        const text = labels[key] ?? label
        return <button type="button" aria-current={key === page ? 'page' : undefined}
          key={key} title={collapsed ? text : undefined} aria-label={collapsed ? text : undefined}
          onClick={() => onNavigate(key)}>{icon === 'help' ? <HelpIcon /> : <Icon name={icon} />}<span className="nav-label">{text}</span></button>
      })}
    </div>)}
  </nav>
}

export function SidebarToggle({ collapsed, onToggle }) {
  const label = sidebarToggleLabel(collapsed)
  return <button type="button" className="icon-button nav-toggle sidebar-toggle"
    aria-controls="workspace-nav-panel" aria-expanded={!collapsed}
    aria-label={label} title={label} onClick={onToggle}><Icon name="menu" /><RailTip text={label} /></button>
}

// 侧栏顶部品牌区：给了 onToggle 就做成收起/展开按钮（logo 也可点），否则保持普通展示。
export function Brand({ onToggle, collapsed = false }) {
  const content = <><span className="logo" aria-hidden="true">原</span><strong>原点销售开单</strong></>
  if (!onToggle) return <div className="brand">{content}</div>
  const label = sidebarToggleLabel(collapsed)
  return <button type="button" className="brand brand-toggle"
    aria-controls="workspace-nav-panel" aria-expanded={!collapsed}
    aria-label={label} title={label} onClick={onToggle}>{content}<RailTip text={label} /></button>
}
