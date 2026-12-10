import type { MessageItem, ReplayEvent } from '../api/types'
import { clockTime } from '../lib/format'
import { Markdown } from './Markdown'

export interface LiveTurn {
  content: string
  status: string | null
}

interface Props {
  messages: MessageItem[]
  live: LiveTurn | null
  historyTruncated: boolean
}

// TIMELINE_TYPES are the replay events worth showing. ready/session/done are
// framing entries that would only add noise to a persisted message.
const TIMELINE_TYPES = new Set(['progress', 'observe', 'tool_call', 'tool_result', 'interrupt'])
const MAX_TIMELINE_ENTRIES = 6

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
        </article>
      ))}

      {live && (
        <article className="msg msg-assistant msg-live">
          <header className="msg-meta mono">
            <span>助手</span>
            <span className="live-dot" aria-hidden="true" />
          </header>
          {live.content ? <Markdown streaming>{live.content}</Markdown> : <p className="msg-placeholder">正在等待模型输出…</p>}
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

// Activity replays what the agent did inside a turn: stage messages, tool
// calls and interrupts. P13 keeps it to one line per entry — a full tool
// timeline is out of scope.
function Activity({ events }: { events: ReplayEvent[] | null }) {
  const entries = (events ?? []).filter((event) => TIMELINE_TYPES.has(event.type))
  if (entries.length === 0) return null

  const shown = entries.slice(-MAX_TIMELINE_ENTRIES)
  const hidden = entries.length - shown.length

  return (
    <details className="activity">
      <summary className="mono">
        运行记录 {entries.length} 步{hidden > 0 ? `（显示最近 ${shown.length} 步）` : ''}
      </summary>
      <ul>
        {shown.map((event, index) => (
          <li key={`${event.type}-${event.call_id ?? event.stage ?? index}`} className="mono">
            {describeEvent(event)}
          </li>
        ))}
      </ul>
    </details>
  )
}

function describeEvent(event: ReplayEvent): string {
  switch (event.type) {
    case 'progress':
      return `${event.stage ?? 'progress'} · ${event.message ?? ''}`.trim()
    case 'observe':
      return `${event.agent_name ? `${event.agent_name}: ` : ''}${event.message ?? ''}`.trim()
    case 'tool_call':
      return `→ ${event.name ?? 'tool'}`
    case 'tool_result':
      return `← ${event.name ?? 'tool'}${event.error ? `（失败：${event.error}）` : ''}`
    case 'interrupt':
      return `⏸ 等待审批：${event.tool_name ?? 'tool'}`
    default:
      return event.type
  }
}