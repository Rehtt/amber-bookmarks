import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { jobPollInterval } from './hooks'

describe('jobPollInterval', () => {
  const now = new Date('2026-12-03T12:00:00Z')
  const sec = (offset: number) => Math.floor(now.getTime() / 1000) + offset

  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(now)
  })
  afterEach(() => vi.useRealTimers())

  it('没有活跃任务时不轮询', () => {
    expect(jobPollInterval([])).toBe(false)
    expect(jobPollInterval([{ status: 'done', run_at: sec(0) }])).toBe(false)
  })
  it('运行中的任务每 2 秒查一次', () => {
    expect(jobPollInterval([{ status: 'running', run_at: sec(-5) }])).toBe(2000)
  })
  it('已到期的排队任务每 2 秒查一次', () => {
    expect(jobPollInterval([{ status: 'queued', run_at: sec(-1) }])).toBe(2000)
  })
  it('退避中的任务等到接近执行时间，但不超过 60 秒', () => {
    expect(jobPollInterval([{ status: 'queued', run_at: sec(30) }])).toBe(30_000)
    expect(jobPollInterval([{ status: 'queued', run_at: sec(30 * 60) }])).toBe(60_000)
  })
  it('有运行中的任务时优先 2 秒，否则取最早的计划时间', () => {
    expect(jobPollInterval([{ status: 'queued', run_at: sec(600) }, { status: 'running', run_at: sec(0) }])).toBe(2000)
    expect(jobPollInterval([{ status: 'queued', run_at: sec(40) }, { status: 'queued', run_at: sec(10) }])).toBe(10_000)
  })
})
