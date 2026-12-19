// Fails when a link or a redirect in the generated site points at a page or a
// section that does not exist.
import { globSync, readFileSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { docsRedirects } from '../layers/site/docs-redirects.ts'

const output = fileURLToPath(new URL('../site/.output/public/', import.meta.url))
const sections = new Map<string, Set<string>>()
const forwarding = new Set<string>()
const links: { page: string, target: string }[] = []

for (const file of globSync('{index,docs,docs/**/*}.html', { cwd: output })) {
  const page = `/${file.replace(/(^|\/)index\.html$/, '').replace(/\.html$/, '')}`
  const html = readFileSync(output + file, 'utf8')
  if (html.includes('http-equiv="refresh"')) {
    forwarding.add(page)
    continue
  }
  sections.set(page, new Set([...html.matchAll(/\sid="([^"]+)"/g)].map(match => match[1]!)))
  for (const match of html.matchAll(/<a\b[^>]*\shref="([^"]+)"/g)) {
    links.push({ page, target: match[1]! })
  }
}

const problems = new Set<string>()

function check(page: string, target: string) {
  const { pathname, hash } = new URL(target, `https://relic.build${page}`)
  const path = pathname.replace(/\/$/, '')
  if (forwarding.has(path)) {
    return
  }
  const found = sections.get(path)
  if (!found) {
    problems.add(`${page}: ${target}: no such page`)
  } else if (hash && !found.has(decodeURIComponent(hash.slice(1)))) {
    problems.add(`${page}: ${target}: no such section`)
  }
}

for (const { page, target } of links) {
  if (target.startsWith('/docs') || target.startsWith('#')) {
    check(page, target)
  }
}
for (const [from, to] of Object.entries(docsRedirects)) {
  if (sections.has(from)) {
    problems.add(`${from}: redirected, but the page exists`)
  }
  check(from, to)
}

if (sections.size < 10 || links.length < 100) {
  problems.add(`found only ${sections.size} pages and ${links.length} links in ${output}`)
}
if (problems.size > 0) {
  console.error([...problems].join('\n'))
  process.exit(1)
}
console.log(`docs links: ${links.length} links on ${sections.size} pages and ${Object.keys(docsRedirects).length} redirects`)
