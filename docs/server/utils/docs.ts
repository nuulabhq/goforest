import { Marked, type RendererObject } from 'marked'
import { createHighlighter, type Highlighter } from 'shiki'

export interface TocHeading {
  id: string
  text: string
  level: number
}

interface Chapter {
  parentSlug?: string
  chapterGroup?: string
  chapterNumber?: number
  chapterCount?: number
}

export interface DocMeta extends Chapter {
  checkoutOnly?: boolean
  slug: string
  file: string
  order: number
  title: string
  shortTitle: string
  section: string
  trail: string
  landmark: string
  landmarkId: string
  description: string
  readingMinutes: number
}

export interface DocPage extends DocMeta {
  html: string
  markdown: string
  headings: TocHeading[]
  prev: DocMeta | null
  next: DocMeta | null
}

interface GuideDescriptor extends Chapter {
  file: string
  slug: string
  shortTitle: string
  section: string
  trail: string
  landmark: string
  landmarkId: string
  description: string
}

export const GUIDE_CATALOG: GuideDescriptor[] = [
  {
    file: '01-getting-started.md',
    slug: 'getting-started',
    shortTitle: 'Getting Started',
    section: 'Fundamentals',
    trail: 'TRAIL 01',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'In this Go quickstart, build a working endpoint from an empty directory and move its behavior into a service.',
  },
  {
    file: '02-architecture-di.md',
    slug: 'architecture-di',
    shortTitle: 'Architecture, Modules & DI',
    section: 'Fundamentals',
    trail: 'TRAIL 02',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'Decide when to add a module. Share a price list between two features and test their dependency boundaries.',
  },
  {
    file: '03-http-controllers.md',
    slug: 'http-controllers',
    shortTitle: 'HTTP, Controllers & Versioning',
    section: 'HTTP & APIs',
    trail: 'TRAIL 03',
    landmark: 'Zipline Canopy',
    landmarkId: 'zipline',
    description: 'Match a route, validate input and describe responses with OpenAPI. Add versioning, uploads or an HTTP client.',
  },
  {
    file: '04-orm-data.md',
    slug: 'orm-data',
    shortTitle: 'ORM, Migrations & Caching',
    section: 'Data & Lakes',
    trail: 'TRAIL 04',
    landmark: 'River & Data Waterfall',
    landmarkId: 'waterfall',
    description: 'Model a table, read and write rows, join related data and check the SQL that runs inside a transaction.',
  },
  {
    file: '16-databases-datalakes-nosql.md',
    slug: 'databases-datalakes-nosql',
    shortTitle: 'Databases, Data Lakes & NoSQL',
    section: 'Data & Lakes',
    trail: 'TRAIL 05',
    landmark: 'River & Data Waterfall',
    landmarkId: 'waterfall',
    description: 'Choose a driver, connect a pool and compare how SQL, document and lakehouse clients read results.',
  },
  {
    file: '05-graphql.md',
    slug: 'graphql',
    shortTitle: 'GraphQL & DataLoader',
    section: 'HTTP & APIs',
    trail: 'TRAIL 06',
    landmark: 'Zipline Canopy',
    landmarkId: 'zipline',
    description: 'Define a resolver, batch related lookups and decide which operations clients may run.',
  },
  {
    file: '06-security-auth.md',
    slug: 'security-auth',
    shortTitle: 'Security, Auth & Passport',
    section: 'Security',
    trail: 'TRAIL 07',
    landmark: 'Granite Mountain Gate',
    landmarkId: 'mountain',
    description: 'Authenticate a request, check permissions and rotate refresh tokens. Follow a rejected request through each step.',
  },
  {
    file: '07-microservices.md',
    slug: 'microservices',
    shortTitle: 'Microservices (TCP / gRPC / Redis)',
    section: 'Distributed & Realtime',
    trail: 'TRAIL 08',
    landmark: 'Zipline Canopy',
    landmarkId: 'zipline',
    description: 'Decide between a reply and an event. Follow a message from its sender through a service handler.',
  },
  {
    file: '08-realtime-webhooks.md',
    slug: 'realtime-webhooks',
    shortTitle: 'WebSockets, SSE & Webhooks',
    section: 'Distributed & Realtime',
    trail: 'TRAIL 09',
    landmark: 'Zipline Canopy',
    landmarkId: 'zipline',
    description: 'Stream updates to a browser, join a WebSocket room or verify a webhook before processing it.',
  },
  {
    file: '15-reliability-standalone.md',
    slug: 'reliability-standalone',
    shortTitle: 'Reliability & Standalone Apps',
    section: 'Reliability',
    trail: 'TRAIL 10',
    landmark: 'Timber Dam & Bridge',
    landmarkId: 'bridge',
    description: 'Bound retries, protect a write against duplicates and shut down a server or background job cleanly.',
  },
  {
    file: '09-batteries-ecosystem.md',
    slug: 'batteries-ecosystem',
    shortTitle: 'Storage, Mail, CQRS, Flags & i18n',
    section: 'Ecosystem Batteries',
    trail: 'TRAIL 11',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'Publish a trail closure, clear cached listings and notify visitors in their preferred language.',
  },
  {
    file: '10-ai-workflows-mcp.md',
    slug: 'ai-workflows-mcp',
    shortTitle: 'AI SDK, RAG, Workflows & MCP',
    section: 'AI & Automation',
    trail: 'TRAIL 12',
    landmark: 'Fire-Lookout Watchtower',
    landmarkId: 'watchtower',
    description: 'Generate a response, let an agent call a tool and pause a workflow for human approval.',
  },
  {
    file: '11-testing-e2e.md',
    slug: 'testing-e2e',
    shortTitle: 'Testing & Live-TCP E2E',
    section: 'Quality & Ops',
    trail: 'TRAIL 13',
    landmark: 'Timber Dam & Bridge',
    landmarkId: 'bridge',
    description: 'Replace a dependency, send a request and verify the result in memory or over a real connection.',
  },
  {
    file: '12-observability-benchmarks.md',
    slug: 'observability-benchmarks',
    shortTitle: 'Observability, Observe MCP & Benchmarks',
    section: 'Quality & Ops',
    trail: 'TRAIL 14',
    landmark: 'Fire-Lookout Watchtower',
    landmarkId: 'watchtower',
    description: 'Measure a route, find a failed lookup in a trace and inspect the same data with an MCP client.',
  },
  {
    file: '13-cli-deployment.md',
    slug: 'cli-deployment',
    shortTitle: 'CLI & Deployment',
    section: 'Quality & Ops',
    trail: 'TRAIL 15',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'Generate a feature, check that its routes are active and build a service binary for deployment.',
  },
  {
    file: '14-examples.md',
    slug: 'examples',
    shortTitle: '24 Example Applications',
    section: 'Examples',
    trail: 'TRAIL 16',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'Run an example locally. Follow a refund approval, reconcile an export or check that two tenants stay isolated.',
  },
  {
    file: '17-learn.md',
    slug: 'learn',
    shortTitle: 'Learn by Building',
    section: 'Fundamentals',
    trail: 'TRAIL 17',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'Build a trail log with a typed HTTP route, validation, storage, tests and OpenAPI.',
  },
  {
    file: '18-troubleshooting.md',
    slug: 'troubleshooting',
    shortTitle: 'Troubleshooting',
    section: 'Maintenance',
    trail: 'TRAIL 18',
    landmark: 'Fire Lookout',
    landmarkId: 'watchtower',
    description: 'Find a runtime error, reproduce it, and check the fix.',
  },
  {
    file: '19-upgrading.md',
    slug: 'upgrading',
    shortTitle: 'Upgrading Forest',
    section: 'Maintenance',
    trail: 'TRAIL 19',
    landmark: 'Timber Dam & Bridge',
    landmarkId: 'bridge',
    description: 'Move between releases with migration examples and checks.',
  },
  {
    file: '20-compatibility.md',
    slug: 'compatibility',
    shortTitle: 'Compatibility',
    section: 'Maintenance',
    trail: 'TRAIL 20',
    landmark: 'River & Data Waterfall',
    landmarkId: 'waterfall',
    description: 'Check Go versions, driver requirements, tested operations and integration limits.',
  },
  {
    file: '21-sdks.md',
    slug: 'sdks',
    shortTitle: 'Client SDKs',
    section: 'SDKs',
    trail: 'TRAIL 21',
    landmark: 'Pine Junction',
    landmarkId: 'junction',
    description: 'Connect a web or mobile app to Forest. Sign in, load related records and keep a session across servers.',
  },
]

