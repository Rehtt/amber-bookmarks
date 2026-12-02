import tailwindcss from '@tailwindcss/vite'
import react from '@vitejs/plugin-react'
import { defineConfig } from 'vite'

// 开发时把后端路径转发到 Go 服务。保持默认 changeOrigin: false，
// 转发后的 Host 仍是 localhost:5173，与浏览器的 Origin 一致，后续 CrossOriginProtection 才能通过。
const backend = 'http://127.0.0.1:8080'

export default defineConfig({
  plugins: [react(), tailwindcss()],
  server: {
    proxy: {
      '/api': backend,
      '/archive': backend,
      '/healthz': backend,
    },
  },
})
