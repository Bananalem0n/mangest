// What the Overview says, kept apart from React so the rules
// can be read in one place. Everything comes from calls that already exist.

import type { ProjectWebhook, RunApproval, Server, StandardsGrid, TaskRun, TaskSchedule } from '../api/types.ts'
import { at, left } from '../app/time.ts'
import { runPath } from '../run/paths.ts'
import { diskFull, factsOld } from '../servers/facts-words.ts'
import { hostKeyPath, needsKey } from '../servers/hostkey-words.ts'
import { serversPath } from '../servers/words.ts'
import { standardsPath } from '../standards/words.ts'
import { stateOf } from '../tasks/schedule-words.ts'
import { tasksPath } from '../tasks/words.ts'

/** How far back "runs that failed" looks. */
export const recentMs = 24 * 3600e3
/** At most this many failed runs are listed one by one; the rest are one line leading to History. */
export const failedShown = 5
export const comingCount = 5
export const latelyCount = 8

export type Tone = 'negative' | 'warning'

/** One thing that needs a person: a named word, a sentence (or a name with compact meta), and a link to where it is fixed. */
export type NeedItem = { key: string; word: string; tone: Tone; text: string; meta?: string; to: string; link: string }

/** What the Overview read; a source left out could not be read and adds nothing. */
export type Sources = {
  approvals?: RunApproval[]
  runs?: TaskRun[]
  schedules?: TaskSchedule[]
  servers?: Server[]
  webhooks?: ProjectWebhook[]
  standards?: StandardsGrid
}

export type Who = { projectId: number; admin: boolean; now?: number }

export const runName = (r: TaskRun) => (r.task_id !== null && r.task_name ? r.task_name : r.playbook)

const list = (names: string[]) => names.join(', ')
const plural = (n: number, one: string, many: string) => `${n} ${n === 1 ? one : many}`
const approvalsPath = (projectId: number, id: number) => `/projects/${projectId}/approvals/${id}`
const schedulePath = (projectId: number, s: TaskSchedule) => tasksPath(projectId, s.task_id, `/schedules/${s.id}`)

function approvalItems(approvals: RunApproval[], { projectId, now = Date.now() }: Who): NeedItem[] {
  return approvals
    .filter((a) => a.status === 'pending' && a.may_decide)
    .sort((a, b) => Date.parse(a.expires_at) - Date.parse(b.expires_at))
    .map((a) => {
      const what =
        a.kind === 'schedule'
          ? `asks to approve the schedule ${a.schedule_name} of ${a.task_name}.`
          : `asks ${a.dry_run ? 'for a dry run of' : 'to run'} ${a.task_name} on ${list(a.server_names)}.`
      return {
        key: `approval-${a.id}`,
        word: 'Pending',
        tone: 'warning',
        text: `${a.requester_name} ${what} It expires in ${left(a.expires_at, now)}.`,
        to: approvalsPath(projectId, a.id),
        link: 'Decide',
      }
    })
}

/** failedRecently: the runs that failed or ran out of time in the last 24 hours, newest first. */
export function failedRecently(runs: TaskRun[], now = Date.now()): TaskRun[] {
  return runs
    .filter((r) => (r.status === 'failed' || r.status === 'timed_out') && now - Date.parse(r.started_at) <= recentMs)
    .sort((a, b) => b.id - a.id)
}

/**
 * A run names the schedule that started it only through the schedule's
 * last_run_id, so only a schedule's newest run is known as scheduled.
 * ponytail: older scheduled runs show their run-as person; add a trigger to the run list when that matters.
 */
