import { useEffect, useState } from 'react'
import { renderMermaid } from '../lib/mermaid'

export function MermaidDiagram({ source, streaming = false }: { source: string; streaming?: boolean }) {
  const [theme, setTheme] = useState<'dark' | 'default'>(() =>
    window.matchMedia?.('(prefers-color-scheme: dark)').matches ? 'dark' : 'default')
  const [result, setResult] = useState<{ source: string; theme: string; url?: string; error?: string } | null>(null)

  useEffect(() => {
    const media = window.matchMedia?.('(prefers-color-scheme: dark)')
    if (!media) return
    const change = () => setTheme(media.matches ? 'dark' : 'default')
    media.addEventListener('change', change)
    return () => media.removeEventListener('change', change)
  }, [])

  useEffect(() => {
    if (streaming) return
    const controller = new AbortController()
    let url: string | undefined
    renderMermaid(source, theme, controller.signal).then((svg) => {
      if (controller.signal.aborted) return
      url = URL.createObjectURL(new Blob([svg], { type: 'image/svg+xml' }))
      setResult({ source, theme, url })
    }).catch((error: unknown) => {
      if (!controller.signal.aborted) {
        setResult({ source, theme, error: error instanceof Error ? error.message : '图表渲染失败。' })
      }
    })
    return () => {
      controller.abort()
      if (url) URL.revokeObjectURL(url)
    }
  }, [source, theme, streaming])

  const current = !streaming && result?.source === source && result.theme === theme ? result : null
  return (
    <figure className="mermaid-diagram">
      {current?.url ? (
        <div className="mermaid-scroll"><img src={current.url} alt="Mermaid 图表；可展开下方源码查看结构与文字" /></div>
      ) : (
        <p className="mono" role="status">{streaming ? '图表源码（回答完成后渲染）' : current?.error ? `图表渲染失败：${current.error}` : '正在渲染图表…'}</p>
      )}
      {current?.url ? (
        <details><summary className="mono">查看 Mermaid 源码</summary><pre><code>{source}</code></pre></details>
      ) : <pre><code>{source}</code></pre>}
    </figure>
  )
}
