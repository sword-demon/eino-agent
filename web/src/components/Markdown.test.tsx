import { act, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { StrictMode } from 'react'
import { Markdown } from './Markdown'
import { renderMermaid } from '../lib/mermaid'
vi.mock('../lib/mermaid', () => ({ renderMermaid: vi.fn() }))
const renderer = vi.mocked(renderMermaid)
beforeEach(() => {
  renderer.mockReset().mockResolvedValue('<svg xmlns="http://www.w3.org/2000/svg"/>')
  URL.createObjectURL = vi.fn(() => 'blob:test')
  URL.revokeObjectURL = vi.fn()
})
describe('Markdown Mermaid 管线', () => {
  it('在高亮之前保留源码、换行和特殊字符，普通代码/GFM不回归', async () => {
    const source = 'flowchart TD\n A["中文 & <标签>"] --> B'
    const { container } = render(<Markdown>{'```mermaid\n' + source + '\n```\n\n```js\nconst n = 1\n```\n\n`mermaid`\n\n|键|值|\n|-|-|\n|A|B|'}</Markdown>)
    await screen.findByRole('img')
    expect(renderer.mock.calls[0][0]).toBe(source + '\n')
    expect(container.querySelector('.hljs-keyword')).not.toBeNull()
    expect(container.querySelector('table')).not.toBeNull()
    expect(screen.getByText('mermaid')).toBeInTheDocument()
  })
  it('流式中围栏闭合与否都不渲染，完成后才调用', async () => {
    const { rerender } = render(<Markdown streaming>{'```mermaid\nflowchart TD\nA-->B'}</Markdown>)
    expect(renderer).not.toHaveBeenCalled()
    rerender(<Markdown streaming>{'```mermaid\nflowchart TD\nA-->B\n```'}</Markdown>)
    expect(renderer).not.toHaveBeenCalled()
    rerender(<Markdown>{'```mermaid\nflowchart TD\nA-->B\n```'}</Markdown>)
    await screen.findByRole('img')
    expect(renderer).toHaveBeenCalledTimes(1)
  })
  it.each(['图表语法失败', '动态导入失败'])('失败时中文提示与源码可见：%s', async (message) => {
    renderer.mockRejectedValue(new Error(message))
    render(<Markdown>{'```mermaid\n坏图\n```'}</Markdown>)
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('图表渲染失败'))
    expect(screen.getByText('坏图')).toBeInTheDocument()
    expect(screen.queryByRole('img')).toBeNull()
  })
  it('StrictMode 重挂载取消旧任务且卸载撤销图片', async () => {
    const { unmount } = render(<StrictMode><Markdown>{'```mermaid\nflowchart TD;A-->B\n```'}</Markdown></StrictMode>)
    await screen.findByRole('img')
    expect(renderer.mock.calls[0][2].aborted).toBe(true)
    expect(URL.createObjectURL).toHaveBeenCalledTimes(1)
    unmount()
    expect(renderer.mock.calls.at(-1)?.[2].aborted).toBe(true)
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:test')
  })
  it('主题变化重新渲染并撤销上一张图的 URL', async () => {
    const media = new EventTarget()
    Object.assign(media, { matches: false })
    vi.stubGlobal('matchMedia', () => media)
    const { unmount } = render(<Markdown>{'```mermaid\nflowchart TD;A-->B\n```'}</Markdown>)
    await screen.findByRole('img')
    Object.assign(media, { matches: true })
    await act(async () => { media.dispatchEvent(new Event('change')) })
    await waitFor(() => expect(renderer).toHaveBeenLastCalledWith(expect.any(String), 'dark', expect.any(AbortSignal)))
    expect(URL.revokeObjectURL).toHaveBeenCalled()
    unmount()
    vi.unstubAllGlobals()
  })
  it('旧源码晚返回不覆盖新图，替换与卸载撤销 URL', async () => {
    let oldResolve!: (value: string) => void
    renderer.mockImplementationOnce(() => new Promise((resolve) => { oldResolve = resolve }))
    const { rerender, unmount } = render(<Markdown>{'```mermaid\n旧图\n```'}</Markdown>)
    rerender(<Markdown>{'```mermaid\n新图\n```'}</Markdown>)
    await screen.findByRole('img')
    oldResolve('<svg>旧图</svg>')
    await Promise.resolve()
    expect(URL.createObjectURL).toHaveBeenCalledTimes(1)
    unmount()
    expect(URL.revokeObjectURL).toHaveBeenCalledWith('blob:test')
  })
})
