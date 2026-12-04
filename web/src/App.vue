<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref } from "vue";

import { chat, clearChat, handleEvent, loadHistory, render, addUserMessage } from "./chat";
import { i18n, initI18n, setLocale, t } from "./i18n";
import SkillsView from "./SkillsView.vue";
import SettingsView from "./SettingsView.vue";
import FileBrowser from "./FileBrowser.vue";
import AutomationsView from "./AutomationsView.vue";
import PSelect from "./pSelect.vue";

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

type Tab = "chat" | "files" | "skills" | "automations" | "settings";
const tab = ref<Tab>("chat");
const input = ref("");
const providers = ref<Provider[]>([]);
const activeIdx = ref(0);
const settingsError = ref("");
const savingSettings = ref(false);
const listEl = ref<HTMLElement | null>(null);
const notConfigured = ref(false);
const sidebarOpen = ref(false);
const busySession = ref("");
const availableModels = ref<string[]>([]);
const currentModel = ref("");
const sessions = ref<{ id: string; path: string; title: string; current: boolean }[]>([]);
const workdir = ref("");
let es: EventSource | null = null;
const crumbLabel = computed(() => ({ chat: t("navChat"), skills: t("navSkills"), settings: t("navSettings"), files: t("navFiles"), automations: t("navAuto") }[tab.value] ?? t("navChat")));

// Restore persisted UI preferences on every page load. SettingsView edits
// them; without this the theme would revert until its page was visited.
function applyUiPrefs(theme: string, fontSize: number) {
  const root = document.documentElement;
  root.dataset.theme = theme;
  root.style.fontSize = fontSize + "px";
}
function restoreUiPrefs() {
  let theme = "system";
  let fontSize = 15;
  try {
    const saved = JSON.parse(localStorage.getItem("pagent-ui") ?? "");
    if (saved?.theme) theme = saved.theme;
    if (saved?.fontSize) fontSize = saved.fontSize;
  } catch {
    /* defaults */
  }
  applyUiPrefs(theme, fontSize);
}
restoreUiPrefs();

async function refreshConfigured() {
  try {
    const resp = await fetch("/api/models");
    const cfg = await resp.json();
    notConfigured.value = !cfg.configured;
    providers.value = (cfg.providers ?? []) as Provider[];
    activeIdx.value = cfg.active ?? 0;
  } catch {
    /* host offline; the chat banner covers it */
  }
}

async function loadWorkdir() {
  try {
    const resp = await fetch("/api/version");
    const v = await resp.json();
    if (v.workdir) workdir.value = v.workdir;
  } catch {
    /* ignore */
  }
}

async function refreshAvailableModels() {
  // primary source: the host's provider list (keys mirror pi models.json ids)
  await refreshConfigured();
  const fromConfig = providers.value
    .filter((p: Provider) => p.base_url && p.model)
    .map((p) => `pagent-${p.index ?? 0}/${p.model}`);
  // secondary: whatever the live session reports
  let fromPi: string[] = [];
  try {
    const resp = await fetch("/api/chat/models");
    if (resp.ok) {
      const data = await resp.json();
      const list: any[] = Array.isArray(data) ? data : (data.models ?? []);
      fromPi = list
        .map((m) => (typeof m === "string" ? m : `${m.provider ?? ""}/${m.id ?? m.model ?? m.name ?? ""}`))
        .filter((s) => s.length > 1);
    }
  } catch { /* ignore */ }
  const merged = [...new Set([...fromPi, ...fromConfig])];
  if (merged.length > 0) availableModels.value = merged;
  if (availableModels.value.length > 0 && !currentModel.value) {
    // reflect the configured default (Settings → active provider)
    const act = providers.value.find((x) => (x.index ?? 0) === activeIdx.value);
    const def = act ? `pagent-${act.index ?? 0}/${act.model}` : "";
    currentModel.value = merged.includes(def) ? def : merged[0];
  }
}

