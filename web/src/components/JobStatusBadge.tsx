import type { Job } from '../api/types'

type Props = Pick<Job, 'status' | 'result'> & { kind?: string }

const styles = {
  queued: 'bg-slate-100 text-slate-700',
  running: 'bg-blue-100 text-blue-800',
  created: 'bg-green-100 text-green-800',
  unchanged: 'bg-emerald-50 text-emerald-800',
  failed: 'bg-red-100 text-red-800',
} as const

/** 任务状态标签。完成的任务按结果区分“新版本”和“内容未变化”。 */
export default function JobStatusBadge({ status, result, kind }: Props) {
  let key: keyof typeof styles
  let text: string
  switch (status) {
    case 'queued': key = 'queued'; text = '排队中'; break
    case 'running': key = 'running'; text = '运行中'; break
    case 'failed': key = 'failed'; text = '失败'; break
    default:
      key = result === 'unchanged' ? 'unchanged' : 'created'
      text = kind === 'summarize' ? '摘要已生成' : result === 'unchanged' ? '内容未变化' : '已保存新版本'
  }
  return <span className={`inline-block whitespace-nowrap rounded px-2 py-0.5 text-xs font-medium ${styles[key]}`}>{text}</span>
}
