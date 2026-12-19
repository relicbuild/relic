import { copyFile, writeFile } from 'node:fs/promises'
import { join } from 'node:path'
import { docsRedirects } from '../layers/site/docs-redirects'

export default defineNuxtConfig({
  extends: ['../layers/site'],

  ssr: true,

  nitro: {
    prerender: {
      crawlLinks: true,
      routes: ['/', '/api-reference'],
      ignore: ['/openapi.json'],
      failOnError: true
    }
  },

  hooks: {
    async 'nitro:build:public-assets'(nitro) {
      await copyFile(
        new URL('../../api/apispec/relic.openapi.json', import.meta.url),
        join(nitro.options.output.publicDir, 'openapi.json')
      )
      await writeFile(
        join(nitro.options.output.publicDir, '_redirects'),
        Object.entries(docsRedirects).map(([from, to]) => `${from} ${to} 301\n`).join('')
      )
    }
  }
})
