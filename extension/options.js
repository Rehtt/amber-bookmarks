import { apiRequest, hostPermissionPattern } from "./common.js";

const settings = document.querySelector("#settings");
const serverInput = document.querySelector("#server");
const tokenInput = document.querySelector("#token");
const warning = document.querySelector("#insecure");
const status = document.querySelector("#status");

function readServerUrl() {
  try {
    return new URL(serverInput.value.trim());
  } catch {
    return null;
  }
}

function updateWarning() {
  const url = readServerUrl();
  warning.hidden = url?.protocol !== "http:" || ["localhost", "127.0.0.1", "[::1]"].includes(url.hostname);
}

function showStatus(message, error = false) {
  status.textContent = message;
  status.classList.toggle("error", error);
}

serverInput.addEventListener("input", updateWarning);
document.querySelector("#save").addEventListener("click", async (event) => {
  event.preventDefault();
  const url = readServerUrl();
  if (!url || !["http:", "https:"].includes(url.protocol)) {
    showStatus("请输入有效的 HTTP 或 HTTPS 后端地址", true);
    return;
  }
  const token = tokenInput.value.trim();
  if (!token) {
    showStatus("请输入插件令牌", true);
    return;
  }

  const server = url.origin;
  settings.disabled = true;
  showStatus("正在检查连接…");
  try {
    // 在保存按钮的用户手势内立即发起权限申请。
    const granted = await chrome.permissions.request({ origins: [hostPermissionPattern(url)] });
    if (!granted) throw new Error("未授予访问后端的权限");
    const tags = await apiRequest({ server, token }, "/api/tags");
    if (!Array.isArray(tags?.items)) throw new Error("后端响应格式不正确");
    await chrome.storage.local.set({ server, token });
    serverInput.value = server;
    tokenInput.value = token;
    updateWarning();
    showStatus("设置已保存，连接和令牌有效");
  } catch (error) {
    showStatus(error.message, true);
  } finally {
    settings.disabled = false;
  }
});

try {
  const { server = "", token = "" } = await chrome.storage.local.get(["server", "token"]);
  serverInput.value = server;
  tokenInput.value = token;
  updateWarning();
} catch (error) {
  showStatus(error.message, true);
} finally {
  settings.disabled = false;
}
