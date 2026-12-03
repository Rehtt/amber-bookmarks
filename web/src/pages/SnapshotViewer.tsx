import { useState } from 'react'
import { Link, useNavigate, useParams } from 'react-router'
import { useDeleteSnapshot, useHistory, useSnapshot, useSnapshotText } from '../api/hooks'
import ErrorNotice from '../components/ErrorNotice'
import SummaryPanel from '../components/SummaryPanel'
import { formatTime } from '../lib/format'
import { btnDanger, btnSecondary, card } from '../lib/ui'

const tabs = ['页面存档', '截图', '正文', '摘要'] as const
export default function SnapshotViewer() {
  const params = useParams()
  const id = Number(params.id)
  const sid = Number(params.sid)
  const [tab, setTab] = useState<typeof tabs[number]>('页面存档')
  const [confirmId, setConfirmId] = useState<number>()
  const snapshot = useSnapshot(sid)
  const history = useHistory(id)
  const text = useSnapshotText(sid, tab === '正文' && snapshot.data?.bookmark_id === id)
  const del = useDeleteSnapshot()
  const navigate = useNavigate()
  const detail = `/bookmarks/${id}`
  const item = snapshot.data
  if (snapshot.error) return <ErrorNotice error={snapshot.error} />
  if (!Number.isSafeInteger(sid) || sid < 1 || !Number.isSafeInteger(id) || id < 1 || (item && item.bookmark_id !== id)) {
    return <p>快照不存在</p>
  }
  if (!item) return <p>加载中…</p>
  const versions = history.data ?? []
  const index = versions.findIndex((s) => s.id === sid)
  const older = index >= 0 && versions[index + 1]
  const newer = index > 0 && versions[index - 1]
  const archive = `/archive/${sid}`
  return (
    <div className="space-y-4">
      <Link to={detail} className="text-sm text-blue-700">← 返回书签</Link>
      <header>
        <h1 className="break-words text-2xl font-semibold">{item.page_title || item.final_url}</h1>
        <p className="mt-1 text-sm text-slate-500">{formatTime(item.captured_at)}</p>
      </header>
      <nav aria-label="版本与原件" className="flex flex-wrap gap-2">
        {older && <Link className={btnSecondary} to={`${detail}/snapshots/${older.id}`}>上一版</Link>}
        {newer && <Link className={btnSecondary} to={`${detail}/snapshots/${newer.id}`}>下一版</Link>}
        <a className={btnSecondary} href={item.final_url} target="_blank" rel="noopener noreferrer">打开原网址</a>
        {item.has_mhtml && <a className={btnSecondary} href={`${archive}/page.mhtml`} download>下载原始 MHTML</a>}
      </nav>
      <section className={card}>
        <div className="mb-4 flex flex-wrap gap-2" aria-label="快照视图">
          {tabs.map((t) => <button key={t} className={`${btnSecondary} aria-pressed:bg-blue-50 aria-pressed:text-blue-800`}
            aria-pressed={t === tab} onClick={() => setTab(t)}>{t}</button>)}
        </div>
        {tab === '页面存档' && <iframe title="页面存档" className="h-[68vh] w-full rounded border border-slate-200"
          sandbox="allow-popups allow-popups-to-escape-sandbox" referrerPolicy="no-referrer" src={`${archive}/page.html`} />}
        {tab === '截图' && <img alt="整页截图" src={`${archive}/screenshot.jpg`} className="mx-auto max-w-full" />}
        {tab === '正文' && <><ErrorNotice error={text.error} /><p className="whitespace-pre-wrap break-words">{text.isPending ? '加载中…' : text.data || '未提取到正文'}</p></>}
        {tab === '摘要' && <SummaryPanel bookmarkId={id} snapshotId={sid} summaries={item.summaries} job={item.summary_job} />}
      </section>
      <ErrorNotice error={history.error || del.error} />
      {confirmId === sid ? <div className="flex items-center gap-2">
        <button className={btnDanger} disabled={del.isPending} onClick={() => del.mutate(sid, { onSuccess: () => navigate(detail, { replace: true }) })}>
          确认删除此版本
        </button>
        <button className={btnSecondary} onClick={() => setConfirmId(undefined)}>取消</button>
      </div> : <button className={btnDanger} onClick={() => setConfirmId(sid)}>删除此版本…</button>}
    </div>
  )
}
