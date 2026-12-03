import type { BookmarkInput, BookmarkPatch } from '../api/types'

export function sameField(a: BookmarkInput[keyof BookmarkInput], b: BookmarkInput[keyof BookmarkInput]) {
  if (Array.isArray(a) && Array.isArray(b)) {
    const names = new Set(a.map((tag) => tag.toLowerCase()))
    return a.length === b.length && b.every((tag) => names.has(tag.toLowerCase()))
  }
  return a === b
}

export function bookmarkPatch(initial: BookmarkInput, values: BookmarkInput): BookmarkPatch {
  const patch: BookmarkPatch = {}
  const url = values.url.trim()
  if (url !== initial.url) patch.url = url
  if (values.title !== initial.title) patch.title = values.title
  if (values.description !== initial.description) patch.description = values.description
  if (!sameField(values.tags, initial.tags)) patch.tags = values.tags
  if (values.snapshot_interval_minutes !== initial.snapshot_interval_minutes) {
    patch.snapshot_interval_minutes = values.snapshot_interval_minutes
  }
  return patch
}