const policyMode = ref<"read-only" | "balanced" | "full">("full");
const POLICY_MODES: { mode: "read-only" | "balanced" | "full"; label: string }[] = [
  { mode: "full", label: "⚡ 自动" },
  { mode: "balanced", label: "🤔 确认" },
  { mode: "read-only", label: "🔒 只读" },
];
const MODE_HINT = computed<Record<string, string>>(() => ({
  "full": t("hintFull"),
  "balanced": t("hintBalanced"),
  "read-only": t("hintRO"),
}));
async function loadPolicy() {
  try {
    const resp = await fetch("/api/policy");
    if (!resp.ok) return;
    const p = await resp.json();
    if (p.preset) policyMode.value = p.preset;
  } catch { /* offline */ }
}
async function setPolicy(mode: "read-only" | "balanced" | "full") {
  if (policyMode.value === mode) return;
  const old = policyMode.value;
  policyMode.value = mode;
  const resp = await fetch("/api/policy", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ preset: mode }),
  });
  if (!resp.ok) policyMode.value = old;
}

async function switchModel() {
  if (!currentModel.value) return;
  await fetch("/api/chat/model", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ model: currentModel.value }),
  });
}

async function scrollBottom() {
  await nextTick();
  listEl.value?.scrollTo({ top: listEl.value.scrollHeight });
}

function connect() {
  es?.close();
  es = new EventSource("/api/chat/events");
  es.onopen = () => {
    chat.connected = true;
    refreshAvailableModels();
  };
  es.onerror = () => {
    chat.connected = false;
  };
  es.onmessage = (m) => {
    handleEvent(m.data);
    scrollBottom();
  };
}

async function send(preset?: unknown) {
  const text = (typeof preset === "string" ? preset : input.value).trim();
  if (!text || chat.streaming) return;
  input.value = "";
  addUserMessage(text);
  chat.streaming = true;
  scrollBottom();
  const resp = await fetch("/api/chat/prompt", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ message: text }),
  });
  if (!resp.ok) {
    const body = await resp.json().catch(() => ({ error: resp.statusText }));
    chat.providerError = body.error ?? resp.statusText;
    chat.streaming = false;
    if (String(body.error ?? "").includes("no chat model")) {
      await refreshConfigured();
    }
  }
}

async function abort() {
  // restore the composer immediately; pi finishes aborting in the
  // background (agent_settled still arrives and reconciles the view)
  chat.streaming = false;
  const ctrl = new AbortController();
  setTimeout(() => ctrl.abort(), 3000);
  try {
    await fetch("/api/chat/abort", { method: "POST", signal: ctrl.signal });
  } catch {
    /* the host may already be busy failing the turn; the next event settles */
  }
}

async function newChat() {
  await fetch("/api/chat/new", { method: "POST" });
  clearChat();
  await loadSessions();
  sidebarOpen.value = false;
}

async function loadSessions() {
  try {
    const resp = await fetch("/api/chat/sessions");
    if (resp.ok) sessions.value = await resp.json();
  } catch { /* ignore */ }
}

async function renameSession(s: { path: string; title: string }) {
  const name = window.prompt("Rename conversation", s.title);
  if (!name || !name.trim()) return;
  busySession.value = s.path;
  try {
    const resp = await fetch("/api/chat/session/rename", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path: s.path, name: name.trim() }),
    });
    if (!resp.ok) {
      const e = await resp.json().catch(() => ({ error: resp.statusText }));
      alert(e.error || "rename failed");
    }
  } finally {
    busySession.value = "";
    await loadSessions();
  }
}

async function deleteSession(path: string) {
  busySession.value = path;
  await fetch("/api/chat/sessions?path=" + encodeURIComponent(path), { method: "DELETE" });
  const stillThere = sessions.value.find((s) => s.path === path);
  if (stillThere?.current) await fetch("/api/chat/new", { method: "POST" });
  clearChat();
  await loadSessions();
  busySession.value = "";
}

async function switchSession(path: string) {
  busySession.value = path;
  const resp = await fetch("/api/chat/session/switch", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ path }),
  });
  if (resp.ok) {
    clearChat();
    await loadHistory();
    await loadSessions();
    sidebarOpen.value = false;
    scrollBottom();
  }
  busySession.value = "";
}

async function answerUI(id: string, value: unknown, cancelled = false) {
  chat.uiRequests = chat.uiRequests.filter((r) => r.id !== id);
  await fetch("/api/chat/ui-response", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ id, value, cancelled }),
  });
}

function toolLabel(status: string): string {
  return { running: t("toolRunning"), ok: t("toolDone"), error: t("toolFailed") }[status] ?? status;
}

