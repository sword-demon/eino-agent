import { useState, type KeyboardEvent } from 'react'

interface Props {
  disabled: boolean
  pending: boolean
  status: string | null
  rateLimitSeconds: number | null
  onSend: (content: string) => void
  onCancel: () => void
}

// Composer is the message box: Enter sends, Shift+Enter inserts a newline, and
// the input is disabled while a turn is in flight (the same session cannot have
// two streams open) or while a rate limit is cooling down.
export function Composer({ disabled, pending, status, rateLimitSeconds, onSend, onCancel }: Props) {
  const [value, setValue] = useState('')

  // A cooldown blocks sending too: the server would only answer 429 again.
  const busy = pending || disabled || rateLimitSeconds !== null

  function submit() {
    const content = value.trim()
    if (!content || busy) return
    setValue('')
    onSend(content)
  }

  function handleKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (event.key === 'Enter' && !event.shiftKey) {
      event.preventDefault()
      submit()
    }
  }

  return (
    <div className="composer">
      {(pending || status) && (
        <div className="composer-status mono" role="status">
          <span className="live-dot" aria-hidden="true" />
          {status ?? '正在生成回复…'}
        </div>
      )}
      {rateLimitSeconds !== null && (
        <div className="composer-status warn mono" role="status">
          已被限流，{rateLimitSeconds} 秒后可再次发送
        </div>
      )}
      <textarea
        className="composer-input"
        aria-label="消息输入"
        placeholder={
          rateLimitSeconds !== null
            ? '限流冷却中…'
            : busy
              ? '上一轮还在进行…'
              : '输入消息，Enter 发送，Shift+Enter 换行'
        }
        rows={3}
        value={value}
        disabled={busy}
        onChange={(event) => setValue(event.target.value)}
        onKeyDown={handleKeyDown}
      />
      <div className="composer-actions">
        {pending ? (
          <button type="button" className="btn" onClick={onCancel}>
            取消
          </button>
        ) : (
          <button type="button" className="btn btn-primary" onClick={submit} disabled={busy || value.trim() === ''}>
            发送
          </button>
        )}
      </div>
    </div>
  )
}