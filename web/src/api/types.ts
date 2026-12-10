// Wire types mirroring internal/dto. The service answers HTTP 200 for every
// business result, so the envelope's code is the only status that matters.

export interface Envelope<T> {
  code: number
  message: string
  data: T | null
  trace_id: string
}

export interface Usage {
  prompt_tokens: number
  cached_tokens: number
  completion_tokens: number
  total_tokens: number
}

export interface Cost {
  amount_micros: number
  currency: string
  unpriced: boolean
}

export interface QuotaDimension {
  limit: number
  observed: number
}

export interface QuotaExceeded {
  scope: string
  period: string
  token?: QuotaDimension
  cost?: QuotaDimension
  reset_at?: string
}

export interface SessionItem {
  id: string
  title: string
  project_path: string
  created_at: string
  updated_at: string
}

export interface SessionListData {
  items: SessionItem[]
  has_more: boolean
  next_offset: number
}

export type MessageRole = 'user' | 'assistant'

// ReplayEvent is one entry of a persisted message's render_events timeline:
// `ready` and `session` first, `done` last, progress/observe/tool events in
// the middle. The renderer skips the three framing entries.
export interface ReplayEvent {
  type: string
  agent_name?: string
  message?: string
  status?: string
  stage?: string
  session_id?: string
  title?: string
  message_id?: string
  call_id?: string
  name?: string
  arguments?: string
  result?: string
  error?: string
  duration_ms?: number
  truncated?: boolean
  code?: number
  approval_id?: string
  checkpoint_id?: string
  interrupt_id?: string
  tool_name?: string
  reason?: string
}

export interface MessageItem {
  id: string
  role: MessageRole
  content: string
  render_events: ReplayEvent[] | null
  created_at: string
  usage?: Usage
  cost?: Cost
}

export interface MessageListData {
  items: MessageItem[]
  has_more: boolean
  next_offset: number
}

export type StreamEventType =
  | 'ready'
  | 'session'
  | 'progress'
  | 'observe'
  | 'tool_call'
  | 'tool_result'
  | 'interrupt'
  | 'delta'
  | 'done'
  | 'error'

// StreamEvent is one SSE payload. usage/cost only ride on done and interrupt;
// quota only on an error whose code is 429.
export interface StreamEvent {
  type: StreamEventType | string
  agent_name?: string
  status?: string
  stage?: string
  session_id?: string
  title?: string
  content?: string
  message_id?: string
  call_id?: string
  name?: string
  arguments?: string
  result?: string
  error?: string
  duration_ms?: number
  truncated?: boolean
  code?: number
  message?: string
  approval_id?: string
  checkpoint_id?: string
  interrupt_id?: string
  tool_name?: string
  reason?: string
  usage?: Usage
  cost?: Cost
  quota?: QuotaExceeded
}

export interface ChatRequest {
  content: string
  session_id?: string
}

export type ApprovalDecision = 'approve' | 'reject'

export interface ResumeRequest {
  session_id: string
  approval_id: string
  decision: ApprovalDecision
  comment?: string
}

export interface DeleteSessionData {
  id: string
  deleted: boolean
}