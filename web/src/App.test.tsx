import { describe, expect, it } from 'vitest'
import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { App } from './App'
import { envelope, errorEnvelope, installFetch, jsonResponse, openStreamResponse, sseFrame, streamResponse } from './test/fixtures'
import type { FetchRoute } from './test/fixtures'

const session = {
  id: 's1',
  title: '分析仓库',
  project_path: '',
  created_at: '2026-12-10T08:00:00+08:00',
  updated_at: new Date().toISOString(),
}

const sessionB = {
  id: 's2',
  title: '会话 B',
  project_path: '',
  created_at: '2026-12-10T07:00:00+08:00',
  updated_at: '2026-12-09T07:00:00+08:00',
}

function sessionsRoute(items = [session]): FetchRoute {
  return {
    match: (url, init) => url.startsWith('/api/sessions?') && (init?.method ?? 'GET') === 'GET',
    respond: () => jsonResponse(envelope({ items, has_more: false, next_offset: items.length })),
  }
}

function messagesRoute(items: unknown[] = []): FetchRoute {
  return {
    match: (url, init) => /\/messages\?/.test(url) && (init?.method ?? 'GET') === 'GET',
    respond: () => jsonResponse(envelope({ items, has_more: false, next_offset: items.length })),
  }
}

function renderApp(routes: FetchRoute[]) {
  const log = installFetch(routes)
  render(<App />)
  return log
}

function chatBodies(log: { calls: Array<{ url: string; init?: RequestInit }> }) {
  return log.calls
    .filter((call) => call.url === '/api/chat/stream' || call.url === '/api/chat/resume')
    .map((call) => ({ url: call.url, body: JSON.parse(String(call.init?.body)) as Record<string, unknown> }))
}

describe('App streaming', () => {
  it('appends delta frames and lands the message on done', async () => {
    const log = renderApp([
      sessionsRoute(),
      {
        match: (url, init) => url === '/api/chat/stream' && init?.method === 'POST',
        respond: () =>
          streamResponse([
            sseFrame({ type: 'ready', status: 'connected', session_id: '' }),
            sseFrame({ type: 'session', session_id: 's9', title: '新标题' }),
            sseFrame({ type: 'progress', stage: 'run', message: '正在生成回复' }),
            sseFrame({ type: 'delta', content: '第一段' }),
            sseFrame({ type: 'delta', content: '，第二段' }),
            sseFrame({ type: 'done', session_id: 's9', message_id: 'msg-9' }),
          ]),
      },
    ])

    const input = await screen.findByLabelText('消息输入')
    await userEvent.type(input, '你好{Enter}')

    expect(await screen.findByText('第一段，第二段')).toBeInTheDocument()
    expect(screen.getByText('你好')).toBeInTheDocument()
    expect(chatBodies(log)).toEqual([{ url: '/api/chat/stream', body: { content: '你好' } }])
    // The turn is over: the input is usable again.
    expect(await screen.findByLabelText('消息输入')).toBeEnabled()
  })

  it('surfaces an SSE error event instead of swallowing it', async () => {
    renderApp([
      sessionsRoute(),
      {
        match: (url, init) => url === '/api/chat/stream' && init?.method === 'POST',
        respond: () =>
          streamResponse([
            sseFrame({ type: 'ready', status: 'connected' }),
            sseFrame({ type: 'delta', content: '半句' }),
            sseFrame({ type: 'error', code: 500, message: 'internal server error' }),
          ]),
      },
    ])

    await userEvent.type(await screen.findByLabelText('消息输入'), '你好{Enter}')
    const alert = await screen.findByRole('alert')
    expect(alert).toHaveTextContent('[500] internal server error')
  })

  it('disables sending while a rate limit cools down', async () => {
    renderApp([
      sessionsRoute(),
      {
        match: (url, init) => url === '/api/chat/stream' && init?.method === 'POST',
        respond: () => jsonResponse(errorEnvelope(429, 'rate limit exceeded'), { 'Retry-After': '5' }),
      },
    ])

    await userEvent.type(await screen.findByLabelText('消息输入'), '你好{Enter}')
    expect(await screen.findByText(/已被限流，\d+ 秒后可再次发送/)).toBeInTheDocument()
    expect(screen.getByLabelText('消息输入')).toBeDisabled()
  })
})