const FILE_TO_SLUG = new Map(GUIDE_CATALOG.map((g) => [g.file, g.slug]))

let cachedHighlighter: Promise<Highlighter> | null = null
const cachedPages = new Map<string, Promise<DocPage[]>>()

// Keep guide paths stable even when their title or catalog position changes.
const related: Record<string, [api: string, example: string, playground?: string]> = {
  'getting-started': ['forest#Handle', 'starter', 'cli'],
  'architecture-di': ['forest#Provider', 'trailshop', 'cli'],
  'http-controllers': ['forest#HandleNoBody', 'starter', 'cli'],
  'orm-data': ['orm#Query', '18_data_etl_pipeline', 'orm'],
  'databases-datalakes-nosql': ['datalake#NewIcebergREST', '18_data_etl_pipeline', 'orm'],
  'graphql': ['graphql#NewDataLoader', '03_crm_pipeline'],
  'security-auth': ['auth#NewPassport', '19_social_oauth_hub'],
  'microservices': ['microservice#NewTCPServer', '10_api_gateway', 'resilience'],
  'realtime-webhooks': ['forest#NewWSGateway', '09_realtime_chat'],
  'reliability-standalone': ['resilience#NewPolicy', '10_api_gateway', 'resilience'],
  'batteries-ecosystem': ['cache#NewMemory', '07_feature_flag_service'],
  'ai-workflows-mcp': ['ai#GenerateText', '16_ai_support_agent', 'ai'],
  'testing-e2e': ['testing#New', 'starter'],
  'observability-benchmarks': ['trace#NewMiddleware', 'timberops', 'ai'],
  'cli-deployment': ['version#String', 'starter', 'cli'],
  sdks: ['blueprint/services#New', 'trailshop', 'cli'],
  examples: ['forest#NewModule', 'timberdesk', 'cli'],
  learn: ['forest#Handle', 'starter', 'cli'],
  troubleshooting: ['forest#Provider', 'starter', 'resilience'],
  upgrading: ['version#String', 'timberops', 'cli'],
  compatibility: ['orm#OpenSQL', '18_data_etl_pipeline', 'orm'],
}

