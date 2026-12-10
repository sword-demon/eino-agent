import { isValidElement, type ReactNode } from 'react'
import ReactMarkdown from 'react-markdown'
import remarkGfm from 'remark-gfm'
import rehypeHighlight from 'rehype-highlight'
import { rehypeMermaid } from '../lib/rehype-mermaid'
import { MermaidDiagram } from './MermaidDiagram'

// Markdown renders assistant answers: GFM tables/lists, fenced code with
// language labels, and links that open in a new tab. Raw HTML stays off (the
// react-markdown default): the model output is untrusted text.
export function Markdown({ children, streaming = false }: { children: string; streaming?: boolean }) {
  return (
    <div className="markdown">
      <ReactMarkdown
        remarkPlugins={[remarkGfm]}
        rehypePlugins={[rehypeMermaid, [rehypeHighlight, { plainText: ['mermaid'] }]]}
        components={{
          a: ({ node: _node, ...props }) => <a {...props} target="_blank" rel="noopener noreferrer" />,
          pre: ({ node, children, ...props }) => typeof node?.properties['data-mermaid-source'] === 'string' ? (
            <MermaidDiagram source={node.properties['data-mermaid-source']} streaming={streaming} />
          ) : (
            <div className="code-block">
              {codeLanguage(children) && <span className="code-lang">{codeLanguage(children)}</span>}
              <pre {...props}>{children}</pre>
            </div>
          ),
        }}
      >
        {children}
      </ReactMarkdown>
    </div>
  )
}

function codeLanguage(children: ReactNode): string | null {
  const first = Array.isArray(children) ? children[0] : children
  if (!isValidElement<{ className?: string }>(first)) return null
  const match = /language-([\w+#.-]+)/.exec(first.props.className ?? '')
  return match ? match[1] : null
}