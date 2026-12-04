import { afterEach, describe, expect, it, vi } from 'vitest'
import { ApiError, api, createAPIToken, errorMessage, listAPITokens, revokeAPIToken, setUnauthorizedHandler } from './client'

function mockFetch(res: Response) {
  const fn = vi.fn().mockResolvedValue(res)
  vi.stubGlobal('fetch', fn)
  return fn
}

const jsonRes = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

afterEach(() => {
  vi.unstubAllGlobals()
  setUnauthorizedHandler(null)
})

describe('api', () => {
  it('用相对路径发请求并返回解析后的 JSON', async () => {
    const fn = mockFetch(jsonRes(200, { items: [] }))
    await expect(api('GET', '/api/bookmarks?page=2')).resolves.toEqual({ items: [] })
    const [path, init] = fn.mock.calls[0] as [string, RequestInit]
    expect(path).toBe('/api/bookmarks?page=2')
    expect(init.method).toBe('GET')
    expect(init.credentials).toBe('same-origin')
    expect(init.body).toBeUndefined()
    expect(init.headers).not.toHaveProperty('Content-Type')
  })

  it('有 body 时发送 JSON 并带 Content-Type', async () => {
    const fn = mockFetch(jsonRes(201, { id: 1 }))
    await api('POST', '/api/bookmarks', { url: 'https://a.example/' })
    const init = fn.mock.calls[0][1] as RequestInit
    expect(init.body).toBe('{"url":"https://a.example/"}')
    expect(init.headers).toMatchObject({ 'Content-Type': 'application/json' })
  })

  it('直接发送 FormData，由浏览器设置 Content-Type', async () => {
    const fn = mockFetch(jsonRes(200, {}))
    const body = new FormData()
    body.append('file', new Blob(['<!DOCTYPE NETSCAPE-Bookmark-file-1>']), 'bookmarks.html')
    await api('POST', '/api/import', body)
    const init = fn.mock.calls[0][1] as RequestInit
    expect(init.body).toBe(body)
    expect(new Headers(init.headers).has('Content-Type')).toBe(false)
  })

  it('body 为 null 时也发送（PATCH 里 null 有含义）', async () => {
    const fn = mockFetch(jsonRes(200, {}))
    await api('PATCH', '/api/bookmarks/1', { snapshot_interval_minutes: null })
    expect((fn.mock.calls[0][1] as RequestInit).body).toBe('{"snapshot_interval_minutes":null}')
  })

  it('204 返回 undefined', async () => {
    mockFetch(new Response(null, { status: 204 }))
    await expect(api('DELETE', '/api/bookmarks/1')).resolves.toBeUndefined()
  })

  it('解析后端的错误结构，包括 existing_id', async () => {
    mockFetch(
      jsonRes(409, { error: { code: 'duplicate_url', message: '该 URL 已有书签', existing_id: 7 } }),
    )
    const err = await api('POST', '/api/bookmarks', {}).catch((e: unknown) => e)
    expect(err).toBeInstanceOf(ApiError)
    expect(err).toMatchObject({ status: 409, code: 'duplicate_url', message: '该 URL 已有书签', existingId: 7 })
  })

  it('错误响应不是 JSON 时给出通用错误', async () => {
    mockFetch(new Response('<html>Bad Gateway</html>', { status: 502 }))
    const err = await api('GET', '/api/tags').catch((e: unknown) => e)
    expect(err).toMatchObject({ status: 502, code: 'http_error', message: '请求失败（HTTP 502）' })
  })

  it('错误 JSON 结构不符合约定时也给出通用错误', async () => {
    mockFetch(jsonRes(500, { error: 'boom' }))
    const err = await api('GET', '/api/tags').catch((e: unknown) => e)
    expect(err).toMatchObject({ status: 500, code: 'http_error' })
  })

  it('网络失败时 status 为 0', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')))
    const err = await api('GET', '/api/tags').catch((e: unknown) => e)
    expect(err).toMatchObject({ status: 0, code: 'network' })
  })

  it('401 触发登录失效回调，并仍然抛出错误', async () => {
    const onUnauthorized = vi.fn()
    setUnauthorizedHandler(onUnauthorized)
    mockFetch(jsonRes(401, { error: { code: 'unauthenticated', message: '请先登录' } }))
    await expect(api('GET', '/api/bookmarks')).rejects.toMatchObject({ status: 401 })
    expect(onUnauthorized).toHaveBeenCalledOnce()
  })

  it('/api/auth/* 的 401（例如密码错误）不触发回调', async () => {
    const onUnauthorized = vi.fn()
    setUnauthorizedHandler(onUnauthorized)
    mockFetch(jsonRes(401, { error: { code: 'invalid_credentials', message: '用户名或密码错误' } }))
    await expect(api('POST', '/api/auth/login', {})).rejects.toMatchObject({ code: 'invalid_credentials' })
    expect(onUnauthorized).not.toHaveBeenCalled()
  })

  it('其他状态码不触发登录失效回调', async () => {
    const onUnauthorized = vi.fn()
    setUnauthorizedHandler(onUnauthorized)
    mockFetch(jsonRes(403, { error: { code: 'cross_origin', message: '跨源请求被拒绝' } }))
    await expect(api('POST', '/api/bookmarks', {})).rejects.toBeInstanceOf(ApiError)
    expect(onUnauthorized).not.toHaveBeenCalled()
  })
})

it('列出、创建和吊销插件令牌', async () => {
  const item = { id: 7, name: '浏览器', created_at: 1_800_000_000, last_used_at: null }
  const created = { ...item, token: '测试用明文' }
  const fn = mockFetch(new Response(null, { status: 204 }))
    .mockResolvedValueOnce(jsonRes(200, { items: [item] }))
    .mockResolvedValueOnce(jsonRes(201, created))

  await expect(listAPITokens()).resolves.toEqual([item])
  await expect(createAPIToken(item.name)).resolves.toEqual(created)
  await expect(revokeAPIToken(item.id)).resolves.toBeUndefined()
  expect(fn).toHaveBeenNthCalledWith(1, '/api/tokens', expect.objectContaining({ method: 'GET' }))
  expect(fn).toHaveBeenNthCalledWith(2, '/api/tokens', expect.objectContaining({
    method: 'POST', body: JSON.stringify({ name: item.name }),
  }))
  expect(fn).toHaveBeenNthCalledWith(3, '/api/tokens/7', expect.objectContaining({ method: 'DELETE' }))
})

describe('errorMessage', () => {
  it('取 Error 的 message，其他情况给默认文案', () => {
    expect(errorMessage(new ApiError(400, 'x', '不合法'))).toBe('不合法')
    expect(errorMessage('oops')).toBe('发生未知错误')
  })
})
