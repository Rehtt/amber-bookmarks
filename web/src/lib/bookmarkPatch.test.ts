import { describe, expect, it } from 'vitest'
import type { BookmarkInput } from '../api/types'
import { bookmarkPatch } from './bookmarkPatch'

const bookmark: BookmarkInput = {
  url: 'https://example.com/', title: '页面标题', description: '页面描述', tags: ['A', 'B'], snapshot_interval_minutes: 60,
}

describe('编辑书签请求体', () => {
  it.each([
    [{ tags: ['New'] }, { tags: ['New'] }],
    [{ title: '', tags: [] }, { title: '', tags: [] }],
    [{ snapshot_interval_minutes: null }, { snapshot_interval_minutes: null }],
    [{ snapshot_interval_minutes: 0 }, { snapshot_interval_minutes: 0 }],
    [{ tags: ['b', 'A'], url: ' https://example.com/ ' }, {}],
  ])('只提交改动的字段 %j', (edits, expected) => {
    expect(bookmarkPatch(bookmark, { ...bookmark, ...edits })).toEqual(expected)
  })
})
