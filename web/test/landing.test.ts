import { afterEach, describe, expect, it } from 'vitest'
import { mountSuspended } from '@nuxt/test-utils/runtime'
import Landing from '~~/layers/site/app/pages/index.vue'

describe('landing page', () => {
  afterEach(() => {
    useAppConfig().relic.dashboard = true
  })

  it.each([
    { name: 'a server shows how to connect to it', dashboard: true, install: false, want: 'relic auth login ' },
    { name: 'relic.build shows how to install Relic', dashboard: false, install: true, want: 'curl -fsSL https://relic.build/install.sh | sh' }
  ])('$name', async ({ dashboard, install, want }) => {
    useAppConfig().relic.dashboard = dashboard

    const page = await mountSuspended(Landing, { route: '/' })

    expect(page.findAll('[role="tab"]').some(tab => tab.text() === 'install')).toBe(install)
    expect(page.find('code').text()).toContain(want)
  })
})
