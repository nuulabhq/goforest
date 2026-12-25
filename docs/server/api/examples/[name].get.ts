import type { Example, ExamplePage } from '~~/shared/manual'

export default defineEventHandler(async event => {
  const key = getRouterParam(event, 'name')
  const examples = await manual<Example[]>('examples/index')
  if (!examples.some(p => p.key === key)) throw createError({ statusCode: 404 })
  return manual<ExamplePage>('examples/' + key)
})
