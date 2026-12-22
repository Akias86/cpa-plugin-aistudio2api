"use strict";

const byId = id => document.getElementById(id);
const form = byId("login");
const cookies = byId("cookies");
const file = byId("file");
const choices = byId("choices");
const submit = byId("submit");
const back = byId("back");
const message = byId("message");
const again = byId("again");
const limit = 2 * 1024 * 1024;
const entryHelp = "请从 EasyCLIProxyAPI 的「插件 → AI Studio 账号导入」进入，并确保已连接 CPA。";
let state = "";
let timer;
let busy = false;
let saving = false;
let pendingChoice = "";

// EasyCLIProxyAPI supplies the current management session to plugin pages.
// Use it only on fixed, same-origin CPA routes. Never copy it into the form.
function managementKey() {
  try {
    return JSON.parse(localStorage.getItem("cli-proxy-auth"))?.state?.managementKey;
  } catch {
    return null;
  }
}

class ImportError extends Error {}

async function management(path, options = {}) {
  const key = managementKey();
  if (!key) throw new ImportError(entryHelp);
  const response = await fetch("/v0/management/" + path, {
    ...options, headers: { ...options.headers, Authorization: "Bearer " + key },
    signal: AbortSignal.timeout(75000),
    mode: "same-origin", credentials: "same-origin", redirect: "error", cache: "no-store"
  });
  if (response.status === 401 || response.status === 403) throw new ImportError(entryHelp);
  if (response.status === 204) return;
  const data = await response.json().catch(() => null);
  if (!response.ok) {
    if (data?.import_error) throw new ImportError(data.import_error);
    throw new ImportError("CPA 未能处理请求，请检查插件状态及是否有其他登录正在进行。");
  }
  return data;
}

function post(action, body = "", keepalive = false) {
  return management("aistudio2api/import/" + action, {
    method: "POST", body, keepalive, headers: { "X-AIStudio-Import": state, "Content-Type": "text/plain" }
  });
}

function showTitle(text) {
  byId("title").textContent = text;
  byId("title").focus();
}

function feedback(text = "", error = false) {
  message.className = error ? "error" : "";
  message.textContent = text;
}

function inputError(text = "") {
  feedback(text, !!text);
  cookies.setAttribute("aria-invalid", String(!!text));
  cookies.setAttribute("aria-describedby", text ? "format message" : "format");
}

function controls() {
  const selecting = !byId("selection").hidden;
  cookies.disabled = busy || selecting || !!file.files.length;
  file.disabled = busy || selecting;
  for (const input of choices.querySelectorAll("input")) input.disabled = busy || !!pendingChoice;
  submit.disabled = back.disabled = busy;
  submit.textContent = saving ? "重新检查保存结果" : selecting ? "确认添加" : "识别账号";
  back.hidden = saving || (!selecting && !file.files.length && !cookies.value);
  back.textContent = selecting ? "取消导入" : file.files.length ? "清除文件" : "清空";
}

function clearSession() {
  clearInterval(timer);
  byId("timer").textContent = "";
  if (state && !saving) {
    // Best effort on navigation. The plugin also expires abandoned sessions.
    post("cancel", pendingChoice, true).catch(() => {});
    management("oauth-session?state=" + encodeURIComponent(state), { method: "DELETE", keepalive: true }).catch(() => {});
  }
  state = "";
  saving = false;
  pendingChoice = "";
  form.reset();
  choices.replaceChildren();
}

function resetForm() {
  clearSession();
  inputError();
  again.hidden = true;
  form.hidden = byId("source").hidden = false;
  byId("selection").hidden = true;
  controls();
  showTitle("AI Studio 账号导入");
  cookies.focus();
}

cookies.addEventListener("input", () => {
  inputError();
  controls();
});
cookies.addEventListener("invalid", () => inputError("请粘贴 Cookie 或选择导出文件。"));
file.addEventListener("change", () => {
  inputError();
  if (file.files[0]?.size > limit) {
    file.value = "";
    feedback("文件超过 2 MiB，请只导出当前环境的 Google Cookie。", true);
  } else if (file.files.length) {
    cookies.value = "";
  }
  controls();
});

