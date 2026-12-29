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
  time,
  subhead,
  tag,
  slug,
  confirmAction,
  textArea,
  objOptions,
  roles,
  userCell,
  auditRows,
  formValues,
} from './core.js'
const permissions = {
  'workspace.create': '创建个人工作区',
  'workspace.manage': '管理所有工作区',
  'workspace.connect': '连接所有工作区',
  'template.manage': '发布模板',
  'member.manage': '管理成员',
  'policy.manage': '修改运行策略',
  'audit.read': '查阅审计',
  'insights.read': '查看使用分析',
}
const label = (name) => roles()[name] || name
function memberPage() {
  const members = Object.entries(S.o.members).map(([name, m]) =>
    row(
      userCell(name),
      esc(label(m.role)),
      (m.groups || []).map((g) => tag(g)).join(' ') || '—',
      m.budget || '继承',
      m.synced
        ? tag('OIDC')
        : name === S.me.name
          ? tag('本人', 'blue')
          : btn('member-edit', '编辑', 'pencil', 'ghost', name),
    ),
  )
  const groups = Object.entries(S.o.groups).map(([name, g]) =>
    row(
      g.directory ? `${esc(g.directory)} ${tag('SCIM')}<small>${esc(name)}</small>` : esc(name),
      Object.values(S.o.members).filter((m) => m.groups?.includes(name)).length,
      esc(label(g.role) || '—'),
      '+' + g.bonus,
      S.admin ? btn('group-edit', '编辑', 'pencil', 'ghost', name) : '',
    ),
  )
  return (
    head(
      '成员与用户组',
      '成员权限由角色和用户组共同决定。',
      btn('add-member', '添加已有用户', 'user-plus') +
        (S.me.admin ? btn('user-new', '新建用户', 'plus', 'primary') : ''),
    ) +
    table(['成员', '角色', '用户组', '个人配额', ''], members) +
    subhead('用户组', S.admin ? btn('group-new', '新建组', 'plus') : '') +
    table(['组名', '人数', '附加角色', '额外配额', ''], groups, '暂无用户组')
  )
}
function rolePage() {
  const rows = Object.entries({ ...S.context.roles, ...S.o.roles }).map(([name, perms]) =>
    row(
      esc(label(name)),
      `<div class="tags">${(perms || []).map((p) => tag(permissions[p])).join(' ') || '只读个人资源'}</div>`,
      S.context.roles[name] ? tag('内置') : btn('role-edit', '编辑', 'pencil', 'ghost', name),
    ),
  )
  return (
    head('角色权限', '管理权限和连接权限可以独立授予。', btn('role-new', '新建角色', 'plus', 'primary')) +
    table(['角色', '权限', ''], rows)
  )
}
const policyNums = [
  ['组织成员上限', 'max_members'],
  ['组织运行配额', 'budget'],
  ['默认个人配额', 'user_budget'],
  ['每人最多工作区数', 'max_workspaces'],
  ['空闲停止（分钟）', 'idle_minutes'],
  ['最长运行时间（分钟）', 'max_minutes'],
  ['停止后休眠（天）', 'dormant_days', 3650],
  ['休眠后永久删除（天）', 'delete_days', 3650],
]
const policySwitches = [
  ['仅浏览器连接', 'browser_only', '允许 Web 登录会话进入工作区，关闭 SSH、API 命令执行和自选端口。'],
  ['关闭自选端口', 'no_ports', '限制应用代理到模板指定的端口，关闭 SSH 端口转发。'],
  ['强制使用最新模板', 'require_latest', '旧版本将无法连接，停止后再次启动时自动升级。'],
  ['关闭 SSH', 'no_ssh', '禁用 SSH 通道和 SSH 端口转发。'],
  ['禁用平台终端与命令执行', 'no_shell', '同时关闭 SSH 和自选端口。应用自身仍可能具备执行代码的能力。'],
  ['禁止工作区共享', 'no_share', '立即阻止共享成员通过共享授权打开工作区。'],
  ['记录命令正文', 'log_commands', '保存 API 和 SSH exec 命令，可能包含敏感信息。交互式终端只记录连接事件。'],
]
function policyBody(p) {
  return `<h3>配额与生命周期</h3><small>设为 0 表示不限制或不启用。自动删除会永久清除数据卷。</small>
  <div class="grid2">${policyNums.map(([title, name, max]) => num(title, name, p[name], 0, max)).join('')}</div>
  <h3>调度时间</h3><small>静默时段跳过定时启动和预构建。起止相同表示关闭。</small>
  ${field('IANA 时区', 'zone', p.zone, 'text', 'required')}<div class="grid2">${num('静默开始（时）', 'quiet_start', p.quiet_start, 0, 23)}${num('静默结束（时）', 'quiet_end', p.quiet_end, 0, 23)}</div>
  <h3>访问控制</h3>${policySwitches.map(([title, key, hint]) => check(title, key, p[key], hint)).join('')}`
}
function policyPage() {
  const p = S.o.policy
  return (
    head(
      '运行策略',
      '应用于所选组织的所有工作区。',
      btn('policy-edit', '编辑策略', 'sliders-horizontal', 'primary'),
    ) +
    `<div class="policycols"><div class="panel"><h2>资源与调度</h2>${policyNums.map(([title, name]) => `<div class="kv"><span>${esc(title)}</span><b>${p[name] || '—'}</b></div>`).join('')}
    <div class="kv"><span>静默时间</span><b>${p.quiet_start === p.quiet_end ? '未设置' : p.quiet_start + ' 点至 ' + p.quiet_end + ' 点'}</b></div><small>${esc(p.zone)}</small></div>
    <div class="panel"><h2>访问控制</h2>${policySwitches.map(([title, name, hint]) => `<div class="policyitem"><div class="kv"><span>${title}</span>${p[name] ? tag('已开启', 'green') : tag('关闭')}</div><small>${hint}</small></div>`).join('')}</div></div>`
  )
}
async function sitePage() {
  const [status, users] = await Promise.all([api('status'), api('users')])
  const database = { sqlite: 'SQLite', postgres: 'PostgreSQL', mysql: 'MySQL' }[status.database]
  const nodes = Object.entries(status.nodes).map(([name, t]) =>
    row(esc(name), tag(status.node === name ? '当前节点' : '在线', 'green'), time(t)),
  )
  return (
    head(
      '站点设置',
      '站点名称、公告和账号状态对所有组织生效。',
      btn('new-org', '新建组织', 'plus') + btn('brand', '编辑品牌与公告', 'pencil'),
    ) +
    `<div class="panel sysline">${icon('database')}${database || (status.postgres ? 'PostgreSQL' : 'SQLite')}<span>${status.workers} 个构建线程</span>${status.mode === 'master' ? '<a class="btn" href="#slaves">管理计算节点</a>' : Object.entries(
      status.regions,
    )
      .map(([k, v]) => tag(k + (v ? ' · Docker 在线' : ' · 不可用'), v ? 'green' : 'amber'))
      .join(' ')}</div>` +
    subhead('服务节点') +
    table(['节点', '状态', '最近心跳'], nodes) +
    subhead('站点账号', btn('service-new', '服务账号', 'key-round') + btn('user-new', '新建用户', 'plus')) +
    table(
      ['用户', '邮箱', '来源', '状态', ''],
      users.map((u) =>
        row(
          userCell(u.name) + (u.admin ? tag('站点管理员', 'blue') : ''),
          esc(u.email),
          esc(u.source),
          u.disabled ? tag('停用') : tag('正常', 'green'),
          u.name === S.me.name
            ? ''
            : (u.source === 'service' && !u.disabled && S.o.members[u.name]
                ? btn('service-rotate', '轮换', '', '', u.name)
                : '') +
                btn(
                  u.disabled ? 'enable' : 'disable',
                  u.disabled ? '启用' : '停用',
                  '',
                  u.disabled ? '' : 'ghost red',
                  u.name,
                ),
        ),
      ),
    )
  )
}
async function profile() {
  const sessions = await api('sessions')
  const providers = S.context.git ? await api('git') : []
  const git = providers.length
    ? subhead('Git 服务') +
      table(
        ['服务', '主机', '状态', ''],
        providers.map((p) =>
          row(
            esc(p.id),
            esc(p.host),
            p.linked ? tag('已连接', 'green') : tag('未连接'),
            p.linked
              ? btn('git-remove', '断开', '', 'ghost red', p.id)
              : btn('git-link', '连接', 'external-link', '', p.id),
          ),
        ),
      )
    : ''
  return (
    head(
      '个人设置',
      S.me.name + ' · ' + S.me.email,
      (S.me.source === 'local' ? btn('password', '修改密码', 'key-round') : '') +
        btn('token', '新建 API 令牌', 'plus', 'primary'),
    ) +
    git +
    subhead('登录会话和令牌') +
    table(
      ['类型', '创建时间', '过期时间', ''],
      sessions.map((s) =>
        row(
          esc(s.label),
          time(s.created),
          time(s.expires),
          s.current ? tag('当前会话', 'green') : btn('revoke', '撤销', '', 'ghost red', s.id),
        ),
      ),
    )
  )
}
let auditParams = {},
  entries = []
