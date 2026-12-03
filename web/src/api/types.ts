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
export type JobStatus = SnapshotJob['status']

export interface Job {
  id: number
  kind: string
  bookmark_id: number
  bookmark_title: string
  bookmark_url: string
  trigger: 'create' | 'manual' | 'auto'
  status: JobStatus
  result: 'created' | 'unchanged' | null
  attempts: number
  max_attempts: number
  run_at: number
  started_at: number | null
  finished_at: number | null
  last_error: string | null
  created_at: number
}

export interface JobList {
  items: Job[]
  /** 实际任务数超过请求的 limit，items 只是最近的一部分 */
  truncated: boolean
}

export interface Settings {
  /** 全局默认快照间隔（分钟），0 表示关闭自动更新 */
  snapshot_interval_minutes: number
  min_interval_minutes: number
  max_interval_minutes: number
  /** 库里保存的间隔已损坏，上面的值是默认值；保存一次即可覆盖，在此之前自动更新暂停 */
  invalid_stored_value?: boolean
}

export interface BookmarkDetail extends Bookmark {
  latest_snapshot: Snapshot | null
  latest_job: SnapshotJob | null
}

export type BookmarkPatch = Partial<Omit<BookmarkInput, 'snapshot_now'>>
