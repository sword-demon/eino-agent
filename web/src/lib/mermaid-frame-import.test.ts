import { expect, it, vi } from 'vitest'
vi.mock('mermaid', () => { throw new Error('模拟动态导入失败') })
it('真实懒加载入口导入失败时返回错误并移除临时宿主', async () => {
  const post = vi.spyOn(window, 'postMessage').mockImplementation(() => {})
  await import('./mermaid-frame')
  window.dispatchEvent(new MessageEvent('message', { source: window, data: { type: 'render', id: 'eino-agent-mermaid-3', source: 'flowchart TD;A-->B', theme: 'default' } }))
  await vi.waitFor(() => expect(post).toHaveBeenCalledWith(expect.objectContaining({ type: 'error', id: 'eino-agent-mermaid-3', error: expect.stringContaining('失败') }), '*'))
  expect(document.body.children).toHaveLength(0)
})
