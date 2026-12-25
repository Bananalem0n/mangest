// What the run page of a task and the custom run share: the
// form's value fields, the server picker that offers only targeted servers,
// grouped by environment and server group with a tick per group, and the
// check step that sits right above Start.

import { Fragment } from 'react'
import type { Credential, Server, TaskField } from '../api/types.ts'
import { ActionIcon } from '../app/icons.tsx'
import { whereOf } from '../servers/words.ts'
import { ackWords, shownValue, type RunGate } from './words.ts'


/** ValueField is one form field of a task, as the person fills it in. */
export function ValueField({
  field: f,
  value,
  credentials = [],
  onChange,
}: {
  field: TaskField
  value: unknown
  credentials?: Credential[]
  onChange: (v: unknown) => void
}) {
  const id = `v-${f.variable}`
  const help = f.help ? <small id={`${id}-h`}>{f.help}</small> : null
  if (f.kind === 'yes_no')
    return (
      <label className="check">
        <input type="checkbox" id={id} checked={value === true} onChange={(e) => onChange(e.target.checked)} /> {f.label}
      </label>
    )
  if (f.kind === 'credential') {
    const kind = f.credential_kind ?? 'secret'
    const matching = credentials.filter((c) => c.kind === kind)
    return (
      <div className="field">
        <label htmlFor={id}>
          {f.label}
          {!f.required && <span className="faint"> (optional)</span>}
        </label>
        <select
          id={id}
          value={typeof value === 'number' ? String(value) : ''}
          aria-describedby={help ? `${id}-h` : undefined}
          onChange={(e) => onChange(e.target.value ? Number(e.target.value) : null)}
        >
          <option value="">{f.required ? 'Choose a credential…' : 'Not set'}</option>
          {matching.map((c) => (
            <option key={c.id} value={String(c.id)}>
              {c.name}
            </option>
          ))}
        </select>
        {matching.length === 0 && (
          <small>No matching credential ({kind}) is saved in this project yet. Ask an admin to add one under Credentials.</small>
        )}
        {help}
      </div>
    )
  }
  return (
    <div className="field">
      <label htmlFor={id}>
        {f.label}
        {!f.required && <span className="faint"> (optional)</span>}
      </label>
      {f.kind === 'choice' ? (
        <select id={id} value={value === null || value === undefined ? '' : String(value)} onChange={(e) => onChange(f.choices.find((c) => String(c) === e.target.value) ?? null)}>
          {!f.required && <option value="">Not set</option>}
          {f.choices.map((c) => (
            <option key={String(c)} value={String(c)}>
              {String(c)}
            </option>
          ))}
        </select>
      ) : (
        <input
          id={id}
          type={f.kind === 'number' ? 'number' : 'text'}
          value={value === null || value === undefined ? '' : String(value)}
          aria-describedby={help ? `${id}-h` : undefined}
          onChange={(e) => onChange(f.kind === 'number' ? (e.target.value === '' ? null : Number(e.target.value)) : e.target.value)}
        />
      )}
      {help}
    </div>
  )
}

const envOrder = (a: Server, b: Server) =>
  Number(b.environment.protected) - Number(a.environment.protected) || a.environment.name.localeCompare(b.environment.name)

/**
 * ServerPicker offers the servers a run may use, under a heading per
 * environment (protected ones first), a row per server group with a tick
 * that picks all of them. The others are folded under "Not targeted".
 */
export function ServerPicker({
  offered,
  notOffered,
  picked,
  blockedIds,
  onPick,
  notes,
}: {
  offered: Server[]
  notOffered: Server[]
  picked: ReadonlySet<number>
  blockedIds?: ReadonlySet<number>
  onPick: (ids: number[], on: boolean) => void
  notes: string[]
}) {
  const envs = [...new Map([...offered].sort(envOrder).map((s) => [s.environment.id, s.environment])).values()]
  const selectable = offered.filter((s) => !blockedIds?.has(s.id))
  return (
    <>
      <div className="section-title">
        <h2>Servers</h2>
        {selectable.length > 0 && (
          <label className="check small muted">
            <input type="checkbox" id="pick-all" checked={selectable.every((s) => picked.has(s.id))} onChange={(e) => onPick(selectable.map((s) => s.id), e.target.checked)} /> Select
            all {selectable.length}
          </label>
        )}
      </div>
      {notes.map((n) => (
        <p key={n} className="pick-note">
          {n}
        </p>
      ))}
      {offered.length === 0 && <p className="pick-note">No server of this project can run this playbook.</p>}
      {blockedIds && offered.some((s) => blockedIds.has(s.id)) && (
        <p className="pick-note">Servers in protected environments you cannot run on are disabled. Ask a project admin for protected environment access.</p>
      )}
      {envs.map((env) => {
        const inEnv = offered.filter((s) => s.environment.id === env.id)
        const groups = [...new Set(inEnv.map((s) => s.groups[0] ?? 'no group'))].sort()
        return (
          <div key={env.id} className="env-block">
            <h3 className={env.protected ? 'env-h prod' : 'env-h'}>
              {env.name}
              {env.protected && <span className="faint small"> protected</span>}
            </h3>
            {groups.map((g) => {
              const list = inEnv.filter((s) => (s.groups[0] ?? 'no group') === g)
              const groupSelectable = list.filter((s) => !blockedIds?.has(s.id))
              return (
                <div className="grp" key={g}>
                  <label className="grp-name grp-tick">
                    <input
                      type="checkbox"
                      data-group={`${env.name} ${g}`}
                      aria-label={`Pick every ${g} server in ${env.name}`}
                      disabled={groupSelectable.length === 0}
                      checked={groupSelectable.length > 0 && groupSelectable.every((s) => picked.has(s.id))}
                      onChange={(e) => onPick(groupSelectable.map((s) => s.id), e.target.checked)}
                    />{' '}
                    {g}
                  </label>
                  <div className="chips">
                    {list.map((s) => {
                      const blocked = blockedIds?.has(s.id) ?? false
                      return (
                        <label
                          key={s.id}
                          className={blocked ? 'chip off' : 'chip'}
                          title={blocked ? 'Protected environment access required' : whereOf(s)}
                        >
                          <input
                            type="checkbox"
                            data-server={s.id}
                            disabled={blocked}
                            checked={!blocked && picked.has(s.id)}
                            onChange={(e) => onPick([s.id], e.target.checked)}
                          />
                          <span>{s.name}</span>
                          {s.status !== 'ready' && s.status !== 'not_tested' && <i className="dot bad" title={s.status_reason} />}
                        </label>
                      )
                    })}
                  </div>
                </div>
              )
            })}
          </div>
        )
      })}
      {notOffered.length > 0 && (
        <details className="nt">
          <summary>
            Not targeted by this playbook <span className="count">{notOffered.length}</span>
          </summary>
          <p className="help">The playbook does not target these servers, so they cannot be picked.</p>
          <div className="chips">
            {notOffered.map((s) => (
              <span key={s.id} className="chip off">
                <span>{s.name}</span>
                <span className="faint small">{s.groups.join(', ')}</span>
              </span>
            ))}
          </div>
        </details>
      )}
    </>
  )
}

