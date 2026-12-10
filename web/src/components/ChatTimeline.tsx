import type { MessageItem, ReplayEvent, StreamEvent, Usage, Cost } from '../api/types'
import { clockTime } from '../lib/format'
import { Markdown } from './Markdown'

export interface LiveTurn {
  content: string
  status: string | null
  events: StreamEvent[]  // tool/progress events accumulated during streaming
}

interface Props {
  messages: MessageItem[]
  live: LiveTurn | null
  historyTruncated: boolean
}

// TIMELINE_TYPES are the replay events worth showing. ready/session/done are
// framing entries that would only add noise to a persisted message.
const TIMELINE_TYPES = new Set(['progress', 'observe', 'tool_call', 'tool_result', 'interrupt'])

export function ChatTimeline({ messages, live, historyTruncated }: Props) {
  return (
    <div className="timeline">
      {historyTruncated && (
        <p className="timeline-note">消息超过 1000 条时只显示最早的 1000 条，更新的消息未加载。</p>
      )}

      {messages.map((message) => (
        <article key={message.id} className={`msg msg-${message.role}`}>
          <header className="msg-meta mono">
            <span>{message.role === 'user' ? '我' : '助手'}</span>
            <span>{clockTime(message.created_at)}</span>
          </header>
          {message.role === 'assistant' ? (
            <Markdown>{message.content}</Markdown>
          ) : (
            <p className="msg-plain">{message.content}</p>
          )}
          <Activity events={message.render_events} />
          {message.role === 'assistant' && (message.usage || message.cost) && (
            <UsagePanel usage={message.usage} cost={message.cost} />
          )}
        </article>
      ))}

      {live && (
        <article className="msg msg-assistant msg-live">
          <header className="msg-meta mono">
            <span>助手</span>
            <span className="live-dot" aria-hidden="true" />
          </header>
          {live.content ? <Markdown streaming>{live.content}</Markdown> : <p className="msg-placeholder">正在等待模型输出…</p>}
          {live.events.length > 0 && <LiveActivity events={live.events} />}
        </article>
      )}

      {!live && messages.length === 0 && (
        <div className="timeline-empty">
          <p>发一条消息开始对话。</p>
          <p className="mono">例如：分析工作区里的仓库，输出八节报告。</p>
        </div>
      )}
    </div>
  )
}

// ---------------------------------------------------------------------------
// Tool timeline (history)
// ---------------------------------------------------------------------------

function Activity({ events }: { events: ReplayEvent[] | null }) {
  const entries = (events ?? []).filter((event) => TIMELINE_TYPES.has(event.type))
  if (entries.length === 0) return null
  return (
    <details className="activity">
      <summary className="mono">运行记录 {entries.length} 步</summary>
      <ToolTimeline entries={entries} />
    </details>
  )
}

// ---------------------------------------------------------------------------
// Tool timeline (live streaming)
// ---------------------------------------------------------------------------

function LiveActivity({ events }: { events: StreamEvent[] }) {
  const entries = events.filter((e) => TIMELINE_TYPES.has(e.type))
  if (entries.length === 0) return null
  return (
    <details className="activity" open>
      <summary className="mono">运行记录 {entries.length} 步（进行中）</summary>
      <ToolTimeline entries={entries as ReplayEvent[]} />
    </details>
  )
}

// ---------------------------------------------------------------------------
// Shared tool timeline renderer
// ---------------------------------------------------------------------------

interface ToolEntry {
  call_id?: string
  name?: string
  callMs?: number    // epoch ms of tool_call (derived from index order; not in protocol)
  duration_ms?: number
  error?: string
  type: string       // 'call' | 'result' | 'other'
  label: string
}

function ToolTimeline({ entries }: { entries: ReplayEvent[] }) {
  // Build a merged view: pair tool_call with its tool_result by call_id.
  const rows: ToolEntry[] = []
  const callIndex = new Map<string, number>() // call_id → rows index

  for (const event of entries) {
    if (event.type === 'tool_call') {
      const entry: ToolEntry = {
        type: 'call',
        call_id: event.call_id,
        name: event.name,
        label: `→ ${event.name ?? 'tool'}`,
      }
      if (event.call_id) callIndex.set(event.call_id, rows.length)
      rows.push(entry)
    } else if (event.type === 'tool_result') {
      const idx = event.call_id ? callIndex.get(event.call_id) : undefined
      if (idx !== undefined) {
        // Merge into the matching call row
        rows[idx] = {
          ...rows[idx],
          type: 'result',
          duration_ms: event.duration_ms,
          error: event.error,
          label: formatToolResult(event),
        }
      } else {
        rows.push({
          type: 'result',
          call_id: event.call_id,
          name: event.name,
          duration_ms: event.duration_ms,
          error: event.error,
          label: formatToolResult(event),
        })
      }
    } else {
      rows.push({ type: 'other', label: describeEvent(event) })
    }
  }

  return (
    <ul className="tool-timeline">
      {rows.map((row, idx) => (
        <li
          key={row.call_id ?? idx}
          className={`tool-row mono${row.error ? ' tool-row-error' : ''}`}
          aria-label={row.label}
        >
          <span className="tool-label">{row.label}</span>
          {row.duration_ms !== undefined && (
            <span className="tool-duration">{formatDuration(row.duration_ms)}</span>
          )}
        </li>
      ))}
    </ul>
  )
}

function formatToolResult(event: ReplayEvent): string {
  const name = event.name ?? 'tool'
  if (event.error) return `← ${name}（失败：${event.error}）`
  return `← ${name}`
}

function formatDuration(ms: number): string {
  if (ms < 1000) return `${ms} ms`
  return `${(ms / 1000).toFixed(1)} s`
}

function describeEvent(event: ReplayEvent): string {
  switch (event.type) {
    case 'progress':
      return `${event.stage ?? 'progress'} · ${event.message ?? ''}`.trim()
    case 'observe':
      return `${event.agent_name ? `${event.agent_name}: ` : ''}${event.message ?? ''}`.trim()
    case 'interrupt':
      return `⏸ 等待审批：${event.tool_name ?? 'tool'}`
    default:
      return event.type
  }
}

// ---------------------------------------------------------------------------
// Usage / cost panel
// ---------------------------------------------------------------------------

export function UsagePanel({ usage, cost }: { usage?: Usage; cost?: Cost }) {
  if (!usage && !cost) return null
  return (
    <div className="usage-panel mono" aria-label="用量与费用">
      {usage && (
        <dl className="usage-tokens">
          <div>
            <dt>输入</dt>
            <dd>{usage.prompt_tokens.toLocaleString()}</dd>
          </div>
          {usage.cached_tokens > 0 && (
            <div>
              <dt>缓存命中</dt>
              <dd>{usage.cached_tokens.toLocaleString()}</dd>
            </div>
          )}
          <div>
            <dt>输出</dt>
            <dd>{usage.completion_tokens.toLocaleString()}</dd>
          </div>
          <div className="usage-total">
            <dt>合计</dt>
            <dd>{usage.total_tokens.toLocaleString()} tokens</dd>
          </div>
        </dl>
      )}
      {cost && !cost.unpriced && (
        <p className="usage-cost">
          ≈ {(cost.amount_micros / 1_000_000).toFixed(6)} {cost.currency}
        </p>
      )}
      {cost?.unpriced && <p className="usage-cost usage-unpriced">费用未定价</p>}
    </div>
  )
}
