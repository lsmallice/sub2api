import assert from 'node:assert/strict'
import { mkdir } from 'node:fs/promises'
import { resolve } from 'node:path'

const base = process.env.BETA_BACKEND_UI_URL || 'http://127.0.0.1:4340'
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(base) || process.env.BETA_ALLOW_LOCAL_WRITES !== '1') throw new Error('Use an isolated localhost backend and explicitly set BETA_ALLOW_LOCAL_WRITES=1')
const email = process.env.BETA_TEST_EMAIL, password = process.env.BETA_TEST_PASSWORD
if (!email || !password) throw new Error('Provide the isolated test administrator through BETA_TEST_EMAIL and BETA_TEST_PASSWORD')
const output = resolve(process.env.BETA_SCREENSHOT_DIR || '/tmp/sub2api-beta-backend-ui')
await mkdir(output, { recursive: true })
const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || 'playwright')
const browser = await chromium.launch({ headless: true })
const results = [], errors = [], forbidden = []
let stage = 'login', page
try {
  const context = await browser.newContext({ viewport: { width: 393, height: 900 }, locale: 'zh-CN' })
  await context.route('**/api/v1/admin/account-suppliers/*/catalog', route => { forbidden.push('supplier catalog'); return route.abort('blockedbyclient') })
  await context.route('**/api/v1/admin/account-procurement/orders', route => {
    if (route.request().method() === 'POST') { forbidden.push('paid purchase'); return route.abort('blockedbyclient') }
    return route.continue()
  })
  page = await context.newPage()
  page.setDefaultTimeout(15000)
  await page.addLocatorHandler(page.locator('.driver-popover'), async () => { await page.keyboard.press('Escape') })
  page.on('pageerror', error => errors.push(error.message))
  const responseFor = (path, method = 'GET') => {
    const pending = page.waitForResponse(response => new URL(response.url()).pathname === `/api/v1${path}` && response.request().method() === method).then(async response => ({
      status: response.status(), request: response.request(), path: new URL(response.url()).pathname, body: await response.json(),
    }))
    void pending.catch(() => {})
    return pending
  }
  const data = async promise => {
    const response = await promise
    assert.equal(response.status, 200, `${stage}: ${response.request.method()} ${response.path}`)
    assert.equal(response.body.code, 0)
    return response.body.data
  }
  const visit = async (route, apiPath) => {
    const response = responseFor(apiPath)
    await page.goto(`${base}${route}`, { waitUntil: 'networkidle' })
    return data(response)
  }
  const reloadRead = async apiPath => {
    const response = responseFor(apiPath)
    await page.reload({ waitUntil: 'networkidle' })
    return data(response)
  }
  const assertOff = async scope => {
    for (const toggle of await scope.getByRole('switch').all()) assert.equal(await toggle.getAttribute('aria-checked'), 'false', `${stage}: strategy must remain disabled`)
  }
  const screenshot = async name => {
    assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth + 1), false, `${stage}: horizontal overflow`)
    await page.screenshot({ path: resolve(output, `${name}-393.png`) })
  }
  await page.goto(`${base}/login`, { waitUntil: 'networkidle' })
  await page.locator('#email').fill(email)
  await page.locator('#password').fill(password)
  await page.getByRole('button', { name: '登录', exact: true }).click()
  await page.waitForURL(url => url.pathname !== '/login')

  stage = 'health save and reload'
  const healthPath = '/admin/account-operations/config'
  const original = await visit('/admin/ops-automation/health', healthPath)
  assert.equal(original.health_enabled, false)
  assert.equal(original.observation_enabled, false)
  assert.equal(original.request_fallback.enabled, false)
  await assertOff(page)
  const freshness = original.freshness_seconds === 600 ? 630 : 600
  await page.getByLabel('健康证据有效期（秒）', { exact: true }).fill(String(freshness))
  const codes = page.getByLabel('自定义错误码（逗号分隔）', { exact: true })
  const customMatchers = process.env.BETA_CUSTOM_MATCHERS === '1' && !!original.rules?.length
  if (customMatchers) {
    await codes.first().fill('Token_Expired, beta_probe_failure')
    await page.getByLabel('HTTP 状态码（逗号分隔）', { exact: true }).first().fill('401, 429')
  }
  const healthWrite = responseFor(healthPath, 'PUT')
  await page.getByRole('button', { name: '保存健康配置', exact: true }).click()
  const saved = await data(healthWrite)
  assert.equal(saved.freshness_seconds, freshness)
  assert.equal(saved.health_enabled, false)
  assert.equal(saved.request_fallback.enabled, false)
  await page.getByRole('button', { name: '保存健康配置', exact: true }).click({ trial: true })
  const loaded = await reloadRead(healthPath)
  assert.equal(loaded.freshness_seconds, freshness)
  assert.equal(await page.getByLabel('健康证据有效期（秒）', { exact: true }).inputValue(), String(freshness))
  if (customMatchers) {
    assert.deepEqual(loaded.rules[0].error_codes, ['Token_Expired', 'beta_probe_failure'])
    assert.deepEqual(loaded.rules[0].http_statuses, [401, 429])
    assert.equal(await codes.first().inputValue(), 'Token_Expired, beta_probe_failure')
    assert.equal(await page.getByLabel('HTTP 状态码（逗号分隔）', { exact: true }).first().inputValue(), '401, 429')
    await codes.first().scrollIntoViewIfNeeded()
    await screenshot('health-matchers')
  }
  await assertOff(page)
  await page.getByRole('button', { name: '保存健康配置', exact: true }).scrollIntoViewIfNeeded()
  await screenshot('health-saved')
  results.push({ check: stage, revision: loaded.revision, freshness, customMatchers })

  stage = 'disabled supplier save and reload'
  const supplierPath = '/admin/account-suppliers'
  const supplierList = await visit('/admin/upstream-monitor?tab=suppliers', supplierPath)
  const supplier = supplierList.items.find(item => !item.enabled && item.protocol.version === 'supplier-v1' && new URL(item.base_url).hostname === 'example.com')
  assert.ok(supplier, 'Seed a disabled supplier at example.com in the isolated database')
  await page.locator('article').filter({ hasText: supplier.name }).first().getByRole('button', { name: '编辑供应商', exact: true }).click()
  let dialog = page.getByRole('dialog')
  const supplierName = `${supplier.name.replace(/ - UI verified$/, '')} - UI verified`
  await dialog.getByLabel('名称', { exact: true }).fill(supplierName)
  assert.equal(await dialog.getByLabel('渠道并发上限', { exact: true }).getAttribute('max'), '4')
  assert.ok((await dialog.innerText()).includes('不能作为独立客户钱包管理'))
  await assertOff(dialog)
  for (const secret of await dialog.locator('input[type="password"]').all()) assert.equal(await secret.inputValue(), '')
  const supplierWrite = responseFor(`${supplierPath}/${supplier.id}`, 'PUT')
  await dialog.getByRole('button', { name: '保存供应商', exact: true }).click()
  const supplierResponse = await supplierWrite
  const supplierInput = supplierResponse.request.postDataJSON()
  assert.equal(supplierInput.api_key, undefined)
  assert.equal(supplierInput.proxy_url, undefined)
  await data(Promise.resolve(supplierResponse))
  await page.getByRole('button', { name: '添加供应商', exact: true }).click({ trial: true })
  const supplierReload = (await reloadRead(supplierPath)).items.find(item => item.id === supplier.id)
  assert.equal(supplierReload.name, supplierName)
  assert.equal(supplierReload.enabled, false)
  assert.equal(supplierReload.has_key, supplier.has_key)
  assert.equal(supplierReload.api_key, undefined)
  await page.locator('article').filter({ hasText: supplierName }).first().getByRole('button', { name: '编辑供应商', exact: true }).click()
  dialog = page.getByRole('dialog')
  assert.equal(await dialog.getByLabel('名称', { exact: true }).inputValue(), supplierName)
  await dialog.getByRole('button', { name: '保存供应商', exact: true }).scrollIntoViewIfNeeded()
  await screenshot('supplier-saved')
  await page.keyboard.press('Escape')
  results.push({ check: stage, id: supplier.id, enabled: supplierReload.enabled, storedKeyPreserved: supplierReload.has_key === supplier.has_key })

  stage = 'disabled refill rule save and reload'
  const rulesPath = '/admin/account-procurement/rules'
  const ruleList = await visit('/admin/account-procurement?tab=rules', rulesPath)
  const rule = ruleList.items.find(item => !item.enabled && !item.procurement_failover)
  assert.ok(rule, 'Seed a disabled refill rule with a test supplier and plan')
  await assertOff(page)
  await page.locator('article').filter({ hasText: rule.name }).first().getByRole('button', { name: '编辑规则', exact: true }).click()
  dialog = page.getByRole('dialog')
  const ruleName = `${rule.name.replace(/ - UI verified$/, '')} - UI verified`
  await dialog.getByLabel('规则名称', { exact: true }).fill(ruleName)
  const reserve = rule.reserve_target === 3 ? 4 : 3
  await dialog.getByLabel('未来健康 OAuth 账号目标', { exact: true }).fill(String(reserve))
  await assertOff(dialog)
  assert.ok((await dialog.innerText()).includes('IPv6 地址在实际交付时分配'))
  const ruleWrite = responseFor(`${rulesPath}/${rule.id}`, 'PUT')
  await dialog.getByRole('button', { name: '保存规则', exact: true }).click()
  await data(ruleWrite)
  await page.getByRole('button', { name: '添加规则', exact: true }).click({ trial: true })
  const ruleReload = (await reloadRead(rulesPath)).items.find(item => item.id === rule.id)
  assert.equal(ruleReload.name, ruleName)
  assert.equal(ruleReload.reserve_target, reserve)
  assert.equal(ruleReload.enabled, false)
  assert.equal(ruleReload.procurement_failover, false)
  await page.locator('article').filter({ hasText: ruleName }).first().getByRole('button', { name: '编辑规则', exact: true }).click()
  dialog = page.getByRole('dialog')
  assert.equal(await dialog.getByLabel('未来健康 OAuth 账号目标', { exact: true }).inputValue(), String(reserve))
  await dialog.getByRole('button', { name: '保存规则', exact: true }).scrollIntoViewIfNeeded()
  await screenshot('rule-saved')
  await page.keyboard.press('Escape')
  results.push({ check: stage, id: rule.id, reserve, enabled: ruleReload.enabled })

  stage = 'disabled procurement and empty orders'
  await page.goto(`${base}/admin/account-procurement?tab=purchase`, { waitUntil: 'networkidle' })
  await assertOff(page)
  assert.equal(await page.getByRole('button', { name: '确认采购 1 个账号', exact: true }).isDisabled(), true)
  await page.getByRole('button', { name: '确认采购 1 个账号', exact: true }).scrollIntoViewIfNeeded()
  await screenshot('purchase-disabled')
  const orders = await visit('/admin/account-procurement?tab=orders', '/admin/account-procurement/orders')
  assert.equal(orders.items?.length ?? 0, 0)
  results.push({ check: stage, orderCount: 0 })
  assert.deepEqual(forbidden, [])
  assert.deepEqual(errors, [])
  console.log(JSON.stringify({ results, forbiddenRequests: forbidden, browserErrors: errors, screenshots: output }, null, 2))
} catch (error) {
  if (page && !page.isClosed()) await page.screenshot({ path: resolve(output, 'failure.png') }).catch(() => {})
  console.error(JSON.stringify({ stage, error: String(error), browserErrors: errors, forbiddenRequests: forbidden, visibleText: page && !page.isClosed() ? (await page.locator('body').innerText()).slice(-2400) : '' }, null, 2))
  process.exitCode = 1
} finally {
  await browser.close()
}
