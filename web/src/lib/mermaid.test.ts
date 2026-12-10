import { describe, expect, it, vi } from 'vitest'
import { renderMermaid } from './mermaid'

async function host(): Promise<HTMLIFrameElement> {
  for (let i = 0; i < 10; i++) {
    await Promise.resolve()
    const frame = document.querySelector<HTMLIFrameElement>('[data-mermaid-host]')
    if (frame) return frame
  }
  throw new Error('missing host')
}
function result(frame: HTMLIFrameElement, svg = '<svg/>') {
  window.dispatchEvent(new MessageEvent('message', { source: frame.contentWindow, data: { type: 'ready' } }))
  window.dispatchEvent(new MessageEvent('message', { source: frame.contentWindow, data: { type: 'result', id: frame.dataset.mermaidHost, svg } }))
}

describe('隔离 Mermaid 队列', () => {
  it('同源码的多实例拥有唯一 ID 且串行；宿主不授予同源权限', async () => {
    const a = renderMermaid('flowchart TD;A-->B', 'default', new AbortController().signal)
    const b = renderMermaid('flowchart TD;A-->B', 'dark', new AbortController().signal)
    const first = await host()
    const id = first.dataset.mermaidHost
    expect(first.getAttribute('sandbox')).toBe('allow-scripts')
    expect(document.querySelectorAll('[data-mermaid-host]')).toHaveLength(1)
    result(first)
    await a
    const second = await host()
    expect(second.dataset.mermaidHost).not.toBe(id)
    result(second)
    await b
    expect(document.querySelectorAll('[data-mermaid-host]')).toHaveLength(0)
  })
  it('取消当前宿主后删除节点，排队任务仍可继续', async () => {
    const controller = new AbortController()
    const task = renderMermaid('flowchart TD;A-->B', 'default', controller.signal)
    await host()
    controller.abort()
    await expect(task).rejects.toMatchObject({ name: 'AbortError' })
    expect(document.querySelectorAll('[data-mermaid-host]')).toHaveLength(0)
  })
  it('空图与超限源码不会创建宿主', async () => {
    await expect(renderMermaid('', 'default', new AbortController().signal)).rejects.toThrow('为空')
    await expect(renderMermaid('a'.repeat(20001), 'default', new AbortController().signal)).rejects.toThrow('20000')
    expect(document.querySelectorAll('[data-mermaid-host]')).toHaveLength(0)
  })
})

it('超时后队列继续；排队取消不创建宿主', async () => {
  vi.useFakeTimers()
  const first = renderMermaid('flowchart TD;A-->B', 'default', new AbortController().signal)
  const rejection = expect(first).rejects.toThrow('超时')
  const controller = new AbortController()
  const queued = renderMermaid('flowchart TD;A-->B', 'default', controller.signal)
  const cancelled = expect(queued).rejects.toMatchObject({ name: 'AbortError' })
  controller.abort()
  await host()
  await vi.advanceTimersByTimeAsync(15001)
  await rejection
  await cancelled
  vi.useRealTimers()
  const next = renderMermaid('flowchart TD;A-->B', 'default', new AbortController().signal)
  result(await host())
  await next
})
it('错误窗口与 ID 被忽略，重复 ready 只发一个任务，失败后下一任务成功', async () => {
  const task = renderMermaid('flowchart TD;A-->B', 'default', new AbortController().signal)
  const frame = await host()
  const post = vi.spyOn(frame.contentWindow!, 'postMessage')
  window.dispatchEvent(new MessageEvent('message', { source: window, data: { type: 'ready' } }))
  expect(post).not.toHaveBeenCalled()
  for (let i = 0; i < 2; i++) window.dispatchEvent(new MessageEvent('message', { source: frame.contentWindow, data: { type: 'ready' } }))
  expect(post).toHaveBeenCalledTimes(1)
  window.dispatchEvent(new MessageEvent('message', { source: frame.contentWindow, data: { type: 'result', id: 'wrong', svg: '<svg/>' } }))
  expect(frame.isConnected).toBe(true)
  window.dispatchEvent(new MessageEvent('message', { source: frame.contentWindow, data: { type: 'error', id: frame.dataset.mermaidHost } }))
  await expect(task).rejects.toThrow('失败')
  const next = renderMermaid('flowchart TD;A-->B', 'default', new AbortController().signal)
  result(await host())
  await expect(next).resolves.toBe('<svg/>')
})
