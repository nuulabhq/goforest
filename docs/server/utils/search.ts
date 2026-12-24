import { getAllDocPages, type DocPage } from './docs'

export interface SearchHit {
  slug: string
  url: string
  title: string
  section: string
  trail: string
  landmark: string
  landmarkId: string
  heading?: string
  headingId?: string
  snippet: string
  snippetHtml: string
  score: number
}

interface IndexedPassage {
  page: DocPage
  heading?: string
  headingId?: string
  text: string
  tf: Map<string, number>
  len: number
  isTitle?: boolean
}

const SYNONYMS: Record<string, string[]> = {
  prisma: ['orm', 'preload', 'contract', 'migration', 'stream'],
  drizzle: ['orm', 'col', 'expr', 'query'],
  typeorm: ['orm', 'repository', 'forfeature'],
  passport: ['auth', 'strategy', 'jwt', 'oauth2', 'local'],
  terminus: ['health', 'ready', 'shutting_down', 'probe'],
  nestjs: ['module', 'di', 'guard', 'interceptor', 'pipe', 'filter'],
  laravel: ['factory', 'scope', 'mail', 'notify', 'storage', 'signed'],
  lake: ['datalake', 'iceberg', 'delta', 'databricks', 'snowflake', 'bigquery', 'athena', 'trino', 'duckdb', 'parquet'],
  warehouse: ['snowflake', 'bigquery', 'redshift', 'clickhouse', 'duckdb', 'doris'],
  mongo: ['nosql', 'mongodb', 'document', 'collection'],
  dynamo: ['nosql', 'dynamodb', 'sigv4'],
  circuit: ['resilience', 'circuitbreaker', 'retry', 'bulkhead', 'timeout', 'fallback'],
  cron: ['schedule', 'lock', 'ononeinstance', 'withoutoverlapping'],
  redis: ['cache', 'lock', 'queue', 'idempotency', 'microservice', 'nosql'],
  mcp: ['oauth', 'tool', 'resource', 'prompt', 'stdio', 'observe'],
  ai: ['llm', 'agent', 'rag', 'fakemodel', 'budget', 'pricing', 'approval', 'stream'],
}

const K1 = 1.2
const B = 0.75

let cachedIndex: {
  passages: IndexedPassage[]
  df: Map<string, number>
  avgLen: number
} | null = null

function stem(w: string): string {
  if (w.length <= 3) return w
  if (w.endsWith('ies') && w.length > 4) return w.slice(0, -3) + 'y'
  if (w.endsWith('ing') && w.length > 5) return w.slice(0, -3)
  if (w.endsWith('ed') && w.length > 4) return w.slice(0, -2)
  if (w.endsWith('es') && w.length > 4) return w.slice(0, -2)
  if (w.endsWith('s') && !w.endsWith('ss') && w.length > 3) return w.slice(0, -1)
  return w
}

