import { Link } from 'react-router'
import type { BookmarkDetail, Snapshot } from '../api/types'
import { useCapture, useHistory } from '../api/hooks'
import { formatTime } from '../lib/format'
import { btnSecondary } from '../lib/ui'
import ErrorNotice from './ErrorNotice'

function captureMethod(snapshot: Snapshot): string {
  if (snapshot.trigger !== 'extension') return '服务器抓取'
  return snapshot.http_status === 0 ? '插件抓取' : '服务器抓取 · 登录状态'
}

export default function SnapshotTimeline({ bookmark }: { bookmark: BookmarkDetail }) {
  const capture = useCapture(bookmark.id)
  const history = useHistory(bookmark.id, bookmark.latest_snapshot?.id)
  const job = bookmark.latest_job
  let status = bookmark.last_error || ''
  switch (job?.status) {
    case 'running': status = '正在抓取…'; break
    case 'queued':
      status = job.last_error
        ? `${job.last_error}，预计 ${formatTime(job.run_at)} 重试`
        : '已加入抓取队列'
      break
    case 'done': status = job.result === 'unchanged' ? '内容未变化' : '已保存新版本'; break
    case 'failed': status = job.last_error || '抓取失败'; break
  }
  return (
    <>
      <div className="flex items-center justify-between">
        <h2 className="font-semibold">快照时间线</h2>
        <button className={btnSecondary} disabled={capture.isPending || job?.status === 'running'} onClick={() => capture.mutate()}>
          立即快照
        </button>
      </div>
      {status && <p role="status" className="mt-2 text-sm text-slate-700">{status}</p>}
      <ErrorNotice error={capture.error || history.error} />
      {history.data?.length === 0 && <p className="my-3 text-sm text-slate-500">暂无快照版本</p>}
      <ul className="my-3 divide-y divide-slate-100">
        {history.data?.map((s) => (
          <li key={s.id}>
            <Link className="flex gap-3 py-2 text-sm text-blue-700 hover:underline" to={`/bookmarks/${bookmark.id}/snapshots/${s.id}`}>
              <time className="shrink-0">{formatTime(s.captured_at)}</time>
              <span className="truncate">{s.page_title || s.final_url}</span>
              <span className="shrink-0 text-slate-500">{captureMethod(s)}</span>
            </Link>
          </li>
        ))}
      </ul>
    </>
  )
}
