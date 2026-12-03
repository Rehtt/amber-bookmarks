import { keepPreviousData, QueryClient, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { api, ApiError } from './client'
import type {
  AuthStatus,
  Bookmark,
  BookmarkInput,
  BookmarkList,
  RenameTagResult,
  SortKey,
  Tag,
} from './types'

export const qk = {
  auth: ['auth'] as const,
  bookmarks: ['bookmarks'] as const,
  bookmarkList: (p: ListParams) => ['bookmarks', 'list', p] as const,
  bookmark: (id: number) => ['bookmarks', 'detail', id] as const,
  tags: ['tags'] as const,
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
  })
}

export function useBookmark(id: number) {
  return useQuery({ queryKey: qk.bookmark(id), queryFn: () => api<Bookmark>('GET', `/api/bookmarks/${id}`) })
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

export function useUpdateBookmark(id: number) {
  const invalidate = useInvalidateData()
  return useMutation({
    mutationFn: (input: BookmarkInput) => api<Bookmark>('PATCH', `/api/bookmarks/${id}`, input),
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
