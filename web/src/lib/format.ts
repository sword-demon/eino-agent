import { ApiError } from '../api/client'
import type { QuotaExceeded } from '../api/types'

// relativeTime renders a timestamp the way a log reader expects: compact and
// local, with the absolute value available as a title.
export function relativeTime(iso: string, now: number = Date.now()): string {
  const value = Date.parse(iso)
  if (Number.isNaN(value)) return iso
  const seconds = Math.round((now - value) / 1000)
  if (seconds < 45) return '刚刚'
  const minutes = Math.round(seconds / 60)
  if (minutes < 60) return `${minutes} 分钟前`
  const hours = Math.round(minutes / 60)
  if (hours < 24) return `${hours} 小时前`
  const days = Math.round(hours / 24)
  if (days < 7) return `${days} 天前`
  return new Date(value).toLocaleDateString()
}

export function absoluteTime(iso: string): string {
  const value = Date.parse(iso)
  if (Number.isNaN(value)) return iso
  return new Date(value).toLocaleString()
}

export function clockTime(iso: string): string {
  const value = Date.parse(iso)
  if (Number.isNaN(value)) return iso
  return new Date(value).toLocaleTimeString()
}

// prettyArguments renders a tool call's JSON string; anything unparsable is
// shown verbatim rather than dropped.
export function prettyArguments(raw: string | undefined): string {
  if (!raw) return ''
  try {
    return JSON.stringify(JSON.parse(raw), null, 2)
  } catch {
    return raw
  }
}

export function formatQuota(quota: QuotaExceeded): string {
  const parts: string[] = [`预算超限（${quota.scope} / ${quota.period}）`]
  if (quota.token) parts.push(`token ${quota.token.observed}/${quota.token.limit}`)
  if (quota.cost) parts.push(`cost ${quota.cost.observed}/${quota.cost.limit} µ`)
  if (quota.reset_at) parts.push(`重置于 ${absoluteTime(quota.reset_at)}`)
  return parts.join('，')
}

export interface DisplayError {
  title: string
  detail: string
  traceId: string
  retryAfter?: number
  unauthorized: boolean
}

// describeError turns any thrown value into something the user can act on:
// one line of cause, the trace id for support, and the retry window.
export function describeError(error: unknown): DisplayError {
  if (error instanceof ApiError) {
    const prefix = error.code === 0 ? '' : `[${error.code}] `
    const detail = error.quota ? formatQuota(error.quota) : error.message
    return {
      title: `${prefix}${detail || '请求失败'}`,
      detail: error.quota ? error.message : '',
      traceId: error.traceId,
      retryAfter: error.retryAfter,
      unauthorized: error.code === 401,
    }
  }
  if (error instanceof Error) {
    if (error.name === 'AbortError') {
      return { title: '已取消', detail: '', traceId: '', unauthorized: false }
    }
    return { title: error.message, detail: '', traceId: '', unauthorized: false }
  }
  return { title: String(error), detail: '', traceId: '', unauthorized: false }
}