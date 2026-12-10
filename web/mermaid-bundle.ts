import { build, type Plugin } from 'vite'
import { fileURLToPath } from 'node:url'

// A single classic script needs no CORS in an opaque-origin iframe. Never
// expose Vite's module graph, source filesystem or proxy responses to null.
export function mermaidBundle(): Plugin {
  let script: string
  async function bundle() {
    if (script) return script
    const result = await build({
      configFile: false, logLevel: 'error',
      build: {
        write: false, minify: true,
        lib: { entry: fileURLToPath(new URL('./src/lib/mermaid-frame.ts', import.meta.url)), name: 'EinoMermaidFrame', formats: ['iife'] },
        rolldownOptions: { output: { inlineDynamicImports: true } },
      },
    })
    const built = Array.isArray(result) ? result[0] : result
    if (!('output' in built)) throw new Error('沙箱 bundle 未生成')
    const output = built.output
    script = output.filter((item) => item.type === 'chunk').map((item) => item.code).join('\n')
    return script
  }
  return {
    name: 'eino-mermaid-static-bundle',
    configureServer(server) {
      server.middlewares.use('/mermaid-sandbox.js', async (req, res, next) => {
        if (req.url !== '/' && req.url !== '') return next()
        try {
          res.setHeader('Content-Type', 'application/javascript')
          res.end(await bundle())
        } catch (error) { next(error) }
      })
    },
    async generateBundle() {
      this.emitFile({ type: 'asset', fileName: 'mermaid-sandbox.js', source: await bundle() })
    },
  }
}
