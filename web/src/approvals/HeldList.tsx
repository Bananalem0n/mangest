import type { ReviewQueueItem } from '../api/types.ts'
import { IconButton } from '../servers/parts.tsx'
import { when } from '../tasks/words.ts'

/**
 * HeldList: schedules that do not start until a person acts (docs/api-execution.md, 8.4), those held at the upgrade first (owner ruling 1A). Server names
 * only for who may see them; others get counts. An admin may ask for a fresh review; nothing here starts a run or catches up a missed start.
 */
export function HeldList({ items, isAdmin, busy, onAsk }: { items: ReviewQueueItem[]; isAdmin: boolean; busy: boolean; onAsk: (i: ReviewQueueItem) => void }) {
  const legacy = items.filter((i) => i.reason === 'legacy_approval').length
  return (
    <section className="card" aria-label="Held schedules">
      {legacy > 0 && (
        <p className="notice health-warn">
          {legacy === 1
            ? '1 schedule from before the upgrade is held until someone approves it again.'
            : `${legacy} schedules from before the upgrade are held until someone approves them again.`}{' '}
          No missed start is caught up.
        </p>
      )}
      {items.length === 0 ? (
        <p className="empty">No schedule is held.</p>
      ) : (
        <div className="table-wrap">
          <table className="stack-sm calm">
            <thead>
              <tr>
                <th>Schedule</th>
                <th>Why it is held</th>
                <th>Servers</th>
                <th>Since</th>
                <th className="act">
                  <span className="vh">Actions</span>
                </th>
              </tr>
            </thead>
            <tbody>
              {items.map((i) => (
                <tr key={i.schedule_id ?? i.task_id}>
                  <td className="k1">
                    <span className="strong">{i.task_name}</span>
                  </td>
                  <td className="l2">{i.message}</td>
                  <td className="l2">{i.may_see_details && i.servers.length ? i.servers.join(', ') : i.summary}</td>
                  <td className="k2 nowrap">{i.since ? when(i.since) : ''}</td>
                  <td className="act">
                    {isAdmin && i.schedule_id !== null && (
                      <IconButton icon="undo" label={`Ask for a fresh review of ${i.task_name}`} disabled={busy} onClick={() => onAsk(i)} />
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </section>
  )
}
