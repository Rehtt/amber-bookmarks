import { useMutation, useQuery } from '@tanstack/react-query'
import { useRef, useState } from 'react'
import { api } from '../api/client'
import {
  useAPITokens,
  useCreateAPIToken,
  useImportBookmarks,
  useRevokeAPIToken,
  useSettings,
  useTestLLM,
  useUpdateSettings,
} from '../api/hooks'
import type { CreatedAPIToken, Settings } from '../api/types'
import ErrorNotice from '../components/ErrorNotice'
import IntervalSelect from '../components/IntervalSelect'
import { formatTime, intervalError } from '../lib/format'
import { invalidSettingLabels, llmFormError, llmFormFrom, llmPatch, llmTestBody, type LLMForm } from '../lib/llmSettings'
import { btnDanger, btnPrimary, btnSecondary, card, input, label } from '../lib/ui'

export default function SettingsPage() {
  const settings = useSettings()
  return (
    <div className="mx-auto max-w-lg space-y-6">
      <h1 className="text-2xl font-semibold">设置</h1>
      <ErrorNotice error={settings.error} />
      {settings.data && <IntervalForm settings={settings.data} />}
      {settings.data && <BrowserSettings settings={settings.data} />}
      {settings.data && <ProxySettingsForm settings={settings.data} />}
      {settings.data && <LLMSettingsForm settings={settings.data} />}
      <BookmarkTransferForm />
      <APITokenSettings />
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
          if (!problem) update.mutate({ snapshot_interval_minutes: value })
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

interface BrowserStatus {
  source: 'missing' | 'explicit' | 'system' | 'managed'
  version: string
  path: string
  detection_error?: string
  downloading: boolean
  downloaded: number
  total: number
  error?: string
  latest: boolean
}

const browserSources = {
  missing: '未找到浏览器内核',
  explicit: '指定路径',
  system: '系统浏览器',
  managed: 'Amber 下载',
}

function BrowserSettings({ settings }: { settings: Settings }) {
  const update = useUpdateSettings()
  const browser = useQuery({
    queryKey: ['browser'],
    queryFn: () => api<BrowserStatus>('GET', '/api/settings/browser'),
    refetchInterval: (query) => query.state.data?.downloading ? 2000 : false,
    refetchOnMount: 'always',
  })
  const download = useMutation({
    mutationFn: () => api<void>('POST', '/api/settings/browser/download'),
    onSuccess: () => browser.refetch(),
  })
  const status = browser.data
  const explicit = status?.source === 'explicit'
  const busy = status?.downloading || download.isPending
  const action = status?.source === 'managed' ? '检查并更新' : '下载内核'

  return (
    <section className={card}>
      <h2 className="mb-2 text-base font-semibold">浏览器内核</h2>
      <div className="space-y-3 text-sm">
        {browser.isPending && <p>正在检测…</p>}
        {status && (
          <div className="space-y-1">
            <p>{browserSources[status.source]} {status.version}</p>
            {status.path && <p className="break-all font-mono text-xs text-slate-500">{status.path}</p>}
            {status.detection_error && <p role="alert" className="text-red-700">{status.detection_error}</p>}
            {explicit && <p className="text-slate-500">由启动参数 --chrome-path 管理，下载和更新已禁用。</p>}
            {status.downloading && (
              <div role="status">
                <progress className="w-full accent-amber-600" aria-label="内核下载进度"
                  value={status.total ? status.downloaded : undefined} max={status.total || 1} />
                <p>
                  {status.total > 0 && status.downloaded === status.total ? '正在验证和安装' : '正在下载'}
                  {' · '}{(status.downloaded / 1048576).toFixed(1)} MiB
                  {status.total > 0 && ' / ' + (status.total / 1048576).toFixed(1) + ' MiB'}
                </p>
              </div>
            )}
            {status.latest && !busy && <p role="status" className="text-green-700">已是最新版本</p>}
            {status.error && !busy && <p role="alert" className="break-all text-red-700">{status.error}</p>}
          </div>
        )}
        <ErrorNotice error={browser.error || download.error || update.error} />
        <label className="flex items-center gap-2">
          <input type="checkbox" checked={!explicit && settings.browser_auto_download}
            disabled={!status || explicit || update.isPending}
            onChange={(event) => update.mutate({ browser_auto_download: event.target.checked })} />
          缺少浏览器内核时自动下载
        </label>
        <div className="flex gap-2">
          {status && !explicit && (
            <button className={btnPrimary} disabled={busy} onClick={() => download.mutate()}>
              {busy ? '处理中…' : status.error || download.error ? '重试' : action}
            </button>
          )}
          <button className={btnSecondary} disabled={browser.isFetching} onClick={() => void browser.refetch()}>
            重新检测
          </button>
        </div>
      </div>
    </section>
  )
}

function ProxySettingsForm({ settings }: { settings: Settings }) {
  const [proxyURL, setProxyURL] = useState(settings.proxy_url)
  const update = useUpdateSettings()
  const changed = proxyURL !== settings.proxy_url

  return (
    <section className={card}>
      <h2 className="mb-1 text-base font-semibold">网络代理</h2>
      <p id="proxy-url-hint" className="mb-4 text-sm text-slate-500">
        快照抓取、内核下载和 LLM 请求使用此代理，支持 http、https、socks5 和 socks5h。留空时抓取直连，内核下载和 LLM 沿用环境变量中的代理设置（未配置则直连）。
      </p>
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          if (!changed || update.isPending) return
          update.mutate({ proxy_url: proxyURL }, { onSuccess: (data) => setProxyURL(data.proxy_url) })
        }}
      >
        <div>
          <label htmlFor="proxy-url" className={label}>代理地址</label>
          <input
            id="proxy-url"
            className={input}
            autoComplete="off"
            aria-describedby="proxy-url-hint"
            placeholder="socks5://127.0.0.1:1080"
            value={proxyURL}
            disabled={update.isPending}
            onChange={(e) => {
              setProxyURL(e.target.value)
              update.reset()
            }}
          />
        </div>
        <ErrorNotice error={update.error} />
        {update.isSuccess && !changed && <p role="status" className="text-sm text-green-700">已保存</p>}
        <button type="submit" className={btnPrimary} disabled={update.isPending || !changed}>
          {update.isPending ? '保存中…' : '保存'}
        </button>
      </form>
    </section>
  )
}

