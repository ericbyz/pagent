<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref } from "vue";

import { chat, clearChat, handleEvent, loadHistory, render, addUserMessage } from "./chat";
import SkillsView from "./SkillsView.vue";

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

type Tab = "chat" | "skills";
const tab = ref<Tab>("chat");
const input = ref("");
const showSettings = ref(false);
const providers = ref<Provider[]>([]);
const activeIdx = ref(0);
const settingsError = ref("");
const savingSettings = ref(false);
const listEl = ref<HTMLElement | null>(null);
const notConfigured = ref(false);
const tos = ref({ enabled: false, base_url: "http://127.0.0.1:8181", username: "", password: "", password_set: false });
const tosError = ref("");
const sidebarOpen = ref(false);
const busySession = ref("");
const availableModels = ref<string[]>([]);
const currentModel = ref("");
const sessions = ref<{ id: string; path: string; title: string; current: boolean }[]>([]);
let es: EventSource | null = null;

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

async function refreshAvailableModels() {
  // primary source: the host's provider list (keys mirror pi models.json ids)
  await refreshConfigured();
  const fromConfig = providers.value
    .filter((p) => p.base_url && p.model)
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
    currentModel.value = availableModels.value[0];
  }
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

async function send() {
  const text = input.value.trim();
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
    chat.providerError = body.error ?? "";
    chat.streaming = false;
    if (String(body.error ?? "").includes("no chat model")) {
      await refreshConfigured();
    }
  }
}

