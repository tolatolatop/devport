import {
  $,
  S,
  esc,
  icon,
  api,
  btn,
  head,
  field,
  select,
  modal,
  close,
  dialog,
  toast,
  check,
  num,
  can,
  table,
  row,
  mem,
  time,
  ago,
  subhead,
  tag,
  slug,
  kindTitle,
  tile,
  auditRows,
  confirmAction,
  textArea,
  objOptions,
} from './core.js'

const states = {
  running: '运行中',
  starting: '启动中',
  stopping: '停止中',
  stopped: '已停止',
  dormant: '已休眠',
  error: '异常',
  deleting: '删除中',
}
const status = (w) => `<span class="state ${w.status}"><i></i>${states[w.status]}</span>`
const path = (id) => 'workspaces/' + id
const spec = (t) => `${t.cpu} 核 · ${mem(t.memory_mb)} · ${t.cost} 单位`
const regionLabel = (name) => (S.context.mode === 'master' && name === 'auto' ? '自动选择' : name)
const visible = () =>
  Object.values(S.o.templates)
    .filter((t) => !t.disabled)
    .sort((a, b) => Number(b.kind === 'dsh') - Number(a.kind === 'dsh'))
const busy = (w) => ['starting', 'stopping', 'deleting'].includes(w.status)
const control = (w) => ['owner', 'manage'].includes(w.access)
const connect = (w) =>
  ['owner', 'connect'].includes(w.access) &&
  w.status === 'running' &&
  (!(S.o.policy.require_latest || S.o.templates[w.template.name]?.require_latest) ||
    w.latest === w.template.version)
