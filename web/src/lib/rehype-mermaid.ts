import type { Root, Element } from 'hast'

// Capture text before highlight splits code into spans. Only fenced blocks
// qualify; inline code never reaches this branch.
export function rehypeMermaid() {
  return (tree: Root) => {
    function visit(node: Root | Element) {
      if (node.type === 'element' && node.tagName === 'pre') {
        const code = node.children[0]
        if (code?.type === 'element' && code.tagName === 'code' &&
          Array.isArray(code.properties.className) && code.properties.className.includes('language-mermaid')) {
          node.properties['data-mermaid-source'] = code.children
            .filter((child) => child.type === 'text').map((child) => child.value).join('')
        }
      }
      for (const child of node.children) {
        if (child.type === 'element') visit(child)
      }
    }
    visit(tree)
  }
}
