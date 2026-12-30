import type { Ref } from 'vue'

type ParameterValue = string | number | boolean

const pendingParameters = new Map<string, string | undefined>()

function parsedParameter<T extends ParameterValue>(text: unknown, fallback: T): T {
  if (typeof text !== 'string' || text === '') {
    return fallback
  }
  if (typeof fallback === 'number') {
    return (/^\d{1,9}$/.test(text) ? Number(text) : fallback) as T
  }
  return (typeof fallback === 'boolean' ? text === 'true' : text) as T
}

// useAddressParameter is a ref kept in the page's address as the query parameter name, left out while it is fallback.
export function useAddressParameter(name: string, fallback: string): Ref<string>
export function useAddressParameter(name: string, fallback: number): Ref<number>
export function useAddressParameter(name: string, fallback: boolean): Ref<boolean>
export function useAddressParameter<T extends ParameterValue>(name: string, fallback: T): Ref<T>
export function useAddressParameter<T extends ParameterValue>(name: string, fallback: T): Ref<T> {
  const router = useRouter()
  const path = router.currentRoute.value.path
  const value = ref(parsedParameter(router.currentRoute.value.query[name], fallback)) as Ref<T>

  watch(value, (next) => {
    pendingParameters.set(name, next === fallback ? undefined : String(next))
    if (pendingParameters.size > 1) {
      return
    }
    nextTick(() => {
      const changes = Object.fromEntries(pendingParameters)
      pendingParameters.clear()
      const { path: currentPath, query } = router.currentRoute.value
      if (currentPath === path && Object.entries(changes).some(([key, text]) => (query[key] ?? undefined) !== text)) {
        router.replace({ query: { ...query, ...changes } })
      }
    })
  })
  watch(() => router.currentRoute.value, (route) => {
    if (route.path === path && !pendingParameters.has(name)) {
      value.value = parsedParameter(route.query[name], fallback)
    }
  })
  return value
}
