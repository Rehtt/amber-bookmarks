import { apiRequest, readPage } from "./common.js";

let progress = "";

chrome.runtime.onMessage.addListener((message, sender, sendResponse) => {
  if (sender.url !== chrome.runtime.getURL("popup.html")) return;
  if (message.type === "getSaveProgress") {
    sendResponse({ progress });
    return;
  }
  if (message.type !== "saveBookmark") return;
  if (progress) {
    sendResponse({ ok: false, message: "已有保存操作正在进行" });
    return;
  }

  save(message).then((result) => {
    try {
      sendResponse(result);
    } catch {
      // 弹窗关闭后，结果仍保存在本地。
    }
  });
  return true;
});

function reportProgress(message) {
  progress = message;
  chrome.runtime.sendMessage({ type: "saveProgress", progress }).catch(() => {});
}

async function save({ tab, mode, withCookies, draft, bookmark }) {
  reportProgress(mode === "extension" ? "正在抓取当前页面…" : "正在保存…");
  // 上传等待响应时保持 worker 运行，弹窗关闭后也能记录结果。
  const keepAlive = setInterval(() => chrome.runtime.getPlatformInfo().catch(() => {}), 20_000);
  let config;
  let result;
  try {
    config = await chrome.storage.local.get(["server", "token"]);
    if (!config.server || !config.token) throw new Error("请先配置后端地址和插件令牌");

    // 优先抓取依赖当前标签页的内容，再发送创建书签或上传请求。
    const capture = mode === "extension" ? await capturePage(tab) : null;
    const captureWithCookies = mode === "server" && withCookies;
    const cookies = captureWithCookies ? await readCookies(tab) : [];
    const isNew = !bookmark;
    if (isNew) {
      reportProgress("正在保存书签…");
      if (captureWithCookies) await checkTabUrl(tab);
      bookmark = await apiRequest(config, "/api/bookmarks", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ ...draft, url: tab.url, snapshot_now: mode === "server" && !captureWithCookies }),
      });
    }

    let message = "书签已保存";
    if (capture) {
      reportProgress("正在上传快照…");
      const { page, mhtml, screenshot, thumb } = capture;
      const form = new FormData();
      form.set("bookmark_url", bookmark.url);
      form.set("final_url", page.url);
      form.set("title", page.title);
      form.set("description", page.description);
      form.set("inner_text", page.innerText);
      form.set("mhtml", mhtml, "page.mhtml");
      form.set("screenshot", screenshot, "screenshot.jpg");
      form.set("thumb", thumb, "thumb.jpg");
      const upload = await apiRequest(config, `/api/bookmarks/${bookmark.id}/uploads`, {
        method: "POST",
        body: form,
      });
      if (upload.result === "created") {
        message = "已保存新版本";
      } else if (upload.result === "unchanged") {
        message = "内容未变化";
      } else {
        throw new Error("后端响应格式不正确");
      }
    } else if (mode === "server") {
      if (!isNew || captureWithCookies) {
        reportProgress("正在提交服务器抓取…");
        const request = { method: "POST" };
        if (cookies.length) {
          request.headers = { "Content-Type": "application/json" };
          request.body = JSON.stringify({ cookies });
        }
        if (captureWithCookies) await checkTabUrl(tab);
        try {
          await apiRequest(config, `/api/bookmarks/${bookmark.id}/snapshots`, request);
        } catch (error) {
          if (error.status === 409 && error.code === "capture_running") {
            throw new Error("该书签正在抓取，请稍后再试");
          }
          throw error;
        }
      }
      message = "已提交服务器抓取";
    }
    result = { ok: true, message, bookmark };
  } catch (error) {
    result = { ok: false, message: error.message, bookmark, code: error.code, existingId: error.existingId };
  }

  try {
    await chrome.storage.local.set({
      lastSaveResult: {
        server: config?.server ?? "",
        ok: result.ok,
        message: result.message,
        bookmarkId: result.bookmark?.id ?? result.existingId ?? null,
      },
    });
    if (!result.ok) await chrome.action.setBadgeBackgroundColor({ color: "#b42625" });
    await chrome.action.setBadgeText({ text: result.ok ? "" : "!" });
  } catch (error) {
    console.error("无法记录保存结果", error);
  } finally {
    clearInterval(keepAlive);
    reportProgress("");
  }
  return result;
}

