import {
  $,
  root,
  S,
  esc,
  ago,
  time,
  icon,
  api,
  btn,
  logo,
  avatar,
  dialog,
  close,
  modal,
  toast,
  field,
  select,
  can,
  formValues,
  confirmAction,
  tag,
} from './core.js'
import { workspacePage, workspaceAction, filterItems, templatesPage, detailPage } from './workspaces.js'
import { adminPage, adminAction } from './admin.js'
import { logsPage } from './logs.js'
import { slavesPage, slaveAction, startFeed, stopFeed } from './slaves.js'
let generation = 0,
  timer,
  busy = false
async function init() {
  try {
    S.public = await api('public')
    document.title = S.public.brand
    if (!S.public.session) {
      signIn()
      return
    }
    let login
    try {
      login = await api('me')
    } catch (e) {
      if (e.status === 401) {
        signIn()
        return
      }
      throw e
    }
    S.me = login.user
    S.orgs = login.orgs
    if (!S.orgs.some((o) => o.name === S.org)) S.org = S.orgs[0]?.name || ''
    if (!S.org) {
      root.innerHTML = `<div class="splash"><section>${logo()}<h2>尚未分配组织</h2><p>请联系管理员为账号分配组织。</p>${btn('logout', '退出登录', 'log-out')}</section></div>`
      return
    }
    localStorage.dpOrg = S.org
    await refresh()
  } catch (e) {
    root.innerHTML = `<div class="splash"><div>${logo()}<p>${esc(e.message)}</p>${btn('retry', '重新连接', 'refresh-cw')}</div></div>`
  }
}
function signIn() {
  root.innerHTML = `<section class="login">
    <div class="loginpanel">
      ${logo()}
      <form id="login">
        <h1>登录控制台</h1><p>使用团队账号访问你的开发环境</p>
        ${field('用户名或邮箱', 'login', '', 'text', 'autocomplete="username" placeholder="输入用户名或邮箱" autocapitalize="off" required')}
        <div class="pass">${field('密码', 'password', '', 'password', 'autocomplete="current-password" placeholder="输入密码" required')}${btn('reveal', '', 'eye', 'ghost', '', '显示密码')}</div>
        <div class="formerr" role="alert"></div>
        <button class="btn primary wide" type="submit">登录 ${icon('arrow-right')}</button>
        ${S.public.oidc ? `<a class="btn wide" href="/auth/oidc">${icon('key-round')} 使用单点登录</a>` : ''}
        ${S.public.banner ? `<div class="notice">${icon('bell')}${esc(S.public.banner)}</div>` : ''}
      </form>
      <span class="login-foot">${icon('shield-check', 16)} 自托管工作区</span>
    </div>
    <div class="poster">
      <div class="poster-title"><span>DEVELOPMENT</span> / WORKSPACE</div>
      <img src="/stack.svg" alt="" class="rack">
      <div class="poster-bottom"><b>${esc(S.public.brand)}</b><span>${icon('box', 16)} CONTAINER</span></div>
    </div>
  </section>`
  $('#login').onsubmit = async (e) => {
    e.preventDefault()
    const f = e.target,
      b = f.querySelector('[type=submit]')
    b.disabled = true
    try {
      await api('login', 'POST', formValues(f))
      await init()
    } catch (e) {
      $('.formerr').textContent = e.message
    } finally {
      b.disabled = false
    }
  }
}
const titles = {
  workspaces: '工作区',
  templates: '模板',
  members: '成员与用户组',
  roles: '角色权限',
  insights: '使用分析',
  audit: '审计日志',
  policy: '运行策略',
  slaves: '计算节点',
  logs: '系统日志',
  site: '站点设置',
  profile: '个人设置',
}
function nav() {
  const links = [
    ['开发环境'],
    ['workspaces', 'box'],
    ['templates', 'layers'],
    ['组织管理'],
    ['members', 'users', can('member.manage') || S.admin],
    ['roles', 'shield-user', S.admin],
    ['policy', 'sliders-horizontal', can('policy.manage')],
    ['insights', 'chart-column', can('insights.read')],
    ['audit', 'scroll-text', can('audit.read')],
    ['系统'],
    ['slaves', 'server', S.me.admin && S.context.mode === 'master'],
    ['logs', 'activity', S.me.admin && S.context.mode === 'master'],
    ['site', 'settings', S.me.admin],
    ['profile', 'user-round'],
  ]
  const html = []
  for (let x = 0; x < links.length; x++) {
    const [key, ic, ok = true] = links[x]
    if (!ok) continue
    if (!ic) {
      let visible = false
      for (let y = x + 1; y < links.length && links[y][1]; y++) if (links[y][2] !== false) visible = true
      if (visible) html.push(`<div class="navlabel">${key}</div>`)
    } else
      html.push(
        `<a class="navitem ${S.page === key ? 'on' : ''}" href="#${key}">${icon(ic, 19)}${titles[key]}${key === 'workspaces' ? `<span class="count">${S.items.length}</span>` : ''}</a>`,
      )
  }
  const used = S.items
    .filter(
      (w) =>
        w.owner === S.me.name && ['running', 'starting', 'stopping', 'error', 'deleting'].includes(w.status),
    )
    .reduce((n, w) => n + w.template.cost, 0)
  return `<nav>${html.join('')}</nav><div class="budget"><div><span>个人配额</span><span class="mono">${used} / ${S.budget || '∞'}</span></div><progress max="${Math.max(1, used, S.budget)}" value="${used}"></progress><small>按运行中的工作区计费单位统计</small></div>`
}
function shell() {
  const orgs = Object.fromEntries(S.orgs.map((o) => [o.name, o.title]))
  return `<div class="layout">
    <div class="topbar">
      ${btn('mobile', '', 'menu', 'ghost mobile', '', '导航')}
      <a class="homelink" href="#workspaces">${logo()}</a>
      <div class="orgselect">${icon('building-2', 17)}${select('', 'org', orgs, S.org, 'id="orgpicker" aria-label="切换组织"')}${icon('chevron-down', 14)}</div>
      ${S.me.admin ? btn('new-org', '', 'plus', 'ghost neworg', '', '新建组织') : ''}
      <div class="spacer"></div>
      ${btn('notifications', '', 'bell', 'ghost inbox' + (S.unread ? ' unread' : ''), '', S.unread ? '通知，有未读消息' : '通知')}
      ${btn('help', '', 'circle-help', 'ghost', '', '连接帮助')}
      <div class="profilebox">
      <button type="button" data-action="account" aria-label="账号菜单" class="account">${avatar(S.me.name)}<b>${esc(S.me.name)}</b>${icon('chevron-down', 15)}</button>
      <div id="account-menu" class="dropdown" hidden><small>${esc(S.me.email)}</small><a href="#profile">${icon('user-round')}个人设置</a>${btn('logout', '退出登录', 'log-out', 'ghost')}</div>
      </div>
    </div>
    <button aria-label="关闭导航" data-action="mobile" class="shade"></button>
    <aside>${nav()}</aside>
    <section class="content">
      ${S.public.banner ? `<div class="notice">${icon('bell', 17)}${esc(S.public.banner)}</div>` : ''}
      <div id="page"></div>
    </section>
  </div>`
}
async function refresh(silent = false) {
  const ticket = ++generation
  clearTimeout(timer)
  const [page, id] = location.hash.slice(1).split('/')
  S.page = titles[page] ? page : 'workspaces'
  S.id = id
  try {
    const { context: ctx, workspaces: items, unread } = await api('dashboard')
    if (ticket !== generation) return
    const same = S.unread === unread && JSON.stringify([S.context, S.items]) === JSON.stringify([ctx, items])
    Object.assign(S, {
      context: ctx,
      o: ctx.org,
      items,
      unread,
      caps: ctx.permissions,
      budget: ctx.budget,
      admin: ctx.admin,
    })
    if (silent && same) return
    const focus = document.activeElement?.id
    const pos = focus === 'search' ? $('#search').selectionStart : null
    document.title = `${titles[S.page]} · ${S.public.brand}`
    let pageHTML, logs
    if (S.page === 'workspaces') pageHTML = id ? await detailPage(id) : workspacePage()
    else if (S.page === 'templates') pageHTML = templatesPage()
    else if (S.page === 'slaves') pageHTML = await slavesPage()
    else if (S.page === 'logs' && S.me.admin && ctx.mode === 'master') {
      logs = await logsPage()
      pageHTML = logs.html
    } else pageHTML = await adminPage(S.page)
    if (ticket !== generation) return
    stopFeed()
    root.innerHTML = shell()
    $('#page').innerHTML = pageHTML
    logs?.start()
    if (S.page === 'slaves') startFeed()
    if (pos != null && $('#search')) {
      $('#search').focus()
      $('#search').setSelectionRange(pos, pos)
    }
    $('#orgpicker').onchange = (e) => {
      localStorage.dpOrg = e.target.value
      location.hash = 'workspaces'
      location.reload()
    }
  } catch (ex) {
    if (ticket !== generation) return
    if (ex.status === 403 && S.page !== 'workspaces') {
      toast(ex.message, true)
      location.hash = 'workspaces'
      return
    }
    if (!silent) throw ex
    toast('数据刷新失败，将自动重试', true)
  } finally {
    if (ticket === generation && S.page === 'workspaces') {
      const pending = S.items.some((w) => ['starting', 'stopping', 'deleting'].includes(w.status))
      timer = setTimeout(poll, pending ? 800 : 12000)
    }
  }
}
function poll() {
  if (document.hidden || dialog.open || busy || $('#account-menu')?.hidden === false) {
    timer = setTimeout(poll, 1800)
    return
  }
  refresh(true)
}
S.refresh = refresh
S.init = init
const noticeTypes = {
  running: ['circle-check', '工作区已就绪'],
  stopped: ['circle-stop', '工作区已停止'],
  dormant: ['snowflake', '工作区已休眠'],
  deleted: ['trash-2', '工作区及其数据卷已删除'],
  error: ['circle-alert', '构建失败，请查看工作区详情'],
  quota: ['clock', '配额不足，已跳过本次定时启动'],
}
async function notifications(before) {
  const list = await api('notifications' + (before ? '?before=' + encodeURIComponent(before) : ''))
  const rows = list
    .map((n) => {
      const [glyph, label] = noticeTypes[n.kind] || ['bell', '工作区状态已变化']
      const link = S.items.some((w) => w.id === n.workspace)
      return `<div class="inboxrow ${n.read ? '' : 'fresh'} ${esc(n.kind)}">
      ${icon(glyph, 19)}
      <div><b>${esc(n.name)}</b><small>${esc(label)}</small></div>
      <time title="${esc(time(n.at))}">${esc(ago(n.at))}</time>
      ${link ? btn('notice-workspace', '', 'chevron-right', 'ghost', n.workspace, '查看工作区') : ''}
    </div>`
    })
    .join('')
  const controls =
    (before ? btn('notifications', '最新消息', 'arrow-left', 'ghost') : '') +
    (list.length === 50 ? btn('notifications', '更早的消息', 'history', 'ghost', list.at(-1).id) : '') +
    (!before && list.some((n) => !n.read)
      ? btn('read-notices', '全部标为已读', 'check-check', 'ghost', list[0].id)
      : '')
  modal(
    '通知',
    `<div class="inboxbar"><small>保留近 30 天的工作区动态</small>${controls}</div>` +
      (rows || '<div class="inboxempty">暂无通知</div>'),
  )
}
function help() {
  modal(
    '连接工作区',
    `<h3>浏览器</h3><p>进入运行中的工作区，点击「打开应用」或「终端」。应用会在独立站点打开。</p>
    <h3>命令行</h3><pre>export DP_URL=${esc(location.origin)}
export DP_ORG=${esc(S.org)}
devport login ${esc(S.me.name)}
devport list
devport shell &lt;名称&gt;</pre><h3>SSH</h3><pre>ssh -o 'ProxyCommand=devport ssh-stdio %h' &lt;名称&gt;</pre><p>在本机运行命令前，将 devport 加入 PATH。按 <kbd>/</kbd> 快速搜索工作区。</p>`,
  )
}
async function act(a, id, el) {
  switch (a) {
    case 'close':
      close()
      return
    case 'retry':
      location.reload()
      return
    case 'logout':
      await api('logout', 'POST', {})
      location.hash = ''
      location.reload()
      return
    case 'mobile':
      $('.layout').classList.toggle('show-nav')
      return
    case 'help':
      help()
      return
    case 'notifications':
      await notifications(id)
      return
    case 'read-notices':
      await api('notifications/read', 'POST', { through: Number(id) })
      close()
      await refresh()
      return
    case 'notice-workspace':
      close()
      location.hash = 'workspaces/' + id
      return
    case 'account':
      $('#account-menu').toggleAttribute('hidden')
      return
    case 'reveal': {
      const p = $('[name=password]')
      p.type = p.type === 'text' ? 'password' : 'text'
      el.innerHTML = icon(p.type === 'text' ? 'eye-off' : 'eye')
      el.setAttribute('aria-label', p.type === 'text' ? '显示密码' : '隐藏密码')
      return
    }
    case 'refresh':
      await refresh()
      return
    case 'copy':
      await navigator.clipboard.writeText($('#copyvalue').textContent)
      toast('已复制')
      return
  }
  if (a.startsWith('slave-')) return slaveAction(a, id)
  if (await workspaceAction(a, id, el)) return
  await adminAction(a, id, el)
}
document.addEventListener('click', async (e) => {
  if (!e.target.closest('.profilebox')) $('#account-menu')?.setAttribute('hidden', '')
  if (e.target.closest('.navitem')) $('.layout')?.classList.remove('show-nav')
  const el = e.target.closest('[data-action]')
  if (!el || el.disabled) return
  e.preventDefault()
  try {
    busy = true
    el.disabled = true
    await act(el.dataset.action, el.dataset.id || '', el)
  } catch (ex) {
    toast(ex.message, true)
  } finally {
    el.disabled = false
    busy = false
  }
})
document.addEventListener('input', (e) => {
  if (e.target.id === 'search') {
    S.search = e.target.value
    filterItems()
  }
})
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape') {
    $('#account-menu')?.setAttribute('hidden', '')
    $('.layout')?.classList.remove('show-nav')
  }
  if (e.key === '/' && !dialog.open && !e.target.matches('input,textarea,select') && $('#search')) {
    e.preventDefault()
    $('#search').focus()
  }
})
window.addEventListener('hashchange', () => {
  close()
  if (S.me.name) {
    window.scrollTo(0, 0)
    refresh().catch((e) => toast(e.message, true))
  }
})
init()
