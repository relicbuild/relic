import { expect, test } from '@playwright/test'

test.use({ storageState: { cookies: [], origins: [] } })

test('the docs show the address of the server they are served from', async ({ page, baseURL }) => {
  await page.goto('/docs/reference/api')
  const origin = new URL(baseURL!).origin
  const block = page.locator('pre').filter({ hasText: '/api/v1/repositories' }).first()
  await expect(block).toContainText(`${origin}/api/v1/repositories`)
  await expect(page.locator('main')).not.toContainText('relic.example.com')
})

test('the landing page shows the server address and a sign-in button', async ({ page, baseURL }) => {
  await page.goto('/')
  await expect(page.getByRole('link', { name: 'Sign in' }).first()).toBeVisible()
  await page.getByRole('tab', { name: 'relic' }).click()
  await expect(page.getByText(`relic auth login ${new URL(baseURL!).origin}`)).toBeVisible()
})

test('a link to a docs section opens at that section', async ({ page }) => {
  await page.goto('/docs/guides/monitoring#relicdown')
  await expect(page.locator('#relicdown')).toBeInViewport()
})

test('the old address of a docs page opens the section it moved to', async ({ page }) => {
  await page.goto('/docs/guides/package-types/cargo')
  await expect(page).toHaveURL(/\/docs\/repositories\/other-languages#rust$/)
  await expect(page.locator('#rust')).toBeInViewport()
})

test('docs pages with long code words fit a phone', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  for (const path of ['/docs/repositories/containers-and-helm', '/docs/reference/cli']) {
    await page.goto(path)
    await expect(page.locator('h1')).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth), path).toBe(0)
  }
})
