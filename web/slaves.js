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
  dialog,
  toast,
  num,
  mem,
  time,
  ago,
  tag,
  slug,
  textArea,
  confirmAction,
} from './core.js'

let nodes = [],
  feed,
  retry,
  search = '',
  filter = 'all'
dialog.addEventListener('close', () => {
  if (!dialog.open) dialog.querySelector('[data-sensitive]')?.remove()
})
const healthy = (n) => n.online && n.resources.docker
const available = (n) =>
  healthy(n) &&
  !n.busy &&
  !n.draining &&
  n.reserved_cpu < n.resources.cpu &&
  n.reserved_memory_mb + 128 <= n.resources.memory_mb
const filters = {
  all: ['全部', () => true],
  ready: ['可分配', available],
  issues: ['需检查', (n) => !healthy(n)],
  paused: ['暂停分配', (n) => n.draining],
}
function status(n) {
  const [text, style] = n.busy
    ? ['操作中', 'starting']
    : !n.online
      ? [n.last_seen ? '离线' : '等待连接', n.last_seen ? 'error' : '']
      : !n.resources.docker
        ? ['Docker 异常', 'error']
        : n.draining
          ? ['暂停分配', '']
          : ['在线', 'running']
  return `<span class="state ${style}"><i></i>${text}</span>`
}

const region = (n) => (n.ssh ? n.ssh.host : n.resources.hostname || '手动接入')
function reserved(label, used, total, unit) {
  const desc = total ? (unit ? `${used} / ${total} 核` : `${mem(used)} / ${mem(total)}`) : '—'
  return `<div class="node-meter"><span>${label}</span><span>${desc}</span><progress aria-label="${label} 已分配" value="${used}" max="${total || 1}"></progress></div>`
}
function nodeRows(list) {
  if (!list.length)
    return `<div class="no-results">${icon('search', 24)}<p>没有匹配的节点</p>${btn('slave-reset', '清除筛选')}</div>`
  return `<div class="worklist"><div class="node-row labels"><span>节点 / 主机</span><span>状态</span><span>工作区</span><span>已分配 / 总量</span><span>最近心跳</span><span></span></div>
  ${list
    .map(
      (n) => `<article class="node-row" data-node="${esc(n.name)}">
    <div class="node-name flex"><span class="tile">${icon('server')}</span>
      <div><b>${esc(n.name)}</b><small title="${esc(region(n))}">${esc(region(n))}</small></div></div>
    <div>${status(n)}</div>
    <div class="node-count">${n.workspaces}<span> 个工作区</span></div>
    <div class="node-meters">${reserved('CPU', n.reserved_cpu, n.resources.cpu, true)}${reserved('内存', n.reserved_memory_mb, n.resources.memory_mb)}</div>
    <div class="node-seen" title="${time(n.last_seen)}">${n.last_seen ? ago(n.last_seen) : '—'}</div>
    ${btn('slave-manage', '管理', '', '', n.name)}
  </article>`,
    )
    .join('')}</div>`
}
function draw() {
  const root = $('#slave-rows')
  if (!root) return
  const focus = document.activeElement
  const action = focus?.dataset.action,
    id = focus?.dataset.id
  const online = nodes.filter((n) => n.online).length
  $('#slave-total').textContent = `${online} / ${nodes.length} 在线`
  $('#slave-tools').hidden = !nodes.length
  $('#slave-tabs').innerHTML = Object.entries(filters)
    .map(
      ([key, [label, fn]]) =>
        `<button class="tab ${key === filter ? 'active' : ''}" data-action="slave-filter" data-id="${key}" aria-pressed="${key === filter}">${label}<em>${nodes.filter(fn).length}</em></button>`,
    )
    .join('')
  root.innerHTML = nodes.length
    ? nodeRows(
        nodes.filter(
          (n) =>
            filters[filter][1](n) &&
            [n.name, n.ssh?.host, n.resources.hostname]
              .join(' ')
              .toLowerCase()
              .includes(search.trim().toLowerCase()),
        ),
      )
    : `<section class="panel node-empty">${icon('server-cog', 36)}<h2>连接第一台虚拟机</h2>
    <p>准备一台已安装 Docker 的 Linux 虚拟机。通过 SSH 部署后，节点会主动回连本站并上报资源。</p>
    ${btn('slave-deploy', '通过 SSH 部署', 'plus', 'primary')}</section>`
  if (['slave-manage', 'slave-filter'].includes(action) && !dialog.open) {
    $(`[data-action="${action}"][data-id="${CSS.escape(id)}"]`)?.focus({ preventScroll: true })
  }
}