function runItems(runs: TaskRun[], schedules: TaskSchedule[], { projectId, now = Date.now() }: Who): NeedItem[] {
  const failed = failedRecently(runs, now)
  const startedBy = new Map(schedules.filter((s) => s.last_run_id !== null).map((s) => [s.last_run_id, s.name]))
  // The task name stands alone; status, time and actor are separate facts, not a sentence.
  const items: NeedItem[] = failed.slice(0, failedShown).map((r) => ({
    key: `run-${r.id}`,
    word: r.status === 'timed_out' ? 'Timed out' : 'Failed',
    tone: 'negative',
    text: runName(r),
    meta: [r.dry_run ? 'Dry run' : '', at(r.started_at), startedBy.has(r.id) ? `Started by the schedule ${startedBy.get(r.id)}` : r.started_by]
      .filter(Boolean)
      .join(' · '),
    to: runPath(projectId, r.id),
    link: `Run #${r.id}`,
  }))
  const more = failed.length - failedShown
  if (more > 0)
    items.push({
      key: 'run-more',
      word: 'Failed',
      tone: 'negative',
      text: `${plural(more, 'more run', 'more runs')} failed in the last 24 hours.`,
      to: `/projects/${projectId}/history?status=failed&period=24h`,
      link: 'See them in History',
    })
  return items
}

/** A server shows once: an unconfirmed key first, since every run refuses it until then. */
function serverItems(servers: Server[], { projectId, admin }: Who): NeedItem[] {
  const offered = servers.filter((s) => s.in_inventory).sort((a, b) => a.name.localeCompare(b.name))
  const out: NeedItem[] = []
  for (const s of offered) {
    if (needsKey(s))
      out.push({
        key: `key-${s.id}`,
        word: 'Host key not confirmed',
        tone: 'warning',
        text: `${s.name} will not run until its host key is confirmed.${admin ? '' : ' A project admin confirms it.'}`,
        to: admin ? hostKeyPath(projectId, s.id) : serversPath(projectId, s.id),
        link: admin ? `Confirm the host key of ${s.name}` : `Open ${s.name}`,
      })
    else if (s.status === 'unreachable')
      out.push({
        key: `unreachable-${s.id}`,
        word: 'Unreachable',
        tone: 'negative',
        text: `${s.name} could not be reached at its last test.${s.test?.tested_at ? ` It was tested ${at(s.test.tested_at)}.` : ''}`,
        to: serversPath(projectId, s.id),
        link: `Open ${s.name}`,
      })
  }
  return out
}

function diskItems(servers: Server[], { projectId, now = Date.now() }: Who): NeedItem[] {
  return servers
    .filter((s) => s.in_inventory && s.facts && diskFull(s.facts))
    .sort((a, b) => (b.facts!.root_disk!.used_percent - a.facts!.root_disk!.used_percent) || a.name.localeCompare(b.name))
    .map((s) => ({
      key: `disk-${s.id}`,
      word: 'Disk nearly full',
      tone: 'warning',
      text: `The disk of ${s.name} is ${s.facts!.root_disk!.used_percent}% used.${factsOld(s.facts!, now) ? ' This was read more than 7 days ago.' : ''}`,
      to: serversPath(projectId, s.id),
      link: `Open ${s.name}`,
    }))
}

/** A schedule waiting on an approval this person may decide is already listed as that approval. */
function scheduleItems(schedules: TaskSchedule[], approvals: RunApproval[] | undefined, { projectId }: Who): NeedItem[] {
  const decidable = new Set((approvals ?? []).filter((a) => a.status === 'pending' && a.may_decide).map((a) => a.id))
  const out: NeedItem[] = []
  for (const s of schedules) {
    const state = stateOf(s)
    if (!state || state.word === 'Skipped a start') continue
    const named = `the schedule ${s.name} of ${s.task_name}`
    const Named = `The schedule ${s.name} of ${s.task_name}`
    const base = { key: `schedule-${s.id}`, tone: state.tone === 'negative' ? 'negative' : 'warning', to: schedulePath(projectId, s), link: `Open ${s.name}` } as const
    const a = s.approval
    switch (state.word) {
      case 'Paused by mangest':
        out.push({ ...base, word: state.word, text: `${Named} is paused: ${s.paused_reason}` })
        break
      case 'Paused':
        out.push({ ...base, word: state.word, text: `${Named} is paused, so it does not start.` })
        break
      case 'Waiting for approval':
        if (a.approval_id !== null && decidable.has(a.approval_id)) break
        out.push({
          ...base,
          word: state.word,
          text: `${Named} waits for a second person to approve it.`,
          ...(a.approval_id !== null ? { to: approvalsPath(projectId, a.approval_id), link: 'Open the request' } : {}),
        })
        break
      case 'Approval refused':
        out.push({ ...base, word: state.word, text: `${a.decider_name || 'A second person'} refused ${named}.` })
        break
      case 'Approval expired':
        out.push({ ...base, word: state.word, text: `Nobody approved ${named} in time, so it does not start.` })
        break
      case 'Last start did not begin':
        out.push({ ...base, word: 'Start refused', text: `The last start of ${s.name} (${s.task_name}) did not begin: ${s.last_error}` })
        break
    }
  }
  return out
}

