import { useEffect, useRef, useState } from 'react'
import { Link, useNavigate, useSearchParams } from 'react-router'
import { useBookmarkList, useCreateBookmark, useTags } from '../api/hooks'
import type { BookmarkInput, SortKey } from '../api/types'
import BookmarkCard from '../components/BookmarkCard'
import BookmarkForm from '../components/BookmarkForm'
import ErrorNotice from '../components/ErrorNotice'
import Pagination from '../components/Pagination'
import { btnPrimary, card, input } from '../lib/ui'

const EMPTY_INPUT: BookmarkInput = { snapshot_now: true, url: '', title: '', description: '', tags: [], snapshot_interval_minutes: null }

const SORTS: { value: SortKey; label: string }[] = [
  { value: 'newest', label: '最新添加' },
  { value: 'oldest', label: '最早添加' },
  { value: 'title', label: '按标题' },
]

function parsePage(raw: string | null): number {
  const n = Number(raw)
  return Number.isInteger(n) && n >= 1 ? n : 1
}

function parseSort(raw: string | null): SortKey {
  return SORTS.some((s) => s.value === raw) ? (raw as SortKey) : 'newest'
}

export default function BookmarkListPage() {
  const [params, setParams] = useSearchParams()
  const q = params.get('q') ?? ''
  const tag = params.get('tag') ?? ''
  const page = parsePage(params.get('page'))
  const sort = parseSort(params.get('sort'))

  const update = (patch: Record<string, string>) => {
    const next = new URLSearchParams(params)
    for (const [k, v] of Object.entries(patch)) {
      if (v === '' || (k === 'page' && v === '1') || (k === 'sort' && v === 'newest')) next.delete(k)
      else next.set(k, v)
    }
    setParams(next)
  }

  const list = useBookmarkList({ q, tag, page, sort })
  const tags = useTags()
  const [creating, setCreating] = useState(false)

  return (
    <div className="grid gap-6 md:grid-cols-[14rem_1fr]">
      <aside aria-label="标签">
        <h2 className="mb-2 text-sm font-semibold text-slate-500">标签</h2>
        <ul className="space-y-0.5 text-sm">
          <li>
            <button
              className={`w-full rounded px-2 py-1 text-left ${tag === '' ? 'bg-blue-50 font-medium text-blue-700' : 'hover:bg-slate-100'}`}
              onClick={() => update({ tag: '', page: '' })}
            >
              全部
            </button>
          </li>
          {tags.data?.map((t) => (
            <li key={t.id}>
              <button
                className={`flex w-full items-center justify-between rounded px-2 py-1 text-left ${
                  tag.toLowerCase() === t.name.toLowerCase() ? 'bg-blue-50 font-medium text-blue-700' : 'hover:bg-slate-100'
                }`}
                onClick={() => update({ tag: t.name, page: '' })}
              >
                <span className="truncate">{t.name}</span>
                <span className="ml-2 text-xs text-slate-400">{t.count}</span>
              </button>
            </li>
          ))}
        </ul>
        {tags.data?.length === 0 && <p className="px-2 text-sm text-slate-400">还没有标签</p>}
        <Link to="/tags" className="mt-3 block px-2 text-sm text-slate-500 hover:text-blue-700">
          管理标签
        </Link>
      </aside>

      <section>
        <div className="mb-4 flex flex-wrap items-center gap-3">
          <SearchBox initial={q} onCommit={(v) => update({ q: v, page: '' })} />
          <select
            className={`${input} w-auto`}
            aria-label="排序"
            value={sort}
            onChange={(e) => update({ sort: e.target.value, page: '' })}
          >
            {SORTS.map((s) => (
              <option key={s.value} value={s.value}>
                {s.label}
              </option>
            ))}
          </select>
          <button className={btnPrimary} onClick={() => setCreating(true)}>
            新建书签
          </button>
        </div>

        {tag && (
          <p className="mb-3 text-sm text-slate-600">
            标签：<strong>{tag}</strong>{' '}
            <button className="text-blue-700 hover:underline" onClick={() => update({ tag: '', page: '' })}>
              清除筛选
            </button>
          </p>
        )}

        <ErrorNotice error={list.error} />
        {list.isPending && <p className="py-12 text-center text-slate-500">加载中…</p>}
        {list.data && list.data.items.length === 0 && (
          <div className={`${card} py-12 text-center text-slate-500`}>
            {q || tag ? '没有匹配的书签' : '还没有书签，点击“新建书签”添加第一个。'}
          </div>
        )}
        {list.data && list.data.items.length > 0 && (
          <div className={`grid gap-4 sm:grid-cols-2 xl:grid-cols-3 ${list.isPlaceholderData ? 'opacity-60' : ''}`}>
            {list.data.items.map((b) => (
              <BookmarkCard key={b.id} bookmark={b} />
            ))}
          </div>
        )}
        {list.data && (
          <Pagination
            page={list.data.page}
            pageSize={list.data.page_size}
            total={list.data.total}
            onChange={(p) => update({ page: String(p) })}
          />
        )}
      </section>

      {creating && <CreateDialog onClose={() => setCreating(false)} />}
    </div>
  )
}

