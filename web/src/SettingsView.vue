<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import PSelect from "./pSelect.vue";
import PToggle from "./pToggle.vue";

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

const emit = defineEmits<{ changed: []; gotoSkills: [] }>();

// ---- navigation ----
const search = ref("");
const active = ref("appearance");

const navGroups = computed(() => {
  const q = search.value.trim().toLowerCase();
  const groups = [
    {
      label: "基础设置",
      items: [
        { key: "general", label: "常规", icon: "⚙️" },
        { key: "appearance", label: "外观", icon: "🎨" },
        { key: "models", label: "模型设置", icon: "📦" },
        { key: "tos", label: "TOS 系统", icon: "🖥️" },
      ],
    },
    {
      label: "Agent 能力",
      items: [
        { key: "policy", label: "安全与策略", icon: "🛡️" },
        { key: "search", label: "语义搜索", icon: "🔎" },
        { key: "skills-link", label: "技能", icon: "🧩", link: true },
      ],
    },
    {
      label: "其他",
      items: [{ key: "about", label: "关于", icon: "ℹ️" }],
    },
  ];
  if (!q) return groups;
  return groups
    .map((g) => ({ ...g, items: g.items.filter((i) => i.label.toLowerCase().includes(q)) }))
    .filter((g) => g.items.length > 0);
});

function navTo(item: { key: string; link?: boolean }) {
  if (item.link) {
    emit("gotoSkills");
    return;
  }
  active.value = item.key;
}

// ---- appearance ----
const theme = ref("system");
const fontSize = ref(15);
function applyTheme() {
  const root = document.documentElement;
  root.dataset.theme = theme.value;
  root.style.fontSize = fontSize.value + "px";
}
const uiLocale = ref("auto");
async function applyLocale() {
  const { setLocale } = await import("./i18n");
  await setLocale(uiLocale.value);
}
async function loadLocale() {
  const { i18n } = await import("./i18n");
  const { initI18n } = await import("./i18n");
  await initI18n();
  uiLocale.value = i18n.pref;
}
void loadLocale;
function persistUiPrefs() {
  localStorage.setItem("pagent-ui", JSON.stringify({ theme: theme.value, fontSize: fontSize.value }));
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
const expandedIdx = ref(-1);
const showPresets = ref(false);
const emptyProvider = (): Provider => ({
  name: "", base_url: "", api: "openai-completions", model: "",
  context: 0, key_set: false, api_key: "",
});

// mainstream one-click presets: color mark, display label, prefilled endpoint
const PRESETS = [
  { key: "deepseek",  label: "DeepSeek",       mark: "DS",  color: "#4D6BFE", base_url: "https://api.deepseek.com/v1",       api: "openai-completions",  model: "deepseek-chat" },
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
  activeIdx.value = idx;
  expandedIdx.value = idx;
  showPresets.value = false;
}

function toggleEdit(i: number) {
  expandedIdx.value = expandedIdx.value === i ? -1 : i;
}

async function loadModels() {
  try {
    const resp = await fetch("/api/models");
    if (!resp.ok) return;
    const cfg = await resp.json();
    list.value = ((cfg.providers ?? []) as Provider[]).map((p) => ({ ...p, api_key: "" }));
    activeIdx.value = cfg.active ?? 0;
    if (list.value.length === 0) list.value = [emptyProvider()];
  } catch {
    /* host offline */
  }
}

function addProvider() {
  list.value.push(emptyProvider());
  activeIdx.value = list.value.length - 1;
}

function removeProvider(i: number) {
  list.value.splice(i, 1);
  if (activeIdx.value >= list.value.length) activeIdx.value = 0;
}

// ---- TOS ----
const tos = ref({ enabled: false, base_url: "http://127.0.0.1:8181", username: "", password: "", password_set: false });
async function loadTOS() {
  try {
    const resp = await fetch("/api/tos/config");
    if (resp.ok) {
      const t = await resp.json();
      tos.value = { ...t, password: "" };
    }
  } catch {
    /* ignore */
  }
}

// ---- policy ----
const policyForm = ref({ preset: "balanced", allow: "", deny: "" });
async function loadPolicy() {
  try {
    const resp = await fetch("/api/policy");
    if (!resp.ok) return;
    const p = await resp.json();
    policyForm.value.preset = p.preset ?? "balanced";
    policyForm.value.allow = (p.allow ?? []).join(", ");
    policyForm.value.deny = (p.deny ?? []).join(", ");
  } catch {
    /* ignore */
  }
}

// ---- about ----
const versionInfo = ref<{ version: string; pi: string } | null>(null);
async function loadVersion() {
  try {
    const resp = await fetch("/api/version");
    if (resp.ok) versionInfo.value = await resp.json();
  } catch {
    /* ignore */
  }
}

// ---- save ----
const error = ref("");
const savedFlash = ref("");
const saving = ref(false);

async function save() {
  saving.value = true;
  error.value = "";
  savedFlash.value = "";
  try {
    persistUiPrefs();
    applyTheme();

    const clean = list.value.map((p) => {
      const out: Record<string, unknown> = {
        name: p.name, base_url: p.base_url, api: p.api, model: p.model,
        context: p.context || 0,
      };
      if (p.api_key) out.api_key = p.api_key;
      return out;
    });
    let resp = await fetch("/api/models", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ providers: clean, active: activeIdx.value }),
    });
    if (!resp.ok) {
      const j = await resp.json().catch(() => ({}));
      error.value = j.error ?? `HTTP ${resp.status}`;
      return;
    }

    resp = await fetch("/api/policy", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        preset: policyForm.value.preset,
        allow: policyForm.value.allow.split(",").map((s) => s.trim()).filter(Boolean),
        deny: policyForm.value.deny.split(",").map((s) => s.trim()).filter(Boolean),
      }),
    });
    if (!resp.ok) {
      const j = await resp.json().catch(() => ({}));
      error.value = j.error ?? `HTTP ${resp.status}`;
      return;
    }

    resp = await fetch("/api/tos/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        enabled: tos.value.enabled,
        base_url: tos.value.base_url,
        username: tos.value.username,
        password: tos.value.password,
      }),
    });
    if (!resp.ok) {
      const j = await resp.json().catch(() => ({}));
      error.value = j.error ?? `HTTP ${resp.status}`;
      return;
    }

    savedFlash.value = "已保存";
    emit("changed");
    await loadModels(); // re-sync key fields
  } finally {
    saving.value = false;
  }
}

