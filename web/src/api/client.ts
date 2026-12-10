import type {
  DeleteSessionData,
  Envelope,
  MessageItem,
  MessageListData,
  QuotaExceeded,
  SessionItem,
  SessionListData,
  Usage,
  Cost,
} from './types'

const SESSION_PAGE_LIMIT = 20
const MESSAGE_PAGE_LIMIT = 200
const MESSAGE_MAX_PAGES = 5

// ApiError is one business failure: HTTP is always 200, so `code` comes from
// the envelope. `retryAfter` is the seconds from a rate-limited response.
export class ApiError extends Error {
  readonly code: number
  readonly traceId: string
  readonly retryAfter?: number
  readonly quota?: QuotaExceeded

  constructor(
    message: string,
    options: { code: number; traceId?: string; retryAfter?: number; quota?: QuotaExceeded },
  ) {
    super(message)
    this.name = 'ApiError'
    this.code = options.code
    this.traceId = options.traceId ?? ''
    this.retryAfter = options.retryAfter
    this.quota = options.quota
  }
}

let tokenProvider: () => string | null = () => null

// setTokenProvider wires the bearer token source. App installs one backed by
// localStorage; tests can pass a stub.
export function setTokenProvider(provider: () => string | null): void {
  tokenProvider = provider
}

export function authHeaders(): Headers {
  const headers = new Headers()
  const token = tokenProvider()
  if (token) headers.set('Authorization', `Bearer ${token}`)
  return headers
}

function parseRetryAfter(value: string | null): number | undefined {
  if (!value) return undefined
  const seconds = Number.parseInt(value, 10)
  return Number.isFinite(seconds) && seconds >= 0 ? seconds : undefined
}

async function parseEnvelope<T>(response: Response): Promise<Envelope<T>> {
  const text = await response.text()
  try {
    return JSON.parse(text) as Envelope<T>
  } catch {
    throw new ApiError(`响应不是合法 JSON（HTTP ${response.status}）`, { code: response.status })
  }
}

// request performs one envelope-style call and unwraps data.
export async function request<T>(path: string, init: RequestInit = {}): Promise<T> {
  const headers = authHeaders()
  new Headers(init.headers).forEach((value, key) => headers.set(key, value))
  const response = await fetch(path, { ...init, headers })
  const payload = await parseEnvelope<T>(response)
  if (payload.code !== 0) {
    throw new ApiError(payload.message || `请求失败（code=${payload.code}）`, {
      code: payload.code,
      traceId: payload.trace_id,
      retryAfter: parseRetryAfter(response.headers.get('Retry-After')),
    })
  }
  return payload.data as T
}

export function listSessions(offset = 0): Promise<SessionListData> {
  return request<SessionListData>(`/api/sessions?limit=${SESSION_PAGE_LIMIT}&offset=${offset}`)
}

export function deleteSession(id: string): Promise<DeleteSessionData> {
  return request<DeleteSessionData>(`/api/sessions/${encodeURIComponent(id)}`, { method: 'DELETE' })
}

export interface MessageHistory {
  items: MessageItem[]
  truncated: boolean
}

// loadMessages pages through the persisted history until has_more is false.
// The API is created_at ASC with limit<=200 and offset counts from the oldest
// message, so paging forward keeps the EARLIEST 1000 messages of a huge
// session and drops the newest ones; the cap keeps the UI responsive.
export async function loadMessages(sessionId: string): Promise<MessageHistory> {
  const items: MessageItem[] = []
  let offset = 0

  for (let page = 0; page < MESSAGE_MAX_PAGES; page += 1) {
    const data = await request<MessageListData>(
      `/api/sessions/${encodeURIComponent(sessionId)}/messages?limit=${MESSAGE_PAGE_LIMIT}&offset=${offset}`,
    )
    items.push(...data.items)
    if (!data.has_more) return { items, truncated: false }
    offset = data.next_offset
  }
  // The page cap ran out while the server still reported more history.
  return { items, truncated: true }
}

export type { SessionItem, MessageItem, Usage, Cost }