// A directory next to a numbered guide is its table of contents. The order
// lives in filenames so inserting a chapter never changes a published URL.
function chapterGroup(parent: GuideDescriptor, order: number) {
  if (parent.slug === 'sdks') {
    if (order < 5) return 'Clients & data'
    if (order < 7) return 'Authentication & sessions'
    return 'Account email'
  }
  if (parent.slug !== 'ai-workflows-mcp') return parent.shortTitle
  if (order < 6) return 'Models & providers'
  if (order < 8) return 'Gateway & routing'
  if (order < 20) return 'AI SDK'
  if (order < 30) return 'Agents & tools'
  if (order < 40) return 'Retrieval, memory & evaluation'
  if (order < 50) return 'Model Context Protocol'
  if (order < 53) return 'Workflows'
  if (order < 57) return 'Queues & scheduling'
  return 'Connections & workspaces'
}

const sectionOrder = [
  'Fundamentals',
  'HTTP & APIs',
  'SDKs',
  'Data & Lakes',
  'Security',
  'Distributed & Realtime',
  'Reliability',
  'Ecosystem Batteries',
  'AI & Automation',
  'Quality & Ops',
  'Examples',
  'Maintenance',
]

// Keep page turns in the same sequence as the sidebar. Trail IDs and old
// release manifests keep their original numbering.
const readingOrder = [...GUIDE_CATALOG].sort((a, b) => {
  const section = sectionOrder.indexOf(a.section) - sectionOrder.indexOf(b.section)
  if (section || a.section !== 'Fundamentals') return section
  const start = ['getting-started', 'learn', 'architecture-di']
  return start.indexOf(a.slug) - start.indexOf(b.slug)
})

