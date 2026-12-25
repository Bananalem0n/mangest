// The one anatomy of every side panel: the
// head, what needs the person, the action bar, the folded groups with one
// Expand all / Collapse all, label-and-value pairs, long values with a copy
// button, and lists. Every panel of the app is built from these.

import { useEffect, useId, useState, type ReactNode } from 'react'
import { Link, type To } from 'react-router'
import { ActionIcon, type ActionName } from './icons.tsx'
import { copyText } from './panel-words.ts'

export type Tone = 'negative' | 'warning' | 'neutral' | 'positive'

/** Act is one action: a link (to) or a button (onClick). off says why it is refused right now. */
export type Act = {
  icon: ActionName
  /** The title and the spoken name; it names the row ("Test the connection to web-01"). */
  label: string
  to?: To
  state?: unknown
  /** A plain link to a file mangest serves, downloaded under this name. */
  href?: string
  download?: string
  onClick?: () => void
  off?: string | null
  busy?: boolean
}

/** Main is the panel's one labelled button. As an icon it goes by its label. */
export type Main = Act & { text: string }

export type Needs = { tone: 'negative' | 'warning'; text: ReactNode; action?: Main | null }

export type GroupSpec = {
  id: string
  title: string
  /** One phrase that names each value the group gives; hidden while the group is open. */
  summary: ReactNode
  /** True for the group that explains the panel's state: it opens by itself. */
  open?: boolean
  act?: Act | null
  body: ReactNode
}

export function StateWord({ word, tone }: { word: string; tone: Tone }) {
  return (
    <span className={`state ${tone}`}>
      <i className="dot" aria-hidden="true" />
      {word}
    </span>
  )
}

/** PanelButton is the round 32 px icon button every panel uses, in its bar, its groups and its lists. */
export function PanelButton({ act, danger = false }: { act: Act; danger?: boolean }) {
  const cls = ['pib', danger ? 'danger' : '', act.busy ? 'spin' : ''].filter(Boolean).join(' ')
  if (act.off)
    return (
      <button className={cls} type="button" aria-disabled="true" title={act.off} aria-label={act.off}>
        <ActionIcon name={act.icon} />
      </button>
    )
  if (act.href !== undefined)
    return (
      <a className={cls} href={act.href} download={act.download} title={act.label} aria-label={act.label}>
        <ActionIcon name={act.icon} />
      </a>
    )
  if (act.to !== undefined)
    return (
      <Link className={cls} to={act.to} state={act.state} title={act.label} aria-label={act.label}>
        <ActionIcon name={act.icon} />
      </Link>
    )
  return (
    <button className={cls} type="button" title={act.label} aria-label={act.label} disabled={act.busy} onClick={act.onClick}>
      <ActionIcon name={act.icon} />
    </button>
  )
}

function MainButton({ act }: { act: Main }) {
  if (act.off)
    return (
      <button className="btn primary" type="button" aria-disabled="true" title={act.off}>
        <ActionIcon name={act.icon} />
        {act.text}
      </button>
    )
  if (act.to !== undefined)
    return (
      <Link className="btn primary" to={act.to} state={act.state}>
        <ActionIcon name={act.icon} />
        {act.text}
      </Link>
    )
  return (
    <button className="btn primary" type="button" disabled={act.busy} onClick={act.onClick}>
      <ActionIcon name={act.icon} />
      {act.text}
    </button>
  )
}

type MaybeAct = Act | null | false | undefined

/**
 * ActionBar is one row that never wraps: at most one labelled button, then
 * icon buttons in the order do, check, look, open, change, then the one
 * destructive action alone at the far end.
 */