function tokenize(text: string): string[] {
  return text
    .toLowerCase()
    .replace(/[`*_#\[\]()]/g, ' ')
    .split(/[^a-z0-9]+/)
    .filter((t) => t.length >= 2)
    .map(stem)
}

function editDistance(a: string, b: string): number {
  if (Math.abs(a.length - b.length) > 2) return 3
  const dp = Array.from({ length: a.length + 1 }, (_, i) => i)
  for (let j = 1; j <= b.length; j++) {
    let prev = dp[0] ?? 0
    dp[0] = j
    for (let i = 1; i <= a.length; i++) {
      const cur = dp[i] ?? 0
      const left = dp[i - 1] ?? 0
      dp[i] = a[i - 1] === b[j - 1] ? prev : 1 + Math.min(prev, cur, left)
      prev = cur
    }
  }
  return dp[a.length] ?? 3
}

async function getIndex() {
  if (cachedIndex) return cachedIndex
  const pages = await getAllDocPages()
  const passages: IndexedPassage[] = []
  const df = new Map<string, number>()

  const addPassage = (page: DocPage, text: string, heading?: string, headingId?: string, isTitle = false) => {
    const clean = text.replace(/\s+/g, ' ').trim()
    if (!clean) return
    const tokens = tokenize(clean)
    if (tokens.length === 0) return
    const tf = new Map<string, number>()
    for (const tok of tokens) {
      tf.set(tok, (tf.get(tok) ?? 0) + 1)
    }
    for (const tok of tf.keys()) {
      df.set(tok, (df.get(tok) ?? 0) + 1)
    }
    passages.push({ page, heading, headingId, text: clean, tf, len: tokens.length, isTitle })
  }

  for (const page of pages) {
    addPassage(page, `${page.title} ${page.shortTitle} ${page.section} ${page.landmark} ${page.description}`, undefined, undefined, true)
    const lines = page.markdown.replace(/\r\n/g, '\n').split('\n')
    let curHeading: string | undefined
    let curId: string | undefined
    let buf: string[] = []

    const flush = () => {
      if (buf.length > 0) {
        addPassage(page, buf.join(' '), curHeading, curId, false)
        buf = []
      }
    }

    let inCode = false
    for (const line of lines) {
      if (line.startsWith('```')) {
        inCode = !inCode
        continue
      }
      if (!inCode && /^#{2,3}\s+/.test(line)) {
        flush()
        const hText = line.replace(/^#{2,3}\s+/, '').trim()
        curHeading = hText
        curId = hText
          .toLowerCase()
          .replace(/[`*_~]/g, '')
          .replace(/[^a-z0-9\s-]/g, '')
          .trim()
          .replace(/\s+/g, '-')
        addPassage(page, hText, curHeading, curId, true)
        continue
      }
      if (line.trim() === '') {
        flush()
      } else {
        buf.push(line.trim())
      }
    }
    flush()
  }

  const totalLen = passages.reduce((sum, p) => sum + p.len, 0)
  cachedIndex = {
    passages,
    df,
    avgLen: passages.length > 0 ? totalLen / passages.length : 1,
  }
  return cachedIndex
}

function escapeHtml(s: string): string {
  return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
}

function highlightSnippet(text: string, rawTerms: string[]): string {
  const truncated = text.length > 180 ? text.slice(0, 177) + '...' : text
  let safe = escapeHtml(truncated)
  for (const term of rawTerms) {
    if (term.length < 2) continue
    const re = new RegExp(`(${term.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')})`, 'gi')
    safe = safe.replace(re, '<mark class="forest-mark">$1</mark>')
  }
  return safe
}

export async function searchDocs(rawQuery: string, limit = 12): Promise<SearchHit[]> {
  const q = rawQuery.trim()
  if (!q) {
    const pages = await getAllDocPages()
    return pages.slice(0, 8).map((p) => ({
      slug: p.slug,
      url: `/docs/${p.slug}`,
      title: p.shortTitle,
      section: p.section,
      trail: p.trail,
      landmark: p.landmark,
      landmarkId: p.landmarkId,
      snippet: p.description,
      snippetHtml: p.description,
      score: 1,
    }))
  }

  const { passages, df, avgLen } = await getIndex()
  const N = passages.length
  const rawTerms = q.toLowerCase().split(/[^a-z0-9]+/).filter((t) => t.length >= 2)
  const expanded = new Map<string, number>()

  for (const rt of rawTerms) {
    const st = stem(rt)
    expanded.set(st, 1.0)
    const syns = SYNONYMS[rt] || SYNONYMS[st]
    if (syns) {
      for (const s of syns) {
        const ss = stem(s)
        if (!expanded.has(ss)) expanded.set(ss, 0.65)
      }
    }
  }

  const scored: { p: IndexedPassage; score: number }[] = []
  for (const p of passages) {
    let score = 0
    for (const [term, weight] of expanded) {
      let freq = p.tf.get(term) ?? 0
      let matchWeight = weight

      // Prefix & 1-edit typo fallback
      if (freq === 0 && term.length >= 3) {
        for (const [docTerm, docFreq] of p.tf) {
          if (docTerm.startsWith(term)) {
            freq = docFreq
            matchWeight = weight * 0.75
            break
          }
          if (term.length >= 4 && editDistance(term, docTerm) <= 1) {
            freq = docFreq
            matchWeight = weight * 0.6
            break
          }
        }
      }

      if (freq > 0) {
        const docFreq = df.get(term) ?? 1
        const idf = Math.log(1 + (N - docFreq + 0.5) / (docFreq + 0.5))
        const bm25 = (idf * (freq * (K1 + 1))) / (freq + K1 * (1 - B + B * (p.len / avgLen)))
        score += bm25 * matchWeight
      }
    }
    if (score > 0) {
      if (p.isTitle) score *= 1.45
      if (p.text.toLowerCase().includes(q.toLowerCase())) score *= 1.3
      scored.push({ p, score })
    }
  }

  scored.sort((a, b) => b.score - a.score)

  // Deduplicate keeping top 2 hits per page for diverse results
  const perPage = new Map<string, number>()
  const hits: SearchHit[] = []
  for (const { p, score } of scored) {
    const count = perPage.get(p.page.slug) ?? 0
    if (count >= 2) continue
    perPage.set(p.page.slug, count + 1)
    const highlighted = highlightSnippet(p.text, rawTerms)
    hits.push({
      slug: p.page.slug,
      url: p.headingId ? `/docs/${p.page.slug}#${p.headingId}` : `/docs/${p.page.slug}`,
      title: p.page.shortTitle,
      section: p.page.section,
      trail: p.page.trail,
      landmark: p.page.landmark,
      landmarkId: p.page.landmarkId,
      heading: p.heading,
      headingId: p.headingId,
      snippet: highlighted,
      snippetHtml: highlighted,
      score: Math.round(score * 100) / 100,
    })
    if (hits.length >= limit) break
  }
  return hits
}
