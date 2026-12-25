import type { RunApproval } from '../api/types.ts'

/** shortCommit is a commit as the page shows it, or '' when none is known. */
export function shortCommit(commit: string): string {
  return commit.slice(0, 12)
}

/** changed: the task has a newer version than the one asked for. */
export function changedSince(a: RunApproval): boolean {
  return a.task_version === null || a.task_version !== a.current_task_version
}
