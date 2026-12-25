import type { KeyboardEvent, Dispatch, SetStateAction } from 'react'
import { Link, useLocation, useNavigate } from 'react-router'
import type { InventorySource, Server, Tag } from '../api/types.ts'
import type { useFolded } from '../app/fold.ts'
import { FoldAll, Group } from '../app/groups.tsx'
import { TagFilter } from '../app/TagFilter.tsx'
import { reposPath } from '../repos/paths.ts'
import { TagChips } from '../tasks/TagsBlock.tsx'
import { diskFull, systemOf, systemsOf } from './facts-words.ts'
import { keyStateOf, needsKey } from './hostkey-words.ts'
import { IconButton, StatusCell } from './parts.tsx'
import { activeTab, canOf, environmentsOf, groupsOf, serversPath, tabsOf, whereOf, type Can, type Filters } from './words.ts'
import type { Loaded } from './useServersData.ts'

type TableProps = {
  data: Loaded
  tagMatched: Server[]
  rows: Server[]
  shown: Server | null
  filters: Filters
  setFilters: Dispatch<SetStateAction<Filters>>
  tagFilter: string
  setTagFilter: (value: string) => void
  fold: ReturnType<typeof useFolded>
  repoName: (id: number) => string
  sourceOf: (server: Server) => InventorySource | null
  tagsOf: (server: Server) => Tag[]
  testing: ReadonlySet<number>
  test: (server: Server) => Promise<void>
}

