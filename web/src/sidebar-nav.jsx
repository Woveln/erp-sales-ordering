import { Icon } from './ui.jsx'
import { sidebarToggleLabel } from './sidebar-state.js'

// 站内悬浮标签：与收起态导航的 .nav-label 同一套样式，右侧浮出、不参与布局。
export function RailTip({ text }) {
  return <span className="rail-tip" aria-hidden="true">{text}</span>
}

export function HelpIcon() {
  return <svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor"
    strokeWidth="1.55" strokeLinecap="round" strokeLinejoin="round" aria-hidden="true">
    <path d="M12 5C9 3 5 3 3 4v15c3-1 6-1 9 1m0-15c3-2 7-2 9-1v15c-3-1-6-1-9 1V5Z" />
  </svg>
}

function NavButton({ item, page, labels, collapsed, onNavigate }) {
  const [key, label, icon] = item
  const text = labels[key] ?? label
  return <button type="button" aria-current={key === page ? 'page' : undefined}
    key={key} title={collapsed ? text : undefined} aria-label={collapsed ? text : undefined}
    onClick={() => onNavigate(key)}>
    {icon === 'help' ? <HelpIcon /> : <Icon name={icon} />}
    <span className="nav-label">{text}</span>
  </button>
}

// 主导航：按平铺顺序渲染业务页面，没有任何分组标题；末尾由调用方单独挂底部手册入口。
export function WorkspaceNav({ items = [], page, labels = {}, collapsed = false, onNavigate }) {
  return <nav className="workspace-nav" aria-label="主导航">
    {items.map(item => <NavButton key={item[0]} item={item} page={page} labels={labels}
      collapsed={collapsed} onNavigate={onNavigate} />)}
  </nav>
}

// 侧栏最底部的「使用手册」轻入口：不是业务页面，展开时图标 + 文字，收起时只留图标但
// 保留可访问名称与悬浮提示；移动端抽屉底部同样可以使用。
export function WorkspaceHelpLink({ page, collapsed = false, onNavigate }) {
  return <nav className="workspace-nav workspace-nav-footer" aria-label="使用手册">
    <NavButton item={['help', '使用手册', 'help']} page={page} labels={{}} collapsed={collapsed}
      onNavigate={onNavigate} />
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
