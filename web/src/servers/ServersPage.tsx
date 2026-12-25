// The Servers page: a table of the project's
// servers with tabs by status, the selected server's panel on the right, and
// the inventory files the project follows. An empty project gets the
// first-time guide instead of an empty table.

import { useCallback, useEffect, useMemo, useState } from 'react'
import { Link, useLocation, useNavigate } from 'react-router'
import { asApiError } from '../api/client.ts'
import { projectCalls } from '../api/project-calls.ts'
import type { InventorySource, Server, Tag, TrustHostKeyResult } from '../api/types.ts'
import { useClient } from '../app/client-context.ts'
import { useFrameData } from '../app/frame-data.ts'
import { useFolded } from '../app/fold.ts'
import { ActionIcon } from '../app/icons.tsx'
import { matchTagFilter, replaceTagEntries } from '../app/tag-filter.ts'
import { tagWord, tagsByID } from '../tasks/words.ts'
import { HostKeyDialog } from './HostKey.tsx'
import { hostKeyPath, keyOf, keyStateOf, waitingForKey, waitingNotice } from './hostkey-words.ts'
import { Confirm, Problem, Toast } from './parts.tsx'
import { ServerPanel, SourceDialog } from './ServerPanel.tsx'
import { canOf, noFilters, rowsOf, serversPath, type Filters, type Flash } from './words.ts'
import { useServersData } from './useServersData.ts'
import { SourcesCard } from './SourcesCard.tsx'
import { Guide } from './ServerGuide.tsx'
import { ServersTable } from './ServersTable.tsx'

/** What the history entry of an open host-key dialog carries: whether the page opened it, and whether it goes through every waiting server. */
type DialogState = { dialog?: boolean; turn?: boolean } | null

