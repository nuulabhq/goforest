// Run against a started Nuxt server with the repository's release tags available.
// DOCS_URL=http://localhost:4500 node docs/tests/check-docs.mjs
import assert from 'node:assert/strict'
import { createHash } from 'node:crypto'
import { execFileSync } from 'node:child_process'
import { readFileSync, readdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { marked } from 'marked'

const root = resolve(import.meta.dirname, '../..')
const origin = new URL(process.env.DOCS_URL || 'http://localhost:4500')
const read = file => readFileSync(join(root, file), 'utf8')
const git = (...args) => execFileSync('git', args, { cwd: root, encoding: 'utf8' })
const stable = 'v' + JSON.parse(read('docs/package.json')).version
const latest = 'checkout'
const failures = []
const check = (pass, message) => { if (!pass) failures.push(message) }
const paths = new Map()
const links = []
const queries = []
const tabs = new Set(['orm', 'cli', 'ai', 'resilience'])
const ids = html => new Set([...html.matchAll(/\sid="([^"]+)"/g)].map(m => m[1]))
const hrefs = html => [...html.matchAll(/<a\s[^>]*?href="([^"]+)"/g)].map(m => m[1])
const sorted = items => [...items].sort()
const short = text => text.replace(/\s+/g, ' ').slice(0, 160)

async function get(path, type = 'application/json') {
  const response = await fetch(new URL(path, origin), { signal: AbortSignal.timeout(30_000) })
  const body = await response.text()
  assert.ok(response.ok && response.headers.get('content-type')?.includes(type),
    path + ' expected ' + type + ', got HTTP ' + response.status + ' ' + short(body))
  return type === 'application/json' ? JSON.parse(body) : body
}

// Bound parallel requests so the same checks can run on the development server.
async function each(items, visit) {
  const pending = items.entries()
  await Promise.all(Array.from({ length: 4 }, async () => {
    for (const [i, item] of pending) await visit(item, i)
  }))
}

function link(from, href) {
  const url = new URL(href.replaceAll('&amp;', '&'), new URL(from, origin))
  if (url.origin !== origin.origin) return
  const target = url.pathname === '/learn' ? '/docs/learn' : url.pathname
  const id = decodeURIComponent(url.hash.slice(1))
  const reason = from + ' → ' + href
  check(paths.has(target), 'Unknown route ' + reason)
  if (id) check(paths.get(target)?.has(id), 'Missing anchor ' + reason)
  if (target === '/playground' && url.searchParams.has('tab')) {
    check(tabs.has(url.searchParams.get('tab')), 'Unknown playground ' + reason)
  }
}

const releases = await get('/api/versions')
const tags = git('tag', '--merged', 'HEAD').trim().split('\n').filter(t => /^v\d+\.\d+\.\d+$/.test(t))
assert.ok(tags.includes('v0.5.0'), 'Fetch the release tags and full history to check old bookmarks')
assert.equal(releases[0].version, latest, 'Wrong default release')
assert.equal(releases[1].version, stable, 'Published docs must match the most recent local release tag')
assert.match(releases[0].revision, /^(?:[0-9a-f]{40}|sha256:[0-9a-f]{64})$/)
assert.deepEqual(sorted(releases.map(r => r.version)), sorted(new Set([latest, ...tags])), 'Release archive')
assert.ok(read('version/version.go').includes('const Release = "' + stable.slice(1) + '"'), 'Go and docs releases differ')
const goVersion = read('go.mod').match(/^go ([\d.]+)/m)[1]
const onboarding = read('docs/content/01-getting-started.md')
const development = read('version/version.go').match(/^const Development = "(v[0-9]+[.][0-9]+[.][0-9]+-dev)"$/m)?.[1]
assert.ok(development, 'Missing development build version')
assert.ok(read('Dockerfile').includes('ARG VERSION=' + development))
assert.ok(read('Makefile').includes('VERSION ?= ' + development))
for (const text of [read('README.md'), onboarding, read('docs/content/17-learn.md')]) {
  assert.ok(text.includes('Go ' + goVersion), 'Minimum Go version drift')
  assert.ok(text.includes('go get github.com/nuulabhq/goforest@' + stable), 'Forest installation version drift')
}
assert.ok(read('README.md').includes('http://localhost:4500/docs'))
const dev = JSON.parse(read('docs/package.json')).scripts.dev.split(/\s+/)
assert.deepEqual(dev.slice(0, 2), ['nuxt', 'dev'])
assert.ok(dev.includes('--strictPort'))
for (const [flag, value] of [['--host', '127.0.0.1'], ['--port', '4500']]) {
  assert.equal(dev.filter(arg => arg === flag).length, 1, flag)
  assert.equal(dev[dev.indexOf(flag) + 1], value, flag)
}
const catalog = await get('/plugins/index.json')
assert.equal(catalog.schema_version, 1)
paths.set('/plugins/index.json', new Set())
assert.deepEqual(catalog.entries.map(e => e.id), ['forest/collections', 'forest/dispatch', 'forest/greeting'])
for (const entry of catalog.entries) {
  const response = await fetch(new URL('/plugins/' + entry.sha256 + '.json', origin))
  assert.ok(response.ok && response.headers.get('content-type')?.includes('application/json'), entry.id)
  const bytes = Buffer.from(await response.arrayBuffer())
  assert.equal(createHash('sha256').update(bytes).digest('hex'), entry.sha256, entry.id)
  const bundle = JSON.parse(bytes.toString('utf8'))
  assert.equal(JSON.parse(bundle.files['forest.plugin.json']).id, entry.id)
  paths.set('/plugins/' + entry.sha256 + '.json', new Set())
}
const current = await get('/api/docs')
assert.equal(current.version, latest)
assert.deepEqual(current.pages.map(p => p.slug), current.sections.flatMap(s => s.items.map(p => p.slug)),
  'Next/previous guide order must match the sidebar')
for (const parent of current.pages.filter(p => !p.parentSlug)) {
  const chapters = current.pages.filter(p => p.parentSlug === parent.slug)
  assert.ok(chapters.length >= 2, 'Missing chapter directory for ' + parent.slug)
  assert.equal(chapters.length, parent.chapterCount)
  chapters.forEach((c, i) => {
    assert.equal(c.chapterNumber, i + 1)
    assert.ok(c.slug.startsWith(parent.slug + '/') && c.chapterGroup && c.description, c.file)
    assert.equal(c.landmarkId, parent.landmarkId)
  })
}
// Early checkout bookmarks used CLI chapter URLs. Check redirects and the
// canonical section API without advertising duplicate guide entries.
for (const chapter of ['universal-sdk', 'advanced-queries', 'sdk-services', 'native-sdks', 'identity-providers']) {
  const old = 'cli-deployment/' + chapter
  const slug = 'sdks/' + chapter
  assert.equal(current.pages.find(p => p.slug === slug)?.parentSlug, 'sdks', slug)
  assert.ok(!current.pages.some(p => p.slug === old), old + ' was listed twice')
  const response = await fetch(new URL('/docs/' + old + '?from=bookmark', origin), {
    redirect: 'manual', signal: AbortSignal.timeout(30_000),
  })
  await response.body?.cancel()
  assert.equal(response.status, 301, old)
  assert.equal(response.headers.get('location'), '/docs/' + slug + '?from=bookmark')
  const part = await get('/api/docs/' + old + '?section=guide-start')
  assert.equal(part.source, '/docs/' + slug + '#guide-start')
}
const home = await get('/', 'text/html')
paths.set('/', ids(home))
assert.match(home, /<link [^>]*href="\/api\/quickstart\?version=checkout"/)
assert.match(home, /<link [^>]*href="\/llms.txt\?version=checkout"/)
assert.ok(paths.get('/').has('starter-orders') && paths.get('/').has('starter-minimal'))
const quickstart = await get('/api/quickstart')
paths.set('/api/quickstart', new Set())
assert.equal(quickstart.version, latest)
assert.equal(quickstart.discovery.cli, 'forest discover --json')
assert.equal(quickstart.discovery.mcp_resource, 'forest://discover')
assert.ok(JSON.stringify(quickstart).length < 3000, 'Keep the starter response compact')
for (const page of ['/learn', '/playground', '/versions', '/examples']) paths.set(page, new Set())
for (const path of ['/llms.txt', '/llms-full.txt']) {
  const body = await get(path, 'text/plain')
  for (const page of current.pages) check(body.includes('/docs/' + page.slug), path + ' missing ' + page.slug)
  paths.set(path, new Set())
}
for (const path of ['/api/docs?version=missing', '/api/reference?version=missing', '/api/reference/unknown', '/api/examples/unknown', '/llms.txt?version=missing', '/llms-full.txt?version=missing']) {
  const res = await fetch(new URL(path, origin), { signal: AbortSignal.timeout(30_000) })
  await res.body?.cancel()
  check(res.status === 404, path + ' should return 404')
}

for (const [path, status] of [
  ['/api/docs/getting-started?section=missing', 404],
  ['/api/docs/getting-started?section=guide-start&offset=-1', 400],
  ['/api/docs/getting-started?section=guide-start&limit=8001', 400],
  ['/api/docs/getting-started?section=guide-start&section=other', 400],
  ['/api/reference/forest?symbol=New&offset=999999', 400],
  ['/api/reference/forest?limit=10', 400],
  ['/api/reference/forest?symbol=HandleJSON&version=v0.5.0', 404],
  ['/api/search?limit=13', 400],
  ['/api/reference/forest?symbol=New&revision=stale', 409],
  ['/llms.txt?version=checkout&revision=stale', 409],
  ['/api/quickstart?version=missing', 404],
  ['/api/quickstart?revision=stale', 409],
]) {
  const response = await fetch(new URL(path, origin))
  assert.equal(response.status, status, path)
  await response.body?.cancel()
}

for (const release of releases) {
  const { version, revision } = release
  let cli
  if (version !== latest) {
    assert.equal(revision, git('rev-parse', 'refs/tags/' + version + '^{commit}').trim())
    cli = JSON.parse(readFileSync(resolve(import.meta.dirname, '../.cache/forest-api/' + version + '.json'), 'utf8'))
    assert.equal(cli.version, version)
  }
  const prefix = version === latest ? '' : '/versions/' + version
  const api = path => get('/api/' + path + '?version=' + version)
  const [docs, packages] = await Promise.all([api('docs'), api('reference')])
  const params = new URLSearchParams({ version, revision })
  const brief = await get('/api/search?q=forest.New&compact=1&limit=1&' + params)
  assert.equal(brief.revision, revision)
  assert.equal(brief.hits.length, 1)
  assert.equal(brief.hits[0].url, prefix + '/reference/forest#New')
  assert.ok(!('results' in brief) && !('snippet' in brief.hits[0]))
  const symbol = await get('/api/reference/forest?symbol=New&' + params)
  assert.equal(symbol.source, brief.hits[0].url)
  assert.equal(symbol.revision, revision)
  assert.ok(symbol.text.startsWith('func New(') && !('symbols' in symbol))
  if (prefix) assert.ok(symbol.source_url.endsWith('/blob/' + revision + '/' + symbol.file))
  const intro = '/api/docs/getting-started?section=guide-start&' + params
  const first = await get(intro + '&limit=12')
  const second = await get(intro + '&offset=' + first.next_offset)
  assert.equal(Array.from(first.text).length, 12)
  assert.equal(second.offset, 12)
  assert.equal(first.text + second.text, (await get(intro + '&limit=2412')).text)
  assert.ok(!('html' in first || 'markdown' in first))
  const index = await get('/llms.txt?version=' + version, 'text/plain')
  const pathToStart = '/api/quickstart?version=' + version
  assert.ok(index.includes(pathToStart))
  const start = await get(pathToStart + '&revision=' + revision)
  assert.equal(start.revision, revision)
  assert.equal(start.release, prefix ? version : stable)
  assert.equal(start.install, 'go get github.com/nuulabhq/goforest@' + start.release)
  assert.equal(Boolean(start.discovery), start.release === stable)
  if (start.release === stable) {
    assert.deepEqual(start.starters.map(s => s.id), ['minimal', 'orders'])
    for (const starter of start.starters) {
      assert.ok(docs.pages.some(page => prefix + '/docs/' + page.slug === starter.guide))
      for (const step of starter.steps) assert.ok(step.command.includes('/cmd/forest@' + stable + ' '))
    }
  } else assert.equal(start.starters, undefined)
  const full = await get('/llms-full.txt?version=' + version, 'text/plain')
  assert.ok(index.includes('/llms-full.txt?version=' + version))
  for (const p of docs.pages) {
    const path = prefix + '/docs/' + p.slug
    assert.ok(index.includes('](' + path + ')') && full.includes(path + ' -->'), 'Agent guides missing ' + path)
  }
  for (const p of packages) assert.ok(index.includes('](' + prefix + '/reference/' + p.key + ')'), 'Agent API missing ' + p.key)
  assert.ok(full.startsWith('# Forest ' + (prefix ? version : 'Next (checkout)') + ' · revision ' + revision))
  assert.ok(index.includes('revision ' + revision))
  assert.equal(docs.revision, revision)
  if (prefix) {
    assert.doesNotMatch(full, /\]\(\/(docs|reference)\//, version + ' leaked a checkout link')
    assert.doesNotMatch(full, /\]\(\d+-[^)]+\.md\)/, version + ' has an unpinned legacy link')
  }
  assert.equal(docs.version, version)
  assert.deepEqual(docs.pages.map(p => p.slug), release.guides, version + ' guide catalog')
  assert.deepEqual(sorted(docs.sections.flatMap(s => s.items.map(p => p.slug))), sorted(release.guides), version + ' sidebar')
  const guides = version === latest ? readdirSync(join(root, 'docs/content'), { recursive: true })
    : git('ls-tree', '-r', '--name-only', version, 'docs').trim().split('\n')
      // Early tags kept numbered guides directly under docs/. Newer releases
      // also contain dated benchmark reports outside the guide catalog.
      .filter(p => p.startsWith('docs/content/') || /^docs\/\d+-[^/]+\.md$/.test(p))
      .map(p => p.replace(/^docs\/(content\/)?/, ''))
  assert.deepEqual(sorted(docs.pages.map(p => p.file)), sorted(guides.filter(f => /(^|\/)\d+-.*\.md$/.test(f))), version + ' guide files')
  if (cli) assert.deepEqual(packages, cli.packages.map(p => p.meta), version + ' CLI package inventory')
  assert.equal(packages.length, release.packages, version + ' package count')
  assert.equal(packages.length, docs.packageCount)
  assert.equal(packages.reduce((n, p) => n + p.count, 0), release.symbols, version + ' declaration count')
  const guideIndex = await get(prefix + '/docs', 'text/html')
  paths.set(prefix + '/docs', ids(guideIndex))
  const frontendLinks = hrefs(guideIndex).filter(href => href.includes('/docs/http-controllers/frontends#'))
  if (release.guides.includes('http-controllers/frontends')) {
    assert.ok(frontendLinks.length > 0, version + ' frontend directory')
    for (const href of frontendLinks) {
      assert.ok(href.startsWith(prefix + '/docs/'), version + ' frontend version drift')
      links.push([prefix + '/docs', href])
    }
  }
  paths.set(prefix + '/reference', new Set())
  await each(packages, async meta => {
    const route = prefix + '/reference/' + meta.key
    const page = await api('reference/' + meta.key)
    assert.deepEqual(page.meta, meta, route)
    assert.equal(page.revision, revision)
    if (cli) {
      const signatures = p => p.symbols.map(({ id, kind, code }) => ({ id, kind, code }))
      const expected = cli.packages.find(p => p.meta.key === meta.key)
      assert.deepEqual(signatures(page), signatures(expected), route + ' differs from the tagged CLI signatures')
    }
    const names = new Set(page.symbols.map(s => s.id))
    assert.equal(names.size, meta.count, route + ' duplicate or missing declarations')
    assert.equal(page.symbols.length, meta.count, route)
    paths.set(route, names)
    for (const s of page.symbols) check(s.code && s.id && /\.go#L[1-9]\d*$/.test(s.source), 'Bad declaration ' + route + '#' + s.id)
    if (version === latest) for (const s of page.symbols) {
      if (!s.use) continue
      const [file, line] = s.use.source.split('#L')
      check(read(file).includes('func ' + s.use.test + '('), 'Missing test ' + s.use.test)
      check(read(file).split('\n')[line - 1]?.includes(s.id), 'Missing call ' + s.use.source)
    }
    if (meta.key === 'version') {
      assert.equal(page.symbols.find(s => s.id === 'Release')?.code, 'const Release = "' + (version === latest ? stable : version).slice(1) + '"', route)
    }
  })
  await each(docs.pages, async (meta, i) => {
    const route = prefix + '/docs/' + meta.slug
    const page = await api('docs/' + meta.slug)
    assert.equal(page.slug, meta.slug, route)
    assert.equal(page.revision, revision)
    assert.equal(page.source, route)
    assert.equal(page.prev?.slug, docs.pages[i - 1]?.slug, route + ' previous')
    assert.equal(page.next?.slug, docs.pages[i + 1]?.slug, route + ' next')
    const anchors = ids(page.html).add('guide-start')
    paths.set(route, anchors)
    for (const href of hrefs(page.html)) links.push([route, href])
    assert.ok(page.headings.length, route + ' has no outline')
    const heading = page.headings[0].id
    const part = await get('/api/docs/' + meta.slug + '?section=' + encodeURIComponent(heading) + '&' + params)
    assert.equal(part.source, route + '#' + heading)
    assert.match(part.text, /^#{2,3} /, route + ' section should start at a real heading')
    for (const h of page.headings) {
      check(anchors.has(h.id), 'Missing heading ' + route + '#' + h.id)
      queries.push({ version, term: h.text, target: route + '#' + h.id })
    }
  })
}

// Reproduce the published Nuxt v0.5.0 heading algorithm independently of
// today's renderer. A replacement heading can retain a hidden anchor alias.
const original = git('show', 'v0.5.0:docs/server/utils/docs.ts')
let bookmarks = 0
for (const [, file, slug] of original.matchAll(/file: '([^']+)',\s+slug: '([^']+)'/g)) {
  const markdown = git('show', 'v0.5.0:docs/content/' + file).split('\n').slice(1).join('\n')
  const seen = new Map()
  for (const token of marked.lexer(markdown)) {
    if (token.type !== 'heading') continue
    const base = marked.parseInline(token.text).toLowerCase().replace(/<[^>]+>/g, '')
      .replace(/[`*_~]/g, '').replace(/[^a-z0-9\s-]/g, '').trim().replace(/\s+/g, '-')
    const n = seen.get(base) || 0
    seen.set(base, n + 1)
    if (token.depth !== 2 && token.depth !== 3) continue
    const id = n ? base + '-' + n : base
    check(paths.get('/docs/' + slug)?.has(id), 'Broken v0.5.0 bookmark /docs/' + slug + '#' + id)
    bookmarks++
  }
}
assert.equal(bookmarks, 215, 'Original bookmark inventory changed')

// Exact headings alone do not capture how readers ask for help.
const questions = [
  ['pagination', ['orm-data/pagination']],
  ['how to paginate results', ['orm-data/pagination']],
  ['how do I paginate my results?', ['orm-data/pagination']],
  ['how to reset a password', ['sdks/identity-providers', 'sdks/account-mail']],
  ['redis sessions', ['sdks/shared-sessions']],
  ['send email with resend', ['sdks/email-providers']],
  ['connect Claude Code', ['cli-deployment/editor-mcp']],
  ['enable MFA', ['sdks/identity-providers']],
  ['how can I connect to postgres', ['databases-datalakes-nosql/connections', 'databases-datalakes-nosql/postgres-pools']],
  ['how do I migrate my database', ['cli-deployment/database-commands', 'orm-data/migrations']],
]
for (const [q, chapters] of questions) {
  const { hits } = await get('/api/search?' + new URLSearchParams({ q, limit: '3', compact: '1' }))
  const rank = hits.findIndex(hit => chapters.includes(hit.url.split('#')[0].slice('/docs/'.length)))
  check(rank >= 0, 'No top-three guide for “' + q + '” ' + hits.map(hit => hit.url).join(', '))
  if (rank >= 0) console.log('Search “' + q + '” ranked ' + (rank + 1))
}
for (const slug of ['sdks', 'sdks/universal-sdk', 'cli-deployment/blueprints', 'learn/shop']) {
  const guide = current.pages.find(p => p.slug === slug)
  const preview = !releases[1].guides.includes(slug)
  assert.equal(Boolean(guide.checkoutOnly), preview, slug)
  const page = await get('/api/docs/' + slug)
  assert.equal(page.html.includes('Source checkout required'), preview, slug + ' copy controls')
  const { hits } = await get('/api/search?' + new URLSearchParams({ q: guide.title, compact: '1' }))
  const hit = hits.find(hit => hit.url === '/docs/' + slug)
  assert.ok(hit, slug + ' search result')
  assert.equal(Boolean(hit.checkoutOnly), preview, slug + ' search availability')
}

const published = JSON.parse(read('docs/.cache/forest-api/' + stable + '.json')).packages
for (const [key, symbol] of [['forest', 'New'], ['mail', 'FromEnv'], ['blueprint', 'Document']]) {
  const stablePackage = published.find(pkg => pkg.meta.key === key)
  const preview = !stablePackage?.symbols.some(item => item.id === symbol)
  const page = await get('/api/reference/' + key)
  assert.equal(Boolean(page.meta.checkoutOnly), !stablePackage)
  const part = await get('/api/reference/' + key + '?symbol=' + symbol)
  assert.equal(Boolean(part.checkoutOnly), preview)
  const { hits } = await get('/api/search?q=' + key + '.' + symbol + '&limit=1&compact=1')
  assert.equal(hits[0].url, part.source)
  assert.equal(Boolean(hits[0].checkoutOnly), preview)
}

const examples = await get('/api/examples')
assert.equal(examples.length, current.exampleCount)
// The integration package only contains backend tests. The app catalog lists runnable directories.
const dirs = readdirSync(join(root, 'examples'), { withFileTypes: true })
  .filter(d => d.isDirectory() && !d.name.startsWith('.') && readdirSync(join(root, 'examples', d.name)).includes('main.go'))
assert.deepEqual(sorted(examples.map(e => e.key)), sorted(dirs.map(d => d.name)), 'Example catalog')
let fileCount = 0
await each(examples, async meta => {
  const route = '/examples/' + meta.key
  paths.set(route, new Set())
  const page = await get('/api' + route)
  assert.deepEqual(page.meta, meta, route)
  assert.ok(page.tests.length > 0 && page.tests.length === meta.count, route + ' tests')
  const folder = 'examples/' + meta.key + '/'
  const files = readdirSync(join(root, folder), { recursive: true }).filter(f => f.endsWith('.go'))
  assert.deepEqual(sorted(page.files.map(f => f.name)), sorted(files), route + ' file inventory')
  for (const f of page.files) {
    check(f.code === read(folder + f.name), 'Stale example ' + folder + f.name)
    const html = await get(route + '?file=' + encodeURIComponent(f.name), 'text/html')
    const file = folder + f.name
    const live = releases[0]
    const immutable = hrefs(html).some(href => href.endsWith('/blob/' + live.commit + '/' + file))
    check(immutable === Boolean(live.commit && !live.localFiles?.includes(file)), 'File link failed ' + file)
    fileCount++
  }
  for (const t of page.tests) {
    const [file, line] = t.source.split('#L')
    check(file.startsWith(folder) && read(file).split('\n')[line - 1]?.includes(t.name), 'Wrong test link ' + t.source)
  }
  for (const key of meta.packages) link(route, '/reference/' + key)
})
for (const [from, href] of links) link(from, href)

for (const [term, target] of [
  ['guarded tool', '/docs/ai-workflows-mcp/guarded-tools'],
  ['model registry', '/docs/ai-workflows-mcp/model-registry'],
  ['quickstart', '/docs/getting-started'],
  ['outbound http', '/docs/http-controllers/http-client'],
  ['jwtguard', '/docs/security-auth/jwt-guard'],
  ['soft delete', '/docs/orm-data/soft-deletes'],
  ['postgres connection pool', '/docs/databases-datalakes-nosql/postgres-pools'],
  ['MCP server', '/docs/ai-workflows-mcp/mcp-server'],
  ['RAG', '/docs/ai-workflows-mcp/retrieval'],
  ['LLM providers', '/docs/ai-workflows-mcp/providers'],
  ['custom provider', '/docs/ai-workflows-mcp/custom-model'],
  ['durble workflws', '/docs/ai-workflows-mcp/durable-workflows'],
  ['durable workflows', '/docs/ai-workflows-mcp/durable-workflows'],
  ['cursor pagination', '/docs/orm-data/pagination'],
  ['orm.OpenSQL', '/reference/orm#OpenSQL'],
  ['forest: no provider registered for type', '/docs/troubleshooting#forest-no-provider-registered-for-type'],
  ['unknown flag: --orm', '/docs/troubleshooting#unknown-flag---orm'],
  ['Idempotency-Key header is required', '/docs/troubleshooting#idempotency-keys'],
  ['timberdesk', '/examples/timberdesk'],
]) queries.push({ term, target, version: latest })
await each(queries, async ({ term, version, target }) => {
  const response = await get('/api/search?' + new URLSearchParams({ q: term, version }))
  assert.equal(response.version, version)
  assert.ok(!('results' in response), 'Duplicated search payload')
  const { hits } = response
  check(hits.some(hit => hit.url === target), 'Search missed “' + term + '” → ' + target)
  for (const hit of hits) link('/api/search', hit.url)
})

// Also check the server-rendered documents. Navigation, package notes, and
// example links are added by the UI and absent from the Markdown API.
const render = new Set([...paths.keys()].filter(p => !p.startsWith('/versions/') && !p.endsWith('.txt') && !p.endsWith('.json') && p !== '/api/quickstart'))
for (const r of releases.slice(1)) {
  for (const path of ['/docs', '/docs/getting-started', '/reference', '/reference/agent/network']) {
    render.add('/versions/' + r.version + path)
  }
}
for (const [, href] of links) if (href.startsWith('/versions/')) render.add(href.split('#')[0])
await each([...render], async route => {
  try {
    const html = await get(route, 'text/html')
    const actual = ids(html)
    for (const id of paths.get(route) ?? []) check(actual.has(id), 'Missing rendered anchor ' + route + '#' + id)
    for (const href of hrefs(html)) link(route, href)
  } catch (err) {
    failures.push(err.message)
  }
})

if (failures.length) {
  const unique = [...new Set(failures)]
  console.error(unique.slice(0, 35).join('\n'))
  throw new Error(unique.length + ' documentation checks failed')
}
console.log('Verified ' + releases.length + ' releases, ' + bookmarks + ' bookmarks, ' + queries.length +
  ' searches, ' + links.length + ' links, ' + fileCount + ' example files and ' + render.size + ' rendered pages.')
