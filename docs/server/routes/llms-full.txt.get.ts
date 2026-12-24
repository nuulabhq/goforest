import { getAllDocPages } from '../utils/docs'

export default defineEventHandler(async (event) => {
  const pages = await getAllDocPages()
  setHeader(event, 'content-type', 'text/plain; charset=utf-8')
  return pages
    .map((p) => `<!-- ${p.trail} · ${p.section} · /docs/${p.slug} -->\n\n${p.markdown}`)
    .join('\n\n---\n\n')
})