describe('App session switching', () => {
  it('aborts the in-flight stream so its deltas cannot land in the new session', async () => {
    const signals: Array<AbortSignal | undefined> = []
    renderApp([
      sessionsRoute([session, sessionB]),
      {
        match: (url) => /\/messages\?/.test(url),
        respond: (url) =>
          jsonResponse(
            envelope(
              url.includes('s2')
                ? {
                    items: [
                      {
                        id: 'm2',
                        role: 'user',
                        content: '第二个会话的消息',
                        render_events: null,
                        created_at: '2026-12-10T07:00:00+08:00',
                      },
                    ],
                    has_more: false,
                    next_offset: 1,
                  }
                : { items: [], has_more: false, next_offset: 0 },
            ),
          ),
      },
      {
        match: (url, init) => url === '/api/chat/stream' && init?.method === 'POST',
        respond: (_url, init) => {
          signals.push(init?.signal ?? undefined)
          return openStreamResponse(
            [
              sseFrame({ type: 'session', session_id: 's1', title: '分析仓库' }),
              sseFrame({ type: 'delta', content: '半截回答' }),
            ],
            init?.signal ?? undefined,
          )
        },
      },
    ])

    await userEvent.type(await screen.findByLabelText('消息输入'), '开始{Enter}')
    expect(await screen.findByText('半截回答')).toBeInTheDocument()

    await userEvent.click(screen.getByText('会话 B'))

    expect(await screen.findByText('第二个会话的消息')).toBeInTheDocument()
    expect(signals[0]?.aborted).toBe(true)
    expect(screen.queryByText('半截回答')).not.toBeInTheDocument()
    expect(screen.getByText('已取消，本轮未落库')).toBeInTheDocument()
  })

  it('stops the stream when the cancel button is used and says so', async () => {
    renderApp([
      sessionsRoute(),
      {
        match: (url, init) => url === '/api/chat/stream' && init?.method === 'POST',
        respond: (_url, init) =>
          openStreamResponse(
            [
              sseFrame({ type: 'session', session_id: 's1', title: '分析仓库' }),
              sseFrame({ type: 'delta', content: '被取消的内容' }),
            ],
            init?.signal ?? undefined,
          ),
      },
    ])

    await userEvent.type(await screen.findByLabelText('消息输入'), '开始{Enter}')
    expect(await screen.findByText('被取消的内容')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: '取消' }))

    expect(await screen.findByText('已取消，本轮未落库')).toBeInTheDocument()
    expect(screen.queryByText('被取消的内容')).not.toBeInTheDocument()
    expect(await screen.findByLabelText('消息输入')).toBeEnabled()
  })
})

describe('App history', () => {
  it('replays only progress/observe/tool events from render_events', async () => {
    renderApp([
      sessionsRoute(),
      messagesRoute([
        {
          id: 'm1',
          role: 'user',
          content: '分析仓库',
          render_events: null,
          created_at: '2026-12-10T08:00:00+08:00',
        },
        {
          id: 'm2',
          role: 'assistant',
          content: '## 概览',
          created_at: '2026-12-10T08:00:05+08:00',
          render_events: [
            { type: 'ready', status: 'connected' },
            { type: 'session', session_id: 's1', title: '分析仓库' },
            { type: 'progress', stage: 'run', message: '正在生成回复' },
            { type: 'observe', agent_name: 'repo_analyzer', message: '读取了 12 个文件' },
            { type: 'tool_call', name: 'terminal_exec' },
            { type: 'done', message_id: 'm2' },
          ],
        },
      ]),
    ])

    await userEvent.click(await screen.findByText('分析仓库'))

    expect(await screen.findByText(/运行记录 3 步/)).toBeInTheDocument()
    expect(screen.getByText('run · 正在生成回复')).toBeInTheDocument()
    expect(screen.getByText('repo_analyzer: 读取了 12 个文件')).toBeInTheDocument()
    expect(screen.getByText('→ terminal_exec')).toBeInTheDocument()
    expect(screen.queryByText(/connected/)).not.toBeInTheDocument()
  })
})

