import { expect, it, vi } from 'vitest'
const engine = vi.hoisted(() => ({ initialize: vi.fn(), render: vi.fn(), mermaidAPI: { defaultConfig: { secure: ['legacy-default'] } } }))
vi.mock('mermaid', () => ({ default: engine }))

it('隔离宿主锁定安全配置并保留默认 secure；不绑定点击、失败后清理', async () => {
  const post = vi.spyOn(window, 'postMessage').mockImplementation(() => {})
  engine.render.mockResolvedValue({ svg: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 400 200"/>', bindFunctions: vi.fn() })
  await import('./mermaid-frame')
  const source = 'flowchart TD;A-->B'
  for (const data of [
    { type: 'wrong', id: 'eino-agent-mermaid-1', source, theme: 'dark' },
    { type: 'render', id: 'bad', source, theme: 'dark' },
    { type: 'render', id: 'eino-agent-mermaid-1', source: 42, theme: 'dark' },
    { type: 'render', id: 'eino-agent-mermaid-1', source: 'x'.repeat(20001), theme: 'dark' },
    { type: 'render', id: 'eino-agent-mermaid-1', source, theme: 'loose' },
  ]) window.dispatchEvent(new MessageEvent('message', { source: window, data }))
  window.dispatchEvent(new MessageEvent('message', { source: null, data: { type: 'render', id: 'eino-agent-mermaid-1', source, theme: 'dark' } }))
  await Promise.resolve()
  expect(engine.render).not.toHaveBeenCalled()
  window.dispatchEvent(new MessageEvent('message', { source: window, data: { type: 'render', id: 'eino-agent-mermaid-1', source, theme: 'dark' } }))
  await vi.waitFor(() => expect(post).toHaveBeenCalledWith(expect.objectContaining({ type: 'result', id: 'eino-agent-mermaid-1', svg: expect.stringContaining('width="400"') }), '*'))
  expect(engine.initialize).toHaveBeenCalledWith(expect.objectContaining({ securityLevel: 'strict', htmlLabels: false, suppressErrorRendering: true, startOnLoad: false, maxEdges: 200, secure: expect.arrayContaining(['legacy-default', 'securityLevel', 'htmlLabels', 'secure']) }))
  expect(document.body.children).toHaveLength(0)
  // A second task is never accepted by the same realm.
  const calls = engine.render.mock.calls.length
  window.dispatchEvent(new MessageEvent('message', { source: window, data: { type: 'render', id: 'eino-agent-mermaid-2', source, theme: 'dark' } }))
  await Promise.resolve()
  expect(engine.render).toHaveBeenCalledTimes(calls)
  expect(document.body.children).toHaveLength(0)
})
