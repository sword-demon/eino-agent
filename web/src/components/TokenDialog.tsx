import { useState } from 'react'

interface Props {
  onSave: (token: string) => void
  onCancel: () => void
}

// TokenDialog appears when the API answers code=401. The service never issues
// tokens, so the only flow is pasting one minted by an IdP or scripts/jwt.sh.
export function TokenDialog({ onSave, onCancel }: Props) {
  const [value, setValue] = useState('')

  return (
    <div className="dialog-backdrop" role="presentation">
      <div className="dialog" role="dialog" aria-modal="true" aria-labelledby="token-title">
        <h2 id="token-title">需要 Bearer 令牌</h2>
        <p className="dialog-hint">
          服务开启了鉴权。粘贴 <code className="mono">scripts/jwt.sh</code> 或 IdP 签发的令牌；留空并取消即保持未认证。
        </p>
        <label className="dialog-comment">
          <span>令牌</span>
          <textarea
            aria-label="Bearer 令牌"
            rows={3}
            className="mono"
            value={value}
            onChange={(event) => setValue(event.target.value)}
          />
        </label>
        <div className="dialog-actions">
          <button type="button" className="btn" onClick={onCancel}>
            取消
          </button>
          <button type="button" className="btn btn-primary" onClick={() => onSave(value.trim())}>
            保存并重试
          </button>
        </div>
      </div>
    </div>
  )
}