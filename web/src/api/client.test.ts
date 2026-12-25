import { describe, expect, test } from 'bun:test'
import { ApiError, createClient, unreachable, unreadable, type Fetcher } from './client.ts'

type Seen = { input: string; init: RequestInit }

function answering(status: number, body: string, seen: Seen[] = []): Fetcher {
  return async (input, init) => {
    seen.push({ input, init })
    return new Response(body === '' ? null : body, { status, headers: { 'Content-Type': 'application/json' } })
  }
}

async function failure(p: Promise<unknown>): Promise<ApiError> {
  try {
    await p
  } catch (err) {
    expect(err).toBeInstanceOf(ApiError)
    return err as ApiError
  }
  throw new Error('the call succeeded, want a failure')
}

describe('a call that succeeds', () => {
  test('returns the JSON body', async () => {
    const seen: Seen[] = []
    const c = createClient(answering(200, '{"projects":[{"id":1}]}', seen))
    expect(await c.get('/api/projects')).toEqual({ projects: [{ id: 1 }] })
    expect(seen).toHaveLength(1)
    expect(seen[0].input).toBe('/api/projects')
    expect(seen[0].init.method).toBe('GET')
    expect((seen[0].init.headers as Record<string, string>).Accept).toBe('application/json')
    expect(seen[0].init.body).toBeUndefined()
  })

  test('sends a body as JSON', async () => {
    const seen: Seen[] = []
    const c = createClient(answering(201, '{"id":2}', seen))
    expect(await c.request('POST', '/api/projects', { body: { name: 'Field sites' } })).toEqual({ id: 2 })
    expect(seen[0].init.method).toBe('POST')
    expect(seen[0].init.body).toBe('{"name":"Field sites"}')
    expect((seen[0].init.headers as Record<string, string>)['Content-Type']).toBe('application/json')
  })

  test('returns nothing for an empty answer', async () => {
    const c = createClient(answering(204, ''))
    expect(await c.request('DELETE', '/api/projects/2/servers/1')).toBeUndefined()
  })
})

describe('a call that fails', () => {
  test("carries the API's message, code, status and details", async () => {
    const body = JSON.stringify({
      error: {
        code: 'server_busy',
        message: 'web-1 is in run 12. Wait for it to finish or cancel it.',
        details: { servers: [{ id: 1, name: 'web-1', run_id: 12 }] },
      },
    })
    const e = await failure(createClient(answering(409, body)).get('/api/projects/1/servers'))
    expect(e.message).toBe('web-1 is in run 12. Wait for it to finish or cancel it.')
    expect(e.code).toBe('server_busy')
    expect(e.status).toBe(409)
    expect(e.details).toEqual({ servers: [{ id: 1, name: 'web-1', run_id: 12 }] })
  })

  test('gives empty details when the API sent none', async () => {
    const body = '{"error":{"code":"project_not_found","message":"There is no such project."}}'
    const e = await failure(createClient(answering(404, body)).get('/api/projects/9'))
    expect(e.message).toBe('There is no such project.')
    expect(e.details).toEqual({})
  })

  for (const [name, status, body] of [
    ['a body that is not JSON', 502, '<html>Bad Gateway</html>'],
    ['an empty body', 500, ''],
    ['JSON without an error', 500, '{"status":"ok"}'],
    ['an error without a message', 422, '{"error":{"code":"validation_error","details":{}}}'],
    ['an error with an empty message', 422, '{"error":{"code":"validation_error","message":"  "}}'],
    ['an error that is a string', 400, '{"error":"bad"}'],
  ] as const) {
    test(`says so plainly for ${name}`, async () => {
      const e = await failure(createClient(answering(status, body)).get('/api/health'))
      expect(e.code).toBe(unreadable)
      expect(e.status).toBe(status)
      expect(e.message).toBe('mangest answered in a way this page cannot read. Reload the page; if it happens again, restart mangest.')
    })
  }

  test('says so plainly for a success that is not JSON', async () => {
    const e = await failure(createClient(answering(200, 'not json')).get('/api/health'))
    expect(e.code).toBe(unreadable)
  })

  test('says mangest did not answer when the network fails', async () => {
    const c = createClient(async () => {
      throw new TypeError('Failed to fetch')
    })
    const e = await failure(c.get('/api/me'))
    expect(e.code).toBe(unreachable)
    expect(e.status).toBe(0)
    expect(e.message).toBe('mangest did not answer. Check that it is still running, then try again.')
  })

  test('passes a cancelled call through as it is', async () => {
    const abort = new DOMException('The operation was aborted.', 'AbortError')
    const c = createClient(async () => {
      throw abort
    })
    let got: unknown
    try {
      await c.get('/api/me', { signal: AbortSignal.abort() })
    } catch (err) {
      got = err
    }
    expect(got).toBe(abort)
  })
})

describe('the paths it calls', () => {
  for (const path of ['https://example.test/api/me', '//example.test/api/me', 'api/me', '/apix', '/assets/x.js', '']) {
    test(`refuses ${JSON.stringify(path)}`, async () => {
      const seen: Seen[] = []
      const c = createClient(answering(200, '{}', seen))
      await expect(c.get(path)).rejects.toThrow('API paths start with /api/')
      expect(seen).toHaveLength(0)
    })
  }
})
