import { $, api, esc, head, icon, row, select, table } from './core.js'

const levels = { info: '信息', warn: '警告', error: '错误' }
const sources = ['系统', '节点', 'SSH', 'TLS', 'HTTP', '工作区']

export async function logsPage() {
  const initial = await api('system/logs')
  const html = head('系统日志', `master · ${initial.node} · 保留最近 ${initial.limit} 条，重启后清空`,
    `<button class="btn" id="log-live">暂停更新</button>
     <button class="btn" id="log-refresh">${icon('refresh-cw', 16)}刷新</button>`) +
    `<section id="logs">
      <div class="log-tools">
        <label class="field"><input type="search" aria-label="搜索日志" placeholder="搜索节点、工作区或消息" id="log-query"></label>
        ${select('', 'level', { '': '全部级别', ...levels }, '', 'id="log-level" aria-label="日志级别"')}
        ${select('', 'source', { '': '全部来源', ...Object.fromEntries(sources.map(s => [s, s])) }, '', 'id="log-source" aria-label="日志来源"')}
      </div>
      <div class="log-summary"><span id="log-count"></span><span id="log-status" role="status"></span></div>
      <div id="log-results"></div>
    </section>`
  return { html, start: () => startLogs(initial.entries) }
}

function startLogs(entries) {
  const panel = $('#logs'), live = $('#log-live'), refresh = $('#log-refresh'), status = $('#log-status')
  const query = $('#log-query'), level = $('#log-level'), source = $('#log-source')
  let paused = false, timer
  function render() {
    const term = query.value.trim().toLowerCase()
    const rows = entries.filter(e =>
      (!level.value || e.level === level.value) && (!source.value || e.source === source.value) &&
      (e.source + ' ' + e.message).toLowerCase().includes(term)
    ).map(e => {
      const date = new Date(e.time)
      return row(
        `<time class="mono">${date.toLocaleString('zh-CN', { hour12: false })}.${String(date.getMilliseconds()).padStart(3, '0')}</time>`,
        `<span class="log-${esc(e.level)}">${esc(levels[e.level])}</span>`, esc(e.source), esc(e.message))
    })
    $('#log-count').textContent = `显示 ${rows.length} / ${entries.length} 条`
    $('#log-results').innerHTML = table(['时间（本地）', '级别', '来源', '诊断消息'], rows, '没有匹配的日志，请调整筛选条件')
  }
  function schedule() {
    clearTimeout(timer)
    if (!paused && panel.isConnected) timer = setTimeout(() => update(false), 3000)
  }
  async function update(manual) {
    if (!panel.isConnected || refresh.disabled) return
    if (!manual && document.hidden) return schedule()
    refresh.disabled = true
    try {
      const latest = entries[0]
      const data = await api(`system/logs?cursor=${latest.id}-${latest.time}`)
      if (!panel.isConnected || (paused && !manual)) return
      if (data) {
        entries = data.entries
        render()
      }
      status.textContent = paused ? '已暂停' : '每 3 秒更新'
    } catch (e) {
      if (e.status === 403) return location.reload()
      status.textContent = '更新失败，请刷新重试'
    } finally {
      refresh.disabled = false
      schedule()
    }
  }
  live.onclick = () => {
    paused = !paused
    live.textContent = paused ? '继续更新' : '暂停更新'
    status.textContent = paused ? '已暂停' : '每 3 秒更新'
    clearTimeout(timer)
    if (!paused) update(false)
  }
  refresh.onclick = () => update(true)
  panel.oninput = render
  status.textContent = '每 3 秒更新'
  render()
  schedule()
}
