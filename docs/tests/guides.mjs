// Run with node tests/guides.mjs from docs/. Only complete Go programs belong
// here. The tutorial's additional files and intermediate edits have Go tests.
import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { marked } from 'marked'

const root = resolve(import.meta.dirname, '../..')
const content = join(root, 'docs/content')
const work = mkdtempSync(join(tmpdir(), 'forest-guides-'))

const mcpGuide = 'ai-workflows-mcp/40-mcp-server.md'
const checks = {
  async [mcpGuide](_json, base, client) {
    const file = join(work, 'lookup.go')
    const binary = join(work, 'lookup')
    writeFileSync(file, client.replace('http://127.0.0.1:8080', base))
    execFileSync('go', ['build', '-mod=readonly', '-o', binary, file], { cwd: root })
    const lookup = slug => execFileSync(binary, [slug], { timeout: 15000, encoding: 'utf8', stdio: 'pipe' })
    const [found, result] = lookup('cedar').trim().split('\n')
    assert.equal(found, 'Found lookup_trail')
    assert.deepEqual(JSON.parse(result), { name: 'Cedar Loop', km: 4 })
    assert.throws(() => lookup('missing'), e => e.status === 1 && e.stderr.includes('unknown trail'))
  },

  async 'README.md'(json) {
    assert.equal(await json('/hello'), 'Hello, Forest!')
    await json('/missing', 404)
  },
  async '01-getting-started.md'(json) {
    assert.deepEqual(await json('/api/greetings/Gopher'), { message: 'Timber, Gopher!' })
    assert.deepEqual(await json('/api/greetings/Gopher?format=loud'), { message: 'TIMBER, Gopher!' })
    const spec = await json('/openapi.json')
    assert.ok(spec.paths['/api/greetings/{name}'].get)
    const short = await json('/api/greetings/A', 422)
    assert.equal(short.code, 'validation_error')
    assert.deepEqual(short.details[0], { field: 'name', rule: 'min', message: 'name must be at least 2 characters' })
    const quiet = await json('/api/greetings/Gopher?format=quiet', 422)
    assert.equal(quiet.details[0].rule, 'oneof')
    assert.equal(quiet.details[0].field, 'format')
  },

  async 'getting-started/01-install.md'(json) {
    assert.equal((await json('/health')).app, 'trail-check')
    assert.equal((await json('/ready')).status, 'ready')
    await json('/api/health', 404)
  },

  async 'http-controllers/11-http-engines.md'(json, base) {
    assert.deepEqual(await json('/trails/cedar'), { id: 'cedar' })
    const options = { method: 'POST', headers: { 'content-type': 'application/json' } }
    const body = JSON.stringify({ name: 'Cedar Loop' })
    assert.deepEqual(await json('/trails', 201, { ...options, body }), JSON.parse(body))
    await json('/trails', 400, { ...options, body: '{}' })
    await json('/trails', 400, { ...options, body: body + ' {}' })
    const res = await fetch(base + '/trails', {
      ...options, body: 'x'.repeat(65537), signal: AbortSignal.timeout(3000),
    })
    assert.equal(res.status, 413)
    await res.text()
  },

  async 'troubleshooting/02-http-failures.md'(json) {
    await json('/parks/cedar', 404)
    assert.equal((await json('/api/parks/c', 422)).details[0].rule, 'min')
    assert.equal(await json('/api/parks/cedar'), 'cedar')
  },

  async 'observability-benchmarks/04-observe.md'(json) {
    assert.equal((await json('/report?park=cedar')).park, 'cedar')
    await json('/report?park=pine', 404)
    const detail = await json('/api/observe/operations?name=report.lookup')
    assert.equal(detail.summary.count, 2)
    assert.equal(detail.summary.errors, 1)
    const trace = await json('/api/observe/executions/' + detail.errors[0].trace_id)
    assert.equal(trace.has_error, true)
    assert.ok(trace.spans.some(s => s.name === 'report.lookup'))
    await json('/api/observe/operations', 400)
    await json('/api/observe/operations?name=unknown', 404)
  },

  async '12-observability-benchmarks.md'(json) {
    // Request a named trace so we can verify the interceptor actually recorded it.
    const id = '0123456789abcdef0123456789abcdef'
    const page = await json('/api/traces', 200, {
      headers: { traceparent: `00-${id}-0123456789abcdef-01` },
    })
    assert.ok(Array.isArray(page.traces))
    const { traces } = await json('/api/traces')
    const recorded = traces.find(item => item.trace_id === id)
    assert.equal(recorded?.root.name, 'GET /api/traces')
    assert.equal((await json('/api/traces?limit=-1', 400)).error, 'invalid limit "-1"')
  },

  async '17-learn.md'(json) {
    // The first copyable, standalone main.go only exposes the list.
    assert.deepEqual(await json('/trails'), [])
  },
}

async function checkTrailApp(json) {
  const url = '/trails/cedar'
  const put = body => ({ method: 'PUT', headers: { 'Content-Type': 'application/json' }, body })
  const trail = { id: 'cedar', name: 'Cedar Loop', km: 4 }
  assert.deepEqual(await json('/trails'), [])
  assert.deepEqual(await json(url, 404), { code: 'not_found', message: 'trail cedar not found', status: 404 })
  assert.deepEqual(await json(url, 200, put('{"name":"Cedar Loop","km":4}')), trail)
  const bad = await json(url, 422, put('{"name":"C","km":4}'))
  assert.equal(bad.code, 'validation_error')
  assert.deepEqual(bad.details, [{ field: 'name', rule: 'min', message: 'name must be at least 3 characters' }])
  assert.equal((await json(url, 400, put('{"km":"four"}'))).code, 'bad_request')
  assert.deepEqual(await json(url), trail)
  assert.deepEqual(await json('/trails'), [trail])
  const spec = await json('/openapi.json')
  assert.equal(spec.paths['/trails/{id}'].put.parameters[0].name, 'id')
  assert.equal(spec.components.schemas.SaveTrail.properties.km.minimum, 1)
}

