/// <reference lib="dom" />
import AxeBuilder from '@axe-core/playwright'
import { expect, request, test, type Page } from '@playwright/test'

// One flow through the real server and ArgoCD (see test/e2e, TestE2EUI): log in
// with the admin token, look around, adopt a cluster and release it, install an
// addon from the form, wait for it, uninstall it, log out. axe checks each main
// page on the way.

const cluster = process.env.RM_E2E_CLUSTER ?? ''
// The admin token of the server.
const token = process.env.RM_E2E_TOKEN ?? ''
const addon = process.env.RM_E2E_ADDON ?? 'podinfo-ui'
// An ArgoCD cluster record that someone else made, with the label env=test.
const adopt = process.env.RM_E2E_ADOPT ?? ''
const field = process.env.RM_E2E_FIELD ?? 'replicaCount'
const fieldValue = '2'

const OPERATION_TIMEOUT = 5 * 60 * 1000
const HEALTH_TIMEOUT = 5 * 60 * 1000
const AXE_TAGS = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa']

// settled waits until no part of the page still loads, and until the fades and
// transitions that run now have ended. A dialog that fades in, or a button that
// was enabled just now, has a low contrast only until then.
async function settled(page: Page) {
  await expect(page.locator('[aria-busy="true"]')).toHaveCount(0)
  await page.evaluate(async () => {
    const ending = document
      .getAnimations()
      .filter((a) => a.effect?.getComputedTiming().endTime !== Infinity)
    await Promise.allSettled(ending.map((a) => a.finished))
  })
}

// checkA11y runs axe on the page as it is now. A serious or critical finding
// fails the test at the end, so one run lists the findings of every page.
async function checkA11y(page: Page, name: string) {
  await settled(page)
  const results = await new AxeBuilder({ page }).withTags(AXE_TAGS).analyze()
  const bad = results.violations.filter((v) => v.impact === 'serious' || v.impact === 'critical')
  for (const v of bad) {
    console.log(`axe ${name}: ${v.impact} ${v.id}: ${v.help} (${v.helpUrl})`)
    for (const n of v.nodes) {
      console.log(`  ${n.target.join(' ')}`)
      if (n.failureSummary) console.log(`    ${n.failureSummary.replace(/\n/g, '\n    ')}`)
    }
  }
  console.log(
    `axe ${name}: ${results.violations.length} findings, ${bad.length} serious or critical`,
  )
  expect
    .soft(
      bad.map((v) => `${v.impact} ${v.id}`),
      `axe findings on ${name}`,
    )
    .toEqual([])
}

const header = (page: Page) => page.getByRole('main').locator('header')

// waitForOperation waits on the Operation page until the Operation ends,
// and fails with its message when it did not succeed.
async function waitForOperation(page: Page, kind: string) {
  // The write answers at once; when no Operation page opens, the page shows why.
  await page.waitForURL(/\/operations\/[^/?]+$/, { timeout: 60 * 1000 }).catch(async (err) => {
    const alerts = await page.getByRole('alert').allTextContents()
    throw new Error(`no ${kind} Operation page opened: ${alerts.join(' | ') || 'no alert'}`, {
      cause: err,
    })
  })
  await expect(header(page).getByRole('heading', { level: 1 })).toHaveText(kind)
  const final = header(page).getByText(/^(Succeeded|Failed|Superseded)$/)
  await expect(final).toBeVisible({ timeout: OPERATION_TIMEOUT })
  const state = await final.textContent()
  if (state !== 'Succeeded') {
    const message = await page
      .getByTestId('message')
      .textContent({ timeout: 1000 })
      .catch(() => '')
    throw new Error(`the ${kind} Operation ended ${state}: ${message}`)
  }
}

