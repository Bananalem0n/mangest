import { useEffect, useState } from 'react'
import { Link } from 'react-router'
import { asApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Project } from '../api/types.ts'
import { Tick } from '../app/icons.tsx'
import { connectRepoPath } from '../repos/paths.ts'
import { tasksPath } from '../tasks/words.ts'
import { Problem } from './parts.tsx'
import { plural, serversPath, type Can } from './words.ts'

type Step = {
  title: string
  text: string
  done: boolean
  doneText: string
  to: string
  label: string
  needs?: string
}

/**
 * Guide is the first-time guide: five steps from an empty project
 * to a task anyone can run.
 */
export function Guide({ project, calls, can }: { project: Project; calls: ProjectCalls; can: Can }) {
  const [counts, setCounts] = useState<{ repos: number; tasks: number; runs: number; people: number } | null>(null)
  const [problem, setProblem] = useState('')
  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    Promise.all([calls.repositories(o), calls.tasks(o), calls.runsLatest(o), calls.people(o)]).then(
      ([repos, tasks, runs, people]) =>
        setCounts({ repos: repos.length, tasks: tasks.length, runs: runs.length, people: people.length }),
      (err: unknown) => {
        if (!ctl.signal.aborted) setProblem(asApiError(err).message)
      },
    )
    return () => ctl.abort()
  }, [calls])

  const c = counts ?? { repos: 0, tasks: 0, runs: 0, people: 1 }
  const steps: Step[] = [
    {
      title: 'Add a server',
      text: 'Give its address and the user mangest logs in as. mangest tests the connection and says in plain words what works.',
      done: false,
      doneText: '',
      to: `${serversPath(project.id)}/new`,
      label: 'Add a server',
    },
    {
      title: 'Connect a repository',
      text: 'Point mangest at the git repository that holds your Ansible playbooks. mangest reads it and never writes to it.',
      done: c.repos > 0,
      doneText: plural(c.repos, 'repository', 'repositories') + ' connected',
      to: connectRepoPath(project.id),
      label: 'Connect a repository',
    },
    {
      title: 'Make a task from a playbook',
      text: 'Give a playbook a plain name, a description and a form, so anyone on the team can run it without knowing Ansible.',
      done: c.tasks > 0,
      doneText: plural(c.tasks, 'task'),
      to: tasksPath(project.id, undefined, '/new'),
      label: 'New task',
      needs: c.repos ? '' : 'Needs a repository first',
    },
    {
      title: 'Run it',
      text: 'Pick the servers, check the list mangest shows you, and start. Tick Dry run to see a preview first.',
      done: c.runs > 0,
      doneText: c.runs > 0 ? 'Runs started' : '',
      to: tasksPath(project.id),
      label: 'Open tasks',
      needs: c.tasks ? '' : 'Needs a task first',
    },
    {
      title: 'Invite your team',
      text: 'Operators run tasks, viewers read history, admins change the set-up. People only see the projects they are in.',
      done: c.people > 1,
      doneText: plural(c.people, 'person', 'people') + ' in this project',
      to: `/projects/${project.id}/members`,
      label: 'Invite people',
    },
  ]
  const done = steps.filter((x) => x.done).length
  const next = steps.findIndex((x) => !x.done)
  return (
    <>
      <div className="title-row">
        <div>
          <h1>Set up {project.name}</h1>
          <p className="sub">
            No servers in {project.name} yet. Five steps from an empty project to a task anyone on your team can run
            with one click.
          </p>
        </div>
      </div>
      <Problem message={problem} />
      <section className="card guide-card" aria-labelledby="guide-h">
        <div className="card-head">
          <h2 id="guide-h">Getting started</h2>
          <span className="muted small num">
            {done} of {steps.length} done
          </span>
        </div>
        <div
          className="progress"
          role="progressbar"
          aria-label="Set-up progress"
          aria-valuemin={0}
          aria-valuemax={steps.length}
          aria-valuenow={done}
        >
          <i style={{ width: `${(done / steps.length) * 100}%` }} />
        </div>
        <ol className="guide">
          {steps.map((x, i) => (
            <li key={x.title} className={x.done ? 'done' : i === next ? 'next' : ''}>
              <span className="g-n" aria-hidden="true">
                {x.done ? <Tick /> : i + 1}
              </span>
              <div className="g-text">
                <h3>
                  {x.title}
                  {x.done && <span className="vh"> (done)</span>}
                </h3>
                <p>{x.text}</p>
              </div>
              <div className="g-act">
                {x.done ? (
                  <span className="muted small">{x.doneText}</span>
                ) : x.needs ? (
                  <span className="faint small">{x.needs}</span>
                ) : !can.admin ? (
                  <span className="faint small">Ask a project admin</span>
                ) : (
                  <Link className={i === next ? 'btn primary' : 'btn'} to={x.to}>
                    {x.label}
                  </Link>
                )}
              </div>
            </li>
          ))}
        </ol>
      </section>
    </>
  )
}