// ---- semantic search (embedding model + index status) ----
interface EmbedCfg { base_url: string; api_key: string; model: string }
interface SearchStatus { files: number; chunks: number; running: boolean; last_error: string }

const EMBED_PRESETS: { name: string; logo: string; color: string; base_url: string; model: string }[] = [
  { name: "SiliconFlow", logo: "S", color: "#7c3aed", base_url: "https://api.siliconflow.cn/v1", model: "BAAI/bge-m3" },
  { name: "智谱 GLM", logo: "Z", color: "#3859ff", base_url: "https://open.bigmodel.cn/api/paas/v4", model: "embedding-3" },
  { name: "Ollama 本地", logo: "O", color: "#111827", base_url: "http://127.0.0.1:11434/v1", model: "nomic-embed-text" },
];

const embed = ref<EmbedCfg>({ base_url: "", api_key: "", model: "" });
const embedKeySet = ref(false);
const embedSaving = ref(false);
const embedFlash = ref("");
const embedError = ref("");
const searchStatus = ref<SearchStatus | null>(null);
const reindexing = ref(false);

async function loadEmbed() {
  try {
    const resp = await fetch("/api/embed");
    if (!resp.ok) return;
    const cfg = await resp.json();
    embed.value = { base_url: cfg.base_url ?? "", api_key: "", model: cfg.model ?? "" };
    embedKeySet.value = Boolean(cfg.key_set);
  } catch { /* offline */ }
  void refreshSearchStatus();
}

async function saveEmbed() {
  embedSaving.value = true;
  embedError.value = "";
  embedFlash.value = "";
  try {
    const resp = await fetch("/api/embed", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(embed.value),
    });
    if (!resp.ok) {
      const j = await resp.json().catch(() => ({}));
      embedError.value = j.error ?? ("HTTP " + resp.status);
      return;
    }
    embedFlash.value = "已保存，正在后台重建索引";
    await loadEmbed();
  } finally {
    embedSaving.value = false;
    window.setTimeout(() => { embedFlash.value = ""; }, 4000);
  }
}