function LLMSettingsForm({ settings }: { settings: Settings }) {
  const [form, setForm] = useState<LLMForm>(() => llmFormFrom(settings))
  const [localError, setLocalError] = useState<string | null>(null)
  const update = useUpdateSettings()
  const test = useTestLLM()
  const patch = llmPatch(settings, form)
  const changed = Object.keys(patch).length > 0
  const set = (v: Partial<LLMForm>) => {
    setForm((f) => ({ ...f, ...v }))
    update.reset()
  }
  const keyHint = settings.has_api_key
    ? `已配置${settings.api_key_last4 ? `，末 4 位 ${settings.api_key_last4}` : ''}，留空保持不变`
    : '尚未配置'

  return (
    <section className={card}>
      <h2 className="mb-1 text-base font-semibold">摘要与 LLM</h2>
      <p className="mb-4 text-sm text-slate-500">
        使用 OpenAI 兼容的接口为快照生成摘要。页面正文会发送到这里配置的服务。
      </p>
      {settings.invalid_llm_settings && settings.invalid_llm_settings.length > 0 && (
        <div role="alert" className="mb-3 rounded-md border border-amber-200 bg-amber-50 px-3 py-2 text-sm text-amber-900">
          已保存的摘要设置有无效值（{invalidSettingLabels(settings.invalid_llm_settings)}），当前显示的是默认值，自动摘要已暂停。
          保存一次即可恢复。
        </div>
      )}
      <form
        noValidate
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          update.reset()
          const problem = llmFormError(settings, form)
          setLocalError(problem)
          // 保存成功后用服务端返回的设置重置表单：key 输入框清空，changed 变为 false，“已保存”才会显示。
          if (!problem && changed) update.mutate(patch, { onSuccess: (data) => setForm(llmFormFrom(data)) })
        }}
      >
        <label className="flex items-center gap-2 text-sm">
          <input type="checkbox" checked={form.autoSummarize} onChange={(e) => set({ autoSummarize: e.target.checked })} />
          新版本快照保存后自动生成摘要
        </label>
        <div>
          <label htmlFor="llm-base-url" className={label}>接口地址</label>
          <input id="llm-base-url" className={input} placeholder="https://api.openai.com/v1" value={form.baseURL}
            onChange={(e) => set({ baseURL: e.target.value })} />
        </div>
        <div>
          <label htmlFor="llm-model" className={label}>模型</label>
          <input id="llm-model" className={input} value={form.model} onChange={(e) => set({ model: e.target.value })} />
        </div>
        <div>
          <label htmlFor="llm-key" className={label}>API key</label>
          {settings.api_key_from_env ? (
            <p className="text-sm text-slate-600">由环境变量提供，不能在这里修改（{keyHint}）。</p>
          ) : (
            <>
              <input id="llm-key" className={input} type="password" autoComplete="off" placeholder={keyHint}
                value={form.apiKey} onChange={(e) => set({ apiKey: e.target.value, clearKey: false })} />
              {settings.has_api_key && (
                <label className="mt-2 flex items-center gap-2 text-sm text-slate-600">
                  <input type="checkbox" checked={form.clearKey} disabled={form.apiKey !== ''}
                    onChange={(e) => set({ clearKey: e.target.checked })} />
                  清除已保存的 key
                </label>
              )}
            </>
          )}
        </div>
        <div>
          <label htmlFor="llm-max" className={label}>最大输入字符数</label>
          <input id="llm-max" className={input} inputMode="numeric" value={form.maxInputChars}
            onChange={(e) => set({ maxInputChars: e.target.value })} />
          <p className="mt-1 text-xs text-slate-500">
            {settings.min_llm_max_input_chars} 到 {settings.max_llm_max_input_chars}，超出的正文会被截断。
          </p>
        </div>
        <div>
          <label htmlFor="llm-lang" className={label}>摘要语言</label>
          <input id="llm-lang" className={input} value={form.language} onChange={(e) => set({ language: e.target.value })} />
        </div>
        <div>
          <label htmlFor="llm-prompt" className={label}>提示词（任务说明）</label>
          <textarea id="llm-prompt" className={input} rows={4} placeholder={settings.default_summary_prompt}
            value={form.prompt} onChange={(e) => set({ prompt: e.target.value })} />
          <p className="mt-1 text-xs text-slate-500">
            留空使用内置默认（见占位文字）。语言要求和防提示注入的安全规则固定追加，这里改不了。
          </p>
        </div>
        {localError && (
          <div role="alert" className="rounded-md border border-red-200 bg-red-50 px-3 py-2 text-sm text-red-800">{localError}</div>
        )}
        <ErrorNotice error={update.error} />
        {update.isSuccess && !changed && <p role="status" className="text-sm text-green-700">已保存</p>}
        {test.data && (
          <p role="status" className={`text-sm ${test.data.ok ? 'text-green-700' : 'text-red-700'}`}>
            {test.data.ok ? `连接成功（${test.data.model}，${test.data.latency_ms} ms）` : test.data.message}
          </p>
        )}
        <ErrorNotice error={test.error} />
        <div className="flex gap-3">
          <button type="submit" className={btnPrimary} disabled={update.isPending || !changed}>
            {update.isPending ? '保存中…' : '保存'}
          </button>
          <button type="button" className={btnSecondary} disabled={test.isPending}
            onClick={() => { test.reset(); test.mutate(llmTestBody(settings, form)) }}>
            {test.isPending ? '测试中…' : '测试连接'}
          </button>
        </div>
      </form>
    </section>
  )
}

