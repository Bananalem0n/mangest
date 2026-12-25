import type { RunApproval } from '../api/types.ts'

export const outcome: Record<Exclude<RunApproval['status'], 'pending'>, { word: string; tone: string }> = {
  approved: { word: 'Approved', tone: 'neutral' },
  rejected: { word: 'Refused', tone: 'negative' },
  cancelled: { word: 'Withdrawn', tone: 'neutral' },
  expired: { word: 'Expired', tone: 'warning' },
  revoked: { word: 'Revoked', tone: 'negative' },
}

export type Verb = 'approve' | 'refuse' | 'withdraw' | 'revoke'
export type ReviewAnswer = { token: string; acceptUnknown: boolean }

/** title names a request as its panel does: the schedule, or the task to run once. */
export const title = (a: RunApproval) => (a.kind === 'schedule' ? a.schedule_name || a.task_name : a.task_name)
export const firstName = (name: string) => name.split(' ')[0] || name
