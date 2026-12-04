import { keepPreviousData, QueryClient, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, ApiError, createAPIToken, listAPITokens, revokeAPIToken } from './client'
import type {
  AuthStatus,
  Bookmark,
  BookmarkInput,
  BookmarkPatch,
  BookmarkDetail,
  CreatedAPIToken,
  SnapshotJob,
  SnapshotDetail,
  SettingsPatch,
  ImportResult,
  LLMTestResult,
  Snapshot,
  BookmarkList,
  JobList,
  JobStatus,
  RenameTagResult,
  Settings,
  SortKey,
  Tag,
} from './types'

export const qk = {
  auth: ['auth'] as const,
  bookmarks: ['bookmarks'] as const,
  bookmarkList: (p: ListParams) => ['bookmarks', 'list', p] as const,
  bookmark: (id: number) => ['bookmarks', 'detail', id] as const,
  tags: ['tags'] as const,
  settings: ['settings'] as const,
  tokens: ['tokens'] as const,
  jobs: ['jobs'] as const,
  jobList: (status: JobStatus | '') => ['jobs', 'list', status] as const,
}

export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        refetchOnWindowFocus: false,
        // 4xx 是确定的结果，不重试。
        retry: (count, err) => !(err instanceof ApiError && err.status >= 400 && err.status < 500) && count < 2,
      },
    },
  })
}

export function useAuthStatus() {
  return useQuery({ queryKey: qk.auth, queryFn: () => api<AuthStatus>('GET', '/api/auth/status') })
}

export interface ListParams {
  q: string
  tag: string
  page: number
  sort: SortKey
}

export function useBookmarkList(p: ListParams) {
  return useQuery({
    queryKey: qk.bookmarkList(p),
    queryFn: () => {
      const sp = new URLSearchParams()
      if (p.q) sp.set('q', p.q)
      if (p.tag) sp.set('tag', p.tag)
      if (p.page > 1) sp.set('page', String(p.page))
      if (p.sort !== 'newest') sp.set('sort', p.sort)
      const qs = sp.toString()
      return api<BookmarkList>('GET', `/api/bookmarks${qs ? `?${qs}` : ''}`)
    },
    placeholderData: keepPreviousData,
    refetchInterval: (q) =>
      jobPollInterval(
        (q.state.data?.items ?? []).flatMap((b) => [
          ...(b.active_job_status ? [{ status: b.active_job_status, run_at: b.active_job_run_at ?? 0 }] : []),
          ...(b.active_summary_status ? [{ status: b.active_summary_status, run_at: b.active_summary_run_at ?? 0 }] : []),
        ]),
      ),
  })
}

const JOB_POLL_MS = 2000
const MAX_JOB_POLL_MS = 60_000

// 有活跃任务时的轮询间隔。running 的任务和已到期的 queued 任务每 2 秒查一次；
// 退避中的 queued 任务（run_at 在未来）等到接近执行时间再查，最长间隔 60 秒。没有活跃任务时返回 false。
export function jobPollInterval(jobs: { status: string; run_at: number }[]): number | false {
  let next = Infinity
  for (const j of jobs) {
    if (j.status === 'running') return JOB_POLL_MS
    if (j.status === 'queued') next = Math.min(next, j.run_at * 1000 - Date.now())
  }
  if (next === Infinity) return false
  return Math.min(Math.max(next, JOB_POLL_MS), MAX_JOB_POLL_MS)
}

export function useBookmark(id: number) {
  return useQuery({
    queryKey: qk.bookmark(id),
    enabled: id > 0,
    queryFn: () => api<BookmarkDetail>('GET', `/api/bookmarks/${id}`),
    refetchInterval: (q) => {
      const jobs = [q.state.data?.latest_job, q.state.data?.latest_summary_job].filter((j) => j != null)
      return jobPollInterval(jobs)
    },
  })
}

export function useTags() {
  return useQuery({
    queryKey: qk.tags,
    queryFn: async () => (await api<{ items: Tag[] }>('GET', '/api/tags')).items,
  })
}

/** 书签和标签互相影响（标签计数、孤立标签清理），写操作后一起失效。 */
function useInvalidateData() {
  const qc = useQueryClient()
  return () =>
    Promise.all([qc.invalidateQueries({ queryKey: qk.bookmarks }), qc.invalidateQueries({ queryKey: qk.tags })])
}

export function useCreateBookmark() {
  const invalidate = useInvalidateData()
  return useMutation({
    mutationFn: (input: BookmarkInput) => api<Bookmark>('POST', '/api/bookmarks', input),
    onSuccess: invalidate,
  })
}

export function useImportBookmarks() {
  const qc = useQueryClient()
  const invalidate = useInvalidateData()
  return useMutation({
    mutationFn: ({ file, snapshotNow }: { file: File; snapshotNow: boolean }) => {
      const body = new FormData()
      body.append('file', file)
      if (snapshotNow) body.append('snapshot_now', 'true')
      return api<ImportResult>('POST', '/api/import', body)
    },
    onSuccess: (_, { snapshotNow }) => {
      const refreshData = invalidate()
      if (!snapshotNow) return refreshData
      return Promise.all([refreshData, qc.invalidateQueries({ queryKey: qk.jobs })])
    },
  })
}

export function useUpdateBookmark(id: number) {
  const invalidate = useInvalidateData()
  return useMutation({
    mutationFn: (input: BookmarkPatch) => api<Bookmark>('PATCH', `/api/bookmarks/${id}`, input),
    onSuccess: invalidate,
  })
}

