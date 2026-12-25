// The one way the page talks to mangest. Every call goes through request(),
// so every failure reaches the person as one plain message: the API's own
// `message` when it sent one (docs/api.md, "Errors"), or a sentence written
// here when mangest could not be reached or answered something unreadable.

/** A failed call. `message` is fit to show as it is. */
export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly details: Record<string, unknown>

  constructor(status: number, code: string, message: string, details: Record<string, unknown> = {}) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.details = details
  }
}

/** Codes the client gives a failure that has no API error body. */
export const unreachable = 'unreachable'
export const unreadable = 'unreadable_answer'

const unreachableMessage = 'mangest did not answer. Check that it is still running, then try again.'
const unreadableMessage = 'mangest answered in a way this page cannot read. Reload the page; if it happens again, restart mangest.'

export type Fetcher = (input: string, init: RequestInit) => Promise<Response>

export type RequestOptions = {
  /** Sent as JSON. */
  body?: unknown
  signal?: AbortSignal
}

export type Client = {
  request<T>(method: string, path: string, options?: RequestOptions): Promise<T>
  get<T>(path: string, options?: RequestOptions): Promise<T>
  /** text GETs a plain-text answer, such as a run's output, as it is. */
  text(path: string, options?: RequestOptions): Promise<string>
}

/**
 * createClient makes a client over fetcher. The page uses `api`, made over
 * the browser's fetch; tests pass their own fetcher.
 */
export function createClient(fetcher: Fetcher): Client {
  async function request<T>(method: string, path: string, options: RequestOptions = {}, raw = false): Promise<T> {
    // A path, never a URL: the page asks mangest, which served it, and no
    // other host.
    if (!path.startsWith('/api/')) {
      throw new Error(`API paths start with /api/, not ${JSON.stringify(path)}`)
    }
    const headers: Record<string, string> = {
      Accept: raw ? 'text/plain' : 'application/json',
      'X-Mangest-Request': '1',
    }
    const init: RequestInit = { method, headers, signal: options.signal, credentials: 'same-origin' }
    if (options.body !== undefined) {
      headers['Content-Type'] = 'application/json'
      init.body = JSON.stringify(options.body)
    }

    let res: Response
    try {
      res = await fetcher(path, init)
    } catch (err) {
      // A cancelled call is the caller's own doing, not a failure to show.
      if (isAbort(err)) throw err
      throw new ApiError(0, unreachable, unreachableMessage)
    }

    let text: string
    try {
      text = await res.text()
    } catch (err) {
      if (isAbort(err)) throw err
      throw new ApiError(res.status, unreachable, unreachableMessage)
    }

    if (res.ok) {
      if (raw) return text as T
      if (text === '') return undefined as T
      try {
        return JSON.parse(text) as T
      } catch {
        throw new ApiError(res.status, unreadable, unreadableMessage)
      }
    }
    throw errorFrom(res.status, text)
  }

  return {
    request,
    get: <T>(path: string, options?: RequestOptions) => request<T>('GET', path, options),
    text: (path: string, options?: RequestOptions) => request<string>('GET', path, options, true),
  }
}

/** errorFrom reads the API's error body, {"error": {code, message, details}}. */
function errorFrom(status: number, text: string): ApiError {
  let body: unknown
  try {
    body = JSON.parse(text)
  } catch {
    return new ApiError(status, unreadable, unreadableMessage)
  }
  const e = isObject(body) ? body.error : undefined
  if (!isObject(e) || typeof e.message !== 'string' || e.message.trim() === '') {
    return new ApiError(status, unreadable, unreadableMessage)
  }
  const code = typeof e.code === 'string' && e.code !== '' ? e.code : unreadable
  const details = isObject(e.details) ? e.details : {}
  return new ApiError(status, code, e.message, details)
}

function isObject(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v)
}

function isAbort(err: unknown): boolean {
  return err instanceof DOMException && err.name === 'AbortError'
}

/**
 * asApiError turns anything a call threw into an ApiError to show. A fault
 * in the page itself has no message fit for the person, so it gets one.
 */
export function asApiError(err: unknown): ApiError {
  if (err instanceof ApiError) return err
  return new ApiError(0, 'page_error', 'Something went wrong in this page. Reload it to try again.')
}

/** The client the page uses. */
export const api = createClient((input, init) => fetch(input, init))
