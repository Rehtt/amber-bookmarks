import { QueryClientProvider } from '@tanstack/react-query'
import { StrictMode } from 'react'
import { createRoot } from 'react-dom/client'
import { BrowserRouter } from 'react-router'
import App from './App.tsx'
import { setUnauthorizedHandler } from './api/client'
import { createQueryClient, qk } from './api/hooks'
import type { AuthStatus } from './api/types'
import './index.css'

const queryClient = createQueryClient()

// 请求收到 401 说明会话已失效（过期、在别处改了密码、被 passwd 重置）。
// 把登录状态改成未登录，路由守卫会跳转到 /login。
setUnauthorizedHandler(() => {
  queryClient.setQueryData<AuthStatus>(qk.auth, { setup_required: false, authenticated: false })
})

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <QueryClientProvider client={queryClient}>
      <BrowserRouter>
        <App />
      </BrowserRouter>
    </QueryClientProvider>
  </StrictMode>,
)
