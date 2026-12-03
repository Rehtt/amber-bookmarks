import { useEffect, useRef, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { ApiError } from '../api/client'
import { useBookmark, useDeleteBookmark, useSettings, useUpdateBookmark } from '../api/hooks'
import type { Bookmark, BookmarkDetail, BookmarkInput, BookmarkPatch } from '../api/types'
import SnapshotTimeline from '../components/SnapshotTimeline'
import BookmarkForm from '../components/BookmarkForm'
import ErrorNotice from '../components/ErrorNotice'
import SummaryPanel from '../components/SummaryPanel'
import { effectiveIntervalMinutes, formatTime, intervalLabel } from '../lib/format'
import { btnDanger, btnSecondary, card } from '../lib/ui'

const SAVED_NOTICE_MS = 3000

export default function BookmarkDetailPage() {
  const id = Number(useParams().id)
  const valid = Number.isInteger(id) && id > 0
  const { data: bookmark, error, isPending } = useBookmark(valid ? id : 0)

  const [revision, setRevision] = useState(0)
  const update = useUpdateBookmark(valid ? id : 0)
  const [saved, setSaved] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const save = (input: BookmarkPatch) =>
    update.mutate(input, {
      onSuccess: () => {
        setRevision((n) => n + 1)
        setSaved(true)
        clearTimeout(timer.current)
        timer.current = setTimeout(() => setSaved(false), SAVED_NOTICE_MS)
      },
    })

  if (!valid || (error instanceof ApiError && error.status === 404)) {
    return (
      <div className={`${card} text-center`}>
        <p className="mb-3">书签不存在，可能已被删除。</p>
        <Link to="/" className="text-blue-700 hover:underline">
          返回书签列表
        </Link>
      </div>
    )
  }
  if (error && !bookmark) return <ErrorNotice error={error} />
  if (isPending) return <p className="py-12 text-center text-slate-500">加载中…</p>

  return (
    <Detail
      key={`${bookmark.id}-${revision}`}
      bookmark={bookmark}
      pending={update.isPending}
      error={update.error}
      saved={saved}
      onSave={save}
    />
  )
}

const toInput = (b: Bookmark): BookmarkInput => ({
  url: b.url,
  title: b.title,
  description: b.description,
  tags: b.tags,
  snapshot_interval_minutes: b.snapshot_interval_minutes,
})

interface DetailProps {
  bookmark: BookmarkDetail
  pending: boolean
  error: unknown
  saved: boolean
  onSave: (input: BookmarkPatch) => void
}

function Detail({ bookmark: b, pending, error, saved, onSave }: DetailProps) {
  const navigate = useNavigate()
  const del = useDeleteBookmark()
  const [confirming, setConfirming] = useState(false)
  // 间隔低于当前下限时调度按下限执行（例如开发模式下存的 1 分钟），把实际值告诉用户。
  const minInterval = useSettings().data?.min_interval_minutes
  const effective = minInterval === undefined ? null : effectiveIntervalMinutes(b.snapshot_interval_minutes, minInterval)

  return (
    <div className="mx-auto max-w-2xl space-y-6">
      <div>
        <Link to="/" className="text-sm text-slate-500 hover:text-blue-700">
          ← 返回列表
        </Link>
        <h1 className="mt-1 truncate text-2xl font-semibold">{b.title || b.url}</h1>
        <a
          href={b.url}
          target="_blank"
          rel="noopener noreferrer"
          className="break-all text-sm text-blue-700 hover:underline"
        >
          {b.url}
        </a>
      </div>

      <section className={card}>
        <h2 className="mb-4 text-base font-semibold">编辑</h2>
        <BookmarkForm
          initial={toInput(b)}
          submitLabel="保存修改"
          pending={pending}
          error={error}
          onEdit={onSave}
        />
        {saved && (
          <p role="status" className="mt-3 text-sm text-green-700">
            已保存
          </p>
        )}
      </section>

      <section className={card}>
        <h2 className="mb-3 text-base font-semibold">摘要</h2>
        <SummaryPanel
          bookmarkId={b.id}
          summaries={b.latest_summary ? [b.latest_summary] : []}
          job={b.latest_summary_job}
          note={(s) =>
            b.latest_summary && s.id === b.latest_summary.id
              ? `来自 ${formatTime(b.latest_summary.snapshot_captured_at)} 的版本`
              : null
          }
        />
      </section>

      <section className={card}>
        <SnapshotTimeline bookmark={b} />
        <dl className="mt-3 grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm text-slate-600">
          <dt className="text-slate-400">自动更新</dt>
          <dd>
            {intervalLabel(b.snapshot_interval_minutes)}
            {effective !== null && <span className="text-slate-400">（低于当前下限，实际按 {intervalLabel(effective)}执行）</span>}
          </dd>
          <dt className="text-slate-400">创建时间</dt>
          <dd>{formatTime(b.created_at)}</dd>
          <dt className="text-slate-400">修改时间</dt>
          <dd>{formatTime(b.updated_at)}</dd>
        </dl>
      </section>

      <section className={card}>
        <h2 className="mb-2 text-base font-semibold text-red-700">删除书签</h2>
        <p className="mb-3 text-sm text-slate-600">删除后无法恢复，该书签的所有快照文件也会一并删除。</p>
        <ErrorNotice error={del.error} />
        {confirming ? (
          <div className="mt-3 flex items-center gap-3">
            <button
              className={btnDanger}
              disabled={del.isPending}
              onClick={() => del.mutate(b.id, { onSuccess: () => navigate('/', { replace: true }) })}
            >
              {del.isPending ? '删除中…' : '确认删除'}
            </button>
            <button className={btnSecondary} onClick={() => setConfirming(false)}>
              取消
            </button>
          </div>
        ) : (
          <button className={btnDanger} onClick={() => setConfirming(true)}>
            删除…
          </button>
        )}
      </section>
    </div>
  )
}
