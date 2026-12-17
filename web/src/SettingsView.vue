<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { jsonRequest, request } from "./api";
import { i18n, setLocale } from "./i18n";
import PSelect from "./pSelect.vue";
import SkillsView from "./SkillsView.vue";
import PToggle from "./pToggle.vue";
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
const active = ref(props.initialSection);
const canSave = computed(() => ["models", "tos", "policy"].includes(active.value));
const ready = ref({ models: false, tos: false, policy: false });

const groups = [
    {
      label: "基础设置",
      items: [
        { key: "appearance", label: "外观", icon: "sun" },
        { key: "models", label: "模型设置", icon: "model" },
        { key: "tos", label: "TOS 系统", icon: "display" },
      ],
    },
    {
      label: "Agent 能力",
      items: [
        { key: "policy", label: "安全与策略", icon: "shield" },
        { key: "search", label: "语义搜索", icon: "search" },
        { key: "skills", label: "技能", icon: "skills" },
      ],
    },
    {
      label: "其他",
      items: [{ key: "about", label: "关于", icon: "info" }],
    },
  ] as const;

const navGroups = computed(() => {
  const q = search.value.trim().toLowerCase();
  if (!q) return groups;
  return groups
    .map((g) => ({ ...g, items: g.items.filter((i) => i.label.toLowerCase().includes(q)) }))
    .filter((g) => g.items.length > 0);
});

