import { currentGuideSlug, releasePath } from '~~/shared/manual'
import { getDocBySlug, guideSection } from '../../utils/docs'

export default defineEventHandler(async event => {
  const slug = getRouterParam(event, 'slug') || 'getting-started'
  const { version, revision } = await releaseFor(event)
  const section = readTarget(event, 'section')
  const latest = useRuntimeConfig().public.forestVersion
  const page = await getDocBySlug(version === latest ? currentGuideSlug(slug) : slug, version)
  if (!page) throw createError({ statusCode: 404, statusMessage: 'Guide not found' })
  const source = releasePath(version, latest) + '/docs/' + page.slug
  if (!section) return { ...page, version, revision, source }
  const text = guideSection(page, section)
  if (text === undefined) throw createError({ statusCode: 404, statusMessage: 'Section not found' })
  return { version, revision, checkoutOnly: page.checkoutOnly, source: source + '#' + section, section, ...excerpt(event, text) }
})
