export const $ = (s) => document.querySelector(s)
export const root = $('#root'),
  dialog = $('#modal')
export const S = {
  org: localStorage.dpOrg || 'default',
  filter: 'all',
  search: '',
  page: 'workspaces',
  items: [],
  public: {},
  me: {},
  caps: [],
}
export const esc = (x) =>
  String(x ?? '').replace(
    /[<>&"']/g,
    (c) => ({ '<': '&lt;', '>': '&gt;', '&': '&amp;', '"': '&quot;', "'": '&#39;' })[c],
  )
export const icon = (name, size = 18) =>
  `<svg class="ico" width="${size}" height="${size}" aria-hidden="true"><use href="/vendor/icons.svg#${name}"></use></svg>`
export const can = (p) => S.caps.includes(p)
export const time = (ts) => (ts ? new Date(ts * 1000).toLocaleString('zh-CN', { hour12: false }) : '—')
export function ago(ts) {
  const age = Math.max(0, Date.now() / 1000 - ts)
  return age < 60
    ? '刚刚'
    : age < 3600
      ? Math.floor(age / 60) + ' 分钟前'
      : age < 86400
        ? Math.floor(age / 3600) + ' 小时前'
        : Math.floor(age / 86400) + ' 天前'
}
export const mem = (n) => (n >= 1024 ? `${+(n / 1024).toFixed(1)} GB` : `${n} MB`)
export const logo = () =>
  `<span class="brand"><img width="32" height="32" src="/icon.svg" alt=""><span>${esc(S.public.brand)}</span></span>`
export const avatar = (name) => `<span class="avatar">${esc(name.slice(0, 2).toUpperCase())}</span>`
export function btn(action, title, ico = '', style = '', id = '', tip = '') {
  return `<button type="button" data-action="${action}" data-id="${esc(id)}" class="btn ${style} ${title ? '' : 'square'}" ${tip ? `aria-label="${esc(tip)}" title="${esc(tip)}"` : ''}>${ico ? icon(ico, 17) : ''}${esc(title)}</button>`
}
export const head = (title, sub = '', actions = '') =>
  `<header class="page-head"><div><h1>${esc(title)}</h1>${sub ? `<p>${esc(sub)}</p>` : ''}</div><div class="buttons">${actions}</div></header>`
export const field = (label, name, value = '', type = 'text', attrs = '', hint = '') =>
  `<label class="field"><span>${esc(label)}</span><input type="${type}" name="${name}" value="${esc(value)}" ${attrs}>${hint ? `<small>${esc(hint)}</small>` : ''}</label>`
export const num = (label, name, v, min = 0, max = 1000000, hint = '') =>
  field(label, name, v, 'number', `min="${min}" max="${max}" required`, hint)
export const textArea = (label, name, v = '', attrs = '') =>
  `<label class="field"><span>${esc(label)}</span><textarea rows="3" name="${name}" ${attrs}>${esc(v)}</textarea></label>`
export function select(label, name, items, v, extra = '') {
  return `<label class="field">${label ? `<span>${esc(label)}</span>` : ''}<select name="${name}" ${extra}>${Object.entries(
    items,
  )
    .map(([key, text]) => `<option value="${esc(key)}" ${key === v ? 'selected' : ''}>${esc(text)}</option>`)
    .join('')}</select></label>`
}
export const check = (label, name, v = false, hint = '') =>
  `<label class="check"><input type="checkbox" name="${name}" ${v ? 'checked' : ''}><span>${esc(label)}${hint ? `<small>${esc(hint)}</small>` : ''}</span></label>`
export const slug =
  'pattern="[a-z][a-z0-9\\-]{0,39}" title="小写字母开头，可用数字和连字符，最多 40 个字符" maxlength="40" required'
export const table = (headers, rows, empty = '暂无记录') =>
  `<div class="tablewrap"><table><thead><tr>${headers.map((h) => `<th>${esc(h)}</th>`).join('')}</tr></thead><tbody>${rows.join('') || `<tr><td colspan="${headers.length}" class="emptyrow">${esc(empty)}</td></tr>`}</tbody></table></div>`
export const row = (...cells) => `<tr>${cells.map((c) => `<td>${c}</td>`).join('')}</tr>`
export const subhead = (title, actions = '') =>
  `<div class="sectiontitle"><h2>${esc(title)}</h2><div class="buttons">${actions}</div></div>`
export const data = (f) => Object.fromEntries(new FormData(f))
export function formValues(f) {
  const obj = data(f)
  for (const el of f.elements) {
    if (!el.name) continue
    if (el.type === 'number') obj[el.name] = Number(el.value)
    if (el.type === 'checkbox') obj[el.name] = el.checked
  }
  return obj
}
export async function api(path, method = 'GET', body) {
  const res = await fetch('/api/' + path, {
    method,
    headers: { 'Content-Type': 'application/json', 'X-DevPlatform': '1', 'X-Organization': S.org },
    body: body == null ? undefined : JSON.stringify(body),
  })
  const out = await res.json().catch(() => null)
  if (!res.ok) {
    const err = new Error(out?.error || `请求失败（${res.status}）`)
    err.status = res.status
    if (res.status === 401 && S.me.name && path !== 'login') {
      S.me = {}
      location.reload()
    }
    throw err
  }
  return out
}
let toastTimer
export function toast(text, error = false) {
  clearTimeout(toastTimer)
  const t = $('#toast')
  t.innerHTML = icon(error ? 'circle-alert' : 'circle-check') + esc(text)
  t.className = 'show' + (error ? ' error' : '')
  toastTimer = setTimeout(() => (t.className = ''), 3800)
}
export function close() {
  if (dialog.open) dialog.close()
  dialog.querySelector('[data-sensitive]')?.remove()
}
export function modal(title, body, submit, save = '保存', opts = {}) {
  close()
  dialog.className = opts.class || ''
  dialog.innerHTML = `<div class="modalhead"><h2>${esc(title)}</h2>${btn('close', '', 'x', 'ghost', '', '关闭')}</div>
    <form id="modal-form"><div class="modalbody">${body}<div class="formerr" role="alert"></div></div>
    ${submit ? `<footer>${btn('close', '取消', '', 'ghost')}<button class="btn ${opts.danger ? 'danger' : 'primary'}" type="submit">${esc(save)}</button></footer>` : ''}</form>`
  dialog.showModal()
  const f = $('#modal-form')
  dialog.querySelector('input:not([type=hidden]):not([type=checkbox]):not([readonly])')?.focus()
  f.onsubmit = async (e) => {
    e.preventDefault()
    if (!submit) return
    const b = f.querySelector('button[type=submit]')
    if (b.disabled) return
    const err = f.querySelector('.formerr')
    err.textContent = ''
    b.disabled = true
    try {
      const keep = await submit(formValues(f), f)
      if (keep !== false && f.isConnected) {
        close()
        await S.refresh()
      }
    } catch (ex) {
      if (!f.isConnected || !dialog.open) toast(ex.message, true)
      else {
        err.textContent = ex.message
        err.scrollIntoView({ block: 'nearest' })
      }
    } finally {
      b.disabled = false
    }
  }
  return f
}
export function confirmAction(title, content, submit, danger = true) {
  modal(title, `<p>${esc(content)}</p>`, submit, title, { danger })
}
export const tag = (text, cls = '') => `<span class="tag ${cls}">${esc(text)}</span>`
export const kindTitle = (t) =>
  t.kind === 'dsh' ? 'DeepSeek Harness' : t.kind === 'web' ? 'Web 应用' : 'Linux 终端'
export const tile = (t, large = '') =>
  `<span class="tile ${t.kind} ${large}">${icon(t.kind === 'dsh' ? 'layers' : t.kind === 'web' ? 'panels-top-left' : 'square-terminal', large ? 26 : 20)}</span>`
export const objOptions = (values) => Object.fromEntries(values.map((k) => [k, k]))
export const userCell = (name) => `<div class="usercell">${avatar(name)}<b>${esc(name)}</b></div>`
export const roleLabels = { admin: '组织管理员', developer: '开发者', operator: '运维', auditor: '审计员' }
export const roles = () => ({ ...roleLabels, ...objOptions(Object.keys(S.o.roles)) })
export function auditRows(events, full = true) {
  return table(
    ['时间', '操作人', '事件', ...(full ? ['对象'] : []), '详情'],
    events.map((e) =>
      row(
        `<span class="muted mono">${time(e.at)}</span>`,
        esc(e.actor),
        `<code>${esc(e.action)}</code>`,
        ...(full ? [`<span class="mono wrap">${esc(e.target)}</span>`] : []),
        `<div class="wrap detail">${esc(e.detail || '—')}</div>`,
      ),
    ),
  )
}
