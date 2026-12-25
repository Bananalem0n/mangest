// Addresses of the page. A project's id is in every address under it, so
// switching project changes the address, and a reload, a bookmark or a
// second tab lands on the same project.

export type SectionKey = 'overview' | 'tasks' | 'standards' | 'approvals' | 'history' | 'servers' | 'repositories' | 'credentials' | 'members' | 'settings'

export type Section = { key: SectionKey; title: string }

/** The sidebar, in its order and groups. */
export const navGroups: { title: string; sections: Section[] }[] = [
  {
    title: 'Operate',
    sections: [
      { key: 'overview', title: 'Overview' },
      { key: 'tasks', title: 'Tasks' },
      { key: 'standards', title: 'Standards' },
      { key: 'approvals', title: 'Approvals' },
      { key: 'history', title: 'History' },
    ],
  },
  {
    title: 'Set-up',
    sections: [
      { key: 'servers', title: 'Servers' },
      { key: 'repositories', title: 'Repositories' },
      { key: 'credentials', title: 'Credentials' },
      { key: 'members', title: 'Access' },
      { key: 'settings', title: 'Settings' },
    ],
  },
]

const sections = navGroups.flatMap((g) => g.sections)
const overview = sections.find((s) => s.key === 'overview')!

/** Where a project opens: its Overview, at the project's own address. */
export const defaultSection: SectionKey = 'overview'

/** sectionOf reads the part of an address after the project; the Overview has none. */
export function sectionOf(key: string | undefined): Section | null {
  if (key === 'overview') return null
  return sections.find((s) => s.key === key) ?? null
}

export function projectPath(projectId: number, section: SectionKey = defaultSection): string {
  return section === 'overview' ? `/projects/${projectId}` : `/projects/${projectId}/${section}`
}

export type Place = { projectId: number | null; section: Section | null }

/** placeOf reads the project and the section an address names. */
export function placeOf(pathname: string): Place {
  const m = /^\/projects\/([^/]+)(?:\/([^/]+))?/.exec(pathname)
  if (!m) return { projectId: null, section: null }
  const projectId = parseId(m[1])
  // /projects/new is a page of its own, not a project's Overview.
  if (m[2] === undefined) return { projectId, section: projectId === null ? null : overview }
  return { projectId, section: sectionOf(m[2]) }
}

/** parseId accepts the ids the API gives: whole numbers from 1. */
export function parseId(s: string | undefined): number | null {
  if (s === undefined || !/^[1-9][0-9]{0,15}$/.test(s)) return null
  const n = Number(s)
  return Number.isSafeInteger(n) ? n : null
}

/**
 * switchPath is where picking another project leads: the same section of
 * that project. A record further down the address, such as one server,
 * belongs to the old project, so it is left behind.
 */
export function switchPath(pathname: string, projectId: number, start: string = defaultSection): string {
  return projectPath(projectId, placeOf(pathname).section?.key ?? startSection(start))
}

/**
 * startSection is the person's chosen start page when the sidebar offers it,
 * else the Overview. Every role sees the whole sidebar today.
 */
function startSection(start: string): SectionKey {
  return sections.find((s) => s.key === start)?.key ?? defaultSection
}

/** homePath is where / leads: the person's first project at their start page, or nowhere. */
export function homePath(projects: { id: number }[], start: string = defaultSection): string | null {
  return projects.length > 0 ? projectPath(projects[0].id, startSection(start)) : null
}