export function ActionBar({ name, main, icons = [], danger }: { name: string; main?: Main | null; icons?: readonly MaybeAct[]; danger?: Act | null }) {
  const list = icons.filter((a): a is Act => !!a)
  if (!main && list.length === 0 && !danger) return null
  return (
    <div className="abar" role="group" aria-label={`Actions on ${name}`}>
      {main && <MainButton act={main} />}
      {list.map((a) => (
        <PanelButton key={a.label} act={a} />
      ))}
      {danger && (
        <>
          <span className="sep" aria-hidden="true" />
          <PanelButton act={danger} danger />
        </>
      )}
    </div>
  )
}

const unfoldKey = (kind: string) => `mangest.unfold.${kind}`

function readUnfold(kind: string): boolean {
  try {
    return localStorage.getItem(unfoldKey(kind)) === 'all'
  } catch {
    return false
  }
}

function writeUnfold(kind: string, all: boolean) {
  try {
    if (all) localStorage.setItem(unfoldKey(kind), 'all')
    else localStorage.removeItem(unfoldKey(kind))
  } catch {
    // A browser that keeps nothing still folds, until the panel is drawn again.
  }
}

/**
 * Folds are a panel's groups under a "Details" line that carries the one
 * Expand all / Collapse all. Expand all is remembered for this kind of panel
 * in this browser; a group opened or closed by hand is not.
 */
export function Folds({ kind, name, groups }: { kind: string; name: string; groups: readonly GroupSpec[] }) {
  const base = useId()
  const [all, setAll] = useState(() => readUnfold(kind))
  const [hand, setHand] = useState<Record<string, boolean>>({})
  if (groups.length === 0) return null
  const opens = groups.map((g) => (g.id in hand ? hand[g.id] : all || !!g.open))
  const everyOpen = opens.every(Boolean)
  const n = opens.filter(Boolean).length
  const foldAll = (open: boolean) => {
    writeUnfold(kind, open)
    setAll(open)
    setHand(Object.fromEntries(groups.map((g) => [g.id, open])))
  }
  return (
    <div className="folds" data-kind={kind}>
      <div className="folds-h">
        <h3>
          Details
          <span className="pg-note">
            {n} of {groups.length} open
          </span>
        </h3>
        {groups.length > 1 && (
          <PanelButton
            act={{
              icon: everyOpen ? 'collapse' : 'expand',
              label: `${everyOpen ? 'Collapse' : 'Expand'} all groups of ${name}`,
              onClick: () => foldAll(!everyOpen),
            }}
          />
        )}
      </div>
      {groups.map((g, i) => {
        const body = `${base}-${g.id}`
        return (
          <section className="fold" key={g.id} aria-label={g.title} data-group={g.id}>
            <div className="fold-h">
              <button
                className="fold-btn"
                type="button"
                aria-expanded={opens[i]}
                aria-controls={body}
                onClick={() => setHand((h) => ({ ...h, [g.id]: !opens[i] }))}
              >
                <span className="chev" aria-hidden="true">
                  <ActionIcon name="chev" />
                </span>
                <span className="fold-t">{g.title}</span>
                <span className="fold-s">{g.summary}</span>
              </button>
              {g.act && <PanelButton act={g.act} />}
            </div>
            <div className="fold-b" id={body} hidden={!opens[i]}>
              {g.body}
            </div>
          </section>
        )
      })}
    </div>
  )
}

