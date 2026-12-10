import { describe, expect, it } from 'vitest'
import { setTokenProvider } from './client'
import { openChatStream, readSSEStream } from './stream'
import { errorEnvelope, installFetch, jsonResponse, sseFrame, streamResponse } from '../test/fixtures'

function collect(chunks: string[]): Promise<Array<Record<string, unknown>>> {
  const events: Array<Record<string, unknown>> = []
  const response = streamResponse(chunks)
  return readSSEStream(response.body as ReadableStream<Uint8Array>, (event) => {
    events.push(event as unknown as Record<string, unknown>)
  }).then(() => events)
}

describe('readSSEStream', () => {
  it('parses several frames arriving in one chunk', async () => {
    const events = await collect([
      sseFrame({ type: 'session', session_id: 's1', title: '标题' }) +
        sseFrame({ type: 'delta', content: '你' }) +
        sseFrame({ type: 'done', session_id: 's1', message_id: 'm1' }),
    ])
    expect(events.map((event) => event.type)).toEqual(['session', 'delta', 'done'])
    expect(events[1].content).toBe('你')
  })

  it('reassembles a frame split across chunks', async () => {
    const frame = sseFrame({ type: 'delta', content: '半个帧' })
    const events = await collect([frame.slice(0, 12), frame.slice(12, 30), frame.slice(30)])
    expect(events).toHaveLength(1)
    expect(events[0].content).toBe('半个帧')
  })

  it('drops heartbeat ready frames but keeps the first ready', async () => {
    const events = await collect([
      sseFrame({ type: 'ready', status: 'connected', session_id: '' }),
      sseFrame({ type: 'ready', status: 'heartbeat', session_id: 's1' }),
      sseFrame({ type: 'delta', content: 'x' }),
    ])
    expect(events.map((event) => `${event.type}:${event.status ?? ''}`)).toEqual(['ready:connected', 'delta:'])
  })

  it('turns an error event into a rejected stream and carries the quota', async () => {
    await expect(
      collect([
        sseFrame({ type: 'delta', content: '部分' }),
        sseFrame({
          type: 'error',
          code: 429,
          message: 'quota exceeded',
          quota: { scope: 'user', period: 'daily', token: { limit: 10, observed: 20 } },
        }),
      ]),
    ).rejects.toMatchObject({
      name: 'ApiError',
      code: 429,
      quota: { scope: 'user', period: 'daily' },
    })
  })

  it('reports unparsable data with a readable message', async () => {
    const frame = 'event: delta\ndata: not-json\n\n'
    await expect(collect([frame])).rejects.toThrow(/无法解析事件数据/)
  })
})

describe('openChatStream', () => {
  it('reads a JSON envelope when the middleware rejected before the stream', async () => {
    installFetch([
      {
        match: () => true,
        respond: () => jsonResponse(errorEnvelope(401, 'authentication required'), { 'WWW-Authenticate': 'Bearer' }),
      },
    ])
    await expect(openChatStream('/api/chat/stream', { content: 'hi' }, () => {})).rejects.toMatchObject({
      code: 401,
      traceId: 'trace-error',
    })
  })

  it('keeps the Retry-After seconds of a rate-limit envelope', async () => {
    installFetch([
      {
        match: () => true,
        respond: () => jsonResponse(errorEnvelope(429, 'rate limit exceeded'), { 'Retry-After': '7' }),
      },
    ])
    await expect(openChatStream('/api/chat/stream', { content: 'hi' }, () => {})).rejects.toMatchObject({
      code: 429,
      retryAfter: 7,
    })
  })

  it('sends the bearer token and the request body', async () => {
    setTokenProvider(() => 'jwt-token')
    const { calls } = installFetch([
      { match: () => true, respond: () => streamResponse([sseFrame({ type: 'done', session_id: 's1' })]) },
    ])
    await openChatStream('/api/chat/stream', { content: 'hello' }, () => {})

    const headers = new Headers(calls[0].init?.headers)
    expect(headers.get('Authorization')).toBe('Bearer jwt-token')
    expect(JSON.parse(String(calls[0].init?.body))).toEqual({ content: 'hello' })
    setTokenProvider(() => null)
  })
})