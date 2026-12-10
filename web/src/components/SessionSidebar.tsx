import type { SessionItem } from '../api/types'
import { absoluteTime, relativeTime } from '../lib/format'

interface Props {
  sessions: SessionItem[]
  currentId: string | null
  loading: boolean
  loadingMore: boolean
  hasMore: boolean
  error: string | null
  onNew: () => void
  onSelect: (id: string) => void
  onDelete: (id: string) => void
  onLoadMore: () => void
  onRetry: () => void
}

// SessionSidebar is the left column: the session list, newest first (the API
// sorts by updated_at DESC), plus new/select/delete actions.
export function SessionSidebar(props: Props) {
  const { sessions, currentId, loading, loadingMore, hasMore, error } = props

  return (
    <aside className="sidebar">
      <div className="sidebar-head">
        <span className="sidebar-title">会话</span>
        <button type="button" className="btn btn-ghost" onClick={props.onNew}>
          新建
        </button>
      </div>

      {error && (
        <div className="sidebar-error">
          <p>{error}</p>
          <button type="button" className="btn btn-ghost" onClick={props.onRetry}>
            重试
          </button>
        </div>
      )}

      <ul className="session-list" aria-label="会话列表">
        {sessions.map((session) => (
          <li key={session.id} className={session.id === currentId ? 'session current' : 'session'}>
            <button type="button" className="session-main" onClick={() => props.onSelect(session.id)}>
              <span className="session-title">{session.title || '未命名会话'}</span>
              <span className="session-meta mono" title={absoluteTime(session.updated_at)}>
                {relativeTime(session.updated_at)}
                {session.project_path ? ` · ${session.project_path}` : ''}
              </span>
            </button>
            <button
              type="button"
              className="btn btn-danger-ghost session-delete"
              aria-label={`删除会话 ${session.title || session.id}`}
              onClick={() => props.onDelete(session.id)}
            >
              删除
            </button>
          </li>
        ))}
      </ul>

      {loading && sessions.length === 0 && <p className="sidebar-note">正在加载会话…</p>}
      {!loading && sessions.length === 0 && !error && <p className="sidebar-note">还没有会话，发一条消息开始。</p>}

      {hasMore && (
        <button type="button" className="btn btn-ghost sidebar-more" onClick={props.onLoadMore} disabled={loadingMore}>
          {loadingMore ? '加载中…' : '加载更多'}
        </button>
      )}
    </aside>
  )
}