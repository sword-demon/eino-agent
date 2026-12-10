import { describe, expect, it, vi } from 'vitest'
import { render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { SessionSidebar } from './SessionSidebar'
import type { SessionItem } from '../api/types'

const sessions: SessionItem[] = [
  {
    id: 's1',
    title: '分析仓库',
    project_path: 'demo-app',
    created_at: '2026-12-10T08:00:00+08:00',
    updated_at: new Date().toISOString(),
  },
  {
    id: 's2',
    title: '新会话',
    project_path: '',
    created_at: '2026-12-10T07:00:00+08:00',
    updated_at: '2026-12-09T07:00:00+08:00',
  },
]

function renderSidebar(overrides: Partial<Parameters<typeof SessionSidebar>[0]> = {}) {
  const props = {
    sessions,
    currentId: 's1',
    loading: false,
    loadingMore: false,
    hasMore: false,
    error: null,
    onNew: vi.fn(),
    onSelect: vi.fn(),
    onDelete: vi.fn(),
    onLoadMore: vi.fn(),
    onRetry: vi.fn(),
    ...overrides,
  }
  render(<SessionSidebar {...props} />)
  return props
}

describe('SessionSidebar', () => {
  it('renders title, relative time and project path, hiding an empty path', () => {
    renderSidebar()
    expect(screen.getByText('分析仓库')).toBeInTheDocument()
    expect(screen.getByText(/刚刚 · demo-app/)).toBeInTheDocument()
    expect(screen.getByText('新会话')).toBeInTheDocument()
    expect(screen.queryByText(/· $/)).not.toBeInTheDocument()
  })

  it('loads more only on request', async () => {
    const props = renderSidebar({ hasMore: true })
    await userEvent.click(screen.getByRole('button', { name: '加载更多' }))
    expect(props.onLoadMore).toHaveBeenCalledTimes(1)
  })

  it('selects a session and deletes another', async () => {
    const props = renderSidebar()
    await userEvent.click(screen.getByText('新会话'))
    expect(props.onSelect).toHaveBeenCalledWith('s2')

    await userEvent.click(screen.getByRole('button', { name: '删除会话 分析仓库' }))
    expect(props.onDelete).toHaveBeenCalledWith('s1')
  })

  it('shows the load failure with a retry action', async () => {
    const props = renderSidebar({ error: '[500] internal server error', sessions: [] })
    expect(screen.getByText('[500] internal server error')).toBeInTheDocument()

    await userEvent.click(screen.getByRole('button', { name: '重试' }))
    expect(props.onRetry).toHaveBeenCalledTimes(1)
  })

  it('has an empty state instead of a blank column', () => {
    renderSidebar({ sessions: [] })
    expect(screen.getByText('还没有会话，发一条消息开始。')).toBeInTheDocument()
  })
})