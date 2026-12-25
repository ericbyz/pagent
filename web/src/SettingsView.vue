<script setup lang="ts">
import MediaProgress from "./MediaProgress.vue";
const lowCPU = ref(localStorage.getItem("pagent.media.lowCPU") === "1");
watch(lowCPU, value => localStorage.setItem("pagent.media.lowCPU", value ? "1" : "0"));
import { computed, onMounted, ref, watch } from "vue";
import { jsonRequest, request } from "./api";
import { i18n, setLocale } from "./i18n";
import PSelect from "./pSelect.vue";
import PToggle from "./pToggle.vue";
import PProgress from "./PProgress.vue";
import { confirmDialog } from "./dialog";
import LocalModelRow from "./LocalModelRow.vue";
import ModelDownloads from "./ModelDownloads.vue";
import UiIcon from "./UiIcon.vue";

interface Provider {
  index?: number;
  name: string;
  base_url: string;
  api: string;
  model: string;
  context: number;
  key_set: boolean;
  api_key?: string;
}

const props = defineProps<{ initialSection: string }>();
const emit = defineEmits<{ changed: [section: string] }>();

// ---- navigation ----
const search = ref("");
const modelTabs = [
  { id: "chat", label: "对话模型", terms: "聊天 大语言 llm api 默认" },
  { id: "retrieval", label: "语义检索", terms: "语义搜索 向量 嵌入 embedding bge minilm ollama 下载" },
  { id: "media", label: "媒体识别", terms: "图片 视频 音频 语音 文字 低负载 ocr sensevoice mobilenet" },
] as const;
type ModelTab = typeof modelTabs[number]["id"];
const modelTab = ref<ModelTab>(props.initialSection === "search" ? "retrieval" : "chat");
const active = ref(props.initialSection === "search" ? "models" : props.initialSection);
const canSave = computed(() => active.value === "models" ? modelTab.value === "chat" : active.value === "policy");
const matchingTab = computed(() => {
  const q = search.value.trim().toLowerCase();
  return q && modelTabs.find(tab => (tab.label + " " + tab.terms).includes(q));
});
const ready = ref({ models: false, tos: false, policy: false });

// 模型管理: everyone may ADD providers (Phase C product rule 新增可以，
// 管理不行 — the server enforces append-only); 设为默认/编辑/删除 controls
// are hidden per row for non-admins via canManageModels.
interface NavItem { key: string; label: string; icon: "model" | "send" | "stop" | "refresh" | "download" | "chat" | "files" | "file" | "skills" | "automations" | "settings" | "plus" | "close" | "edit" | "trash" | "disk" | "search" | "sun" | "display" | "shield" | "info" | "upload" | "layers" }
interface NavGroup { label: string; items: NavItem[] }

const groups: NavGroup[] = [
  { label: "通用", items: [
    { key: "appearance", label: "外观", icon: "sun" },
    { key: "models", label: "模型管理", icon: "model" },
  ] },
  { label: "系统与安全", items: [
    { key: "tos", label: "TOS 身份", icon: "display" },
    { key: "policy", label: "安全与策略", icon: "shield" },
    { key: "about", label: "关于", icon: "info" },
  ] },
];



const navGroups = computed<NavGroup[]>(() => {
  const base = groups;
  const q = search.value.trim().toLowerCase();
  if (!q) return base;
  return base
    .map((g) => ({ ...g, items: g.items.filter((i) => i.label.toLowerCase().includes(q) || (i.key === "models" && (matchingTab.value || "模型设置".includes(q)))) }))
    .filter((g) => g.items.length > 0);
});

function navTo(item: { key: string }) {
  if (item.key === "models" && matchingTab.value) modelTab.value = matchingTab.value.id;
  active.value = item.key;
  savedFlash.value = "";
  error.value = "";
  if (panelEl.value) panelEl.value.scrollTop = 0;
}

// ---- appearance ----
const theme = ref("system");
const fontSize = ref(15);
function applyTheme() {
  fontSize.value = Math.min(20, Math.max(12, Number(fontSize.value) || 15));
  const root = document.documentElement;
  root.dataset.theme = theme.value;
  root.style.fontSize = fontSize.value + "px";
}
function persistUiPrefs() {
  try {
    localStorage.setItem("pagent-ui", JSON.stringify({ theme: theme.value, fontSize: fontSize.value }));
  } catch { /* storage unavailable */ }
}
function loadUiPrefs() {
  try {
    const saved = JSON.parse(localStorage.getItem("pagent-ui") ?? "");
    if (saved?.theme) theme.value = saved.theme;
    if (saved?.fontSize) fontSize.value = saved.fontSize;
  } catch {
    /* defaults */
  }
  applyTheme();
}

// ---- models ----
const list = ref<Provider[]>([]);
const activeIdx = ref(0);
// providers present at load are "managed" (admin-only ops); a normal user
// may only fill in rows added during this session
const lockedProviders = ref(new Set<string>());
function provKey(p: { name?: string; base_url?: string; api?: string; model?: string }): string {
  return `${p.base_url}|${p.api}|${p.model}|${p.name ?? ""}`;
}
const canManageModels = computed(() => tosUser.value?.admin === true);
function rowEditable(p: { name?: string; base_url?: string; api?: string; model?: string }): boolean {
  return canManageModels.value || !lockedProviders.value.has(provKey(p));
}
const expandedIdx = ref(-1);
const showPresets = ref(false);

