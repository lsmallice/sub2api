import { mkdir } from 'node:fs/promises'
import { resolve } from 'node:path'

const { chromium } = await import(process.env.PLAYWRIGHT_MODULE || 'playwright')
const base = process.env.BETA_PREVIEW_URL || 'http://127.0.0.1:4339'
const output = resolve(process.env.BETA_SCREENSHOT_DIR || '/tmp/sub2api-beta-ui')
if (!/^http:\/\/127\.0\.0\.1:\d+$/.test(base)) throw new Error('Only local preview URLs are supported')
await mkdir(output, { recursive: true })
const browser = await chromium.launch({ headless: true })
const results = []
try {
  for (const width of [1440, 393]) {
    const page = await browser.newPage({ viewport: { width, height: 900 }, locale: 'zh-CN' })
    const errors = []
    const mutations = []
    page.on('pageerror', error => errors.push(error.message))
    page.on('request', request => {
      if (!['GET', 'HEAD', 'OPTIONS'].includes(request.method()) && /\/api\/v1\/admin\/account-(operations|suppliers|procurement)(\/|\?|$)/.test(request.url())) mutations.push(`${request.method()} ${request.url()}`)
    })
    await page.goto(`${base}/__preview/admin`, { waitUntil: 'networkidle' })
    for (const [name, route, ready] of [
      ['health', '/admin/ops-automation/health', '健康状态观察'],
      ['suppliers', '/admin/upstream-monitor?tab=suppliers', '添加供应商'],
      ['rules', '/admin/account-procurement?tab=rules', '添加规则'],
      ['purchase', '/admin/account-procurement?tab=purchase', '确认采购 1 个账号'],
      ['orders', '/admin/account-procurement?tab=orders', '解除需求阻塞'],
      ['budgets', '/admin/account-procurement?tab=budgets', '共享钱包预算'],
    ]) {
      await page.goto(`${base}${route}`, { waitUntil: 'networkidle' })
      await page.getByText(ready, { exact: true }).first().waitFor()
      const overflow = await page.evaluate(() => document.documentElement.scrollWidth > innerWidth + 1)
      if (overflow) throw new Error(`${name} overflows at ${width}px`)
      await page.screenshot({ path: resolve(output, `${name}-${width}.png`), fullPage: true })
      if (name === 'health') {
        const reachable = async (button, label) => {
          await button.scrollIntoViewIfNeeded()
          const bounds = await button.boundingBox()
          if (!bounds || bounds.x < 0 || bounds.x + bounds.width > width + 1 || bounds.y < 0 || bounds.y + bounds.height > 901) throw new Error(`Health ${label} is not reachable at ${width}px`)
          await button.click({ trial: true })
          return bounds
        }
        const save = page.getByRole('button', { name: '保存健康与兜底配置', exact: true })
        const saveBounds = await reachable(save, 'save')
        const innerScroll = await save.evaluate(element => {
          for (let parent = element.parentElement; parent; parent = parent.parentElement) {
            if (['auto', 'scroll'].includes(getComputedStyle(parent).overflowY) && parent.scrollHeight > parent.clientHeight) return { top: parent.scrollTop, tag: parent.tagName, height: parent.clientHeight }
          }
          return null
        })
        if (width === 393 && (!innerScroll || innerScroll.top <= 0)) throw new Error('Mobile health verification did not scroll the app content container')
        await page.screenshot({ path: resolve(output, `health-save-${width}.png`) })
        const unverified = page.locator('article').filter({ hasText: '#902' })
        if (!(await unverified.getByRole('button', { name: '核验并恢复', exact: true }).isDisabled())) throw new Error('Unverified recovery must stay disabled')
        const verified = page.locator('article').filter({ hasText: '#904' })
        const testBounds = await reachable(verified.getByRole('button', { name: '验证账号', exact: true }), 'test')
        const recover = verified.getByRole('button', { name: '核验并恢复', exact: true })
        const recoveryBounds = await reachable(recover, 'recovery')
        await page.screenshot({ path: resolve(output, `health-recovery-${width}.png`) })
        await recover.click()
        const confirm = page.getByRole('button', { name: '确认恢复', exact: true })
        if (!(await confirm.isDisabled())) throw new Error('Recovery must require confirmation')
        await page.getByRole('checkbox', { name: '确认核验此账号并尝试恢复', exact: true }).click()
        const confirmBounds = await reachable(confirm, 'recovery confirmation')
        await page.screenshot({ path: resolve(output, `health-recovery-dialog-${width}.png`) })
        await page.keyboard.press('Escape')
        results.push({ check: 'health inner scroll and explicit recovery confirmation', width, innerScroll, saveBounds, testBounds, recoveryBounds, confirmBounds })
      }
      if (name === 'suppliers' || name === 'rules' || name === 'orders') {
        const opener = name === 'suppliers' ? '添加供应商' : name === 'rules' ? '添加规则' : '解除需求阻塞'
        const action = name === 'suppliers' ? '保存供应商' : name === 'rules' ? '保存规则' : '确认解除阻塞'
        await page.getByRole('button', { name: opener, exact: true }).first().click()
        const button = page.getByRole('button', { name: action, exact: true })
        await button.scrollIntoViewIfNeeded()
        const bounds = await button.boundingBox()
        if (!bounds || bounds.x < 0 || bounds.x + bounds.width > width + 1 || bounds.y < 0 || bounds.y + bounds.height > 901) throw new Error(`${name} confirm/save is not reachable at ${width}px`)
        if (name === 'orders' && !(await button.isDisabled())) throw new Error('Unblock must require confirmation')
        await page.screenshot({ path: resolve(output, `${name}-dialog-${width}.png`) })
        await page.keyboard.press('Escape')
      }
      if (name === 'purchase' && !(await page.getByRole('button', { name: ready, exact: true }).isDisabled())) throw new Error('Default-off purchase gate failed')
      results.push({ route, width, overflow })
    }
    if (errors.length) throw new Error(`Browser errors at ${width}px: ${errors.join('; ')}`)
    if (mutations.length) throw new Error(`Read-only smoke unexpectedly submitted mutations: ${mutations.join('; ')}`)
    await page.close()
  }
  console.log(JSON.stringify({ results, screenshots: output }, null, 2))
} finally {
  await browser.close()
}
