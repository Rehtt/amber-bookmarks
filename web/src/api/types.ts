export interface AuthStatus {
  setup_required: boolean
  authenticated: boolean
  username?: string
}

export interface Bookmark {
  latest_snapshot_id?: number
  active_job_status?: 'queued' | 'running'
  active_job_run_at?: number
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
  snapshot_now?: boolean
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

export interface Snapshot {
  id: number
  bookmark_id: number
  captured_at: number
  final_url: string
  page_title: string
  has_mhtml: boolean
  trigger: 'create' | 'manual' | 'auto'
}

export interface SnapshotJob {
  id: number
  status: 'queued' | 'running' | 'done' | 'failed'
  result: 'created' | 'unchanged' | null
  last_error: string | null
  run_at: number
}
export interface BookmarkDetail extends Bookmark {
  latest_snapshot: Snapshot | null
  latest_job: SnapshotJob | null
}

export type BookmarkPatch = Partial<Omit<BookmarkInput, 'snapshot_now'>>
