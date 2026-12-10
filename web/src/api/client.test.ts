import { beforeEach, describe, expect, it } from 'vitest'
import { ApiError, listSessions, loadMessages, request, setTokenProvider } from './client'
import { envelope, errorEnvelope, installFetch, jsonResponse } from '../test/fixtures'

beforeEach(() => {
  setTokenProvider(() => null)
})

describe('request', () => {
  it('unwraps data and attaches the bearer token', async () => {
    setTokenProvider(() => 'jwt-abc')
    const { calls } = installFetch([
      { match: (url) => url.startsWith('/api/sessions'), respond: () => jsonResponse(envelope({ items: [] })) },
    ])

    await expect(listSessions()).resolves.toEqual({ items: [] })
    expect(new Headers(calls[0].init?.headers).get('Authorization')).toBe('Bearer jwt-abc')
    expect(calls[0].url).toBe('/api/sessions?limit=20&offset=0')
  })

  it('sends no Authorization header without a token', async () => {
    const { calls } = installFetch([{ match: () => true, respond: () => jsonResponse(envelope({ items: [] })) }])
    await listSessions()
    expect(new Headers(calls[0].init?.headers).get('Authorization')).toBeNull()
  })

  it('turns a non-zero code into an ApiError with the trace id', async () => {
    installFetch([{ match: () => true, respond: () => jsonResponse(errorEnvelope(403, 'session does not belong to user')) }])

    await expect(request('/api/sessions/x')).rejects.toMatchObject({
      name: 'ApiError',
      code: 403,
      traceId: 'trace-error',
      message: 'session does not belong to user',
    })
  })

  it('keeps the code and Retry-After so the UI can classify 401 and 429', async () => {
    installFetch([
      { match: (url) => url.includes('401'), respond: () => jsonResponse(errorEnvelope(401, 'authentication required')) },
      {
        match: (url) => url.includes('429'),
        respond: () => jsonResponse(errorEnvelope(429, 'rate limit exceeded'), { 'Retry-After': '3' }),
      },
    ])

    const unauthorized = (await request('/api/401').catch((error: unknown) => error)) as ApiError
    expect(unauthorized.code).toBe(401)

    const limited = (await request('/api/429').catch((error: unknown) => error)) as ApiError
    expect(limited.code).toBe(429)
    expect(limited.retryAfter).toBe(3)
    expect(limited.quota).toBeUndefined()
  })

  it('reports a non-JSON body instead of throwing a SyntaxError', async () => {
    installFetch([
      { match: () => true, respond: () => new Response('<html>gateway</html>', { status: 502 }) },
    ])
    await expect(request('/api/sessions')).rejects.toThrow(/响应不是合法 JSON（HTTP 502）/)
  })
})

describe('loadMessages', () => {
  it('pages until has_more is false and reports truncation', async () => {
    const pages = [
      { items: [{ id: 'm1' }], has_more: true, next_offset: 200 },
      { items: [{ id: 'm2' }], has_more: false, next_offset: 400 },
    ]
    let index = 0
    const { calls } = installFetch([
      {
        match: (url) => url.includes('/messages'),
        respond: () => jsonResponse(envelope(pages[index++])),
      },
    ])

    const history = await loadMessages('s1')
    expect(history.items.map((item) => item.id)).toEqual(['m1', 'm2'])
    expect(history.truncated).toBe(false)
    expect(calls.map((call) => call.url)).toEqual([
      '/api/sessions/s1/messages?limit=200&offset=0',
      '/api/sessions/s1/messages?limit=200&offset=200',
    ])
  })

  it('stops after five pages and flags the truncation', async () => {
    let offset = 0
    installFetch([
      {
        match: (url) => url.includes('/messages'),
        respond: () => {
          const page = { items: [{ id: `m${offset}` }], has_more: true, next_offset: offset + 200 }
          offset += 200
          return jsonResponse(envelope(page))
        },
      },
    ])

    const history = await loadMessages('s1')
    expect(history.items).toHaveLength(5)
    expect(history.truncated).toBe(true)
  })
})