function selectAccount({ accounts, remaining }) {
  form.reset();
  byId("source").hidden = true;
  byId("selection").hidden = false;
  for (const account of accounts) {
    const input = document.createElement("input");
    input.type = "radio";
    input.name = "account";
    input.value = account.id;
    input.required = true;
    input.checked = accounts.length === 1;
    const label = document.createElement("label");
    label.append(input, account.email);
    choices.append(label);
  }
  showTitle("核对 AI Studio 账号");
  feedback();
  const deadline = Date.now() + remaining;
  const tick = () => {
    const seconds = Math.ceil((deadline - Date.now()) / 1000);
    if (seconds <= 0 && !busy) {
      resetForm();
      feedback("导入已过期，请重新识别账号。", true);
      return;
    }
    if (seconds > 0) byId("timer").textContent = "剩余 " + Math.floor(seconds / 60) + ":" + String(seconds % 60).padStart(2, "0");
  };
  timer = setInterval(tick, 1000);
  tick();
}

async function identify() {
  const body = file.files[0] || new Blob([cookies.value]);
  if (body.size === 0 || body.size > limit) throw new ImportError("请选择非空文件或粘贴 Cookie，最大 2 MiB。");
  feedback("正在识别可用账号…");
  const start = await management("aistudio2api-auth-url?aistudio2api_import=cookie");
  if (!start?.state) throw new ImportError("无法开始导入，请重新打开插件页面。");
  state = start.state;
  try {
    selectAccount(await post("discover", body));
  } catch (error) {
    clearSession();
    throw error;
  }
}

async function save() {
  feedback("正在等待 CPA 保存凭证…");
  if (!saving) {
    pendingChoice = choices.querySelector(":checked").value;
    try {
      await post("confirm", pendingChoice);
    } catch (error) {
      if (!(error instanceof ImportError)) throw new ImportError("未收到确认结果，请再次点击「确认添加」重试。");
      pendingChoice = "";
      throw error;
    }
    if (!state) return;
    saving = true;
    clearInterval(timer);
    byId("timer").textContent = "";
  }
  // Polling is what causes CPA to write and register the confirmed credential.
  for (let i = 0; i < 10; i++) {
    if (!state) return;
    const result = await management("get-auth-status?state=" + encodeURIComponent(state), { keepalive: true });
    if (!state) return;
    if (result?.status === "ok") {
      const email = choices.querySelector(":checked").parentElement.textContent;
      clearSession();
      form.hidden = true;
      again.hidden = false;
      showTitle("账号已导入");
      feedback(email + " 的凭证已保存，可在「凭证管理」中查看。");
      return;
    }
    if (result?.status === "error") {
      resetForm();
      throw new ImportError("CPA 未能保存凭证，请检查凭证目录及账号状态后重试。");
    }
    if (result?.status !== "wait") throw new ImportError("未收到保存结果，请重新检查。");
    await new Promise(resolve => setTimeout(resolve, 500));
  }
  throw new ImportError("CPA 仍在处理，请稍后重新检查保存结果。");
}

form.addEventListener("submit", async event => {
  event.preventDefault();
  if (busy) return;
  busy = true;
  controls();
  const identifying = byId("selection").hidden;
  try {
    if (identifying) await identify();
    else await save();
  } catch (error) {
    const text = error instanceof ImportError ? error.message : "未收到 CPA 的响应，请检查连接后重试。";
    if (identifying) inputError(text);
    else feedback(text, true);
  } finally {
    busy = false;
    controls();
  }
});

back.addEventListener("click", resetForm);
again.addEventListener("click", resetForm);
window.addEventListener("pagehide", clearSession);
window.addEventListener("pageshow", event => {
  if (event.persisted && managementKey() && window.isSecureContext) resetForm();
});
if (!managementKey()) feedback(entryHelp);
else if (!window.isSecureContext) feedback("请通过 HTTPS 或本机地址访问 CPA 后再导入账号。");
else form.hidden = false;
