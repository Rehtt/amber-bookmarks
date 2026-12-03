export interface AuthStatus {
  setup_required: boolean
  authenticated: boolean
  username?: string
}

export interface Bookmark {
  id: number
  url: string
  title: string
  description: string
  tags: string[]
  /** null 继承全局，0 关闭自动更新，其他为分钟数 */
  snapshot_interval_minutes: number | null
  last_checked_at: number | null
  last_snapshot_at: number | null
  last_error: string | null
  created_at: number
  updated_at: number
}

export interface BookmarkList {
  items: Bookmark[]
  total: number
  page: number
  page_size: number
}

export interface BookmarkInput {
  url: string
  title: string
  description: string
  tags: string[]
  snapshot_interval_minutes: number | null
}

export interface Tag {
  id: number
  name: string
  count: number
}

export interface RenameTagResult extends Tag {
  /** 为 true 时 id 和 name 是被并入的已有标签 */
  merged: boolean
}

export type SortKey = 'newest' | 'oldest' | 'title'
