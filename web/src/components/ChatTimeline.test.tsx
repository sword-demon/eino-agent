/**
 * Tests for:
 *  - ToolTimeline: live streaming tool events, history replay, call/result pairing
 *  - UsagePanel: renders usage & cost, hides when absent, handles unpriced
 */
import { act, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it } from 'vitest'
import { ChatTimeline, UsagePanel, type LiveTurn } from './ChatTimeline'
import type { MessageItem, Usage, Cost, ReplayEvent } from '../api/types'
import { App } from '../App'
import {
  envelope, installFetch, jsonResponse, openStreamResponse, sseFrame, streamResponse, type FetchRoute,
} from '../test/fixtures'

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

const noUsage = {} as MessageItem
function makeMessage(overrides: Partial<MessageItem> = {}): MessageItem {
  return {
    id: 'm1', role: 'assistant', content: '回答内容',
    render_events: null, created_at: '2026-01-01T00:00:00Z', ...overrides,
  }
}

function emptyLive(overrides: Partial<LiveTurn> = {}): LiveTurn {
  return { content: '', status: null, events: [], ...overrides }
}

const sessionsRoute: FetchRoute = {
  match: (url, init) => url.startsWith('/api/sessions?') && (init?.method ?? 'GET') === 'GET',
  respond: () => jsonResponse(envelope({ items: [], has_more: false, next_offset: 0 })),
}

function renderApp(routes: FetchRoute[]) {
  const log = installFetch(routes)
  render(<App />)
  return log
}

// ---------------------------------------------------------------------------
// 1. Tool timeline in live streaming
// ---------------------------------------------------------------------------
describe('LiveActivity — 流式工具事件', () => {
  it('live.events 中的 tool_call 在 live 气泡里即时可见', () => {
    const liveWithEvents: LiveTurn = {
      content: '正在分析…',
      status: '调用工具 terminal_exec',
      events: [
        { type: 'tool_call', call_id: 'c1', name: 'terminal_exec', arguments: '{}' },
      ],
    }
    render(<ChatTimeline messages={[]} live={liveWithEvents} historyTruncated={false} />)
    expect(screen.getByText(/运行记录 1 步/)).toBeInTheDocument()
    expect(screen.getByText(/terminal_exec/)).toBeInTheDocument()
  })

  it('流式中多个 tool_call + tool_result 均展示', () => {
    const liveWithEvents: LiveTurn = {
      content: '',
      status: null,
      events: [
        { type: 'tool_call', call_id: 'c2', name: 'project_scan', arguments: '{}' },
        { type: 'tool_result', call_id: 'c2', name: 'project_scan', result: 'ok', duration_ms: 80 },
        { type: 'tool_call', call_id: 'c3', name: 'read_files', arguments: '{}' },
      ],
    }
    render(<ChatTimeline messages={[]} live={liveWithEvents} historyTruncated={false} />)
    expect(screen.getByText(/运行记录 3 步/)).toBeInTheDocument()
    expect(screen.getByText(/project_scan/)).toBeInTheDocument()
    expect(screen.getByText(/read_files/)).toBeInTheDocument()
  })

  it('App 流式 tool_call 事件触发 live 气泡实时更新', async () => {
    renderApp([
      sessionsRoute,
      {
        match: (url, init) => url === '/api/chat/stream' && init?.method === 'POST',
        respond: (_url, init) => openStreamResponse(
          [
            sseFrame({ type: 'ready', status: 'connected' }),
            sseFrame({ type: 'session', session_id: 's1', title: '测试' }),
            sseFrame({ type: 'tool_call', call_id: 'c4', name: 'http_request', arguments: '{}' }),
          ],
          init?.signal ?? undefined,
        ),
      },
    ])
    await userEvent.type(await screen.findByLabelText('消息输入'), 'go{Enter}')
    await screen.findByText(/运行记录/)
    // The tool row has aria-label containing the tool name
    expect(screen.getByLabelText(/http_request/)).toBeInTheDocument()
  })
})

