// Shared fixtures: an SSE body whose chunks the test controls, plus a fetch
// stub that routes by URL. Keeping them here keeps the tests about behaviour.

export function sseFrame(payload: unknown, eventName?: string): string {
  const name = eventName ?? String((payload as { type?: string }).type ?? 'message')
  return `event: ${name}\ndata: ${JSON.stringify(payload)}\n\n`
}

export function streamResponse(chunks: string[]): Response {
  const encoder = new TextEncoder()
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk))
      controller.close()
    },
  })
  return new Response(stream, {
    status: 200,
    headers: { 'Content-Type': 'text/event-stream' },
  })
}

// openStreamResponse keeps the body open after the first chunks, simulating a
// turn that is still streaming. Aborting the request errors the reader, the
// same way a cancelled fetch does in a browser.
export function openStreamResponse(chunks: string[], signal?: AbortSignal): Response {
  const encoder = new TextEncoder()
  const stream = new ReadableStream<Uint8Array>({
    start(controller) {
      for (const chunk of chunks) controller.enqueue(encoder.encode(chunk))
      signal?.addEventListener('abort', () => {
        try {
          controller.error(new DOMException('Aborted', 'AbortError'))
        } catch {
          // The stream was already closed by the test.
        }
      })
    },
  })
  return new Response(stream, {
    status: 200,
    headers: { 'Content-Type': 'text/event-stream' },
  })
}

export function jsonResponse(body: unknown, headers: Record<string, string> = {}): Response {
  return new Response(JSON.stringify(body), {
    status: 200,
    headers: { 'Content-Type': 'application/json', ...headers },
  })
}

export function envelope(data: unknown): { code: number; message: string; data: unknown; trace_id: string } {
  return { code: 0, message: 'ok', data, trace_id: 'trace-test' }
}

export function errorEnvelope(code: number, message: string, extra: Record<string, unknown> = {}) {
  return { code, message, data: extra.data ?? null, trace_id: 'trace-error' }
}

export interface FetchRoute {
  match: (url: string, init?: RequestInit) => boolean
  respond: (url: string, init?: RequestInit) => Response | Promise<Response>
}

// installFetch replaces global fetch with a router. Unmatched calls throw so a
// forgotten route fails loudly instead of hitting the network.
export function installFetch(routes: FetchRoute[]): { calls: Array<{ url: string; init?: RequestInit }> } {
  const calls: Array<{ url: string; init?: RequestInit }> = []
  const fetchMock = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = typeof input === 'string' ? input : input instanceof URL ? input.toString() : input.url
    calls.push({ url, init })
    const route = routes.find((candidate) => candidate.match(url, init))
    if (!route) throw new Error(`unexpected fetch: ${init?.method ?? 'GET'} ${url}`)
    return route.respond(url, init)
  }
  globalThis.fetch = fetchMock as typeof fetch
  return { calls }
}

export function requestBody(init?: RequestInit): Record<string, unknown> {
  return init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : {}
}