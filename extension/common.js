export class ApiError extends Error {
  constructor(status, error) {
    super(error?.message || `后端请求失败（HTTP ${status}）`);
    this.status = status;
    this.code = error?.code;
    this.existingId = error?.existing_id;
  }
}

export async function apiRequest({ server, token }, path, options = {}) {
  const headers = new Headers(options.headers);
  headers.set("Authorization", `Bearer ${token}`);

  let response;
  let body;
  try {
    response = await fetch(`${server}${path}`, {
      ...options,
      headers,
      credentials: "omit",
      redirect: "error",
    });
    body = await response.text();
  } catch {
    throw new Error("无法连接后端");
  }

  let data;
  try {
    data = JSON.parse(body);
  } catch {
    if (response.ok) throw new Error("后端响应格式不正确");
  }
  if (!response.ok) throw new ApiError(response.status, data?.error);
  return data;
}

export function lookupBookmark(config, url) {
  return apiRequest(config, `/api/bookmarks/lookup?${new URLSearchParams({ url })}`);
}

export function hostPermissionPattern(url) {
  // Firefox 的主机权限匹配模式不支持端口。
  const origin = chrome.runtime.getBrowserInfo ? `${url.protocol}//${url.hostname}` : url.origin;
  return `${origin}/*`;
}

// 此函数由 executeScript 注入页面，所用的逻辑必须定义在函数内部。
export function readPage(maxBodyChars = 0) {
  function truncate(text, limit) {
    let length = 0;
    for (const char of text) {
      length += char.length;
      if (--limit === 0) break;
    }
    return text.slice(0, length);
  }

  return {
    url: location.href,
    title: truncate(document.title.trim(), 500),
    description: truncate(document.querySelector('meta[name="description" i]')?.content.trim() ?? "", 5000),
    innerText: maxBodyChars ? truncate(document.body?.innerText ?? "", maxBodyChars) : "",
  };
}