export async function slavesPage() {
  if (!S.me.admin || S.context.mode !== 'master') return head('当前站点未开放节点管理')
  nodes = await api('slaves')
  return (
    head(
      '计算节点',
      '管理所有组织共用的虚拟机和 Docker 资源。',
      btn('slave-enroll', '手动接入', 'plug') + btn('slave-deploy', 'SSH 部署', 'plus', 'primary'),
    ) +
    `<div class="node-summary">${icon('network', 17)}<b id="slave-total"></b><span id="slave-sync">正在连接</span></div>
    <div id="slave-tools" class="toolbar"><div id="slave-tabs" class="tabs"></div>
    <label class="search">${icon('search', 17)}<input type="search" id="node-search" placeholder="搜索节点名称或主机" aria-label="搜索节点名称或主机" value="${esc(search)}"></label></div>
    <div id="slave-rows"></div>`
  )
}

// Refresh only the list, leaving open forms and keyboard focus intact. A
// proxy without WebSocket support can still use the HTTP management API.
export function stopFeed() {
  clearTimeout(retry)
  if (feed) {
    feed.onclose = feed.onmessage = null
    feed.close()
    feed = null
  }
}

export function startFeed() {
  if (!$('#slave-rows')) return
  const label = $('#slave-sync')
  $('#node-search').oninput = (e) => {
    search = e.target.value
    draw()
  }
  draw()
  const open = () => {
    if (!label.isConnected) return
    feed = new WebSocket(
      `${location.protocol === 'https:' ? 'wss' : 'ws'}://${location.host}/api/slaves/watch?org=${encodeURIComponent(S.org)}`,
    )
    feed.onmessage = (ev) => {
      if (!label.isConnected) return
      label.textContent = '实时更新'
      nodes = JSON.parse(ev.data)
      draw()
    }
    feed.onclose = async () => {
      if (!label.isConnected) return
      label.textContent = '定时刷新'
      try {
        const list = await api('slaves')
        if (!label.isConnected) return
        nodes = list
        draw()
      } catch (e) {
        if (e.status === 403) {
          location.hash = 'workspaces'
          return
        }
        label.textContent = '更新中断，正在重试'
      }
      if (label.isConnected) retry = setTimeout(open, 5000)
    }
  }
  open()
}

function details(n) {
  const r = n.resources
  const items = {
    主机名: r.hostname || '—',
    Docker: !n.online ? '未知' : r.docker ? '可用' : '不可用',
    'CPU 架构': r.arch || '—',
    '1 分钟平均负载': n.last_seen ? r.load_1m.toFixed(2) : '—',
    '可用内存 / 总量': r.memory_mb ? `${mem(r.available_mb)} / ${mem(r.memory_mb)}` : '—',
    '根分区可用 / 总量': r.disk_mb ? `${mem(r.disk_free_mb)} / ${mem(r.disk_mb)}` : '—',
    工作区: n.workspaces + ' 个',
    最近心跳: time(n.last_seen),
    'SSH 地址': n.ssh ? `${n.ssh.user}@${n.ssh.host} · ${n.ssh.port}` : '手动接入',
  }
  modal(
    n.name,
    `<div class="flex">${status(n)}${n.draining ? tag('已暂停新分配', 'amber') : ''}</div>
    <div class="node-info grid2">${Object.entries(items)
      .map(([label, v]) => `<div><small>${label}</small>${esc(v)}</div>`)
      .join('')}</div>
    ${n.ssh ? `<div><small>SSH 主机指纹</small><code class="wrap">${esc(n.ssh.host_key_sha256)}</code></div>` : ''}
    <div class="buttons">${btn('slave-drain', n.draining ? '恢复分配' : '暂停分配', n.draining ? 'play' : 'pause', '', n.name)}
    ${n.ssh ? btn('slave-deploy', '重新部署', 'refresh-cw', '', n.name) : btn('slave-rotate', '重置凭据', 'key-round', '', n.name)}</div>
    ${
      n.workspaces
        ? '<small>节点仍有工作区。卸载或移除前，请先处理所有组织中的工作区和预构建资源。</small>'
        : `<div class="buttons">${n.ssh ? btn('slave-uninstall', 'SSH 卸载', 'trash-2', 'red', n.name) : ''}${btn('slave-remove', '仅移除登记', '', 'ghost red', n.name)}</div>`
    }`,
    null,
    '',
    { class: 'medium' },
  )
}

const confirmName = (n) =>
  field(
    '输入节点名确认操作',
    'confirm',
    '',
    'text',
    `required autocomplete="off" placeholder="${esc(n.name)}"`,
  )
