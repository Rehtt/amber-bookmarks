import { describe, expect, it } from 'vitest'
import { domainOf, intervalLabel } from './format'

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
