import { apiRequest, hostPermissionPattern, lookupBookmark, readPage } from "./common.js";

const form = document.querySelector("#bookmark-form");
const fields = document.querySelector("#fields");
const title = document.querySelector("#title");
const description = document.querySelector("#description");
const tags = document.querySelector("#tags");
const suggestions = document.querySelector("#tag-suggestions");
const mode = document.querySelector("#snapshot-mode");
const extensionCapture = mode.querySelector('[value="extension"]');
const noSnapshot = mode.querySelector('[value="none"]');
const cookieOption = document.querySelector("#cookie-option");
const sendCookies = document.querySelector("#send-cookies");
const status = document.querySelector("#status");
const progress = document.querySelector("#progress");
const recent = document.querySelector("#recent");
const canCapturePage = Boolean(chrome.pageCapture);
const defaultMode = canCapturePage ? "extension" : "server";

extensionCapture.hidden = !canCapturePage;
extensionCapture.disabled = !canCapturePage;

let config;
let tab;
let bookmark;
let cookieScope = "";
let tagNames = [];
let saving = false;

function showStatus(message, error = false) {
  status.textContent = message;
  status.classList.toggle("error", error);
}

function updateControls() {
  fields.disabled = saving || Boolean(progress.textContent);
  const showCookieOption = mode.value === "server";
  cookieOption.hidden = !showCookieOption;
  sendCookies.disabled = !showCookieOption;
}

function showProgress(message) {
  progress.textContent = message;
  updateControls();
}

function setDetailsLink(link, bookmarkId) {
  link.hidden = !bookmarkId;
  if (bookmarkId) link.href = `${config.server}/bookmarks/${bookmarkId}`;
}

for (const link of document.querySelectorAll("#details, #recent-details")) {
  link.addEventListener("click", (event) => {
    event.preventDefault();
    chrome.tabs.create({ url: link.href }).catch((error) => showStatus(error.message, true));
  });
}

document.querySelector("#options").addEventListener("click", () => {
  chrome.runtime.openOptionsPage().catch((error) => showStatus(error.message, true));
});

function showRecent(result) {
  recent.hidden = saving || !result || result.server !== config?.server;
  if (recent.hidden) return;
  const message = document.querySelector("#recent-message");
  message.textContent = `上次保存：${result.message}`;
  message.classList.toggle("error", !result.ok);
  setDetailsLink(document.querySelector("#recent-details"), result.bookmarkId);
}

chrome.storage.onChanged.addListener((changes, area) => {
  if (area === "local" && changes.lastSaveResult) showRecent(changes.lastSaveResult.newValue);
});

chrome.runtime.onMessage.addListener((message) => {
  if (message.type === "saveProgress") showProgress(message.progress);
});

function showExisting(item) {
  bookmark = item;
  document.querySelector("#existing").hidden = false;
  document.querySelector("#bookmark-title").textContent = item.title || item.url;
  const tagList = document.querySelector("#bookmark-tags");
  tagList.textContent = item.tags.join("、");
  tagList.hidden = item.tags.length === 0;
  setDetailsLink(document.querySelector("#details"), item.id);
  document.querySelector("#editor").hidden = true;
  noSnapshot.disabled = true;
  noSnapshot.hidden = true;
  if (mode.value === "none") mode.value = defaultMode;
  updateControls();
  document.querySelector("#save").textContent = "保存快照";
}

function updateTagSuggestions() {
  const start = Math.max(tags.value.lastIndexOf(","), tags.value.lastIndexOf("，")) + 1;
  const prefix = tags.value.slice(0, start) + tags.value.slice(start).match(/^\s*/)[0];
  const selected = tags.value.slice(0, start).split(/[,，]/).map((tag) => tag.trim().toLowerCase());
  const options = tagNames.filter((name) => !selected.includes(name.toLowerCase())).map((name) => {
    const option = document.createElement("option");
    option.value = prefix + name;
    option.label = name;
    return option;
  });
  suggestions.replaceChildren(...options);
}

tags.addEventListener("input", updateTagSuggestions);
mode.addEventListener("change", () => {
  updateControls();
  chrome.storage.local.set({ snapshotMode: mode.value }).catch((error) => showStatus(error.message, true));
});
sendCookies.addEventListener("change", () => {
  chrome.storage.local.set({ sendCookies: sendCookies.checked }).catch((error) => showStatus(error.message, true));
});

