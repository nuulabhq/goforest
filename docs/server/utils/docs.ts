import { readFileSync, readdirSync } from 'node:fs'
import { join, resolve } from 'node:path'
import { Marked } from 'marked'
import { createHighlighter, type Highlighter } from 'shiki'

export interface TocHeading {
  id: string
  text: string
  level: number
}

export interface DocMeta {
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

interface GuideDescriptor {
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
    description: 'Install Forest, scaffold your first modular Go API, and explore project conventions.',
  },
  {
    file: '02-architecture-di.md',
    slug: 'architecture-di',
    shortTitle: 'Architecture, Modules & DI',
    section: 'Fundamentals',
    trail: 'TRAIL 02',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'NestJS-style Modules, Singleton/Request/Transient DI scopes, Bind, and lifecycle hooks.',
  },
  {
    file: '03-http-controllers.md',
    slug: 'http-controllers',
    shortTitle: 'HTTP, Controllers & Versioning',
    section: 'HTTP & APIs',
    trail: 'TRAIL 03',
    landmark: 'Zipline Canopy',
    landmarkId: 'zipline',
    description: 'Fastify-speed typed Handle[Req, Res], OpenAPI 3.1, API Versioning, Uploads, Views, and Compression.',
  },
  {
    file: '04-orm-data.md',
    slug: 'orm-data',
    shortTitle: 'ORM, Migrations & Caching',
    section: 'Data & Lakes',
    trail: 'TRAIL 04',
    landmark: 'River & Data Waterfall',
    landmarkId: 'waterfall',
    description: 'Drizzle + Prisma 8-class pure-Go ORM, Col[T] expressions, Preloads, iter.Seq2 streaming, RLS, pgvector, and Tiered Cache.',
  },
  {
    file: '16-databases-datalakes-nosql.md',
    slug: 'databases-datalakes-nosql',
    shortTitle: 'Databases, Data Lakes & NoSQL',
    section: 'Data & Lakes',
    trail: 'TRAIL 05',
    landmark: 'River & Data Waterfall',
    landmarkId: 'waterfall',
    description: '21 SQL/Warehouse/Lakehouse dialects, Time Travel, 9 pure-Go HTTP Data Lake executors, and 8 NoSQL stores.',
  },
  {
    file: '05-graphql.md',
    slug: 'graphql',
    shortTitle: 'GraphQL & DataLoader',
    section: 'HTTP & APIs',
    trail: 'TRAIL 06',
    landmark: 'Zipline Canopy',
    landmarkId: 'zipline',
    description: 'Code-first Queries, Mutations, WS/SSE Subscriptions, concurrent DataLoader, Federation v2, and APQ.',
  },
  {
    file: '06-security-auth.md',
    slug: 'security-auth',
    shortTitle: 'Security, Auth & Passport',
    section: 'Security',
    trail: 'TRAIL 07',
    landmark: 'Granite Mountain Gate',
    landmarkId: 'mountain',
    description: 'Pure-Go Passport strategies, JWT/EdDSA, OAuth2 PKCE, OIDC, CASL Abilities, Helmet, CORS, CSRF, and Throttle.',
  },
  {
    file: '07-microservices.md',
    slug: 'microservices',
    shortTitle: 'Microservices (TCP / gRPC / Redis)',
    section: 'Distributed & Realtime',
    trail: 'TRAIL 08',
    landmark: 'Zipline Canopy',
    landmarkId: 'zipline',
    description: 'Typed RPC and wildcard pub/sub across In-Memory, TCP, Redis, and zero-codegen HTTP/2 gRPC.',
  },
  {
    file: '08-realtime-webhooks.md',
    slug: 'realtime-webhooks',
    shortTitle: 'WebSockets, SSE & Webhooks',
    section: 'Distributed & Realtime',
    trail: 'TRAIL 09',
    landmark: 'Zipline Canopy',
    landmarkId: 'zipline',
    description: 'RFC 6455 WSGateway, private/presence rooms, Server-Sent Events, and Standard Webhooks verification.',
  },
  {
    file: '15-reliability-standalone.md',
    slug: 'reliability-standalone',
    shortTitle: 'Reliability & Standalone Apps',
    section: 'Reliability',
    trail: 'TRAIL 10',
    landmark: 'Timber Dam & Bridge',
    landmarkId: 'bridge',
    description: 'Resilience circuit breakers, IETF Idempotency Keys, Transactional Outbox, Distributed Locks, and Standalone apps.',
  },
  {
    file: '09-batteries-ecosystem.md',
    slug: 'batteries-ecosystem',
    shortTitle: 'Storage, Mail, CQRS, Flags & i18n',
    section: 'Ecosystem Batteries',
    trail: 'TRAIL 11',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'Pure-Go SigV4 S3/R2 Storage, Mail, Notifications, CQRS Sagas, Feature Flags, i18n, Config, and Cron.',
  },
  {
    file: '10-ai-workflows-mcp.md',
    slug: 'ai-workflows-mcp',
    shortTitle: 'AI SDK, RAG, Workflows & MCP',
    section: 'AI & Automation',
    trail: 'TRAIL 12',
    landmark: 'Fire-Lookout Watchtower',
    landmarkId: 'watchtower',
    description: 'Named AI Service registry, pricing/budgets, guarded AgentFunctions, HITL Ledger, RAG, Durable Workflows, and OAuth 2.1 MCP.',
  },
  {
    file: '11-testing-e2e.md',
    slug: 'testing-e2e',
    shortTitle: 'Testing & Live-TCP E2E',
    section: 'Quality & Ops',
    trail: 'TRAIL 13',
    landmark: 'Timber Dam & Bridge',
    landmarkId: 'bridge',
    description: 'Unit DI overrides, live-TCP HTTP/WS/SSE/GraphQL E2E clients, LoadTest RPS, and deterministic AI E2E replay.',
  },
  {
    file: '12-observability-benchmarks.md',
    slug: 'observability-benchmarks',
    shortTitle: 'Observability, Observe MCP & Benchmarks',
    section: 'Quality & Ops',
    trail: 'TRAIL 14',
    landmark: 'Fire-Lookout Watchtower',
    landmarkId: 'watchtower',
    description: 'W3C Traceparent, Prometheus metrics, 3-zoom APM, Observe MCP server tools, and Apple M5 Max benchmarks.',
  },
  {
    file: '13-cli-deployment.md',
    slug: 'cli-deployment',
    shortTitle: 'CLI & Deployment',
    section: 'Quality & Ops',
    trail: 'TRAIL 15',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'forest CLI scaffolding (new, dev, g, routes, mcp new), multi-stage Docker builds, and zero-downtime probes.',
  },
  {
    file: '14-examples.md',
    slug: 'examples',
    shortTitle: '23 Real-World Example Apps',
    section: 'Examples',
    trail: 'TRAIL 16',
    landmark: 'Trailhead Cabin',
    landmarkId: 'cabin',
    description: 'Explore 23 full-stack isolated apps from E-Commerce and FinTech Ledgers to AI Support Agents and IoT Telemetry.',
  },
]

