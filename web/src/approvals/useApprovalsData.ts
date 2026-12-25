import { useEffect, useState } from 'react'
import { asApiError, type ApiError } from '../api/client.ts'
import type { ProjectCalls } from '../api/project-calls.ts'
import type { Environment, ReviewQueueItem, RunApproval, Server, Task, TaskSchedule } from '../api/types.ts'

export function useApprovalsData(calls: ProjectCalls) {
  const [list, setList] = useState<RunApproval[] | null>(null)
  const [loadError, setLoadError] = useState<ApiError | null>(null)
  const [attempt, setAttempt] = useState(0)
  const [servers, setServers] = useState<Server[]>([])
  const [envs, setEnvs] = useState<Environment[]>([])
  const [tasks, setTasks] = useState<Task[]>([])
  const [schedules, setSchedules] = useState<Map<number, TaskSchedule>>(new Map())
  // The review queue (docs/api-execution.md, 8.4): held schedules, legacy ones included (owner ruling 1A). Viewers get 403; the tab then stays away.
  const [queue, setQueue] = useState<ReviewQueueItem[]>([])
  // Hours left are counted from when the list was loaded.
  const [now, setNow] = useState(() => Date.now())

  useEffect(() => {
    const ctl = new AbortController()
    const o = { signal: ctl.signal }
    calls.approvals(undefined, o).then(
      (all) => {
        if (ctl.signal.aborted) return
        setList(all)
        setNow(Date.now())
        setLoadError(null)
      },
      (err: unknown) => {
        if (!ctl.signal.aborted) setLoadError(asApiError(err))
      },
    )
    // Environments of a request's servers, and its values' labels, are worked out from the servers and tasks lists.
    Promise.all([
      calls.servers(o).catch(() => [] as Server[]),
      calls.environments(o).catch(() => [] as Environment[]),
      calls.tasks(o).catch(() => [] as Task[]),
    ]).then(([s, e, t]) => {
      if (ctl.signal.aborted) return
      setServers(s)
      setEnvs(e)
      setTasks(t)
    })
    calls.reviewQueue(o).then(
      (items) => {
        if (!ctl.signal.aborted) setQueue(items)
      },
      () => {
        if (!ctl.signal.aborted) setQueue([])
      },
    )
    return () => ctl.abort()
  }, [calls, attempt])

  // A request for a schedule names it but not its repeat; the task's schedules have it.
  const scheduleTasks = [...new Set((list ?? []).filter((a) => a.kind === 'schedule').map((a) => a.task_id))].join(',')
  useEffect(() => {
    if (!scheduleTasks) return
    const ctl = new AbortController()
    Promise.all(scheduleTasks.split(',').map((id) => calls.taskSchedules(Number(id), { signal: ctl.signal }).catch(() => [] as TaskSchedule[]))).then((all) => {
      if (!ctl.signal.aborted) setSchedules(new Map(all.flat().map((s) => [s.id, s])))
    })
    return () => ctl.abort()
  }, [calls, scheduleTasks])

  return { list, setList, loadError, setAttempt, servers, envs, tasks, schedules, queue, now }
}