// mainstream one-click presets: color mark, display label, prefilled endpoint
const PRESETS = [
  { key: "deepseek",  label: "DeepSeek",       mark: "DS",  color: "#4D6BFE", base_url: "https://api.deepseek.com/v1",       api: "openai-completions",  model: "deepseek-flash" },
  { key: "zhipu",     label: "智谱 GLM",        mark: "GLM", color: "#3859FF", base_url: "https://open.bigmodel.cn/api/paas/v4", api: "openai-completions", model: "glm-4.6" },
  { key: "kimi",      label: "Kimi 月之暗面",    mark: "K",   color: "#171D25", base_url: "https://api.moonshot.cn/v1",        api: "openai-completions",  model: "kimi-k2-0905-preview" },
  { key: "openai",    label: "OpenAI",         mark: "AI",  color: "#000000", base_url: "https://api.openai.com/v1",         api: "openai-completions",  model: "gpt-4o-mini" },
  { key: "anthropic", label: "Anthropic",      mark: "A",   color: "#D97757", base_url: "https://api.anthropic.com/v1",      api: "anthropic-messages",  model: "claude-sonnet-4-20250514" },
  { key: "ollama",    label: "Ollama 本机",     mark: "O",   color: "#6B7280", base_url: "http://127.0.0.1:11434/v1",         api: "openai-completions",  model: "" },
  { key: "custom",    label: "自定义端点",       mark: "⚙",   color: "#6B7280", base_url: "",                                  api: "openai-completions",  model: "" },
];

function markColor(p: Provider) {
  const hit = (PRESETS as { base_url: string; color: string; mark: string }[]).find((x) => p.base_url === x.base_url);
  if (hit) return hit.color;
  return "#6B7280";
}
function markText(p: Provider) {
  if (p.name) return p.name.slice(0, 2).toUpperCase();
  const hit = (PRESETS as { base_url: string; color: string; mark: string }[]).find((x) => p.base_url === x.base_url);
  return hit ? hit.mark : "⚙";
}

function addFromPreset(key: string) {
  const preset = PRESETS.find((x) => x.key === key);
  if (!preset) return;
  list.value.push({
    name: preset.label,
    base_url: preset.base_url,
    api: preset.api,
    model: preset.model,
    context: 0,
    key_set: false,
    api_key: "",
  });
  const idx = list.value.length - 1;
  if (idx === 0) activeIdx.value = idx;
  expandedIdx.value = idx;
  showPresets.value = false;
}

function toggleEdit(i: number) {
  expandedIdx.value = expandedIdx.value === i ? -1 : i;
}

async function loadModels() {
  try {
    const resp = await request("/api/models");
    if (!resp.ok) return;
    const cfg = await resp.json();
    list.value = ((cfg.providers ?? []) as Provider[]).map((p) => ({ ...p, api_key: "" }));
    lockedProviders.value = new Set(list.value.map((p) => provKey(p)));
    activeIdx.value = cfg.active ?? 0;
    ready.value.models = true;
  } catch {
    /* host offline */
  }
}

function removeProvider(i: number) {
  list.value.splice(i, 1);
  if (activeIdx.value === i) activeIdx.value = 0;
  else if (activeIdx.value > i) activeIdx.value--;
  if (expandedIdx.value === i) expandedIdx.value = -1;
  else if (expandedIdx.value > i) expandedIdx.value--;
}

// 删除必须立即生效（用户预期：点删除就是删了，不是改了本地草稿）。
// 确认弹窗防误触；服务端要求至少保留一个完整 provider。
async function removeProviderConfirmed(i: number) {
  const p = list.value[i];
  if (!p || saving.value) return;
  const ok = await confirmDialog({
    title: "删除对话模型",
    message: `「${p.name || p.model || "未命名"}」将从模型列表移除，正在使用它的对话会退回默认模型。`,
    confirmLabel: "删除",
    danger: true,
  });
  if (!ok) return;
  removeProvider(i);
  await persistModels("已删除");
}

async function persistModels(feedback: string) {
  const providers = list.value.map(({ name, base_url, api, model, context, api_key }) => ({
    name, base_url, api, model, context: context || 0, api_key: api_key || undefined,
  }));
  await jsonRequest("/api/models", "PUT", { providers, active: activeIdx.value });
  await loadModels();
  savedFlash.value = feedback;
}

// ---- TOS identity (Phase C: no stored account — pagent acts as the
// TOS user whose session the browser carries; this card just shows who) ----
const tosUser = ref<{ name: string; admin: boolean } | null>(null);
async function loadTOS() {
  try {
    const resp = await request("/api/auth");
    if (resp.ok) {
      const meta = await resp.json();
      if (meta.authenticated) tosUser.value = meta.user;
      ready.value.tos = true;
    }
  } catch {
    /* ignore */
  }
}

// ---- policy ----
const policyForm = ref({ preset: "balanced", allow: "", deny: "" });
async function loadPolicy() {
  try {
    const resp = await request("/api/policy");
    if (!resp.ok) return;
    const p = await resp.json();
    policyForm.value.preset = p.preset ?? "balanced";
    policyForm.value.allow = (p.allow ?? []).join(", ");
    policyForm.value.deny = (p.deny ?? []).join(", ");
    ready.value.policy = true;
  } catch {
    /* ignore */
  }
}

// ---- about ----
const versionInfo = ref<{ version: string; pi: string } | null>(null);
async function loadVersion() {
  try {
    const resp = await request("/api/version");
    if (resp.ok) versionInfo.value = await resp.json();
  } catch {
    /* ignore */
  }
}

// ---- save ----
const error = ref("");
const savedFlash = ref("");
const saving = ref(false);
const panelEl = ref<HTMLElement | null>(null);
const sectionReady = computed(() => ready.value[active.value as keyof typeof ready.value]);
const loading = ref(true);