function applyEmbedPreset(pr: { base_url: string; model: string }) {
  embed.value.base_url = pr.base_url;
  embed.value.model = pr.model;
}

async function refreshSearchStatus() {
  try {
    const resp = await fetch("/api/search/status");
    if (resp.ok) searchStatus.value = await resp.json();
  } catch { /* offline */ }
}

async function reindex() {
  reindexing.value = true;
  try {
    await fetch("/api/search/reindex", { method: "POST" });
    window.setTimeout(refreshSearchStatus, 1500);
  } finally {
    window.setTimeout(() => { reindexing.value = false; }, 800);
  }
}

onMounted(async () => {
  loadUiPrefs();
  await Promise.all([loadModels(), loadTOS(), loadPolicy(), loadVersion(), loadEmbed()]);
});
</script>

<template>
  <div class="settings-page">
    <aside class="set-nav">
      <div class="search-wrap">
        <span class="search-icon">🔍</span>
        <input v-model="search" class="search" placeholder="搜索设置" />
      </div>
      <div v-for="g in navGroups" :key="g.label" class="nav-group">
        <div class="nav-group-label">{{ g.label }}</div>
        <button
          v-for="item in g.items" :key="item.key"
          class="nav-item" :data-active="active === item.key"
          @click="navTo(item)"
        >
          <span class="nav-icon">{{ item.icon }}</span>
          {{ item.label }}
          <span v-if="item.link" class="nav-ext">↗</span>
        </button>
      </div>
    </aside>

    <div class="set-panel">
      <span v-if="savedFlash" class="saved">{{ savedFlash }}</span>
      <span v-if="error" class="err">{{ error }}</span>

      <!-- 常规 -->
      <template v-if="active === 'general'">
        <section class="s-section">
          <h2>常规</h2>
          <p class="s-desc">关于 pagent 与内嵌运行时的基本信息。</p>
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
              <a class="s-value link" href="https://github.com/ericbyz/pagent" target="_blank">ericbyz/pagent</a>
            </div>
          </div>
        </section>
      </template>

      <!-- 外观 -->
      <template v-else-if="active === 'appearance'">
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
                :options="[
                  { value: 'system', label: '🌐 跟随系统' },
                  { value: 'light', label: '☀️ 浅色' },
                  { value: 'dark', label: '🌙 深色' },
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
                :model-value="uiLocale"
                :options="[
                  { value: 'auto', label: '🌐 跟随系统 / Auto' },
                  { value: 'zh-CN', label: '简体中文' },
                  { value: 'en', label: 'English' },
                ]"
                @update:model-value="uiLocale = $event; applyLocale()"
              />
            </div>
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">界面字号</div>
                <div class="s-sub">调整应用界面的文字大小，图标和布局尺寸不受影响。</div>
              </div>
              <div class="s-input-unit">
                <input class="s-input num" v-model.number="fontSize" type="number" min="12" max="20" @change="applyTheme(); persistUiPrefs()" />
                <span class="unit">px</span>
              </div>
            </div>
          </div>
        </section>
      </template>

      <!-- 模型设置 -->
      <template v-else-if="active === 'models'">
        <section class="s-section">
          <h2>模型设置</h2>
          <p class="s-desc">
            支持任意 OpenAI 兼容端点。密钥保存在 NAS 本地；留空表示沿用已存值。
            勾选"默认"的端点用于新对话。
          </p>

          <div class="s-card">
            <div v-for="(p, i) in list" :key="i" class="prov-line" :data-active="i === activeIdx">
              <span class="prov-logo" :style="{ background: markColor(p) }">{{ markText(p) }}</span>
              <span class="prov-name">
                {{ p.name || p.model || "(未命名)" }}
                <span v-if="i === activeIdx" class="def-badge">默认</span>
                <span v-if="!p.key_set" class="nokey">未设密钥</span>
              </span>
              <span class="prov-model">{{ p.model }}</span>
              <span class="prov-ops">
                <button class="ghost" @click="toggleEdit(i); activeIdx = i">
                  {{ expandedIdx === i ? "收起" : "编辑" }}
                </button>
                <button class="ghost danger-text" @click="removeProvider(i)">删除</button>
              </span>
            </div>
            <p v-if="list.length === 0" class="empty-line">尚未添加模型。</p>
          </div>

          <!-- expanded editor -->
          <div v-for="(p, i) in list" :key="'e' + i">
            <div v-if="expandedIdx === i" class="s-card edit-card" :data-active="i === activeIdx">
              <div class="s-row">
                <div class="s-info"><div class="s-title">显示名称</div><div class="s-sub">界面上展示的名字。</div></div>
                <input class="s-input" v-model="p.name" placeholder="DeepSeek" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">模型 ID</div><div class="s-sub">发送给 API 的模型标识。</div></div>
                <input class="s-input" v-model="p.model" placeholder="deepseek-chat" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">Base URL</div><div class="s-sub">OpenAI 兼容端点地址。</div></div>
                <input class="s-input" v-model="p.base_url" placeholder="https://api.deepseek.com/v1" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">API 密钥</div><div class="s-sub">{{ p.key_set ? "已保存，留空沿用。" : "保存在 NAS 本地。" }}</div></div>
                <input class="s-input" v-model="p.api_key" type="password" :placeholder="p.key_set ? '(已存储)' : 'sk-…'" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">接口协议</div><div class="s-sub">端点使用的 API 类型。</div></div>
                <p-select
                  :model-value="p.api"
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
                  <input class="s-input num" v-model.number="p.context" type="number" min="1024" placeholder="128000" />
                  <span class="unit">tok</span>
                </div>
              </div>
            </div>
          </div>

          <!-- one-click presets -->
          <div class="s-card add-card">
            <div class="s-row" style="border-top:none">
              <div class="s-info">
                <div class="s-title">添加模型</div>
                <div class="s-sub">选择服务商一键填入地址与模型，只需补充 API 密钥。</div>
              </div>
              <button class="ghost" @click="showPresets = !showPresets">{{ showPresets ? "收起" : "＋ 添加" }}</button>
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
          <h2>TOS 系统访问</h2>
          <p class="s-desc">让 pagent 回答关于本机系统的问题（已装应用、存储卷）。实验特性，默认关闭，凭据只保存在 NAS 本地。</p>
          <div class="s-card">
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">启用 TOS 工具</div>
                <div class="s-sub">开启后 agent 可查询已装应用与存储卷（只读）。</div>
              </div>
              <p-toggle v-model="tos.enabled" />
            </div>
            <template v-if="tos.enabled">
              <div class="s-row">
                <div class="s-info"><div class="s-title">TOS 用户名</div><div class="s-sub">用于登录本机 TOS 接口。</div></div>
                <input class="s-input" v-model="tos.username" placeholder="admin" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">TOS 密码</div><div class="s-sub">{{ tos.password_set ? "已保存，留空沿用。" : "保存在 NAS 本地。" }}</div></div>
                <input class="s-input" v-model="tos.password" type="password" :placeholder="tos.password_set ? '(已存储)' : '…'" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">TOS 地址</div><div class="s-sub">通常保持默认本机地址。</div></div>
                <input class="s-input" v-model="tos.base_url" placeholder="http://127.0.0.1:8181" />
              </div>
            </template>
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
                <div class="s-sub">自动：工具直接执行，不打断对话（推荐）；确认：写入和未知工具先询问；只读：仅允许读取。</div>
              </div>
              <p-select
                :model-value="policyForm.preset"
                :options="[
                  { value: 'full', label: '⚡ 自动（推荐）' },
                  { value: 'balanced', label: '🤔 确认模式' },
                  { value: 'read-only', label: '🔒 只读' },
                ]"
                @update:model-value="policyForm.preset = $event"
              />
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">允许清单</div><div class="s-sub">逗号分隔的工具名，始终放行。</div></div>
              <input class="s-input" v-model="policyForm.allow" placeholder="pagent_host_info" />
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">拒绝清单</div><div class="s-sub">逗号分隔的工具名，始终拒绝（优先级最高）。</div></div>
              <input class="s-input" v-model="policyForm.deny" placeholder="bash" />
            </div>
          </div>
        </section>
      </template>

      <!-- 语义搜索 -->
      <template v-else-if="active === 'search'">
        <section class="s-section">
          <h2>嵌入模型</h2>
          <p class="s-desc">
            语义搜索用一个 embedding 模型把文件内容变成向量后建索引，支持"按含义找文件"。
            与聊天模型相互独立；推荐 SiliconFlow / 智谱 或本地 Ollama。
          </p>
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
              <input class="s-input" v-model="embed.base_url" placeholder="https://api.siliconflow.cn/v1" />
            </div>
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">API Key</div>
                <div class="s-sub">{{ embedKeySet ? "已保存密钥，留空沿用。" : "本地 Ollama 可留空。" }}</div>
              </div>
              <input class="s-input" v-model="embed.api_key" type="password" placeholder="留空沿用已存值" />
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">模型</div><div class="s-sub">如 BAAI/bge-m3、embedding-3、nomic-embed-text。</div></div>
              <input class="s-input" v-model="embed.model" placeholder="BAAI/bge-m3" />
            </div>
            <div class="s-actions">
              <span v-if="embedFlash" class="flash">{{ embedFlash }}</span>
              <span v-if="embedError" class="err">{{ embedError }}</span>
              <button class="primary" :disabled="embedSaving" @click="saveEmbed">
                {{ embedSaving ? "保存中…" : "保存并重建索引" }}
              </button>
            </div>
          </div>
        </section>

        <section class="s-section">
          <h2>索引状态</h2>
          <p class="s-desc">后台每小时自动增量更新；也可手动重建。</p>
          <div class="s-card">
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">已索引</div>
                <div class="s-sub">
                  {{ searchStatus ? (searchStatus.chunks + " 个文本块 / " + searchStatus.files + " 个文件") : "—" }}
                </div>
              </div>
              <span class="s-badge" :data-on="searchStatus?.running">{{ searchStatus?.running ? "索引中…" : "空闲" }}</span>
            </div>
            <div class="s-row" v-if="searchStatus?.last_error">
              <div class="s-info"><div class="s-title">上次错误</div><div class="s-sub">{{ searchStatus.last_error }}</div></div>
            </div>
            <div class="s-actions">
              <button class="ghost" :disabled="reindexing || !searchStatus?.running && !searchStatus" @click="reindex">
                {{ reindexing ? "已触发…" : "手动重建索引" }}
              </button>
            </div>
          </div>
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
              <a class="s-value link" href="https://github.com/ericbyz/pagent" target="_blank">ericbyz/pagent</a>
            </div>
          </div>
        </section>
      </template>

      <div class="save-row" v-if="active !== 'general' && active !== 'about'">
        <button class="primary" :disabled="saving" @click="save">
          {{ saving ? "保存中…" : "保存设置" }}
        </button>
      </div>
    </div>
  </div>