test('log in, adopt, release, install, uninstall and log out', async ({ page, baseURL }) => {
  expect(cluster, 'RM_E2E_CLUSTER names the target cluster').not.toBe('')
  expect(token, 'RM_E2E_TOKEN is the admin token').not.toBe('')
  expect(adopt, 'RM_E2E_ADOPT names the record to adopt').not.toBe('')

  await test.step('log in with the token', async () => {
    await page.goto('/')
    await page.waitForURL((u) => u.pathname === '/login')
    const input = page.getByLabel('Token', { exact: true })
    const submit = page.getByRole('button', { name: 'Log in', exact: true })
    await checkA11y(page, 'Login')
    await input.fill('not-the-admin-token')
    await submit.click()
    await expect(page.getByRole('alert')).toHaveText('This token is not valid.')
    await input.fill(token)
    await submit.click()
    await expect(page.getByRole('heading', { level: 1, name: 'Overview' })).toBeVisible()
    expect(new URL(page.url()).pathname).toBe('/')
  })

  await test.step('Overview shows the stat cards', async () => {
    const main = page.getByRole('main')
    for (const title of ['Clusters', 'Instances', 'Running operations', 'Failed in 24 hours']) {
      await expect(main.getByText(title, { exact: true })).toBeVisible()
    }
    await expect(page.getByRole('region', { name: 'Recent operations' })).toBeVisible()
    await checkA11y(page, 'Overview')
  })

  const nav = page.getByRole('navigation', { name: 'Main' })

  await test.step('the admin catalog lists the addon', async () => {
    await nav.getByRole('link', { name: 'Catalog' }).click()
    await expect(page.getByRole('heading', { level: 1, name: 'Catalog' })).toBeVisible()
    await expect(page.getByRole('link', { name: addon, exact: true })).toBeVisible()
    await checkA11y(page, 'Admin addons')
  })

  await test.step('the events page shows the webhooks, and its dialog opens', async () => {
    await nav.getByRole('link', { name: 'Events' }).click()
    await expect(page.getByRole('heading', { level: 1, name: 'Events' })).toBeVisible()
    await checkA11y(page, 'Events')
    await page.getByRole('button', { name: 'Add webhook' }).click()
    const dialog = page.getByRole('dialog', { name: 'Add webhook' })
    await dialog.getByRole('button', { name: 'Make one' }).click()
    await dialog.getByLabel('Only these').check()
    await checkA11y(page, 'Add webhook')
    await dialog.getByRole('button', { name: 'Cancel' }).click()
    await expect(dialog).toBeHidden()
  })

  await test.step('the adopt page opens from an ArgoCD instance', async () => {
    await nav.getByRole('link', { name: 'ArgoCD' }).click()
    await page
      .getByRole('link', { name: /^Adopt clusters of / })
      .first()
      .click()
    await expect(page.getByRole('heading', { level: 1, name: 'Adopt clusters' })).toBeVisible()
    await expect(page.getByLabel('ArgoCD instance', { exact: true })).not.toHaveValue('')
    await expect(page.getByRole('searchbox', { name: 'Filter records' })).toBeVisible()
    await checkA11y(page, 'Adopt clusters')
  })

  await test.step('adopt a record, with a preview', async () => {
    const records = page.getByRole('table', { name: 'Clusters to adopt' })
    const open = records.getByRole('button', { name: `Adopt ${adopt}`, exact: true })
    await open.click()
    const dialog = page.getByRole('dialog', { name: `Adopt ${adopt}` })
    await expect(dialog).toBeVisible()
    const confirm = dialog.getByRole('button', { name: 'Adopt', exact: true })
    await expect(confirm).toBeDisabled()
    // The label env comes from the record.
    await dialog.getByRole('button', { name: 'Add label', exact: true }).click()
    await dialog.getByLabel('Label key 1', { exact: true }).fill('provider')
    await dialog.getByLabel('Label value 1', { exact: true }).fill('kind')
    await dialog.getByRole('button', { name: 'Preview', exact: true }).click()
    const preview = dialog.getByRole('region', { name: 'Preview', exact: true })
    await expect(preview).toContainText('env=test')
    await expect(preview).toContainText('provider=kind')
    await expect(preview).toContainText(`addons-${adopt}`)
    await expect(preview).toContainText('Adopt creates it.')
    await expect(confirm).toBeEnabled()
    await checkA11y(page, 'Adopt form')
    await confirm.click()
    const link = page.getByRole('status').getByRole('link', { name: `Open ${adopt}`, exact: true })
    await expect(link).toBeVisible()
    await expect(open).toHaveCount(0)
    await link.click()
  })

  await test.step('release the adopted cluster', async () => {
    await expect(page.getByRole('heading', { level: 1, name: adopt })).toBeVisible()
    const head = header(page)
    await expect(head.getByText('Ready', { exact: true })).toBeVisible()
    await expect(head.getByText('Adopted', { exact: true })).toBeVisible()
    await expect(head.getByRole('button', { name: 'Rotate token' })).toHaveCount(0)
    await expect(head.getByRole('button', { name: 'Offboard' })).toHaveCount(0)
    await checkA11y(page, 'Adopted cluster')
    await head.getByRole('button', { name: 'Release', exact: true }).click()
    const dialog = page.getByRole('dialog', { name: 'Release cluster' })
    await dialog.getByLabel(`Type ${adopt} to confirm`).fill(adopt)
    await checkA11y(page, 'Release dialog')
    await dialog.getByRole('button', { name: 'Release cluster', exact: true }).click()
    await waitForOperation(page, 'offboard')
  })

  await test.step('open the cluster', async () => {
    await nav.getByRole('link', { name: 'Clusters', exact: true }).click()
    await expect(page.getByRole('heading', { level: 1, name: 'Clusters' })).toBeVisible()
    const link = page.getByRole('link', { name: cluster, exact: true })
    await expect(link).toBeVisible()
    await checkA11y(page, 'Clusters')
    await link.click()
    await expect(page.getByRole('heading', { level: 1, name: cluster })).toBeVisible()
    await expect(header(page).getByText('Ready', { exact: true })).toBeVisible()
    await expect(header(page).getByRole('button', { name: 'Rotate token' })).toBeVisible()
    await checkA11y(page, 'Cluster')
  })

  await test.step('install from the form, with a preview', async () => {
    await page.getByRole('link', { name: 'Install', exact: true }).click()
    await expect(page.getByRole('heading', { level: 1, name: 'Install' })).toBeVisible()
    await page.getByLabel('Addon', { exact: true }).selectOption(addon)
    // The version the catalog marks default is picked for a new install.
    const versions = page.getByRole('radiogroup', { name: 'Version' })
    const preferred = versions.getByRole('radio', { name: /Default/ })
    await expect(preferred).toHaveCount(1)
    await expect(preferred).toBeChecked()
    await page.getByLabel(field, { exact: true }).fill(fieldValue)

    await page.getByRole('button', { name: 'Preview', exact: true }).click()
    const application = page.getByRole('region', { name: 'Application', exact: true })
    await expect(application).toContainText(`name: ${cluster}-${addon}`)
    await expect(application).toContainText(`${field}: ${fieldValue}`)
    await expect(page.getByRole('region', { name: 'Merged values', exact: true })).toContainText(
      `${field}: ${fieldValue}`,
    )
    await checkA11y(page, 'Install')

    await page.getByRole('button', { name: 'Install', exact: true }).click()
    await waitForOperation(page, 'install')
    await checkA11y(page, 'Operation')
  })

  await test.step('the instance becomes healthy', async () => {
    await page.getByRole('main').getByRole('link', { name: cluster, exact: true }).click()
    await expect(page.getByRole('heading', { level: 1, name: cluster })).toBeVisible()
    const row = page
      .getByRole('table', { name: 'Instances' })
      .getByRole('row')
      .filter({ has: page.getByRole('link', { name: addon, exact: true }) })
    // The list polls every 10 s; ArgoCD reports health after the sync.
    await expect(row.getByText('Healthy', { exact: true })).toBeVisible({
      timeout: HEALTH_TIMEOUT,
    })
    await row.getByRole('link', { name: addon, exact: true }).click()
    await expect(page.getByRole('heading', { level: 1, name: addon })).toBeVisible()
    await expect(page.getByLabel(field, { exact: true })).toHaveValue(fieldValue)
  })

  await test.step('uninstall through the dialog', async () => {
    await page
      .getByRole('navigation', { name: 'Breadcrumb' })
      .getByRole('link', { name: cluster, exact: true })
      .click()
    await page.getByRole('button', { name: `Uninstall ${addon}`, exact: true }).click()
    const dialog = page.getByRole('dialog', { name: `Uninstall ${addon}` })
    await expect(dialog).toBeVisible()
    const confirm = dialog.getByRole('button', { name: 'Uninstall', exact: true })
    await expect(confirm).toBeEnabled()
    await confirm.click()
    await waitForOperation(page, 'uninstall')
  })

  await test.step('log out', async () => {
    const session = (await page.context().cookies()).find((c) => c.name.endsWith('rm_session'))
    expect(session, 'a session cookie after the login').toBeDefined()
    const logout = page.waitForResponse(
      (r) => new URL(r.url()).pathname === '/auth/logout' && r.request().method() === 'POST',
    )
    await page.getByRole('button', { name: 'Log out' }).click()
    expect((await logout).status()).toBe(204)
    await page.waitForURL((u) => u.pathname === '/login')
    await expect(page.getByLabel('Token', { exact: true })).toBeVisible()
    // The old session no longer works.
    const api = await request.newContext({
      baseURL,
      extraHTTPHeaders: { Cookie: `${session!.name}=${session!.value}` },
    })
    expect((await api.get('/v1/me')).status()).toBe(401)
    await api.dispose()
  })
})