function BookmarkTransferForm() {
  const fileInput = useRef<HTMLInputElement>(null)
  const [file, setFile] = useState<File | null>(null)
  const [snapshotNow, setSnapshotNow] = useState(false)
  const importBookmarks = useImportBookmarks()
  const fileTooLarge = file !== null && file.size > 16 * 1024 * 1024
  const result = importBookmarks.data

  return (
    <section className={card}>
      <h2 className="mb-4 text-base font-semibold">导入和导出</h2>
      <a href="/api/export" download className={btnSecondary}>导出书签</a>
      <form
        className="mt-4 space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          if (!file || fileTooLarge || importBookmarks.isPending) return
          importBookmarks.mutate({ file, snapshotNow }, {
            onSuccess: () => {
              if (fileInput.current) fileInput.current.value = ''
              setFile(null)
            },
          })
        }}
      >
        <div>
          <label htmlFor="import-file" className={label}>书签 HTML 文件</label>
          <input
            id="import-file"
            ref={fileInput}
            className={input}
            type="file"
            accept=".html,.htm,text/html"
            disabled={importBookmarks.isPending}
            onChange={(e) => {
              setFile(e.target.files?.[0] ?? null)
              importBookmarks.reset()
            }}
          />
        </div>
        <div>
          <label className="flex items-center gap-2 text-sm">
            <input
              type="checkbox"
              checked={snapshotNow}
              disabled={importBookmarks.isPending}
              aria-describedby="import-snapshot-hint"
              onChange={(e) => setSnapshotNow(e.target.checked)}
            />
            立即抓取导入的新书签
          </label>
          <p id="import-snapshot-hint" className="mt-1 text-xs text-slate-500">不勾选时按自动更新间隔抓取。</p>
        </div>
        <ErrorNotice error={fileTooLarge ? new Error('文件大小不能超过 16 MiB') : importBookmarks.error} />
        {result && (
          <div className="space-y-2 text-sm">
            <p role="status" className="text-green-700">新建 {result.created}、合并 {result.merged}、跳过 {result.skipped}</p>
            {result.errors.length > 0 && (
              <ul className="list-disc space-y-1 pl-5 text-slate-600">
                {result.errors.map(({ url, reason }, index) => (
                  <li key={index} className="break-all">{url ? `${url}（${reason}）` : reason}</li>
                ))}
              </ul>
            )}
            {result.skipped > result.errors.length && <p className="text-slate-500">仅显示前 20 条</p>}
          </div>
        )}
        <button type="submit" className={btnPrimary} disabled={!file || fileTooLarge || importBookmarks.isPending}>
          {importBookmarks.isPending ? '导入中…' : '导入书签'}
        </button>
      </form>
    </section>
  )
}