export function useDeleteBookmark() {
  const invalidate = useInvalidateData()
  return useMutation({
    mutationFn: (id: number) => api<void>('DELETE', `/api/bookmarks/${id}`),
    onSuccess: invalidate,
  })
}

export function useRenameTag() {
  const invalidate = useInvalidateData()
  return useMutation({
    mutationFn: (v: { id: number; name: string }) =>
      api<RenameTagResult>('PATCH', `/api/tags/${v.id}`, { name: v.name }),
    onSuccess: invalidate,
  })
}

export function useDeleteTag() {
  const invalidate = useInvalidateData()
  return useMutation({
    mutationFn: (id: number) => api<void>('DELETE', `/api/tags/${id}`),
    onSuccess: invalidate,
  })
}

export function useCapture(id: number) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: () => api<SnapshotJob>('POST', `/api/bookmarks/${id}/snapshots`, {}),
    onSuccess: () => qc.invalidateQueries({ queryKey: qk.bookmarks }),
  })
}

export function useHistory(id: number, latestId?: number) {
  return useQuery({
    queryKey: ['bookmarks', 'history', id, latestId],
    queryFn: async () => (await api<{ items: Snapshot[] }>('GET', `/api/bookmarks/${id}/snapshots`)).items,
    enabled: id > 0,
  })
}

export function useSnapshot(id: number) {
  return useQuery({
    queryKey: ['bookmarks', 'snapshot', id],
    queryFn: () => api<SnapshotDetail>('GET', `/api/snapshots/${id}`),
    enabled: id > 0,
    refetchInterval: (q) => {
      const job = q.state.data?.summary_job
      return job ? jobPollInterval([job]) : false
    },
  })
}

export function useSnapshotText(id: number, enabled: boolean) {
  return useQuery({
    queryKey: ['bookmarks', 'snapshot', id, 'text'],
    queryFn: async () => (await api<{ text: string }>('GET', `/api/snapshots/${id}/text`)).text,
    enabled,
  })
}

export function useDeleteSnapshot() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => api<void>('DELETE', `/api/snapshots/${id}`),
    // 刚删掉的版本不能重新请求：它会返回 404，让正在查看它的页面在跳走之前闪出错误。
    onSuccess: (_, id) => qc.invalidateQueries({ queryKey: qk.bookmarks, predicate: (q) => !isSnapshotQuery(q.queryKey, id) }),
  })
}

// 判断一个查询键是否属于某个快照：['bookmarks','snapshot',id] 及其子查询（如正文）。
export function isSnapshotQuery(key: readonly unknown[], id: number): boolean {
  return key[0] === 'bookmarks' && key[1] === 'snapshot' && key[2] === id
}

export function useSettings() {
  return useQuery({ queryKey: qk.settings, queryFn: () => api<Settings>('GET', '/api/settings') })
}

export function useUpdateSettings() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (patch: SettingsPatch) => api<Settings>('PUT', '/api/settings', patch),
    onSuccess: (data) => qc.setQueryData(qk.settings, data),
  })
}

export function useAPITokens() {
  return useQuery({ queryKey: qk.tokens, queryFn: listAPITokens })
}

export function useCreateAPIToken(onCreated: (data: CreatedAPIToken) => void) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: async (name: string) => {
      // 明文直接交给页面，不作为 mutation 结果缓存。
      onCreated(await createAPIToken(name))
    },
    onSuccess: () => qc.invalidateQueries({ queryKey: qk.tokens }),
  })
}

export function useRevokeAPIToken() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: revokeAPIToken,
    onSuccess: () => qc.invalidateQueries({ queryKey: qk.tokens }),
  })
}

/** 测试连接。body 里的值是表单里尚未保存的，不传的字段用已保存的。 */
export function useTestLLM() {
  return useMutation({
    mutationFn: (body: { llm_base_url?: string; llm_model?: string; llm_api_key?: string }) =>
      api<LLMTestResult>('POST', '/api/settings/llm/test', body),
  })
}

/** 对书签的某个版本手动生成摘要，snapshotId 省略时用最新版本。 */
export function useGenerateSummary(bookmarkId: number) {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (snapshotId?: number) =>
      api<SnapshotJob>('POST', `/api/bookmarks/${bookmarkId}/summaries`, snapshotId ? { snapshot_id: snapshotId } : {}),
    onSuccess: () => Promise.all([qc.invalidateQueries({ queryKey: qk.bookmarks }), qc.invalidateQueries({ queryKey: qk.jobs })]),
  })
}

/** 任务页一次最多取的任务数，与服务端 /api/jobs 的上限一致。 */
export const JOB_LIST_LIMIT = 200

export function useJobs(status: JobStatus | '') {
  return useQuery({
    queryKey: qk.jobList(status),
    queryFn: () => {
      const sp = new URLSearchParams({ limit: String(JOB_LIST_LIMIT) })
      if (status) sp.set('status', status)
      return api<JobList>('GET', `/api/jobs?${sp}`)
    },
    refetchInterval: (q) =>
      jobPollInterval((q.state.data?.items ?? []).filter((j) => j.status === 'queued' || j.status === 'running')),
  })
}

export function useRetryJob() {
  const qc = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => api<SnapshotJob>('POST', `/api/jobs/${id}/retry`),
    onSuccess: () =>
      Promise.all([qc.invalidateQueries({ queryKey: qk.jobs }), qc.invalidateQueries({ queryKey: qk.bookmarks })]),
  })
}
