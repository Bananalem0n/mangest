import type { ReactNode } from 'react'
import { Link, Navigate, useParams } from 'react-router'
import { useFrameData } from './frame-data.ts'
import { homePath, parseId, sectionOf } from './paths.ts'
import { readPrefs } from './prefs.ts'

/** Home sends / to the person's first project, at the start page they chose. */
export function Home() {
  const { me, projects } = useFrameData()
  const to = homePath(projects, readPrefs().start)
  if (to === null) {
    return (
      <Message title="No projects yet">
        {me.user.is_owner ? (
          <>
            There are no projects yet.{' '}
            <Link className="ulink" to="/projects/new">
              Create a project
            </Link>
            .
          </>
        ) : (
          'You are not in any project yet. Ask the owner of this mangest to add you to one.'
        )}
      </Message>
    )
  }
  return <Navigate to={to} replace />
}

/**
 * SectionPage stands in for a section of the sidebar whose page is not
 * built yet. A section that gets a page gets its own route before this one.
 */
export function SectionPage() {
  const { projectId, section: key } = useParams()
  const { projects } = useFrameData()
  const project = projects.find((p) => p.id === parseId(projectId))
  if (!project) return <NoSuchProject />
  const section = sectionOf(key)
  if (!section) return <NoSuchPage />
  return (
    <Message title={section.title}>
      {section.title} has no page yet in this version of mangest.
    </Message>
  )
}

export function NoSuchPage() {
  const { projects } = useFrameData()
  const home = homePath(projects, readPrefs().start)
  return (
    <Message title="No such page">
      There is no page at this address.{' '}
      {home && (
        <Link className="ulink" to={home}>
          Go to the first page
        </Link>
      )}
    </Message>
  )
}

export function NoSuchProject() {
  return (
    <Message title="No such project">
      You have no project at this address. Pick one from the Project menu at the top.
    </Message>
  )
}

function Message({ title, children }: { title: string; children: ReactNode }) {
  return (
    <>
      <div className="title-row">
        <h1>{title}</h1>
      </div>
      <p className="empty">{children}</p>
    </>
  )
}