async function save() {
  const section = active.value;
  if (!sectionReady.value || saving.value) return;
  saving.value = true;
  error.value = "";
  savedFlash.value = "";
  try {
    if (section === "models") {
      await persistModels("已保存");
    } else if (section === "policy") {
      await jsonRequest("/api/policy", "PUT", {
        preset: policyForm.value.preset,
        allow: policyForm.value.allow.split(",").map((s) => s.trim()).filter(Boolean),
        deny: policyForm.value.deny.split(",").map((s) => s.trim()).filter(Boolean),
      });
    }
    savedFlash.value = "已保存";
    emit("changed", section);
  } catch (e) {
    error.value = (e as Error).message;
  } finally {
    saving.value = false;
  }
}

// ---- semantic search (embedding model + index status) ----
interface EmbedCfg { base_url: string; api_key: string; model: string }

const EMBED_PRESETS: { name: string; logo: string; color: string; base_url: string; model: string }[] = [
  { name: "SiliconFlow", logo: "S", color: "#7c3aed", base_url: "https://api.siliconflow.cn/v1", model: "BAAI/bge-m3" },
  { name: "智谱 GLM", logo: "Z", color: "#3859ff", base_url: "https://open.bigmodel.cn/api/paas/v4", model: "embedding-3" },
  { name: "Ollama 本地", logo: "O", color: "#111827", base_url: "http://127.0.0.1:11434/v1", model: "nomic-embed-text" },
];

const embed = ref<EmbedCfg>({ base_url: "", api_key: "", model: "" });
const keyURL = ref("");
const embedKeySet = computed(() => !!keyURL.value && keyURL.value === embed.value.base_url.trim());
const embedSaving = ref(false);
const embedFlash = ref("");
const embedError = ref("");

const localURL = "http://127.0.0.1:18261/v1";
const localProfiles: Record<string, [string, string, string]> = {
  "bge-small-zh-v1.5": ["中", "中文优先", "适合中文资料、通知和工作记录"],
  "bge-small-en-v1.5": ["EN", "英文优先", "适合英文邮件、技术文档和海外业务资料"],
  "paraphrase-multilingual-MiniLM-L12-v2": ["多", "多语言混合", "适合跨语言检索和多语种文档，内存占用较高"],
};
interface LocalCatalog {
  models: { id: string; size: number; installed: boolean }[];
  job: { model: string; running: boolean; bytes: number; error: string };
}
interface MediaModelInfo { id: string; size: number; installed: boolean; missing?: string[] }
const mediaState = ref<{
  media_ready:boolean; running:boolean; media_models:MediaModelInfo[];
  media_gate?:{worker:boolean;ffmpeg:boolean;ffprobe:boolean;python:boolean;runtime:boolean};
  progress:{media:boolean; current:string; low_cpu:boolean; media_step:{stage:string;done:number;total:number}}
}>();
const catalogJob = ref<{model:string; running:boolean; bytes:number; error:string}>({model:"",running:false,bytes:0,error:""});
const catalogModels = ref<{id:string; size:number; installed:boolean; missing?:string[]}[]>([]);
const mediaBusy = ref("");
// status rows carry local file sizes (0 while missing); progress needs the pin total
const mediaSize = (m: MediaModelInfo) => catalogModels.value.find((x) => x.id === m.id)?.size || m.size;

async function downloadMedia(id: string) {
  if (mediaBusy.value) return;
  mediaBusy.value = id;
  try {
    const resp = await jsonRequest("/api/media/local", "POST", { model: id });
    const data = await resp.json();
    if (data.job) catalogJob.value = data.job;
  } catch (e) {
    mediaError.value = (e as Error).message;
  } finally {
    mediaBusy.value = "";
  }
}
const mediaProfiles: typeof localProfiles = {
  "SenseVoice INT8": ["声", "语音转写", "将录音和视频中的语音转成带时间戳的文字"],
  "PP-OCRv6 Small": ["图", "图片文字识别", "提取截图、照片和扫描件中的文字"],
  "PP-OCRv4": ["帧", "视频文字识别", "从抽取的视频帧中识别字幕和画面文字"],
  "MobileNet V2": ["物", "物体分类", "为图片和视频画面生成动物、物品等类别标签"],
};
const catalog = ref<LocalCatalog | null>(null);
const currentLocal = ref("");
const currentService = ref("");
const source = ref<"local" | "custom">("local");
const embedLoadError = ref("");
const localError = ref("");
const localBusy = ref("");
const localNotice = ref("");
const mediaError = ref("");

async function refreshLocal() {
  try {
    const resp = await request("/api/embed/local");
    catalog.value = await resp.json();
    localError.value = "";
  } catch (e) {
    localError.value = (e as Error).message;
  }
}

watch([active, modelTab, () => catalog.value?.job.running ?? false], ([section, tab], _, cleanup) => {
  if (section !== "models" || tab === "chat") return;
  let stopped = false;
  let timer = 0;
  const poll = async () => {
    if (tab === "retrieval" || catalog.value?.job.running) await refreshLocal();
    if (tab === "media" && !stopped) {
      try {
        const data = await (await request("/api/search/status")).json();
        if (!stopped) mediaState.value = data;
      } catch { if (!stopped) mediaState.value = undefined; }
      try {
        const cat = await (await request("/api/media/local")).json();
        if (!stopped) {
          if (cat.models) catalogModels.value = cat.models;
          if (cat.job) catalogJob.value = cat.job;
        }
      } catch { /* catalog offline */ }
    }
    const busy = catalog.value?.job.running || (tab === "media" && (mediaState.value?.running || catalogJob.value.running));
    if (!stopped) timer = window.setTimeout(poll, busy ? 1200 : 8000);
  };
  void poll();
  cleanup(() => { stopped = true; clearTimeout(timer); });
}, { immediate: true });

