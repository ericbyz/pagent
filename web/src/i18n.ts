// Minimal i18n: reactive locale with three sources — explicit choice
// (persisted locally and on the host so the agent speaks the same language),
// or "auto", which follows the browser language.
import { reactive } from "vue";

type Dict = Record<string, string>;

const zh: Dict = {
  // sidebar
  newChat: "＋ 新对话",
  navChat: "💬 聊天",
  navFiles: "📁 文件",
  navSkills: "🧩 技能",
  navAuto: "⏱ 自动化",
  navSettings: "⚙ 设置",
  conversations: "会话",
  model: "模型",
  online: "在线",
  offline: "离线",
  renameTitle: "重命名会话",
  deleteTitle: "删除会话",
  // chat
  emptyTag: "你的 NAS 智能助手 — 找文件、读日志、跑命令、定时干活",
  s1: "还有多少可用空间？",
  s2: "workspace 里有什么？",
  s3: "语义搜索备份相关文档",
  s4: "建一个每日巡检任务",
  firstTime: "第一次使用？",
  configureModel: "先配置一个模型",
  composerHint: "给 pagent 发消息…",
  send: "发送",
  stop: "停止",
  modeAuto: "⚡ 自动",
  modeConfirm: "🤔 确认",
  modeRO: "🔒 只读",
  hintFull: "读取自动 · 写入/删除需确认",
  hintBalanced: "写入和未知工具先询问",
  hintRO: "仅允许读取类操作",
  footnote: "pagent 可能会出错，请注意核查。",
  toolFlow: "调用流程",
  toolRunning: "运行中",
  toolDone: "完成",
  toolFailed: "失败",
  thinking: "思考过程",
  confirmTitle: "确认工具调用",
  allow: "允许",
  deny: "拒绝",
  cancel: "取消",
  // files
  searchPlaceholder: "语义搜索：按内容含义查找文件…（回车搜索）",
  searchBtn: "搜索",
  searching: "搜索中…",
  clear: "清除",
  noMatch: "索引中没有匹配内容。",
  newFile: "＋ 新建文件",
  uploading: "上传中…",
  upload: "上传",
  colName: "名称",
  colSize: "大小",
  colMtime: "修改时间",
};

const en: Dict = {
  newChat: "＋ New chat",
  navChat: "💬 Chat",
  navFiles: "📁 Files",
  navSkills: "🧩 Skills",
  navAuto: "⏱ Automations",
  navSettings: "⚙ Settings",
  conversations: "Conversations",
  model: "Model",
  online: "online",
  offline: "offline",
  renameTitle: "Rename conversation",
  deleteTitle: "Delete conversation",
  emptyTag: "Your NAS assistant — find files, read logs, run tasks",
  s1: "How much free space is left?",
  s2: "What's in the workspace?",
  s3: "Semantically search backup docs",
  s4: "Create a daily inspection task",
  firstTime: "First time?",
  configureModel: "Configure a model",
  composerHint: "Message pagent…",
  send: "Send",
  stop: "Stop",
  modeAuto: "⚡ Auto",
  modeConfirm: "🤔 Confirm",
  modeRO: "🔒 Read-only",
  hintFull: "reads run free · writes and deletions ask",
  hintBalanced: "writes and unknown tools ask first",
  hintRO: "read-only operations only",
  footnote: "pagent may make mistakes.",
  toolFlow: "Tool calls",
  toolRunning: "running",
  toolDone: "done",
  toolFailed: "failed",
  thinking: "Thinking",
  confirmTitle: "Confirm tool call",
  allow: "Allow",
  deny: "Deny",
  cancel: "Cancel",
  searchPlaceholder: "Semantic search: find files by meaning… (Enter)",
  searchBtn: "Search",
  searching: "Searching…",
  clear: "Clear",
  noMatch: "No matches in the index.",
  newFile: "＋ New file",
  uploading: "Uploading…",
  upload: "Upload",
  colName: "Name",
  colSize: "Size",
  colMtime: "Modified",
};

const DICTS: Record<string, Dict> = { "zh-CN": zh, en };

export const i18n = reactive({
  pref: "auto", // auto | zh-CN | en
  resolved: "zh-CN",
});

function resolve(pref: string): string {
  if (pref === "zh-CN" || pref === "en") return pref;
  const nav = typeof navigator !== "undefined" ? navigator.language : "zh-CN";
  return /^zh|^\s*zh/i.test(nav) ? "zh-CN" : "en";
}

export function t(key: string): string {
  const d = DICTS[i18n.resolved] ?? zh;
  return d[key] ?? zh[key] ?? key;
}

/** Apply a preference: updates state, persists locally + on the host. */
export async function setLocale(pref: string) {
  i18n.pref = pref;
  i18n.resolved = resolve(pref);
  try { localStorage.setItem("pagent-locale", pref); } catch { /* private mode */ }
  try {
    await fetch("/api/ui-prefs", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ locale: pref }),
    });
  } catch { /* host offline; local pref still works */ }
}

/** Boot: local choice wins, then fall back to what the host has saved. */
export async function initI18n() {
  let pref = "";
  try { pref = localStorage.getItem("pagent-locale") ?? ""; } catch { /* */ }
  if (!pref) {
    try {
      const resp = await fetch("/api/ui-prefs");
      if (resp.ok) pref = (await resp.json()).locale ?? "";
    } catch { /* offline */ }
  }
  i18n.pref = pref || "auto";
  i18n.resolved = resolve(i18n.pref);
}
