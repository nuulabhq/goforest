import { getAllDocPages, type DocPage } from './docs'

export interface SearchHit {
  checkoutOnly?: boolean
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
  labelTerms?: Set<string>
}

const SYNONYMS = new Map(Object.entries({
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
}))

// Keep the full query for exact headings, API names and error messages.
// Conversational words should not outweigh the subject in a ranked search.
const questionWords = new Set(['how', 'do', 'does', 'can', 'could', 'should', 'what', 'where', 'to', 'the', 'my', 'in', 'is', 'with', 'for', 'you'])
const setupVerbs = new Set(['connect', 'configure', 'enable', 'install', 'use', 'setup'])
const K1 = 1.2
const B = 0.75

type SearchIndex = {
  passages: IndexedPassage[]
  df: Map<string, number>
  avgLen: number
}
const indexes = new Map<string, SearchIndex>()

function stem(w: string): string {
  if (w.length <= 3) return w
  if (w === 'postgres' || w === 'postgresql') return 'postgres'
  if (/^paginat(e[ds]?|ing|ion)$/.test(w)) return 'pagination'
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

// The search fallback accepts a single insertion, deletion or substitution.
// Only compare the suffix after the first mismatch, with no distance matrix.
function withinOneEdit(a: string, b: string) {
  if (Math.abs(a.length - b.length) > 1) return false
  let i = 0
  let j = 0
  while (i < a.length && j < b.length && a[i] === b[j]) { i++; j++ }
  if (a.length >= b.length) i++
  if (b.length >= a.length) j++
  while (i < a.length && j < b.length) {
    if (a[i++] !== b[j++]) return false
  }
  return true
}

async function getIndex(version: string) {
  const cached = indexes.get(version)
  if (cached) return cached
  const pages = await getAllDocPages(version)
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
    const labelTerms = isTitle ? new Set(tokenize(heading || page.title)) : undefined
    passages.push({ page, heading, headingId, text: clean, tf, len: tokens.length, isTitle, labelTerms })
  }

  for (const page of pages) {
    addPassage(page, `${page.title} ${page.parentSlug ? page.slug.split('/').at(-1)?.replaceAll('-', ' ') : page.shortTitle} ${page.chapterGroup ?? ''} ${page.section} ${page.landmark} ${page.description}`, undefined, undefined, true)
    const lines = page.markdown.replace(/\r\n/g, '\n').split('\n')
    let curHeading: string | undefined
    let curId: string | undefined
    let headingIndex = 0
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
        // Use the rendered IDs, including any suffix on a repeated heading.
        const heading = page.headings[headingIndex++]
        curHeading = heading?.text ?? line.replace(/^#{2,3}\s+/, '').trim()
        curId = heading?.id
        addPassage(page, curHeading, curHeading, curId, true)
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
  const cachedIndex = {
    passages,
    df,
    avgLen: passages.length > 0 ? totalLen / passages.length : 1,
  }
  indexes.set(version, cachedIndex)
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

export async function searchDocs(rawQuery: string, version: string, limit = 12): Promise<SearchHit[]> {
  const q = rawQuery.trim()
  if (!q) {
    const pages = await getAllDocPages(version)
    return pages.filter(p => !p.parentSlug).slice(0, 8).map((p) => ({
      checkoutOnly: p.checkoutOnly,
      slug: p.slug,
      url: `/docs/${p.slug}`,
      title: p.shortTitle,
      section: p.section,
      trail: p.trail,
      landmark: p.landmark,
      landmarkId: p.landmarkId,
      snippet: p.description,
      score: 1,
    }))
  }

  const { passages, df, avgLen } = await getIndex(version)
  const N = passages.length
  const words = q.toLowerCase().split(/[^a-z0-9]+/).filter((t) => t.length >= 2)
  const subjects = words.filter(term => !questionWords.has(term))
  const rawTerms = subjects.length ? subjects : words
  const direct = new Set(rawTerms.map(stem))
  const expanded = new Map<string, number>()

  for (const rt of rawTerms) {
    const st = stem(rt)
    // In “enable MFA” the feature carries more information than the verb.
    expanded.set(st, direct.size > 1 && setupVerbs.has(rt) ? 0.35 : 1)
    const syns = SYNONYMS.get(rt) ?? SYNONYMS.get(st)
    if (syns) {
      for (const s of syns) {
        const ss = stem(s)
        if (!expanded.has(ss)) expanded.set(ss, direct.size > 1 ? 0.25 : 0.65)
      }
    }
  }

  const needle = q.toLowerCase()
  const scored: { p: IndexedPassage; score: number; exact: boolean }[] = []
  for (const p of passages) {
    let score = 0
    let matched = 0
    for (const [term, weight] of expanded) {
      let freq = p.tf.get(term) ?? 0
      if (freq && direct.has(term)) matched++
      let matchWeight = weight

      // Prefix & 1-edit typo fallback
      if (freq === 0 && term.length >= 3) {
        for (const [docTerm, docFreq] of p.tf) {
          if (docTerm.startsWith(term)) {
            freq = docFreq
            matchWeight = weight * 0.75
            break
          }
          if (term.length >= 4 && withinOneEdit(term, docTerm)) {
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
      let exact = false
      if (direct.size > 1 && matched === direct.size) score *= 1.5
      if (p.isTitle) score *= 1.45
      if (p.text.toLowerCase().includes(needle)) score *= 1.3
      if (p.isTitle) {
        const label = (p.heading || p.page.title).toLowerCase()
        const slug = p.page.slug.split('/').at(-1)!.replaceAll('-', ' ')
        // Plural chapter slugs also serve singular queries such as “soft delete”.
        exact = label === needle || (!p.heading && (slug === needle || slug === needle + 's'))
        if (exact) score += 500
        else if (!p.heading && label.includes(needle)) score *= 2
        else if (p.labelTerms && direct.size) {
          let coverage = 0
          for (const term of direct) if (p.labelTerms.has(term)) coverage++
          score *= 1 + coverage / direct.size
        }
      }
      scored.push({ p, score, exact })
    }
  }

  scored.sort((a, b) => Number(b.exact) - Number(a.exact) || b.score - a.score)

  // A heading and its matching body text both lead to the same destination.
  const seen = new Set<string>()
  const perPage = new Map<string, number>()
  const hits: SearchHit[] = []
  const deferred: SearchHit[] = []
  for (const { p, score, exact } of scored) {
    const count = perPage.get(p.page.slug) ?? 0
    const url = p.headingId ? `/docs/${p.page.slug}#${p.headingId}` : `/docs/${p.page.slug}`
    // Reserve the first three spots for different chapters unless a user
    // asked for the exact heading, including repeated heading titles.
    if (count >= 2 || seen.has(url)) continue
    const results = count && hits.length < 3 && !exact ? deferred : hits
    seen.add(url)
    perPage.set(p.page.slug, count + 1)
    const highlighted = highlightSnippet(p.isTitle && !p.heading ? p.page.description : p.text, rawTerms)
    results.push({
      checkoutOnly: p.page.checkoutOnly,
      slug: p.page.slug,
      url,
      title: p.page.shortTitle,
      section: p.page.section,
      trail: p.page.parentSlug ? p.page.trail + ' · ' + p.page.chapterGroup : p.page.trail,
      landmark: p.page.landmark,
      landmarkId: p.page.landmarkId,
      heading: p.heading,
      headingId: p.headingId,
      snippet: highlighted,
      score: Math.round(score * 100) / 100,
    })
    if (hits.length >= limit) break
  }
  hits.splice(3, 0, ...deferred)
  return hits.slice(0, limit)
}