function sshForm(node, remove) {
  const title = remove ? 'SSH 卸载' : node ? '重新部署' : 'SSH 部署'
  const target = node
    ? `<div class="summary">${icon('server')}<div><b>${esc(node.name)}</b><small>${esc(node.ssh.user)}@${esc(node.ssh.host)} · ${node.ssh.port}</small></div></div>`
    : field('节点名称', 'name', '', 'text', slug + ' placeholder="例如 build-east"') +
      `<div class="grid2">${field('虚拟机 IP 或主机名', 'host', '', 'text', 'required placeholder="10.0.0.8"')}${num('SSH 端口', 'port', 22, 1, 65535)}</div>` +
      field(
        'SSH 用户',
        'user',
        '',
        'text',
        'required autocomplete="off"',
        '需要 root 或可免密执行 sudo 的用户。',
      ) +
      field(
        'SSH 主机指纹',
        'host_key_sha256',
        '',
        'text',
        'required autocomplete="off" placeholder="SHA256:…"',
        '请在目标虚拟机上核对指纹，优先使用 Ed25519。',
      ) +
      '<code class="node-command">ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub</code>'
  const f = modal(
    title,
    target +
      select('认证方式', 'auth', { password: 'SSH 密码', key: 'SSH 私钥' }, 'password') +
      '<div id="node-auth"></div><small>凭据只用于本次 SSH 连接。请勿在共享设备上保存。</small>' +
      (remove
        ? '<p>将停止并卸载节点服务，同时撤销登记。Docker 和数据卷会保留。</p>' + confirmName(node)
        : node
          ? '<p>将在原虚拟机上更新服务，现有终端和应用连接会短暂中断。</p>'
          : '<p>需要同架构 Linux、systemd 和可用的 Docker。虚拟机需能访问本站地址。</p>'),
    async (v, form) => {
      const name = node?.name || v.name
      delete v.auth
      delete v.name
      const b = form.querySelector('[type=submit]')
      b.textContent = remove ? '正在卸载…' : '正在部署…'
      try {
        const result = await api(
          'slaves/' + encodeURIComponent(name) + (remove ? '/uninstall' : '/deploy'),
          'POST',
          v,
        )
        toast(remove ? '节点已卸载' : result.online ? '节点已连接' : '已安装，等待节点回连')
      } finally {
        form
          .querySelector('#node-auth')
          ?.querySelectorAll('input, textarea')
          .forEach((el) => (el.value = ''))
        b.textContent = title
      }
    },
    title,
    { class: 'medium', danger: remove },
  )
  const auth = () => {
    f.querySelector('#node-auth').innerHTML =
      f.elements.auth.value === 'key'
        ? textArea('SSH 私钥', 'private_key', '', 'required autocomplete="off" spellcheck="false"') +
          field('私钥口令（可选）', 'passphrase', '', 'password', 'autocomplete="new-password"')
        : field('SSH 密码', 'password', '', 'password', 'required autocomplete="new-password"')
  }
  f.elements.auth.onchange = auth
  auth()
  f.dataset.sensitive = 'true'
}

async function showConfig(cfg) {
  const form = modal(
    '保存节点配置',
    '<p>配置包含访问凭据，仅显示一次。请将文件保存在虚拟机上，权限设为 0600。</p><pre id="copyvalue">' +
      esc(JSON.stringify(cfg, null, 2)) +
      '</pre>' +
      btn('copy', '复制配置', 'copy') +
      '<pre>devport-slave -config ./config.json</pre>',
  )
  form.dataset.sensitive = 'true'
  await S.refresh()
  return false
}

export function slaveAction(action, id) {
  const n = nodes.find((n) => n.name === id)
  switch (action) {
    case 'slave-filter':
      filter = id
      draw()
      break
    case 'slave-reset':
      search = ''
      filter = 'all'
      $('#node-search').value = ''
      draw()
      break
    case 'slave-manage':
      if (n) details(n)
      break
    case 'slave-deploy':
      if (!id || n?.ssh) sshForm(n, false)
      break
    case 'slave-uninstall':
      if (n?.ssh) sshForm(n, true)
      break
    case 'slave-drain':
      if (n)
        confirmAction(
          n.draining ? '恢复分配' : '暂停分配',
          n.draining
            ? `${n.name} 将可以接收新工作区。`
            : `暂停向 ${n.name} 分配新工作区。现有工作区可以继续使用。`,
          () => api('slaves/' + n.name, 'PATCH', { draining: !n.draining }),
          false,
        )
      break
    case 'slave-remove':
      if (n)
        modal(
          '仅移除登记',
          `<p>将撤销 ${esc(n.name)} 的连接凭据。虚拟机上的服务和文件需手动卸载。</p>` + confirmName(n),
          (v) => api('slaves/' + n.name, 'DELETE', v),
          '移除登记',
          { danger: true },
        )
      break
    case 'slave-rotate':
      if (n && !n.ssh)
        modal(
          '重置节点凭据',
          '<p>旧凭据将立即失效，当前连接会断开。请将新配置保存到原虚拟机并重启节点服务。工作区和数据卷会保留。</p>' +
            confirmName(n),
          async (v) => showConfig(await api('slaves/' + n.name + '/rotate', 'POST', v)),
          '重置凭据',
          { danger: true },
        )
      break
    case 'slave-enroll':
      modal(
        '手动接入',
        field('节点名称', 'name', '', 'text', slug) +
          '<p>生成一次性显示的配置文件，适用于自行安装 slave 的虚拟机。</p>',
        async (v) => {
          const cfg = await api('slaves', 'POST', v)
          return showConfig(cfg)
        },
        '生成配置',
      )
      break
  }
}
