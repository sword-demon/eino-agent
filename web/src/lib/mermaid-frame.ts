export {}
// Keep the large diagram engine lazy even inside the isolated render realm.

// This module runs only in the opaque-origin sandbox iframe, never in the app.
let claimed = false
window.addEventListener('message', async (event: MessageEvent) => {
  const { type, id, source, theme } = event.data ?? {}
  if (claimed || event.source !== parent || type !== 'render' ||
    typeof id !== 'string' || !/^eino-agent-mermaid-\d+$/.test(id) ||
    typeof source !== 'string' || !source.trim() || source.length > 20000 ||
    (theme !== 'dark' && theme !== 'default')) return
  claimed = true
  const host = document.createElement('div')
  document.body.append(host)
  try {
    // Diagram-local directives/frontmatter can override nested options beyond
    // secure's top-level keys. Do not accept configuration from model text.
    if (source.includes('%%{') || /^\s*---(?:\r?\n|$)/.test(source)) {
      throw new Error('不支持图内配置')
    }
    const { default: mermaid } = await import('mermaid')
    mermaid.initialize({
      startOnLoad: false, securityLevel: 'strict', suppressErrorRendering: true,
      htmlLabels: false, theme: 'base',
      themeVariables: theme === 'dark'
        ? { darkMode: true, background: '#202427', primaryColor: '#1e2f2c', primaryTextColor: '#e5e7e9', primaryBorderColor: '#5fc4ad', lineColor: '#98a0a7', secondaryColor: '#22262a', tertiaryColor: '#1c1f21' }
        : { background: '#f3f3ef', primaryColor: '#e2efeb', primaryTextColor: '#1b1d1f', primaryBorderColor: '#0f6d5f', lineColor: '#6a6f75', secondaryColor: '#f1f1ee', tertiaryColor: '#ffffff' },
      maxTextSize: 20000, maxEdges: 200,
      secure: [...new Set([...(mermaid.mermaidAPI.defaultConfig.secure ?? []),
        'securityLevel', 'startOnLoad', 'suppressErrorRendering', 'htmlLabels',
        'maxTextSize', 'maxEdges', 'secure', 'theme', 'themeVariables', 'themeCSS', 'fontFamily'])],
    })
    const result = await mermaid.render(id, source, host)
    // Mermaid emits width="100%" for inline use; images need intrinsic size
    // or browsers fall back to 300x150 and shrink tall sequence diagrams.
    const svg = new DOMParser().parseFromString(result.svg, 'image/svg+xml').documentElement
    const box = svg.getAttribute('viewBox')?.split(/[\s,]+/).map(Number)
    if (box?.length === 4 && box.every(Number.isFinite) && box[2] > 0 && box[3] > 0) {
      svg.setAttribute('width', String(Math.ceil(box[2])))
      svg.setAttribute('height', String(Math.ceil(box[3])))
    }
parent.postMessage({ type: 'result', id, svg: new XMLSerializer().serializeToString(svg) }, '*')
  } catch {
parent.postMessage({ type: 'error', id, error: '图表语法或渲染失败，请检查源码。' }, '*')
  } finally {
    host.remove()
  }
})
parent.postMessage({ type: 'ready' }, '*')