function actions(w, detail = false) {
  const id = w.id
  let buttons = ''
  if (connect(w)) {
    if (w.template.port)
      buttons += btn(
        'open',
        detail && w.template.kind === 'dsh' ? '打开 DeepSeek Harness' : '打开应用',
        'arrow-up-right',
        'primary',
        id,
      )
    if (!S.o.policy.no_shell)
      buttons += btn('term', detail || !w.template.port ? '终端' : '', 'square-terminal', '', id, '打开终端')
  }
  if (control(w) && !busy(w)) {
    if (w.status !== 'running') buttons += btn('start', '启动', 'play', '', id)
    if (detail && (w.status === 'running' || w.status === 'error'))
      buttons += btn('stop', '停止', 'square', '', id)
    if (detail && w.latest > w.template.version && w.status !== 'running')
      buttons += btn('update', '升级并启动', 'arrow-up', '', id)
  }
  if (detail && w.access === 'owner') buttons += btn('ws-edit', '', 'settings-2', '', id, '工作区设置')
  if (!detail) buttons += btn('ws-more', '', 'ellipsis', 'ghost', id, '更多操作')
  return `<div class="buttons">${buttons}</div>`
}
function card(t) {
  return `<article class="template">
    <div class="flex">${tile(t, 'big')}<div><h3>${esc(t.name)}</h3><small>${kindTitle(t)}</small></div><div class="spacer"></div>${tag(t.disabled ? '已停用' : 'v' + t.version)}</div>
    <p>${esc(t.description || t.image)}</p>
    <div class="specs">${icon('cpu', 16)} ${t.cpu} 核 ${icon('memory-stick', 16)} ${mem(t.memory_mb)} ${icon('map-pin', 16)} ${esc(regionLabel(t.region))}</div>
    <footer>${can('template.manage') ? btn('template-edit', '配置', 'settings-2', 'ghost', t.name) + btn('versions', '', 'history', 'ghost', t.name, '版本历史') : ''}<div class="spacer"></div>${can('workspace.create') && !t.disabled ? btn('new-ws', '使用模板', 'plus', '', t.name) : ''}</footer>
  </article>`
}
export function templatesPage() {
  return (
    head(
      '模板',
      '选择镜像、运行资源和网络配置。发布新版本后，已有工作区可以保留数据升级。',
      can('template.manage') ? btn('new-template', '新建模板', 'plus', 'primary') : '',
    ) +
    `<div class="templates">${Object.values(S.o.templates).map(card).join('') || '<p>没有可用模板，请联系管理员。</p>'}</div>`
  )
}
export function workspacePage() {
  const list = S.items,
    n = list.length
  const batch = list.filter(control).length > 1 ? btn('batch', '批量操作', 'list-filter') : ''
  const add =
    can('workspace.create') && visible().length ? btn('new-ws', '新建工作区', 'plus', 'primary') : ''
  if (!n)
    return (
      head('工作区', '', btn('refresh', '', 'refresh-cw', 'ghost', '', '刷新') + batch + add) +
      `<section class="starter">
    <div><h2>${add ? '创建第一个工作区' : '还没有可访问的工作区'}</h2>
    <p>${add ? '选择下方模板开始开发。停止工作区后，项目文件将保留在独立的数据卷中。' : '请联系管理员分配模板或共享工作区。'}</p></div><img src="/stack.svg" alt="">
    </section>${visible().length ? subhead('可用模板') + `<div class="templates">${visible().map(card).join('')}</div>` : ''}`
    )
  let tabs = ''
  for (const [key, title] of Object.entries({
    all: '全部',
    running: '运行中',
    stopped: '已停止',
    favorite: '收藏',
  })) {
    tabs += `<button class="tab ${key === S.filter ? 'active' : ''}" data-action="filter" data-id="${key}">${title}<em>${list.filter((w) => matches(w, key)).length}</em></button>`
  }
  return (
    head('工作区', '', btn('refresh', '', 'refresh-cw', 'ghost', '', '刷新') + batch + add) +
    `<div class="toolbar"><div class="tabs">${tabs}</div><label class="search">${icon('search', 17)}<input type="search" placeholder="搜索名称、所有者或模板" id="search" value="${esc(S.search)}" aria-label="搜索工作区"><kbd>/</kbd></label></div><div id="items">${itemsHTML()}</div>`
  )
}
function matches(w, key) {
  return (
    key === 'all' ||
    w.status === key ||
    (key === 'favorite' && w.favorite) ||
    (key === 'stopped' && w.status === 'dormant')
  )
}
function itemsHTML() {
  const filtered = S.items
    .filter(
      (w) =>
        matches(w, S.filter) &&
        (w.owner + '/' + w.name + ' ' + w.template.name + ' ' + kindTitle(w.template))
          .toLowerCase()
          .includes(S.search.trim().toLowerCase()),
    )
    .sort((a, b) => Number(b.favorite) - Number(a.favorite) || b.created - a.created)
  if (!filtered.length)
    return `<div class="no-results">${icon('search', 24)}<p>没有匹配的工作区</p>${btn('clear', '重置筛选')}</div>`
  return `<div class="worklist"><div class="workrow labels"><span>工作区</span><span>状态</span><span>模板与规格</span><span>最近使用</span><span></span></div>${filtered
    .map(
      (w) => `<article class="workrow">
    <div class="workname">${w.access === 'owner' ? btn('favorite', '', 'star', 'ghost fav ' + (w.favorite ? 'starred' : ''), w.id, w.favorite ? '取消收藏' : '收藏') : ''}${tile(w.template)}
    <a href="#workspaces/${w.id}"><b>${esc(w.name)}</b><small>${esc(w.owner)}${w.owner !== S.me.name ? ' · 共享' : ''}</small></a></div>
    <div>${status(w)}</div>
    <div class="spec-cell"><span>${esc(w.template.name)} <span class="version">v${w.template.version}</span>${w.latest > w.template.version ? tag('可更新', 'amber') : ''}</span><small>${w.template.cpu} 核 · ${mem(w.template.memory_mb)}</small></div>
    <div class="recent" title="${time(w.active)}">${ago(w.active)}</div>
    ${actions(w)}
    </article>`,
    )
    .join('')}</div><div class="listfoot">共 ${filtered.length} 个工作区</div>`
}
export function filterItems() {
  if ($('#items')) $('#items').innerHTML = itemsHTML()
}
export async function detailPage(id) {
  const w = S.items.find((w) => w.id === id)
  if (!w) return head('工作区不存在或已被删除') + '<a href="#workspaces" class="btn">返回工作区</a>'
  const history = await api(path(id) + '/history')
  const git =
    S.context.git &&
    w.owner === S.me.name &&
    w.template.network &&
    !Object.keys(w.shares || {}).length &&
    connect(w) &&
    !S.o.policy.no_shell
  const t = w.template
  const props = {
    所有者: w.owner,
    模板: t.name + ' · v' + t.version,
    运行区域: w.slave || regionLabel(t.region),
    计算资源: spec(t),
    网络: t.network ? 'Docker Bridge' : '仅容器回环',
    ...(t.model_api ? { 模型接口: 'DeepSeek · 工作区所有者单独授权' } : {}),
    镜像: t.image,
    工作目录: '/workspace',
    创建时间: time(w.created),
    下次启动: time(w.next_start),
    定时停止: w.ttl_minutes ? w.ttl_minutes + ' 分钟' : '跟随组织策略',
    共享成员: Object.keys(w.shares || {}).join(', ') || '—',
  }
  return `<a class="back" href="#workspaces">${icon('arrow-left', 16)}所有工作区</a><header class="page-head detailhead"><div class="flex">${tile(t, 'big')}<h1>${esc(w.name)}</h1>${status(w)}</div>${actions(w, true)}</header>
  ${w.error ? `<div class="notice warn">${icon('circle-alert')}${esc(w.error)}</div>` : ''}
  ${w.latest > t.version ? `<div class="notice">${icon('arrow-up')}模板 v${w.latest} 已发布。停止工作区后可以升级。${S.o.policy.require_latest ? '组织要求使用最新版本。' : ''}</div>` : ''}
  <div class="panel properties">${Object.entries(props)
    .map(([k, v]) => `<div><small>${k}</small><b>${esc(v)}</b></div>`)
    .join('')}</div>
  ${connect(w) && !S.o.policy.no_shell && !S.o.policy.browser_only ? `<div class="connectbox">${S.o.policy.no_ports ? '' : btn('port', '打开端口', 'external-link', '', id)}${S.o.policy.no_ssh ? '' : btn('ssh-help', 'SSH 连接', 'terminal', '', id)}</div>` : ''}
  ${git ? btn('git-clone', '克隆仓库', 'git-branch', '', id) : ''}
  ${subhead('构建和变更历史')}${auditRows(history, false)}
  ${control(w) && !busy(w) ? `<div class="end">${btn('delete', '删除工作区', 'trash-2', 'red ghost', id)}</div>` : ''}`
}
function newWorkspace(name) {
  const opts = Object.fromEntries(visible().map((t) => [t.name, `${t.name} · ${kindTitle(t)}`]))
  name = name || Object.keys(opts)[0]
  const f = modal(
    '新建工作区',
    field('工作区名称', 'name', '', 'text', slug + ' placeholder="例如 api-dev"') +
      select('模板', 'template', opts, name) +
      '<div id="tpl-summary"></div><details><summary>启动与停止时间</summary>' +
      schedule({}) +
      '</details>',
    async (v) => {
      const w = await api('workspaces', 'POST', v)
      S.filter = 'all'
      S.search = ''
      close()
      toast(w.status === 'running' ? '已分配预构建工作区' : '正在创建工作区')
      location.hash = 'workspaces/' + w.id
    },
    '创建工作区',
  )
  const update = () => {
    const t = S.o.templates[f.elements.template.value]
    $('#tpl-summary').innerHTML =
      `<div class="summary">${tile(t)}<div><b>${spec(t)}</b><small>${esc(regionLabel(t.region))} · ${t.network ? '允许网络' : '隔离网络'} · v${t.version}</small></div></div>` +
      (S.context.mode === 'master' && t.region === 'auto'
        ? select('计算节点', 'slave', { '': '根据空闲资源自动选择', ...objOptions(S.context.regions.filter((k) => k !== 'auto')) }, '')
        : '')
  }
  f.elements.template.onchange = update
  update()
}
const schedule = (w) =>
  num('启动后自动停止（分钟）', 'ttl_minutes', w.ttl_minutes || 0, 0, 525600, '0 使用组织默认策略') +
  field(
    '自动启动时间',
    'schedule',
    w.schedule || '',
    'text',
    'placeholder="0 9 * * 1-5"',
    `五段式 cron，时区 ${S.o.policy.zone}。留空关闭。`,
  )
