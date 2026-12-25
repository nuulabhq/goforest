// In docs/, run node tests/layout.mjs against the running docs site.
// DOCS_URL overrides the default local origin. Pass chromium or webkit to isolate an engine.
import assert from 'node:assert/strict'
import { readFileSync, readdirSync } from 'node:fs'
import { join } from 'node:path'
import { marked } from 'marked'
import { chromium, webkit } from 'playwright'

const base = process.env.DOCS_URL || 'http://localhost:4500'
const content = join(import.meta.dirname, '../content')
const widths = [375, 768, 1360]
const response = await fetch(new URL('/api/docs', base), { signal: AbortSignal.timeout(30_000) })
assert.equal(response.status, 200, 'Guide catalog')
const { pages } = await response.json()
const files = readdirSync(content, { recursive: true }).filter(file => file.endsWith('.md'))
assert.ok(files.length > 0)
assert.deepEqual(pages.map(p => p.file).sort(), files.sort(), 'Each guide must appear in the catalog once')
assert.equal(new Set(pages.map(p => p.slug)).size, files.length, 'Duplicate guide slug')

// Derive expectations from Markdown so an empty renderer, missing table or
// dropped heading cannot make a test pass just by having fewer elements.
for (const guide of pages) {
  guide.columns = []
  guide.headings = 0
  guide.diagrams = 0
  marked.walkTokens(marked.lexer(readFileSync(join(content, guide.file), 'utf8')), token => {
    if (token.type === 'code' && token.lang === 'mermaid') guide.diagrams++
    if (token.type === 'table') guide.columns.push({ columns: token.header.length, rows: token.rows.length })
    if (token.type === 'heading' && [2, 3].includes(token.depth)) guide.headings++
  })
  assert.ok(guide.headings > 0, guide.slug)
}

// Runs inside the browser, after Vue has placed the outline for this viewport.
function inspectArticle({ columns, headings }) {
  const prose = document.querySelector('.forest-prose')
  const require = (ok, message) => { if (!ok) throw new Error(message) }
  const overflow = el => el.scrollWidth > el.clientWidth + 2
  require(!overflow(document.documentElement), 'Page scrolls horizontally')
  const banner = document.querySelector('.trail-banner').getBoundingClientRect()
  const heading = document.querySelector('.trail-banner .heading').getBoundingClientRect()
  require(heading.top >= banner.top - 1 && heading.bottom <= banner.bottom + 1, 'Clipped guide introduction')
  const article = prose.getBoundingClientRect()
  require(article.left >= -1 && article.left + prose.scrollWidth <= innerWidth + 1, 'Article extends past viewport')
  const targets = [document.getElementById('guide-start'), ...prose.querySelectorAll('h2, h3')]
  const links = [...document.querySelectorAll('#guide-outline li a')]
  require(targets.length === headings + 1 && targets.length === links.length, 'Incomplete outline')
  targets.forEach((target, index) => {
    require(target?.id && document.getElementById(target.id) === target, 'Missing or duplicate heading ID')
    require(links[index].hash === '#' + target.id && links[index].textContent.trim(), 'Bad link for ' + target.id)
  })
  const tables = [...prose.querySelectorAll('table')]
  require(tables.length === columns.length, 'Missing or unexpected table')
  for (const [i, table] of tables.entries()) {
    const viewport = table.closest('.table-scroll')
    const name = 'Table ' + (i + 1) + ' '
    require(viewport && viewport.clientWidth && viewport.tabIndex === 0, name + 'needs a keyboard-accessible viewport')
    const labels = [...table.querySelectorAll('thead th[scope=col]')].map(th => th.textContent.trim())
    require(labels.length === columns[i].columns && labels.every(Boolean), name + 'missing column headers')
    const rows = table.querySelectorAll('tbody tr')
    require(rows.length === columns[i].rows, name + 'missing rows')
    const cards = getComputedStyle(table).display === 'block'
    const narrow = viewport.clientWidth < 38 * parseFloat(getComputedStyle(document.documentElement).fontSize)
    require(cards === narrow, name + 'wrong layout for article width')
    if (cards) require(!overflow(viewport), name + 'cards scroll sideways')
    for (const row of rows) {
      require(row.cells.length === labels.length, name + 'wrong column count')
      for (const cell of row.cells) {
        const label = cell.querySelector('.cell-label')
        const field = name + labels[cell.cellIndex]
        require(label?.textContent.trim() === labels[cell.cellIndex], field + ' has the wrong label')
        require(!!label.offsetHeight === cards, field + ' label visibility')
        require(cell.clientWidth > 0 && !overflow(cell), field + ' clips its content')
      }
    }
    // Wide reference tables may scroll within their own region. A reader must
    // be able to reach the final column without scrolling the whole article.
    if (!cards) {
      require([...table.querySelectorAll('th')].every(th => !overflow(th) && th.clientHeight < 125), name + 'squashed header')
      viewport.scrollLeft = viewport.scrollWidth
      require(table.getBoundingClientRect().right <= viewport.getBoundingClientRect().right + 2, name + 'last column unreachable')
      viewport.scrollLeft = 0
    }
  }
}

