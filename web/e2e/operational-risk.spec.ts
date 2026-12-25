import { expect, test } from '@playwright/test'
import { api, toast, unique } from './helpers'

const dump = {
  result: [{
    name: 'django',
    label: 'Django',
    identifiers: [{ type: 'purl', id: 'pkg:pypi/django' }],
    releases: [{ name: '4.2', eolFrom: '2026-04-30', isEol: true, isMaintained: false, latest: { name: '4.2.25' } }]
  }]
}

test('end-of-life data is imported, and a policy on end of life is saved', async ({ page, request }) => {
  const imported = await request.put('/api/v1/end-of-life-data', {
    data: JSON.stringify(dump),
    headers: { 'Authorization': `Basic ${Buffer.from('admin:password').toString('base64')}`, 'Content-Type': 'application/json' }
  })
  expect(imported.ok(), await imported.text()).toBeTruthy()

  await page.goto('/security/operational-risk')
  await expect(page.getByRole('heading', { name: 'Operational risk', exact: true })).toBeVisible()
  await expect(page.getByText(/End-of-life data: \d+ products/)).toBeVisible()

  const name = unique('eol')
  await page.goto('/security/policies')
  await page.getByRole('button', { name: 'New policy' }).click()
  const form = page.getByRole('dialog', { name: 'New policy' })
  await form.getByLabel('Name', { exact: true }).fill(name)
  await form.getByLabel('End of life').check()
  await form.getByRole('button', { name: 'Save' }).click()
  await toast(page, `Policy ${name} saved`)
  await expect(page.getByRole('row').filter({ hasText: name })).toContainText('end of life High+')
})

for (const { saved, kind, rule } of [
  { saved: 'an end-of-life rule without a minimum severity', kind: 'POLICY_KIND_SECURITY', rule: { endOfLife: true } },
  { saved: 'a misconfiguration rule without a minimum severity', kind: 'POLICY_KIND_SECURITY', rule: { misconfigurations: true } },
  { saved: 'the condition of a license rule', kind: 'POLICY_KIND_LICENSE', rule: { bannedLicenses: ['GPL-3.0-only'], condition: 'repository == "example"' } }
]) {
  test(`editing a policy's description keeps ${saved}`, async ({ page, request }) => {
    const name = unique('kept')
    await api(request, 'ScanService/PutPolicy', { policy: { name, kind, rules: [{ name: 'default', priority: 1, failBuild: true, ...rule }] } })

    await page.goto('/security/policies')
    await page.getByRole('row').filter({ hasText: name }).getByRole('button', { name: 'Edit' }).click()
    const form = page.getByRole('dialog', { name: `Edit ${name}` })
    await form.getByLabel('Description', { exact: true }).fill('Changed')
    await form.getByRole('button', { name: 'Save' }).click()
    await toast(page, `Policy ${name} saved`)

    const { policies } = await api(request, 'ScanService/ListPolicies')
    const policy = policies.find((p: { name: string }) => p.name === name)
    expect(policy.description).toBe('Changed')
    expect(policy.rules[0]).toMatchObject(rule)
    expect(policy.rules[0].minSeverity).toBeUndefined()
    await api(request, 'ScanService/DeletePolicy', { name })
  })
}
