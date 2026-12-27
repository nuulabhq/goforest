// Exercise routes that change state after hydration, including the WebGL map.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import { chromium } from 'playwright'

const stable = 'v' + JSON.parse(readFileSync(new URL('../package.json', import.meta.url), 'utf8')).version
const base = process.env.DOCS_URL || 'http://localhost:4500'
const browser = await chromium.launch({ args: ['--enable-unsafe-swiftshader'] })
const page = await browser.newPage({ baseURL: base, viewport: { width: 1440, height: 940 }, reducedMotion: 'reduce' })
page.setDefaultTimeout(12000)
const failures = []
page.on('pageerror', e => failures.push(page.url() + ' ' + e.message))
page.on('console', m => {
  if (/hydration|shader error|webgl_invalid/i.test(m.text())) failures.push(page.url() + ' ' + m.text().slice(0, 220))
})
async function open(path) {
  const result = await page.goto(path)
  assert.ok(result?.ok(), path + ' failed (' + result?.status() + ')')
  await page.waitForFunction(() => document.querySelector('#__nuxt')?.__vue_app__)
  await page.waitForLoadState('networkidle')
}
async function fit() {
  const overflow = await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)
  assert.ok(overflow <= 1, page.url() + ' overflows by ' + overflow + ' px')
}
async function anchor(id) {
  await page.waitForFunction(id => {
    const top = document.getElementById(id)?.getBoundingClientRect().top
    return top >= 58 && top < innerHeight - 20
  }, id, { timeout: 5000 })
}

const scenes = new Map()
const panorama = page.locator('.trail-banner .panorama')
async function checkScene(path, parent) {
  await panorama.locator('.timber-actor:not(.walking)').waitFor()
  // Sample the decoded background alone. Titles, FX and Timber should never
  // disguise a repeated painting. The original atlas strips have different y offsets.
  const { src, pixels } = await panorama.locator('svg.painting image[href]').first().evaluate(async layer => {
    const image = new Image()
    image.src = layer.href.baseVal
    await image.decode()
    const canvas = document.createElement('canvas')
    canvas.width = 48
    canvas.height = 16
    const pen = canvas.getContext('2d')
    const box = layer.ownerSVGElement.viewBox.baseVal
    pen.scale(canvas.width / box.width, canvas.height / box.height)
    pen.drawImage(image, layer.x.baseVal.value, layer.y.baseVal.value, layer.width.baseVal.value, layer.height.baseVal.value)
    return { src: new URL(image.src).pathname, pixels: canvas.toDataURL() }
  })
  if (parent) {
    assert.equal(scenes.get(pixels), parent, path + ' should retain its guide’s artwork')
    return
  }
  if (!path.startsWith('/docs/')) {
    assert.doesNotMatch(src, /\/forest\/(lakeside|highlands|clearing|moonlight|valley)\.webp$/, path + ' reused a park scene')
  }
  assert.ok(!scenes.has(pixels), path + ' repeats the artwork from ' + scenes.get(pixels))
  scenes.set(pixels, path)
  const timber = panorama.locator('.timber-hit')
  const action = panorama.locator('.interact')
  if (src.startsWith('/forest/scenes/')) {
    // All these mobile visits use reduced motion. Both controls should
    // toggle the same still action without kicking off an entrance.
    await timber.click()
    const effect = panorama.locator('.effects .event.static')
    await effect.waitFor({ state: 'attached' })
    assert.ok(await effect.locator(':scope > *').count(), path + ' has an empty action')
    await action.click()
    await effect.waitFor({ state: 'detached' })
  } else {
    await timber.click({ trial: true })
    await action.click({ trial: true })
  }
}

