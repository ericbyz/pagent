// Minimal i18n: reactive locale with three sources — explicit choice
// (persisted locally and on the host so the agent speaks the same language),
// or "auto", which follows the browser language.
import { reactive } from "vue";
import { API_BASE } from "./api";

type Dict = Record<string, string>;

const zh: Dict = {
  // sidebar
  newChat: "新建对话",
  navChat: "对话",
  navFiles: "资料库",
  navSkills: "技能",
  navAuto: "自动化",
  navSettings: "设置",
  workspaceNav: "工作区导航",
  conversations: "历史会话",
  noSessions: "暂无历史会话",
  model: "模型",
  online: "在线",
  offline: "离线",
  connecting: "连接中",
  renameTitle: "重命名会话",
  deleteTitle: "删除会话",
  // chat
  emptyTitle: "今天想处理什么？",
  emptyTag: "在 NAS 上查找文件、查看系统信息，或安排定时任务。",
  s1: "还有多少可用空间？",
  s2: "帮我找一下资料库里的会议纪要",
  s3: "语义搜索备份相关文档",
  s4: "建一个每日巡检任务",
  configureModel: "先配置一个模型",
  composerHint: "给 pagent 发消息…",
  waitingConnection: "等待聊天服务连接…",
  dismiss: "关闭提示",
  generating: "正在生成回复",
  toolPolicy: "工具权限",
  send: "发送",
  stop: "停止",
  modeAuto: "自动",
  modeConfirm: "确认",
  modeRO: "只读",
  hintFull: "自动执行，包括写入、删除和命令",
  hintBalanced: "读取免确认，其他工具按清单或询问",
  hintRO: "仅允许读取类操作",
  toolFlow: "调用流程",
  toolRunning: "运行中",
  toolDone: "完成",
  toolFailed: "失败",
  thinking: "思考过程",
  confirmTitle: "确认工具调用",
  allow: "允许",
  deny: "拒绝",
  cancel: "取消",
  // library (AI 资料库)
  searchPlaceholder: "按含义搜索资料库…",
  semanticSearch: "语义搜索",
  searchResults: "搜索结果",
  relevance: "相关度",
  refresh: "刷新",
  searchBtn: "搜索",
  searching: "搜索中…",
  clear: "清除",
  noMatch: "没有匹配的内容。",
  colName: "名称",
  colSize: "大小",
  colMtime: "修改时间",
  libTitle: "AI 资料库",
  indexedFiles: "已索引文件",
  mediaEmpty: "未识别出清晰的文字、物体或语音。",
  allShares: "全部共享文件夹",
  libFolders: "共享文件夹",
  libPickFolders: "选择共享文件夹",
  libPickHint: "选择资料库可访问的共享文件夹。保存不会开始索引。",
  libShareSearch: "搜索共享文件夹",
  libShareNone: "没有匹配的共享文件夹",
  libSelected: "已选",
  libShareCount: "共 {n} 个",
  libNoTos: "未检测到 TOS 登录会话：请先登录 TOS 网页后从桌面打开 pagent。",
  needTosLogin: "需要 TOS 登录 · Sign in",
  needTosLoginTop: "尚未登录 TOS，或登录会话已过期。请登录后返回 pagent。",
  needTosLoginIframe: "尚未登录 TOS，或登录会话已过期。请在 TOS 桌面完成登录后重试。",
  goTosLogin: "前往 TOS 登录",
  retryAuth: "重试",
  reloadPage: "刷新页面",
  notAuthorized: "无权限 · Not authorized",
  notAuthorizedAs: "当前用户 {name} 尚未获得 pagent 的使用授权，请联系 NAS 管理员在 控制面板 → 访问权限 → 应用程序 中授权。",
  notAuthorizedHint: "当前 TOS 用户尚未获得 pagent 的使用授权，请联系 NAS 管理员授权。",
  libNone: "还没有选择任何共享文件夹。",
  libKindAll: "全部",
  libKindDocument: "文档",
  libKindAudio: "音频",
  libKindVideo: "视频",
  libKindImage: "图片",
  libEmpty: "没有符合条件的已索引文件。",
  libScanNow: "重新索引",
  libScanning: "索引中…",
  libModelIndexed: "已索引",
  indexedExcerpt: "无法读取原文件，以下是已索引的片段。",
  matchName: "文件名", matchText: "正文", matchSemantic: "语义",
  libModelMissing: "未配置向量模型",
  libModelHint: "请在“设置 → 模型管理 → 语义检索”中启用检索模型。",
  libChunks: "向量块",
  libSaving: "保存中…",
  libSave: "保存",
  libDownload: "下载",
  libPreviewFail: "预览失败：仅文本文件支持预览。",
  libPagePrev: "上一页",
  libPageNext: "下一页",
  libTotalItems: "项",
  libEncrypted: "已加密",
  libHidden: "隐藏",
  download: "下载",
  preview: "预览",
};