export function ServersPage({
  projectId,
  serverId,
  dialog = null,
  sourceId = null,
}: {
  projectId: number
  serverId: number | null
  dialog?: 'host-key' | 'file' | null
  sourceId?: number | null
}) {
  const client = useClient()
  const me = useFrameData().me.user.display_name
  const calls = useMemo(() => projectCalls(client, projectId), [client, projectId])
  const location = useLocation()
  const navigate = useNavigate()
  const tagFilter = useMemo(() => new URLSearchParams(location.search).get('tag') ?? '', [location.search])
  const { data, setData, loadError, retry } = useServersData(calls, tagFilter)
  const [toast, setToast] = useState((location.state as Flash | null)?.toast ?? '')
  useEffect(() => {
    // The flash is said once: a reload or Back must not say it again.
    if ((location.state as Flash | null)?.toast)
      navigate({ pathname: location.pathname, search: location.search }, { replace: true, state: null })
  }, [location, navigate])
  const [problem, setProblem] = useState('')
  const [filters, setFilters] = useState<Filters>(noFilters)
  const [testing, setTesting] = useState<ReadonlySet<number>>(new Set())
  const [reading, setReading] = useState<ReadonlySet<number>>(new Set())
  const [removing, setRemoving] = useState<Server | null>(null)
  const [busy, setBusy] = useState(false)
  // A keep is not on the server object, so the page remembers the one made here.
  const [kept, setKept] = useState<ReadonlyMap<number, string>>(new Map())
  const fold = useFolded(`mangest.folded.servers.${projectId}`)
  const clearToast = useCallback(() => setToast(''), [])
  const setTagFilter = (val: string) => {
    const next = new URLSearchParams(location.search)
    if (val) next.set('tag', val)
    else next.delete('tag')
    const qs = next.toString()
    navigate({ pathname: location.pathname, search: qs ? `?${qs}` : '' }, { replace: true })
  }

  if (!data) {
    return (
      <>
        <div className="title-row">
          <h1>Servers</h1>
        </div>
        {loadError ? (
          <div className="failure">
            <Problem message={loadError} />
            <button className="btn" type="button" onClick={retry}>
              Try again
            </button>
          </div>
        ) : (
          <p className="muted" role="status">
            Loading the servers…
          </p>
        )}
      </>
    )
  }

  const { project, servers, sources, repos, environments, tagEntries } = data
  const can = canOf(project.role)
  const tagsMap = tagsByID(tagEntries)
  const tagsOf = (s: Server) => tagsMap.get(s.id) ?? []

  if (!tagFilter && servers.length === 0 && sources.length === 0) {
    return (
      <>
        <Guide project={project} calls={calls} can={can} />
        {toast && <Toast message={toast} onDone={clearToast} />}
      </>
    )
  }

  const tagMatched = tagFilter ? servers.filter((s) => matchTagFilter(tagsOf(s), tagFilter)) : servers
  const rows = rowsOf(tagMatched, filters)
  const picked = servers.find((s) => s.id === serverId) ?? null
  const shown = picked ?? rows[0] ?? null
  const sourceOf = (s: Server) => sources.find((f) => f.id === s.inventory_source_id) ?? null
  const repoName = (id: number) => repos.find((r) => r.id === id)?.name ?? `repository ${id}`
  const waiting = waitingForKey(servers)
  const dlgState = location.state as DialogState
  const keyDialogFor = dialog === 'host-key' && picked && picked.connection === 'ssh' && can.admin ? picked : null
  const closeKeyDialog = () => {
    if (dlgState?.dialog) navigate(-1)
    else navigate({ pathname: serversPath(project.id, picked?.id), search: location.search }, { replace: true })
  }
  const keyDecided = (s: Server, res: TrustHostKeyResult) => {
    if (!res.host_key_trusted) {
      setKept((m) => new Map(m).set(s.id, new Date().toISOString()))
      setToast(`You kept the old key. Runs on ${s.name} stay stopped.`)
      closeKeyDialog()
      return
    }
    const wasChanged = keyStateOf(s) === 'changed'
    const after: Server = {
      ...s,
      host_key_state: 'confirmed',
      host_key_trusted: true,
      host_key_fingerprint: res.fingerprint,
      host_key_type: res.key_type,
      host_key_confirmed_at: new Date().toISOString(),
      host_key_confirmed_by: me,
      host_key_changed_fingerprint: '',
      host_key_changed_type: '',
      host_key_changed_at: null,
    }
    setData((d) => d && { ...d, servers: d.servers.map((x) => (x.id === s.id ? after : x)) })
    setKept((m) => {
      const n = new Map(m)
      n.delete(s.id)
      return n
    })
    const next = dlgState?.turn ? waiting.find((x) => x.id !== s.id) : undefined
    if (next) {
      navigate({ pathname: hostKeyPath(project.id, next.id), search: location.search }, { replace: true, state: dlgState })
      return
    }
    setToast(wasChanged ? `The new key of ${s.name} is confirmed. Runs can start on it again.` : `The host key of ${s.name} is confirmed. Test it to see that it is ready.`)
    closeKeyDialog()
  }
  const fileDialogFor = dialog === 'file' && can.admin ? (sources.find((x) => x.id === sourceId) ?? null) : null
  const closeFileDialog = () => {
    if (dlgState?.dialog) navigate(-1)
    else navigate({ pathname: serversPath(project.id, picked?.id), search: location.search }, { replace: true })
  }
  const saveTags = async (s: Server, list: Tag[]) => {
    const kept = await calls.setServerTags(s.id, list)
    setData((d) => d && { ...d, tagEntries: replaceTagEntries(d.tagEntries, 'server', s.id, kept) })
    setToast(kept.length ? `Tags of ${s.name}: ${kept.map(tagWord).join(', ')}.` : `${s.name} has no tags now.`)
    return kept
  }
  const saveSource = (updated: InventorySource, refreshedServers: Server[]) => {
    setData((d) =>
      d
        ? {
            ...d,
            sources: d.sources.map((x) => (x.id === updated.id ? updated : x)),
            servers: refreshedServers,
          }
        : d,
    )
    setToast(`Saved settings for ${updated.path}.`)
    if (fileDialogFor) closeFileDialog()
  }

  const test = async (s: Server) => {
    setProblem('')
    setTesting((t) => new Set(t).add(s.id))
    try {
      const after = await calls.testServer(s.id)
      setData((d) => d && { ...d, servers: d.servers.map((x) => (x.id === after.id ? after : x)) })
      setToast(
        after.status === 'ready'
          ? `${after.name} is ready.`
          : `${after.name}: ${after.status_reason || statusLine(after)}`,
      )
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setTesting((t) => {
        const n = new Set(t)
        n.delete(s.id)
        return n
      })
    }
  }

  const readFacts = async (s: Server) => {
    setProblem('')
    setReading((r) => new Set(r).add(s.id))
    try {
      const after = await calls.collectFacts(s.id)
      setData((d) => d && { ...d, servers: d.servers.map((x) => (x.id === after.id ? after : x)) })
      setToast(`Read the system facts of ${after.name}.`)
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setReading((r) => {
        const n = new Set(r)
        n.delete(s.id)
        return n
      })
    }
  }

  const remove = async () => {
    if (!removing) return
    setBusy(true)
    setProblem('')
    try {
      await calls.removeServer(removing.id)
      setData((d) => d && { ...d, servers: d.servers.filter((x) => x.id !== removing.id) })
      setToast(`Removed ${removing.name}. Past runs keep their results.`)
      navigate(serversPath(project.id), { replace: true })
    } catch (err) {
      setProblem(asApiError(err).message)
    } finally {
      setBusy(false)
      setRemoving(null)
    }
  }

  return (
    <>
      <div className="title-row">
        <div>
          <h1>
            Servers <span className="count">({servers.length})</span>
          </h1>
        </div>
        {can.admin && (
          <div className="side">
            <Link className="btn primary" to={`${serversPath(project.id)}/new/import`}>
              <ActionIcon name="plus" />
              Add servers
            </Link>
          </div>
        )}
      </div>
      <Problem message={problem} />
      {waiting.length > 0 && (
        <div className={waiting.some((x) => keyStateOf(x) === 'changed') ? 'notice bad list-notice hk-notice' : 'notice list-notice hk-notice'}>
          <p>
            <b>{waitingNotice(waiting).lead}</b> {waitingNotice(waiting).rest}
            {!can.admin && ' A project admin settles each on this page.'}
          </p>
          {can.admin && (
            <button
              className="btn small"
              type="button"
              onClick={() => navigate({ pathname: hostKeyPath(project.id, waiting[0].id), search: location.search }, { state: { dialog: true, turn: true } })}
            >
              <ActionIcon name="key" />
              Review host keys
            </button>
          )}
        </div>
      )}
      <div className="with-panel">
        <ServersTable
          data={data}
          tagMatched={tagMatched}
          rows={rows}
          shown={shown}
          filters={filters}
          setFilters={setFilters}
          tagFilter={tagFilter}
          setTagFilter={setTagFilter}
          fold={fold}
          repoName={repoName}
          sourceOf={sourceOf}
          tagsOf={tagsOf}
          testing={testing}
          test={test}
        />
        <aside className={picked ? 'rail' : 'rail auto'} aria-label="The selected row">
          {shown && (
            <ServerPanel
              key={shown.id}
              server={shown}
              source={sourceOf(shown)}
              credentials={data.credentials}
              kept={kept.get(shown.id) ?? null}
              tags={tagsOf(shown)}
              onSaveTags={(l) => saveTags(shown, l)}
              repoName={repoName}
              can={can}
              calls={calls}
              testing={testing.has(shown.id)}
              onTest={() => void test(shown)}
              reading={reading.has(shown.id)}
              onReadFacts={() => void readFacts(shown)}
              onRemove={() => setRemoving(shown)}
              projectId={project.id}
            />
          )}
          <SourcesCard projectId={project.id} serverId={shown?.id ?? null} servers={servers} sources={sources} repoName={repoName} can={can} />
        </aside>
      </div>
      {removing && (
        <Confirm
          title={`Remove ${removing.name}?`}
          action="Remove"
          icon="trash"
          busy={busy}
          onCancel={() => setRemoving(null)}
          onConfirm={() => void remove()}
        >
          <p>
            It won't be offered for runs. Past runs are kept, and nothing on the server changes.
          </p>
        </Confirm>
      )}
      {keyDialogFor && (
        <HostKeyDialog
          key={keyDialogFor.id}
          name={keyDialogFor.name}
          host={keyDialogFor.address}
          port={keyDialogFor.ssh_port}
          known={keyOf(keyDialogFor)}
          kind="server"
          step={dlgState?.turn && waiting.length > 1 ? `${waiting.length} servers are waiting.` : undefined}
          probe={async (signal) => {
            const p = await calls.probeHostKey(keyDialogFor.id, { signal })
            // A scan that sees a different key records the change: show it behind the dialog too.
            if (p.confirmed_fingerprint && !p.keys.some((k) => k.same_as_confirmed || k.fingerprint === p.confirmed_fingerprint) && keyStateOf(keyDialogFor) !== 'changed') {
              const fresh = await calls.servers({ signal }).catch(() => null)
              if (fresh) setData((d) => d && { ...d, servers: fresh })
            }
            return p
          }}
          confirm={(f) => calls.trustHostKey(keyDialogFor.id, f)}
          onClose={closeKeyDialog}
          onDone={(res) => keyDecided(keyDialogFor, res)}
        />
      )}
      {fileDialogFor && (
        <SourceDialog
          key={fileDialogFor.id}
          source={fileDialogFor}
          environments={environments}
          credentials={data.credentials}
          projectId={project.id}
          admin={can.admin}
          calls={calls}
          onClose={closeFileDialog}
          onSaved={saveSource}
        />
      )}
      {toast && <Toast message={toast} onDone={clearToast} />}
    </>
  )
}

function statusLine(s: Server): string {
  return s.status === 'not_tested' ? 'not tested yet.' : 'the test failed.'
}
