import { useEffect, useRef, useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { ApiError } from '../api/client'
import { useBookmark, useDeleteBookmark, useUpdateBookmark } from '../api/hooks'
import type { Bookmark, BookmarkInput } from '../api/types'
import BookmarkForm from '../components/BookmarkForm'
import ErrorNotice from '../components/ErrorNotice'
import { formatTime, intervalLabel } from '../lib/format'
import { btnDanger, btnSecondary, card } from '../lib/ui'

const SAVED_NOTICE_MS = 3000

export default function BookmarkDetailPage() {
  const id = Number(useParams().id)
  const valid = Number.isInteger(id) && id > 0
  const { data: bookmark, error, isPending } = useBookmark(valid ? id : 0)

  // 保存用的 mutation 和“已保存”提示由这一层持有。下面 Detail 的 key 随 updated_at 变化，
  // 保存成功后会重新挂载（让表单按服务端返回的值重置），放在 Detail 里的状态会随之丢失，
  // mutate 的回调也不会触发。
  const update = useUpdateBookmark(valid ? id : 0)
  const [saved, setSaved] = useState(false)
  const timer = useRef<ReturnType<typeof setTimeout>>(undefined)
  useEffect(() => () => clearTimeout(timer.current), [])
  const save = (input: BookmarkInput) =>
    update.mutate(input, {
      onSuccess: () => {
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
  if (error) return <ErrorNotice error={error} />
  if (isPending) return <p className="py-12 text-center text-slate-500">加载中…</p>
  // 用 updated_at 作为 key：保存成功后表单按服务端返回的值重置。
  return (
    <Detail
      key={`${bookmark.id}-${bookmark.updated_at}`}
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
  bookmark: Bookmark
  pending: boolean
  error: unknown
  saved: boolean
  onSave: (input: BookmarkInput) => void
}

function Detail({ bookmark: b, pending, error, saved, onSave }: DetailProps) {
  const navigate = useNavigate()
  const del = useDeleteBookmark()
  const [confirming, setConfirming] = useState(false)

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
          onSubmit={onSave}
        />
        {saved && (
          <p role="status" className="mt-3 text-sm text-green-700">
            已保存
          </p>
        )}
      </section>

      <section className={card}>
        <h2 className="mb-2 text-base font-semibold">快照</h2>
        <p className="text-sm text-slate-500">快照功能将在后续版本提供。</p>
        <dl className="mt-3 grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm text-slate-600">
          <dt className="text-slate-400">自动更新</dt>
          <dd>{intervalLabel(b.snapshot_interval_minutes)}</dd>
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
