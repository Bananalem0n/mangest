import { Link, useLocation, useNavigate } from 'react-router'
import type { InventorySource, Server } from '../api/types.ts'
import { IconButton } from './parts.tsx'
import { sourcePath } from './panel-words.ts'
import { ago, plural, serversPath, type Can } from './words.ts'

/** SourcesCard lists the files that decide this project's servers. Their settings open in a dialog. */
export function SourcesCard({
  projectId,
  serverId,
  servers,
  sources,
  repoName,
  can,
}: {
  projectId: number
  serverId: number | null
  servers: Server[]
  sources: InventorySource[]
  repoName: (id: number) => string
  can: Can
}) {
  const navigate = useNavigate()
  const location = useLocation()
  return (
    <section className="card" aria-labelledby="src-h">
      <div className="card-head">
        <h2 id="src-h">Inventory files followed</h2>
        {can.admin && (
          <IconButton
            icon="plus"
            label="Follow another inventory file"
            onClick={() => navigate(`${serversPath(projectId)}/new/import`)}
          />
        )}
      </div>
      {sources.length > 0 ? (
        <>
          <ul className="mini src">
            {sources.map((f) => {
              const n = servers.filter((s) => s.inventory_source_id === f.id && s.in_inventory).length
              return (
                <li key={f.id}>
                  <span className="strong mono">{f.path}</span>
                  <span className="muted">{plural(n, 'server')}</span>
                  <span className="muted small">
                    {repoName(f.repository_id)}, {f.environment.name}, read {ago(f.read_at)}
                    {f.status === 'unreadable' && (
                      <span className="state negative">
                        {' '}
                        <i className="dot" />
                        Could not be read: {f.error}
                      </span>
                    )}
                  </span>
                  <span className="muted small">
                    User: <span className="mono">{f.ssh_user || 'from file'}</span> · Key: <span className="mono">{f.ssh_key_path || 'from repository'}</span> ·{' '}
                    {f.uses_sudo ? 'Uses sudo' : 'No sudo'}
                  </span>
                  {can.admin && (
                    <IconButton
                      icon="edit"
                      label={`Settings of ${f.path}`}
                      onClick={() => navigate({ pathname: sourcePath(projectId, serverId, f.id), search: location.search }, { state: { dialog: true } })}
                    />
                  )}
                </li>
              )
            })}
          </ul>
          <p className="help" style={{ marginTop: 10 }}>
            After every sync mangest reads these again and adds, updates or retires servers to match.
          </p>
        </>
      ) : (
        <p className="muted small">
          None. Every server here was added by hand.{' '}
          {can.admin && (
            <Link className="ulink" to={`${serversPath(projectId)}/new/import`}>
              Follow a file
            </Link>
          )}
        </p>
      )}
    </section>
  )
}
