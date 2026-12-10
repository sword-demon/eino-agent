import { ApiError, authHeaders } from './client'
import type { Envelope, StreamEvent } from './types'

// openChatStream sends one chat/resume request and consumes its SSE response.
// The transport is fetch + ReadableStream, not EventSource: EventSource cannot
// set Authorization, and a rejected request (401, rate limit) comes back as a
// plain JSON envelope before any stream exists — hence the Content-Type check.
export async function openChatStream(
  path: string,
  body: unknown,
  onEvent: (event: StreamEvent) => void,
  signal?: AbortSignal,
): Promise<void> {
  const headers = authHeaders()
  headers.set('Content-Type', 'application/json')
  headers.set('Accept', 'text/event-stream')

  const response = await fetch(path, {
    method: 'POST',
    headers,
    body: JSON.stringify(body),
    signal,
  })

  const contentType = response.headers.get('Content-Type') ?? ''
  if (!contentType.includes('text/event-stream')) {
    const payload = await parseJSON<unknown>(response)
    const envelope = payload as Envelope<unknown>
    throw new ApiError(envelope.message || `请求失败（code=${envelope.code}）`, {
      code: envelope.code,
      traceId: envelope.trace_id,
      retryAfter: retryAfterSeconds(response.headers.get('Retry-After')),
    })
  }
  if (!response.body) {
    throw new ApiError('当前浏览器不支持流式响应', { code: 0 })
  }
  await readSSEStream(response.body, onEvent)
}

async function parseJSON<T>(response: Response): Promise<T> {
  const text = await response.text()
  try {
    return JSON.parse(text) as T
  } catch {
    throw new ApiError(`响应不是合法 JSON（HTTP ${response.status}）`, { code: response.status })
  }
}

function retryAfterSeconds(value: string | null): number | undefined {
  if (!value) return undefined
  const seconds = Number.parseInt(value, 10)
  return Number.isFinite(seconds) && seconds >= 0 ? seconds : undefined
}

// readSSEStream parses `event:`/`data:` frames out of a byte stream. Frames are
// separated by a blank line and may be split across chunks or several may
// arrive at once, so a partial frame is buffered until the next read.
export async function readSSEStream(
  stream: ReadableStream<Uint8Array>,
  onEvent: (event: StreamEvent) => void,
): Promise<void> {
  const reader = stream.getReader()
  const decoder = new TextDecoder()
  let buffer = ''

  try {
    for (;;) {
      const { done, value } = await reader.read()
      if (done) break
      buffer += decoder.decode(value, { stream: true })
      buffer = drainFrames(buffer, onEvent)
    }
    buffer += decoder.decode()
    if (buffer.trim()) dispatchFrame(buffer, onEvent)
  } finally {
    reader.releaseLock()
  }
}

function drainFrames(buffer: string, onEvent: (event: StreamEvent) => void): string {
  for (;;) {
    const match = /\r?\n\r?\n/.exec(buffer)
    if (!match || match.index === undefined) return buffer
    const frame = buffer.slice(0, match.index)
    buffer = buffer.slice(match.index + match[0].length)
    dispatchFrame(frame, onEvent)
  }
}

function dispatchFrame(frame: string, onEvent: (event: StreamEvent) => void): void {
  const event = parseFrame(frame)
  if (!event) return
  // A heartbeat reuses `event: ready`; it only proves the stream is alive and
  // must not be mistaken for the start of a generation.
  if (event.type === 'ready' && event.status === 'heartbeat') return
  if (event.type === 'error') {
    throw new ApiError(event.message || event.error || '服务端返回了错误事件', {
      code: event.code ?? 500,
      quota: event.quota,
    })
  }
  onEvent(event)
}

function parseFrame(frame: string): StreamEvent | null {
  let eventName = ''
  const dataLines: string[] = []

  for (const line of frame.split(/\r?\n/)) {
    if (!line || line.startsWith(':')) continue
    const separator = line.indexOf(':')
    const field = separator === -1 ? line : line.slice(0, separator)
    const raw = separator === -1 ? '' : line.slice(separator + 1)
    const value = raw.startsWith(' ') ? raw.slice(1) : raw
    if (field === 'event') eventName = value
    else if (field === 'data') dataLines.push(value)
  }
  if (dataLines.length === 0) return null

  const data = dataLines.join('\n')
  let payload: StreamEvent
  try {
    payload = JSON.parse(data) as StreamEvent
  } catch {
    const preview = data.length > 80 ? `${data.slice(0, 80)}…` : data
    throw new ApiError(`无法解析事件数据：${preview}`, { code: 0 })
  }
  return { ...payload, type: payload.type || eventName }
}