const SEARCH_DEBOUNCE_MS = 300

/** 先改本地状态，停顿一会儿再提交给 URL，避免每敲一个字就请求一次。 */
function SearchBox({ initial, onCommit }: { initial: string; onCommit: (value: string) => void }) {
  const [value, setValue] = useState(initial)
  // committed 是本组件最近一次提交给 URL 的值。initial 变成别的值，说明 URL 被外部改了
  // （点“清除筛选”、浏览器后退等），这时才重置输入框。不能用 key 触发重置：
  // 自己提交后 URL 也会变，重建组件会让正在输入的输入框丢失焦点。
  const [committed, setCommitted] = useState(initial)
  const [seenInitial, setSeenInitial] = useState(initial)
  if (initial !== seenInitial) {
    setSeenInitial(initial)
    if (initial !== committed) {
      setValue(initial)
      setCommitted(initial)
    }
  }

  const onCommitRef = useRef(onCommit)
  useEffect(() => {
    onCommitRef.current = onCommit
  })

  useEffect(() => {
    if (value === initial) return
    const t = setTimeout(() => {
      setCommitted(value)
      onCommitRef.current(value)
    }, SEARCH_DEBOUNCE_MS)
    return () => clearTimeout(t)
  }, [value, initial])

  return (
    <input
      type="search"
      className={`${input} min-w-48 flex-1`}
      placeholder="搜索标题、URL、描述、标签或正文"
      aria-label="搜索书签"
      maxLength={200}
      value={value}
      onChange={(e) => setValue(e.target.value)}
    />
  )
}

function CreateDialog({ onClose }: { onClose: () => void }) {
  const navigate = useNavigate()
  const create = useCreateBookmark()

  useEffect(() => {
    const onKey = (e: KeyboardEvent) => e.key === 'Escape' && onClose()
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])

  return (
    <div
      className="fixed inset-0 z-10 flex items-start justify-center overflow-y-auto bg-slate-900/40 p-4 pt-16"
      onMouseDown={(e) => e.target === e.currentTarget && onClose()}
    >
      <div role="dialog" aria-modal="true" aria-label="新建书签" className={`${card} w-full max-w-lg`}>
        <h2 className="mb-4 text-lg font-semibold">新建书签</h2>
        <BookmarkForm
          initial={EMPTY_INPUT}
          submitLabel="保存"
          pending={create.isPending}
          error={create.error}
          onSubmit={(v) => create.mutate(v, { onSuccess: (b) => navigate(`/bookmarks/${b.id}`) })}
        >
          <button type="button" className="text-sm text-slate-500 hover:text-slate-800" onClick={onClose}>
            取消
          </button>
        </BookmarkForm>
      </div>
    </div>
  )
}
