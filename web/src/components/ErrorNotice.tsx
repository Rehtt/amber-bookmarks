import { Link } from 'react-router'
import { ApiError } from '../api/client'

/** 显示一次失败请求的错误。URL 重复时附上已有书签的链接。 */
export default function ErrorNotice({ error }: { error: unknown }) {
  if (!error) return null
  const message = error instanceof Error ? error.message : '发生未知错误'
  const existingId = error instanceof ApiError && error.code === 'duplicate_url' ? error.existingId : undefined
  return (
    <div role="alert" className="rounded-md border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-800">
      {message}
      {existingId !== undefined && (
        <>
          {' '}
          <Link to={`/bookmarks/${existingId}`} className="font-medium underline">
            查看已有书签
          </Link>
        </>
      )}
    </div>
  )
}