/** Panel is a whole side panel, top to bottom, as README section 1 orders it. */
export function Panel({
  kind,
  name,
  status,
  line,
  needs,
  aboveBar,
  main,
  icons,
  danger,
  groups,
  id,
  children,
}: {
  /** The kind Expand all is remembered for: server, task, schedule… */
  kind: string
  name: string
  status?: { word: string; tone: Tone } | null
  line?: ReactNode
  needs?: Needs | null
  aboveBar?: ReactNode
  main?: Main | null
  icons?: readonly MaybeAct[]
  danger?: Act | null
  groups: readonly GroupSpec[]
  /** data-panel, so a page and its tests can tell panels apart. */
  id?: string | number
  children?: ReactNode
}) {
  const h = useId()
  let bar = main ?? null
  let row = icons ?? []
  // When something needs the person, its fix takes the labelled slot and the usual main action becomes the first icon.
  if (needs?.action && bar) {
    row = [bar, ...row]
    bar = null
  }
  return (
    <section className="pnl" aria-labelledby={h} data-panel={id}>
      <div className="ph">
        <h2 id={h}>{name}</h2>
        {status && <StateWord word={status.word} tone={status.tone} />}
      </div>
      {line && <p className="ph-line">{line}</p>}
      {needs && (
        <div className={`needs ${needs.tone}`} role="note">
          <p>{needs.text}</p>
          {needs.action && <MainButton act={needs.action} />}
        </div>
      )}
      {aboveBar}
      <ActionBar name={name} main={bar} icons={row} danger={danger} />
      {children}
      <Folds kind={kind} name={name} groups={groups} />
    </section>
  )
}

export function Pairs({ children }: { children: ReactNode }) {
  return <dl className="st">{children}</dl>
}

/** Pair is a label above its value. A value longer than a short phrase, or with a second line, takes the full width. */
export function Pair({ label, children, sub, wide }: { label: string; children: ReactNode; sub?: ReactNode; wide?: boolean }) {
  const long = wide ?? (sub !== undefined || (typeof children === 'string' && children.length > 26))
  return (
    <div className={long ? 'long' : undefined}>
      <dt>{label}</dt>
      <dd>
        {children}
        {sub !== undefined && <span className="sub">{sub}</span>}
      </dd>
    </div>
  )
}

/** breakable lets a long value break after "SHA256:" and after each "/". */
function breakable(v: string): ReactNode {
  if (v.startsWith('SHA256:'))
    return (
      <>
        <span className="lv-pre">SHA256:</span>
        <wbr />
        {v.slice(7)}
      </>
    )
  const parts = v.split('/')
  return parts.map((p, i) => (
    <span key={i}>
      {p}
      {i < parts.length - 1 && (
        <>
          /<wbr />
        </>
      )}
    </span>
  ))
}

/** LongValue is a fingerprint, path or address: its label with a copy button, then the value across the full width. */
export function LongValue({ label, value, copy, after }: { label: string; value: string; copy: string; after?: ReactNode }) {
  const [said, setSaid] = useState('')
  useEffect(() => {
    if (!said) return
    const t = setTimeout(() => setSaid(''), 2500)
    return () => clearTimeout(t)
  }, [said])
  return (
    <div className="long">
      <dt>
        <span>
          {label}
          <span className="copied" role="status">
            {said}
          </span>
        </span>
        <PanelButton act={{ icon: 'copy', label: copy, onClick: () => void copyText(value).then((ok) => setSaid(ok ? 'Copied' : '')) }} />
      </dt>
      <dd>
        <code className="lv">{breakable(value)}</code>
        {after !== undefined && <span className="sub">{after}</span>}
      </dd>
    </div>
  )
}

/** Say is a group's sentence when it has no values to list. */
export function Say({ children }: { children: ReactNode }) {
  return <p className="say">{children}</p>
}

export type Item = { key: string | number; mark?: string; title: ReactNode; time?: string; line?: ReactNode; act?: Act | null }

/** PanelList is a list inside a panel: a mark, the title, the time at the right, one muted line under it. */
export function PanelList({ items }: { items: Item[] }) {
  return (
    <ul className="plist">
      {items.map((it) => (
        <li key={it.key} className={it.mark === undefined ? 'plain' : undefined}>
          {it.mark !== undefined && <i className={`mark mark-${it.mark}`} aria-hidden="true" />}
          <span className="t1">{it.title}</span>
          {it.time !== undefined && <span className="tm">{it.time}</span>}
          {it.act && <PanelButton act={it.act} />}
          {it.line !== undefined && <span className="t2">{it.line}</span>}
        </li>
      ))}
    </ul>
  )
}
