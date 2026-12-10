import { useCallback, useEffect, useRef, useState } from 'react'
import { deleteSession, listSessions, loadMessages, setTokenProvider } from './api/client'
import { openChatStream } from './api/stream'
import { ApprovalDialog } from './components/ApprovalDialog'
import { ChatTimeline, type LiveTurn } from './components/ChatTimeline'
import { Composer } from './components/Composer'
import { SessionSidebar } from './components/SessionSidebar'
import { TokenDialog } from './components/TokenDialog'
import type {
  ApprovalDecision,
  ChatRequest,
  MessageItem,
  ResumeRequest,
  SessionItem,
  StreamEvent,
} from './api/types'
import { describeError, type DisplayError } from './lib/format'

const TOKEN_KEY = 'eino-agent.token'

export function App() {
  const [sessions, setSessions] = useState<SessionItem[]>([])
  const [sessionsLoading, setSessionsLoading] = useState(true)
  const [sessionsLoadingMore, setSessionsLoadingMore] = useState(false)
  const [sessionsHasMore, setSessionsHasMore] = useState(false)
  const [sessionOffset, setSessionOffset] = useState(0)
  const [sessionsError, setSessionsError] = useState<string | null>(null)

  const [currentId, setCurrentId] = useState<string | null>(null)
  const [messages, setMessages] = useState<MessageItem[]>([])
  const [messagesLoading, setMessagesLoading] = useState(false)
  const [historyTruncated, setHistoryTruncated] = useState(false)

  const [live, setLive] = useState<LiveTurn | null>(null)
  const [pending, setPending] = useState(false)
  const [interrupt, setInterrupt] = useState<StreamEvent | null>(null)
  const [approvalSubmitting, setApprovalSubmitting] = useState(false)
  const [approvalLocked, setApprovalLocked] = useState(false)
  const [approvalError, setApprovalError] = useState<string | null>(null)
  const [stalled, setStalled] = useState(false)
  const [notice, setNotice] = useState<string | null>(null)

  const [error, setError] = useState<DisplayError | null>(null)
  const [tokenPrompt, setTokenPrompt] = useState(false)
  const [token, setToken] = useState(() => readToken())
  const [rateLimitUntil, setRateLimitUntil] = useState<number | null>(null)
  const [, setTick] = useState(0)

  // Stream handlers run outside React's render cycle, so the accumulated text,
  // the session id and the stream's own bookkeeping live in refs.
  const sessionIdRef = useRef<string | null>(null)
  const contentRef = useRef('')
  const statusRef = useRef<string | null>(null)
  const liveEventsRef = useRef<StreamEvent[]>([])
  const doneRef = useRef(false)
  const interruptRef = useRef<StreamEvent | null>(null)
  const abortRef = useRef<AbortController | null>(null)
  const retryRef = useRef<(() => void) | null>(null)
  const localIdRef = useRef(0)

  useEffect(() => {
    if (token) window.localStorage.setItem(TOKEN_KEY, token)
    else window.localStorage.removeItem(TOKEN_KEY)
    setTokenProvider(() => token || null)
  }, [token])

  const refreshSessions = useCallback(async () => {
    setSessionsLoading(true)
    setSessionsError(null)
    try {
      const data = await listSessions(0)
      setSessions(data.items)
      setSessionsHasMore(data.has_more)
      setSessionOffset(data.next_offset)
    } catch (err) {
      setSessionsError(describeError(err).title)
    } finally {
      setSessionsLoading(false)
    }
  }, [])

  useEffect(() => {
    void refreshSessions()
  }, [refreshSessions])

  // A cooldown needs a heartbeat so the composer re-enables itself.
  useEffect(() => {
    if (rateLimitUntil === null) return
    const timer = window.setInterval(() => {
      if (Date.now() >= rateLimitUntil) {
        setRateLimitUntil(null)
        timer && window.clearInterval(timer)
      } else {
        setTick((value) => value + 1)
      }
    }, 1000)
    return () => window.clearInterval(timer)
  }, [rateLimitUntil])

  function handleFailure(display: DisplayError, retry: (() => void) | null) {
    setError(display)
    if (display.unauthorized) {
      retryRef.current = retry
      setTokenPrompt(true)
      return
    }
    if (display.retryAfter !== undefined) {
      setRateLimitUntil(Date.now() + display.retryAfter * 1000)
    }
  }

  // handleEvent receives the controller of the stream that produced the event:
  // once a stream is superseded or cancelled, abortRef no longer points at it
  // and its late frames are ignored instead of touching the new session.
  function handleEvent(event: StreamEvent, controller: AbortController) {
    if (abortRef.current !== controller) return
    switch (event.type) {
      case 'session':
        if (event.session_id) {
          sessionIdRef.current = event.session_id
          setCurrentId(event.session_id)
        }
        break
      case 'delta':
        contentRef.current += event.content ?? ''
        setLive({ content: contentRef.current, status: statusRef.current, events: liveEventsRef.current })
        break
      case 'progress':
      case 'observe':
        statusRef.current = describeStatus(event)
        liveEventsRef.current = [...liveEventsRef.current, event]
        setLive({ content: contentRef.current, status: statusRef.current, events: liveEventsRef.current })
        break
      case 'tool_call':
        statusRef.current = `调用工具 ${event.name ?? ''}`.trim()
        liveEventsRef.current = [...liveEventsRef.current, event]
        setLive({ content: contentRef.current, status: statusRef.current, events: liveEventsRef.current })
        break
      case 'tool_result':
        statusRef.current = `工具 ${event.name ?? ''} 已返回`
        liveEventsRef.current = [...liveEventsRef.current, event]
        setLive({ content: contentRef.current, status: statusRef.current, events: liveEventsRef.current })
        break
      case 'interrupt':
        interruptRef.current = event
        setInterrupt(event)
        setApprovalError(null)
        setApprovalLocked(false)
        statusRef.current = null
        break
      case 'done': {
        doneRef.current = true
        commitAnswer(event)
        break
      }
      default:
        break
    }
  }

  function commitAnswer(event: StreamEvent) {
    const content = contentRef.current
    if (content.trim() !== '') {
      setMessages((prev) => [
        ...prev,
        {
          id: event.message_id || `local-assistant-${Date.now()}`,
          role: 'assistant',
          content,
          render_events: [],
          created_at: new Date().toISOString(),
          ...(event.usage ? { usage: event.usage } : {}),
          ...(event.cost ? { cost: event.cost } : {}),
        },
      ])
    }
    contentRef.current = ''
    statusRef.current = null
    liveEventsRef.current = []
    setLive(null)
    setInterrupt(null)
    interruptRef.current = null
    void refreshSessions()
  }

  // stopStream aborts an in-flight turn and clears every stream-only piece of
  // state (partial text, status line, interrupt dialog). Switching sessions
  // must go through it: a late delta/done would otherwise land in the new
  // session's timeline, and a stale `session` event would switch back.
  function stopStream() {
    const wasStreaming = abortRef.current !== null
    const hadContent = contentRef.current.trim() !== ''
    if (abortRef.current) abortRef.current.abort()
    abortRef.current = null
    contentRef.current = ''
    statusRef.current = null
    liveEventsRef.current = []
    doneRef.current = false
    interruptRef.current = null
    setPending(false)
    setLive(null)
    setInterrupt(null)
    setApprovalError(null)
    setApprovalLocked(false)
    setApprovalSubmitting(false)
    // Cancelling throws the partial answer away; say so instead of leaving the
    // user wondering why nothing was saved.
    if (wasStreaming) setNotice(hadContent ? '已取消，本轮未落库' : '已取消')
  }

  async function runStream(path: string, body: unknown): Promise<DisplayError | null> {
    doneRef.current = false
    interruptRef.current = null
    contentRef.current = ''
    statusRef.current = null
    liveEventsRef.current = []
    setLive({ content: '', status: null, events: [] })
    setPending(true)
    setError(null)
    setStalled(false)
    setNotice(null)

    const controller = new AbortController()
    abortRef.current = controller

    try {
      await openChatStream(path, body, (event) => handleEvent(event, controller), controller.signal)
      // A stream that ends without done and without an interrupt leaves the
      // turn unfinished (the approval only exists inside the dead stream).
      if (!doneRef.current && !interruptRef.current) setStalled(true)
      return null
    } catch (err) {
      if (abortRef.current !== controller) return null
      const display = describeError(err)
      if (controller.signal.aborted) {
        setError(null)
        return null
      }
      handleFailure(display, () => {
        void runStream(path, body)
      })
      return display
    } finally {
      // A superseded stream must not clear the state of the one that replaced
      // it (stopStream already reset everything before the abort landed).
      if (abortRef.current === controller) {
        abortRef.current = null
        setPending(false)
        if (!doneRef.current) setLive(null)
      }
    }
  }

  function sendMessage(content: string) {
    if (pending) return
    setMessages((prev) => [
      ...prev,
      {
        id: `local-user-${(localIdRef.current += 1)}`,
        role: 'user',
        content,
        render_events: [],
        created_at: new Date().toISOString(),
      },
    ])
    const body: ChatRequest = sessionIdRef.current
      ? { content, session_id: sessionIdRef.current }
      : { content }
    void runStream('/api/chat/stream', body)
  }

  async function submitApproval(decision: ApprovalDecision, comment: string) {
    const current = interruptRef.current
    const sessionId = sessionIdRef.current
    if (!current || !sessionId || !current.approval_id) return
    setApprovalSubmitting(true)
    setApprovalError(null)
    const body: ResumeRequest = { session_id: sessionId, approval_id: current.approval_id, decision }
    if (comment.trim()) body.comment = comment.trim()
    const failure = await runStream('/api/chat/resume', body)
    setApprovalSubmitting(false)
    if (failure) {
      setApprovalError(failure.title)
      setApprovalLocked(true)
      return
    }
    // The approval is single-use: dropping the dialog prevents a second resume.
    setInterrupt(null)
    interruptRef.current = null
  }

  async function selectSession(id: string) {
    stopStream()
    sessionIdRef.current = id
    setCurrentId(id)
    setMessages([])
    setHistoryTruncated(false)
    setMessagesLoading(true)
    setError(null)
    try {
      const history = await loadMessages(id)
      setMessages(history.items)
      setHistoryTruncated(history.truncated)
    } catch (err) {
      handleFailure(describeError(err), () => {
        void selectSession(id)
      })
    } finally {
      setMessagesLoading(false)
    }
  }

  function startNewSession() {
    stopStream()
    sessionIdRef.current = null
    setCurrentId(null)
    setMessages([])
    setHistoryTruncated(false)
    setInterrupt(null)
    setLive(null)
    setError(null)
    setStalled(false)
  }

  async function removeSession(id: string) {
    const session = sessions.find((item) => item.id === id)
    const label = session?.title || '未命名会话'
    if (!window.confirm(`删除会话「${label}」？`)) return
    // Leaving the current session: stop its stream before the delete lands.
    if (sessionIdRef.current === id) stopStream()
    try {
      await deleteSession(id)
      setSessions((prev) => prev.filter((item) => item.id !== id))
      if (sessionIdRef.current === id) startNewSession()
    } catch (err) {
      handleFailure(describeError(err), () => {
        void removeSession(id)
      })
    }
  }

  async function loadMoreSessions() {
    if (sessionsLoadingMore || !sessionsHasMore) return
    setSessionsLoadingMore(true)
    try {
      const data = await listSessions(sessionOffset)
      setSessions((prev) => [...prev, ...data.items])
      setSessionsHasMore(data.has_more)
      setSessionOffset(data.next_offset)
    } catch (err) {
      setSessionsError(describeError(err).title)
    } finally {
      setSessionsLoadingMore(false)
    }
  }

  function dismissApproval() {
    setInterrupt(null)
    interruptRef.current = null
    setApprovalError(null)
    setApprovalLocked(false)
  }

  function cancelStream() {
    stopStream()
  }

  function saveToken(value: string) {
    setToken(value)
    // The retry below runs before the state effects flush, so install the
    // provider here instead of waiting for the [token] effect.
    setTokenProvider(() => value || null)
    setTokenPrompt(false)
    const retry = retryRef.current
    retryRef.current = null
    if (retry) retry()
    else if (value) void refreshSessions()
  }

  function clearToken() {
    setToken('')
    setTokenPrompt(false)
  }

  const rateLimitSeconds =
    rateLimitUntil !== null && rateLimitUntil > Date.now()
      ? Math.max(1, Math.ceil((rateLimitUntil - Date.now()) / 1000))
      : null

  const currentSession = sessions.find((item) => item.id === currentId) ?? null
  const unauthorized = error?.unauthorized === true

  return (
    <div className="app">
      <SessionSidebar
        sessions={sessions}
        currentId={currentId}
        loading={sessionsLoading}
        loadingMore={sessionsLoadingMore}
        hasMore={sessionsHasMore}
        error={sessionsError}
        onNew={startNewSession}
        onSelect={(id) => void selectSession(id)}
        onDelete={(id) => void removeSession(id)}
        onLoadMore={() => void loadMoreSessions()}
        onRetry={() => void refreshSessions()}
      />

      <main className="chat">
        <header className="chat-head">
          <div>
            <h1 className="chat-title">{currentSession?.title || '新对话'}</h1>
            <p className="chat-sub mono">
              {currentId ?? '未保存：第一条消息会创建会话'}
              {currentSession?.project_path ? ` · ${currentSession.project_path}` : ''}
            </p>
          </div>
          <div className="chat-actions">
            {token ? (
              <button type="button" className="btn btn-ghost" onClick={clearToken}>
                已带令牌 · 清除
              </button>
            ) : (
              <button type="button" className="btn btn-ghost" onClick={() => setTokenPrompt(true)}>
                设置令牌
              </button>
            )}
          </div>
        </header>

        {error && (
          <div className="error-bar" role="alert">
            <div>
              <strong>{unauthorized ? '需要 Bearer 令牌（401）' : error.title}</strong>
              {error.detail && <p className="error-detail">{error.detail}</p>}
              {error.traceId && (
                <p className="error-trace mono">
                  trace_id: {error.traceId}{' '}
                  <button
                    type="button"
                    className="btn btn-ghost btn-tiny"
                    onClick={() => void navigator.clipboard?.writeText(error.traceId)}
                  >
                    复制
                  </button>
                </p>
              )}
            </div>
            <button type="button" className="btn btn-ghost btn-tiny" onClick={() => setError(null)}>
              关闭
            </button>
          </div>
        )}

        <div className="chat-scroll">
          {messagesLoading ? (
            <p className="timeline-note">正在加载历史消息…</p>
          ) : (
            <ChatTimeline messages={messages} live={live} historyTruncated={historyTruncated} />
          )}
        </div>

        {notice && (
          <p className="stalled-note" role="status">
            {notice}
          </p>
        )}

        {stalled && (
          <p className="stalled-note" role="status">
            这一轮流没有正常结束（没有收到 done）。若这里停在审批，请重新发起这轮对话。
          </p>
        )}

        <Composer
          disabled={unauthorized}
          pending={pending}
          status={live?.status ?? null}
          rateLimitSeconds={rateLimitSeconds}
          onSend={sendMessage}
          onCancel={cancelStream}
        />
      </main>

      {interrupt && (
        <ApprovalDialog
          interrupt={interrupt}
          submitting={approvalSubmitting}
          locked={approvalLocked}
          error={approvalError}
          onSubmit={(decision, comment) => void submitApproval(decision, comment)}
          onDismiss={dismissApproval}
        />
      )}

      {tokenPrompt && <TokenDialog onSave={saveToken} onCancel={() => setTokenPrompt(false)} />}
    </div>
  )
}

function describeStatus(event: StreamEvent): string {
  if (event.type === 'progress') {
    const stage = event.stage ? `${event.stage}: ` : ''
    return `${stage}${event.message ?? '处理中…'}`.trim()
  }
  const agent = event.agent_name ? `${event.agent_name}: ` : ''
  return `${agent}${event.message ?? '处理中…'}`.trim()
}

function readToken(): string {
  try {
    return window.localStorage.getItem(TOKEN_KEY) ?? ''
  } catch {
    return ''
  }
}