async function auditPage() {
  entries = await api('audit?' + new URLSearchParams(auditParams))
  return (
    head(
      '审计日志',
      '按时间倒序排列，每页最多 100 条。',
      btn('audit-export', '导出本页', 'download') + btn('audit-filter', '筛选', 'list-filter'),
    ) +
    (Object.keys(auditParams).length
      ? `<div class="auditparams">${Object.values(auditParams)
          .map((v) => tag(v))
          .join(' ')} ${btn('audit-clear', '重置', '', 'ghost')}</div>`
      : '') +
    auditRows(entries) +
    (entries.length === 100 ? `<div class="end">${btn('audit-next', '下一页', 'arrow-right')}</div>` : '')
  )
}
async function insightPage() {
  const usage = Object.values(await api('insights'))
  const total = usage.reduce((n, u) => n + u.cost, 0),
    max = Math.max(...usage.map((u) => u.seconds), 1)
  return (
    head(
      '使用分析',
      '统计组织中的运行时长与配额占用，包含预构建资源。',
      btn('refresh', '刷新', 'refresh-cw'),
    ) +
    `<div class="panel insight"><h2>组织配额 <span class="mono">${total} / ${S.o.policy.budget || '∞'}</span></h2><progress value="${total}" max="${Math.max(total, S.o.policy.budget, 1)}"></progress><h2>累计运行时长</h2>
    ${usage.map((u) => `<div class="chartrow"><b>${esc(u.name)}</b><progress max="${max}" value="${u.seconds}"></progress><span>${(u.seconds / 3600).toFixed(2)} 小时</span></div>`).join('')}</div>` +
    subhead('模板用量') +
    table(
      ['模板', '工作区', '运行中', '预构建池', '累计启动', '配额'],
      usage.map((u) => row(esc(u.name), u.count, u.running, u.prebuilds, u.starts, u.cost)),
    )
  )
}
export async function adminPage(key) {
  const render = {
    members: memberPage,
    roles: rolePage,
    site: sitePage,
    profile,
    policy: policyPage,
    audit: auditPage,
    insights: insightPage,
  }[key]
  if (!render) return ''
  if (
    (key === 'members' && !can('member.manage')) ||
    (key === 'roles' && !S.admin) ||
    (key === 'policy' && !can('policy.manage'))
  )
    return head('没有访问权限')
  return await render()
}