// ---------------------------------------------------------------------------
// 2. ToolTimeline: history replay from render_events
// ---------------------------------------------------------------------------
describe('Activity — 历史工具时间线', () => {
  it('call/result 配对合并成一行并展示 duration', async () => {
    const events: ReplayEvent[] = [
      { type: 'tool_call', call_id: 'c3', name: 'read_files', arguments: '{}' },
      { type: 'tool_result', call_id: 'c3', name: 'read_files', result: 'content', duration_ms: 120 },
    ]
    render(<ChatTimeline messages={[makeMessage({ render_events: events })]} live={null} historyTruncated={false} />)
    await userEvent.click(screen.getByText(/运行记录/))
    // Should see the tool name and duration in one row
    expect(screen.getByLabelText(/read_files/)).toBeInTheDocument()
    expect(screen.getByText(/120\s*ms/)).toBeInTheDocument()
  })

  it('失败的 tool_result 显示错误文案', async () => {
    const events: ReplayEvent[] = [
      { type: 'tool_call', call_id: 'c4', name: 'terminal_exec', arguments: '{}' },
      { type: 'tool_result', call_id: 'c4', name: 'terminal_exec', error: '命令失败', duration_ms: 5 },
    ]
    render(<ChatTimeline messages={[makeMessage({ render_events: events })]} live={null} historyTruncated={false} />)
    await userEvent.click(screen.getByText(/运行记录/))
    expect(screen.getByText(/失败：命令失败/)).toBeInTheDocument()
  })

  it('progress/observe 保持原有单行展示', async () => {
    const events: ReplayEvent[] = [
      { type: 'progress', stage: 'run', message: '正在生成回复' },
      { type: 'observe', agent_name: 'repo_analyzer', message: '读取文件' },
    ]
    render(<ChatTimeline messages={[makeMessage({ render_events: events })]} live={null} historyTruncated={false} />)
    await userEvent.click(screen.getByText(/运行记录 2/))
    expect(screen.getByText(/run/)).toBeInTheDocument()
    expect(screen.getByText(/repo_analyzer/)).toBeInTheDocument()
  })

  it('没有工具事件不渲染运行记录', () => {
    render(<ChatTimeline messages={[makeMessage({ render_events: [] })]} live={null} historyTruncated={false} />)
    expect(screen.queryByText(/运行记录/)).toBeNull()
  })
})

// ---------------------------------------------------------------------------
// 3. UsagePanel 单元测试
// ---------------------------------------------------------------------------
describe('UsagePanel', () => {
  const usage: Usage = { prompt_tokens: 100, cached_tokens: 20, completion_tokens: 50, total_tokens: 150 }
  const cost: Cost = { amount_micros: 1500, currency: 'CNY', unpriced: false }

  it('展示 token 用量与费用', () => {
    render(<UsagePanel usage={usage} cost={cost} />)
    const panel = screen.getByLabelText('用量与费用')
    // toHaveTextContent handles locale-formatted numbers
    expect(panel).toHaveTextContent(/100/)   // prompt
    expect(panel).toHaveTextContent(/50/)    // completion
    expect(panel).toHaveTextContent(/150/)   // total
    expect(panel).toHaveTextContent(/CNY/)
  })

  it('cached_tokens 为 0 时不渲染缓存行', () => {
    const noCache = { ...usage, cached_tokens: 0 }
    render(<UsagePanel usage={noCache} />)
    expect(screen.queryByText('缓存命中')).toBeNull()
  })

  it('unpriced=true 时显示"费用未定价"，不显示金额', () => {
    const freeUsage = { ...usage }
    const freeCost: Cost = { amount_micros: 0, currency: 'CNY', unpriced: true }
    render(<UsagePanel usage={freeUsage} cost={freeCost} />)
    expect(screen.getByText(/费用未定价/)).toBeInTheDocument()
    expect(screen.queryByText(/CNY\s*$/)).toBeNull()
  })

  it('usage/cost 均缺失时不渲染任何内容', () => {
    const { container } = render(<UsagePanel />)
    expect(container.firstChild).toBeNull()
  })

  it('只有 usage 无 cost 时不报错', () => {
    render(<UsagePanel usage={usage} />)
    expect(screen.getByLabelText('用量与费用')).toBeInTheDocument()
    expect(screen.queryByText(/CNY/)).toBeNull()
  })
})

