import { useMutation, useQueryClient } from '@tanstack/react-query'
import { useState } from 'react'
import { Navigate, useNavigate } from 'react-router'
import { api } from '../api/client'
import { qk, useAuthStatus } from '../api/hooks'
import type { AuthStatus } from '../api/types'
import ErrorNotice from '../components/ErrorNotice'
import { btnPrimary, card, input, label } from '../lib/ui'

function AuthShell({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <div className="flex min-h-screen items-center justify-center bg-slate-50 px-4">
      <div className={`${card} w-full max-w-sm`}>
        <h1 className="mb-4 text-xl font-semibold">{title}</h1>
        {children}
      </div>
    </div>
  )
}

/** 登录和 setup 成功后，把状态写进缓存再跳转，避免路由守卫读到旧状态后又弹回登录页。 */
function useFinishAuth() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  return (status: AuthStatus) => {
    qc.setQueryData(qk.auth, status)
    navigate('/', { replace: true })
  }
}

export function LoginPage() {
  const { data: status } = useAuthStatus()
  const finish = useFinishAuth()
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')

  const login = useMutation({
    mutationFn: () => api<AuthStatus>('POST', '/api/auth/login', { username, password }),
    onSuccess: finish,
  })

  if (status?.setup_required) return <Navigate to="/setup" replace />
  if (status?.authenticated) return <Navigate to="/" replace />

  return (
    <AuthShell title="登录">
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          login.mutate()
        }}
      >
        <div>
          <label htmlFor="username" className={label}>
            用户名
          </label>
          <input
            id="username"
            className={input}
            autoComplete="username"
            autoFocus
            required
            value={username}
            onChange={(e) => setUsername(e.target.value)}
          />
        </div>
        <div>
          <label htmlFor="password" className={label}>
            密码
          </label>
          <input
            id="password"
            className={input}
            type="password"
            autoComplete="current-password"
            required
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
        </div>
        <ErrorNotice error={login.error} />
        <button type="submit" className={`${btnPrimary} w-full`} disabled={login.isPending}>
          {login.isPending ? '登录中…' : '登录'}
        </button>
      </form>
    </AuthShell>
  )
}

export function SetupPage() {
  const { data: status } = useAuthStatus()
  const finish = useFinishAuth()
  const [token, setToken] = useState('')
  const [username, setUsername] = useState('')
  const [password, setPassword] = useState('')
  const [confirm, setConfirm] = useState('')
  const [localError, setLocalError] = useState<string | null>(null)

  const setup = useMutation({
    mutationFn: () => api<AuthStatus>('POST', '/api/auth/setup', { token: token.trim(), username, password }),
    onSuccess: finish,
  })

  if (status && !status.setup_required) {
    return <Navigate to={status.authenticated ? '/' : '/login'} replace />
  }

  return (
    <AuthShell title="首次设置">
      <p className="mb-4 text-sm text-slate-600">
        服务启动时会在日志里打印一次性的 setup token，请复制到下面。
      </p>
      <form
        className="space-y-4"
        onSubmit={(e) => {
          e.preventDefault()
          if (password !== confirm) {
            setLocalError('两次输入的密码不一致')
            return
          }
          setLocalError(null)
          setup.mutate()
        }}
      >
        <div>
          <label htmlFor="token" className={label}>
            Setup token
          </label>
          <input
            id="token"
            className={`${input} font-mono`}
            autoComplete="off"
            autoFocus
            required
            value={token}
            onChange={(e) => setToken(e.target.value)}
          />
        </div>
        <div>
          <label htmlFor="username" className={label}>
            用户名
          </label>
          <input
            id="username"
            className={input}
            autoComplete="username"
            required
            maxLength={64}
            value={username}
            onChange={(e) => setUsername(e.target.value)}
          />
        </div>
        <div>
          <label htmlFor="password" className={label}>
            密码（至少 8 个字符）
          </label>
          <input
            id="password"
            className={input}
            type="password"
            autoComplete="new-password"
            required
            minLength={8}
            value={password}
            onChange={(e) => setPassword(e.target.value)}
          />
        </div>
        <div>
          <label htmlFor="confirm" className={label}>
            确认密码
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
        <ErrorNotice error={setup.error} />
        <button type="submit" className={`${btnPrimary} w-full`} disabled={setup.isPending}>
          {setup.isPending ? '提交中…' : '完成设置'}
        </button>
      </form>
    </AuthShell>
  )
}
