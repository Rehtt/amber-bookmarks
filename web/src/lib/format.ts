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

/** 自动更新间隔的合法性：null（继承）和 0（关闭）合法，其他必须是 [min, max] 内的整数分钟。 */
export function intervalError(minutes: number | null, min: number, max: number): string | null {
  if (minutes === null || minutes === 0) return null
  if (!Number.isInteger(minutes) || minutes < min || minutes > max) {
    return `自动更新间隔需要是 ${min} 到 ${max} 之间的整数分钟`
  }
  return null
}

/**
 * 表单提交时的间隔校验。编辑时只校验用户改过的间隔：库里已有低于当前下限的值
 * （例如开发模式下存的 1 分钟，换到正式环境下限是 60）时，不能因此连标题都改不了。新建时总是校验。
 */
export function intervalFormError(
  value: number | null,
  initial: number | null,
  min: number,
  max: number,
  isNew: boolean,
): string | null {
  if (!isNew && Object.is(value, initial)) return null
  return intervalError(value, min, max)
}

/** 间隔低于当前下限时调度实际使用的分钟数，没有被抬高时返回 null。 */
export function effectiveIntervalMinutes(minutes: number | null, min: number): number | null {
  return minutes !== null && minutes > 0 && minutes < min ? min : null
}

/** 自动更新间隔的展示文案。 */
export function intervalLabel(minutes: number | null): string {
  if (minutes === null) return '继承全局'
  if (minutes === 0) return '已关闭'
  if (minutes % MINUTES_PER_DAY === 0) return `${minutes / MINUTES_PER_DAY} 天`
  return `${minutes} 分钟`
}
