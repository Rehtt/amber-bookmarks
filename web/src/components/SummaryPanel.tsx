import { Link } from 'react-router'
import { useGenerateSummary, useSettings } from '../api/hooks'
import type { SnapshotJob, Summary } from '../api/types'
import { formatTime } from '../lib/format'
import { btnSecondary } from '../lib/ui'
import ErrorNotice from './ErrorNotice'

interface Props {
  bookmarkId: number
  /** 为 undefined 时对书签的最新版本生成 */
  snapshotId?: number
  summaries: Summary[]
  job: SnapshotJob | null
  /** 每条摘要旁的补充说明，例如所属版本 */
  note?: (s: Summary) => string | null
}

/** 摘要列表、生成状态、失败原因和“生成/重新生成”按钮。摘要是模型输出，只按纯文本显示。 */
export default function SummaryPanel({ bookmarkId, snapshotId, summaries, job, note }: Props) {
  const generate = useGenerateSummary(bookmarkId)
  const configured = useSettings().data?.llm_configured
  const active = job?.status === 'queued' || job?.status === 'running'
  const failed = job?.status === 'failed' ? job : null

  return (
    <div className="space-y-3">
      {summaries.length === 0 && !active && <p className="text-sm text-slate-500">还没有摘要。</p>}
      {summaries.map((s) => (
        <article key={s.id} className="rounded-md border border-slate-200 p-3">
          <p className="whitespace-pre-wrap break-words text-sm text-slate-800">{s.content}</p>
          <p className="mt-2 text-xs text-slate-400">
            {formatTime(s.created_at)} · {s.model}
            {s.truncated && ' · 内容已截断'}
            {note?.(s) && ` · ${note(s)}`}
          </p>
        </article>
      ))}
      {active && (
        <p role="status" className="text-sm text-blue-700">
          {job?.status === 'running' ? '正在生成摘要…' : '摘要已排队'}
        </p>
      )}
      {failed && (
        <div role="alert" className="rounded-md border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-800">
          {failed.last_error || '生成摘要失败'}
        </div>
      )}
      <ErrorNotice error={generate.error} />
      <div className="flex flex-wrap items-center gap-3">
        <button
          className={btnSecondary}
          disabled={generate.isPending || active || configured === false}
          onClick={() => generate.mutate(snapshotId)}
        >
          {summaries.length > 0 ? '重新生成摘要' : '生成摘要'}
        </button>
        {configured === false && (
          <span className="text-sm text-slate-500">
            尚未配置 LLM，请先到
            <Link to="/settings" className="text-blue-700 hover:underline">
              设置页
            </Link>
            填写。
          </span>
        )}
      </div>
    </div>
  )
}
