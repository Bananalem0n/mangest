// The tags of one thing, as chips, and for an admin a small editor that
// sends the whole new list.

import { useState } from 'react'
import { asApiError } from '../api/client.ts'
import type { Tag } from '../api/types.ts'
import { parseTags, tagWord, tagsWords } from './words.ts'

export function TagChips({ tags }: { tags: Tag[] }) {
  if (tags.length === 0) return null
  return (
    <span className="tags">
      {tags.map((t) => (
        <span key={t.key} className="tag" title={`Tag ${tagWord(t)}`}>
          {tagWord(t)}
        </span>
      ))}
    </span>
  )
}

export function TagsBlock({
  tags,
  canEdit,
  onSave,
  editing,
  onEditing,
}: {
  tags: Tag[]
  canEdit: boolean
  /** Sends the list; resolves with the list the API kept. */
  onSave: (tags: Tag[]) => Promise<Tag[]>
  /** Given, a panel's tag icon opens the editor and the block shows no button of its own. */
  editing?: boolean
  onEditing?: (open: boolean) => void
}) {
  const [own, setOwn] = useState(false)
  const controlled = editing !== undefined
  const open = controlled ? editing : own
  const setOpen = (v: boolean) => (controlled ? onEditing?.(v) : setOwn(v))
  const [text, setText] = useState(() => tagsWords(tags))
  const [error, setError] = useState('')
  const [busy, setBusy] = useState(false)

  const start = () => {
    setText(tagsWords(tags))
    setError('')
    setOpen(true)
  }
  const save = async () => {
    const parsed = parseTags(text)
    if ('error' in parsed) {
      setError(parsed.error)
      return
    }
    setBusy(true)
    setError('')
    try {
      await onSave(parsed.tags)
      setOpen(false)
    } catch (err) {
      setError(asApiError(err).message)
    } finally {
      setBusy(false)
    }
  }

  return (
    <div className="tags-block">
      {tags.length ? <TagChips tags={tags} /> : <span className="faint small">No tags</span>}
      {canEdit && !open && !controlled && (
        <button className="btn quiet small" type="button" onClick={start}>
          Edit tags
        </button>
      )}
      {open && (
        <form
          className="tagform"
          noValidate
          onSubmit={(e) => {
            e.preventDefault()
            void save()
          }}
        >
          <label className="vh" htmlFor="tag-in">
            Tags
          </label>
          <input
            id="tag-in"
            type="text"
            value={text}
            placeholder="team: web, risk: high"
            autoComplete="off"
            aria-describedby="tag-in-h tag-in-e"
            aria-invalid={error ? true : undefined}
            onChange={(e) => setText(e.target.value)}
            autoFocus
          />
          <div className="tag-btns">
            <button className="btn quiet small" type="button" onClick={() => setOpen(false)} disabled={busy}>
              Cancel
            </button>
            <button className="btn small primary" type="submit" disabled={busy}>
              {busy ? 'Saving…' : 'Save'}
            </button>
          </div>
          <small id="tag-in-h" className="help">
            key: value, separated by commas. Kept in mangest; never written to a repository.
          </small>
          <span className="error-text" id="tag-in-e" role="alert">
            {error}
          </span>
        </form>
      )}
    </div>
  )
}
