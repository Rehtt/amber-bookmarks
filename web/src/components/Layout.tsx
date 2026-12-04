import { useMutation, useQueryClient } from '@tanstack/react-query'
import { NavLink, Outlet, useNavigate } from 'react-router'
import { api } from '../api/client'
import { qk, useAuthStatus } from '../api/hooks'
import type { AuthStatus } from '../api/types'
import { btnSecondary } from '../lib/ui'

const navClass = ({ isActive }: { isActive: boolean }) =>
  `rounded-md px-3 py-1.5 text-sm font-medium ${isActive ? 'bg-blue-50 text-blue-700' : 'text-slate-600 hover:bg-slate-100'}`

export default function Layout() {
  const qc = useQueryClient()
  const navigate = useNavigate()
  const { data: status } = useAuthStatus()

  const logout = useMutation({
    mutationFn: () => api<void>('POST', '/api/auth/logout'),
    onSuccess: () => {
      // 清掉登录后的数据，避免下一个登录的人短暂看到上一个会话的缓存。
      qc.removeQueries({ queryKey: qk.bookmarks })
      qc.removeQueries({ queryKey: qk.tags })
      qc.setQueryData<AuthStatus>(qk.auth, { setup_required: false, authenticated: false })
      navigate('/login', { replace: true })
    },
  })

  return (
    <div className="min-h-screen bg-slate-50 text-slate-900">
      <header className="border-b border-slate-200 bg-white">
        <div className="mx-auto flex max-w-6xl items-center gap-4 px-4 py-3">
          <span className="text-lg font-semibold">Amber</span>
          <nav className="flex gap-1" aria-label="主导航">
            <NavLink to="/" end className={navClass}>
              书签
            </NavLink>
            <NavLink to="/tags" className={navClass}>
              标签
            </NavLink>
            <NavLink to="/jobs" className={navClass}>
              任务
            </NavLink>
            <NavLink to="/settings" className={navClass}>
              设置
            </NavLink>
          </nav>
          <div className="ml-auto flex items-center gap-3 text-sm text-slate-500">
            {status?.username && <span>{status.username}</span>}
            <button className={btnSecondary} onClick={() => logout.mutate()} disabled={logout.isPending}>
              登出
            </button>
          </div>
        </div>
      </header>
      <main className="mx-auto max-w-6xl px-4 py-6">
        <Outlet />
      </main>
    </div>
  )
}
