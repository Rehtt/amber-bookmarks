export interface AuthStatus {
  setup_required: boolean
  authenticated: boolean
  username?: string
}

export interface Bookmark {
  latest_snapshot_id?: number
  active_job_status?: 'queued' | 'running'
  active_job_run_at?: number
  active_summary_status?: 'queued' | 'running'
  active_summary_run_at?: number
  /** 正文命中时返回的单行纯文本片段 */
  text_snippet?: string
  /** 正文片段所在的快照版本 ID */
  text_snippet_snapshot_id?: number
  /** 正文片段所在版本的抓取时间（Unix 秒） */
  text_snippet_captured_at?: number
  /** 最新摘要的前约 120 个字符，没有摘要时不出现 */
  summary_snippet?: string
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

export interface ImportResult {
  created: number
  merged: number
  skipped: number
  errors: { url: string; reason: string }[]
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

export interface APIToken {
  id: number
  name: string
  created_at: number
  last_used_at: number | null
}

export interface CreatedAPIToken extends APIToken {
  token: string
}

export type SortKey = 'newest' | 'oldest' | 'title'

export interface Snapshot {
  id: number
  bookmark_id: number
  captured_at: number
  final_url: string
  http_status: number
  page_title: string
  has_mhtml: boolean
  trigger: 'create' | 'manual' | 'auto' | 'extension'
}

export interface SnapshotJob {
  id: number
  kind?: string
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
  trigger: 'create' | 'manual' | 'auto' | 'extension'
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

  browser_auto_download: boolean
  proxy_url: string

  auto_summarize: boolean
  llm_base_url: string
  llm_model: string
  llm_max_input_chars: number
  summary_language: string
  /** 空表示使用内置默认任务说明 */
  summary_prompt: string
  default_summary_prompt: string
  /** 永远不返回完整 key，只给是否已配置和末 4 位 */
  has_api_key: boolean
  api_key_last4?: string
  /** key 由环境变量提供，设置页不能修改 */
  api_key_from_env: boolean
  llm_configured: boolean
  /** 库里已损坏的摘要设置键，返回的是默认值；保存对应字段即可覆盖 */
  invalid_llm_settings?: string[]
  min_llm_max_input_chars: number
  max_llm_max_input_chars: number
}

/** PUT /api/settings 的请求体：只包含要修改的字段。llm_api_key 为空字符串表示清除。 */
export interface SettingsPatch {
  snapshot_interval_minutes?: number
  browser_auto_download?: boolean
  proxy_url?: string
  auto_summarize?: boolean
  llm_base_url?: string
  llm_model?: string
  llm_api_key?: string
  llm_max_input_chars?: number
  summary_language?: string
  summary_prompt?: string
}

export interface LLMTestResult {
  ok: boolean
  model?: string
  latency_ms?: number
  message?: string
}

export interface Summary {
  id: number
  bookmark_id: number
  snapshot_id: number
  model: string
  content: string
  input_chars: number
  truncated: boolean
  created_at: number
}

export interface LatestSummary extends Summary {
  snapshot_captured_at: number
}

export interface SnapshotDetail extends Snapshot {
  summaries: Summary[]
  summary_job: SnapshotJob | null
}

export interface BookmarkDetail extends Bookmark {
  latest_snapshot: Snapshot | null
  latest_job: SnapshotJob | null
  latest_summary: LatestSummary | null
  latest_summary_job: SnapshotJob | null
}

export type BookmarkPatch = Partial<Omit<BookmarkInput, 'snapshot_now'>>