async function abort() {
  await fetch("/api/chat/abort", { method: "POST" });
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

async function openSettings() {
  settingsError.value = "";
  await refreshConfigured();
  try {
    const tresp = await fetch("/api/tos/config");
    if (tresp.ok) {
      const t = await tresp.json();
      tos.value = { ...t, password: "" };
    }
  } catch { /* ignore */ }
  providers.value = providers.value.map((p) => ({ ...p, api_key: "" }));
  if (providers.value.length === 0) {
    providers.value = [{ name: "", base_url: "", api: "openai-completions", model: "", context: 0, key_set: false, api_key: "" }];
  }
  showSettings.value = true;
  sidebarOpen.value = false;
}

function addProvider() {
  providers.value.push({ name: "", base_url: "", api: "openai-completions", model: "", context: 0, key_set: false, api_key: "" });
}

function removeProvider(i: number) {
  providers.value.splice(i, 1);
  if (activeIdx.value >= providers.value.length) activeIdx.value = 0;
}

async function saveSettings() {
  savingSettings.value = true;
  settingsError.value = "";
  try {
    const clean = providers.value.map((p) => {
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
      settingsError.value = j.error ?? `HTTP ${resp.status}`;
      return;
    }
    const tresp = await fetch("/api/tos/config", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({
        enabled: tos.value.enabled,
        base_url: tos.value.base_url,
        username: tos.value.username,
        password: tos.value.password, // empty keeps stored
      }),
    });
    if (!tresp.ok) {
      const j = await tresp.json().catch(() => ({}));
      settingsError.value = j.error ?? `HTTP ${tresp.status}`;
      return;
    }
    showSettings.value = false;
    clearChat();
    currentModel.value = "";
    await refreshConfigured();
    refreshAvailableModels();
  } finally {
    savingSettings.value = false;
  }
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
  return { running: "running", ok: "done", error: "failed" }[status] ?? status;
}

onMounted(async () => {
  connect();
  await loadHistory();
  await refreshConfigured();
  await loadSessions();
  scrollBottom();
});
onBeforeUnmount(() => es?.close());
</script>

<template>
  <div class="app">
    <aside class="sidebar" :data-open="sidebarOpen">
      <div class="side-head"><span class="logo">p<span class="logo-dot">a</span>gent</span></div>
      <button class="new-chat" @click="newChat"><span class="plus">＋</span> New chat</button>
      <nav class="side-nav">
        <button class="side-item" :data-active="tab === 'chat'" @click="tab = 'chat'; sidebarOpen = false">💬 Chat</button>
        <button class="side-item" :data-active="tab === 'skills'" @click="tab = 'skills'; sidebarOpen = false">🧩 Skills</button>
      </nav>
      <div class="side-sessions" v-if="sessions.length">
        <div class="side-label">Conversations</div>
        <button
          v-for="s in sessions" :key="s.path"
          class="side-item session" :data-active="s.current" :disabled="busySession === s.path"
          @click="switchSession(s.path)" :title="s.title"
        >{{ s.title }}</button>
      </div>
      <div class="side-model" v-if="availableModels.length">
        <label class="side-label">Model</label>
        <select v-model="currentModel" @change="switchModel">
          <option v-for="m in availableModels" :key="m" :value="m">{{ m }}</option>
        </select>
      </div>
      <div class="side-foot">
        <span class="conn" :data-on="chat.connected">{{ chat.connected ? "online" : "offline" }}</span>
        <button class="side-item" @click="openSettings">⚙ Settings</button>
      </div>
    </aside>
    <div class="sidebar-scrim" v-if="sidebarOpen" @click="sidebarOpen = false"></div>

    <main class="main">
      <header class="topbar">
        <button class="burger" @click="sidebarOpen = true">☰</button>
        <span class="crumb">{{ tab === "skills" ? "Skills" : "Chat" }}</span>
        <span v-if="currentModel" class="model-chip">{{ currentModel }}</span>
      </header>

      <SkillsView v-if="tab === 'skills'" />

      <template v-else>
        <div ref="listEl" class="list">
          <div v-if="chat.messages.length === 0 && chat.uiRequests.length === 0" class="empty">
            <div class="empty-logo">p<span>a</span>gent</div>
            <p>Ask anything about your NAS.</p>
            <p v-if="notConfigured" class="empty-sub">
              First time? <button class="link" @click="openSettings">Configure a model</button> to start.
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
                  <details v-if="m.thinking" class="thinking"><summary>Thinking</summary><div>{{ m.thinking }}</div></details>
                  <div class="md" v-html="render(m.text, 'assistant')"></div>
                  <div v-for="t in m.tools" :key="t.toolCallId" class="tool">
                    <details>
                      <summary>
                        <span class="tool-icon" :data-status="t.status">{{ t.status === "running" ? "⟳" : t.status === "error" ? "✕" : "✓" }}</span>
                        {{ t.name }} <span class="tool-state">{{ toolLabel(t.status) }}</span>
                      </summary>
                      <pre v-if="t.argsPreview" class="tool-args">{{ t.argsPreview }}</pre>
                      <pre v-if="t.output" class="tool-out">{{ t.output }}</pre>
                    </details>
                  </div>
                </div>
              </div>
            </template>
            <template v-else>
              <div class="sys">{{ m.text }}</div>
            </template>
          </div>

          <div v-for="r in chat.uiRequests" :key="r.id" class="confirm-card">
            <div class="confirm-title">{{ r.title }}</div>
            <div class="confirm-msg">{{ r.message }}</div>
            <div class="confirm-actions">
              <template v-if="r.method === 'confirm'">
                <button class="primary" @click="answerUI(r.id, true)">Allow</button>
                <button class="ghost" @click="answerUI(r.id, false)">Deny</button>
              </template>
              <template v-else-if="r.method === 'select'">
                <button v-for="opt in r.options ?? []" :key="opt" class="ghost" @click="answerUI(r.id, opt)">{{ opt }}</button>
              </template>
              <button class="ghost" @click="answerUI(r.id, undefined, true)">Cancel</button>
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
              placeholder="Message pagent…"
              @keydown.enter.exact.prevent="send"
              @input="autoGrow($event)"
            ></textarea>
            <button v-if="chat.streaming" class="send stop" @click="abort" title="Stop">■</button>
            <button v-else class="send" :disabled="!input.trim() || !chat.connected" @click="send" title="Send">↑</button>
          </div>
          <p class="foot-note">pagent can make mistakes. Write operations always ask for confirmation.</p>
        </div>
      </template>
    </main>

    <div v-if="showSettings" class="modal-backdrop" @click.self="showSettings = false">
      <div class="modal">
        <h2>Models</h2>
        <p class="hint">
          Any OpenAI-compatible endpoint works (DeepSeek, Qwen, GLM, Kimi, Ollama,
          vLLM, new-api…). Keys stay on the NAS and never reach the browser.
          An empty key field keeps the stored one.
        </p>
        <div v-for="(p, i) in providers" :key="i" class="prov" :data-active="i === activeIdx">
          <div class="prov-head">
            <label class="radio"><input type="radio" :checked="i === activeIdx" @change="activeIdx = i" /> default</label>
            <button class="ghost del" @click="removeProvider(i)">Remove</button>
          </div>
          <div class="grid2">
            <label>Name<input v-model="p.name" placeholder="DeepSeek" /></label>
            <label>Model ID<input v-model="p.model" placeholder="deepseek-chat" /></label>
          </div>
          <label>Base URL<input v-model="p.base_url" placeholder="https://api.deepseek.com/v1" /></label>
          <div class="grid2">
            <label>API key
              <input v-model="p.api_key" type="password" :placeholder="p.key_set ? '(stored)' : 'sk-…'" />
            </label>
            <label>API type
              <select v-model="p.api">
                <option value="openai-completions">openai-completions</option>
                <option value="openai-responses">openai-responses</option>
                <option value="anthropic-messages">anthropic-messages</option>
                <option value="google-generative-ai">google-generative-ai</option>
              </select>
            </label>
          </div>
          <label>Context window (tokens, optional)
            <input v-model.number="p.context" type="number" min="1024" placeholder="128000" />
          </label>
        </div>
        <button class="ghost add" @click="addProvider">＋ Add provider</button>

        <h2 style="margin-top:.6rem">TOS system access <span class="badge-exp">experimental, read-only</span></h2>
        <p class="hint">
          Let the agent answer questions about this NAS itself (installed apps,
          storage volumes) using your TOS account. Credentials stay local.
        </p>
        <label class="radio" style="flex-direction:row;align-items:center;gap:.4rem">
          <input type="checkbox" v-model="tos.enabled" /> Enable TOS tools
        </label>
        <template v-if="tos.enabled">
          <div class="grid2">
            <label>TOS username<input v-model="tos.username" placeholder="admin" /></label>
            <label>TOS password
              <input v-model="tos.password" type="password" :placeholder="tos.password_set ? '(stored)' : '…'" />
            </label>
          </div>
          <label>TOS base URL<input v-model="tos.base_url" placeholder="http://127.0.0.1:8181" /></label>
        </template>
        <p v-if="settingsError" class="error">{{ settingsError }}</p>
        <div class="modal-actions">
          <button class="ghost" @click="showSettings = false">Cancel</button>
          <button class="primary" :disabled="savingSettings || providers.length === 0" @click="saveSettings">
            {{ savingSettings ? "Saving…" : "Save" }}
          </button>
        </div>
      </div>
    </div>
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
:root {
  color-scheme: light dark;
  --bg: #ffffff;
  --bg-side: #f9f9f9;
  --bg-hover: #ececec;
  --bubble: #f4f4f4;
  --text: #0d0d0d;
  --text-dim: #8e8ea0;
  --border: #e4e4e4;
  --accent: #10a37f;
  --danger: #b3261e;
  --warn: #d97706;
}
@media (prefers-color-scheme: dark) {
  :root {
    --bg: #212121;
    --bg-side: #171717;
    --bg-hover: #2f2f2f;
    --bubble: #2f2f2f;
    --text: #ececec;
    --text-dim: #9b9b9b;
    --border: #363636;
    --danger: #f87171;
    --warn: #fbbf24;
  }
}
* { box-sizing: border-box; }
html, body { height: 100%; }
body {
  margin: 0;
  background: var(--bg);
  color: var(--text);
  font-family: ui-sans-serif, system-ui, -apple-system, "Segoe UI", sans-serif;
  font-size: 15px;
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
.side-model { margin-top: auto; padding: .4rem .3rem; }
.side-label { display: block; font-size: .72rem; color: var(--text-dim); margin-bottom: .2rem; }
.side-model select {
  width: 100%; font-size: .82rem;
  background: var(--bg); color: var(--text);
  border: 1px solid var(--border); border-radius: .45rem; padding: .3rem .4rem;
}
.side-sessions { display: flex; flex-direction: column; gap: .05rem; overflow-y: auto; max-height: 30vh; }
.session { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; font-size: .85rem; opacity: .85; }
.session[data-active="true"] { opacity: 1; }
.side-foot { display: flex; flex-direction: column; gap: .2rem; padding-top: .5rem; border-top: 1px solid var(--border); }
.conn { font-size: .75rem; color: var(--text-dim); padding: .2rem .7rem; }
.conn[data-on="true"] { color: var(--accent); }
.sidebar-scrim { display: none; }

.main { flex: 1; display: flex; flex-direction: column; min-width: 0; }
.topbar {
  display: flex; align-items: center; gap: .6rem;
  padding: .55rem 1rem; border-bottom: 1px solid var(--border);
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
.empty { text-align: center; margin-top: 22vh; }
.empty-logo { font-size: 2rem; font-weight: 700; letter-spacing: -.02em; }
.empty-logo span { color: var(--accent); }
.empty-sub { font-size: .9rem; color: var(--text-dim); }
.turn { display: flex; flex-direction: column; }
.user-bubble {
  align-self: flex-end;
  background: var(--bubble);
  border-radius: 1rem;
  padding: .6rem 1rem;
  max-width: 80%;
  white-space: pre-wrap;
}
.assistant-row { display: flex; gap: .8rem; }
.avatar {
  flex-shrink: 0;
  width: 1.7rem; height: 1.7rem; border-radius: 50%;
  background: var(--accent); color: #fff;
  display: grid; place-items: center;
  font-size: .85rem; font-weight: 700;
  margin-top: .15rem;
}
.assistant-body { min-width: 0; flex: 1; }
.md { overflow-wrap: anywhere; }
.md p { margin: .4em 0; }
.md pre { background: var(--bubble); border-radius: .5rem; padding: .7rem .9rem; overflow-x: auto; font-size: .88rem; }
.md code { background: var(--bubble); border-radius: .3rem; padding: .08em .35em; font-size: .88em; }
.md pre code { background: none; padding: 0; }
.md table { border-collapse: collapse; margin: .5em 0; }
.md th, .md td { border: 1px solid var(--border); padding: .3em .7em; }
.thinking {
  font-size: .85rem; color: var(--text-dim);
  border-left: 2px solid var(--border);
  padding-left: .7rem; margin-bottom: .5rem;
}
.thinking summary { cursor: pointer; }
.thinking div { white-space: pre-wrap; margin-top: .3rem; }
.tool { margin: .45rem 0; font-size: .85rem; }
.tool summary {
  cursor: pointer; display: flex; align-items: center; gap: .45rem;
  background: var(--bubble); border-radius: .5rem; padding: .3rem .7rem;
  list-style: none;
}
.tool summary::-webkit-details-marker { display: none; }
.tool-icon { color: var(--accent); }
.tool-icon[data-status="error"] { color: var(--danger); }
.tool-state { color: var(--text-dim); font-size: .78rem; }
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
.typing { display: flex; gap: .3rem; padding: .3rem .2rem; }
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
  border: 1px solid var(--border); border-radius: 1.4rem;
  background: var(--bubble);
  padding: .45rem .45rem .45rem 1rem;
  box-shadow: 0 2px 12px rgba(0,0,0,.06);
}
.composer:focus-within { border-color: var(--accent); }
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
