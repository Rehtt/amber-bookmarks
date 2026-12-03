import { useMutation } from '@tanstack/react-query'
import { useState } from 'react'
import { api } from '../api/client'
import { useSettings, useUpdateSettings } from '../api/hooks'
import type { Settings } from '../api/types'
import ErrorNotice from '../components/ErrorNotice'
import IntervalSelect from '../components/IntervalSelect'
import { intervalError } from '../lib/format'
import { btnPrimary, card, input, label } from '../lib/ui'

export default function SettingsPage() {
  const settings = useSettings()
  return (
    <div className="mx-auto max-w-lg space-y-6">
      <h1 className="text-2xl font-semibold">设置</h1>
      <ErrorNotice error={settings.error} />
      {settings.data && <IntervalForm settings={settings.data} />}
      <ChangePasswordForm />
    </div>
  )
}

function IntervalForm({ settings }: { settings: Settings }) {
  const [value, setValue] = useState<number>(settings.snapshot_interval_minutes)
  const [localError, setLocalError] = useState<string | null>(null)
  const update = useUpdateSettings()
  // 已保存的值损坏时，即使选的恰好是默认值也允许保存，用来覆盖它。
  const changed = value !== settings.snapshot_interval_minutes || settings.invalid_stored_value === true

  return (
    <section className={card}>
      <h2 className="mb-1 text-base font-semibold">默认快照间隔</h2>
      {settings.invalid_stored_value && (
        <div role="alert" className="mb-3 rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-900">
          已保存的默认间隔无效，自动更新已暂停。选择一个值并保存即可恢复。
        </div>
      )}
      <p className="mb-4 text-sm text-slate-500">
        继承全局的书签按这个间隔自动更新，选“关闭”则不自动更新。单个书签可以在自己的页面里覆盖。
      </p>
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          update.reset()
          const problem = intervalError(value, settings.min_interval_minutes, settings.max_interval_minutes)
          setLocalError(problem)
          if (!problem) update.mutate(value)
        }}
      >
        <IntervalSelect
          id="default-interval"
          allowInherit={false}
          min={settings.min_interval_minutes}
          max={settings.max_interval_minutes}
          value={value}
          onChange={(v) => {
            setValue(v ?? 0)
            update.reset()
          }}
        />
        {localError && (
          <div role="alert" className="rounded-md border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-800">
            {localError}
          </div>
        )}
        <ErrorNotice error={update.error} />
        {update.isSuccess && !changed && (
          <p role="status" className="text-sm text-green-700">
            已保存
          </p>
        )}
        <button type="submit" className={btnPrimary} disabled={update.isPending || !changed}>
          {update.isPending ? '保存中…' : '保存'}
        </button>
      </form>
    </section>
  )
}

function ChangePasswordForm() {
  const [current, setCurrent] = useState('')
  const [next, setNext] = useState('')
  const [confirm, setConfirm] = useState('')
  const [localError, setLocalError] = useState<string | null>(null)

  const change = useMutation({
    mutationFn: () =>
      api<void>('POST', '/api/auth/password', { current_password: current, new_password: next }),
    onSuccess: () => {
      setCurrent('')
      setNext('')
      setConfirm('')
    },
  })

  return (
    <section className={card}>
      <h2 className="mb-1 text-base font-semibold">修改密码</h2>
      <p className="mb-4 text-sm text-slate-500">修改后，其他已登录的设备会退出登录。</p>
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          change.reset()
          if (next !== confirm) {
            setLocalError('两次输入的新密码不一致')
            return
          }
          setLocalError(null)
          change.mutate()
        }}
      >
        <div>
          <label htmlFor="current" className={label}>
            当前密码
          </label>
          <input
            id="current"
            className={input}
            type="password"
            autoComplete="current-password"
            required
            value={current}
            onChange={(e) => setCurrent(e.target.value)}
          />
        </div>
        <div>
          <label htmlFor="new" className={label}>
            新密码（至少 8 个字符）
          </label>
          <input
            id="new"
            className={input}
            type="password"
            autoComplete="new-password"
            required
            minLength={8}
            value={next}
            onChange={(e) => setNext(e.target.value)}
          />
        </div>
        <div>
          <label htmlFor="confirm" className={label}>
            确认新密码
          </label>
          <input
            id="confirm"
            className={input}
            type="password"
            autoComplete="new-password"
            required
            value={confirm}
            onChange={(e) => setConfirm(e.target.value)}
          />
        </div>
        {localError && (
          <div role="alert" className="rounded-md border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-800">
            {localError}
          </div>
        )}
        <ErrorNotice error={change.error} />
        {change.isSuccess && (
          <p role="status" className="text-sm text-green-700">
            密码已修改
          </p>
        )}
        <button type="submit" className={btnPrimary} disabled={change.isPending}>
          {change.isPending ? '提交中…' : '修改密码'}
        </button>
      </form>
    </section>
  )
}
