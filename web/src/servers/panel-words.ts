// Words of the server panel that other parts of the page share.

import type { Server } from '../api/types.ts'
import type { Tone } from '../app/panel.tsx'
import { keyStateOf } from './hostkey-words.ts'
import { serversPath, statusToneOf, statusWord } from './words.ts'

export const sourcePath = (projectId: number, serverId: number | null, sourceId: number) =>
  serverId ? `${serversPath(projectId, serverId)}/file/${sourceId}` : `${serversPath(projectId)}/file/${sourceId}`

/** The words of the head: the status word and what it means for this person now. */
export function serverStatus(s: Server): { word: string; tone: Tone } {
  const k = keyStateOf(s)
  if (s.connection === 'ssh' && k === 'changed') return { word: 'Key changed', tone: 'negative' }
  if (s.connection === 'ssh' && k !== 'confirmed') return { word: 'Key not confirmed', tone: 'warning' }
  return { word: statusWord(s.status), tone: statusToneOf(s.status) }
}