// Have Go bind an ephemeral socket itself. Forest logs the actual address on
// startup in either JSON or text. No port is reserved and released in between.
async function run(name, source, check, extra = [], dual = false) {
  const local = dual
    ? source.replaceAll(/Addr: "127\.0\.0\.1:808[01]"/g, 'Addr: "127.0.0.1:0"')
    : source.replace(/\.Listen\("(?:127\.0\.0\.1)?:8080"\)/, '.Listen("127.0.0.1:0")')
  assert.notEqual(local, source, `${name}: expected an explicit Listen address`)
  const file = join(work, 'main.go')
  const binary = join(work, 'server')
  writeFileSync(file, local)
  execFileSync('go', ['build', '-mod=readonly', '-o', binary, file, ...extra], {
    cwd: root, timeout: 120_000, killSignal: 'SIGKILL', env: { ...process.env, GOWORK: 'off' },
  })
  const env = dual ? { ...process.env, FOREST_HTTP_MODE: 'auto', FOREST_PROFILE: 'auto' } : process.env
  const child = spawn(binary, { cwd: work, env, stdio: ['ignore', 'pipe', 'pipe'] })
  const closed = once(child, 'close')
  let log = ''
  const ready = new Promise((resolve, reject) => {
    function read(chunk) {
      log = (log + chunk).slice(-8192)
      if (dual) {
        const web = log.match(/listener=web .*?addr=(127\.0\.0\.1:\d+) .*?engine=net\/http /)
        const api = log.match(/listener=api .*?addr=(127\.0\.0\.1:\d+) .*?engine=\*fastengine\.Engine /)
        if (web && api) resolve(['http://' + web[1], 'http://' + api[1]])
        return
      }
      const address = log.match(/127\.0\.0\.1:[1-9]\d{0,4}(?=[\s",}])/)
      if (address) resolve('http://' + address[0])
    }
    child.stdout.on('data', read)
    child.stderr.on('data', read)
    child.once('error', reject)
    child.once('close', () => reject(new Error(`${name} exited before startup\n${log}`)))
  })
  const watchdog = setTimeout(() => child.kill('SIGKILL'), 60_000).unref()
  try {
    const base = await ready
    if (dual) {
      const [web, api] = base
      for (const address of [web, api]) {
        const res = await fetch(address + '/trails/cedar', { signal: AbortSignal.timeout(3000) })
        assert.deepEqual(await res.json(), { id: 'cedar' })
      }
      const events = await fetch(web + '/events', { signal: AbortSignal.timeout(3000) })
      assert.match(await events.text(), /data: ready/)
      const blocked = await fetch(api + '/events', { signal: AbortSignal.timeout(3000) })
      assert.equal(blocked.status, 404)
      await blocked.text()
    } else await check(async (path, status = 200, options = {}) => {
      const res = await fetch(base + path, { ...options, redirect: 'error', signal: AbortSignal.timeout(3000) })
      const text = await res.text()
      assert.equal(res.status, status, `${name} ${path} returned ${res.status}: ${text.slice(0, 260)}`)
      assert.match(res.headers.get('content-type') ?? '', /^application\/json\b/)
      return JSON.parse(text)
    }, base)
  } finally {
    child.kill('SIGTERM')
    const [code, signal] = await closed
    clearTimeout(watchdog)
    assert.equal(code, 0, `${name} server failed (${signal ?? code})\n${log}`)
  }
  console.log('PASS', name)
}

try {
  const tested = new Set()
  for (const file of ['README.md', ...readdirSync(content).filter(file => file.endsWith('.md')).sort(), ...Object.keys(checks).filter(f => f.includes('/'))]) {
    const blocks = []
    const markdown = readFileSync(join(file === 'README.md' ? root : content, file), 'utf8')
    marked.walkTokens(marked.lexer(markdown), token => {
      if (token.type === 'code' && /^(go|golang)\b/i.test(token.lang ?? '')) blocks.push(token.text)
    })
    if (file === mcpGuide) {
      const programs = blocks.filter(code => /^package main$/m.test(code))
      assert.equal(programs.length, 2, 'Expected an MCP server and client')
      await run(file, programs[0], (json, base) => checks[file](json, base, programs[1]))
      tested.add(file)
      continue
    }
    if (file === 'http-controllers/11-http-engines.md') {
      const programs = blocks.filter(code => /^package main$/m.test(code))
      assert.equal(programs.length, 2, 'Expected a single listener and a dual listener example')
      await run(file, programs[0], checks[file])
      await run(file + ' (dual listeners)', programs[1], null, [], true)
      tested.add(file)
      continue
    }
    for (const code of blocks) {
      if (!/^package\s+main\b/m.test(code) || !/^func\s+main\s*\(\s*\)/m.test(code)) continue
      assert.ok(Object.hasOwn(checks, file) && !tested.has(file), `Add an HTTP check for the new program in ${file}`)
      await run(file, code, checks[file])
      tested.add(file)
    }
  }
  assert.deepEqual(tested, new Set(Object.keys(checks)), 'A checked program disappeared from the guides')
  // Exercise the finished tutorial the quick start points to, too.
  const tutorial = join(root, 'docs/tutorial')
  const routes = join(work, 'trails.go')
  writeFileSync(routes, readFileSync(join(tutorial, 'trails.go')))
  await run('docs/tutorial', readFileSync(join(tutorial, 'main.go'), 'utf8'), checkTrailApp, [routes])
} finally {
  rmSync(work, { recursive: true, force: true })
}
