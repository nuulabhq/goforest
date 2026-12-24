import { getNavSections, getAllDocPages } from '../utils/docs'

export default defineEventHandler(async () => {
  const [sections, pages] = await Promise.all([getNavSections(), getAllDocPages()])
  return {
    version: 'v0.5.0',
    packageCount: 75,
    dialectCount: 21,
    exampleCount: 23,
    sections,
    pages: pages.map(({ html: _h, markdown: _m, headings: _hd, prev: _pr, next: _nx, ...meta }) => meta),
  }
})
