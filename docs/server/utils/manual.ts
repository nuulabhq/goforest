import type { Release } from '~~/shared/manual'
import type { H3Event } from 'h3'

export async function manual<T>(key: string): Promise<T> {
  const asset = await useStorage('assets:manual').getItemRaw(key + '.json')
  if (asset == null) throw createError({ statusCode: 404, statusMessage: 'Reference not found' })
  return JSON.parse(Buffer.from(asset).toString('utf8')) as T
}

export function releases() {
  return manual<Release[]>('versions')
}

// Compare checkout names to our published catalog. A shallow clone may
// have no tags, in which case we cannot infer availability.
type APINames = Record<string, string[]>
const names = new Map<string, APINames>()
export async function apiNames(version: string) {
  const lookup = names.get(version) ?? await manual<APINames>(version + '/lookup')
  names.set(version, lookup)
  return lookup
}

export async function apiAvailability(version: string) {
  const { forestVersion, forestStable } = useRuntimeConfig().public
  if (version !== forestVersion || (!names.has(forestStable) && !(await releases()).some(r => r.version === forestStable))) {
    return (_key: string, _symbol?: string) => undefined
  }
  const published = await apiNames(forestStable)
  return (key: string, symbol?: string) =>
    (!Object.hasOwn(published, key) || (symbol && !published[key]?.includes(symbol))) ? true : undefined
}

export async function releaseFor(event: H3Event) {
  const versions = await releases()
  const { version: v = versions[0]!.version, revision } = getQuery(event)
  const release = versions.find(r => r.version === v)
  if (!release) throw createError({ statusCode: 404, statusMessage: 'Unknown Forest release' })
  if (revision !== undefined && revision !== release.revision) {
    throw createError({ statusCode: 409, statusMessage: 'Documentation revision changed' })
  }
  return release
}

export function numberParam(value: unknown, name: string, fallback: number, min: number, max: number) {
  if (value === undefined) return fallback
  if (typeof value !== 'string' || !/^\d+$/.test(value) || Number(value) < min || Number(value) > max) {
    throw createError({ statusCode: 400, statusMessage: 'Invalid ' + name })
  }
  return Number(value)
}

export function readTarget(event: H3Event, name: 'section' | 'symbol') {
  const query = getQuery(event)
  const target = query[name]
  if (target === undefined && query.offset === undefined && query.limit === undefined) return
  if (typeof target !== 'string' || !target || target.length > 512) {
    throw createError({ statusCode: 400, statusMessage: 'Expected one ' + name })
  }
  return target
}

// Match the CLI's offsets in Unicode code points. Never split a surrogate pair.
export function excerpt(event: H3Event, content: string) {
  const query = getQuery(event)
  const chars = Array.from(content)
  const limit = numberParam(query.limit, 'limit', 2400, 1, 8000)
  const offset = numberParam(query.offset, 'offset', 0, 0, chars.length)
  const end = Math.min(chars.length, offset + limit)
  return {
    text: chars.slice(offset, end).join(''), offset, total: chars.length,
    next_offset: end < chars.length ? end : null,
  }
}
