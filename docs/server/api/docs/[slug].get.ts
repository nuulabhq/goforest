import { getDocBySlug } from '../../utils/docs'

export default defineEventHandler(async (event) => {
  const slug = getRouterParam(event, 'slug') || 'getting-started'
  const page = await getDocBySlug(slug)
  if (!page) {
    throw createError({ statusCode: 404, statusMessage: `Doc page "${slug}" not found` })
  }
  return page
})
