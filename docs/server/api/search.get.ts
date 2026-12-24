import { searchDocs } from '../utils/search'

export default defineEventHandler(async (event) => {
  const query = getQuery(event)
  const q = typeof query.q === 'string' ? query.q : ''
  const hits = await searchDocs(q, 12)
  return { query: q, hits, results: hits }
})