export function ServersTable({
  data,
  tagMatched,
  rows,
  shown,
  filters,
  setFilters,
  tagFilter,
  setTagFilter,
  fold,
  repoName,
  sourceOf,
  tagsOf,
  testing,
  test,
}: TableProps) {
  const { project, servers, sources, tagEntries } = data
  const location = useLocation()
  const navigate = useNavigate()
  const can = canOf(project.role)
  const tab = activeTab(tagMatched, filters)
  const envs = environmentsOf(tagMatched)
  const groups = groupsOf(tagMatched)
  const systems = systemsOf(tagMatched)

  const pick = (s: Server) => navigate({ pathname: serversPath(project.id, s.id), search: location.search })
  const rowKey = (e: KeyboardEvent<HTMLTableRowElement>, s: Server) => {
    if (e.target !== e.currentTarget) return
    if (e.key === 'Enter' || e.key === ' ') {
      e.preventDefault()
      pick(s)
    }
  }

  // Servers grouped by the inventory file they come from, then the ones
  // added by hand, each group foldable; one group is not worth a header.
  const bySource = [
    ...sources.map((f) => ({
      key: `source-${f.id}`,
      title: `${repoName(f.repository_id)} / ${f.path}`,
      note: f.environment.name,
      list: rows.filter((x) => x.inventory_source_id === f.id),
    })),
    { key: 'hand', title: 'Added by hand', note: undefined, list: rows.filter((x) => x.inventory_source_id === null || !sources.some((f) => f.id === x.inventory_source_id)) },
  ].filter((g) => g.list.length > 0)
  const row = (s: Server) => {
    const f = sourceOf(s)
    return (
      <tr
        key={s.id}
        className={['click', s === shown ? 'sel' : '', s.in_inventory ? '' : 'off'].filter(Boolean).join(' ')}
        tabIndex={0}
        aria-label={`Show ${s.name}`}
        aria-current={s === shown ? 'true' : undefined}
        data-server={s.id}
        onClick={() => pick(s)}
        onKeyDown={(e) => rowKey(e, s)}
      >
        <td className="k1">
          <Link className="name-link" to={{ pathname: serversPath(project.id, s.id), search: location.search }} tabIndex={-1}>
            {s.name}
          </Link>
          {!s.in_inventory && <span className="faint small"> no longer in the file</span>}
          <TagChips tags={tagsOf(s)} />
          {s.facts && systemOf(s) && (
            <div className="sys-line faint small">
              {systemOf(s)}
              {diskFull(s.facts) && (
                <>
                  {' · '}
                  <span className="state warning">disk {s.facts.root_disk?.used_percent}% used</span>
                </>
              )}
            </div>
          )}
        </td>
        <td className="l2 mono muted nowrap">{whereOf(s)}</td>
        <td className="l2 muted">{s.environment.name}</td>
        <td className="l2 muted hide-rail nowrap">
          {f ? <span className="mono">{f.path}</span> : 'Added by hand'}
        </td>
        <td className="k2 nowrap" title={s.status_reason || undefined}>
          {needsKey(s) ? (
            <span className={`state ${keyStateOf(s) === 'changed' ? 'negative' : 'warning'}`}>
              <i className="dot" />
              {keyStateOf(s) === 'changed' ? 'Key changed' : 'Key not confirmed'}
            </span>
          ) : (
            <StatusCell server={s} />
          )}
        </td>
        <td className="act">
          <RowActions
            projectId={project.id}
            server={s}
            source={f}
            can={can}
            testing={testing.has(s.id)}
            onTest={() => void test(s)}
          />
        </td>
      </tr>
    )
  }

  const renderTable = (list: Server[]) => (
    <div className="table-wrap">
      <table className="stack-sm">
        <thead>
          <tr>
            <th>Server</th>
            <th>Address</th>
            <th>Environment</th>
            <th className="hide-rail">Source</th>
            <th>Status</th>
            <th>
              <span className="vh">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>{list.map(row)}</tbody>
      </table>
    </div>
  )

  return (
    <section className="card" aria-label="Servers">
      <div className="tabs" role="tablist" aria-label="Show by status">
        {tabsOf(tagMatched, filters).map((t) => (
          <button
            key={t.key}
            type="button"
            role="tab"
            aria-selected={t.key === tab}
            data-tab={t.key}
            onClick={() => setFilters((f) => ({ ...f, tab: t.key }))}
          >
            {t.label}
            <span className="n">{t.count}</span>
          </button>
        ))}
      </div>
      <div className="toolbar">
        <div className="filters">
          <input
            type="search"
            placeholder="Find a server"
            aria-label="Find a server by name, address or group"
            value={filters.q}
            onChange={(e) => setFilters((f) => ({ ...f, q: e.target.value }))}
          />
          {envs.length > 1 && (
            <>
              <label className="vh" htmlFor="srv-e">
                Environment
              </label>
              <select
                id="srv-e"
                className="f-sel"
                value={filters.env}
                onChange={(e) => setFilters((f) => ({ ...f, env: e.target.value }))}
              >
                <option value="">Any environment</option>
                {envs.map((e) => (
                  <option key={e.id} value={String(e.id)}>
                    {e.name}
                  </option>
                ))}
              </select>
            </>
          )}
          <label className="vh" htmlFor="srv-g">
            Group
          </label>
          <select
            id="srv-g"
            className="f-sel"
            value={filters.group}
            onChange={(e) => setFilters((f) => ({ ...f, group: e.target.value }))}
          >
            <option value="">Any group</option>
            {groups.map((g) => (
              <option key={g} value={g}>
                {g}
              </option>
            ))}
          </select>
          {systems.length > 0 && (
            <>
              <label className="vh" htmlFor="srv-sys">
                System
              </label>
              <select
                id="srv-sys"
                className="f-sel"
                value={filters.system}
                onChange={(e) => setFilters((f) => ({ ...f, system: e.target.value }))}
              >
                <option value="">Any system</option>
                {systems.map((x) => (
                  <option key={x} value={x}>
                    {x}
                  </option>
                ))}
              </select>
            </>
          )}
          <TagFilter id="srv-tag" entries={tagEntries} value={tagFilter} onChange={setTagFilter} />
        </div>
        <div className="toolbar-end">
          {(rows.length !== servers.length || tagFilter !== '') && (
            <span className="meta num">
              {rows.length} of {servers.length}
            </span>
          )}
          {sources.length > 0 && (
            <FoldAll keys={bySource.map((g) => g.key)} folded={fold.folded} onFold={() => fold.foldAll(bySource.map((g) => g.key))} onOpen={fold.openAll} />
          )}
        </div>
      </div>
      {rows.length > 0 ? (
        sources.length > 0 ? (
          bySource.map((g) => (
            <Group key={g.key} id={g.key} title={g.title} count={g.list.length} note={g.note} open={!fold.folded.has(g.key)} onToggle={() => fold.toggle(g.key)}>
              {renderTable(g.list)}
            </Group>
          ))
        ) : (
          renderTable(rows)
        )
      ) : (
        <p className="empty">No server matches these filters.</p>
      )}
    </section>
  )
}

/**
 * RowActions are the same three places on every row: test, its runs, and its
 * file or edit. A place the person may not use is kept empty, so the column
 * lines up.
 */
function RowActions({
  projectId,
  server: s,
  source,
  can,
  testing,
  onTest,
}: {
  projectId: number
  server: Server
  source: InventorySource | null
  can: Can
  testing: boolean
  onTest: () => void
}) {
  const navigate = useNavigate()
  return (
    <>
      {can.run ? (
        <IconButton icon="test" label={`Test the connection to ${s.name}`} onClick={onTest} disabled={testing} spin={testing} />
      ) : (
        <span className="ib-gap" aria-hidden="true" />
      )}
      <IconButton icon="history" label={`Runs on ${s.name}`} onClick={() => navigate(`/projects/${projectId}/history?server_id=${s.id}`)} />
      {source ? (
        <IconButton icon="file" label={`Open ${source.path}`} onClick={() => navigate(reposPath(projectId, source.repository_id))} />
      ) : can.admin ? (
        <IconButton icon="edit" label={`Edit ${s.name}`} onClick={() => navigate(`${serversPath(projectId, s.id)}/edit`)} />
      ) : (
        <span className="ib-gap" aria-hidden="true" />
      )}
    </>
  )
}