function navTo(item: { key: string }) {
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
const expandedIdx = ref(-1);
const showPresets = ref(false);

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
  if (idx === 0) activeIdx.value = idx;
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

// ---- TOS ----
const suggestedTOS = `http://${location.hostname}:8181`;
const tos = ref({ enabled: false, base_url: suggestedTOS, username: "", password: "", password_set: false });
async function loadTOS() {
  try {
    const resp = await fetch("/api/tos/config");
    if (resp.ok) {
      const t = await resp.json();
      tos.value = { ...t, base_url: t.base_url || suggestedTOS, password: "" };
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
    const resp = await fetch("/api/policy");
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
      const providers = list.value.map(({ name, base_url, api, model, context, api_key }) => ({
        name, base_url, api, model, context: context || 0, api_key: api_key || undefined,
      }));
      await jsonRequest("/api/models", "PUT", { providers, active: activeIdx.value });
      await loadModels();
    } else if (section === "policy") {
      await jsonRequest("/api/policy", "PUT", {
        preset: policyForm.value.preset,
        allow: policyForm.value.allow.split(",").map((s) => s.trim()).filter(Boolean),
        deny: policyForm.value.deny.split(",").map((s) => s.trim()).filter(Boolean),
      });
    } else if (section === "tos") {
      await jsonRequest("/api/tos/config", "PUT", {
        enabled: tos.value.enabled,
        base_url: tos.value.base_url,
        username: tos.value.username,
        password: tos.value.password,
      });
      await loadTOS();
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
    await jsonRequest("/api/embed", "PUT", embed.value);
    embedFlash.value = "已保存，正在后台重建索引";
    await loadEmbed();
  } catch (e) {
    embedError.value = (e as Error).message;
  } finally {
    embedSaving.value = false;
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
  embedError.value = "";
  embedFlash.value = "";
  try {
    await request("/api/search/reindex", { method: "POST" });
    embedFlash.value = "已触发索引重建";
    await refreshSearchStatus();
  } catch (e) {
    embedError.value = (e as Error).message;
  } finally {
    reindexing.value = false;
  }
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

      <!-- 模型设置 -->
      <template v-else-if="active === 'models'">
        <section class="s-section">
          <h2>模型设置</h2>
          <p class="s-desc">
            配置聊天端点。新对话使用默认模型，API 密钥保存在 NAS 本地。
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
                <button v-if="i !== activeIdx" class="ghost" @click="activeIdx = i">设为默认</button>
                <button class="ghost" :aria-expanded="expandedIdx === i" @click="toggleEdit(i)">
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
                <input class="field" aria-label="显示名称" v-model="p.name" placeholder="DeepSeek" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">模型 ID</div><div class="s-sub">发送给 API 的模型标识。</div></div>
                <input class="field" aria-label="模型 ID" v-model="p.model" placeholder="deepseek-chat" />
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
          <h2>TOS 系统访问</h2>
          <p class="s-desc">让 pagent 回答关于本机系统的问题（已装应用、存储卷）。实验特性，默认关闭，凭据只保存在 NAS 本地。</p>
          <div class="s-card">
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">启用 TOS 工具</div>
                <div class="s-sub">开启后 agent 可查询已装应用与存储卷（只读）。</div>
              </div>
              <p-toggle v-model="tos.enabled" aria-label="启用 TOS 工具" />
            </div>
            <template v-if="tos.enabled">
              <div class="s-row">
                <div class="s-info"><div class="s-title">TOS 用户名</div><div class="s-sub">用于登录指定的 TOS 接口。</div></div>
                <input class="field" aria-label="TOS 用户名" v-model="tos.username" placeholder="admin" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">TOS 密码</div><div class="s-sub">{{ tos.password_set ? "已保存，留空沿用。更换地址需重新输入。" : "保存在 NAS 本地。" }}</div></div>
                <input class="field" aria-label="TOS 密码" v-model="tos.password" type="password" :placeholder="tos.password_set ? '(已存储)' : '…'" />
              </div>
              <div class="s-row">
                <div class="s-info"><div class="s-title">TOS 地址</div><div class="s-sub">填写 NAS 服务端能访问的 TOS 地址和端口。</div></div>
                <input class="field" aria-label="TOS 地址" v-model="tos.base_url" :placeholder="suggestedTOS" />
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
              <input class="field" aria-label="API 地址" v-model="embed.base_url" placeholder="https://api.siliconflow.cn/v1" />
            </div>
            <div class="s-row">
              <div class="s-info">
                <div class="s-title">API Key</div>
                <div class="s-sub">{{ embedKeySet ? "已保存密钥，留空沿用。" : "本地 Ollama 可留空。" }}</div>
              </div>
              <input class="field" aria-label="API Key" v-model="embed.api_key" type="password" placeholder="留空沿用已存值" />
            </div>
            <div class="s-row">
              <div class="s-info"><div class="s-title">模型</div><div class="s-sub">如 BAAI/bge-m3、embedding-3、nomic-embed-text。</div></div>
              <input class="field" aria-label="嵌入模型" v-model="embed.model" placeholder="BAAI/bge-m3" />
            </div>
            <div class="s-actions">
              <span v-if="embedFlash" class="flash" role="status">{{ embedFlash }}</span>
              <span v-if="embedError" class="err" role="alert">{{ embedError }}</span>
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
              <span class="status-tag" :data-on="searchStatus?.running">{{ !searchStatus ? "状态未知" : searchStatus.running ? "索引中…" : "空闲" }}</span>
            </div>
            <div class="s-row" v-if="searchStatus?.last_error">
              <div class="s-info"><div class="s-title">上次错误</div><div class="s-sub">{{ searchStatus.last_error }}</div></div>
            </div>
            <div class="s-actions">
              <button class="ghost outline" @click="refreshSearchStatus"><UiIcon name="refresh" />刷新状态</button>
              <button class="ghost outline" :disabled="reindexing || !searchStatus || searchStatus.running" @click="reindex">
                {{ reindexing ? "请求中…" : "手动重建索引" }}
              </button>
            </div>
          </div>
        </section>
      </template>

      <!-- 技能（内联管理，与其余设置一致，不再跳页） -->
      <template v-else-if="active === 'skills'">
        <div class="skills-inline">
          <SkillsView />
        </div>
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

      </fieldset>
      <div class="save-row" v-if="canSave">
        <p v-if="savedFlash || error" class="notice" :data-error="!!error" :role="error ? 'alert' : 'status'">{{ error || savedFlash }}</p>
        <button class="primary" :disabled="saving || !sectionReady" @click="save">
          {{ saving ? "保存中…" : "保存设置" }}
        </button>
      </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.settings-page { flex: 1; display: grid; grid-template-columns: 13rem minmax(0, 1fr); min-height: 0; }
.set-nav { min-height: 0; overflow: auto; display: flex; flex-direction: column; gap: .85rem; border-right: 1px solid var(--border); background: var(--bg); padding: 1rem .75rem; }
.search-wrap { position: relative; }
.search-icon { position: absolute; left: .6rem; top: 50%; transform: translateY(-50%); color: var(--text-dim); pointer-events: none; }
.search-wrap .field { width: 100%; padding-left: 2rem; }
.nav-group { display: grid; gap: .12rem; }
.nav-group-label { font-size: .75rem; font-weight: 600; color: var(--text-dim); padding: .3rem .55rem; }
.nav-item { display: flex; align-items: center; gap: .5rem; width: 100%; padding: .5rem .55rem; min-height: 2.4rem; border-radius: .45rem; text-align: left; white-space: nowrap; }
.nav-item:hover { background: var(--bg-hover); }
.nav-item[aria-current] { background: var(--accent-soft); color: var(--accent); font-weight: 650; }
.nav-ext { margin-left: auto; color: var(--text-dim); }
/* inline skills management: neutralize the nested page scroll/page frame so
   it flows inside the settings panel like every other section */
.skills-inline { min-width: 0; }
.skills-inline :deep(.page-scroll) { height: auto; overflow: visible; padding: 0; }
.skills-inline :deep(.page-content) { max-width: none; margin: 0; padding: 0; }
.set-content { max-width: 60rem; }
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
