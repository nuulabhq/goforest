// Run from docs/ with an optional path to another copy of content/.
import { readdirSync, readFileSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { marked } from 'marked'

const root = resolve(process.argv[2] ?? join(import.meta.dirname, '../content'))
const files = readdirSync(root, { recursive: true }).filter(f => f.endsWith('.md')).sort()
const chapters = files.filter(f => f.includes('/'))
const metrics = {
  guides: files.length - chapters.length, chapters: chapters.length,
  withGo: 0, startsWithGoTest: 0, onlyGoTests: 0, applicationPackages: 0,
  withApplicationPackage: 0, withGoTest: 0, withShell: 0, withDiagram: 0,
}
const testFirst = []
for (const file of chapters) {
  const blocks = []
  marked.walkTokens(marked.lexer(readFileSync(join(root, file), 'utf8')), token => {
    if (token.type === 'code') blocks.push(token)
  })
  const go = blocks.filter(t => t.lang === 'go')
  const test = t => /^func Test\w+\(/m.test(t.text)
  const apps = go.filter(t => /^package \w+/m.test(t.text) && !test(t))
  if (go.length) {
    metrics.withGo++
    if (test(go[0])) testFirst.push(file)
    if (go.every(test)) metrics.onlyGoTests++
    if (go.some(test)) metrics.withGoTest++
    if (apps.length) metrics.withApplicationPackage++
    metrics.applicationPackages += apps.length
  }
  if (blocks.some(t => /^(sh|bash|shell)$/.test(t.lang))) metrics.withShell++
  if (blocks.some(t => t.lang === 'mermaid')) metrics.withDiagram++
}
metrics.startsWithGoTest = testFirst.length
console.log(JSON.stringify({ ...metrics, testFirst }, null, 2))
