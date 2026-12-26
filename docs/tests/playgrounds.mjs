// From docs/, run node --experimental-strip-types tests/playgrounds.mjs.
// Add --write to refresh the checked-in previews after changing Forest.
import { checkEditorMCP } from './editor-mcp.mjs'
import { breakerProgram, pricingProgram } from '../app/lib/playgrounds/simulations.ts'
import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'
import { cliCommand, cliSetup, defaultProject, greeting, greetingPath, scaffoldFile, starterOptions } from '../app/lib/playgrounds/cli.ts'
import { boundArgs, dialects, ormProgram, queryModes } from '../app/lib/playgrounds/orm.ts'
import { publishedStarters } from '../shared/quickstart.ts'

const root = resolve(import.meta.dirname, '../..')
const work = mkdtempSync(join(tmpdir(), 'forest-playgrounds-'))
const env = { ...process.env, GOWORK: 'off' }
const go = (args, cwd = root) => execFileSync('go', args, { cwd, env, encoding: 'utf8' })
const read = path => readFileSync(path, 'utf8')
const results = {}

async function checkServer(dir, starter) {
  // Use an ephemeral port so this also works beside a running development app.
  const probe = createServer().listen(0, '127.0.0.1')
  await once(probe, 'listening')
  const port = probe.address().port
  await new Promise(resolve => probe.close(resolve))
  const binary = join(dir, 'server')
  go(['build', '-mod=readonly', '-o', binary, '.'], dir)
  const server = spawn(binary, { cwd: dir, env: { ...env, PORT: String(port) }, stdio: 'inherit' })
  const exited = once(server, 'exit')
  const base = `http://127.0.0.1:${port}`
  const path = starter ? starter.check.split('http://127.0.0.1:8080')[1] : greetingPath
  try {
    let response
    for (let i = 0; i < 100 && server.exitCode === null; i++) {
      response = await fetch(base + path, { signal: AbortSignal.timeout(2000) }).catch(() => undefined)
      if (response) break
      await delay(50)
    }
    assert.equal(response?.status, 200, 'generated route failed at ' + path)
    if (starter?.id === 'minimal') {
      assert.equal(await response.text(), starter.expect)
      return
    }
    if (starter?.id === 'orders') {
      const page = await response.json()
      assert.deepEqual(page.items, [])
      assert.equal(page.total, 0)
      const created = await fetch(base + path, {
        method: 'POST', headers: { 'content-type': 'application/json' }, body: JSON.stringify({ name: 'Cedar' }),
      })
      assert.equal(created.status, 201)
      assert.deepEqual(await created.json(), { id: 1, name: 'Cedar' })
      return
    }
    assert.deepEqual(await response.json(), { message: greeting })
    for (const path of ['/openapi.json', '/docs', '/health']) {
      const res = await fetch(base + path, { signal: AbortSignal.timeout(2000) })
      assert.equal(res.status, 200, path)
      await res.text()
    }
  } finally {
    server.kill('SIGTERM')
    await exited
  }
}

async function checkPublishedStarters() {
  const stable = 'v' + JSON.parse(read(join(root, 'docs/package.json'))).version
  for (const starter of publishedStarters(stable)) {
    const dir = join(work, starter.id === 'minimal' ? 'cedar' : 'shop')
    // Execute the local source of the snippets, never commands returned by a server.
    const run = (step, cwd) => execFileSync('sh', ['-ec', step.command], { cwd, env, encoding: 'utf8' })
    const preview = run(starter.steps[0], work)
    if (starter.id === 'orders') {
      assert.match(preview, /WOULD REGISTER main.go/)
      assert.ok(!readdirSync(join(dir, 'modules')).includes('order'))
      run(starter.steps[1], dir)
    }
    assert.equal(go(['list', '-m', '-f', '{{.Version}}{{if .Replace}} (replaced){{end}}', 'github.com/nuulabhq/goforest'], dir).trim(), stable)
    await checkServer(dir, starter)
    console.log('Verified published starter', starter.id, stable)
  }
}

