// The right-hand rail of the Standards page: one selected cell or one
// selected standard, built from the shared Panel anatomy.

import { useState } from 'react'
import { Link } from 'react-router'
import type { ApiError } from '../api/client.ts'
import type { Control, Standard, StandardCell, StandardServer } from '../api/types.ts'
import { Pair, Pairs, Panel, Say, type Tone } from '../app/panel.tsx'
import { listWords } from '../app/panel-words.ts'
import { runPath } from '../run/words.ts'
import { RefusedHostKeys } from '../servers/HostKey.tsx'
import { isHostKeyRefusal } from '../servers/hostkey-words.ts'
import { Problem } from '../servers/parts.tsx'
import { tasksPath } from '../tasks/words.ts'
import { ControlsPanel } from './ControlsPanel.tsx'
import { ExceptionsList } from './ExceptionsList.tsx'
import { canBring, sentence, staleWhy, stateWord, totalsWords, untested } from './words.ts'

function Refusal({ projectId, error }: { projectId: number; error: ApiError | null }) {
  if (!error) return null
  return (
    <>
      {!isHostKeyRefusal(error) && <Problem message={error.message} />}
      <RefusedHostKeys projectId={projectId} error={error} />
    </>
  )
}

const cellTone: Record<StandardCell['state'], Tone> = { meets: 'neutral', differs: 'warning', failed: 'negative', unreachable: 'negative', not_checked: 'neutral' }

export function CellPanel({
  projectId,
  std,
  srv,
  c,
  days,
  busy,
  problem,
  admin,
  servers,
  onChanged,
  onCheck,
  onBring,
}: {
  projectId: number
  std: Standard
  srv: StandardServer
  c: StandardCell
  days: number
  busy: boolean
  problem: ApiError | null
  admin: boolean
  servers: StandardServer[]
  onChanged: () => void
  onCheck: () => void
  onBring: () => void
}) {
  const name = `${std.name} on ${srv.name}`
  const [controls, setControls] = useState<Control[]>([])
  const [controlsRev, setControlsRev] = useState(0)
  const [exceptionsRev, setExceptionsRev] = useState(0)

  return (
    <Panel
      kind="standard-cell"
      id={`${std.task_id}-${srv.id}`}
      name={name}
      status={{ word: stateWord[c.state], tone: cellTone[c.state] }}
      line={sentence(c, srv.name)}
      aboveBar={
        c.evidence ? (
          <ControlsPanel
            key={`${std.task_id}-${srv.id}-${controlsRev}`}
            projectId={projectId}
            taskId={std.task_id}
            server={srv}
            admin={admin}
            onControls={setControls}
            onChanged={() => {
              setExceptionsRev((n) => n + 1)
              onChanged()
            }}
          />
        ) : null
      }
      main={canBring(std, c) ? { icon: 'run', text: 'Bring to standard', label: `Bring ${srv.name} to ${std.name}`, onClick: onBring, busy } : null}
      icons={[
        std.may_run ? { icon: 'test', label: `Check ${name} now`, onClick: onCheck, busy } : null,
        c.run_id !== null ? { icon: 'history', label: `Open run ${c.run_id}, the last check`, to: runPath(projectId, c.run_id) } : null,
        { icon: 'file', label: `Open the task ${std.name}`, to: tasksPath(projectId, std.task_id) },
      ]}
      groups={[
        {
          id: 'last',
          title: 'Last check',
          open: c.state !== 'meets' || c.stale,
          summary:
            c.run_id !== null
              ? `Run ${c.run_id}${c.dry_run !== null ? `, ${c.dry_run ? 'a dry run' : 'a real run'}` : ''}; in ${srv.environment.name}; against ${std.name} version ${std.version}`
              : 'Not checked yet',
          body: (
            <>
              <Pairs>
                <Pair label="Run" wide>
                  {c.run_id !== null ? (
                    <Link className="ulink" to={runPath(projectId, c.run_id)}>
                      Run #{c.run_id}
                    </Link>
                  ) : (
                    'None yet'
                  )}
                  {c.dry_run !== null && <span className="faint">{c.dry_run ? ', a dry run' : ', a real run'}</span>}
                </Pair>
                <Pair label="Environment">{srv.environment.name}</Pair>
                <Pair label="Standard" wide>
                  <Link className="ulink" to={tasksPath(projectId, std.task_id)}>
                    {std.name}
                  </Link>
                  , version {std.version}
                </Pair>
              </Pairs>
              {c.untested_steps > 0 && <p className="pg-foot untested">{untested(c.untested_steps)}</p>}
              {c.stale && <p className="pg-foot stale">{staleWhy(c, days)}</p>}
            </>
          ),
        },
      ]}
    >
      <Refusal projectId={projectId} error={problem} />
      {c.evidence && (
        <ExceptionsList
          key={std.task_id}
          projectId={projectId}
          taskId={std.task_id}
          admin={admin}
          servers={servers}
          controls={controls}
          refreshKey={exceptionsRev}
          onRevoked={() => {
            setControlsRev((n) => n + 1)
            onChanged()
          }}
        />
      )}
    </Panel>
  )
}

