import { Link } from 'react-router'
import type { Bookmark } from '../api/types'
import { domainOf, formatTime } from '../lib/format'
import { card } from '../lib/ui'

export default function BookmarkCard({ bookmark: b }: { bookmark: Bookmark }) {
  const domain = domainOf(b.url)
  return (
    <article className={card}>
      <h2 className="truncate text-base font-semibold">
        <Link to={`/bookmarks/${b.id}`} className="text-slate-900 hover:text-blue-700">
          {b.title || domain}
        </Link>
      </h2>
      <a
        href={b.url}
        target="_blank"
        rel="noopener noreferrer"
        className="block truncate text-sm text-slate-500 hover:text-blue-700 hover:underline"
        title={b.url}
      >
        {domain}
      </a>
      {b.description && <p className="mt-2 line-clamp-2 text-sm text-slate-600">{b.description}</p>}
      {b.tags.length > 0 && (
        <div className="mt-3 flex flex-wrap gap-1.5">
          {b.tags.map((t) => (
            <Link
              key={t}
              to={`/?tag=${encodeURIComponent(t)}`}
              className="rounded-full bg-slate-100 px-2 py-0.5 text-xs text-slate-700 hover:bg-blue-50 hover:text-blue-800"
            >
              {t}
            </Link>
          ))}
        </div>
      )}
      <div className="mt-3 flex items-center justify-between text-xs text-slate-400">
        <span>创建于 {formatTime(b.created_at)}</span>
        {b.last_error && (
          <span className="truncate rounded bg-red-50 px-1.5 py-0.5 text-red-700" title={b.last_error}>
            最近抓取失败
          </span>
        )}
      </div>
    </article>
  )
}
