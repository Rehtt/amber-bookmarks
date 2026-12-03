import { useState } from 'react'
import { useSettings } from '../api/hooks'
import type { BookmarkInput, BookmarkPatch } from '../api/types'
import { bookmarkPatch, sameField } from '../lib/bookmarkPatch'
import { intervalFormError } from '../lib/format'
import { btnPrimary, input, label } from '../lib/ui'
import ErrorNotice from './ErrorNotice'
import IntervalSelect from './IntervalSelect'
import TagInput from './TagInput'

type Props = {
  initial: BookmarkInput
  submitLabel: string
  pending: boolean
  /** 提交失败时由调用方传入的服务端错误 */
  error?: unknown
  /** 渲染在提交按钮旁边，例如取消或删除 */
  children?: React.ReactNode
} & (
  | { onSubmit: (input: BookmarkInput) => void; onEdit?: never }
  | { onEdit: (patch: BookmarkPatch) => void; onSubmit?: never }
)

// 设置还没加载出来时的兜底范围。服务端始终会再校验一次，开发模式下它的下限是 1 分钟。
const FALLBACK_MIN_INTERVAL = 60
const FALLBACK_MAX_INTERVAL = 525600

function validate(v: BookmarkInput, initial: BookmarkInput, isNew: boolean, min: number, max: number): string | null {
  if (!v.url.trim()) return '请输入 URL'
  return intervalFormError(v.snapshot_interval_minutes, initial.snapshot_interval_minutes, min, max, isNew)
}

/** 新建和编辑共用。组件内部持有表单状态，调用方想重置时改 key。 */
export default function BookmarkForm({ initial, submitLabel, pending, error, onSubmit, onEdit, children }: Props) {
  const settings = useSettings().data
  const minInterval = settings?.min_interval_minutes ?? FALLBACK_MIN_INTERVAL
  const maxInterval = settings?.max_interval_minutes ?? FALLBACK_MAX_INTERVAL
  const [edits, setEdits] = useState<Partial<BookmarkInput>>({})
  const values = { ...initial, ...edits }
  const [localError, setLocalError] = useState<string | null>(null)
  const set = <K extends keyof BookmarkInput>(key: K, value: BookmarkInput[K]) => setEdits((previous) => {
    const next = { ...previous, [key]: value }
    if (sameField(value, initial[key])) delete next[key]
    return next
  })

  // 编辑模式下没有任何改动时禁用保存，避免点了没有反应。
  const unchanged = onEdit !== undefined && Object.keys(bookmarkPatch(initial, values)).length === 0

  const submit = (e: React.SubmitEvent<HTMLFormElement>) => {
    e.preventDefault()
    const problem = validate(values, initial, onSubmit !== undefined, minInterval, maxInterval)
    setLocalError(problem)
    if (problem) return
    if (onSubmit) {
      onSubmit({ ...values, url: values.url.trim() })
    } else {
      if (!unchanged) onEdit(bookmarkPatch(initial, values))
    }
  }

  return (
    // noValidate：由 validate 统一给出提示。原生校验会在 validate 之前拦住提交，
    // 已存的低于下限的间隔会让数字框的 min 校验失败，连其他字段也保存不了。URL 的格式错误由服务端返回 invalid_url。
    <form onSubmit={submit} noValidate className="space-y-4">
      <div>
        <label htmlFor="bm-url" className={label}>
          URL
        </label>
        <input
          id="bm-url"
          className={input}
          type="url"
          required
          placeholder="https://example.com/"
          value={values.url}
          onChange={(e) => set('url', e.target.value)}
        />
      </div>
      <div>
        <label htmlFor="bm-title" className={label}>
          标题
        </label>
        <input
          id="bm-title"
          className={input}
          maxLength={500}
          placeholder="留空时，抓取快照后用页面标题补全"
          value={values.title}
          onChange={(e) => set('title', e.target.value)}
        />
      </div>
      <div>
        <label htmlFor="bm-desc" className={label}>
          描述
        </label>
        <textarea
          id="bm-desc"
          className={input}
          rows={3}
          maxLength={5000}
          placeholder="留空时，抓取快照后用页面描述补全"
          value={values.description}
          onChange={(e) => set('description', e.target.value)}
        />
      </div>
      <div>
        <label htmlFor="bm-tags" className={label}>
          标签
        </label>
        <TagInput id="bm-tags" value={values.tags} onChange={(t) => set('tags', t)} />
      </div>
      <div>
        <label htmlFor="bm-interval" className={label}>
          自动更新间隔
        </label>
        <IntervalSelect
          id="bm-interval"
          min={minInterval}
          max={maxInterval}
          value={values.snapshot_interval_minutes}
          onChange={(v) => set('snapshot_interval_minutes', v)}
        />
      </div>
      {values.snapshot_now !== undefined && (
        <label className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={values.snapshot_now} onChange={(e) => set('snapshot_now', e.target.checked)} />
          保存后立即抓取快照
        </label>
      )}
      {localError && (
        <div role="alert" className="rounded-md border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-800">
          {localError}
        </div>
      )}
      <ErrorNotice error={error} />
      <div className="flex items-center gap-3">
        <button type="submit" className={btnPrimary} disabled={pending || unchanged}>
          {pending ? '保存中…' : submitLabel}
        </button>
        {children}
      </div>
    </form>
  )
}
