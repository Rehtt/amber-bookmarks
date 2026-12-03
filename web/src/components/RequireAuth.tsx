import { Navigate, Outlet } from 'react-router'
import { useAuthStatus } from '../api/hooks'
import ErrorNotice from './ErrorNotice'

/** 路由守卫：未设置管理员跳到 /setup，未登录跳到 /login。 */
export default function RequireAuth() {
  const { data, error, isPending } = useAuthStatus()
  if (isPending) return <p className="p-8 text-center text-slate-500">加载中…</p>
  if (error) {
    return (
      <div className="mx-auto max-w-md p-8">
        <ErrorNotice error={error} />
      </div>
    )
  }
  if (data.setup_required) return <Navigate to="/setup" replace />
  if (!data.authenticated) return <Navigate to="/login" replace />
  return <Outlet />
}
