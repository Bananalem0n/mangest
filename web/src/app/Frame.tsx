import { useEffect, useRef, useState } from 'react'
import { Link, NavLink, Outlet, useLocation } from 'react-router'
import type { ApiError } from '../api/client.ts'
import type { Health, Project, User } from '../api/types.ts'
import { EmergencyStopPanel } from './EmergencyStopPanel.tsx'
import { useCurrentProject } from './useCurrentProject.ts'
import { useClient } from './client-context.ts'
import { initials, roleWord, type FrameData, type FrameState } from './frame-data.ts'
import { BrandMark, Chevron, MenuIcon, SectionIcon } from './icons.tsx'
import { navGroups, placeOf, projectPath, switchPath } from './paths.ts'
import { readPrefs } from './prefs.ts'
import { followsLink, onEscape } from './sheet.ts'

/**
 * Frame is the top bar, the sidebar and the canvas.
 * The page of the address goes in the canvas once the person and their
 * projects are known.
 */
export function Frame({ state, onRetry }: { state: FrameState; onRetry: () => void }) {
  const { pathname } = useLocation()
  const place = placeOf(pathname)
  const projects = state.status === 'ready' ? state.projects : []
  const active = useCurrentProject(projects.find((p) => p.id === place.projectId) ?? null)
  const current = active.project
  // The sidebar leads into the project on screen, or the first one when
  // the address names none.
  const navProject = current ?? projects[0] ?? null
  const start = readPrefs().start

  const [menuOpen, setMenuOpen] = useState(false)
  const menuBtn = useRef<HTMLButtonElement>(null)
  const [menuAt, setMenuAt] = useState(pathname)
  if (menuAt !== pathname) {
    // A new address, by a link or by Back, closes the phone menu.
    setMenuAt(pathname)
    setMenuOpen(false)
  }
  useEffect(() => {
    document.body.classList.toggle('menu-open', menuOpen)
    if (!menuOpen) return
    // Focus goes back to the button that opened the menu, so the keyboard
    // does not land on a link that is no longer shown.
    return onEscape(document, () => {
      setMenuOpen(false)
      menuBtn.current?.focus()
    })
  }, [menuOpen])

  useEffect(() => {
    document.title = [place.section?.title, current?.name, 'mangest'].filter(Boolean).join(' · ')
  }, [place.section, current])

  const client = useClient()
  const [health, setHealth] = useState<Health | null>(null)
  const [projectStuck, setProjectStuck] = useState<number[]>([])
  const ready = state.status === 'ready'
  const currentProjectId = current?.id ?? null

  useEffect(() => {
    if (!ready) return
    let activeCtl: AbortController | null = null
    const probe = () => {
      activeCtl?.abort()
      const ctl = new AbortController()
      activeCtl = ctl
      client
        .get<Health>('/api/health', { signal: ctl.signal })
        .then(async (h) => {
          if (ctl.signal.aborted) return
          let matched: number[] = []
          if (h.status !== 'ok' && h.stuck_runs.length > 0 && currentProjectId !== null) {
            try {
              const res = await client.get<{ runs: { id: number }[] }>(
                `/api/projects/${currentProjectId}/runs?status=running`,
                { signal: ctl.signal },
              )
              const runningSet = new Set(res.runs.map((r) => r.id))
              matched = h.stuck_runs.filter((id) => runningSet.has(id))
            } catch {
              matched = []
            }
          }
          if (!ctl.signal.aborted) {
            setHealth(h)
            setProjectStuck(matched)
          }
        })
        .catch(() => {
          // A failed health check must not show a false warning banner.
        })
    }
    probe()
    const timer = setInterval(() => {
      if (document.visibilityState === 'visible') probe()
    }, 60_000)
    return () => {
      clearInterval(timer)
      activeCtl?.abort()
    }
  }, [client, ready, currentProjectId])

  // The count beside Approvals: the requests this person may decide now
  // (may_decide), read again on every new address.
  const [waiting, setWaiting] = useState(0)
  const navProjectId = navProject?.id ?? null
  useEffect(() => {
    if (!ready || navProjectId === null) return
    const ctl = new AbortController()
    client
      .get<{ approvals: { may_decide?: boolean }[] }>(`/api/projects/${navProjectId}/approvals?status=pending`, { signal: ctl.signal })
      .then(
        (res) => {
          if (!ctl.signal.aborted) setWaiting((res.approvals ?? []).filter((a) => a.may_decide).length)
        },
        () => {
          if (!ctl.signal.aborted) setWaiting(0)
        },
      )
    return () => ctl.abort()
  }, [client, ready, navProjectId, pathname])

  const missingTools: string[] = []
  if (health && health.status !== 'ok') {
    if (health.git_version === null) missingTools.push('git')
    if (health.ansible_version === null) missingTools.push('ansible')
    if (
      health.ansible_playbook_present === false ||
      (health.ansible_playbook_present === undefined &&
        health.git_version !== null &&
        health.ansible_version !== null &&
        health.stuck_runs.length === 0)
    ) {
      missingTools.push('ansible-playbook')
    }
  }

  return (
    <div className={menuOpen ? 'app menu-open' : 'app'}>
      <a className="skip" href="#main">
        Skip to the page
      </a>
      <header className="topbar">
        <button
          ref={menuBtn}
          className="menu-btn"
          type="button"
          aria-label={menuOpen ? 'Close the menu' : 'Open the menu'}
          aria-expanded={menuOpen}
          aria-controls="sidebar"
          onClick={() => setMenuOpen((o) => !o)}
        >
          <MenuIcon />
          {waiting > 0 && <span className="nav-count menu-count" aria-hidden="true">{waiting}</span>}
        </button>
        <Link className="brand" to={navProject ? projectPath(navProject.id, start) : '/'} aria-label="mangest, first page">
          <BrandMark />
          <span>mangest</span>
        </Link>
        {state.status === 'ready' && (projects.length > 0 || state.me.user.is_owner) && (
          <ProjectSwitcher projects={projects} current={current} pathname={pathname} start={start} isOwner={state.me.user.is_owner} />
        )}
        <div className="top-right">{state.status === 'ready' && <Account user={state.me.user} project={current} />}</div>
      </header>
      <div className="frame">
        <aside
          className="sidebar"
          id="sidebar"
          aria-label="Main menu"
          onClick={(e) => {
            if (followsLink(e.target)) setMenuOpen(false)
          }}
        >
          {navProject && (
            <nav className="nav" aria-label="Main">
              {navGroups.map((g) => (
                <div className="nav-section" key={g.title}>
                  <div className="nav-group">{g.title}</div>
                  {g.sections.map((s) => (
                    <NavLink key={s.key} to={projectPath(navProject.id, s.key)} end={s.key === 'overview'}>
                      <SectionIcon section={s.key} />
                      {s.title}
                      {s.key === 'approvals' && waiting > 0 && (
                        <span className="nav-count" aria-label={`${waiting} waiting for you`}>
                          {waiting}
                        </span>
                      )}
                    </NavLink>
                  ))}
                </div>
              ))}
              {state.status === 'ready' && state.me.user.is_owner && (
                <div className="nav-section">
                  <div className="nav-group">All projects</div>
                  <NavLink to="/groups">
                    <SectionIcon section="members" />
                    Groups
                  </NavLink>
                </div>
              )}
            </nav>
          )}
          {state.status === 'ready' && (
            <div className="side-account">
              <NavLink to="/account">
                <span>Account</span>
                <span className="side-account-who">{state.me.user.display_name}</span>
              </NavLink>
            </div>
          )}
          <p className="side-legal">
            mangest™ © 2026 Ukasyah Dewastoro
            <br />
            License:{' '}
            <a href="https://www.gnu.org/licenses/agpl-3.0.html" rel="license noreferrer" target="_blank">
              AGPL-3.0
            </a>
          </p>
        </aside>
        <main className="canvas" id="main" tabIndex={-1}>
          {ready && current && (place.section || /^\/projects\/\d+\/(?:overview|runs\/[1-9]\d*)\/?$/.test(pathname)) && (current.emergency_stop || current.role !== 'viewer') && (
            <EmergencyStopPanel key={current.id} project={current} onProject={active.refresh} />
          )}
          {active.status === 'failed' && current && (
            <p className="notice bad" role="alert">
              Could not check the emergency stop. New starts are disabled.{' '}
              <button className="btn small" type="button" onClick={() => active.refresh()}>Retry stop check</button>
            </p>
          )}
          {ready && health && health.status !== 'ok' && missingTools.length > 0 && (
            <p className="notice bad health-warn" role="status">
              {missingTools.join(', ')} {missingTools.length === 1 ? 'is' : 'are'} missing — runs and connection tests
              will fail until installed.
            </p>
          )}
          {ready && health && health.status !== 'ok' && health.stuck_runs.length > 0 && (
            <p className="notice bad health-warn" role="status">
              mangest could not stop what {health.stuck_runs.length === 1 ? 'a previous run' : 'previous runs'} left
              running; the server may need a look.
              {projectStuck.length > 0 && currentProjectId !== null && (
                <>
                  {' '}
                  {projectStuck.map((id, i) => (
                    <span key={id}>
                      {i > 0 ? ', ' : ''}
                      <Link className="ulink" to={`/projects/${currentProjectId}/runs/${id}`}>
                        Run #{id}
                      </Link>
                    </span>
                  ))}
                </>
              )}
            </p>
          )}
          {state.status === 'loading' && <p className="muted">Loading…</p>}
          {state.status === 'failed' && <Failure error={state.error} onRetry={onRetry} />}
          {state.status === 'ready' && <Outlet context={{ me: state.me, projects: state.projects, current: active, auth: state.auth, onReload: onRetry } satisfies FrameData} />}
        </main>
      </div>
    </div>
  )
}