async function checkCLI() {
  const forest = join(work, 'forest')
  go(['build', '-mod=readonly', '-o', forest, './cmd/forest'])
  for (const [name, module] of [['../app', ''], ['app', 'module;echo'], ['bad app', ''], ['app', '/local']]) {
    assert.equal(cliCommand(name, module), '')
  }
  assert.deepEqual(starterOptions({
    database: ['sqlite', 'mysql'], orm: 'sql', auth: 'constructor', frontend: 'vue;echo', docker: 'false', password: 'ignore',
  }), starterOptions())
  assert.equal(cliCommand('trails', '', { orm: 'sql' }), 'forest new trails')
  assert.equal(cliCommand('trails', '', { database: 'sqlite', orm: 'invalid' }), 'forest new trails --database sqlite --orm forest')
  const custom = starterOptions({ database: 'postgres', orm: 'sql', auth: 'jwt', frontend: 'vue', docker: '1' })
  const command = cliCommand('trails', 'example.org/trails', custom)
  assert.equal(command, 'forest new trails --module example.org/trails --database postgres --orm sql --auth jwt --frontend vue --docker')
  assert.match(cliSetup(custom), /DATABASE_URL[\s\S]*pnpm build[\s\S]*go run \. migrate/)
  assert.match(cliSetup(custom, true), /docker compose run --rm app migrate\ndocker compose up$/)
  assert.doesNotMatch(cliSetup({ frontend: 'html' }), /DATABASE_URL|migrate|pnpm/)
  // Test the copyable command without reading credentials or saving custom files as fixtures.
  execFileSync(forest, command.split(' ').slice(1), { cwd: work, env })
  const paths = readdirSync(join(work, 'trails'))
  for (const file of ['database.go', 'auth.go', 'web', 'compose.yaml']) assert.ok(paths.includes(file), file)
  // Capture the CLI's real templates with distinct values for each substitution.
  function scaffold(project, modulePath) {
    const [bin, ...args] = cliCommand(project, modulePath).split(' ')
    assert.equal(bin, 'forest')
    execFileSync(forest, args, { cwd: work, env })
    const dir = join(work, project)
    const files = readdirSync(dir, { recursive: true, withFileTypes: true })
      .filter(entry => entry.isFile())
      .map(entry => join(entry.parentPath, entry.name).slice(dir.length + 1).replaceAll('\\', '/'))
      .sort()
    return Object.fromEntries(files.map(file => [file, read(join(dir, file))]))
  }
  const templates = scaffold('seed-api', 'example.org/team/sample')
  await checkEditorMCP(forest, root, join(work, 'seed-api'))
  for (const [path, content] of Object.entries(templates)) {
    templates[path] = content.replaceAll('example.org/team/sample', '{{MODULE}}')
      .replaceAll('seed-api', '{{PROJECT}}').replaceAll('SeedApi', '{{TITLE}}')
  }
  assert.equal(cliCommand(defaultProject, ''), 'forest new acme-api')
  for (const [name, modulePath] of [[defaultProject, ''], ['timber-api', 'example.com/team/forest']]) {
    const files = scaffold(name, modulePath)
    assert.equal(files['go.mod'].split('\n')[0], 'module ' + (modulePath || name))
    assert.deepEqual(Object.keys(files), Object.keys(templates))
    for (const [path, content] of Object.entries(files)) {
      assert.equal(scaffoldFile(templates[path], name, modulePath), content, path)
    }
    const dir = join(work, name)
    // Exercise this checkout even before its release is published.
    go(['mod', 'edit', '-replace=github.com/nuulabhq/goforest=' + root], dir)
    go(['mod', 'tidy'], dir)
    await checkServer(dir)
    console.log('Verified', cliCommand(name, modulePath))
  }
  results['cli-files.json'] = templates
}

function checkORM() {
  const source = join(work, 'preview.go')
  function run(program) {
    writeFileSync(source, program)
    return go(['run', '-mod=readonly', source]).trimEnd()
  }
  assert.equal(run(pricingProgram(12000, 8000, 2400, .05)), 'Cost $0.01948 · allowed true')
  assert.equal(run(pricingProgram(12000, 8000, 2400, .005)), 'Cost $0.01948 · allowed false')
  for (const retry of [true, false]) for (const fallback of [true, false]) {
    const rows = run(breakerProgram(3, retry, fallback)).split('\n')
    const opened = rows.findIndex(row => row.includes(' open '))
    assert.equal(opened, retry ? 1 : 2)
    assert.equal(rows.at(-1).includes('cached'), fallback)
  }
  console.log('Verified AI prices and circuit breaker settings')
  const registry = run(`package main
import (
	"fmt"
	"strings"
	"github.com/nuulabhq/goforest/orm"
)
func main() { fmt.Println(strings.Join(orm.SupportedDialects(), " ")) }
`)
  assert.deepEqual(Object.keys(dialects).sort(), registry.split(' ').sort())
  const previews = {}
  let count = 0
  for (const dialect of Object.keys(dialects)) {
    const modes = {}
    let ddl, args
    for (const mode of queryModes(dialect)) {
      // Compile and run the exact standalone program from the copy button.
      const limit = [5, 25, 100][count++ % 3]
      const output = run(ormProgram(dialect, mode, limit))
      const [sql, params, ...schema] = output.split('\n')
      assert.match(sql, /^SELECT /)
      assert.match(schema[0], /^CREATE TABLE /)
      ddl ??= schema.join('\n')
      args ??= params.replace(/\d+\]$/, '{{limit}}]')
      assert.equal([sql, boundArgs(args, limit), ddl].join('\n'), output)
      assert.ok(!Object.values(modes).includes(sql), dialect + ' did not render ' + mode)
      modes[mode] = sql
    }
    assert.ok(args.includes('{{limit}}'))
    previews[dialect] = { modes, args, ddl }
  }
  results['orm-output.json'] = previews
  console.log('Verified', count, 'Go programs across', Object.keys(previews).length, 'dialects')
}

try {
  await checkPublishedStarters()
  await checkCLI()
  checkORM()
  for (const [name, data] of Object.entries(results)) {
    const path = join(root, 'docs/app/lib/playgrounds', name)
    const rendered = JSON.stringify(data, null, 2) + '\n'
    if (process.argv.includes('--write')) writeFileSync(path, rendered)
    else assert.equal(read(path), rendered, name + ' changed. Review the output and regenerate with --write.')
  }
} finally {
  rmSync(work, { recursive: true, force: true })
}
