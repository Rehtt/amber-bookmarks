import { useState } from 'react'
import { Link } from 'react-router'
import { useDeleteTag, useRenameTag, useTags } from '../api/hooks'
import type { Tag } from '../api/types'
import ErrorNotice from '../components/ErrorNotice'
import { btnDanger, btnPrimary, btnSecondary, card, input } from '../lib/ui'

export default function TagsPage() {
  const { data: tags, error, isPending } = useTags()

  return (
    <div className="mx-auto max-w-2xl">
      <h1 className="mb-4 text-2xl font-semibold">标签</h1>
      <ErrorNotice error={error} />
      {isPending && <p className="py-12 text-center text-slate-500">加载中…</p>}
      {tags?.length === 0 && <div className={`${card} py-12 text-center text-slate-500`}>还没有标签。</div>}
      {tags && tags.length > 0 && (
        <ul className={`${card} divide-y divide-slate-100 p-0`}>
          {tags.map((t) => (
            <TagRow key={t.id} tag={t} />
          ))}
        </ul>
      )}
    </div>
  )
}

function TagRow({ tag }: { tag: Tag }) {
  const rename = useRenameTag()
  const del = useDeleteTag()
  const [mode, setMode] = useState<'view' | 'rename' | 'delete'>('view')
  const [name, setName] = useState(tag.name)
  const [notice, setNotice] = useState<string | null>(null)

  const error = rename.error ?? del.error

  return (
    <li className="px-4 py-3">
      <div className="flex items-center gap-3">
        {mode === 'rename' ? (
          <form
            className="flex flex-1 items-center gap-2"
            onSubmit={(e) => {
              e.preventDefault()
              rename.mutate(
                { id: tag.id, name },
                {
                  onSuccess: (r) => {
                    setMode('view')
                    setNotice(r.merged ? `已合并到已有标签“${r.name}”` : null)
                  },
                },
              )
            }}
          >
            <input
              className={input}
              aria-label={`重命名标签 ${tag.name}`}
              autoFocus
              required
              maxLength={64}
              value={name}
              onChange={(e) => setName(e.target.value)}
            />
            <button type="submit" className={btnPrimary} disabled={rename.isPending}>
              保存
            </button>
            <button
              type="button"
              className={btnSecondary}
              onClick={() => {
                setMode('view')
                setName(tag.name)
                rename.reset()
              }}
            >
              取消
            </button>
          </form>
        ) : (
          <>
            <Link to={`/?tag=${encodeURIComponent(tag.name)}`} className="flex-1 truncate font-medium hover:text-blue-700">
              {tag.name}
            </Link>
            <span className="text-sm text-slate-400">{tag.count} 个书签</span>
            {mode === 'delete' ? (
              <>
                <button
                  className={btnDanger}
                  disabled={del.isPending}
                  onClick={() => del.mutate(tag.id)}
                >
                  确认删除
                </button>
                <button
                  className={btnSecondary}
                  onClick={() => {
                    setMode('view')
                    del.reset()
                  }}
                >
                  取消
                </button>
              </>
            ) : (
              <>
                <button
                  className={btnSecondary}
                  onClick={() => {
                    setNotice(null)
                    setMode('rename')
                  }}
                >
                  重命名
                </button>
                <button
                  className={btnDanger}
                  onClick={() => {
                    setNotice(null)
                    setMode('delete')
                  }}
                >
                  删除
                </button>
              </>
            )}
          </>
        )}
      </div>
      {mode === 'rename' && (
        <p className="mt-1 text-xs text-slate-500">改成已有标签的名字（不区分大小写）时，两个标签会合并。</p>
      )}
      {mode === 'delete' && (
        <p className="mt-1 text-xs text-slate-500">只会从 {tag.count} 个书签上移除这个标签，书签本身不受影响。</p>
      )}
      {notice && (
        <p role="status" className="mt-1 text-sm text-green-700">
          {notice}
        </p>
      )}
      {error && (
        <div className="mt-2">
          <ErrorNotice error={error} />
        </div>
      )}
    </li>
  )
}