async function useLocal(id: string, installed: boolean) {
  localBusy.value = id;
  localNotice.value = "";
  embedFlash.value = "";
  embedError.value = "";
  try {
    if (installed) {
      await jsonRequest("/api/embed", "PUT", { base_url: localURL, model: id });
      await loadEmbed();
      localNotice.value = "已启用 " + id + "。请前往资料库选择文件夹并开始索引。";
    } else {
      const resp = await jsonRequest("/api/embed/local", "POST", { model: id });
      catalog.value = await resp.json();
      await refreshLocal();
    }
  } catch (e) {
    localNotice.value = (e as Error).message;
  } finally {
    localBusy.value = "";
  }
}

async function loadEmbed() {
  try {
    const cfg = await (await request("/api/embed")).json();
    const local = cfg.base_url?.replace(/\/+$/, "") === localURL;
    currentLocal.value = local ? cfg.model : "";
    currentService.value = !local && cfg.model ? cfg.model : "";
    source.value = currentService.value ? "custom" : "local";
    embed.value = { base_url: local ? "" : cfg.base_url ?? "", api_key: "", model: currentService.value };
    keyURL.value = !local && cfg.key_set ? cfg.base_url : "";
    embedLoadError.value = "";
  } catch (e) { embedLoadError.value = (e as Error).message; }
}

async function disableEmbed() {
  const ok = await confirmDialog({
    title: "停用语义检索？",
    message: "停用后会停止当前索引任务，清除检索服务配置，并暂停语义检索和本地媒体识别。",
    confirmLabel: "停用",
    danger: true,
  });
  if (ok) void saveEmbed(true);
}

async function saveEmbed(disable = false) {
  embedSaving.value = true;
  embedError.value = "";
  embedFlash.value = "";
  try {
    await jsonRequest("/api/embed", "PUT", disable ? {base_url:"",model:""} : embed.value);
    embedFlash.value = disable ? "" : "已保存。请在资料库手动开始索引。";
    localNotice.value = disable ? "已停用语义检索。" : "";
    await loadEmbed();
  } catch (e) {
    embedError.value = (e as Error).message;
  } finally {
    embedSaving.value = false;
  }
}

function applyEmbedPreset(pr: { base_url: string; model: string }) {
  if (embed.value.base_url !== pr.base_url) embed.value.api_key = "";
  embed.value.base_url = pr.base_url;
  embed.value.model = pr.model;
}

async function loadSettings() {
  loading.value = true;
  await Promise.all([loadModels(), loadTOS(), loadPolicy(), loadVersion(), loadEmbed()]);
  loading.value = false;
}

onMounted(() => {
  loadUiPrefs();
  void loadSettings();
});
</script>