export async function guideCatalog(archive?: string[]): Promise<GuideDescriptor[]> {
  const files = (archive ?? await useStorage('assets:guides').getKeys()).map(key => key.replaceAll(':', '/')).sort()
  const guides = archive ? GUIDE_CATALOG : readingOrder
  return guides.flatMap(parent => {
    if (archive && !archive.includes(parent.file)) return []
    const chapters: GuideDescriptor[] = []
    for (const file of files) {
      const match = /^([^/]+)\/(\d+)-([a-z0-9-]+)\.md$/.exec(file)
      if (!match || match[1] !== parent.slug) continue
      chapters.push({
        ...parent, file, slug: parent.slug + '/' + match[3], parentSlug: parent.slug,
        chapterNumber: chapters.length + 1, chapterGroup: chapterGroup(parent, Number(match[2])),
      })
    }
    return [{ ...parent, chapterCount: chapters.length }, ...chapters]
  })
}

function guideResources(slug: string) {
  if (!related[slug]) return ''
  const [api, example, tab] = related[slug]!
  const links = [
    '[`' + api.replace('#', '.') + '`](/reference/' + api + ')',
    '[Run `' + example + '` and its tests](/examples/' + example + ')',
  ]
  if (tab) links.push('[Open playground](/playground?tab=' + tab + ')')
  return '\n\n**Related resources** · ' + links.join(' · ') + '\n'
}

function getHighlighter() {
  if (!cachedHighlighter) {
    cachedHighlighter = createHighlighter({
      themes: ['github-dark-dimmed'],
      langs: ['go', 'sql', 'bash', 'sh', 'json', 'yaml', 'graphql', 'dockerfile', 'typescript', 'javascript', 'jsx', 'tsx', 'html', 'astro', 'vue', 'svelte', 'kotlin', 'swift', 'dart', 'xml', 'razor', 'toml', 'text', 'http', 'makefile'],
    })
  }
  return cachedHighlighter
}