async function checkTabUrl(tab) {
  const current = await chrome.tabs.get(tab.id).catch(() => null);
  if (current?.url !== tab.url) throw new Error("页面地址已变化，请重新打开弹窗");
}

async function readCookies(tab) {
  let cookies;
  try {
    let storeId = tab.cookieStoreId;
    if (!storeId) {
      const stores = await chrome.cookies.getAllCookieStores();
      storeId = stores.find((store) => store.tabIds.includes(tab.id))?.id;
    }
    const filter = { url: tab.url };
    if (storeId) filter.storeId = storeId;

    try {
      cookies = await chrome.cookies.getAll(filter);
    } catch (error) {
      if (!error.message?.includes("firstPartyDomain")) throw error;
      cookies = await chrome.cookies.getAll({ ...filter, firstPartyDomain: null });
    }
  } catch {
    throw new Error("无法读取当前页面的 Cookie");
  }

  return cookies.map((cookie) => {
    let sameSite = "";
    if (cookie.sameSite === "no_restriction") {
      sameSite = "none";
    } else if (cookie.sameSite === "lax" || cookie.sameSite === "strict") {
      sameSite = cookie.sameSite;
    }
    return {
      name: cookie.name,
      value: cookie.value,
      domain: cookie.domain,
      path: cookie.path,
      secure: cookie.secure,
      http_only: cookie.httpOnly,
      host_only: cookie.hostOnly,
      same_site: sameSite,
      expires: cookie.session || cookie.expirationDate == null ? undefined : Math.trunc(cookie.expirationDate),
    };
  });
}

async function capturePage(tab) {
  const [{ result: page }] = await chrome.scripting.executeScript({
    target: { tabId: tab.id },
    func: readPage,
    args: [200_000],
  });
  if (page.url !== tab.url) throw new Error("页面地址已变化，请重新打开弹窗");

  // captureVisibleTab 只能指定窗口，记录截图期间同一窗口的标签页切换。
  let switched = false;
  function onActivated({ tabId, windowId }) {
    if (windowId === tab.windowId && tabId !== tab.id) switched = true;
  }
  chrome.tabs.onActivated.addListener(onActivated);
  let dataUrl;
  try {
    const [active] = await chrome.tabs.query({ active: true, windowId: tab.windowId });
    if (switched || active?.id !== tab.id) throw new Error("当前标签页已切换，请重新抓取");
    if (active.url !== page.url) throw new Error("页面地址已变化，请重新打开弹窗");
    dataUrl = await chrome.tabs.captureVisibleTab(tab.windowId, { format: "jpeg", quality: 80 });
    if (switched) throw new Error("当前标签页已切换，请重新抓取");
  } finally {
    chrome.tabs.onActivated.removeListener(onActivated);
  }

  const mhtml = await chrome.pageCapture.saveAsMHTML({ tabId: tab.id });
  if (!mhtml?.size) throw new Error("无法保存页面存档");
  if ((await chrome.tabs.get(tab.id)).url !== page.url) {
    throw new Error("页面地址已变化，请重新打开弹窗");
  }

  const base64 = dataUrl.slice(dataUrl.indexOf(",") + 1);
  const screenshot = new Blob([Uint8Array.from(atob(base64), (char) => char.charCodeAt(0))], { type: "image/jpeg" });
  const bitmap = await createImageBitmap(screenshot);
  let thumb;
  try {
    const width = 384;
    const height = Math.max(1, Math.round(bitmap.height * width / bitmap.width));
    const canvas = new OffscreenCanvas(width, height);
    canvas.getContext("2d").drawImage(bitmap, 0, 0, width, height);
    thumb = await canvas.convertToBlob({ type: "image/jpeg", quality: 0.8 });
  } finally {
    bitmap.close();
  }
  return { page, mhtml, screenshot, thumb };
}
