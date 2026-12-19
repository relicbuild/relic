// Without server rendering, a docs page arrives after the router has looked for
// the section in the address, so the first page scrolls to it once it is shown.
export default defineNuxtPlugin((nuxtApp) => {
  if (nuxtApp.payload.serverRendered) {
    return
  }
  nuxtApp.hooks.hookOnce('page:finish', () => {
    const { path, hash } = useRouter().currentRoute.value
    if (path.startsWith('/docs/') && hash) {
      requestAnimationFrame(() => document.getElementById(decodeURIComponent(hash.slice(1)))?.scrollIntoView())
    }
  })
})
