import type { SidebarSection, SidebarDocMeta } from '~/components/DocsSidebar.vue'

export function useGuideCatalog() {
  const { version } = useRelease()
  return useFetch<{ sections: SidebarSection[] }>('/api/docs', { query: { version }, pick: ['sections'] })
}

export function groupChapters(chapters: SidebarDocMeta[]) {
  const groups = new Map<string, SidebarDocMeta[]>()
  for (const chapter of chapters) {
    const name = chapter.chapterGroup || 'Chapters'
    if (!groups.has(name)) groups.set(name, [])
    groups.get(name)!.push(chapter)
  }
  return Array.from(groups, ([name, pages]) => ({ name, pages }))
}
