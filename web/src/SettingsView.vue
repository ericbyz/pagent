<script setup lang="ts">
import { onMounted, ref } from "vue";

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

const props = defineProps<{ providers: Provider[]; notConfigured: boolean }>();
const emit = defineEmits<{ changed: [] }>();

const list = ref<Provider[]>([]);
const activeIdx = ref(0);
const error = ref("");
const saving = ref(false);
const savedFlash = ref("");

const theme = ref("system");
const fontSize = ref(15);

const tos = ref({ enabled: false, base_url: "", username: "", password: "", password_set: false });

const versionInfo = ref<{ version: string; pi: string } | null>(null);

function applyTheme() {
  const root = document.documentElement;
  root.dataset.theme = theme.value;
  root.style.fontSize = fontSize.value + "px";
}

function onThemeChange() {
  applyTheme();
  persistUiPrefs();
}

function onFontSizeChange() {
  const n = Number(fontSize.value);
  if (Number.isFinite(n) && n >= 12 && n <= 20) {
    applyTheme();
    persistUiPrefs();
  }
}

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

async function loadVersion() {
  try {
    const resp = await fetch("/api/version");
    if (resp.ok) versionInfo.value = await resp.json();
  } catch {
    /* ignore */
  }
}

async function saveModels() {
  saving.value = true;
  error.value = "";
  savedFlash.value = "";
  try {
    const clean = list.value.map((p) => {
      const out: Record<string, unknown> = {
        name: p.name, base_url: p.base_url, api: p.api, model: p.model,
        context: p.context || 0,
      };
      if (p.api_key) out.api_key = p.api_key;
      return out;
    });
    const resp = await fetch("/api/models", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ providers: clean, active: activeIdx.value }),
    });
    if (!resp.ok) {
      const j = await resp.json().catch(() => ({}));
      error.value = j.error ?? `HTTP ${resp.status}`;
      return;
    }
    savedFlash.value = "chat model saved";
    emit("changed");
  } finally {
    saving.value = false;
  }
}