function APITokenSettings() {
  const [name, setName] = useState('')
  const [nameError, setNameError] = useState<Error | null>(null)
  const [created, setCreated] = useState<CreatedAPIToken | null>(null)
  const tokens = useAPITokens()
  const create = useCreateAPIToken(setCreated)
  const revoke = useRevokeAPIToken()

  return (
    <section className={card}>
      <h2 className="mb-1 text-base font-semibold">插件令牌</h2>
      <p className="mb-4 text-sm text-slate-500">
        令牌用于浏览器插件，安装方法见仓库的 <code>extension/</code> 目录。
      </p>
      <form
        className="space-y-2"
        onSubmit={(e) => {
          e.preventDefault()
          if (create.isPending) return
          // 与后端一致，去除 Unicode 空白后按码点计数。
          const trimmedName = name.replace(/^\p{White_Space}+|\p{White_Space}+$/gu, '')
          if (!trimmedName || [...trimmedName].length > 64) {
            setNameError(new Error('令牌名称须为 1 到 64 个字符'))
            return
          }
          setNameError(null)
          create.mutate(trimmedName, { onSuccess: () => setName('') })
        }}
      >
        <label htmlFor="token-name" className={label}>令牌名称</label>
        <div className="flex gap-2">
          <input
            id="token-name"
            className={`${input} min-w-0`}
            value={name}
            disabled={create.isPending}
            onChange={(e) => {
              setName(e.target.value)
              setNameError(null)
              create.reset()
            }}
          />
          <button type="submit" className={`${btnPrimary} shrink-0`} disabled={create.isPending}>
            {create.isPending ? '创建中…' : '创建令牌'}
          </button>
        </div>
        <ErrorNotice error={nameError ?? create.error} />
      </form>
      {created && <CreatedAPITokenNotice key={created.id} token={created.token} />}
      <div className="mt-4 space-y-2">
        <ErrorNotice error={tokens.error} />
        <ErrorNotice error={revoke.error} />
        {tokens.isPending && <p className="text-sm text-slate-500">加载中…</p>}
        {tokens.data?.length === 0 && <p className="text-sm text-slate-500">还没有插件令牌。</p>}
        {tokens.data && tokens.data.length > 0 && (
          <ul className="divide-y divide-slate-100">
            {tokens.data.map((item) => (
              <li key={item.id} className="flex items-start justify-between gap-3 py-3">
                <div className="min-w-0">
                  <p className="break-all text-sm font-medium">{item.name}</p>
                  <p className="mt-1 text-xs text-slate-500">创建于 {formatTime(item.created_at)}</p>
                  <p className="text-xs text-slate-500">
                    {item.last_used_at === null ? '从未使用' : `最近使用于 ${formatTime(item.last_used_at)}`}
                  </p>
                </div>
                <button
                  type="button"
                  className={`${btnDanger} shrink-0`}
                  disabled={revoke.isPending}
                  onClick={() => {
                    if (!window.confirm(`确认吊销令牌“${item.name}”？`)) return
                    revoke.mutate(item.id, {
                      onSuccess: () => setCreated((value) => value?.id === item.id ? null : value),
                    })
                  }}
                >
                  {revoke.isPending && revoke.variables === item.id ? '吊销中…' : '吊销'}
                </button>
              </li>
            ))}
          </ul>
        )}
      </div>
    </section>
  )
}

function CreatedAPITokenNotice({ token }: { token: string }) {
  const [copied, setCopied] = useState(false)
  const [copyError, setCopyError] = useState<Error | null>(null)

  return (
    <div className="mt-4 space-y-2 rounded-md border border-slate-200 bg-slate-50 p-3">
      <p role="status" className="text-sm">令牌只显示这一次，请立即复制。</p>
      <div className="flex items-center gap-2">
        <code className="min-w-0 flex-1 break-all text-sm select-all">{token}</code>
        <button
          type="button"
          className={`${btnSecondary} shrink-0`}
          onClick={async () => {
            try {
              await navigator.clipboard.writeText(token)
              setCopied(true)
              setCopyError(null)
            } catch {
              setCopied(false)
              setCopyError(new Error('复制失败，请手动复制令牌。'))
            }
          }}
        >
          复制
        </button>
      </div>
      {copied && <p role="status" className="text-sm text-green-700">已复制</p>}
      <ErrorNotice error={copyError} />
    </div>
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
