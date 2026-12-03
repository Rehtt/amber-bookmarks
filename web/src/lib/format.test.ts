import { describe, expect, it } from 'vitest'
import { domainOf, effectiveIntervalMinutes, intervalError, intervalFormError, intervalLabel } from './format'

describe('domainOf', () => {
  it('取主机名，不含端口和路径', () => {
    expect(domainOf('https://example.com:8443/a/b?q=1')).toBe('example.com')
    expect(domainOf('http://[::1]:8080/')).toBe('[::1]')
  })
  it('无法解析时原样返回', () => {
    expect(domainOf('not a url')).toBe('not a url')
  })
})

describe('intervalLabel', () => {
  it.each([
    [null, '继承全局'],
    [0, '已关闭'],
    [1440, '1 天'],
    [10080, '7 天'],
    [43200, '30 天'],
    [90, '90 分钟'],
    [60, '60 分钟'],
  ])('%s → %s', (minutes, want) => {
    expect(intervalLabel(minutes)).toBe(want)
  })
})

describe('intervalError', () => {
  it.each([
    [null, 60, 525600, null],
    [0, 60, 525600, null],
    [60, 60, 525600, null],
    [525600, 60, 525600, null],
    [59, 60, 525600, '自动更新间隔需要是 60 到 525600 之间的整数分钟'],
    [525601, 60, 525600, '自动更新间隔需要是 60 到 525600 之间的整数分钟'],
    [Number.NaN, 60, 525600, '自动更新间隔需要是 60 到 525600 之间的整数分钟'],
    [90.5, 60, 525600, '自动更新间隔需要是 60 到 525600 之间的整数分钟'],
    [1, 1, 525600, null],
  ])('%s（范围 %s 到 %s）→ %s', (minutes, min, max, want) => {
    expect(intervalError(minutes, min, max)).toBe(want)
  })
})

describe('intervalFormError', () => {
  const msg = '自动更新间隔需要是 60 到 525600 之间的整数分钟'
  it('编辑时没改过的低值不报错', () => {
    expect(intervalFormError(1, 1, 60, 525600, false)).toBeNull()
  })
  it('编辑时改成低值报错', () => {
    expect(intervalFormError(30, 1, 60, 525600, false)).toBe(msg)
  })
  it('编辑时从低值改回合法值不报错', () => {
    expect(intervalFormError(120, 1, 60, 525600, false)).toBeNull()
  })
  it('新建时总是校验', () => {
    expect(intervalFormError(1, 1, 60, 525600, true)).toBe(msg)
    expect(intervalFormError(null, null, 60, 525600, true)).toBeNull()
  })
  it('清空自定义输入（NaN）算改过', () => {
    expect(intervalFormError(Number.NaN, 1, 60, 525600, false)).toBe(msg)
  })
})

describe('effectiveIntervalMinutes', () => {
  it.each([
    [1, 60, 60],
    [59, 60, 60],
    [60, 60, null],
    [1440, 60, null],
    [0, 60, null],
    [null, 60, null],
    [1, 1, null],
  ])('%s（下限 %s）→ %s', (minutes, min, want) => {
    expect(effectiveIntervalMinutes(minutes, min)).toBe(want)
  })
})