describe('App approval', () => {
  it('resumes an interrupt with the clicked decision and shows the answer', async () => {
    let streamCalls = 0
    const log = renderApp([
      sessionsRoute(),
      {
        match: (url, init) =>
          (url === '/api/chat/stream' || url === '/api/chat/resume') && init?.method === 'POST',
        respond: () => {
          streamCalls += 1
          if (streamCalls === 1) {
            return streamResponse([
              sseFrame({ type: 'ready', status: 'connected' }),
              sseFrame({ type: 'session', session_id: 's1', title: '分析仓库' }),
              sseFrame({ type: 'delta', content: '需要执行命令。' }),
              sseFrame({
                type: 'interrupt',
                approval_id: 'ap-1',
                checkpoint_id: 'cp-1',
                interrupt_id: 'it-1',
                tool_name: 'terminal_exec',
                arguments: '{"command":"rm -rf marker.txt"}',
                reason: '命令具有破坏性',
              }),
            ])
          }
          return streamResponse([
            sseFrame({ type: 'ready', status: 'connected' }),
            sseFrame({ type: 'session', session_id: 's1', title: '分析仓库' }),
            sseFrame({ type: 'progress', stage: 'resume', message: '继续执行' }),
            sseFrame({ type: 'delta', content: '已批准执行。' }),
            sseFrame({ type: 'done', session_id: 's1', message_id: 'm2' }),
          ])
        },
      },
    ])

    await userEvent.type(await screen.findByLabelText('消息输入'), '删掉 marker{Enter}')

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('terminal_exec')).toBeInTheDocument()
    expect(within(dialog).getByText('命令具有破坏性')).toBeInTheDocument()
    expect(within(dialog).getByLabelText('工具参数')).toHaveTextContent('"command": "rm -rf marker.txt"')

    await userEvent.click(within(dialog).getByRole('button', { name: '批准执行' }))

    expect(await screen.findByText('已批准执行。')).toBeInTheDocument()
    expect(screen.queryByRole('dialog')).not.toBeInTheDocument()
    expect(chatBodies(log)[1]).toEqual({
      url: '/api/chat/resume',
      body: { session_id: 's1', approval_id: 'ap-1', decision: 'approve' },
    })
  })

  it('keeps the dialog open with a readable failure when resume is rejected', async () => {
    let streamCalls = 0
    renderApp([
      sessionsRoute(),
      {
        match: (url, init) =>
          (url === '/api/chat/stream' || url === '/api/chat/resume') && init?.method === 'POST',
        respond: () => {
          streamCalls += 1
          if (streamCalls === 1) {
            return streamResponse([
              sseFrame({ type: 'ready', status: 'connected' }),
              sseFrame({ type: 'session', session_id: 's1', title: '分析仓库' }),
              sseFrame({ type: 'interrupt', approval_id: 'ap-1', tool_name: 'terminal_exec', reason: '危险' }),
            ])
          }
          return jsonResponse(errorEnvelope(400, 'approval is no longer pending'))
        },
      },
    ])

    await userEvent.type(await screen.findByLabelText('消息输入'), '删掉 marker{Enter}')
    const dialog = await screen.findByRole('dialog')
    await userEvent.click(within(dialog).getByRole('button', { name: '拒绝' }))

    const failed = await screen.findByRole('dialog')
    expect(within(failed).getByText('[400] approval is no longer pending')).toBeInTheDocument()
    // The approval is single-use: no second decision button is offered.
    expect(within(failed).queryByRole('button', { name: '拒绝' })).not.toBeInTheDocument()
    expect(within(failed).getByRole('button', { name: '关闭' })).toBeEnabled()
  })
})

describe('App auth', () => {
  it('prompts for a token on 401, saves it and retries the same action', async () => {
    let streamCalls = 0
    const log = renderApp([
      sessionsRoute(),
      {
        match: (url, init) => url === '/api/chat/stream' && init?.method === 'POST',
        respond: () => {
          streamCalls += 1
          if (streamCalls === 1) {
            return jsonResponse(errorEnvelope(401, 'authentication required'))
          }
          return streamResponse([
            sseFrame({ type: 'ready', status: 'connected' }),
            sseFrame({ type: 'session', session_id: 's1', title: '分析仓库' }),
            sseFrame({ type: 'delta', content: '令牌生效了。' }),
            sseFrame({ type: 'done', session_id: 's1', message_id: 'm2' }),
          ])
        },
      },
    ])

    await userEvent.type(await screen.findByLabelText('消息输入'), '你好{Enter}')

    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText('需要 Bearer 令牌')).toBeInTheDocument()
    await userEvent.type(within(dialog).getByLabelText('Bearer 令牌'), 'jwt-abc')
    await userEvent.click(within(dialog).getByRole('button', { name: '保存并重试' }))

    expect(await screen.findByText('令牌生效了。')).toBeInTheDocument()
    const streamPosts = log.calls.filter((call) => call.url === '/api/chat/stream')
    expect(streamPosts).toHaveLength(2)
    expect(new Headers(streamPosts[1].init?.headers).get('Authorization')).toBe('Bearer jwt-abc')
    expect(window.localStorage.getItem('eino-agent.token')).toBe('jwt-abc')
  })
})