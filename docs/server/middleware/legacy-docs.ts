import { GUIDE_CATALOG } from '../utils/docs'

// A browser preserves the fragment across these redirects. /docs handles
// filenames stored after '#' by the old static documentation viewer.
export default defineEventHandler(event => {
  const path = getRequestURL(event).pathname
  if (path === '/docs/index.html') return sendRedirect(event, '/docs', 301)
  if (path.startsWith('/docs/') && path.endsWith('.md')) {
    const guide = GUIDE_CATALOG.find(g => path === '/docs/' + g.file)
    if (guide) return sendRedirect(event, '/docs/' + guide.slug, 301)
  }
})
