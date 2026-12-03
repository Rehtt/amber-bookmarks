const MINUTES_PER_DAY = 24 * 60

/** Unix 秒转成本地时间字符串。 */
export function formatTime(unixSeconds: number): string {
  return new Date(unixSeconds * 1000).toLocaleString('zh-CN', { hour12: false })
}

/** 取 URL 的主机名，解析失败时原样返回。 */
export function domainOf(url: string): string {
  try {
    return new URL(url).hostname
  } catch {
    return url
  }
}

/** 自动更新间隔的展示文案。 */
export function intervalLabel(minutes: number | null): string {
  if (minutes === null) return '继承全局'
  if (minutes === 0) return '已关闭'
  if (minutes % MINUTES_PER_DAY === 0) return `${minutes / MINUTES_PER_DAY} 天`
  return `${minutes} 分钟`
}
