let sequence = 0
let queue: Promise<unknown> = Promise.resolve()

// Each job owns an opaque-origin iframe. Even Mermaid's intermediate layout
// DOM cannot access the app, cookies, localStorage or authenticated fetches.
export function renderMermaid(source: string, theme: 'dark' | 'default', signal: AbortSignal): Promise<string> {
  const id = `eino-agent-mermaid-${++sequence}`
  const task = queue.then(() => {
    if (signal.aborted) throw new DOMException('已取消', 'AbortError')
    if (!source.trim()) throw new Error('图表源码为空。')
    if (source.length > 20000) throw new Error('图表超过 20000 字符限制。')
    return new Promise<string>((resolve, reject) => {
      const frame = document.createElement('iframe')
      frame.dataset.mermaidHost = id
      frame.title = '隔离图表渲染宿主'
      frame.setAttribute('sandbox', 'allow-scripts')
      frame.setAttribute('aria-hidden', 'true')
      frame.style.cssText = 'position:fixed;left:-10000px;top:0;width:1200px;height:800px;border:0;'
      let ready = false
      let settled = false
      const timeout = window.setTimeout(() => finish(new Error('图表渲染超时，请检查源码。')), 15000)
      function cleanup() {
        window.clearTimeout(timeout)
        window.removeEventListener('message', receive)
        signal.removeEventListener('abort', abort)
        frame.remove()
      }
      function finish(error?: Error, svg?: string) {
        if (settled) return
        settled = true
        cleanup()
        if (error) reject(error)
        else resolve(svg ?? '')
      }
      function abort() { finish(new DOMException('已取消', 'AbortError')) }
      function receive(event: MessageEvent) {
        if (event.source !== frame.contentWindow) return
        if (event.data?.type === 'ready' && !ready) {
          ready = true
          frame.contentWindow?.postMessage({ type: 'render', id, source, theme }, '*')
        } else if (ready && event.data?.id === id) {
          if (event.data.type === 'result' && typeof event.data.svg === 'string') finish(undefined, event.data.svg)
          else if (event.data.type === 'error') finish(new Error('图表语法或渲染失败，请检查源码。'))
        }
      }
      window.addEventListener('message', receive)
      signal.addEventListener('abort', abort, { once: true })
      frame.src = new URL('mermaid.html', document.baseURI).href
      document.body.append(frame)
    })
  })
  queue = task.catch(() => {})
  return task
}
