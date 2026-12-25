import type { Example } from '~~/shared/manual'

export default defineEventHandler(() => manual<Example[]>('examples/index'))