/** CheckStep is the exact list before Start: servers, values, what runs, who starts it. */
export function CheckStep({
  servers,
  values,
  what,
  who,
  changes,
  dry,
  gate,
  note = '',
  tick,
  onTick,
}: {
  servers: Server[]
  /** values are label, value and, for a saved task's run, where the value comes from. */
  values: [string, unknown, string?][]
  what: string
  who: string
  changes: boolean
  dry: boolean
  gate: RunGate
  /** note says what Start does when a second person must approve; a custom run has none. */
  note?: string
  tick: boolean
  onTick: (on: boolean) => void
}) {
  if (servers.length === 0)
    return (
      <section className="check-step" aria-labelledby="ck-h">
        <h2 id="ck-h">Check before you start</h2>
        <p className="muted">Pick servers above. The exact list shows here before anything starts.</p>
      </section>
    )
  const envs = [...new Map([...servers].sort(envOrder).map((s) => [s.environment.id, s.environment])).values()]
  return (
    <section className="check-step" aria-labelledby="ck-h">
      <h2 id="ck-h">Check before you start</h2>
      <p className="muted">
        {dry ? 'A dry run: a preview of what would change. ' : ''}
        {changes ? 'This changes the servers below.' : 'This only reads from the servers below.'}
      </p>
      <div className="cf-list" aria-label="Servers in this run">
        {envs.map((e) => (
          <div key={e.id}>
            <h3 className={e.protected ? 'prod' : ''}>
              {e.name} <span className="count">{servers.filter((s) => s.environment.id === e.id).length}</span>
            </h3>
            <ul>
              {servers
                .filter((s) => s.environment.id === e.id)
                .map((s) => (
                  <li key={s.id}>
                    <span className="strong">{s.name}</span>
                    <code>{whereOf(s)}</code>
                    <span className="muted">{s.groups.join(', ')}</span>
                  </li>
                ))}
            </ul>
          </div>
        ))}
      </div>
      <dl className="facts cf-facts">
        {values.map(([k, v, source]) => (
          <Fragment key={k}>
            <dt>{k}</dt>
            <dd>
              {shownValue(v)}
              {source && <span className="faint small">, {source}</span>}
            </dd>
          </Fragment>
        ))}
        <dt>What runs</dt>
        <dd>{what}</dd>
        <dt>Started by</dt>
        <dd>{who}</dd>
      </dl>
      {note && (
        <p className="notice calm" id="cf-approval">
          {note}
        </p>
      )}
      {gate.tick && (
        <label className="check cf-ack">
          <input type="checkbox" id="cf-ack" checked={tick} onChange={(e) => onTick(e.target.checked)} /> {ackWords(gate)}
        </label>
      )}
    </section>
  )
}

/** StartBar holds the run's options and Start, under the check step. */
export function StartBar({
  dry,
  diff,
  onDry,
  onDiff,
  summary,
  disabled,
  busy,
  count,
  asks = false,
}: {
  dry: boolean
  diff: boolean
  onDry: (v: boolean) => void
  onDiff: (v: boolean) => void
  summary: string
  disabled: boolean
  busy: boolean
  count: number
  /** asks is a saved task's run that sends a request for a second person instead of starting. */
  asks?: boolean
}) {
  const on = count ? ` on ${count === 1 ? '1 server' : `${count} servers`}` : ''
  const label = asks ? `${dry ? 'Ask for a dry run' : 'Ask to start'}${on}` : `${dry ? 'Dry run' : 'Start'}${on}`
  return (
    <div className="run-bar">
      <label className="check">
        <input type="checkbox" id="dry" checked={dry} onChange={(e) => onDry(e.target.checked)} /> Dry run
      </label>
      <label className="check">
        <input type="checkbox" id="diff" checked={diff} onChange={(e) => onDiff(e.target.checked)} /> Show changed lines
      </label>
      <span className="summary" aria-live="polite">
        {summary}
      </span>
      <button className="btn primary" type="submit" id="run-btn" disabled={disabled || busy}>
        <ActionIcon name="run" />
        {busy ? (asks ? 'Asking…' : 'Starting…') : label}
      </button>
    </div>
  )
}
