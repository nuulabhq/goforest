// Run from the SDK CI job after installing and building sdks/. This test
// reads the actual guide snippets and never connects to a hosted service.
import assert from 'node:assert/strict'
import { execFileSync, spawn } from 'node:child_process'
import { randomUUID } from 'node:crypto'
import { once } from 'node:events'
import { copyFileSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { setTimeout as delay } from 'node:timers/promises'

const root = resolve(import.meta.dirname, '../..')
const cwd = mkdtempSync(join(tmpdir(), 'forest-docs-shop-'))
const sdk = join(root, 'sdks')
const cli = join(cwd, 'forest-cli')
const bin = join(cwd, 'shop')
const password = randomUUID()
const env = Object.fromEntries(Object.entries(process.env).filter(([name]) => !name.startsWith('FOREST_')))
Object.assign(env, { GOWORK: 'off', DATABASE_URL: join(cwd, 'shop.db') })
const run = (file, args, opts = {}) => execFileSync(file, args, { cwd, env, encoding: 'utf8', timeout: 120_000, ...opts })
const guide = path => readFileSync(join(root, 'docs/content', path + '.md'), 'utf8')
const example = guide('learn/03-shop')
const universal = guide('sdks/01-universal-sdk')
const snippet = (text, marker) => {
  const snippets = [...text.matchAll(/^```ts\n([\s\S]*?)^```/gm)].map(match => match[1])
  const found = snippets.filter(s => s.includes(marker))
  assert.equal(found.length, 1, marker)
  return found[0]
}
function cliArgs(prefix) {
  // No shell evaluation of commands from Markdown. Only these expected
  // subcommands run, against a disposable directory and offline preview.
  const line = example.split('\n').find(line => line.startsWith('forest ' + prefix + ' '))
  assert.ok(line, prefix)
  return line.split(' ').slice(1).map(arg => arg === '"$FOREST_DIR"' ? root : arg)
}

async function exercise(tenant) {
  const listener = createServer().listen(0, '127.0.0.1')
  await once(listener, 'listening')
  const addr = '127.0.0.1:' + listener.address().port
  listener.close()
  await once(listener, 'close')
  const url = 'http://' + addr
  const server = spawn(bin, [], {
    cwd, stdio: ['ignore', 'ignore', 'inherit'],
    env: { ...env, FOREST_TENANT_ID: tenant, FOREST_ADDR: addr },
  })
  try {
    for (let attempt = 0; ; attempt++) {
      try {
        const status = (await fetch(url + '/ready', { signal: AbortSignal.timeout(3000) })).status
        assert.equal(status, 200)
        break
      } catch (e) {
        if (server.exitCode !== null || attempt >= 100 || e instanceof assert.AssertionError) throw e
        await delay(50)
      }
    }
    assert.equal((await fetch(url + '/api/orders')).status, 401)
    const order = (...args) => run(process.execPath, ['order.ts', ...args], {
      env: { ...env, SHOP_URL: url, SHOP_PASSWORD: password },
    }).trim()
    if (tenant === 'north') {
      assert.equal(order('--create'), 'north 1\nAda paid')
      assert.equal(order(), 'north 1\nAda paid')
    } else {
      assert.equal(order(), 'south 0')
    }
  } finally {
    if (server.exitCode === null && server.signalCode === null) {
      server.kill()
      await once(server, 'exit')
    }
  }
}

try {
  run('go', ['build', '-o', cli, './cmd/forest'], { cwd: root })
  run(cli, ['sdk', '--help'])
  const yaml = join(sdk, 'tests/shop.yaml')
  assert.ok(guide('cli-deployment/16-generated-apis').includes(readFileSync(yaml, 'utf8').trim()))
  copyFileSync(yaml, join(cwd, 'forest.yaml'))
  run(cli, ['plan', 'show'])
  run(cli, cliArgs('build --include sdk,tests --dry-run'))
  run(cli, cliArgs('build --include sdk,tests --verify'))
  run(cli, cliArgs('sdk validate'))
  run('go', ['build', '-o', bin, './cmd/forestapp'])
  run('go', ['run', './cmd/forestmigrate', 'dry-run'])
  run('go', ['run', './cmd/forestmigrate', 'up', '--confirm'])
  run('go', ['run', './cmd/forestmigrate', 'dry-run'])

  // Install the generated archive like a consumer, away from workspace links.
  run('pnpm', ['--dir', join(sdk, 'bundle'), 'pack', '--pack-destination', cwd])
  writeFileSync(join(cwd, 'package.json'), '{"private":true,"type":"module"}')
  const archive = example.match(/pnpm add "\$FOREST_DIR\/sdks\/([^"]+\.tgz)"/)[1]
  // A lockfile-only install in CI may have no registry metadata cached.
  // Reuse the exact TanStack version from the SDK's own locked installation.
  const core = join(sdk, 'node_modules/@tanstack/query-core')
  writeFileSync(join(cwd, 'pnpm-workspace.yaml'), `overrides:\n  '@tanstack/query-core': ${JSON.stringify('link:' + core)}\n`)
  run('pnpm', ['add', '--offline', join(cwd, archive)])
  const ts = join(sdk, 'node_modules/.bin/tsc')
  const compiler = ['--noEmit', '--strict', '--target', 'es2022', '--typeRoots', join(sdk, 'node_modules/@types'), '--types', 'node']
  writeFileSync(join(cwd, 'order.ts'), snippet(example, 'createForest'))
  run(ts, [...compiler, '--module', 'nodenext', '--allowImportingTsExtensions', 'order.ts'], { stdio: 'inherit' })
  writeFileSync(join(cwd, 'shop.ts'), snippet(universal, 'export const shop ='))
  writeFileSync(join(cwd, 'mobile.ts'), snippet(universal, 'attachMobile'))
  run(ts, [...compiler, '--module', 'esnext', '--moduleResolution', 'bundler', 'mobile.ts'], { stdio: 'inherit' })

  Object.assign(env, {
    FOREST_SDK_SERVICES: '1', FOREST_SDK_EMAIL: 'clerk@example.test', FOREST_SDK_ROLES: 'admin',
    FOREST_SDK_PASSWORD_HASH: run(cli, ['sdk', 'password-hash'], { input: password + '\n' }).trim(),
  })
  await exercise('north')
  await exercise('south')
  const deploy = cliArgs('deploy render')
  assert.deepEqual(deploy, ['deploy', 'render', '--service', 'srv-shop', '--revision', '0123456789abcdef0123456789abcdef01234567', '--json'])
  const plan = JSON.parse(run(cli, deploy))
  assert.equal(plan.target.service, 'srv-shop')
  assert.equal(plan.requires, 'RENDER_API_KEY')
  console.log('Shop tutorial passed migration, readiness, denial, REST, GraphQL, tenant isolation, offline deployment preview and TypeScript mobile adapter checks.')
} finally {
  rmSync(cwd, { recursive: true, force: true })
}
