// Compile the router registrations exactly as printed in the migration guide.
// Each old router gets its own module so its transitive dependencies stay isolated.
import assert from 'node:assert/strict'
import { execFileSync } from 'node:child_process'
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const root = fileURLToPath(new URL('../../', import.meta.url))
const source = readFileSync(join(root, 'docs/content/getting-started/04-router-migration.md'), 'utf8')
const blocks = [...source.matchAll(/^```go\n([\s\S]+?)\n```/gm)].map(m => m[1])
const handler = blocks.shift()
const test = blocks.pop()
const routers = [
  ['github.com/go-chi/chi/v5', 'v5.5.0', 'chi.NewRouter()'],
  ['github.com/gin-gonic/gin', 'v1.12.0', 'gin.New()'],
  ['github.com/labstack/echo/v5', 'v5.5.0', 'echo.New()'],
  ['github.com/gofiber/fiber/v3', 'v3.8.0', 'fiber.New()'],
]
assert.equal(blocks.length, routers.length)
const forest = 'github.com/nuulabhq/goforest'
const version = source.match(/go get github\.com\/nuulabhq\/goforest@(v[0-9.]+)/)[1]
for (const [i, [module, pin, constructor]] of routers.entries()) {
  const cwd = mkdtempSync(join(tmpdir(), 'forest-migration-'))
  const go = (...args) => execFileSync('go', args, {
    cwd, stdio: 'inherit', env: { ...process.env, GOWORK: 'off' },
  })
  try {
    const fiber = constructor.startsWith('fiber.')
    writeFileSync(join(cwd, 'trails.go'), handler)
    writeFileSync(join(cwd, 'trails_test.go'), test)
    writeFileSync(join(cwd, 'host_test.go'), `package trails
import (
    "context"
    "testing"
    "${module}"
    ${fiber ? '"' + module + '/middleware/adaptor"' : ''}
)
func TestHost(t *testing.T) {
    router := ${constructor}
    next := New()
    defer next.Close(context.Background())
    ${blocks[i]}
    checkTrails(t, ${fiber ? 'adaptor.FiberApp(router)' : 'router'})
}
`)
    go('mod', 'init', 'example.org/trails')
    go('mod', 'edit', '-go=1.26.0', '-require=' + module + '@' + pin, '-require=' + forest + '@' + version)
    if (!process.argv.includes('--release')) go('mod', 'edit', '-replace=' + forest + '=' + resolve(root))
    go('test', '-race', '-mod=mod', '-count=1', '.')
    console.log('Verified', module, pin)
  } finally {
    rmSync(cwd, { recursive: true, force: true })
  }
}
