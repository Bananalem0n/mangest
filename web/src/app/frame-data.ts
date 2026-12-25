import { useOutletContext } from 'react-router'
import type { ApiError } from '../api/client.ts'
import type { AuthStatus, Me, Project, Role, User } from '../api/types.ts'

export type FrameState =
  | { status: 'loading' }
  | { status: 'unauthenticated'; auth: AuthStatus }
  | { status: 'failed'; error: ApiError }
  | { status: 'ready'; me: Me; projects: Project[]; auth?: AuthStatus }

/** What every page inside the frame gets from it. */
export type FrameData = {
  me: Me
  projects: Project[]
  auth?: AuthStatus
  onReload?: () => void
  current: ReturnType<typeof import('./useCurrentProject.ts').useCurrentProject>
}

export function useFrameData(): FrameData {
  return useOutletContext<FrameData>()
}

const roleWords: Record<Role, string> = { admin: 'Admin', operator: 'Operator', viewer: 'Viewer' }

export function roleWord(role: Role): string {
  return roleWords[role] ?? role
}

export function initials(user: User): string {
  const words = user.display_name.trim().split(/\s+/).filter(Boolean)
  const letters = words.length > 1 ? [words[0], words[words.length - 1]] : words.length === 1 ? [words[0]] : [user.email]
  return letters
    .map((w) => Array.from(w)[0] ?? '')
    .join('')
    .toUpperCase()
}