async function checkDiagrams(page, guide) {
  const diagrams = page.locator('.forest-prose .mermaid-block')
  assert.equal(await diagrams.count(), guide.diagrams, 'Missing diagram container')
  if (!guide.diagrams) return

  const read = async () => {
    await page.waitForFunction(() => [...document.querySelectorAll('.mermaid-block')].every(el => el.textContent.trim()))
    return diagrams.evaluateAll(blocks => blocks.map(block => {
      const svg = block.querySelector('svg')
      if (!svg || svg.querySelector('.error-icon') || svg.clientWidth <= 0 || svg.clientHeight <= 0) {
        throw new Error('Diagram did not render: ' + block.innerText.slice(0, 80))
      }
      if (block.getBoundingClientRect().right > innerWidth + 1) throw new Error('Diagram extends past viewport')
      return svg.id
    }))
  }
  let ids = await read()
  for (const mode of ['Firefly Night', 'Sunlit Day']) {
    await page.getByRole('button', { name: 'Switch Forest to ' + mode }).click()
    await page.waitForFunction(old => old.every(id => !document.getElementById(id)), ids)
    ids = await read()
  }
}

async function checkOutline(page, width, guide) {
  const mobile = width < 1024
  const nav = page.getByRole('navigation', { name: 'On this page', exact: true })
  const button = nav.locator('button[aria-controls="guide-outline"]')
  const panel = nav.locator('#guide-outline')
  await (mobile ? button : panel).waitFor({ state: 'visible' })
  await page.evaluate(() => window.scrollTo({ top: 0, behavior: 'instant' }))
  await page.waitForSelector('#guide-outline a[aria-current="location"][href="#guide-start"]', { state: 'attached' })
  await page.evaluate(inspectArticle, { columns: guide.columns, headings: guide.headings })
  if (mobile) {
    assert.equal(await button.getAttribute('aria-expanded'), 'false')
    if (width === widths[0] && guide === pages[0]) {
      await button.press('Enter')
      await panel.waitFor({ state: 'visible' })
      await page.keyboard.press('Escape')
      await panel.waitFor({ state: 'hidden' })
      assert.ok(await button.evaluate(el => el === document.activeElement), 'Escape should restore focus')
    }
    await button.click()
    await panel.waitFor({ state: 'visible' })
    assert.equal(await button.getAttribute('aria-expanded'), 'true')
  } else {
    assert.equal(await button.count(), 0, 'Desktop should show a fixed outline')
  }

  // The last section may be too short to scroll all the way to the top.
  const index = width === 768 ? guide.headings : Math.ceil(guide.headings / 2)
  const link = panel.locator('li a').nth(index)
  const target = await link.getAttribute('href')
  await link.click()
  if (mobile) await panel.waitFor({ state: 'hidden' })
  await page.waitForFunction(hash => {
    const current = document.querySelector('#guide-outline a[aria-current="location"]')
    const heading = document.getElementById(hash.slice(1))
    const top = heading.getBoundingClientRect().top
    return location.hash === hash && current?.hash === hash && scrollY > 0 &&
      top >= document.querySelector('.site-header').getBoundingClientRect().bottom - 1 && top < innerHeight
  }, target)
  const position = await nav.evaluate((el, hash) => {
    const rect = el.getBoundingClientRect()
    return {
      top: rect.top, left: rect.left, bottom: rect.bottom, right: rect.right,
      header: document.querySelector('.site-header').getBoundingClientRect().bottom,
      heading: document.getElementById(hash.slice(1)).getBoundingClientRect().top,
      article: document.querySelector('#guide-start').getBoundingClientRect().right,
    }
  }, target)
  assert.ok(position.top >= position.header - 1 && position.top <= position.header + 40, 'Outline did not follow scroll')
  assert.ok(position.right <= width + 2, 'Outline fell outside the viewport')
  if (mobile) {
    assert.ok(position.heading >= position.bottom, 'Sticky menu covers the selected heading')
    assert.equal(await button.getAttribute('aria-expanded'), 'false')
  } else {
    assert.ok(position.left >= position.article, 'Desktop outline must be to the right of the article')
  }
}

async function run(engine) {
  const browser = await engine.launch()
  try {
    const page = await browser.newPage({ viewport: { width: widths[0], height: 820 }, reducedMotion: 'reduce' })
    page.setDefaultTimeout(10_000)
    const errors = []
    page.on('pageerror', error => errors.push(error.stack || error.message))
    for (const guide of pages) {
      let width = widths[0]
      try {
        await page.setViewportSize({ width, height: 820 })
        const res = await page.goto(new URL('/docs/' + guide.slug, base).href, { timeout: 30_000 })
        assert.equal(res.status(), 200)
        await page.locator('.forest-prose').waitFor()
        await page.locator('#mobile-outline button[aria-controls="guide-outline"]').waitFor()
        await checkDiagrams(page, guide)
        await page.evaluate(() => document.fonts.ready.then(() => true))
        for (width of widths) {
          await page.setViewportSize({ width, height: 820 })
          await checkOutline(page, width, guide)
          assert.deepEqual(errors, [], 'Uncaught page exception')
        }
      } catch (error) {
        throw new Error(engine.name() + ' /docs/' + guide.slug + ' at ' + width + 'px', { cause: error })
      }
    }
    const tables = pages.flatMap(page => page.columns)
    const cells = tables.reduce((n, table) => n + table.columns * table.rows, 0)
    console.log('PASS', engine.name(), pages.length, 'guides,', pages.reduce((n, g) => n + g.diagrams, 0), 'diagrams,', tables.length, 'tables,', cells, 'cells at', widths.join(', '), 'px')
  } finally {
    await browser.close()
  }
}

const engines = { chromium, webkit }
const requested = process.argv.slice(2)
for (const name of requested.length ? requested : Object.keys(engines)) {
  assert.ok(Object.hasOwn(engines, name), 'Expected chromium or webkit')
  await run(engines[name])
}
