export type Release = { version: string, revision: string, commit?: string, localFiles?: string[], guides: string[], packages: number, symbols: number }
export type PackageMeta = { key: string, name: string, path: string, summary: string, count: number }
export type TestUse = { test: string, source: string, pkg: string, code: string }
export type GoSymbol = { use?: TestUse, id: string, kind: string, code: string, doc: string, source: string }
export type GoTest = { name: string, source: string }
export type PackagePage = { meta: PackageMeta, doc: string, symbols: GoSymbol[], tests: GoTest[] }
export type Example = { key: string, title: string, description: string, packages: string[], count: number }
export type ExamplePage = { meta: Example, files: {name: string, code: string}[], tests: GoTest[] }
export const repository = 'https://github.com/nuulabhq/goforest'
export function releasePath(version: string, latest: string) {
  return version === latest ? '' : '/versions/' + version
}

export function sourceLink(release: Release | undefined, path: string) {
  if (!release?.commit || release.localFiles?.includes(path.split('#')[0]!)) return undefined
  return repository + '/blob/' + release.commit + '/' + path
}
