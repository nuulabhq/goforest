import type { Example } from '~~/shared/manual'
import { getNavSections, getAllDocPages } from '../utils/docs'

export default defineEventHandler(async event => {
  const { version, revision, packages } = await releaseFor(event)
  const [sections, pages, examples] = await Promise.all([
    getNavSections(version), getAllDocPages(version), manual<Example[]>('examples/index'),
  ])
  return {
    version, revision,
    packageCount: packages,
    dialectCount: 21,
    exampleCount: examples.length,
    sections,
    pages: pages.map(({ html: _h, markdown: _m, headings: _hd, prev: _pr, next: _nx, ...meta }) => meta),
  }
})