<template>
  <div class="settings-page">
    <nav class="set-nav" aria-label="设置分类">
      <div class="search-wrap">
        <UiIcon name="search" class="search-icon" />
        <input v-model="search" class="field" type="search" aria-label="搜索设置" placeholder="搜索设置" />
      </div>
      <div v-for="g in navGroups" :key="g.label" class="nav-group">
        <div class="nav-group-label">{{ g.label }}</div>
        <button
          v-for="item in g.items" :key="item.key"
          class="nav-item" :aria-current="active === item.key ? 'page' : undefined" :disabled="saving"
          @click="navTo(item)"
        >
          <UiIcon :name="item.icon" />
          {{ item.label }}
        </button>
      </div>
      <p v-if="!navGroups.length" class="empty-state">没有匹配的设置。</p>
    </nav>

    <div ref="panelEl" class="set-panel page-scroll">
      <div class="page-content set-content">
      <header v-if="active === 'models'" class="model-header">
        <h2>模型管理</h2>
        <nav aria-label="模型用途" class="model-tabs">
          <button v-for="tab in modelTabs" :key="tab.id" type="button"
            :aria-pressed="modelTab === tab.id" :disabled="saving || embedSaving || !!localBusy"
            @click="modelTab = tab.id; savedFlash = ''; error = ''">{{ tab.label }}</button>
        </nav>
      </header>
      <div v-if="canSave && !sectionReady" class="notice" :role="loading ? 'status' : 'alert'" :data-error="!loading">
        {{ loading ? "正在读取配置…" : "无法读取配置" }}
        <button v-if="!loading" class="ghost" @click="loadSettings">重试</button>
      </div>
      <fieldset class="set-fields" :disabled="saving || canSave && !sectionReady">
      <!-- 外观 -->
      <template v-if="active === 'appearance'">
        <section class="s-section">
          <h2>外观</h2>
          <p class="s-desc">设置应用主题和界面文字大小。</p>
          <div class="s-card">
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">界面主题</div>
                <div class="s-sub">选择浅色、深色或跟随系统主题。</div>
              </div>
              <p-select
                :model-value="theme"
                aria-label="界面主题"
                :options="[
                  { value: 'system', label: '跟随系统' },
                  { value: 'light', label: '浅色' },
                  { value: 'dark', label: '深色' },
                ]"
                @update:model-value="theme = $event; applyTheme(); persistUiPrefs()"
              />
            </div>
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">界面语言 / Language</div>
                <div class="s-sub">跟随系统时按浏览器语言自动选择；也会决定 agent 的回复语言。Follows the browser on auto; also sets the agent's reply language.</div>
              </div>
              <p-select
                :model-value="i18n.pref"
                aria-label="界面语言 / Language"
                :options="[
                  { value: 'auto', label: '跟随系统 / Auto' },
                  { value: 'zh-CN', label: '简体中文' },
                  { value: 'en', label: 'English' },
                ]"
                @update:model-value="setLocale"
              />
            </div>
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">界面字号</div>
                <div class="s-sub">即时调整界面字号，范围为 12–20 px。</div>
              </div>
              <div class="s-input-unit">
                <input class="field num" aria-label="界面字号" v-model.number="fontSize" type="number" min="12" max="20" @change="applyTheme(); persistUiPrefs()" />
                <span class="unit">px</span>
              </div>
            </div>
          </div>
        </section>
      </template>

      <!-- 对话模型 -->
      <template v-else-if="active === 'models' && modelTab === 'chat'">
        <section class="s-section">
          <p class="s-desc">
            用于对话和生成回答。默认模型用于新对话，API 密钥保存在 NAS 本地。
          </p>

          <div class="s-card">
            <div v-for="(p, i) in list" :key="i" class="prov-line" :data-active="i === activeIdx">
              <span class="prov-logo" :style="{ background: markColor(p) }">{{ markText(p) }}</span>
              <div class="prov-name">
                {{ p.name || p.model || "(未命名)" }}
                <span v-if="i === activeIdx" class="status-tag" data-on="true">默认</span>
                <span v-if="!p.key_set && !p.api_key" class="status-tag">未设密钥</span>
                <span v-if="p.model && p.name !== p.model" class="prov-model">{{ p.model }}</span>
              </div>
              <span class="prov-ops">
                <button v-if="canManageModels && i !== activeIdx" class="ghost" @click="activeIdx = i">设为默认</button>
                <button v-if="rowEditable(p)" class="ghost" :aria-expanded="expandedIdx === i" @click="toggleEdit(i)">
                  {{ expandedIdx === i ? "收起" : "编辑" }}
                </button>
                <button v-if="canManageModels" class="ghost danger-text" :disabled="list.length <= 1 || saving"
                  :title="list.length <= 1 ? '至少保留一个对话模型' : ''" @click="removeProviderConfirmed(i)">删除</button>
              </span>
            </div>
            <p v-if="list.length === 0" class="empty-line">尚未添加模型。</p>
          </div>

          <!-- expanded editor -->
          <div v-for="(p, i) in list" :key="'e' + i">
            <div v-if="expandedIdx === i" class="s-card edit-card" :data-active="i === activeIdx">
              <div class="s-row">
                <div class="s-info"><div class="s-title">显示名称</div><div class="s-sub">界面上展示的名字。</div></div>
                <input class="field" aria-label="显示名称" v-model="p.name" placeholder="DeepSeek" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">模型 ID</div><div class="s-sub">发送给 API 的模型标识。</div></div>
                <input class="field" aria-label="模型 ID" v-model="p.model" placeholder="deepseek-flash" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">Base URL</div><div class="s-sub">OpenAI 兼容端点地址。</div></div>
                <input class="field" aria-label="Base URL" v-model="p.base_url" placeholder="https://api.deepseek.com/v1" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">API 密钥</div><div class="s-sub">{{ p.key_set ? "已保存，留空沿用。更换地址需重新输入。" : "保存在 NAS 本地。" }}</div></div>
                <input class="field" aria-label="API 密钥" v-model="p.api_key" type="password" :placeholder="p.key_set ? '(已存储)' : 'sk-…'" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">接口协议</div><div class="s-sub">端点使用的 API 类型。</div></div>
                <p-select
                  :model-value="p.api" aria-label="接口协议"
                  :options="[
                    { value: 'openai-completions', label: 'openai-completions' },
                    { value: 'openai-responses', label: 'openai-responses' },
                    { value: 'anthropic-messages', label: 'anthropic-messages' },
                    { value: 'google-generative-ai', label: 'google-generative-ai' },
                  ]"
                  @update:model-value="p.api = $event"
                />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">上下文窗口</div><div class="s-sub">令牌数，留空用默认 128000。</div></div>
                <div class="s-input-unit">
                  <input class="field num" aria-label="上下文窗口" :value="p.context || ''" type="number" min="1024" placeholder="128000" @input="p.context = Number(($event.target as HTMLInputElement).value)" />
                  <span class="unit">tok</span>
                </div>
              </div>
            </div>
          </div>

          <!-- one-click presets -->
          <div class="s-card add-card">
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">添加模型</div>
                <div class="s-sub">选择服务商一键填入地址与模型，只需补充 API 密钥。</div>
              </div>
              <button class="ghost outline" :aria-expanded="showPresets" @click="showPresets = !showPresets"><UiIcon v-if="!showPresets" name="plus" />{{ showPresets ? "收起" : "添加模型" }}</button>
            </div>
            <div v-if="showPresets" class="preset-grid">
              <button v-for="x in PRESETS" :key="x.key" class="preset-item" @click="addFromPreset(x.key)">
                <span class="preset-logo" :style="{ background: x.color }">{{ x.mark }}</span>
                <span class="preset-label">{{ x.label }}</span>
              </button>
            </div>
          </div>
        </section>
      </template>

      <!-- TOS -->
      <template v-else-if="active === 'tos'">
        <section class="s-section">
          <h2>TOS 身份</h2>
          <p class="s-desc">pagent 不设独立登录：你的 TOS 登录就是身份与权限。访问共享夹、执行文件操作都以你本人的 TOS 会话进行，权限完全跟随 TOS。</p>
          <div class="s-card">
            <div class="s-row">
              <div class="s-info"><div class="s-title">当前 TOS 用户</div><div class="s-sub">由平台会话自动识别，无法在此修改。</div></div>
              <span class="field identity-chip">{{ tosUser ? tosUser.name : "…" }}</span>
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">角色</div><div class="s-sub">管理员可改全局设置；普通用户仅用本人数据。</div></div>
              <span class="field identity-chip">{{ tosUser ? (tosUser.admin ? "管理员" : "普通用户") : "…" }}</span>
            </div>
          </div>
        </section>
      </template>

      <!-- 策略 -->
      <template v-else-if="active === 'policy'">
        <section class="s-section">
          <h2>安全与策略</h2>
          <p class="s-desc">控制 agent 使用工具的权限级别。拒绝清单在任何级别下都优先生效。</p>
          <div class="s-card">
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">策略级别</div>
                <div class="s-sub">自动：直接执行，包括写入、删除和命令。确认：读取直接执行，其他工具逐次询问。只读：仅开放已知读取工具，禁用命令。</div>
              </div>
              <p-select
                :model-value="policyForm.preset"
                aria-label="策略级别"
                :options="[
                  { value: 'full', label: '自动' },
                  { value: 'balanced', label: '确认模式' },
                  { value: 'read-only', label: '只读' },
                ]"
                @update:model-value="policyForm.preset = $event"
              />
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">允许清单</div><div class="s-sub">仅在确认模式下免询问，工具名用逗号分隔。</div></div>
              <input class="field" aria-label="允许清单" v-model="policyForm.allow" placeholder="pagent_host_info" />
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">拒绝清单</div><div class="s-sub">逗号分隔的工具名，始终拒绝（优先级最高）。</div></div>
              <input class="field" aria-label="拒绝清单" v-model="policyForm.deny" placeholder="bash" />
            </div>
          </div>
        </section>
      </template>

      <!-- 语义搜索 -->
      <template v-else-if="active === 'models' && modelTab === 'retrieval'">
        <p class="s-desc">为资料库中的文档和媒体识别结果建立向量索引。切换模型会停止当前索引任务，切换后请在资料库重新索引。</p>
        <p v-if="embedLoadError" class="err" role="alert">{{ embedLoadError }} <button class="ghost" @click="loadEmbed">重试</button></p>
        <div v-else class="current-model">
          <span>当前使用</span>
          <strong>{{ currentLocal || currentService || "未配置" }}</strong>
          <span v-if="currentLocal || currentService" class="status-tag">{{ currentLocal ? "NAS 本地" : "自定义服务" }}</span>
          <button v-if="currentLocal || currentService" class="ghost" :disabled="embedSaving || !!localBusy" @click="disableEmbed">停用检索模型</button>
        </div>
        <div class="source-switch" role="group" aria-label="检索模型来源">
          <button type="button" :aria-pressed="source === 'local'" @click="source = 'local'">NAS 本地</button>
          <button type="button" :aria-pressed="source === 'custom'" @click="source = 'custom'">自定义接口</button>
        </div>
        <section v-if="source === 'local'" class="s-section">
          <p class="s-desc">按资料语言选择模型。下载到 NAS 后需单独启用。向量在 NAS 上生成，云端对话仍会发送引用的片段。</p>
          <div v-if="catalog" class="s-card">
            <LocalModelRow v-for="m in catalog.models" :key="m.id"
              :model="m" :profile="localProfiles[m.id]" :active="currentLocal === m.id">
              <template #details>
                <ModelDownloads :model="m.id" />
                <template v-if="catalog.job.model === m.id">
                  <PProgress v-if="catalog.job.running" :max="m.size" :value="catalog.job.bytes" aria-label="下载进度" />
                  <span v-if="catalog.job.error" class="err" role="alert">{{ catalog.job.error }}</span>
                </template>
              </template>
              <span v-if="catalog.job.running && catalog.job.model === m.id" class="status-tag" role="status">
                {{ Math.floor(100 * catalog.job.bytes / m.size) }}%
              </span>
              <button v-else :class="m.installed ? 'primary' : 'ghost outline'" type="button"
                :disabled="!!localBusy || embedSaving || (!m.installed && catalog.job.running)"
                @click="useLocal(m.id, m.installed)">
                {{ localBusy === m.id ? (m.installed ? "试运行中…" : "准备中…") : m.installed ? "启用" : catalog.job.model === m.id && catalog.job.error ? "重试下载" : "下载到 NAS" }}
              </button>
            </LocalModelRow>
          </div>
          <p v-if="localError" role="alert" class="err">{{ localError }} <button class="ghost" @click="refreshLocal">重试</button></p>
          <p v-if="localNotice" role="status" class="s-desc">{{ localNotice }}</p>
        </section>
        <section v-else class="s-section">
          <p class="s-desc">支持兼容 OpenAI Embeddings 的服务和 Ollama。索引内容和搜索词会发送至所填地址。使用自定义接口时，本地媒体识别不可用。</p>
          <div class="s-card">
            <div class="preset-grid">
              <button
                v-for="pr in EMBED_PRESETS" :key="pr.name" class="preset-card" type="button"
                @click="applyEmbedPreset(pr)"
              >
                <span class="preset-logo" :style="{ background: pr.color }">{{ pr.logo }}</span>
                <span class="preset-name">{{ pr.name }}</span>
                <span class="preset-model">{{ pr.model }}</span>
              </button>
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">API 地址</div><div class="s-sub">OpenAI 兼容 embeddings 端点的基础地址。</div></div>
              <input class="field" aria-label="API 地址" v-model="embed.base_url" placeholder="https://api.siliconflow.cn/v1" />
            </div>
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">API Key</div>
                <div class="s-sub">{{ embedKeySet ? "已保存密钥，留空沿用。" : "本地 Ollama 可留空。" }}</div>
              </div>
              <input class="field" aria-label="API Key" v-model="embed.api_key" type="password" :placeholder="embedKeySet ? '留空沿用已存值' : '按服务要求填写'" />
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">模型</div><div class="s-sub">如 BAAI/bge-m3、embedding-3、nomic-embed-text。</div></div>
              <input class="field" aria-label="嵌入模型" v-model="embed.model" placeholder="BAAI/bge-m3" />
            </div>
            <div class="s-actions">
              <span v-if="embedFlash" class="flash" role="status">{{ embedFlash }}</span>
              <span v-if="embedError" class="err" role="alert">{{ embedError }}</span>
              <button class="primary" :disabled="embedSaving || !!localBusy || !embed.base_url.trim() || !embed.model.trim()" @click="saveEmbed()">
                {{ embedSaving ? "保存中…" : "启用自定义检索服务" }}
              </button>
            </div>
          </div>
        </section>

      </template>

      <template v-else-if="active === 'models' && modelTab === 'media'">
        <section class="s-section">
          <p class="s-desc">启用本地语义检索后，以下模型将用于媒体识别。在资料库索引时勾选“本地媒体识别”，模型会按需加载。</p>
          <p v-if="mediaError" class="err" role="alert">{{ mediaError }}</p>
          <p v-if="mediaState?.media_gate && !mediaState.media_gate.worker" class="notice" data-error="true" role="alert">媒体 worker 未部署，请先安装媒体组件包。</p>
          <div v-if="mediaState" class="s-card">
            <LocalModelRow v-for="m in mediaState.media_models" :key="m.id"
              :model="m" :profile="mediaProfiles[m.id]" :active="mediaState.media_ready">
              <template v-if="catalogJob.model === m.id && catalogJob.running" #details>
                <PProgress :value="catalogJob.bytes" :max="m.size" aria-label="下载进度" />
                <span v-if="catalogJob.error" class="err" role="alert">{{ catalogJob.error }}</span>
              </template>
              <span v-if="catalogJob.model === m.id && catalogJob.running" class="status-tag" role="status">
                {{ Math.floor(100 * catalogJob.bytes / mediaSize(m)) }}%
              </span>
              <button v-else-if="!m.installed && m.id !== 'PP-OCRv4'" class="ghost outline" type="button"
                :disabled="catalogJob.running || !!mediaBusy"
                @click="downloadMedia(m.id)">
                {{ mediaBusy === m.id ? "准备中…" : "下载到 NAS" }}
              </button>
              <span v-else-if="!m.installed" class="status-tag">未部署</span>
              <span v-else class="status-tag" data-on="true">就绪</span>
            </LocalModelRow>
          </div>
          <div class="s-card">
            <div class="s-row">
              <div class="s-info"><div class="s-title">低负载识别</div>
                <div class="s-sub">将媒体推理从双线程调整为单线程。在此浏览器下次开始索引时生效。</div>
              </div>
              <PToggle v-model="lowCPU" aria-label="低负载识别" />
            </div>
          </div>
          <p v-if="!mediaState" class="s-desc">暂未获取媒体状态</p>
          <p v-else-if="mediaState.media_gate?.worker && mediaState.media_gate.runtime === false" class="notice" data-error="true">媒体运行依赖加载失败。请让管理员检查 Python、OpenCV、RapidOCR 和语音组件，无需重新下载模型。</p>
          <p v-else-if="!mediaState.media_ready" class="s-desc">下载模型并启用本地检索后即可开始。<button class="ghost" @click="modelTab = 'retrieval'; source = 'local'">前往语义检索 →</button></p>
          <template v-else-if="mediaState.running && mediaState.progress.media_step?.stage">
            <p class="s-desc">{{ mediaState.progress.current }}</p>
            <MediaProgress :step="mediaState.progress.media_step" :low="mediaState.progress.low_cpu" />
          </template>
        </section>
      </template>

      <!-- 关于 -->
      <template v-else-if="active === 'about'">
        <section class="s-section">
          <h2>关于</h2>
          <p class="s-desc">pagent 与内嵌运行时的基本信息。</p>
          <div class="s-card">
            <div class="s-row">
              <div class="s-info"><div class="s-title">pagent 版本</div><div class="s-sub">宿主程序版本。</div></div>
              <span class="s-value">{{ versionInfo?.version ?? "—" }}</span>
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">pi 运行时</div><div class="s-sub">内嵌的 agent 内核版本。</div></div>
              <span class="s-value">{{ versionInfo?.pi ?? "—" }}</span>
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">项目主页</div><div class="s-sub">问题反馈与文档。</div></div>
              <a class="s-value link" href="https://github.com/ericbyz/pagent" target="_blank" rel="noopener">ericbyz/pagent</a>
            </div>
          </div>
        </section>
      </template>

      </fieldset>
      <div class="save-row" v-if="canSave">
        <p v-if="savedFlash || error" class="notice" :data-error="!!error" :role="error ? 'alert' : 'status'">{{ error || savedFlash }}</p>
        <button class="primary" :disabled="saving || !sectionReady" @click="save">
          {{ saving ? "保存中…" : active === 'models' ? "保存对话模型" : "保存设置" }}
        </button>
      </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.model-header h2 { margin:0 0 .8rem; font-size:1.32rem; }