</template>

<style scoped>
.settings-page { flex: 1; display: flex; min-height: 0; }
.set-nav {
  width: 13rem; flex-shrink: 0;
  border-right: 1px solid var(--border);
  padding: 1rem .6rem;
  display: flex; flex-direction: column; gap: .8rem;
  overflow-y: auto;
}
.search-wrap { position: relative; }
.search-icon { position: absolute; left: .5rem; top: 50%; transform: translateY(-50%); font-size: .75rem; opacity: .6; }
.search {
  width: 100%; border: 1px solid var(--border); border-radius: .6rem;
  background: var(--bg-side); color: inherit; font: inherit;
  padding: .4rem .6rem .4rem 1.6rem; font-size: .85rem;
}
.search:focus { outline: none; border-color: var(--accent); }
.nav-group { display: flex; flex-direction: column; gap: .05rem; }
.nav-group-label { font-size: .72rem; color: var(--text-dim); padding: .3rem .5rem; }
.nav-item {
  display: flex; align-items: center; gap: .5rem;
  text-align: left; padding: .45rem .6rem;
  border-radius: .5rem; font-size: .9rem;
}
.nav-item:hover { background: var(--bg-hover); }
.nav-item[data-active="true"] { background: var(--bg-hover); font-weight: 600; }
.nav-icon { width: 1.2rem; text-align: center; }
.nav-ext { margin-left: auto; color: var(--text-dim); font-size: .75rem; }
.set-panel {
  flex: 1; overflow-y: auto;
  padding: 1.4rem 2rem 3rem;
  display: flex; flex-direction: column; gap: 1.4rem;
  min-width: 0;
}
.s-section h2 { margin: 0 0 .2rem; font-size: 1.05rem; }
.s-desc { margin: 0 0 .7rem; font-size: .84rem; color: var(--text-dim); }
.s-card {
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: .9rem;
  padding: 0 .2rem;
  margin-bottom: .7rem;
}
.s-card[data-active="true"] { border-color: var(--accent); }
.s-row {
  display: flex; align-items: center; justify-content: space-between;
  gap: 1rem; padding: .75rem .9rem;
}
.s-row + .s-row { border-top: 1px solid var(--border); }
.s-info { min-width: 0; }
.s-title { font-weight: 600; font-size: .92rem; }
.s-sub { font-size: .78rem; color: var(--text-dim); margin-top: .1rem; }
.s-select, .s-input {
  border: 1px solid var(--border); border-radius: .5rem;
  background: var(--bg-side); color: inherit; font: inherit;
  padding: .4rem .6rem; width: 15rem; max-width: 45vw;
}
.s-input.num { width: 5.5rem; text-align: right; }
.s-input-unit { display: flex; align-items: center; gap: .35rem; }
.unit { font-size: .8rem; color: var(--text-dim); }
.s-value { font-size: .92rem; color: var(--text-dim); }
.radio { display: flex; align-items: center; gap: .35rem; font-size: .85rem; }
.add-btn { border: 1px dashed var(--border); border-radius: .7rem; padding: .55rem; width: 100%; }
.danger-text { color: var(--danger); }
.save-row {
  position: sticky; bottom: 0;
  display: flex; justify-content: flex-end; align-items: center; gap: .8rem;
  padding: .7rem .2rem;
  background: linear-gradient(to top, var(--bg) 75%, transparent);
}
.saved { color: var(--accent); font-size: .85rem; }
.primary { background: var(--accent); color: #fff; border-radius: .5rem; padding: .45rem 1.2rem; }
.primary:disabled { opacity: .5; }
.saved { color: var(--accent); font-size: .85rem; }
.err { color: var(--danger); font-size: .85rem; }
@media (max-width: 48rem) {
  .set-nav { width: 9rem; }
  .s-select, .s-input { width: 9rem; }
}
    .prov-line {
      display: flex; align-items: center; gap: .7rem;
      padding: .6rem .9rem;
    }
    .prov-line + .prov-line { border-top: 1px solid var(--border); }
    .prov-line[data-active="true"] { background: color-mix(in srgb, var(--accent) 6%, transparent); }
    .prov-logo {
      flex-shrink: 0;
      width: 1.7rem; height: 1.7rem; border-radius: 50%;
      color: #fff; font-size: .62rem; font-weight: 700;
      display: grid; place-items: center;
    }
    .prov-name { font-weight: 600; font-size: .92rem; display: flex; align-items: center; gap: .45rem; min-width: 0; }
    .def-badge { font-size: .66rem; color: var(--accent); border: 1px solid var(--accent); border-radius: 999px; padding: 0 .45rem; font-weight: 400; }
    .s-badge { font-size: .75rem; color: var(--muted); border: 1px solid var(--border, #d0d0d0); border-radius: 999px; padding: .1rem .6rem; }
    .s-badge[data-on="true"] { color: var(--accent); border-color: var(--accent); }
    .nokey { font-size: .66rem; color: var(--warn); border: 1px solid var(--warn); border-radius: 999px; padding: 0 .45rem; font-weight: 400; }
    .prov-model { flex: 1; font-size: .8rem; color: var(--text-dim); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; text-align: right; }
    .prov-ops { display: flex; gap: .3rem; }
    .empty-line { padding: .8rem .9rem; font-size: .85rem; color: var(--text-dim); margin: 0; }
    .edit-card { margin: -.3rem .6rem .6rem; }
    .add-card .s-row { border-top: none; }
    .preset-grid {
      display: grid; grid-template-columns: repeat(auto-fill, minmax(9.5rem, 1fr));
      gap: .5rem; padding: .6rem .9rem .9rem;
    }
    .preset-item {
      display: flex; align-items: center; gap: .5rem;
      border: 1px solid var(--border); border-radius: .6rem;
      padding: .5rem .6rem; font-size: .86rem;
      background: var(--bg-side); color: inherit;
    }
    .preset-item:hover { border-color: var(--accent); }
    .preset-logo {
      flex-shrink: 0;
      width: 1.5rem; height: 1.5rem; border-radius: 50%;
      color: #fff; font-size: .6rem; font-weight: 700;
      display: grid; place-items: center;
    }
    .preset-label { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }

</style>
