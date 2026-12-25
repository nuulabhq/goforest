// Compile standalone application code and execute the tests printed in the guides.
// Use separate packages so chapters may reuse example names and helper types.
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve, relative } from 'node:path'
import { marked } from 'marked'

const root = resolve(import.meta.dirname, '../..')
const content = join(root, 'docs/content')
const released = process.argv.includes('--release')
const { version } = JSON.parse(readFileSync(join(root, 'docs/package.json'), 'utf8'))
const work = mkdtempSync(join(released ? tmpdir() : root, '.forest-chapters-'))
const cwd = released ? work : root
const options = { cwd, stdio: 'inherit', env: { ...process.env, GOWORK: 'off' } }
const packages = []
let tests = 0
try {
  for (const file of readdirSync(content, { recursive: true }).filter(f => f.endsWith('.md')).sort()) {
    const source = readFileSync(join(content, file), 'utf8')
    let examples = 0
    marked.walkTokens(marked.lexer(source), token => {
      if (token.type !== 'code' || token.lang !== 'go' || !/^package \w+/m.test(token.text)) return
      // Always compile checkout examples locally. Only omit examples explicitly
      // marked newer than the precise tag being tested. Expires on the next tag.
      if (released && token.text.startsWith(`// Requires Forest after v${version}.\n`)) {
        console.log('Checkout-only example, newer than v' + version + ' in ' + file)
        return
      }
      const test = /^func Test\w+\(/m.test(token.text)
      if (!file.includes('/')) {
        // Learn builds incrementally, Troubleshooting deliberately fails,
        // and Compatibility uses a separate Redis emulator dependency.
        if (['17-learn.md', '18-troubleshooting.md', '20-compatibility.md'].includes(file) && test) return
        if (/^package main$/m.test(token.text)) return // launched by guides.mjs
      }
      if (test) tests++
      const dir = join(work, file.slice(0, -3), String(++examples))
      mkdirSync(dir, { recursive: true })
      // This chapter explicitly saves its second file beside the first.
      if (file === 'getting-started/04-router-migration.md' && test) {
        writeFileSync(join(dir, 'guide.go'), readFileSync(join(dir, '../1/guide.go')))
      }
      writeFileSync(join(dir, test ? 'guide_test.go' : 'guide.go'), token.text + '\n')
      packages.push('./' + relative(cwd, dir))
    })
    if (file.includes('/')) {
      assert.match(source, /^# [^\n]+\n\n[^#\n]+\n\n/, file + ' needs a title and summary')
      assert.ok((source.match(/^## /gm) || []).length >= 2, file + ' needs a chapter outline')
    }
  }
  assert.ok(tests && packages.length > tests, 'Expected both application examples and tests')
  if (released) {
    execFileSync('go', ['mod', 'init', 'example.org/forest-guides'], options)
    execFileSync('go', ['get', 'github.com/nuulabhq/goforest@v' + version], options)
    execFileSync('go', ['mod', 'tidy'], options)
  }
  execFileSync('go', ['test', '-v', '-mod=readonly', '-count=1', '-timeout=60s', ...packages], options)
  console.log(`Compiled ${packages.length - tests} application examples and checked ${tests} Go tests. See the log for skipped integrations.`)
} finally {
  rmSync(work, { recursive: true, force: true })
}
