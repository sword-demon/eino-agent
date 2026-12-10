import { act, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { StrictMode } from 'react'
import { MermaidDiagram } from './MermaidDiagram'
import { renderMermaid } from '../lib/mermaid'

vi.mock('../lib/mermaid', () => ({ renderMermaid: vi.fn() }))
const renderer = vi.mocked(renderMermaid)

const SVG_OK = '<svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>'

beforeEach(() => {
  renderer.mockReset().mockResolvedValue(SVG_OK)
  URL.createObjectURL = vi.fn(() => 'blob:mermaid-test')
  URL.revokeObjectURL = vi.fn()
})

// ---------------------------------------------------------------------------
// 1. 正常渲染管线
// ---------------------------------------------------------------------------
describe('MermaidDiagram 正常渲染', () => {
  it('流式结束后触发渲染并显示 img', async () => {
    // streaming=true → 只显示源码，不调用 renderer
    const { rerender } = render(<MermaidDiagram source="flowchart TD\nA-->B" streaming />)
    expect(renderer).not.toHaveBeenCalled()
    expect(screen.getByRole('status')).toHaveTextContent('图表源码（回答完成后渲染）')
    // streaming=false → 触发渲染
    rerender(<MermaidDiagram source="flowchart TD\nA-->B" />)
    const img = await screen.findByRole('img')
    expect(img).toHaveAttribute('src', 'blob:mermaid-test')
    expect(renderer).toHaveBeenCalledOnce()
    // source prop is passed through unchanged (no trailing newline added by component)
    expect(renderer.mock.calls[0][0]).toContain('flowchart TD')
    // 渲染完成后源码折叠进 <details>
    expect(screen.getByText('查看 Mermaid 源码')).toBeInTheDocument()
    expect(screen.queryByRole('status')).toBeNull()
  })

  it('源码传递完整（换行与特殊字符）', async () => {
    const src = 'flowchart TD\n A["中文 & <标签>"] --> B'
    render(<MermaidDiagram source={src} />)
    await screen.findByRole('img')
    expect(renderer.mock.calls[0][0]).toBe(src)
  })
})

// ---------------------------------------------------------------------------
// 2. 普通代码块不受影响（通过 Markdown 包装组件测试 rehype 插件）
// ---------------------------------------------------------------------------
describe('普通代码块不受影响', () => {
  it('非 mermaid 代码块不创建 MermaidDiagram，不调用 renderer', async () => {
    // 渲染包含 js 代码块的 Markdown；rehype 插件不设置 data-mermaid-source
    const { Markdown } = await import('./Markdown')
    render(<Markdown>{'```js\nconst x = 1\n```'}</Markdown>)
    // 没有调用 renderer，也没有 img
    await Promise.resolve()
    expect(renderer).not.toHaveBeenCalled()
    expect(screen.queryByRole('img')).toBeNull()
    // 但有高亮的代码块
    expect(screen.getByText('const')).toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// 3. 错误回退
// ---------------------------------------------------------------------------
describe('MermaidDiagram 错误回退', () => {
  it.each([
    ['图表语法失败', '图表语法失败'],
    ['动态导入失败', '动态导入失败'],
  ])('渲染失败：%s → 中文提示 + 源码可见，无 img', async (_, message) => {
    renderer.mockRejectedValue(new Error(message))
    render(<MermaidDiagram source="bad source" />)
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('图表渲染失败'))
    expect(screen.getByRole('status')).toHaveTextContent(message)
    // 源码仍作为 <pre><code> 展示
    expect(screen.getByText('bad source')).toBeInTheDocument()
    expect(screen.queryByRole('img')).toBeNull()
  })

  it('renderer 抛非 Error 时仍显示通用中文提示', async () => {
    renderer.mockRejectedValue('string error')
    render(<MermaidDiagram source="x" />)
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('图表渲染失败。'))
  })

  it('renderer 返回空字符串时 Blob URL 仍被创建（健壮性）', async () => {
    renderer.mockResolvedValue('')
    render(<MermaidDiagram source="ok" />)
    await screen.findByRole('img')
    expect(URL.createObjectURL).toHaveBeenCalledOnce()
  })
})

// ---------------------------------------------------------------------------
// 4. 竞态保护
// ---------------------------------------------------------------------------
describe('MermaidDiagram 竞态保护', () => {
  it('过期异步任务晚返回，不覆盖新图片', async () => {
    let oldResolve!: (svg: string) => void
    renderer.mockImplementationOnce(() => new Promise((r) => { oldResolve = r }))
    const { rerender } = render(<MermaidDiagram source="旧图" />)
    // 切换到新源码，新 effect 触发第二次渲染
    rerender(<MermaidDiagram source="新图" />)
    // 等待新图渲染完成
    await screen.findByRole('img')
    // 旧 Promise 晚返回
    oldResolve('<svg>旧图</svg>')
    await Promise.resolve()
    // createObjectURL 仍只调用了一次（来自新图）
    expect(URL.createObjectURL).toHaveBeenCalledTimes(1)
    // img src 是新图的 blob URL
    expect(screen.getByRole('img')).toHaveAttribute('src', 'blob:mermaid-test')
  })

  it('流式中切回 non-streaming 时，旧 effect 信号已 aborted', async () => {
    const signals: AbortSignal[] = []
    renderer.mockImplementation((_s, _t, signal) => {
      signals.push(signal)
      return Promise.resolve(SVG_OK)
    })
    const { rerender } = render(<MermaidDiagram source="A" streaming />)
    // 第一次 streaming=false 触发渲染
    rerender(<MermaidDiagram source="A" />)
    await screen.findByRole('img')
    // 再次切换 source 触发新 effect，前一个 signal 应已 abort
    rerender(<MermaidDiagram source="B" />)
    await waitFor(() => expect(signals.length).toBeGreaterThanOrEqual(2))
    expect(signals[0].aborted).toBe(true)
  })
})

// ---------------------------------------------------------------------------
// 5. 深浅主题切换
// ---------------------------------------------------------------------------
describe('MermaidDiagram 主题切换', () => {
  it('系统主题变化触发重绘，并撤销上一张图的 Blob URL', async () => {
    const media = new EventTarget()
    Object.assign(media, { matches: false })
    vi.stubGlobal('matchMedia', () => media)

    const { unmount } = render(<MermaidDiagram source="flowchart TD;A-->B" />)
    await screen.findByRole('img')
    expect(renderer).toHaveBeenLastCalledWith(expect.any(String), 'default', expect.any(AbortSignal))

    // 切换到深色
    Object.assign(media, { matches: true })
    await act(async () => { media.dispatchEvent(new Event('change')) })
    await waitFor(() =>
      expect(renderer).toHaveBeenLastCalledWith(expect.any(String), 'dark', expect.any(AbortSignal))
    )
    // 旧 URL 被撤销
    expect(URL.revokeObjectURL).toHaveBeenCalled()

    unmount()
    vi.unstubAllGlobals()
  })
})

// ---------------------------------------------------------------------------
// 6. 卸载清理
// ---------------------------------------------------------------------------
describe('MermaidDiagram 卸载清理', () => {
  it('卸载时 abort controller 触发，Blob URL 被撤销', async () => {
    const { unmount } = render(<MermaidDiagram source="flowchart TD;A-->B" />)
    await screen.findByRole('img')
    unmount()
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:mermaid-test')
  })

  it('卸载时若渲染仍在进行，signal 被 abort', async () => {
    let capturedSignal!: AbortSignal
    renderer.mockImplementation((_s, _t, signal) => {
      capturedSignal = signal
      return new Promise(() => {}) // never resolves
    })
    const { unmount } = render(<MermaidDiagram source="slow" />)
    await waitFor(() => expect(capturedSignal).toBeDefined())
    expect(capturedSignal.aborted).toBe(false)
    unmount()
    expect(capturedSignal.aborted).toBe(true)
  })

  it('StrictMode 双重挂载：第一次 effect 的 signal 被 abort，最终仍渲染出 img', async () => {
    const { unmount } = render(
      <StrictMode><MermaidDiagram source="flowchart TD;A-->B" /></StrictMode>
    )
    await screen.findByRole('img')
    // StrictMode 执行两轮 effect；第一轮的 signal 应已 abort
    expect(renderer.mock.calls[0][2].aborted).toBe(true)
    // Blob URL 只创建一次（第二轮成功）
    expect(URL.createObjectURL).toHaveBeenCalledTimes(1)
    unmount()
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:mermaid-test')
  })
})

// ---------------------------------------------------------------------------
// 7. 安全边界（结构层面）
// ---------------------------------------------------------------------------
describe('MermaidDiagram 安全边界', () => {
  it('SVG 通过 img src 展示，不内联到 DOM', async () => {
    render(<MermaidDiagram source="flowchart TD;A-->B" />)
    await screen.findByRole('img')
    // 容器中没有 <svg> 元素
    expect(document.querySelector('svg')).toBeNull()
    // img 指向 blob URL，不是 data: URI 注入
    expect(screen.getByRole('img').getAttribute('src')).toMatch(/^blob:/)
  })

  it('renderer 返回含事件属性的 SVG，仍只通过 img 展示，不执行', async () => {
    renderer.mockResolvedValue('<svg xmlns="http://www.w3.org/2000/svg"><rect onclick="window.__xss=1"/></svg>')
    render(<MermaidDiagram source="xss" />)
    await screen.findByRole('img')
    // 没有任何 onclick 属性在 DOM 中执行
    expect((window as unknown as Record<string, unknown>).__xss).toBeUndefined()
    expect(document.querySelector('[onclick]')).toBeNull()
  })

  it('renderMermaid 由 lib/mermaid 提供，组件不直接操作 iframe', () => {
    // 确认 MermaidDiagram 把 SVG 生成完全委托给 renderMermaid，
    // 不自己创建 iframe（DOM 中不应有未授权的 iframe）
    render(<MermaidDiagram source="flowchart TD;A-->B" streaming />)
    // streaming 时不调用 renderer，DOM 中不应有任何 iframe
    expect(document.querySelectorAll('iframe')).toHaveLength(0)
  })

  it('img 有描述性 alt，可由辅助技术读出内容', async () => {
    render(<MermaidDiagram source="flowchart TD;A-->B" />)
    const img = await screen.findByRole('img')
    expect(img.getAttribute('alt')).toMatch(/Mermaid/)
  })
})
