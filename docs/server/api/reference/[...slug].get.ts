import { releasePath, sourceLink, type PackagePage, type PackageMeta } from '~~/shared/manual'

export default defineEventHandler(async event => {
  const release = await releaseFor(event)
  const { version, revision } = release
  const key = getRouterParam(event, 'slug')
  const symbol = readTarget(event, 'symbol')
  const packages = await manual<PackageMeta[]>(version + '/index')
  if (!key || !packages.some(p => p.key === key)) throw createError({ statusCode: 404 })
  const page = await manual<PackagePage>(version + '/packages/' + key)
  const source = releasePath(version, useRuntimeConfig().public.forestVersion) + '/reference/' + key
  const preview = await apiAvailability(version)
  if (!symbol) return {
    ...page, version, revision, source,
    meta: { ...page.meta, checkoutOnly: preview(key) },
    symbols: page.symbols.map(s => ({ ...s, checkoutOnly: preview(key, s.id) })),
  }
  const match = page.symbols.find(s => s.id === symbol)
  if (!match) throw createError({ statusCode: 404, statusMessage: 'Symbol not found' })
  const text = [match.code, match.doc, match.use?.code].filter(Boolean).join('\n\n')
  return {
    version, revision, source: source + '#' + symbol, symbol, kind: match.kind,
    checkoutOnly: preview(key, symbol), file: match.source, source_url: sourceLink(release, match.source), ...excerpt(event, text),
  }
})