onMounted(async () => {
  await initI18n();
  connect();
  await loadHistory();
  await loadPolicy();
  await refreshConfigured();
  await loadSessions();
  await loadWorkdir();
  scrollBottom();
});
onBeforeUnmount(() => es?.close());
</script>

<template>
  <div class="app">
    <aside class="sidebar" :data-open="sidebarOpen">
      <div class="side-head"><span class="logo">p<span class="logo-dot">a</span>gent</span></div>
      <button class="new-chat" @click="newChat">{{ t("newChat") }}</button>
      <nav class="side-nav">
        <button class="side-item" :data-active="tab === 'chat'" @click="tab = 'chat'; sidebarOpen = false">{{ t("navChat") }}</button>
        <button class="side-item" :data-active="tab === 'files'" @click="tab = 'files'; sidebarOpen = false">{{ t("navFiles") }}</button>
        <button class="side-item" :data-active="tab === 'skills'" @click="tab = 'skills'; sidebarOpen = false">{{ t("navSkills") }}</button>
        <button class="side-item" :data-active="tab === 'automations'" @click="tab = 'automations'; sidebarOpen = false">{{ t("navAuto") }}</button>
      </nav>
      <div class="side-sessions" v-if="sessions.length">
        <div class="side-label">{{ t("conversations") }}</div>
        <div v-for="s in sessions" :key="s.path" class="session-row">
          <button
            class="side-item session" :data-active="s.current" :disabled="busySession === s.path"
            @click="switchSession(s.path)" :title="s.title"
          >{{ s.title }}</button>
          <button class="session-del" :title="'Rename conversation'" :disabled="busySession === s.path"
            @click.stop="renameSession(s)">✎</button>
          <button class="session-del" :title="'Delete conversation'" :disabled="busySession === s.path"
            @click.stop="deleteSession(s.path)">✕</button>
        </div>
      </div>
      <div class="side-model" v-if="availableModels.length">
        <label class="side-label">{{ t("model") }}</label>
        <p-select
          :model-value="currentModel"
          :options="availableModels.map((m) => ({ value: m, label: m }))"
          placeholder="Select model"
          @update:model-value="currentModel = $event; switchModel()"
        />
      </div>
      <div class="side-foot">
        <span class="conn" :data-on="chat.connected">{{ chat.connected ? t("online") : t("offline") }}</span>
        <button class="side-item" :data-active="tab === 'settings'" @click="tab = 'settings'; sidebarOpen = false">{{ t("navSettings") }}</button>
      </div>
    </aside>
    <div class="sidebar-scrim" v-if="sidebarOpen" @click="sidebarOpen = false"></div>

    <main class="main">
      <header class="topbar">
        <button class="burger" @click="sidebarOpen = true">☰</button>
        <span class="crumb">{{ tab === "chat" ? "Chat" : crumbLabel }}</span>
        <span v-if="currentModel" class="model-chip">{{ currentModel }}</span>
      </header>

      <SkillsView v-if="tab === 'skills'" />
      <AutomationsView v-else-if="tab === 'automations'" />
      <FileBrowser v-else-if="tab === 'files'" :workdir="workdir" />

      <SettingsView v-else-if="tab === 'settings'" @changed="refreshConfigured(); refreshAvailableModels()" @goto-skills="tab = 'skills'" />

      <template v-else-if="tab === 'chat'">
        <div ref="listEl" class="list">
          <div v-if="chat.messages.length === 0 && chat.uiRequests.length === 0" class="empty">
            <div class="empty-logo">p<span>a</span>gent</div>
            <p class="empty-tag">{{ t("emptyTag") }}</p>
            <div class="suggest-grid" v-if="!notConfigured">
              <button class="suggest" @click="send(t('s1'))">
                <span class="s-ico">💾</span>{{ t("s1") }}
              </button>
              <button class="suggest" @click="send(t('s2'))">
                <span class="s-ico">📂</span>{{ t("s2") }}
              </button>
              <button class="suggest" @click="send(t('s3'))">
                <span class="s-ico">🔎</span>{{ t("s3") }}
              </button>
              <button class="suggest" @click="send(t('s4'))">
                <span class="s-ico">⏰</span>{{ t("s4") }}
              </button>
            </div>
            <p v-if="notConfigured" class="empty-sub">
              {{ t("firstTime") }}<button class="link" @click="tab = 'settings'">{{ t("configureModel") }}</button>
            </p>
          </div>

          <div v-for="(m, i) in chat.messages" :key="i" class="turn" :data-role="m.role">
            <template v-if="m.role === 'user'">
              <div class="user-bubble">{{ m.text }}</div>
            </template>
            <template v-else-if="m.role === 'assistant'">
              <div class="assistant-row">
                <div class="avatar">p</div>
                <div class="assistant-body">
                  <details v-if="m.thinking" class="thinking"><summary>{{ t("thinking") }}</summary><div>{{ m.thinking }}</div></details>
                  <div v-if="m.tools.length" class="tool-flow">
                    <div class="flow-label">{{ t("toolFlow") }}</div>
                    <details v-for="t in m.tools" :key="t.toolCallId" class="tool" :data-status="t.status" :open="t.status === 'running' || undefined">
                      <summary>
                        <span class="tool-icon" :data-status="t.status">{{ t.status === "running" ? "⟳" : t.status === "error" ? "✕" : "✓" }}</span>
                        <span class="tool-name">{{ t.name }}</span>
                        <span class="tool-state">{{ toolLabel(t.status) }}</span>
                        <span v-if="t.ms" class="tool-ms">{{ t.ms >= 1000 ? (t.ms / 1000).toFixed(1) + "s" : t.ms + "ms" }}</span>
                      </summary>
                      <pre v-if="t.argsPreview" class="tool-args">{{ t.argsPreview }}</pre>
                      <pre v-if="t.output" class="tool-out">{{ t.output }}</pre>
                    </details>
                  </div>
                  <div class="md" v-html="render(m.text, 'assistant')"></div>
                </div>
              </div>
            </template>
            <template v-else-if="tab === 'chat'">
              <div class="sys">{{ m.text }}</div>
            </template>
          </div>

          <div v-for="r in chat.uiRequests" :key="r.id" class="confirm-card">
            <div class="confirm-title">{{ r.title }}</div>
            <div class="confirm-msg">{{ r.message }}</div>
            <div class="confirm-actions">
              <template v-if="r.method === 'confirm'">
                <button class="primary" @click="answerUI(r.id, true)">{{ t("allow") }}</button>
                <button class="ghost" @click="answerUI(r.id, false)">{{ t("deny") }}</button>
              </template>
              <template v-else-if="r.method === 'select'">
                <button v-for="opt in r.options ?? []" :key="opt" class="ghost" @click="answerUI(r.id, opt)">{{ opt }}</button>
              </template>
              <button class="ghost" @click="answerUI(r.id, undefined, true)">{{ t("cancel") }}</button>
            </div>
          </div>

          <div v-if="chat.streaming" class="typing"><span></span><span></span><span></span></div>
        </div>

        <div class="composer-wrap">
          <div v-if="chat.providerError" class="err-line">
            <span>{{ chat.providerError }}</span>
            <button class="link" @click="chat.providerError = ''">dismiss</button>
          </div>
          <div class="composer">
            <textarea
              v-model="input"
              :disabled="!chat.connected"
              rows="1"
              :placeholder="t('composerHint')"
              @keydown.enter.exact.prevent="send()"
              @input="autoGrow($event)"
            ></textarea>
            <button v-if="chat.streaming" class="send stop" @click="abort" title="Stop">■</button>
            <button v-else class="send" :disabled="!input.trim() || !chat.connected" @click="send()" title="Send">↑</button>
          </div>
          <div class="mode-bar">
            <button
              v-for="pm in POLICY_MODES" :key="pm.mode"
              class="mode-chip" :data-on="policyMode === pm.mode"
              :title="MODE_HINT[pm.mode]"
              @click="setPolicy(pm.mode)"
            >{{ pm.mode === "full" ? t("modeAuto") : pm.mode === "balanced" ? t("modeConfirm") : t("modeRO") }}</button>
            <span class="mode-hint">{{ MODE_HINT[policyMode] }}</span>
          </div>
          <p class="foot-note">{{ t("footnote") }}</p>
        </div>
      </template>
    </main>

  </div>