.model-tabs, .source-switch, .current-model { display:flex; align-items:center; gap:.4rem; flex-wrap:wrap; }
.model-tabs { border-bottom:1px solid var(--border); margin-bottom:1rem; }
.model-tabs button, .source-switch button { font-size:.93rem; color:var(--text-dim); padding:.6rem .8rem; }
.model-tabs button { border-bottom:2px solid transparent; border-radius:0; }
.model-tabs button[aria-pressed=true] { border-color:var(--accent); color:var(--accent); font-weight:650; }
.current-model { margin:.85rem 0; gap:.6rem; overflow-wrap:anywhere; }
.current-model > span:first-child { color:var(--text-dim); font-size:.9rem; }
.source-switch { width:fit-content; border:1px solid var(--border); border-radius:.65rem; padding:.2rem; }
.source-switch button { border-radius:.45rem; padding:.35rem .65rem; }
.source-switch button[aria-pressed=true] { background:var(--accent-soft); color:var(--accent); font-weight:600; }
@media(max-width:680px){
 .settings-page .set-nav { border-right:0; border-bottom:1px solid var(--border); flex-direction:row; padding:.5rem; gap:.25rem; overflow-x:auto; }
 .settings-page .nav-group { display:flex; }
 .settings-page .nav-group-label,.settings-page .search-wrap { display:none; }
 .settings-page.settings-page { grid-template-columns:minmax(0,1fr); grid-template-rows:auto minmax(0,1fr); }
 .model-tabs button { padding:.5rem .4rem; font-size:.85rem; }
}
.local-row .pbar { width: 100%; margin-block: .35rem; }
.local-row button, .local-row .status-tag { flex:none; }
.settings-page { flex: 1; display: grid; grid-template-columns: 13rem minmax(0, 1fr); min-height: 0; }
.set-nav { min-height: 0; overflow: auto; display: flex; flex-direction: column; gap: .85rem; border-right: 1px solid var(--border); background: var(--bg); padding: 1rem .75rem; }
.search-wrap { position: relative; }
.search-icon { position: absolute; left: .6rem; top: 50%; transform: translateY(-50%); color: var(--text-dim); pointer-events: none; }
.search-wrap .identity-chip {
  min-width: 120px;
  text-align: center;
  font-weight: 600;
}
.field { width: 100%; padding-left: 2rem; }
.nav-group { display: grid; gap: .12rem; }
.nav-group-label { font-size: .75rem; font-weight: 600; color: var(--text-dim); padding: .3rem .55rem; }
.nav-item { display: flex; align-items: center; gap: .5rem; width: 100%; padding: .5rem .55rem; min-height: 2.4rem; border-radius: .45rem; text-align: left; white-space: nowrap; }
.nav-item:hover { background: var(--bg-hover); }
.nav-item[aria-current] { background: var(--accent-soft); color: var(--accent); font-weight: 650; }
.nav-ext { margin-left: auto; color: var(--text-dim); }
.set-fields { margin: 0; border: 0; min-inline-size: 0; padding: 0; }
.set-content > .notice { margin-bottom: .75rem; }
.s-section + .s-section { margin-top: 1.4rem; }
.s-section h2 { margin: 0; font-size: 1.32rem; line-height: 1.3; }
.s-desc { margin: .4rem 0 1rem; color: var(--text-dim); max-width: 60ch; }
.s-card { background: var(--bg); border: 1px solid var(--border); border-radius: var(--radius); margin-bottom: .75rem; }
.s-card[data-active="true"] { border-color: var(--accent); }
.s-row { display: flex; align-items: center; justify-content: space-between; gap: .65rem 1rem; padding: .8rem 1rem; }
.s-row + .s-row, .preset-grid + .s-row { border-top: 1px solid var(--border); }
.s-info { min-width: 0; }
.s-title { font-weight: 650; }
.s-sub { color: var(--text-dim); font-size: .84rem; overflow-wrap: anywhere; }
.s-row > .field { width: min(17rem, 48%); flex: none; }
.s-input-unit { display: flex; align-items: center; gap: .5rem; }
.field.num { width: 5.5rem; }
.unit, .s-value { font-size: .86rem; color: var(--text-dim); overflow-wrap: anywhere; }
.s-value.link { color: var(--accent); }
.save-row, .s-actions { display: flex; flex-wrap: wrap; align-items: center; justify-content: flex-end; gap: .55rem; }
.save-row { position: sticky; bottom: 0; padding-block: .7rem; background: var(--canvas); border-top: 1px solid var(--border); }
.save-row > .notice { flex: 1 1 15rem; }
.s-actions { padding: .75rem 1rem; border-top: 1px solid var(--border); }
.s-actions > span { flex: 1 1 12rem; overflow-wrap: anywhere; }
.err { color: var(--danger); }
.flash { color: var(--accent); }
.prov-line { display: flex; flex-wrap: wrap; align-items: center; gap: .55rem; padding: .7rem 1rem; }
.prov-line + .prov-line { border-top: 1px solid var(--border); }
.prov-logo, .preset-logo { display: grid; place-items: center; flex: none; width: 2.1rem; height: 2.1rem; border-radius: .5rem; color: #fff; font-weight: 700; font-size: .72rem; }
.prov-name { flex: 1 1 8rem; display: flex; align-items: center; flex-wrap: wrap; gap: .35rem; min-width: 0; font-weight: 650; overflow-wrap: anywhere; }
.prov-model { flex-basis: 100%; color: var(--text-dim); font: .8rem/1.45 var(--mono); }
.prov-ops { display: flex; flex-wrap: wrap; gap: .1rem; margin-left: auto; }
.empty-line { margin: 0; padding: 1rem; color: var(--text-dim); }
.edit-card { background: var(--bg); }
.preset-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 9.5rem), 1fr)); gap: .5rem; padding: .75rem 1rem; }
.preset-item, .preset-card { border: 1px solid var(--border); border-radius: .55rem; padding: .55rem; text-align: left; background: var(--canvas); font-size: .85rem; min-width: 0; overflow-wrap: anywhere; }
.preset-item { display: flex; align-items: center; gap: .5rem; }
.preset-card { display: grid; grid-template-columns: auto minmax(0, 1fr); gap: .2rem .55rem; align-items: center; }
.preset-card .preset-logo { grid-row: span 2; }
.preset-name { font-weight: 650; }
.preset-model { color: var(--text-dim); font-size: .75rem; }
.preset-item:hover, .preset-card:hover { border-color: var(--accent); background: var(--accent-soft); }
</style>
