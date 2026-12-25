import { releasePath } from '~~/shared/manual'
import { getDocBySlug, guideSection } from '../../utils/docs'

export default defineEventHandler(async event => {
  const slug = getRouterParam(event, 'slug') || 'getting-started'
  const { version, revision } = await releaseFor(event)
  const section = readTarget(event, 'section')
  const page = await getDocBySlug(slug, version)
  if (!page) throw createError({ statusCode: 404, statusMessage: 'Guide not found' })
  const source = releasePath(version, useRuntimeConfig().public.forestVersion) + '/docs/' + slug
  if (!section) return { ...page, version, revision, source }
  const text = guideSection(page, section)
  if (text === undefined) throw createError({ statusCode: 404, statusMessage: 'Section not found' })
  return { version, revision, source: source + '#' + section, section, ...excerpt(event, text) }
})
