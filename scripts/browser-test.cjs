// Run with make browser-test. The test uses a unique directory and an isolated
// server. It never signs in to an existing installation.
const { chromium } = require('playwright-core')
const assert = require('node:assert/strict')
const { spawn, execFileSync } = require('node:child_process')
const { randomBytes } = require('node:crypto')
const { mkdtempSync, rmSync, writeFileSync } = require('node:fs')
const { tmpdir } = require('node:os')
const { join, resolve } = require('node:path')
const { createServer } = require('node:net')
const { once } = require('node:events')
const delay = (ms) => new Promise((resolve) => setTimeout(resolve, ms))

async function reserve() {
  const reservation = createServer().listen(0, '127.0.0.1')
  await once(reservation, 'listening')
  const addr = '127.0.0.1:' + reservation.address().port
  await new Promise((resolve) => reservation.close(resolve))
  return addr
}
async function run() {
  const backend = process.argv[2] || 'sqlite'
  const database = { sqlite: 'SQLite', mysql: 'MySQL', postgres: 'PostgreSQL' }[backend]
  const source = backend === 'sqlite' ? '' : process.env.DP_TEST_DATABASE_URL
  assert(database && (backend === 'sqlite' || source?.startsWith(backend + '://')), 'missing isolated test database')
  const addr = await reserve()
  const url = 'http://' + addr
  const split = process.env.DP_TEST_SPLIT === '1'
  const master = process.env.DP_TEST_MASTER === '1'
  assert(!master || !split)
  const appAddr = split ? await reserve() : addr
  const data = mkdtempSync(join(tmpdir(), 'devport-browser-'))
  const password = randomBytes(20).toString('hex')
  const bin = resolve('bin/devport')
  const env = {
    PATH: process.env.PATH,
    HOME: data,
    DP_ADMIN_PASSWORD: password,
    DP_URL: url,
    DP_DATA: data,
    DP_DATABASE_URL: source,
    DP_LISTEN: addr,
  }
  env.DP_APP_HOST = 'localhost:' + appAddr.split(':')[1]
  const server = spawn(bin, ['serve', '-mode', split ? 'api' : master ? 'master' : 'standalone'], { env, stdio: 'ignore' })
  const children = [server]
  const cli = (...args) =>
    execFileSync(bin, args, { env, stdio: ['ignore', 'pipe', 'pipe'], encoding: 'utf8', timeout: 90000 })
  let browser,
    signedIn = false,
    ready = false,
    clean = false
  const errors = []
  try {
    for (let i = 0; i < 40; i++) {
      if (server.exitCode != null) throw Error('server exited')
      try {
        if ((await fetch(url + '/healthz', { signal: AbortSignal.timeout(250) })).ok) {
          ready = true
          break
        }
      } catch {}
      await delay(100)
    }
    assert(ready)
    execFileSync(bin, ['login', 'admin'], { env, input: password + '\n', stdio: ['pipe', 'ignore', 'pipe'] })
    signedIn = true
    if (master) {
      const config = join(data, 'slave.json')
      writeFileSync(config, cli('api', 'POST', '/api/slaves', '{"name":"vm-test"}'), { mode: 0o600 })
      children.push(spawn(resolve('bin/devport-slave'), ['-config', config], { env, stdio: 'ignore' }))
      for (let n = 0; n < 80; n++) {
        if (JSON.parse(cli('api', 'GET', '/api/slaves'))[0]?.resources.docker) break
        await delay(100)
      }
      assert(JSON.parse(cli('api', 'GET', '/api/slaves'))[0]?.resources.docker)
    }
    if (split) {
      for (const mode of ['worker', 'proxy']) {
        children.push(spawn(bin, ['serve', '-mode', mode, '-listen', appAddr], { env, stdio: 'ignore' }))
      }
      await delay(500)
      const res = await fetch('http://' + appAddr + '/api/public', { headers: { Host: addr } })
      assert(res.status !== 200, 'proxy must not expose admin routes')
      console.log('PASS split API, worker and proxy initialized')
    }
    browser = await chromium.launch({
      executablePath: process.env.CHROMIUM_PATH || undefined,
      headless: true,
    })
    const ctx = await browser.newContext({ locale: 'zh-CN', viewport: { width: 1360, height: 824 } })
    ctx.setDefaultTimeout(20000)
    let muxFrames = 0
    ctx.on('page', (p) => {
      p.on('pageerror', (e) => errors.push(e.name))
      p.on('websocket', (s) => {
        if (s.url().includes('/api/remote.mux')) s.on('framereceived', () => muxFrames++)
      })
    })
    const p = await ctx.newPage()
    const act = (name) =>
      p
        .locator('[data-action="' + name + '"]')
        .first()
        .click()
    const field = (k, v) => p.locator('dialog [name="' + k + '"]').fill(v)
    const save = async () => {
      await p.locator('dialog [type=submit]').click()
      await p.waitForSelector('dialog[open]', { state: 'hidden' })
    }
    const visit = async (key) => {
      await p.locator('a.navitem[href="#' + key + '"]').click()
      await p.waitForSelector('a.navitem.on[href="#' + key + '"]')
    }
    await p.goto(url)
    await p.locator('[name=login]').fill('admin')
    await p.locator('[name=password]').fill(password)
    await p.locator('#login [type=submit]').click()
    await p.waitForSelector('.starter')
    if (master) {
      await visit('logs')
      await p.locator('#log-results').getByText(/vm-test.*已上线/).waitFor()
      await p.locator('#log-live').click()
      await p.getByText('已暂停', { exact: true }).waitFor()
      await p.locator('#log-source').selectOption('节点')
      await p.locator('#log-query').fill('vm-test')
      await p.locator('#log-results').getByText(/vm-test.*Docker/).waitFor()
      await p.locator('#log-level').selectOption('error')
      await p.locator('#log-results .emptyrow').waitFor()
      await p.locator('#log-level').selectOption('warn')
      await p.locator('#log-query').fill('vm-probe')
      assert.equal((await fetch(url + '/api/slaves/vm-probe/verify')).status, 401)
      await p.locator('#log-refresh').click()
      await p.locator('#log-results').getByText(/vm-probe/).waitFor()
      await p.locator('#log-live').click()
      assert.equal((await fetch(url + '/api/slaves/vm-probe-live/verify')).status, 401)
      await p.locator('#log-results').getByText(/vm-probe-live/).waitFor()
      await p.locator('#log-query').fill('vm-test')
      await p.setViewportSize({ width: 390, height: 800 })
      await p.locator('#log-level').selectOption('info')
      assert(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth))
      await p.setViewportSize({ width: 1360, height: 824 })
      console.log('PASS master system logs, pause, filters and mobile layout')
      await visit('slaves')
      await p.locator('#slave-sync').filter({ hasText: '实时更新' }).waitFor()
      await p.locator('.node-row[data-node="vm-test"] .state.running').waitFor()
      await act('slave-deploy')
      await p.locator('select[name=auth]').selectOption('key')
      assert(await p.locator('[name=private_key]').isVisible())
      await p.keyboard.press('Escape')
      for (const paused of [true, false]) {
        await act('slave-manage')
        await act('slave-drain')
        await save()
        await p.locator('.node-row .state').filter({ hasText: paused ? '暂停分配' : '在线' }).waitFor()
      }
      await act('slave-enroll')
      await field('name', 'manual')
      await p.locator('dialog [type=submit]').click()
      await p.locator('#copyvalue').waitFor()
      const manual = JSON.parse(await p.locator('#copyvalue').innerText())
      assert.equal(manual.name, 'manual')
      await p.keyboard.press('Escape')
      await p.locator('#copyvalue').waitFor({ state: 'detached' })
      await p.locator('[data-action=slave-manage][data-id=manual]').click()
      await act('slave-rotate')
      await field('confirm', 'manual')
      await p.locator('dialog [type=submit]').click()
      await p.locator('#copyvalue').waitFor()
      assert(JSON.parse(await p.locator('#copyvalue').innerText()).token !== manual.token)
      await p.keyboard.press('Escape')
      await p.locator('#copyvalue').waitFor({ state: 'detached' })
      await p.locator('[data-action=slave-manage][data-id=manual]').click()
      await act('slave-remove')
      await field('confirm', 'manual')
      await save()
      await p.locator('.node-row[data-node="manual"]').waitFor({ state: 'detached' })
      await p.setViewportSize({ width: 390, height: 844 })
      assert(await p.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
      await p.setViewportSize({ width: 1360, height: 824 })
      console.log('PASS master slave status stream, forms, drain, manual enrollment, rotation and removal')
    }
    await visit('members')
    await act('user-new')
    await field('name', 'developer')
    await field('email', 'dev@example.test')
    await field('password', password)
    await save()
    await p.locator('.usercell').filter({ hasText: 'developer' }).waitFor()
    await act('group-new')
    await field('name', 'core')
    await field('bonus', '2')
    await save()
    await visit('roles')
    await act('role-new')
    await field('name', 'observer')
    await p.locator('[name="audit.read"]').check()
    await save()
    await visit('members')
    await act('member-edit')
    await p.locator('[name=g_core]').check()
    await save()
    await visit('policy')
    await act('policy-edit')
    await p.locator('[name=log_commands]').check()
    await save()
    await visit('site')
    const status = JSON.parse(cli('api', 'GET', '/api/status'))
    assert.equal(status.database, backend)
    assert.equal(status.postgres, backend === 'postgres')
    await p.locator('.sysline').filter({ hasText: database }).waitFor()
    console.log('PASS administration page and /api/status', database)
    for (const k of ['insights', 'audit', 'profile', 'templates']) await visit(k)
    await p.locator('[data-action="template-edit"][data-id="alpine"]').click()
    const modelAPI = p.locator('dialog [name="model_api"]')
    assert(await modelAPI.isHidden())
    await p.keyboard.press('Escape')
    await p.locator('[data-action="template-edit"][data-id="dsh-test"]').click()
    assert(await modelAPI.isVisible())
    assert(!(await modelAPI.isChecked()))
    await modelAPI.check()
    await save()
    const template = JSON.parse(cli('api', 'GET', '/api/organization')).org.templates['dsh-test']
    assert.equal(template.model_api, true)
    assert.equal(template.network, false)
    console.log('PASS opt-in DSH model API with bridge networking disabled')
    await visit('workspaces')
    await act('new-ws')
    await field('name', 'smoke')
    await p.locator('select[name=template]').selectOption('dsh-test')
    if (master) await p.locator('select[name=slave]').selectOption('vm-test')
    await save()
    await p.waitForSelector('.detailhead .state.running', { timeout: 60000 })
    if (master) assert.equal(JSON.parse(cli('show', 'smoke')).slave, 'vm-test')
    await p.locator('.inbox.unread').click()
    await p.locator('.inboxrow.fresh.running').filter({ hasText: 'smoke' }).waitFor()
    await act('read-notices')
    await p.locator('.inbox:not(.unread)').waitFor()
    console.log('PASS organization, roles, members, policy, workspace create and inbox')
    await act('term')
    await p.waitForSelector('.xterm-screen')
    await p.waitForTimeout(600)
    await p.keyboard.type('echo persistent >/workspace/probe; echo home > /home/node/.dsh/probe')
    await p.keyboard.press('Enter')
    for (let i = 0; i < 15; i++) {
      if (cli('exec', 'smoke', 'test -s /workspace/probe && echo ready || true').trim() === 'ready') break
      await delay(100)
    }
    await act('close')
    await delay(500)
    assert.equal(cli('exec', 'smoke', 'cat /workspace/probe').trim(), 'persistent')
    assert.equal(cli('exec', 'smoke', 'ps -e -o comm= | grep -c "^bash$" || true').trim(), '0')
    const popup = p.waitForEvent('popup')
    await act('open')
    const dsh = await popup
    await dsh.getByText('默认工作区', { exact: true }).first().waitFor()
    assert.equal(await dsh.title(), 'DeepSeek Harness')
    assert(!dsh.url().includes('token='))
    assert.equal(new URL(dsh.url()).port, appAddr.split(':')[1])
    assert(muxFrames > 0, 'DSH mux returned no data')
    assert.notEqual(new URL(dsh.url()).hostname, '127.0.0.1')
    const cookies = await ctx.cookies(dsh.url())
    assert(cookies.some((c) => c.name === 'dp_app' && c.httpOnly))
    assert(!cookies.some((c) => c.name === 'dp_session'))
    await dsh.close()
    console.log(
      'PASS PTY input and cleanup, DSH default project, no token URL, isolated cookie and WebSocket',
    )
    await act('stop')
    await save()
    await p.waitForSelector('.detailhead .state.stopped')
    await act('start')
    await p.waitForSelector('.detailhead .state.running', { timeout: 60000 })
    assert.equal(
      cli('exec', 'smoke', 'cat /workspace/probe /home/node/.dsh/probe').trim(),
      'persistent\nhome',
    )
    const ssh = execFileSync(
      'ssh',
      [
        '-F',
        '/dev/null',
        '-o',
        'BatchMode=yes',
        '-o',
        'StrictHostKeyChecking=accept-new',
        '-o',
        'UserKnownHostsFile=' + join(data, 'known_hosts'),
        '-o',
        'ProxyCommand="' + bin + '" ssh-stdio %h',
        'smoke',
        'echo ssh-ok',
      ],
      { env, timeout: 15000, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] },
    )
    assert.equal(ssh.trim(), 'ssh-ok')
    await visit('workspaces')
    await p.setViewportSize({ width: 390, height: 844 })
    await p.waitForSelector('.worklist')
    assert(await p.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth))
    await act('favorite')
    await p.waitForSelector('.starred')
    await p.setViewportSize({ width: 1360, height: 824 })
    await act('new-ws')
    await field('name', 'side')
    await p.locator('select[name=template]').selectOption('alpine')
    await save()
    await p.waitForSelector('.detailhead .state.running')
    await visit('workspaces')
    await act('batch')
    await p.locator('select[name=action]').selectOption('stop')
    const checks = await p.locator('#batch-list input').all()
    assert.equal(checks.length, 2)
    for (const el of checks) await el.check()
    await save()
    await p.waitForFunction(() => document.querySelectorAll('.workrow .state.stopped').length === 2)
    assert.deepEqual(errors, [])
    console.log('PASS persistent volumes, SSH, mobile, favorite, Alpine and atomic batch')
  } finally {
    if (browser) await browser.close()
    try {
      if (signedIn) {
        const list = JSON.parse(cli('api', 'GET', '/api/workspaces'))
        for (const w of list) {
          assert(w.owner === 'admin' && ['smoke', 'side'].includes(w.name))
          for (let n = 0; n < 100; n++) {
            const current = JSON.parse(cli('show', w.id))
            if (!['starting', 'stopping'].includes(current.status)) break
            await delay(500)
          }
          cli('delete', w.id, '--confirm', w.name)
        }
        assert.equal(JSON.parse(cli('api', 'GET', '/api/workspaces')).length, 0)
        clean = true
      }
    } finally {
      for (const child of children) {
        if (child.exitCode === null && child.signalCode === null) {
          child.kill('SIGTERM')
          await once(child, 'exit')
        }
      }
      if (clean || !signedIn) rmSync(data, { recursive: true, force: true })
      else console.error('Check test cleanup in', data)
    }
  }
}
run().catch((e) => {
  console.error(e.message.slice(0, 650))
  process.exitCode = 1
})