function memberForm(name) {
  const m = S.o.members[name] || { role: 'developer' }
  const groups = Object.keys(S.o.groups).filter((g) => !S.o.groups[g].directory)
  const managed = (m.groups || []).filter((g) => S.o.groups[g]?.directory)
  modal(
    name ? '编辑成员' : '添加已有用户',
    field('用户名', 'name', name, 'text', slug + (name ? ' readonly' : '')) +
      select('角色', 'role', roles(), m.role) +
      num('个人配额', 'budget', m.budget || 0, 0, 1000000, '0 继承组织的默认个人配额') +
      (managed.length
        ? '<h3>目录组 · SCIM 同步</h3>' + managed.map((g) => tag(S.o.groups[g].directory)).join(' ')
        : '') +
      (groups.length
        ? '<h3>用户组</h3>' + groups.map((g) => check(g, 'g_' + g, m.groups?.includes(g))).join('')
        : '') +
      (name ? btn('member-remove', '移出组织', 'trash-2', 'ghost red', name) : ''),
    async (v) => {
      await api('members/' + v.name, 'PUT', {
        role: v.role,
        budget: v.budget,
        groups: [...managed, ...groups.filter((g) => v['g_' + g])],
      })
      toast('成员已保存')
    },
  )
}
function accessForm(name, group) {
  const g = S.o.groups[name] || {},
    perms = S.o.roles[name] || []
  const names = roles()
  delete names.admin
  const key = group ? 'groups' : 'roles'
  modal(
    (name ? '编辑' : '新建') + (group ? '用户组' : '角色'),
    field('标识', 'name', name, 'text', slug + (name ? ' readonly' : '')) +
      (group
        ? select('附加角色', 'role', { '': '无', ...names }, g.role) + num('额外配额', 'bonus', g.bonus || 0)
        : S.context.available.map((p) => check(permissions[p], p, perms.includes(p))).join('')) +
      (name && !(group && g.directory)
        ? btn(group ? 'group-remove' : 'role-remove', '删除', 'trash-2', 'ghost red', name)
        : ''),
    async (v) => {
      await api(
        key + '/' + v.name,
        'PUT',
        group ? { role: v.role, bonus: v.bonus } : S.context.available.filter((p) => v[p]),
      )
      toast('已保存')
    },
  )
}
export async function adminAction(action, id) {
  switch (action) {
    case 'service-new':
    case 'service-rotate': {
      const items = roles()
      delete items.admin
      modal(
        id ? '轮换服务令牌' : '创建服务账号',
        (id
          ? '<p>将立即撤销旧令牌。请同步更新调用方。</p>'
          : field('服务账号标识', 'name', '', 'text', slug) +
            select('组织角色', 'role', items, 'developer')) + num('有效期（天）', 'days', 30, 1, 90),
        async (v) => {
          const res = await api(id ? 'service-accounts/' + id + '/rotate' : 'service-accounts', 'POST', v)
          modal(
            '请保存服务令牌',
            '<p>令牌仅显示一次，请存入凭据管理器。</p><pre id="copyvalue">' +
              esc(res.token) +
              '</pre>' +
              btn('copy', '复制', 'copy'),
          )
          await S.refresh()
          return false
        },
        id ? '轮换' : '创建',
      )
      break
    }
    case 'git-link':
      location.assign((await api('git/' + id, 'POST', {})).url)
      break
    case 'git-remove':
      confirmAction(
        '断开 Git 服务',
        '删除本地授权记录。若要撤销提供方令牌，还需要在 Git 服务中取消授权。',
        () => api('git/' + id, 'DELETE'),
      )
      break
    case 'new-org':
      modal(
        '新建组织',
        field('唯一标识', 'name', '', 'text', slug) + field('显示名称', 'title', '', 'text', 'required'),
        async (v) => {
          await api('organizations', 'POST', v)
          localStorage.dpOrg = v.name
          location.hash = 'workspaces'
          location.reload()
        },
        '创建并切换',
      )
      break
    case 'brand':
      modal(
        '品牌与公告',
        field('站点名称', 'brand', S.public.brand, 'text', 'required maxlength="48"') +
          textArea('全站公告', 'banner', S.public.banner, 'maxlength="512"'),
        async (v) => {
          await api('site', 'PUT', v)
          S.public = { ...S.public, ...v }
        },
      )
      break
    case 'user-new':
      modal(
        '新建本地用户',
        field('用户名', 'name', '', 'text', slug + ' autocomplete="off"') +
          field('邮箱', 'email', '', 'email', 'required') +
          field(
            '初始密码',
            'password',
            '',
            'password',
            'minlength="12" required autocomplete="new-password"',
            '至少 12 字节，建议使用随机密码',
          ) +
          select('组织角色', 'role', roles(), 'developer') +
          check('设为站点管理员', 'admin', false, '将获得所有组织的管理权'),
        async (v) => {
          await api('users', 'POST', v)
          toast('用户已创建')
        },
        '创建用户',
      )
      break
    case 'enable':
    case 'disable':
      confirmAction(
        action === 'enable' ? '启用账号' : '停用账号',
        action === 'enable' ? `允许 ${id} 再次登录。` : `将撤销 ${id} 的全部会话并停止其运行中的工作区。`,
        () => api('users/' + id, 'PATCH', { disabled: action === 'disable' }),
        action === 'disable',
      )
      break
    case 'member-edit':
    case 'add-member':
      memberForm(id)
      break
    case 'group-edit':
    case 'group-new':
      accessForm(id, true)
      break
    case 'role-edit':
    case 'role-new':
      accessForm(id, false)
      break
    case 'role-remove':
    case 'group-remove':
    case 'member-remove':
      confirmAction('确认移除', `是否移除 ${id}？移出成员会停止其在本组织运行的工作区。`, () =>
        api(action.split('-')[0] + 's/' + id, 'DELETE'),
      )
      break
    case 'policy-edit':
      modal(
        '编辑运行策略',
        policyBody(S.o.policy),
        async (v) => {
          const save = async () => {
            await api('policy', 'PUT', v)
            toast('策略已更新')
          }
          if (v.delete_days && v.delete_days !== S.o.policy.delete_days) {
            confirmAction(
              '开启自动删除',
              `休眠满 ${v.delete_days} 天后将永久清除数据卷，现有工作区也受影响。`,
              save,
            )
            return false
          }
          await save()
        },
        '保存策略',
        { class: 'medium' },
      )
      break
    case 'password':
      modal(
        '修改密码',
        field('原密码', 'current', '', 'password', 'required autocomplete="current-password"') +
          field(
            '新密码',
            'password',
            '',
            'password',
            'required autocomplete="new-password" minlength="12"',
            '至少 12 字节。修改后将撤销其他会话与令牌。',
          ),
        async (v) => {
          await api('password', 'POST', v)
          toast('密码已更新')
        },
      )
      break
    case 'token':
      modal(
        '创建 API 令牌',
        field('名称', 'label', '', 'text', 'required maxlength="50"') + num('有效期（天）', 'days', 7, 1, 90),
        async (v) => {
          const res = await api('sessions', 'POST', v)
          modal(
            '请保存令牌',
            `<p>令牌仅显示一次，具有当前用户的访问权限。</p><pre id="copyvalue">${esc(res.token)}</pre>${btn('copy', '复制', 'copy')}`,
          )
          await S.refresh()
          return false
        },
        '生成令牌',
      )
      break
    case 'revoke':
      confirmAction('撤销访问', '此会话或令牌将立即失效。', () => api('sessions/' + id, 'DELETE'))
      break
    case 'audit-filter':
      modal(
        '筛选日志',
        field('操作人', 'actor', auditParams.actor) +
          field('事件名称', 'action', auditParams.action, 'text', 'placeholder="workspace.starting"') +
          field('对象 ID 或名称', 'target', auditParams.target),
        (v) => {
          auditParams = Object.fromEntries(Object.entries(v).filter(([, x]) => x))
        },
        '筛选',
      )
      break
    case 'audit-next':
      auditParams.before = entries.at(-1).id
      await S.refresh()
      window.scrollTo(0, 0)
      break
    case 'audit-clear':
      auditParams = {}
      await S.refresh()
      break
    case 'audit-export': {
      const a = document.createElement('a')
      a.href = URL.createObjectURL(new Blob([JSON.stringify(entries, null, 2)], { type: 'application/json' }))
      a.download = `audit-${S.org}-${Date.now()}.json`
      a.click()
      setTimeout(() => URL.revokeObjectURL(a.href), 1000)
      break
    }
  }
}