/** failing: the webhook's newest try did not get through, a test included. */
export function failing(wh: ProjectWebhook): boolean {
  if (!wh.enabled) return false
  const newest = (wh.attempts ?? [])[0]
  return newest ? newest.error !== '' : wh.last_error !== ''
}

function webhookItems(webhooks: ProjectWebhook[], { projectId }: Who): NeedItem[] {
  return webhooks.filter(failing).map((wh) => ({
    key: `webhook-${wh.id}`,
    word: 'Webhook failing',
    tone: 'negative',
    text: `The webhook ${wh.name} could not deliver its last message.`,
    to: `/projects/${projectId}/settings/webhooks/${wh.id}`,
    link: `Open ${wh.name}`,
  }))
}

function standardItems(grid: StandardsGrid, { projectId }: Who): NeedItem[] {
  const name = new Map(grid.servers.map((s) => [s.id, s.name]))
  return grid.standards.flatMap((std) => {
    const differ = grid.cells.filter((c) => c.task_id === std.task_id && c.state === 'differs').map((c) => name.get(c.server_id) ?? `server ${c.server_id}`)
    if (differ.length === 0) return []
    return [
      {
        key: `standard-${std.task_id}`,
        word: 'Differs',
        tone: 'warning' as const,
        text: `${std.name} differs on ${plural(differ.length, 'server', 'servers')}: ${list(differ)}.`,
        to: standardsPath(projectId, `/${std.task_id}`),
        link: `Open ${std.name}`,
      },
    ]
  })
}

/**
 * needsYou lists what needs a person, most urgent first: someone waiting on
 * them, then work that went wrong, then servers that cannot run, then what
 * will go wrong unless someone acts, then drift from a standard.
 */
export function needsYou(src: Sources, who: Who): NeedItem[] {
  return [
    ...(src.approvals ? approvalItems(src.approvals, who) : []),
    ...(src.runs ? runItems(src.runs, src.schedules ?? [], who) : []),
    ...(src.servers ? serverItems(src.servers, who) : []),
    ...(src.servers ? diskItems(src.servers, who) : []),
    ...(src.schedules ? scheduleItems(src.schedules, src.approvals, who) : []),
    ...(src.webhooks ? webhookItems(src.webhooks, who) : []),
    ...(src.standards ? standardItems(src.standards, who) : []),
  ]
}

export type Start = { key: string; at: string; schedule: TaskSchedule; to: string }

/** comingUp is the next starts of the schedules that are on, soonest first. */
export function comingUp(schedules: TaskSchedule[], projectId: number, n = comingCount): Start[] {
  return schedules
    .filter((s) => s.enabled)
    .flatMap((s) => (s.next_runs ?? []).map((t) => ({ key: `${s.id}-${t}`, at: t, schedule: s, to: schedulePath(projectId, s) })))
    .sort((a, b) => Date.parse(a.at) - Date.parse(b.at))
    .slice(0, n)
}