const FILE_TO_SLUG = new Map(GUIDE_CATALOG.map((g) => [g.file, g.slug]))

let cachedHighlighter: Promise<Highlighter> | null = null
let cachedPages: DocPage[] | null = null

function getHighlighter() {
  if (!cachedHighlighter) {
    cachedHighlighter = createHighlighter({
      themes: ['github-dark-dimmed'],
      langs: ['go', 'sql', 'bash', 'sh', 'json', 'yaml', 'graphql', 'dockerfile', 'typescript', 'javascript', 'text', 'http', 'makefile'],
    })
  }
  return cachedHighlighter
}

function resolveContentDir(): string {
  const candidates = [
    resolve(process.cwd(), 'content'),
    resolve(process.cwd(), 'docs/content'),
  ]
  for (const dir of candidates) {
    try {
      if (readdirSync(dir).some((f) => f.endsWith('.md'))) {
        return dir
      }
    } catch {
      // try next candidate
    }
  }
  return candidates[0]!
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

export async function getAllDocPages(): Promise<DocPage[]> {
  if (cachedPages) return cachedPages

  const dir = resolveContentDir()
  const hl = await getHighlighter()
  const loadedLangs = new Set(hl.getLoadedLanguages())

  const metas: DocMeta[] = []
  const rawContents: string[] = []

  GUIDE_CATALOG.forEach((desc, idx) => {
    let raw = ''
    try {
      raw = readFileSync(join(dir, desc.file), 'utf8')
    } catch {
      raw = `# ${desc.shortTitle}\n\n${desc.description}\n`
    }
    const { title } = stripTitleH1(raw)
    const words = raw.split(/\s+/).filter(Boolean).length
    metas.push({
      slug: desc.slug,
      file: desc.file,
      order: idx + 1,
      title: title || desc.shortTitle,
      shortTitle: desc.shortTitle,
      section: desc.section,
      trail: desc.trail,
      landmark: desc.landmark,
      landmarkId: desc.landmarkId,
      description: desc.description,
      readingMinutes: Math.max(2, Math.round(words / 220)),
    })
    rawContents.push(raw)
  })

  const pages: DocPage[] = metas.map((meta, idx) => {
    const raw = rawContents[idx] ?? ''
    const { body } = stripTitleH1(raw)
    const headings: TocHeading[] = []
    const seenIds = new Map<string, number>()

    const renderer: Record<string, any> = {
      heading(this: { parser: { parseInline: (t: any[]) => string } }, { tokens, depth }: { tokens: any[]; depth: number }): string {
        const text = this.parser.parseInline(tokens)
        const plain = text.replace(/<[^>]+>/g, '')
        let id = slugifyHeading(plain) || `section-${headings.length + 1}`
        const count = seenIds.get(id) ?? 0
        seenIds.set(id, count + 1)
        if (count > 0) id = `${id}-${count}`

        if (depth === 2 || depth === 3) {
          headings.push({ id, text: plain, level: depth })
        }
        return `<h${depth} id="${id}">${text}</h${depth}>\n`
      },
      code({ text, lang }: { text: string; lang?: string }): string {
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
        return `<div class="code-block-wrap"><div class="code-block-header"><span>${escapeHtml(rawLang)}</span><button type="button" class="copy-code-btn cursor-pointer rounded px-2 py-0.5 text-[11px] font-semibold text-emerald-300 hover:bg-emerald-500/20 transition" data-code="${encodedCopy}">Copy</button></div>${highlighted}</div>\n`
      },
      link(this: { parser: { parseInline: (t: any[]) => string } }, { href, title, tokens }: { href: string; title?: string | null; tokens: any[] }): string {
        let target = href || '#'
        const clean = target.replace(/^\.\//, '')
        if (FILE_TO_SLUG.has(clean)) {
          target = `/docs/${FILE_TO_SLUG.get(clean)}`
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
    const html = marked.parse(body) as string

    return {
      ...meta,
      html,
      markdown: raw,
      headings,
      prev: idx > 0 ? (metas[idx - 1] ?? null) : null,
      next: idx < metas.length - 1 ? (metas[idx + 1] ?? null) : null,
    }
  })

  cachedPages = pages
  return pages
}

export async function getDocBySlug(slug: string): Promise<DocPage | null> {
  const pages = await getAllDocPages()
  return pages.find((p) => p.slug === slug) ?? null
}

export interface NavSection {
  title: string
  items: DocMeta[]
}

export async function getNavSections(): Promise<NavSection[]> {
  const pages = await getAllDocPages()
  const order = [
    'Fundamentals',
    'HTTP & APIs',
    'Data & Lakes',
    'Security',
    'Distributed & Realtime',
    'Reliability',
    'Ecosystem Batteries',
    'AI & Automation',
    'Quality & Ops',
    'Examples',
  ]
  const map = new Map<string, DocMeta[]>()
  for (const p of pages) {
    const { html: _h, markdown: _m, headings: _hd, prev: _pr, next: _nx, ...meta } = p
    const list = map.get(meta.section) ?? []
    list.push(meta)
    map.set(meta.section, list)
  }
  return order
    .filter((s) => map.has(s))
    .map((title) => ({ title, items: map.get(title)! }))
}
