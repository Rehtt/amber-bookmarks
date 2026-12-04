import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { renderToStaticMarkup } from 'react-dom/server'
import { MemoryRouter } from 'react-router'
import { expect, it } from 'vitest'
import type { BookmarkDetail, Snapshot } from '../api/types'
import SnapshotTimeline from './SnapshotTimeline'

const bookmark: BookmarkDetail = {
  id: 1,
  url: 'https://example.com',
  title: '示例',
  description: '',
  tags: [],
  snapshot_interval_minutes: null,
  last_checked_at: null,
  last_snapshot_at: null,
  last_error: null,
  created_at: 1,
  updated_at: 1,
  latest_snapshot: null,
  latest_job: null,
  latest_summary: null,
  latest_summary_job: null,
}

it.each([
  ['extension', 0, '插件抓取'],
  ['manual', 200, '服务器抓取'],
  ['extension', 200, '服务器抓取 · 登录状态'],
] as const)('触发方式 %s、HTTP 状态码 %i 时显示%s', (trigger, httpStatus, label) => {
  const queryClient = new QueryClient()
  queryClient.setQueryData<Snapshot[]>(['bookmarks', 'history', bookmark.id, undefined], [{
    id: 1,
    bookmark_id: bookmark.id,
    captured_at: 1,
    final_url: bookmark.url,
    http_status: httpStatus,
    page_title: bookmark.title,
    has_mhtml: false,
    trigger,
  }])

  const html = renderToStaticMarkup(
    <QueryClientProvider client={queryClient}>
      <MemoryRouter>
        <SnapshotTimeline bookmark={bookmark} />
      </MemoryRouter>
    </QueryClientProvider>,
  )

  expect(html).toContain(`>${label}</span>`)
})