</template>

<script lang="ts">
export default {
  methods: {
    autoGrow(e: Event) {
      const el = e.target as HTMLTextAreaElement;
      el.style.height = "auto";
      el.style.height = Math.min(el.scrollHeight, 160) + "px";
    },
  },
};
</script>

<style>
:root, [data-theme="light"] {
  color-scheme: light;
  --bg: #ffffff;
  --bg-side: #f9f9f9;
  --bg-hover: #ececec;
  --bubble: #f4f4f4;
  --bubble-strong: #e9e9ef;
  --text: #0d0d0d;
  --text-dim: #8e8ea0;
  --border: #e4e4e4;
  --accent: #10a37f;
  --danger: #b3261e;
  --warn: #d97706;
}
[data-theme="dark"] {
  color-scheme: dark;
  --bg: #212121;
  --bg-side: #171717;
  --bg-hover: #2f2f2f;
  --bubble: #2f2f2f;
  --bubble-strong: #3a3a3a;
  --text: #ececec;
  --text-dim: #9b9b9b;
  --border: #363636;
  --danger: #f87171;
  --warn: #fbbf24;
}
@media (prefers-color-scheme: dark) {
  [data-theme="system"] {
    color-scheme: dark;
    --bg: #212121;
    --bg-side: #171717;
    --bg-hover: #2f2f2f;
    --bubble: #2f2f2f;
    --bubble-strong: #3a3a3a;
    --text: #ececec;
    --text-dim: #9b9b9b;
    --border: #363636;
    --danger: #f87171;
    --warn: #fbbf24;
  }
}
* { box-sizing: border-box; }
html, body { height: 100%; }
* {
  scrollbar-width: thin;
  scrollbar-color: color-mix(in srgb, var(--text-dim) 30%, transparent) transparent;
}
::-webkit-scrollbar { width: 8px; height: 8px; }
::-webkit-scrollbar-track { background: transparent; }
::-webkit-scrollbar-thumb {
  background: color-mix(in srgb, var(--text-dim) 30%, transparent);
  border-radius: 4px;
}
::-webkit-scrollbar-thumb:hover { background: color-mix(in srgb, var(--text-dim) 55%, transparent); }
body {
  margin: 0;
  background: var(--bg);
  color: var(--text);
  font-family: ui-sans-serif, system-ui, -apple-system, "Segoe UI", sans-serif;
  font-size: 0.9375rem; /* follows the html size Settings writes (rem chain) */
  line-height: 1.6;
}
button { font: inherit; cursor: pointer; border: none; background: none; color: inherit; }
button:disabled { opacity: .4; cursor: default; }
.ghost { border-radius: .5rem; padding: .3rem .7rem; }
.ghost:hover { background: var(--bg-hover); }
.link { color: var(--accent); text-decoration: underline; padding: 0; }
.primary { background: var(--accent); color: #fff; border-radius: .5rem; padding: .45rem 1rem; }

.app { display: flex; height: 100vh; }

.sidebar {
  width: 16rem; flex-shrink: 0;
  background: var(--bg-side);
  border-right: 1px solid var(--border);
  display: flex; flex-direction: column;
  padding: .8rem .6rem;
  gap: .5rem;
}
.side-head { padding: .2rem .4rem .6rem; }
.logo { font-weight: 700; font-size: 1.1rem; letter-spacing: -.02em; }
.logo-dot { color: var(--accent); }
.new-chat {
  width: 100%; text-align: left;
  border: 1px solid var(--border); border-radius: .6rem;
  padding: .5rem .7rem; margin-bottom: .3rem;
}
.new-chat:hover { background: var(--bg-hover); }
.new-chat .plus { margin-right: .4rem; color: var(--accent); }
.side-nav { display: flex; flex-direction: column; gap: .1rem; }
.side-item { text-align: left; padding: .45rem .7rem; border-radius: .5rem; font-size: .92rem; }
.side-item:hover { background: var(--bg-hover); }
.side-item[data-active="true"] { background: var(--bg-hover); font-weight: 600; }
.side-model { flex-shrink: 0; padding: .4rem .3rem; }
.side-label { display: block; font-size: .72rem; color: var(--text-dim); margin-bottom: .2rem; }
.side-model select {
  width: 100%; font-size: .82rem;
  background: var(--bg); color: var(--text);
  border: 1px solid var(--border); border-radius: .45rem; padding: .3rem .4rem;
}
.side-sessions { flex: 1 1 auto; min-height: 0; display: flex; flex-direction: column; gap: .05rem; overflow-y: auto; }
.session-row { display: flex; align-items: center; gap: .15rem; }
.session { flex: 1; min-width: 0; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; font-size: .86rem; opacity: .8; text-align: left; }
.session-row { position: relative; border-radius: .5rem; }
.session-row:hover { background: var(--bg-hover); }
.session-del { opacity: 0; color: var(--text-dim); padding: .15rem .3rem; border-radius: .35rem; font-size: .78rem; flex-shrink: 0; }
.session-row:hover .session-del { opacity: .75; }
.session-del:hover { color: var(--danger); background: var(--bg-hover); }
.session[data-active="true"] { opacity: 1; }
.side-foot { display: flex; flex-direction: column; gap: .2rem; padding-top: .5rem; border-top: 1px solid var(--border); }
.conn { font-size: .75rem; color: var(--text-dim); padding: .2rem .7rem; }
.conn[data-on="true"] { color: var(--accent); }
.sidebar-scrim { display: none; }

.main { flex: 1; display: flex; flex-direction: column; min-width: 0; }
.topbar {
  display: flex; align-items: center; gap: .6rem;
  padding: .6rem 1.1rem; border-bottom: 1px solid var(--border);
  position: sticky; top: 0; z-index: 5;
  background: color-mix(in srgb, var(--bg) 82%, transparent);
  backdrop-filter: blur(8px);
}
.burger { display: none; font-size: 1.1rem; padding: .1rem .4rem; border-radius: .4rem; }
.burger:hover { background: var(--bg-hover); }
.crumb { font-weight: 600; }
.model-chip {
  font-size: .75rem; color: var(--text-dim);
  border: 1px solid var(--border); border-radius: 999px; padding: .1rem .6rem;
}
.list {
  flex: 1; overflow-y: auto;
  width: 100%; max-width: 48rem; margin: 0 auto;
  padding: 1.5rem 1rem 1rem;
  display: flex; flex-direction: column; gap: 1.4rem;
}
.empty { text-align: center; margin-top: 16vh; }
.empty-logo { font-size: 2.6rem; font-weight: 700; letter-spacing: -.03em; }
.empty-logo span { color: var(--accent); }
.empty-tag { color: var(--text-dim); font-size: .95rem; margin: .4rem 0 1.6rem; }
.suggest-grid {
  display: grid; grid-template-columns: repeat(2, minmax(0, 17rem));
  gap: .7rem; justify-content: center;
}
.suggest {
  display: flex; align-items: center; gap: .55rem;
  border: 1px solid var(--border); border-radius: .8rem;
  padding: .7rem .9rem; text-align: left; font-size: .9rem;
  background: var(--bg); color: var(--text);
  transition: border-color .15s, background .15s, transform .15s;
}
.suggest:hover { border-color: var(--accent); background: var(--bg-hover); transform: translateY(-1px); }
.s-ico { font-size: 1rem; }
.empty-sub { font-size: .9rem; color: var(--text-dim); }
.turn { display: flex; flex-direction: column; }
.user-bubble {
  align-self: flex-end;
  background: var(--bubble-strong);
  border-radius: 1.2rem;
  padding: .6rem 1.05rem;
  max-width: 78%;
  white-space: pre-wrap;
  line-height: 1.55;
}
.assistant-row { display: flex; gap: .8rem; }
.avatar {
  flex-shrink: 0;
  width: 1.8rem; height: 1.8rem; border-radius: .55rem;
  background: linear-gradient(135deg, #10a37f, #0b7c62);
  color: #fff;
  display: grid; place-items: center;
  font-size: .9rem; font-weight: 700;
  margin-top: .1rem;
  box-shadow: 0 1px 4px rgba(16, 163, 127, .35);
}
.assistant-body { min-width: 0; flex: 1; }
.md { overflow-wrap: anywhere; font-size: .95rem; }
.md p { margin: .45em 0; }
.md h1, .md h2, .md h3 { margin: .8em 0 .35em; line-height: 1.35; }
.md a { color: var(--accent); }
.md pre {
  background: var(--bubble); border: 1px solid var(--border);
  border-radius: .6rem; padding: .75rem .95rem;
  overflow-x: auto; font-size: .85rem; line-height: 1.5;
}
.md code { background: var(--bubble); border-radius: .3rem; padding: .1em .4em; font-size: .86em; }
.md pre code { background: none; padding: 0; }
.md table { border-collapse: separate; border-spacing: 0; margin: .6em 0; border: 1px solid var(--border); border-radius: .6rem; overflow: hidden; }
.md th, .md td { border-bottom: 1px solid var(--border); padding: .4em .8em; }
.md tr:last-child td { border-bottom: none; }
.md th { background: var(--bg-side); text-align: left; font-weight: 600; }
.md blockquote { margin: .5em 0; padding: .1em 0 .1em .9em; border-left: 3px solid var(--border); color: var(--text-dim); }
.md hr { border: none; border-top: 1px solid var(--border); margin: 1em 0; }
.thinking {
  font-size: .85rem; color: var(--text-dim);
  border-left: 2px solid var(--border);
  padding-left: .7rem; margin-bottom: .5rem;
}
.thinking summary { cursor: pointer; }
.thinking div { white-space: pre-wrap; margin-top: .3rem; }
.tool-flow { margin: .2rem 0 .55rem; max-width: 34rem; }
.flow-label {
  font-size: .72rem; color: var(--text-dim);
  text-transform: uppercase; letter-spacing: .06em;
  margin-bottom: .3rem;
}
.tool { margin: .25rem 0; font-size: .84rem; }
.tool summary {
  cursor: pointer; display: flex; align-items: center; gap: .5rem;
  border: 1px solid var(--border); border-radius: .6rem; padding: .34rem .75rem;
  list-style: none; background: var(--bg);
  transition: background .15s, border-color .15s;
}
.tool summary:hover { background: var(--bg-hover); }
.tool summary::-webkit-details-marker { display: none; }
.tool[data-status="running"] summary { border-color: color-mix(in srgb, var(--accent) 45%, var(--border)); }
.tool[data-status="error"] summary { border-color: color-mix(in srgb, var(--danger) 45%, var(--border)); }
.tool-icon { color: var(--text-dim); }
.tool[data-status="running"] .tool-icon { color: var(--accent); animation: spin 1.1s linear infinite; }
.tool[data-status="error"] .tool-icon { color: var(--danger); }
@keyframes spin { to { transform: rotate(360deg); } }
.tool-name { font-weight: 600; font-family: ui-monospace, "Cascadia Code", Consolas, monospace; font-size: .82rem; }
.tool-state { color: var(--text-dim); font-size: .78rem; }
.tool[data-status="running"] .tool-state { color: var(--accent); }
.tool-ms { margin-left: auto; color: var(--text-dim); font-size: .75rem; font-variant-numeric: tabular-nums; }
.mode-bar { display: flex; align-items: center; gap: .45rem; margin-top: .5rem; }
.mode-chip {
  font-size: .78rem; padding: .22rem .6rem; border-radius: 999px;
  border: 1px solid var(--border); color: var(--text-dim); background: var(--bg);
  transition: all .15s;
}
.mode-chip:hover { border-color: var(--accent); color: var(--text); }
.mode-chip[data-on="true"] {
  border-color: var(--accent); color: var(--accent);
  background: color-mix(in srgb, var(--accent) 9%, transparent); font-weight: 600;
}
.mode-hint { font-size: .74rem; color: var(--text-dim); margin-left: .2rem; }
.tool-args, .tool-out {
  margin: .3rem 0 0; padding: .5rem .8rem;
  background: var(--bubble); border-radius: .5rem;
  white-space: pre-wrap; overflow-wrap: anywhere; font-size: .82rem;
  max-height: 12rem; overflow-y: auto;
}
.sys { text-align: center; font-size: .85rem; color: var(--text-dim); }
.confirm-card {
  border: 1px solid var(--warn); border-radius: .8rem;
  padding: .7rem 1rem; background: color-mix(in srgb, var(--warn) 8%, transparent);
}
.confirm-title { font-weight: 600; }
.confirm-msg { font-size: .88rem; opacity: .85; white-space: pre-wrap; margin: .3rem 0; }
.confirm-actions { display: flex; gap: .5rem; margin-top: .5rem; }
.typing { display: flex; gap: .3rem; padding: .4rem 2.6rem .2rem; }
.typing span {
  width: .45rem; height: .45rem; border-radius: 50%;
  background: var(--text-dim); animation: blink 1.2s infinite;
}
.typing span:nth-child(2) { animation-delay: .2s; }
.typing span:nth-child(3) { animation-delay: .4s; }
@keyframes blink { 0%, 70%, 100% { opacity: .3; } 35% { opacity: 1; } }

.composer-wrap { width: 100%; max-width: 48rem; margin: 0 auto; padding: .5rem 1rem .9rem; }
.err-line {
  font-size: .84rem; color: var(--danger);
  border: 1px solid var(--danger); border-radius: .6rem;
  padding: .45rem .8rem; margin-bottom: .5rem;
  display: flex; justify-content: space-between; gap: .6rem;
  white-space: pre-wrap;
}
.composer {
  display: flex; align-items: flex-end; gap: .3rem;
  border: 1px solid var(--border); border-radius: 1.5rem;
  background: var(--bubble);
  padding: .55rem .55rem .55rem 1.1rem;
  box-shadow: 0 4px 20px rgba(0,0,0,.08);
  transition: border-color .15s, box-shadow .15s;
}
.composer:focus-within {
  border-color: var(--accent);
  box-shadow: 0 4px 22px color-mix(in srgb, var(--accent) 18%, transparent);
}
.composer textarea {
  flex: 1; resize: none; border: none; outline: none;
  background: transparent; color: inherit; font: inherit;
  max-height: 160px; padding: .25rem 0;
}
.send {
  flex-shrink: 0;
  width: 2.1rem; height: 2.1rem; border-radius: 50%;
  background: var(--accent); color: #fff; font-size: 1rem;
  display: grid; place-items: center;
}
.send:disabled { background: var(--border); color: var(--text-dim); }
.send.stop { background: var(--danger); }
.foot-note { text-align: center; font-size: .72rem; color: var(--text-dim); margin: .45rem 0 0; }

.modal-backdrop { position: fixed; inset: 0; background: rgba(0,0,0,.5); display: grid; place-items: center; z-index: 20; }
.modal {
  background: var(--bg); border: 1px solid var(--border);
  border-radius: 1rem; padding: 1.3rem 1.5rem;
  width: min(34rem, 94vw); max-height: 88vh; overflow-y: auto;
  display: flex; flex-direction: column; gap: .7rem;
}
.modal h2 { margin: 0; font-size: 1.1rem; }
.modal .hint { font-size: .8rem; color: var(--text-dim); margin: 0; }
.modal label { display: flex; flex-direction: column; gap: .2rem; font-size: .84rem; }
.modal input, .modal select {
  border: 1px solid var(--border); border-radius: .45rem;
  padding: .4rem .55rem; background: var(--bg-side); color: inherit; font: inherit;
}
.modal .error { color: var(--danger); font-size: .82rem; margin: 0; }
.modal-actions { display: flex; justify-content: flex-end; gap: .5rem; }
.prov { border: 1px solid var(--border); border-radius: .7rem; padding: .7rem .9rem; display: flex; flex-direction: column; gap: .5rem; }
.prov[data-active="true"] { border-color: var(--accent); }
.prov-head { display: flex; justify-content: space-between; align-items: center; }
.prov-head .radio { flex-direction: row; align-items: center; gap: .4rem; font-size: .8rem; }
.prov-head .del { color: var(--danger); }
.grid2 { display: grid; grid-template-columns: 1fr 1fr; gap: .5rem; }
.add { border: 1px dashed var(--border); border-radius: .6rem; padding: .5rem; }
.badge-exp { font-size: .68rem; color: var(--warn); border: 1px solid var(--warn); border-radius: 999px; padding: .05rem .5rem; vertical-align: middle; margin-left: .4rem; font-weight: 400; }

@media (max-width: 48rem) {
  .sidebar { position: fixed; inset: 0 auto 0 0; z-index: 30; transform: translateX(-100%); transition: transform .2s; }
  .sidebar[data-open="true"] { transform: none; }
  .sidebar-scrim { display: block; position: fixed; inset: 0; background: rgba(0,0,0,.4); z-index: 25; }
  .burger { display: block; }
  .user-bubble { max-width: 92%; }
}
</style>