function settings(w) {
  const shares = Object.keys(S.o.members).filter((n) => n !== w.owner)
  const sharing = S.o.policy.no_share
    ? ''
    : shares.length
      ? `<h3>共享权限</h3><small>允许连接的成员可以操作工作区内的文件、终端和应用。</small>${shares.map((name) => select(name, 'share_' + name, { '': '无权限', view: '仅查看', connect: '允许连接' }, w.shares?.[name])).join('')}`
      : ''
  modal('工作区设置', schedule(w) + sharing, async (v) => {
    const obj = { ttl_minutes: v.ttl_minutes, schedule: v.schedule }
    if (sharing) {
      obj.shares = {}
      for (const n of shares) if (v['share_' + n]) obj.shares[n] = v['share_' + n]
    }
    await api(path(w.id), 'PATCH', obj)
    toast('已更新工作区设置')
  })
}

async function openApp(id, port = 0) {
  const f = document.createElement('form')
  f.method = 'post'
  f.target = '_blank'
  f.rel = 'noopener'
  const { url, ticket } = await api(path(id) + '/grant', 'POST', { port })
  f.action = url
  const input = document.createElement('input')
  input.type = 'hidden'
  input.name = 'ticket'
  input.value = ticket
  f.append(input)
  document.body.append(f)
  f.submit()
  f.remove()
}
async function terminal(w) {
  if (!$('#termstyle')) {
    const link = document.createElement('link')
    link.id = 'termstyle'
    link.rel = 'stylesheet'
    link.href = '/vendor/xterm.css'
    const ready = new Promise((resolve) => {
      link.onload = link.onerror = resolve
    })
    document.head.appendChild(link)
    await ready
  }
  const [{ Terminal }, { FitAddon }] = await Promise.all([
    import('/vendor/xterm.mjs'),
    import('/vendor/addon-fit.mjs'),
  ])
  modal(w.owner + ' / ' + w.name, `<div id="term"></div>`, null, '', { class: 'terminal' })
  const term = new Terminal({
    cursorBlink: true,
    theme: { background: '#0d172e', foreground: '#edf2ff', cursor: '#7ca8ff', blue: '#80abff' },
    fontSize: 14,
    fontFamily: "'IBM Plex Mono',monospace",
    scrollback: 4000,
  })
  const fit = new FitAddon()
  term.loadAddon(fit)
  term.open($('#term'))
  fit.fit()
  const socket = new WebSocket(
    `${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/${path(w.id)}/terminal?org=${encodeURIComponent(S.org)}`,
  )
  socket.binaryType = 'arraybuffer'
  socket.onopen = () => {
    socket.send(JSON.stringify({ cols: term.cols, rows: term.rows }))
    term.focus()
  }
  socket.onmessage = (e) => term.write(new Uint8Array(e.data))
  socket.onclose = () => term.writeln('\r\n[连接已关闭]')
  const enc = new TextEncoder()
  term.onData((d) => {
    if (socket.readyState === 1) socket.send(enc.encode(d))
  })
  term.onResize((s) => {
    if (socket.readyState === 1) socket.send(JSON.stringify(s))
  })
  const observer = new ResizeObserver(() => fit.fit())
  observer.observe($('#term'))
  dialog.addEventListener(
    'close',
    () => {
      observer.disconnect()
      socket.onclose = null
      socket.close()
      term.dispose()
    },
    { once: true },
  )
}
function templateForm(original, from) {
  const t = from ||
    original || {
      name: '',
      kind: 'shell',
      image: 'alpine:latest',
      cost: 1,
      cpu: 1,
      memory_mb: 512,
      region: S.context.mode === 'master' ? 'auto' : 'local',
      version: 0,
    }
  const regions = Object.fromEntries(S.context.regions.map((k) => [k, regionLabel(k)]))
  if (original && !S.context.regions.includes(original.region)) regions[original.region] = original.region + '（已移除）'
  const groupNames = Object.keys(S.o.groups)
  const groups = groupNames.map((name) => check(name, 'group_' + name, t.groups?.includes(name))).join('')
  const f = modal(
    original ? '发布模板新版本' : '新建模板',
    `
    <div class="grid2">${field('名称', 'name', t.name, 'text', slug + (original ? ' readonly' : ''))}${select('类型', 'kind', { shell: 'Linux 终端', dsh: 'DeepSeek Harness', web: 'Web 应用' }, t.kind, original ? 'disabled' : '')}</div>
    ${field('描述', 'description', t.description, 'text', 'maxlength="200"')}
    ${field('本地镜像', 'image', t.image, 'text', 'required', '仅使用区域节点上已经存在的镜像。')}
    <div id="web-fields">${textArea('启动命令', 'command', t.command)}${num('应用端口', 'port', t.port || 8080, 1, 65535)}</div>
    <div class="grid2">${select('运行区域', 'region', regions, t.region, original ? 'disabled' : '')}${num('预构建数量', 'prebuilds', t.prebuilds || 0, 0, 20)}
    ${num('CPU 核数', 'cpu', t.cpu, 1, 64)}${num('内存（MB）', 'memory_mb', t.memory_mb, 128, 262144)}
    ${num('每个工作区的配额单位', 'cost', t.cost, 1, 10000)}</div>
    <details><summary>模板调度与升级</summary>
      ${num('最长运行时间（分钟）', 'max_minutes', t.max_minutes || 0, 0, 525600, '组织和模板同时设置时采用较短时限。')}
      ${num('空闲停止（分钟）', 'idle_minutes', t.idle_minutes || 0, 0, 525600)}
      ${field('强制定时停止', 'stop_schedule', t.stop_schedule || '', 'text', 'placeholder="0 20 * * 1-5"', '五段式 cron，使用组织时区。留空关闭。')}
      ${check('仅周一至周五允许自动启动', 'weekdays_only', t.weekdays_only)}
      ${check('禁用自动启动', 'no_autostart', t.no_autostart)}
      ${check('要求使用最新版本', 'require_latest', t.require_latest)}
    </details>
    ${check('允许 Docker 桥接网络', 'network', t.network, '关闭时只允许容器回环通信')}
    <div id="dsh-fields">${check('启用 DeepSeek 消息 API', 'model_api', t.model_api, '所有者可临时授权平台发送对话文本给 DeepSeek。容器无需开启桥接网络。')}</div>
    ${check('停用模板', 'disabled', t.disabled, '停用后不能创建或启动工作区')}
    ${groups ? `<h3>允许使用的组</h3><small>不选择时对全部成员开放</small>${groups}` : ''}`,
    async (v) => {
      if (original) {
        v.kind = original.kind
        v.region = original.region
      }
      v.version = original?.version || 0
      if (v.kind !== 'dsh') delete v.model_api
      if (v.kind !== 'web') {
        v.port = v.kind === 'dsh' ? 3080 : 0
        v.command = ''
      }
      v.groups = groupNames.filter((name) => v['group_' + name])
      groupNames.forEach((name) => delete v['group_' + name])
      await api('templates/' + v.name, 'PUT', v)
      toast('模板已发布')
    },
    '发布版本',
    { class: 'medium' },
  )
  function update() {
    const value = f.elements.kind.value
    $('#web-fields').hidden = value !== 'web'
    $('#dsh-fields').hidden = value !== 'dsh'
    if (!original && value === 'dsh') {
      Object.assign(f.elements.image, { value: 'runzhliu/deepseek-harness:0.2.1-rc.2-r1' })
      f.elements.cpu.value = 2
      f.elements.memory_mb.value = 4096
    }
  }
  f.elements.kind.onchange = update
  update()
}
export async function workspaceAction(action, id, el) {
  const w = S.items.find((w) => w.id === id)
  switch (action) {
    case 'batch': {
      const list = S.items.filter((w) => control(w) && !busy(w))
      const form = modal(
        '批量操作',
        select('操作', 'action', { start: '启动', stop: '停止', update: '更新并启动' }, 'start') +
          '<small>一次最多选择 100 个工作区。只列出可以执行该操作的工作区。</small><div id="batch-list"></div>',
        async (v) => {
          const ids = list.filter((w) => v['id_' + w.id]).map((w) => w.id)
          if (!ids.length) throw new Error('至少选择一个工作区')
          await api('workspaces/batch', 'POST', { ids, action: v.action })
          toast('已提交 ' + ids.length + ' 个工作区')
        },
        '执行',
      )
      const update = () => {
        const op = form.elements.namedItem('action').value
        $('#batch-list').innerHTML =
          list
            .filter((w) => (op === 'stop' ? ['running', 'error'].includes(w.status) : w.status !== 'running'))
            .map((w) => check(w.owner + '/' + w.name + ' · ' + states[w.status], 'id_' + w.id))
            .join('') || '<p>没有可选择的工作区</p>'
      }
      form.elements.namedItem('action').onchange = update
      update()
      break
    }
    case 'clear':
      S.search = ''
      S.filter = 'all'
      await S.refresh()
      break
    case 'filter':
      S.filter = id
      document.querySelectorAll('.tab').forEach((b) => b.classList.toggle('active', b.dataset.id === id))
      filterItems()
      break
    case 'favorite':
      await api(path(id), 'PATCH', { favorite: !w.favorite })
      await S.refresh()
      break
    case 'new-ws':
      newWorkspace(id)
      break
    case 'ws-edit':
      settings(w)
      break
    case 'ws-more':
      modal(
        w.name,
        `<div class="stackactions"><a class="btn ghost" href="#workspaces/${id}">${icon('box')}工作区详情</a>
      ${w.access === 'owner' ? btn('ws-edit', '工作区设置', 'settings', 'ghost', id) : ''}
      ${connect(w) && !S.o.policy.no_shell && !S.o.policy.browser_only && !S.o.policy.no_ports ? btn('port', '打开端口', 'external-link', 'ghost', id) : ''}
      ${control(w) && !busy(w) ? (w.status === 'running' || w.status === 'error' ? btn('stop', '停止工作区', 'square', 'ghost', id) : '') + btn('delete', '删除工作区', 'trash-2', 'ghost red', id) : ''}</div>`,
      )
      break
    case 'open':
      await openApp(id)
      break
    case 'term':
      await terminal(w)
      break
    case 'git-clone': {
      const linked = (await api('git')).filter((p) => p.linked)
      if (!linked.length) {
        modal('克隆仓库', '<a class="btn" href="#profile">请先在个人设置连接 Git 服务</a>')
        break
      }
      modal(
        '克隆仓库',
        select('服务', 'provider', Object.fromEntries(linked.map((p) => [p.id, p.host]))) +
          field('仓库路径', 'repo', '', 'text', 'required placeholder="team/project.git"') +
          check(
            '确认信任此工作区和镜像',
            'approve',
            false,
            '克隆时将向容器提供你的 Git 访问令牌。只对可信且未共享的工作区使用。',
          ),
        async (v) => {
          await api(path(id) + '/clone', 'POST', v)
          toast('已克隆到 /workspace')
        },
        '克隆',
      )
      break
    }
    case 'port':
      modal(
        '打开端口',
        num('容器内的 HTTP 服务端口', 'port', 8080, 1, 65535),
        (v) => openApp(id, v.port),
        '打开应用',
      )
      break
    case 'ssh-help':
      modal(
        'SSH 连接',
        `<p>在本地使用 devport login 登录后，运行以下命令。</p><pre id="copyvalue">DP_ORG=${esc(S.org)} ssh -o 'ProxyCommand=devport ssh-stdio ${w.id}' ${esc(w.name)}</pre>${btn('copy', '复制命令', 'copy')}`,
      )
      break
    case 'stop':
      confirmAction(
        '停止工作区',
        '停止容器并断开连接，保留持久卷中的项目文件。',
        () => api(path(id) + '/stop', 'POST', {}),
        false,
      )
      break
    case 'start':
    case 'update':
      await api(path(id) + '/' + action, 'POST', {})
      toast('正在启动')
      await S.refresh()
      break
    case 'delete':
      modal(
        '删除工作区',
        `<p>此操作会永久删除 <b>${esc(w.name)}</b> 的容器和数据卷。请输入名称确认。</p>` +
          field('工作区名称', 'confirm', '', 'text', 'autocomplete="off" required'),
        async (v) => {
          await api(path(id) + '/delete', 'POST', v)
          location.hash = 'workspaces'
          toast('正在删除')
        },
        '永久删除',
        { danger: true },
      )
      break
    case 'new-template':
      templateForm()
      break
    case 'template-edit':
      templateForm(S.o.templates[id])
      break
    case 'versions': {
      const versions = await api('templates/' + id + '/versions')
      modal(
        '模板版本 · ' + id,
        versions
          .map(
            (t) =>
              `<div class="versionitem"><div><b>v${t.version} · ${spec(t)}</b><small class="wrap">${esc(t.image)}</small></div>${t.version !== S.o.templates[id].version ? btn('restore', '以此发布', 'history', '', String(t.version)) : tag('当前版本', 'green')}</div>`,
          )
          .join(''),
      )
      for (const b of dialog.querySelectorAll('[data-action="restore"]'))
        b.onclick = (e) => {
          e.stopPropagation()
          templateForm(
            S.o.templates[id],
            versions.find((t) => t.version === Number(b.dataset.id)),
          )
        }
      break
    }
    default:
      return false
  }
  return true
}
