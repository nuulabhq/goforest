import type { Example } from '~~/shared/manual'
import { releasePath } from '~~/shared/manual'
import { searchDocs, type SearchHit } from '../utils/search'

const namesByRelease = new Map<string, Record<string, string[]>>()

export default defineEventHandler(async event => {
  const { version, revision } = await releaseFor(event)
  const base = releasePath(version, useRuntimeConfig().public.forestVersion)
  const query = getQuery(event)
  const limit = numberParam(query.limit, 'limit', 12, 1, 12)
  const q = typeof query.q === 'string' ? query.q.trim().slice(0, 120) : ''
  const needle = q.toLowerCase().replace(/\(\)$/, '')
  const guides = (await searchDocs(q, version)).map(hit => ({ ...hit, url: base + hit.url }))
  const matches: SearchHit[] = []
  function add(url: string, title: string, trail: string, snippet: string, score: number) {
    matches.push({ slug: url, url, title, trail, section: trail, score, snippet, landmark: 'Trailhead Cabin', landmarkId: 'cabin' })
  }
  if (needle.length > 1) {
    const names = namesByRelease.get(version) ?? await manual<Record<string, string[]>>(version + '/lookup')
    namesByRelease.set(version, names)
    for (const [key, ids] of Object.entries(names)) {
      const url = base + '/reference/' + key
      if (key.includes(needle)) add(url, key, 'Go package', ids.length + ' exported declarations', key === needle ? 5 : 2)
      for (const id of ids) {
        const full = key + '.' + id
        const term = full.toLowerCase()
        if (!term.includes(needle)) continue
        const score = term === needle ? 7 : term.endsWith('.' + needle) ? 6 : term.startsWith(needle) ? 3 : 1
        add(url + '#' + id, full, 'Go API', 'Declaration and source in ' + key, score)
      }
    }
    if (!base) {
      for (const e of await manual<Example[]>('examples/index')) {
        if ((e.title + ' ' + e.key + ' ' + e.description).toLowerCase().includes(needle)) {
          add('/examples/' + e.key, e.title, 'Example', e.description, 5)
        }
      }
    }
  }
  matches.sort((a, b) => b.score - a.score)
  const insert = matches[0] && matches[0].score >= 5 ? 0 : 2
  guides.splice(insert, 0, ...matches.slice(0, 5))
  const hits = guides.slice(0, limit)
  return {
    query: q, version, revision,
    hits: query.compact === '1' ? hits.map(({ title, heading, url }) => ({ title, heading, url })) : hits,
  }
})
