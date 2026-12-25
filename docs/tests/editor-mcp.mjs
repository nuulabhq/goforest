// Check that all three documented clients start the same read-only server.
// Exercise the server directly. Do not install clients or change user settings.
import assert from 'node:assert/strict'
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { readFileSync } from 'node:fs'
import { createInterface } from 'node:readline'

export async function checkEditorMCP(binary, checkout, app) {
  const guide = readFileSync(new URL('../content/cli-deployment/14-editor-mcp.md', import.meta.url), 'utf8')
  const { command, args } = JSON.parse(guide.match(/```json\n([\s\S]*?)\n```/)[1]).mcpServers.forest
  assert.equal(command, '/work/goforest/bin/forest')
  const toml = guide.match(/\[mcp_servers\.forest\]\ncommand = "([^"]+)"\nargs = (\[[^\]]+\])/)
  assert.equal(toml[1], command)
  assert.deepEqual(JSON.parse(toml[2]), args)
  const claude = guide.match(/claude mcp add --transport stdio --scope local forest -- ([\s\S]+)\nclaude mcp get forest/)[1]
  assert.deepEqual(claude.replaceAll('\\\n', ' ').trim().split(/\s+/), [command, ...args])
  assert.ok(args.includes('--read-only'))
  const resolved = args.map(s => s.replace('/work/my-app', app).replace('/work/goforest', checkout))
  const child = spawn(binary, resolved, { cwd: app, stdio: ['pipe', 'pipe', 'inherit'] })
  const closed = once(child, 'close')
  const lines = createInterface({ input: child.stdout })[Symbol.asyncIterator]()
  const send = message => child.stdin.write(JSON.stringify({ jsonrpc: '2.0', ...message }) + '\n')
  const watchdog = setTimeout(() => child.kill('SIGKILL'), 30_000).unref()
  let id = 0
  async function call(method, params) {
    send({ id: ++id, method, params })
    for (;;) {
      const { done, value } = await lines.next()
      assert.ok(!done, 'Forest MCP stopped during ' + method)
      const reply = JSON.parse(value)
      if (reply.id !== id) continue
      assert.ok(!reply.error && !reply.result?.isError, value.slice(0, 500))
      return reply.result
    }
  }
  try {
    await call('initialize', { protocolVersion: '2025-06-18', capabilities: {}, clientInfo: { name: 'forest-docs', version: '1' } })
    send({ method: 'notifications/initialized', params: {} })
    const tools = (await call('tools/list', {})).tools.map(t => t.name)
    for (const name of ['forest_test', 'forest_generate', 'forest_deploy_apply']) assert.ok(!tools.includes(name))
    const requests = [...guide.matchAll(/\| `(forest_\w+)` \| `({[^\n]+?})` \|/g)]
    assert.equal(requests.length, 3)
    for (const [, name, input] of requests) {
      assert.ok(tools.includes(name))
      const result = await call('tools/call', { name, arguments: JSON.parse(input) })
      const out = result.structuredContent
      if (name === 'forest_context') assert.ok(out.module)
      if (name === 'forest_api') {
        assert.equal(out.provenance, 'tag-snapshot')
        assert.equal(out.results[0].signature, 'func New(rootModules []*Module, opts ...Option) *App')
        assert.ok(!out.implementation)
      }
      if (name === 'forest_docs_search') assert.ok(out.results?.length)
    }
    console.log('Verified the three editor launch configurations and read-only MCP requests')
  } finally {
    child.stdin.end()
    const [code] = await closed
    clearTimeout(watchdog)
    assert.equal(code, 0)
  }
}