async function fillDraft() {
  try {
    const [{ result: page }] = await chrome.scripting.executeScript({ target: { tabId: tab.id }, func: readPage });
    if (page.url === tab.url) {
      title.value = page.title;
      description.value = page.description;
    }
  } catch {
    // 某些 HTTP(S) 页面禁止注入脚本，仍可手动填写书签。
  }
}

async function loadTags() {
  try {
    const { items } = await apiRequest(config, "/api/tags");
    tagNames = items.map(({ name }) => name);
    updateTagSuggestions();
  } catch (error) {
    const tagStatus = document.querySelector("#tag-status");
    tagStatus.textContent = error.message;
    tagStatus.hidden = false;
  }
}

form.addEventListener("submit", async (event) => {
  event.preventDefault();
  if (fields.disabled) return;
  const snapshotMode = mode.value;
  const withLoginState = snapshotMode === "server" && sendCookies.checked;
  const draft = bookmark ? null : {
    title: title.value,
    description: description.value,
    tags: tags.value.split(/[,，]/).map((tag) => tag.trim()).filter(Boolean),
  };
  saving = true;
  recent.hidden = true;
  showStatus("");
  updateControls();
  try {
    let scope;
    if (withLoginState) {
      const host = cookieScope.replace(/\.$/, "");
      if (host.includes(".") && !host.includes(":") && !/^\d+(?:\.\d+){3}$/.test(host)) {
        scope = cookieScope;
      }
      const origin = scope ? `*://*.${scope}/*` : hostPermissionPattern(new URL(tab.url));
      // 在 submit 的用户手势内直接发起权限申请。
      const request = chrome.permissions.request({ origins: [origin] });
      if (!(await request)) throw new Error("未授予访问该网站的权限，无法附带登录状态");
    }
    const result = await chrome.runtime.sendMessage({
      type: "saveBookmark",
      tab: { id: tab.id, windowId: tab.windowId, url: tab.url, cookieStoreId: tab.cookieStoreId },
      mode: snapshotMode,
      withLoginState,
      ...(scope ? { scope } : {}),
      draft,
      bookmark: bookmark ? { id: bookmark.id, url: bookmark.url, title: bookmark.title, tags: bookmark.tags } : null,
    });
    showStatus(result.message, !result.ok);
    if (result.bookmark) {
      showExisting(result.bookmark);
    } else if (result.code === "duplicate_url") {
      setDetailsLink(document.querySelector("#recent-details"), result.existingId);
      try {
        showExisting(await lookupBookmark(config, tab.url));
      } catch (error) {
        showStatus(`${result.message}。${error.message}`, true);
        document.querySelector("#recent-message").textContent = "";
        recent.hidden = !result.existingId;
      }
    }
  } catch (error) {
    showStatus(error.message, true);
  } finally {
    saving = false;
    updateControls();
  }
});

async function init() {
  const [settings, [activeTab], worker] = await Promise.all([
    chrome.storage.local.get(["server", "token", "snapshotMode", "sendCookies", "lastSaveResult"]),
    chrome.tabs.query({ active: true, currentWindow: true }),
    chrome.runtime.sendMessage({ type: "getSaveProgress" }),
  ]);
  config = { server: settings.server, token: settings.token };
  tab = activeTab;
  showRecent(settings.lastSaveResult);
  showProgress(worker.progress);

  if (!config.server || !config.token) {
    showStatus("请先配置后端地址和插件令牌");
    return;
  }
  if (!/^https?:\/\//i.test(tab?.url ?? "")) {
    showStatus("当前页面不支持收藏，请打开 HTTP 或 HTTPS 页面");
    return;
  }
  mode.value = ["server", "none"].includes(settings.snapshotMode) ? settings.snapshotMode : defaultMode;
  sendCookies.checked = settings.sendCookies ?? true;
  updateControls();
  const scopeRequest = apiRequest(config, `/api/cookie-scope?${new URLSearchParams({ url: tab.url })}`)
    .then(({ domain }) => typeof domain === "string" ? domain : "")
    .catch(() => "");
  try {
    showExisting(await lookupBookmark(config, tab.url));
  } catch (error) {
    if (error.status !== 404 || error.code !== "not_found") throw error;
    title.value = Array.from(tab.title ?? "").slice(0, 500).join("");
    await fillDraft();
    void loadTags();
  }
  cookieScope = await scopeRequest;
  showStatus("");
  form.hidden = false;
}

init().catch((error) => showStatus(error.message, true));