export function StandardPanel({
  projectId,
  std,
  eligibleCount,
  admin,
  servers,
  busy,
  bringBlocked,
  problem,
  onCheck,
  onBring,
}: {
  projectId: number
  std: Standard
  eligibleCount: number
  admin: boolean
  servers: StandardServer[]
  busy: boolean
  bringBlocked: boolean
  problem: ApiError | null
  onCheck: () => void
  onBring: () => void
}) {
  const pins = std.pins.map((p) => `${p.group_name} in ${p.environment_name ?? `environment ${p.environment_id}`}`).join('; ')
  const totals = totalsWords(std.totals)
  const differs = eligibleCount
  return (
    <Panel
      kind="standard"
      id={std.task_id}
      name={std.name}
      line={std.summary || undefined}
      needs={servers.length === 0 ? { tone: 'warning', text: 'No server matches its pinned groups right now, so there is nothing to check.' } : null}
      main={std.may_run && differs > 0 ? { icon: 'run', text: `Bring ${differs} to standard`, label: `Bring the servers that differ to ${std.name}`, onClick: onBring, busy: bringBlocked } : null}
      icons={[
        std.may_run && servers.length > 0 ? { icon: 'test', label: `Check ${std.name} on every server`, onClick: onCheck, busy } : null,
        { icon: 'file', label: `Open the task ${std.name}`, to: tasksPath(projectId, std.task_id) },
        admin ? { icon: 'clock', label: `Check ${std.name} every day`, to: tasksPath(projectId, std.task_id, '/schedules/new/daily-check') } : null,
      ]}
      groups={[
        {
          id: 'tot',
          title: 'Its servers',
          open: std.totals.differs > 0,
          summary: totals.length ? totals.join('; ') : 'None to check',
          body: totals.length ? (
            <ul className="std-totals" aria-label="Its servers by state">
              {totals.map((w) => (
                <li key={w}>{w}</li>
              ))}
            </ul>
          ) : (
            <Say>No server matches its pinned groups right now.</Say>
          ),
        },
        {
          id: 'pins',
          title: 'Applies to',
          summary: `${pins ? `Pinned to ${pins}` : 'No pinned groups'}; ${servers.length ? `servers ${listWords(servers.map((s) => s.name))}` : 'no servers'}; task ${std.name} version ${std.version}`,
          body: (
            <Pairs>
              <Pair label="Pinned" wide>
                {pins || 'No pinned groups'}
              </Pair>
              <Pair label="Servers" wide>
                {servers.length ? servers.map((s) => s.name).join(', ') : 'None'}
              </Pair>
              <Pair label="Task" wide>
                <Link className="ulink" to={tasksPath(projectId, std.task_id)}>
                  {std.name}
                </Link>
                , version {std.version}
              </Pair>
            </Pairs>
          ),
        },
      ]}
    >
      <Refusal projectId={projectId} error={problem} />
    </Panel>
  )
}