async function saveTOS() {
  saving.value = true;
  error.value = "";
  savedFlash.value = "";
  try {
    const resp = await fetch("/api/tos/config", {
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
    savedFlash.value = "TOS settings saved";
  } finally {
    saving.value = false;
  }
}

function addProvider() {
  list.value.push({
    name: "", base_url: "", api: "openai-completions", model: "",
    context: 0, key_set: false, api_key: "",
  });
  activeIdx.value = list.value.length - 1;
}

function removeProvider(i: number) {
  list.value.splice(i, 1);
  if (activeIdx.value >= list.value.length) activeIdx.value = 0;
}

onMounted(async () => {
  loadUiPrefs();
  list.value = props.providers.map((p) => ({ ...p, api_key: "" }));
  if (list.value.length === 0) {
    list.value = [{ name: "", base_url: "", api: "openai-completions", model: "", context: 0, key_set: false, api_key: "" }];
  }
  await loadTOS();
  await loadVersion();
});
</script>

<template>
  <div class="settings-page">
    <!-- interface -->
    <section class="s-section">
      <h2>界面设置</h2>
      <p class="s-desc">设置应用主题和界面文字大小。</p>
      <div class="s-card">
        <div class="s-row">
          <div class="s-info">
            <div class="s-title">界面主题</div>
            <div class="s-sub">选择浅色、深色或跟随系统主题。</div>
          </div>
          <select class="s-select" v-model="theme" @change="onThemeChange">
            <option value="system">🌐 跟随系统</option>
            <option value="light">☀️ 浅色</option>
            <option value="dark">🌙 深色</option>
          </select>
        </div>
        <div class="s-row">
          <div class="s-info">
            <div class="s-title">界面字号</div>
            <div class="s-sub">调整应用界面的文字大小，图标和布局尺寸不受影响。</div>
          </div>
          <div class="s-input-unit">
            <input class="s-input num" v-model.number="fontSize" type="number" min="12" max="20" @change="onFontSizeChange" />
            <span class="unit">px</span>
          </div>
        </div>
      </div>
    </section>

    <!-- chat models -->
    <section class="s-section">
      <h2>聊天模型</h2>
      <p class="s-desc">
        配置任意 OpenAI 兼容端点(DeepSeek、Qwen、GLM、Kimi、Ollama、vLLM、new-api…)。
        API 密钥保存在 NAS 本地,不会回传浏览器;密钥留空表示沿用已存值。
        {{ notConfigured ? "当前尚未配置可用模型。" : "" }}
      </p>
      <div class="s-card" v-for="(p, i) in list" :key="i" :data-active="i === activeIdx">
        <div class="s-row">
          <div class="s-info">
            <div class="s-title">
              <label class="radio"><input type="radio" :checked="i === activeIdx" @change="activeIdx = i" /> 默认模型</label>
            </div>
            <div class="s-sub">对话默认使用此端点。</div>
          </div>
          <button class="ghost danger-text" @click="removeProvider(i)">删除</button>
        </div>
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
          <div class="s-info"><div class="s-title">API 密钥</div><div class="s-sub">{{ p.key_set ? "已保存,留空沿用。" : "保存在 NAS 本地。" }}</div></div>
          <input class="s-input" v-model="p.api_key" type="password" :placeholder="p.key_set ? '(已存储)' : 'sk-…'" />
        </div>
        <div class="s-row">
          <div class="s-info"><div class="s-title">接口协议</div><div class="s-sub">端点使用的 API 类型。</div></div>
          <select class="s-select" v-model="p.api">
            <option value="openai-completions">openai-completions</option>
            <option value="openai-responses">openai-responses</option>
            <option value="anthropic-messages">anthropic-messages</option>
            <option value="google-generative-ai">google-generative-ai</option>
          </select>
        </div>
        <div class="s-row">
          <div class="s-info"><div class="s-title">上下文窗口</div><div class="s-sub">令牌数,留空用默认 128000。</div></div>
          <div class="s-input-unit">
            <input class="s-input num" v-model.number="p.context" type="number" min="1024" placeholder="128000" />
            <span class="unit">tok</span>
          </div>
        </div>
      </div>
      <button class="ghost add-btn" @click="addProvider">＋ 添加模型</button>
    </section>

    <!-- TOS -->
    <section class="s-section">
      <h2>TOS 系统访问</h2>
      <p class="s-desc">让 pagent 回答关于本机系统的问题(已装应用、存储卷)。实验特性,默认关闭,凭据只保存在 NAS 本地。</p>
      <div class="s-card">
        <div class="s-row">
          <div class="s-info">
            <div class="s-title">启用 TOS 工具</div>
            <div class="s-sub">开启后 agent 可查询已装应用与存储卷(只读)。</div>
          </div>
          <label class="toggle"><input type="checkbox" v-model="tos.enabled" /><span class="knob"></span></label>
        </div>
        <template v-if="tos.enabled">
          <div class="s-row">
            <div class="s-info"><div class="s-title">TOS 用户名</div><div class="s-sub">用于登录本机 TOS 接口。</div></div>
            <input class="s-input" v-model="tos.username" placeholder="admin" />
          </div>
          <div class="s-row">
            <div class="s-info"><div class="s-title">TOS 密码</div><div class="s-sub">{{ tos.password_set ? "已保存,留空沿用。" : "保存在 NAS 本地。" }}</div></div>
            <input class="s-input" v-model="tos.password" type="password" :placeholder="tos.password_set ? '(已存储)' : '…'" />
          </div>
          <div class="s-row">
            <div class="s-info"><div class="s-title">TOS 地址</div><div class="s-sub">通常保持默认本机地址。</div></div>
            <input class="s-input" v-model="tos.base_url" placeholder="http://127.0.0.1:8181" />
          </div>
        </template>
      </div>
    </section>

    <!-- about -->
    <section class="s-section">
      <h2>关于</h2>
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

    <div class="save-bar">
      <span v-if="savedFlash" class="saved">{{ savedFlash }}</span>
      <span v-if="error" class="err">{{ error }}</span>
      <button class="primary" :disabled="saving" @click="saveModels(); saveTOS()">
        {{ saving ? "保存中…" : "保存设置" }}
      </button>
    </div>
  </div>
</template>

<style scoped>
.settings-page {
  flex: 1; overflow-y: auto;
  width: 100%; max-width: 52rem; margin: 0 auto;
  padding: 1.5rem 1.5rem 5rem;
  display: flex; flex-direction: column; gap: 1.4rem;
}
.s-section h2 { margin: 0 0 .2rem; font-size: 1.05rem; }
.s-desc { margin: 0 0 .7rem; font-size: .84rem; color: var(--text-dim); }
.s-card {
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: .9rem;
  padding: 0 .2rem;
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
.s-input.num, .s-input-unit .s-input { width: 5.5rem; text-align: right; }
.s-input-unit { display: flex; align-items: center; gap: .35rem; }
.unit { font-size: .8rem; color: var(--text-dim); }
.s-value { font-size: .92rem; color: var(--text-dim); }
.radio { display: flex; align-items: center; gap: .35rem; font-size: .85rem; }
.add-btn { border: 1px dashed var(--border); border-radius: .7rem; padding: .55rem; width: 100%; }
.danger-text { color: var(--danger); }
.toggle { position: relative; display: inline-block; width: 2.6rem; height: 1.45rem; flex-shrink: 0; }
.toggle input { opacity: 0; width: 0; height: 0; }
.toggle .knob {
  position: absolute; inset: 0;
  background: var(--border); border-radius: 999px;
  transition: background .18s;
}
.toggle .knob::after {
  content: ""; position: absolute;
  width: 1.15rem; height: 1.15rem; border-radius: 50%;
  background: #fff; top: .15rem; left: .15rem;
  transition: transform .18s;
  box-shadow: 0 1px 3px rgba(0,0,0,.3);
}
.toggle input:checked + .knob { background: var(--accent); }
.toggle input:checked + .knob::after { transform: translateX(1.15rem); }
.save-bar {
  position: fixed; bottom: 1.2rem; right: 1.6rem;
  display: flex; align-items: center; gap: .8rem;
  background: var(--bg); border: 1px solid var(--border);
  border-radius: .9rem; padding: .55rem .9rem;
  box-shadow: 0 4px 16px rgba(0,0,0,.12);
}
.saved { color: var(--accent); font-size: .85rem; }
.err { color: var(--danger); font-size: .85rem; max-width: 26rem; white-space: pre-wrap; }
.link { color: var(--accent); }
@media (max-width: 48rem) {
  .s-select, .s-input { width: 10rem; }
  .settings-page { padding: 1rem 1rem 5rem; }
}
</style>
