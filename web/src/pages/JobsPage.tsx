import { useState } from 'react'
import { Link } from 'react-router'
import { JOB_LIST_LIMIT, useJobs, useRetryJob } from '../api/hooks'
import type { Job, JobStatus } from '../api/types'
import ErrorNotice from '../components/ErrorNotice'
import JobStatusBadge from '../components/JobStatusBadge'
import { formatTime } from '../lib/format'
import { btnSecondary, card } from '../lib/ui'

const FILTERS: { value: JobStatus | ''; label: string }[] = [
  { value: '', label: '全部' },
  { value: 'queued', label: '排队中' },
  { value: 'running', label: '运行中' },
  { value: 'done', label: '已完成' },
  { value: 'failed', label: '失败' },
]

const KINDS: Record<string, string> = { snapshot: '快照', summarize: '摘要' }

const TRIGGERS: Record<Job['trigger'], string> = { create: '创建', manual: '手动', auto: '自动', extension: '插件 · 登录状态' }

export default function JobsPage() {
  const [status, setStatus] = useState<JobStatus | ''>('')
  const jobs = useJobs(status)
  const retry = useRetryJob()

  return (
    <div className="space-y-4">
      <h1 className="text-2xl font-semibold">任务</h1>
      <div className="flex flex-wrap gap-2" role="group" aria-label="按状态筛选">
        {FILTERS.map((f) => (
          <button
            key={f.value}
            className={`${btnSecondary} aria-pressed:bg-blue-50 aria-pressed:text-blue-800`}
            aria-pressed={f.value === status}
            onClick={() => setStatus(f.value)}
          >
            {f.label}
          </button>
        ))}
      </div>
      <ErrorNotice error={jobs.error || retry.error} />
      {jobs.isPending && <p className="py-8 text-center text-slate-500">加载中…</p>}
      {jobs.data?.items.length === 0 && <p className="py-8 text-center text-slate-500">没有任务</p>}
      <ul className="space-y-2">
        {jobs.data?.items.map((j) => (
          <li key={j.id} className={card}>
            <div className="flex flex-wrap items-center gap-2">
              <Link to={`/bookmarks/${j.bookmark_id}`} className="min-w-0 flex-1 truncate font-medium text-blue-700 hover:underline">
                {j.bookmark_title || j.bookmark_url}
              </Link>
              <span className="rounded bg-slate-100 px-2 py-0.5 text-xs text-slate-600">{KINDS[j.kind] ?? j.kind}</span>
              <JobStatusBadge status={j.status} result={j.result} kind={j.kind} />
              {j.status === 'failed' && (
                <button className={btnSecondary} disabled={retry.isPending} onClick={() => retry.mutate(j.id)}>
                  重试
                </button>
              )}
            </div>
            <p className="mt-1 text-sm text-slate-500">
              {TRIGGERS[j.trigger]} · 第 {Math.max(j.attempts, 1)}/{j.max_attempts} 次 · {timeText(j)}
            </p>
            {j.last_error && <p className="mt-1 break-words text-sm text-red-700">{j.last_error}</p>}
          </li>
        ))}
      </ul>
      {jobs.data?.truncated && (
        <p className="text-center text-sm text-slate-500">只显示最近 {JOB_LIST_LIMIT} 个任务</p>
      )}
    </div>
  )
}

/** 按任务所处阶段选择要展示的时间：完成的显示完成时间，排队的显示计划执行时间。 */
function timeText(j: Job): string {
  if (j.finished_at) return `完成于 ${formatTime(j.finished_at)}`
  if (j.status === 'running' && j.started_at) return `开始于 ${formatTime(j.started_at)}`
  if (j.status === 'queued') {
    return j.run_at * 1000 > Date.now() ? `计划 ${formatTime(j.run_at)} 执行` : `创建于 ${formatTime(j.created_at)}`
  }
  return `创建于 ${formatTime(j.created_at)}`
}