function slugifyHeading(text: string): string {
  return text
    .toLowerCase()
    .replace(/<[^>]+>/g, '')
    .replace(/[`*_~]/g, '')
    .replace(/[^a-z0-9\s-]/g, '')
    .trim()
    .replace(/\s+/g, '-')
}

function escapeHtml(s: string): string {
  return s
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
}

// Marked has already escaped these strings for HTML. Vue escapes the TOC
// labels a second time unless we give it plain text.
function headingLabel(text: string) {
  return text.replaceAll('&quot;', '"').replaceAll('&#39;', "'")
    .replaceAll('&lt;', '<').replaceAll('&gt;', '>').replaceAll('&amp;', '&')
}

// Long calls and paths can wrap between components without changing copied code.
function wrapTableCode(html: string) {
  return html.replace(/<code>([^<]+)<\/code>/g, (_, code: string) => {
    const wrapped = code.replace(/\.(?=[a-zA-Z_])|[\/_]|\((?!\))/g, '$&<wbr>')
    return `<code>${wrapped}</code>`
  })
}

function stripTitleH1(md: string): { title: string; body: string } {
  const lines = md.replace(/\r\n/g, '\n').split('\n')
  if (lines[0]?.startsWith('# ')) {
    return {
      title: lines[0].slice(2).trim(),
      body: lines.slice(1).join('\n').trimStart(),
    }
  }
  return { title: '', body: md }
}

export async function getAllDocPages(version = useRuntimeConfig().public.forestVersion) {
  if (!cachedPages.has(version)) cachedPages.set(version, renderPages(version))
  return cachedPages.get(version)!
}

function archiveMarkdown(raw: string, base: string) {
  // Normalize both legacy filenames and root-relative links in copied Markdown,
  // the AI text bundle and the rendered page. Preserve literal code examples.
  const marked = new Marked()
  const tokens = marked.lexer(raw)
  return tokens.map(block => {
    let text = block.raw
    marked.walkTokens([block], token => {
      if (token.type !== 'link') return
      const [path = '', hash] = token.href.replace(/^\.\//, '').split('#')
      const target = FILE_TO_SLUG.has(path) ? '/docs/' + FILE_TO_SLUG.get(path) : path
      if (!/^\/(docs|reference)(\/|$)/.test(target)) return
      const pinned = base + target + (hash ? '#' + hash : '')
      text = text.replaceAll(token.raw, token.raw.replace('](' + token.href, '](' + pinned))
    })
    return text
  }).join('')
}

async function renderPages(version: string): Promise<DocPage[]> {
  const versions = await releases()
  const release = versions.find(r => r.version === version)!
  const published = new Set(versions.find(r => r.version === useRuntimeConfig().public.forestStable)?.guides)
  // Only flag guides that require development binaries. A new tutorial
  // using published APIs can be read without cloning Forest.
  const needsSource = (guide: GuideDescriptor) => !archived && !published.has(guide.file) && (
    guide.slug === 'sdks' || guide.parentSlug === 'sdks' || guide.slug === 'learn/shop'
    || /^cli-deployment\/(blueprints|generated-apis|generated-apps|schema-inspection|blueprint-agents)$/.test(guide.slug)
  )
  const archived = version !== useRuntimeConfig().public.forestVersion
  const base = archived ? '/versions/' + version : ''
  const catalog = await guideCatalog(archived ? release.guides : undefined)
  const hl = await getHighlighter()
  const loadedLangs = new Set(hl.getLoadedLanguages())

  const metas: DocMeta[] = []
  const rawContents: string[] = []

  const contents = await Promise.all(catalog.map(async desc => {
    if (archived) return archiveMarkdown(await manual<string>(version + '/guides/' + desc.file), base)
    const source = await useStorage('assets:guides').getItemRaw(desc.file)
    if (source == null) throw new Error('Missing guide ' + desc.file)
    let text = Buffer.from(source).toString('utf8')
    if (desc.slug === 'examples') {
      text = text.replace(/\| `examples\/([a-z0-9_]+)` \|/g, '| [`examples/$1`](/examples/$1) |')
    }
    return text + guideResources(desc.slug)
  }))
  catalog.forEach((desc, idx) => {
    const raw = contents[idx]!
    const { title, body } = stripTitleH1(raw)
    const intro = body.split(/\n\s*\n/, 1)[0]!.replace(/\[([^\]]+)\]\([^)]+\)/g, '$1').replace(/[`*]/g, '').replace(/\s+/g, ' ')
    if (desc.parentSlug && (!title || !intro)) throw new Error('Missing title or introduction in ' + desc.file)
    const words = raw.split(/\s+/).filter(Boolean).length
    metas.push({
      ...desc,
      checkoutOnly: needsSource(desc) || undefined,
      order: idx + 1,
      title: title || desc.shortTitle,
      shortTitle: desc.parentSlug ? title : desc.shortTitle,
      description: desc.parentSlug ? intro : desc.description,
      readingMinutes: Math.max(2, Math.round(words / 220)),
    })
    rawContents.push(raw)
  })

  const pages: DocPage[] = metas.map((meta, idx) => {
    const raw = rawContents[idx] ?? ''
    const { body } = stripTitleH1(raw)
    const headings: TocHeading[] = []
    const seenIds = new Map<string, number>()

    const renderer: RendererObject = {
      heading({ tokens, depth }) {
        const text = this.parser.parseInline(tokens)
        const plain = text.replace(/<[^>]+>/g, '')
        let id = slugifyHeading(plain) || `section-${headings.length + 1}`
        const count = seenIds.get(id) ?? 0
        seenIds.set(id, count + 1)
        if (count > 0) id = `${id}-${count}`

        if (depth === 2 || depth === 3) {
          headings.push({ id, text: headingLabel(plain), level: depth })
        }
        const legacyAnchor = meta.slug === 'cli-deployment' && id === '5-makefile-targets-amp-release-versioning'
          ? '<span id="5-makefile-targets-amp-release-versioning-v010" class="legacy-anchor"></span>' : ''
        return legacyAnchor + `<h${depth} id="${id}" tabindex="-1">${text}</h${depth}>\n`
      },
      table({ header, rows }) {
        // A single DOM table serves both layouts. Explicit roles keep the
        // header relationships intact when narrow screens stack the cells.
        const titles = header.map(cell => this.parser.parseInline(cell.tokens))
        const labels = titles.map(title => title.replace(/<[^>]+>/g, ''))
        const columns = titles.map(title => `<th role="columnheader" scope="col">${title}</th>`).join('')
        const body = rows.map(row => {
          const cells = row.map((cell, i) => {
            const value = wrapTableCode(this.parser.parseInline(cell.tokens))
            return `<td role="cell"><span class="cell-label" aria-hidden="true">${labels[i]}</span>${value}</td>`
          }).join('')
          return `<tr role="row">${cells}</tr>`
        }).join('')
        const section = headings.at(-1)
        const name = escapeHtml(section?.text ?? meta.shortTitle)
        return `<div class="table-frame"><div class="table-scroll" tabindex="0" role="region" aria-label="${name}">
          <table role="table" aria-label="${name}">
            <thead role="rowgroup"><tr role="row">${columns}</tr></thead>
            <tbody role="rowgroup">${body}</tbody>
          </table>
        </div></div>\n`
      },
      code({ text, lang }) {
        const rawLang = (lang || 'text').toLowerCase().trim()
        if (rawLang === 'mermaid') {
          const encoded = Buffer.from(text, 'utf8').toString('base64')
          return `<div class="mermaid-block my-5 rounded-xl border border-[var(--border)] bg-[var(--bg-elevated)] p-4 overflow-x-auto" data-mermaid="${encoded}"></div>\n`
        }
        const shikiLang = loadedLangs.has(rawLang) ? rawLang : 'text'
        const highlighted = hl.codeToHtml(text, {
          lang: shikiLang,
          theme: 'github-dark-dimmed',
        })
        const encodedCopy = Buffer.from(text, 'utf8').toString('base64')
        const sourceLabel = meta.checkoutOnly ? ' · Source checkout required' : ''
        return `<div class="code-block-wrap"><div class="code-block-header"><span>${escapeHtml(rawLang)}${sourceLabel}</span><button type="button" class="copy-code-btn cursor-pointer rounded px-2 py-0.5 text-[11px] font-semibold text-emerald-300 hover:bg-emerald-500/20 transition" data-code="${encodedCopy}">Copy</button></div>${highlighted}</div>\n`
      },
      link({ href, title, tokens }) {
        let target = href || '#'
        const [clean = '', hash] = target.replace(/^\.\//, '').split('#')
        if (FILE_TO_SLUG.has(clean)) {
          target = base + '/docs/' + FILE_TO_SLUG.get(clean) + (hash ? '#' + hash : '')
        }
        const label = this.parser.parseInline(tokens)
        const isExternal = /^https?:\/\//.test(target)
        const titleAttr = title ? ` title="${escapeHtml(title)}"` : ''
        const extAttr = isExternal ? ' target="_blank" rel="noopener noreferrer"' : ''
        return `<a href="${escapeHtml(target)}"${titleAttr}${extAttr}>${label}</a>`
      },
    }

    const marked = new Marked({ gfm: true, breaks: false })
    marked.use({ renderer })
    // The chapter introduction already appears in the illustrated signpost.
    const article = meta.parentSlug ? body.replace(/^[\s\S]*?\n\s*\n/, '') : body
    const html = marked.parse(article) as string

    return {
      ...meta,
      html,
      markdown: raw,
      headings,
      prev: idx > 0 ? (metas[idx - 1] ?? null) : null,
      next: idx < metas.length - 1 ? (metas[idx + 1] ?? null) : null,
    }
  })

  return pages
}

