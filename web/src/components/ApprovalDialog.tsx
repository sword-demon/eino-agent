import { useState } from 'react'
import type { ApprovalDecision, StreamEvent } from '../api/types'
import { prettyArguments } from '../lib/format'

interface Props {
  interrupt: StreamEvent
  submitting: boolean
  // locked is set after a failed resume: the approval is single-use, so the
  // decision buttons must not invite a second attempt.
  locked: boolean
  error: string | null
  onSubmit: (decision: ApprovalDecision, comment: string) => void
  onDismiss: () => void
}

// ApprovalDialog mirrors one `interrupt` event: what the agent wants to run and
// why. Submitting disables both buttons — the backend accepts a single resume
// per approval, so a double click would only earn a 400.
export function ApprovalDialog({ interrupt, submitting, locked, error, onSubmit, onDismiss }: Props) {
  const [comment, setComment] = useState('')
  const blocked = submitting || locked

  return (
    <div className="dialog-backdrop" role="presentation">
      <div className="dialog" role="dialog" aria-modal="true" aria-labelledby="approval-title">
        <h2 id="approval-title">需要审批</h2>
        <dl className="dialog-facts">
          <dt>工具</dt>
          <dd className="mono">{interrupt.tool_name || interrupt.name || '未知工具'}</dd>
          {interrupt.reason && (
            <>
              <dt>原因</dt>
              <dd>{interrupt.reason}</dd>
            </>
          )}
        </dl>
        {interrupt.arguments && (
          <pre className="dialog-args mono" aria-label="工具参数">
            {prettyArguments(interrupt.arguments)}
          </pre>
        )}
        <label className="dialog-comment">
          <span>备注（可选）</span>
          <textarea
            aria-label="审批备注"
            rows={2}
            value={comment}
            maxLength={500}
            onChange={(event) => setComment(event.target.value)}
          />
        </label>
        {error && <p className="dialog-error">{error}</p>}
        {locked && <p className="dialog-hint">这次审批已不可用（同一个 approval 只能 resume 一次）。关闭后请重新发起这轮对话。</p>}
        <div className="dialog-actions">
          {locked ? (
            <button type="button" className="btn" onClick={onDismiss}>
              关闭
            </button>
          ) : (
            <>
              <button
                type="button"
                className="btn btn-danger"
                disabled={blocked}
                onClick={() => onSubmit('reject', comment)}
              >
                拒绝
              </button>
              <button
                type="button"
                className="btn btn-primary"
                disabled={blocked}
                onClick={() => onSubmit('approve', comment)}
              >
                {submitting ? '提交中…' : '批准执行'}
              </button>
            </>
          )}
        </div>
      </div>
    </div>
  )
}