/** Failure shows what went wrong in the API's own words. */
export function Failure({ error, onRetry }: { error: ApiError; onRetry?: () => void }) {
  return (
    <div className="failure">
      <p className="notice bad" role="alert">
        {error.message}
      </p>
      {onRetry && (
        <button className="btn" type="button" onClick={onRetry}>
          Try again
        </button>
      )}
    </div>
  )
}

function ProjectSwitcher({
  projects,
  current,
  pathname,
  start,
  isOwner,
}: {
  projects: Project[]
  current: Project | null
  pathname: string
  start: string
  isOwner: boolean
}) {
  const ref = useRef<HTMLDetailsElement>(null)
  const [open, setOpen] = useState(false)
  const [openAt, setOpenAt] = useState(pathname)
  if (openAt !== pathname) {
    setOpenAt(pathname)
    setOpen(false)
  }

  useEffect(() => {
    if (!open) return
    const onPointer = (e: PointerEvent) => {
      if (ref.current && !ref.current.contains(e.target as Node)) setOpen(false)
    }
    const stopEscape = onEscape(document, () => {
      setOpen(false)
      // Only when the keyboard was in the list: with the phone menu open
      // too, its button takes the focus back.
      if (ref.current?.contains(document.activeElement)) ref.current.querySelector('summary')?.focus()
    })
    document.addEventListener('pointerdown', onPointer)
    return () => {
      document.removeEventListener('pointerdown', onPointer)
      stopEscape()
    }
  }, [open])

  return (
    <details className="menu proj" ref={ref} open={open} onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary aria-label={current ? `Project ${current.name}. Switch project` : 'Pick a project'}>
        <span className="muted">Project</span>
        <b>{current ? current.name : 'Pick one'}</b>
        <Chevron />
      </summary>
      <nav className="pop" aria-label="Your projects">
        <p className="pop-label">Your projects</p>
        {projects.map((p) => (
          <Link
            key={p.id}
            to={switchPath(pathname, p.id, start)}
            aria-current={p.id === current?.id ? 'true' : undefined}
            onClick={() => setOpen(false)}
          >
            <span>
              <b>{p.name}</b>
              {p.description !== '' && <small>{p.description}</small>}
            </span>
            <span className="kind">{roleWord(p.role)}</span>
          </Link>
        ))}
        {isOwner && (
          <Link className="pop-new" to="/projects/new" onClick={() => setOpen(false)}>
            <span>+ New project</span>
          </Link>
        )}
      </nav>
    </details>
  )
}

function Account({ user, project }: { user: User; project: Project | null }) {
  const line = project ? `${roleWord(project.role)} in ${project.name}` : user.is_owner ? 'Owner' : ''
  return (
    <Link className="account-link" to="/account" aria-label={`Account: ${user.display_name}`}>
      <div className="account">
        <span className="avatar" aria-hidden="true">
          {initials(user)}
        </span>
        <div>
          <b>{user.display_name}</b>
          {line !== '' && <span>{line}</span>}
        </div>
      </div>
    </Link>
  )
}