// ---------------------------------------------------------------------------
// 4. UsagePanel 集成：done 事件携带 usage 展示在历史消息里
// ---------------------------------------------------------------------------
describe('App — done 事件 usage 集成', () => {
  it('done 携带 usage/cost → 助手消息下方显示用量面板', async () => {
    renderApp([
      sessionsRoute,
      {
        match: (url, init) => url === '/api/chat/stream' && init?.method === 'POST',
        respond: () => streamResponse([
          sseFrame({ type: 'ready', status: 'connected' }),
          sseFrame({ type: 'session', session_id: 's1', title: '测试' }),
          sseFrame({ type: 'delta', content: '答案内容' }),
          sseFrame({
            type: 'done',
            session_id: 's1',
            message_id: 'msg1',
            usage: { prompt_tokens: 10, cached_tokens: 0, completion_tokens: 5, total_tokens: 15 },
            cost: { amount_micros: 300, currency: 'CNY', unpriced: false },
          }),
        ]),
      },
    ])
    await userEvent.type(await screen.findByLabelText('消息输入'), '问题{Enter}')
    await screen.findByText('答案内容')
    // usage panel should now be visible under the assistant message
    await screen.findByLabelText('用量与费用')
    // total_tokens=15 displayed; toLocaleString is locale-specific so use regex
    expect(screen.getByLabelText('用量与费用')).toHaveTextContent(/15/)
    expect(screen.getByLabelText('用量与费用')).toHaveTextContent(/CNY/)
  })

  it('done 无 usage 字段 → 不显示用量面板，不报错', async () => {
    renderApp([
      sessionsRoute,
      {
        match: (url, init) => url === '/api/chat/stream' && init?.method === 'POST',
        respond: () => streamResponse([
          sseFrame({ type: 'ready', status: 'connected' }),
          sseFrame({ type: 'session', session_id: 's2', title: '测试2' }),
          sseFrame({ type: 'delta', content: '另一个答案' }),
          sseFrame({ type: 'done', session_id: 's2', message_id: 'msg2' }),
        ]),
      },
    ])
    await userEvent.type(await screen.findByLabelText('消息输入'), '另一个问题{Enter}')
    await screen.findByText('另一个答案')
    expect(screen.queryByLabelText('用量与费用')).toBeNull()
  })
})

// ---------------------------------------------------------------------------
// 5. ChatTimeline: live turn with no events shows no tool section
// ---------------------------------------------------------------------------
describe('ChatTimeline live turn', () => {
  it('live.events 为空时不渲染运行记录', () => {
    render(<ChatTimeline messages={[]} live={emptyLive({ content: '打字中' })} historyTruncated={false} />)
    expect(screen.queryByText(/运行记录/)).toBeNull()
    expect(screen.getByText('打字中')).toBeInTheDocument()
  })

  it('live.events 有 tool_call 时运行记录 open 展示', () => {
    const liveWithTool = emptyLive({
      content: '回答中',
      events: [{ type: 'tool_call', call_id: 'c5', name: 'http_request', arguments: '{}' }],
    })
    render(<ChatTimeline messages={[]} live={liveWithTool} historyTruncated={false} />)
    expect(screen.getByText(/运行记录/)).toBeInTheDocument()
    expect(screen.getByText(/http_request/)).toBeInTheDocument()
  })
})