const en: Dict = {
  newChat: "New chat",
  navChat: "Chat",
  navFiles: "Library",
  navSkills: "Skills",
  navAuto: "Automations",
  navSettings: "Settings",
  workspaceNav: "Workspace navigation",
  conversations: "Conversations",
  noSessions: "No past conversations",
  model: "Model",
  online: "Online",
  offline: "Offline",
  connecting: "Connecting",
  renameTitle: "Rename conversation",
  deleteTitle: "Delete conversation",
  emptyTitle: "What would you like to do?",
  emptyTag: "Find files, check your NAS, or schedule a task.",
  s1: "How much free space is left?",
  s2: "Find meeting notes in my library",
  s3: "Semantically search backup docs",
  s4: "Create a daily inspection task",
  configureModel: "Configure a model",
  composerHint: "Message pagent…",
  waitingConnection: "Waiting for chat to connect…",
  dismiss: "Dismiss",
  generating: "Generating a reply",
  toolPolicy: "Tool permissions",
  send: "Send",
  stop: "Stop",
  modeAuto: "Auto",
  modeConfirm: "Confirm",
  modeRO: "Read-only",
  hintFull: "auto-run including writes, deletions and shell",
  hintBalanced: "ask for non-read tools unless listed",
  hintRO: "read-only operations only",
  toolFlow: "Tool calls",
  toolRunning: "running",
  toolDone: "done",
  toolFailed: "failed",
  thinking: "Thinking",
  confirmTitle: "Confirm tool call",
  allow: "Allow",
  deny: "Deny",
  cancel: "Cancel",
  searchPlaceholder: "Search the library by meaning…",
  semanticSearch: "Semantic search",
  searchResults: "Search results",
  relevance: "Relevance",
  refresh: "Refresh",
  searchBtn: "Search",
  searching: "Searching…",
  clear: "Clear",
  noMatch: "No matches.",
  colName: "Name",
  colSize: "Size",
  colMtime: "Modified",
  libTitle: "AI Library",
  indexedFiles: "Indexed files",
  mediaEmpty: "No clear text, objects or speech detected.",
  allShares: "All shared folders",
  libFolders: "Shared folders",
  libPickFolders: "Choose shared folders",
  libPickHint: "Choose accessible shares. Saving does not start indexing.",
  libShareSearch: "Search shares",
  libShareNone: "No matching shares",
  libSelected: "Selected",
  libShareCount: "{n} total",
  libNoTos: "No TOS session detected: log in to the TOS web UI and open pagent from its desktop.",
  needTosLogin: "TOS sign-in required",
  needTosLoginTop: "You are not logged in to TOS, or the session has expired. Sign in and come back.",
  needTosLoginIframe: "You are not logged in to TOS, or the session has expired. Sign in on the TOS desktop and retry.",
  goTosLogin: "Go to TOS login",
  retryAuth: "Retry",
  reloadPage: "Reload",
  notAuthorized: "Not authorized",
  notAuthorizedAs: "The current user {name} has not been granted access to pagent. Ask the NAS administrator to authorize it under Control Panel → Privileges → Applications.",
  notAuthorizedHint: "The current TOS user has not been granted access to pagent. Ask the NAS administrator to authorize it.",
  libNone: "No shared folder selected yet.",
  libKindAll: "All",
  libKindDocument: "Documents",
  libKindAudio: "Audio",
  libKindVideo: "Video",
  libKindImage: "Images",
  libEmpty: "No matching indexed files.",
  libScanNow: "Reindex",
  libScanning: "Indexing…",
  libModelIndexed: "model ready",
  indexedExcerpt: "Original unavailable. Showing the indexed excerpt.",
  matchName: "Filename", matchText: "Text", matchSemantic: "Semantic",
  libModelMissing: "no embedding model",
  libModelHint: "Enable an embedding model in Settings → Model management → Semantic search.",
  libChunks: "chunks",
  libSaving: "Saving…",
  libSave: "Save",
  libDownload: "Download",
  libPreviewFail: "Preview failed: only text files can be previewed.",
  libPagePrev: "Prev",
  libPageNext: "Next",
  libTotalItems: "items",
  libEncrypted: "encrypted",
  libHidden: "hidden",
  download: "Download",
  preview: "Preview",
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
  document.documentElement.lang = i18n.resolved;
  try { localStorage.setItem("pagent-locale", pref); } catch { /* private mode */ }
  try {
    await fetch(API_BASE + "/api/ui-prefs", {
      method: "PUT",
      headers: { "Content-Type": "application/json", "X-Pagent-Client": "web" },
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
      const resp = await fetch(API_BASE + "/api/ui-prefs");
      if (resp.ok) pref = (await resp.json()).locale ?? "";
    } catch { /* offline */ }
  }
  i18n.pref = pref || "auto";
  i18n.resolved = resolve(i18n.pref);
  document.documentElement.lang = i18n.resolved;
}