try {
  await open('/docs/batteries-ecosystem/plugin-registry')
  const plugins = page.getByRole('region', { name: 'Forest plugin directory' })
  const searchPlugins = plugins.getByRole('searchbox')
  assert.equal(await plugins.locator('article').count(), 3)
  await searchPlugins.fill('graphql')
  await plugins.getByText('1 of 3 plugins').waitFor()
  await plugins.getByText('Review source and install').click()
  assert.match(await plugins.locator('pre').innerText(), /forest plugin add forest\/collections@v0.1.0 --dry-run/)
  await page.setViewportSize({ width: 375, height: 812 })
  await fit()
  await searchPlugins.fill('missing')
  await plugins.getByRole('button', { name: 'Clear search' }).click()
  assert.equal(await plugins.locator('article').count(), 3)
  await page.setViewportSize({ width: 1440, height: 940 })
  await page.setViewportSize({ width: 390, height: 844 })
  await open('/docs')
  const speculative = await page.evaluate(() => performance.getEntriesByType('resource')
    .map(entry => new URL(entry.name).pathname)
    .filter(path => path.endsWith('/_payload.json') && path !== '/docs/_payload.json'))
  assert.deepEqual(speculative, [], 'The mobile directory loaded unrelated route payloads')
  const paths = page.getByRole('navigation', { name: 'Documentation paths' })
  const shop = paths.locator('a[href="/docs/learn/shop"]')
  await shop.click()
  await page.waitForURL('**/docs/learn/shop')
  await page.getByRole('heading', { name: 'Build the checkout tools' }).waitFor()
  await fit()
  console.log('Mobile directory deferred route payloads and opened the shop guide')
  await page.setViewportSize({ width: 1440, height: 940 })

  await open('/docs/#01-getting-started.md')
  await page.waitForURL('**/docs/getting-started', { timeout: 5000 })
  await open('/docs/index.html#04-orm-data.md')
  await page.waitForURL('**/docs/orm-data', { timeout: 5000 })
  await open('/docs/cli-deployment#5-makefile-targets-amp-release-versioning-v010')
  await anchor('5-makefile-targets-amp-release-versioning-v010')
  console.log('Legacy filenames and heading links passed')

  for (const [path, width] of [['/', 1440], ['/docs', 375]]) {
    await page.setViewportSize({ width, height: 840 })
    await open(path + '#frontends')
    if (path === '/') {
      const hero = page.locator('#forest-scene')
      await hero.getByRole('link', { name: 'Create an app' }).waitFor()
      await hero.getByRole('link', { name: 'Add to a Go module' }).waitFor()
      await hero.getByRole('link', { name: 'Connect an agent' }).waitFor()
      await hero.locator('a[href="#starters"]').click()
      const starters = page.getByRole('region', { name: 'Tested starters' })
      const manifest = await (await page.request.get(new URL('/api/quickstart', base).href)).json()
      for (const starter of manifest.starters) {
        const details = starters.locator('#starter-' + starter.id)
        await details.locator('summary').click()
        assert.deepEqual(await details.locator('code').allTextContents(), [
          ...starter.steps.map(s => s.command), starter.run, starter.check,
        ])
        await fit()
        await details.locator('summary').click()
      }
      assert.match(await hero.locator('.install code').innerText(), /@v\d+\.\d+\.\d+$/)
      for (const width of [375, 901, 1024, 1440]) {
        await page.setViewportSize({ width, height: 840 })
        await fit()
        const intro = await hero.locator('.intro').boundingBox()
        const scene = await hero.boundingBox()
        assert.ok(intro.y >= scene.y - 1 && intro.y + intro.height <= scene.y + scene.height + 1,
          'Clipped starter paths at ' + width + 'px')
      }
    }
    const directory = page.locator('#frontends')
    const logos = directory.locator('li a')
    assert.equal(await logos.count(), 31)
    const names = await logos.allTextContents()
    assert.equal(new Set(names.map(s => s.trim())).size, 31)
    await directory.locator('img').evaluateAll(images => Promise.all(images.map(img => {
      img.loading = 'eager'
      return img.decode()
    })))
    await directory.getByRole('button', { name: 'CLI starters' }).click()
    assert.deepEqual((await logos.allTextContents()).map(s => s.trim()), ['React', 'Vue', 'Noxid', 'HTML'])
    await directory.getByRole('link', { name: 'Noxid' }).click()
    await page.waitForURL('**/docs/http-controllers/frontends#noxid')
    await anchor('noxid')
    await open(path + '#frontends')
    await directory.getByRole('button', { name: 'Mobile & desktop' }).click()
    assert.equal(await logos.count(), 9)
    await fit()
    await directory.getByRole('link', { name: 'Flutter' }).click()
    await page.waitForURL('**/docs/http-controllers/mobile-desktop#flutter')
    await anchor('flutter')
  }
  await page.setViewportSize({ width: 1440, height: 940 })
  console.log('Frontend icons, filters and deep links passed')

  await open('/docs/getting-started')
  const directory = page.getByRole('navigation', { name: 'Guide chapters' })
  const first = await page.locator('.forest-prose').boundingBox()
  assert.ok((await directory.boundingBox()).y > first.y + first.height - 2, 'Start with the tutorial before its extensions')
  await open('/docs/orm-data')
  await directory.getByText('Browse all chapters').click()
  await directory.locator('li a[href$="/crud"]').waitFor()
  await directory.getByRole('link', { name: 'Join two tables →' }).click()
  await page.waitForURL('**/docs/orm-data/joins')
  await page.locator('nav[aria-label="Chapter location"]').waitFor()
  console.log('Tutorial order and ORM chapter shortcuts passed')

  const aiPath = '/docs/ai-workflows-mcp'
  await open(aiPath)
  const chapters = page.getByRole('navigation', { name: 'Guide chapters' })
  await chapters.locator('summary').filter({ hasText: 'Model Context Protocol' }).click()
  await chapters.locator('li a[href$="/mcp-server"]').click()
  await page.waitForURL('**' + aiPath + '/mcp-server')
  await page.locator('nav[aria-label="Chapter location"]').waitFor()
  const trails = page.getByRole('navigation', { name: 'Documentation trails' })
  await trails.locator('a[aria-current="page"][href$="/mcp-server"]').waitFor()
  await trails.locator('a[href$="/mcp-client"]').click()
  await page.waitForURL('**' + aiPath + '/mcp-client')
  await fit()
  await page.setViewportSize({ width: 375, height: 810 })
  await page.getByRole('button', { name: 'Browse trails' }).click()
  const menu = page.locator('#trail-menu')
  await menu.locator('a[aria-current="page"][href$="/mcp-client"]').waitFor()
  await menu.getByRole('searchbox').fill('MCP')
  await menu.locator('a[href$="/mcp-server"]').waitFor()
  assert.equal(await menu.locator('a[href$="/gemini"]').count(), 0, 'A matching parent should not hide chapter matches in unrelated results')
  await menu.getByRole('searchbox').fill('durable workflows')
  await menu.locator('a[href$="/durable-workflows"]').click()
  await page.waitForURL('**' + aiPath + '/durable-workflows')
  await menu.waitFor({ state: 'hidden' })
  await fit()
  await page.setViewportSize({ width: 1440, height: 940 })
  await page.locator('select[aria-label="Documentation version"]:visible').selectOption('v0.4.0')
  await page.waitForURL('**/versions/v0.4.0' + aiPath)
  // Nuxt updates the URL before the previous chapter has finished unmounting.
  await page.getByText(/Archived for v0\.4\.0/).waitFor()
  assert.equal(await chapters.count(), 0, 'Newest chapters must stay out of archived releases')
  const picker = page.locator('select[aria-label="Documentation version"]:visible')
  await picker.selectOption(stable)
  await page.waitForURL('**/versions/' + stable + aiPath)
  await page.getByText(/is the stable release/).waitFor()
  const version = new URL(await page.locator('#guide-outline a[href^="/llms.txt"]').getAttribute('href'), base)
  assert.equal(version.searchParams.get('version'), stable)
  const revision = version.searchParams.get('revision')
  assert.match(revision, /^[a-f0-9]{40}$/)
  await page.context().grantPermissions(['clipboard-read', 'clipboard-write'])
  await page.getByRole('button', { name: 'Copy Page Markdown' }).click()
  const markdown = await page.evaluate(() => navigator.clipboard.readText())
  assert.ok(markdown.startsWith('<!-- Forest ' + stable + ' · ' + revision))
  assert.ok(markdown.includes('/versions/' + stable + aiPath))
  await page.getByRole('button', { name: 'Search trails' }).click()
  await page.getByPlaceholder(/Find a guide/).fill('forest.New')
  await page.getByRole('button').filter({ hasText: 'forest.New' }).first().click()
  await page.waitForURL('**/versions/' + stable + '/reference/forest#New')
  await page.locator('#New a[href*="/blob/' + revision + '/"]').filter({ hasText: 'View source' }).waitFor()
  await picker.selectOption('checkout')
  await page.waitForURL(url => url.pathname === '/reference/forest' && url.hash === '#New')
  assert.equal(new URL(page.url()).pathname, '/reference/forest')
  console.log('Nested guide navigation, mobile filter, release-pinned search, copy and source links passed')

  await page.emulateMedia({ reducedMotion: 'no-preference' })
  await page.addInitScript(() => {
    if (location.pathname !== '/reference' || matchMedia('(prefers-reduced-motion: reduce)').matches) return
    // The frozen server-rendered SVG can emit animationstart before hydration.
    // Only count entrances that actually traverse the visible scene.
    window.walks = 0
    let previous
    function sample() {
      const actor = document.querySelector('.timber-actor.walking:not(.frozen)')
      if (actor && actor !== previous) window.walks++
      previous = actor
      if (location.pathname === '/reference') requestAnimationFrame(sample)
    }
    requestAnimationFrame(sample)
  })
  await open('/reference')
  await page.waitForFunction(() => window.walks > 0 && document.querySelector('.timber-actor:not(.walking)'))
  await panorama.locator('.timber-hit').click()
  await panorama.locator('.timber-actor .reacting').waitFor()
  await panorama.locator('.interact').click()
  await panorama.getByRole('button', { name: 'Pause animation' }).click()
  await panorama.getByRole('button', { name: 'Play animation' }).waitFor()
  await page.getByRole('button', { name: 'Switch Forest to Firefly Night' }).click()
  await page.locator('.panorama.night').waitFor()
  await page.getByRole('button', { name: 'Switch Forest to Sunlit Day' }).click()
  assert.equal(await page.evaluate(() => window.walks), 1, 'Timber should enter the API reference once')
  await page.emulateMedia({ reducedMotion: 'reduce' })

  await page.getByRole('button', { name: /Find a symbol/ }).click()
  await page.getByPlaceholder(/Find a guide/).fill('orm.Query')
  await page.getByRole('button').filter({ hasText: 'orm.Query' }).first().click()
  await page.waitForURL('**/reference/orm#Query')
  await anchor('Query')
  await page.locator('.declarations a[aria-current="location"][href="#Query"]').waitFor()
  await page.locator('#Query summary').click()
  assert.match(await page.locator('#Query details').innerText(), /go test -count=1/)
  await page.locator('select[aria-label="Documentation version"]:visible').selectOption('v0.4.0')
  await page.waitForURL('**/versions/v0.4.0/reference/orm#Query')
  await page.getByText(/Archived for/).waitFor()
  await anchor('Query')
  await open('/reference/forest#App.Close')
  await anchor('App.Close')
  await page.getByLabel('Filter symbols').fill('App.Bootstrap')
  assert.equal(await page.locator('.symbol').count(), 1)
  await open('/examples/starter')
  await page.getByLabel('Go source file').selectOption('main_test.go')
  await page.waitForURL('**/examples/starter?file=main_test.go')
  await page.locator('pre').last().getByText(/func Test/).waitFor()
  console.log('API lookup, switching versions and browsing source passed')

  await page.setViewportSize({ width: 375, height: 820 })
  for (const path of ['/docs', '/reference', '/reference/orm#Query', '/examples', '/examples/timberops', '/versions']) {
    await open(path)
    await fit()
    if (path.split('/').length === 2) await checkScene(path)
  }
  await page.emulateMedia({ reducedMotion: 'no-preference' })
  await open('/reference/orm#Query')
  const top = await page.locator('#Query').evaluate(el => el.getBoundingClientRect().top)
  const bottom = await page.locator('.declarations').evaluate(el => el.getBoundingClientRect().bottom)
  assert.ok(top >= bottom && top < bottom + 30, 'Mobile declaration hidden by sticky controls')
  await page.emulateMedia({ reducedMotion: 'reduce' })
  for (const tab of ['orm', 'cli', 'ai', 'resilience']) {
    const playground = '/playground?tab=' + tab
    await open(playground)
    await fit()
    await checkScene(playground)
    const guide = await page.getByRole('link', { name: 'Read the matching guide' }).getAttribute('href')
    const [path, id] = guide.split('#')
    const data = await (await page.request.get('/api' + path)).json()
    assert.ok(data.headings.some(h => h.id === id), 'Missing playground section ' + guide)
    if (tab === 'cli') {
      const select = label => page.getByRole('combobox', { name: label, exact: true })
      assert.ok(await select('Query layer').isDisabled())
      await select('Database').selectOption('sqlite')
      await select('Query layer').selectOption('sql')
      await select('Authentication').selectOption('jwt')
      await select('Frontend').selectOption('vue')
      await page.getByLabel('Include Dockerfile and Compose').check()
      const command = 'forest new acme-api --database sqlite --orm sql --auth jwt --frontend vue --docker'
      await page.getByText(command, { exact: true }).waitFor()
      await page.waitForURL(url => url.searchParams.get('docker') === '1')
      await fit()
      await page.reload()
      await page.getByText(command, { exact: true }).waitFor()
      await select('Frontend').selectOption('noxid')
      await page.getByText(command.replace('--frontend vue', '--frontend noxid'), { exact: true }).waitFor()
      await page.waitForURL(url => url.searchParams.get('frontend') === 'noxid')
      await page.reload()
      await page.getByRole('link', { name: 'Set up the Noxid compiler' }).waitFor()
      await fit()
      await page.getByRole('button', { name: 'Reset options and preview default files' }).click()
      await page.getByText('forest new acme-api', { exact: true }).waitFor()
    }
    if (tab === 'ai') {
      const range = page.locator('main input[type=range]').first()
      await range.press('Home')
      await page.waitForURL(url => url.searchParams.get('input') === '1000' && url.searchParams.get('cached') === '1000')
      await page.reload()
      assert.equal(await range.inputValue(), '1000')
    }
    if (tab === 'resilience') {
      await page.getByRole('button', { name: /Inject Upstream/ }).click()
      await page.getByRole('button', { name: /Inject Upstream/ }).click()
      await page.getByRole('button', { name: /HALF_OPEN/ }).click()
      await page.getByRole('button', { name: /Send Healthy/ }).click()
      await page.getByText('CLOSED', { exact: true }).waitFor()
    }
  }
  console.log('Mobile pages and all four playgrounds passed')

  const { pages } = await (await page.request.get('/api/docs')).json()
  for (const guide of pages.filter(p => !p.parentSlug)) {
    const path = '/docs/' + guide.slug
    await page.goto(path)
    await checkScene(path)
    await fit()
  }
  const sdkChapters = pages.filter(p => p.parentSlug === 'sdks')
  assert.ok(sdkChapters.length >= 8)
  for (const chapter of sdkChapters) {
    await open('/docs/' + chapter.slug)
    await checkScene('/docs/' + chapter.slug, '/docs/sdks')
    assert.equal(await panorama.getAttribute('data-landmark'), 'junction')
  }
  const example = pages.find(p => p.parentSlug === 'examples')
  await open('/docs/' + example.slug)
  await checkScene('/docs/' + example.slug, '/docs/examples')
  console.log(scenes.size, 'unique backgrounds, chapter continuity, Timber entrance and scene controls passed')

  await open('/')
  const park = page.locator('#park-explorer')
  await park.getByRole('button', { name: '3D map', exact: true }).click()
  const canvas = park.locator('canvas')
  await park.getByText('Whole valley', { exact: true }).waitFor()
  await canvas.evaluate(c => c.scrollIntoView({ block: 'center' }))
  await fit()
  const frames = new Set()
  for (const id of ['cabin', 'waterfall', 'mountain', 'bridge', 'zipline', 'watchtower']) {
    await park.locator('[data-spot="' + id + '"]').click()
    await canvas.evaluate(c => c.scrollIntoView({ block: 'center' }))
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
    const frame = await canvas.screenshot()
    assert.ok(frame.length > 6000, 'Empty 3D view for ' + id)
    frames.add(frame.toString('base64'))
  }
  assert.equal(frames.size, 6)
  await page.setViewportSize({ width: 1360, height: 900 })
  await park.getByText('Whole valley', { exact: true }).click()
  await park.getByRole('button', { name: 'Switch to night', exact: true }).click()
  await canvas.press('Enter')
  await park.getByRole('button', { name: 'Illustrated map', exact: true }).click()
  await park.locator('.timber').waitFor()
  await open('/?map=3d#park-explorer')
  await park.getByText('Whole valley', { exact: true }).waitFor()
  await fit()
  console.log('All six 3D destinations, overview, night mode and illustrated map passed')
  assert.deepEqual(failures, [])
} finally {
  if (failures.length) console.error(failures)
  await browser.close()
}
