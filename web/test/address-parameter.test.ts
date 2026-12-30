import { describe, expect, it, vi } from 'vitest'
import { effectScope, nextTick } from 'vue'
import { flushPromises } from '@vue/test-utils'

async function settle() {
  await nextTick()
  await flushPromises()
}

describe('useAddressParameter', () => {
  it('keeps filters in the address and reads them back', async () => {
    const router = useRouter()
    await router.replace({ path: '/login', query: { redirect: '/x', page: '3', kev: 'true', size: 'many' } })
    const scope = effectScope()
    const { search, page, kev, size } = scope.run(() => ({
      search: useAddressParameter('search', ''),
      page: useAddressParameter('page', 1),
      kev: useAddressParameter('kev', false),
      size: useAddressParameter('size', 50)
    }))!
    expect([search.value, page.value, kev.value, size.value]).toEqual(['', 3, true, 50])

    search.value = 'npm'
    page.value = 1
    kev.value = false
    await vi.waitFor(() => expect(router.currentRoute.value.query).toEqual({ redirect: '/x', size: 'many', search: 'npm' }))

    await router.replace({ path: '/login', query: { search: 'maven', page: '2' } })
    await vi.waitFor(() => expect([search.value, page.value]).toEqual(['maven', 2]))
    scope.stop()
  })

  it('leaves the address of another page alone', async () => {
    const router = useRouter()
    await router.replace({ path: '/login' })
    const scope = effectScope()
    const search = scope.run(() => useAddressParameter('search', ''))!
    await router.replace({ path: '/docs' })
    search.value = 'npm'
    await settle()
    expect(router.currentRoute.value.query).toEqual({})
    scope.stop()
  })
})
