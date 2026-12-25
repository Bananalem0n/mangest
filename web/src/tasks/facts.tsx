// Facts the schedule and approval panels and dialogs share:
// servers grouped by environment, the task's values by their labels, and
// the states of a list (loading, could not load).

import { Fragment, type ReactNode } from 'react'
import { unreachable, type ApiError } from '../api/client.ts'
import type { Credential, TaskField } from '../api/types.ts'
import { Problem } from '../servers/parts.tsx'
import { twoPeople, valueWord, type EnvGroup } from './facts-words.ts'

/** EnvList is "Production: web-1, web-2", one line per environment, a two-person one marked. */
export function EnvList({ groups }: { groups: EnvGroup[] }) {
  if (groups.length === 0) return <span className="muted">None</span>
  return (
    <span className="envs">
      {groups.map((g, i) => (
        <span key={g.env?.id ?? `none-${i}`}>
          {g.env && <span className={twoPeople(g.env) ? 'prot' : 'muted'}>{g.env.name}:</span>} {g.names.join(', ')}
        </span>
      ))}
    </span>
  )
}

/** ValuesList is the task's values by their labels, one a line; a value the task no longer asks for keeps its name. */
export function ValuesList({ fields, values, credentials = [] }: { fields: TaskField[] | null; values: Record<string, unknown>; credentials?: Credential[] }) {
  const known = fields ?? []
  const extra = Object.keys(values ?? {}).filter((k) => !known.some((f) => f.variable === k))
  const rows: [string, string][] = [
    ...known.map((f): [string, string] => [f.label || f.variable, valueWord(f, values?.[f.variable], credentials)]),
    ...extra.map((k): [string, string] => [k, valueWord(undefined, values[k])]),
  ]
  if (rows.length === 0) return <span className="muted">The task asks for none</span>
  return (
    <>
      {rows.map(([label, word], i) => (
        <Fragment key={label}>
          {i > 0 && <br />}
          <span className="nowrap-ok">
            {label}: <b className="strong">{word}</b>
          </span>
        </Fragment>
      ))}
    </>
  )
}

/** ListLoading is the line a list shows while it loads, inside its card. */
export function ListLoading({ what }: { what: string }) {
  return (
    <p className="muted list-msg" role="status">
      Loading the {what}…
    </p>
  )
}

/**
 * ListFailed says a list could not load and offers to try again, in the
 * page's words when mangest did not answer, else with the server's reason.
 */
export function ListFailed({ what, error, onRetry }: { what: string; error: ApiError; onRetry: () => void }) {
  const msg =
    error.code === unreachable
      ? `mangest could not load ${what}. Check that mangest is still running, then try again.`
      : `mangest could not load ${what}. ${error.message}`
  return (
    <div className="list-msg">
      <Problem message={msg} />
      <button className="btn small" type="button" onClick={onRetry}>
        Try again
      </button>
    </div>
  )
}

/** Empty is the line a list shows when it has nothing yet. */
export function Empty({ children }: { children: ReactNode }) {
  return (
    <div className="list-msg">
      <p className="empty">{children}</p>
    </div>
  )
}