export async function getDocBySlug(slug: string, version?: string): Promise<DocPage | null> {
  const pages = await getAllDocPages(version)
  return pages.find((p) => p.slug === slug) ?? null
}

export interface NavSection {
  title: string
  items: DocMeta[]
}

export async function getNavSections(version?: string): Promise<NavSection[]> {
  const pages = await getAllDocPages(version)
  const map = new Map<string, DocMeta[]>()
  for (const p of pages) {
    const { html: _h, markdown: _m, headings: _hd, prev: _pr, next: _nx, ...meta } = p
    const list = map.get(meta.section) ?? []
    list.push(meta)
    map.set(meta.section, list)
  }
  return sectionOrder
    .filter((s) => map.has(s))
    .map((title) => ({ title, items: map.get(title)! }))
}

// Match the renderer's outline order, including repeated titles. Parsing Markdown
// keeps heading-like lines inside code fences out of the outline.
export function guideSection(page: DocPage, id: string) {
  const index = page.headings.findIndex(h => h.id === id)
  if (index < 0 && id !== 'guide-start') return
  const tokens = new Marked().lexer(page.markdown)
  let current = -1
  let content = ''
  for (const token of tokens) {
    if (token.type === 'heading' && (token.depth === 2 || token.depth === 3)) {
      if (current >= index && token.depth <= (page.headings[index]?.level ?? 3)) break
      current++
    }
    if (current >= index) content += token.raw
  }
  return content.trimEnd()
}
