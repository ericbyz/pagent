<script setup lang="ts">
import { nextTick, onBeforeUnmount, onMounted, ref } from "vue";

import { chat, clearChat, handleEvent, loadHistory, render, addUserMessage } from "./chat";
import SkillsView from "./SkillsView.vue";

interface ModelConfig {
  configured: boolean;
  base_url: string;
  api: string;
  model: string;
  context: number;
  key_set: boolean;
}

type Tab = "chat" | "skills";
const tab = ref<Tab>("chat");
const input = ref("");
const showSettings = ref(false);
const settings = ref({ base_url: "", api_key: "", api: "openai-completions", model: "", context: 0 });
const settingsError = ref("");
const savingSettings = ref(false);
const listEl = ref<HTMLElement | null>(null);
const notConfigured = ref(false);
let es: EventSource | null = null;

async function refreshConfigured() {
  try {
    const resp = await fetch("/api/models");
    const cfg: ModelConfig = await resp.json();
    notConfigured.value = !cfg.configured;
  } catch {
    /* host offline; the chat banner covers it */
  }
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
  };
  es.onerror = () => {
    chat.connected = false;
  };
  es.onmessage = (m) => {
    handleEvent(m.data);
    if (m.data.includes("agent_settled")) scrollBottom();
    else if (chat.streaming) scrollBottom();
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
    chat.messages.push({ role: "system", text: `host error: ${body.error ?? ""}`, thinking: "", tools: [] });
    chat.streaming = false;
  }
}

async function abort() {
  await fetch("/api/chat/abort", { method: "POST" });
}

async function newSession() {
  await fetch("/api/chat/new", { method: "POST" });
  clearChat();
}

async function openSettings() {
  settingsError.value = "";
  const resp = await fetch("/api/models");
  const cfg: ModelConfig = await resp.json();
  settings.value.base_url = cfg.base_url ?? "";
  settings.value.api = cfg.api || "openai-completions";
  settings.value.model = cfg.model ?? "";
  settings.value.context = cfg.context ?? 0;
  settings.value.api_key = "";
  showSettings.value = true;
}

async function saveSettings() {
  savingSettings.value = true;
  settingsError.value = "";
  try {
    const body: Record<string, unknown> = { ...settings.value };
    if (!body.api_key) delete body.api_key; // empty = keep stored key
    const resp = await fetch("/api/models", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    if (!resp.ok) {
      const j = await resp.json().catch(() => ({}));
      settingsError.value = j.error ?? `HTTP ${resp.status}`;
      return;
    }
    showSettings.value = false;
    clearChat();
    await refreshConfigured();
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
  scrollBottom();
});
onBeforeUnmount(() => es?.close());
</script>

<template>
  <main class="shell">
    <header class="header">
      <h1>pagent</h1>
      <span class="conn" :data-on="chat.connected">{{ chat.connected ? "connected" : "offline" }}</span>
      <nav class="tabs">
        <button class="ghost tab" :data-active="tab === 'chat'" @click="tab = 'chat'">Chat</button>
        <button class="ghost tab" :data-active="tab === 'skills'" @click="tab = 'skills'">Skills</button>
      </nav>
      <div class="actions">
        <button class="ghost" @click="newSession" title="Start a new conversation">New</button>
        <button class="ghost" @click="openSettings" title="Configure the chat model">Settings</button>
      </div>
    </header>

    <SkillsView v-if="tab === 'skills'" />

    <div v-else ref="listEl" class="list">
      <div v-if="chat.messages.length === 0 && chat.uiRequests.length === 0" class="empty">
        <p>Chat with your NAS. Configure a model in Settings first.</p>
      </div>

      <div v-if="notConfigured" class="banner">
        No chat model configured yet.
        <button class="ghost" @click="openSettings">Configure now</button>
      </div>

      <div v-if="chat.providerError" class="banner error-banner">
        {{ chat.providerError }}
        <button class="ghost" @click="chat.providerError = ''">✕</button>
      </div>

      <div v-for="(m, i) in chat.messages" :key="i" class="msg" :data-role="m.role">
        <div class="role">{{ m.role }}</div>
        <div v-if="m.thinking" class="thinking">{{ m.thinking }}</div>
        <div class="text" v-html="render(m.text, m.role)"></div>
        <div v-for="t in m.tools" :key="t.toolCallId" class="tool" :data-status="t.status">
          <span class="tool-name">{{ t.name }} · {{ toolLabel(t.status) }}</span>
          <pre v-if="t.output" class="tool-out">{{ t.output }}</pre>
        </div>
      </div>

      <div v-for="r in chat.uiRequests" :key="r.id" class="confirm-card">
        <div class="confirm-title">{{ r.title }}</div>
        <div class="confirm-msg">{{ r.message }}</div>
        <div class="confirm-actions">
          <template v-if="r.method === 'confirm'">
            <button class="danger" @click="answerUI(r.id, true)">Allow</button>
            <button class="ghost" @click="answerUI(r.id, false)">Deny</button>
          </template>
          <template v-else-if="r.method === 'select'">
            <button v-for="opt in r.options ?? []" :key="opt" class="ghost" @click="answerUI(r.id, opt)">
              {{ opt }}
            </button>
          </template>
          <button class="ghost" @click="answerUI(r.id, undefined, true)">Cancel</button>
        </div>
      </div>

      <div v-if="chat.streaming" class="typing">working…</div>
    </div>

    <form class="composer" @submit.prevent="send">
      <textarea
        v-model="input"
        :disabled="!chat.connected"
        rows="2"
        placeholder="Ask about your NAS…"
        @keydown.enter.exact.prevent="send"
      ></textarea>
      <div class="composer-actions">
        <button v-if="chat.streaming" type="button" class="danger" @click="abort">Stop</button>
        <button v-else type="submit" :disabled="!input.trim() || !chat.connected">Send</button>      </div>
    </form>

    <div v-if="showSettings" class="modal-backdrop" @click.self="showSettings = false">
      <div class="modal">
        <h2>Chat model</h2>
        <p class="hint">
          Any OpenAI-compatible endpoint works (DeepSeek, Qwen, GLM, Kimi, Ollama,
          vLLM, new-api…). Keys stay on the NAS and are never sent to the browser.
        </p>
        <label>Base URL
          <input v-model="settings.base_url" placeholder="https://api.deepseek.com/v1" />
        </label>
        <label>API key
          <input v-model="settings.api_key" type="password"
                 :placeholder="settings.base_url ? '(unchanged)' : 'sk-…'" />
        </label>
        <label>API type
          <select v-model="settings.api">
            <option value="openai-completions">openai-completions</option>
            <option value="openai-responses">openai-responses</option>
            <option value="anthropic-messages">anthropic-messages</option>
            <option value="google-generative-ai">google-generative-ai</option>
          </select>
        </label>
        <label>Model ID
          <input v-model="settings.model" placeholder="deepseek-chat" />
        </label>
        <label>Context window (tokens, optional)
          <input v-model.number="settings.context" type="number" min="1024" placeholder="128000" />
        </label>
        <p v-if="settingsError" class="error">{{ settingsError }}</p>
        <div class="modal-actions">
          <button class="ghost" @click="showSettings = false">Cancel</button>
          <button :disabled="savingSettings || !settings.base_url || !settings.model" @click="saveSettings">
            {{ savingSettings ? "Saving…" : "Save" }}
          </button>
        </div>
      </div>
    </div>
  </main>
</template>

<style>
:root {
  color-scheme: light dark;
  font-family: system-ui, -apple-system, "Segoe UI", sans-serif;
  line-height: 1.5;
}
* { box-sizing: border-box; }
body { margin: 0; background: #f5f6f8; color: #1c222b; }
@media (prefers-color-scheme: dark) {
  body { background: #12161c; color: #e6e9ee; }
}
.shell { max-width: 46rem; margin: 0 auto; height: 100vh; display: flex; flex-direction: column; padding: 0.75rem; gap: 0.5rem; }
.header { display: flex; align-items: center; gap: 0.75rem; }
.header h1 { margin: 0; font-size: 1.3rem; }
.conn { font-size: 0.75rem; opacity: 0.55; }
.conn[data-on="true"] { color: #1a7f4b; opacity: 1; }
.actions { margin-left: auto; display: flex; gap: 0.4rem; }
button { border: 1px solid rgba(127,127,127,.4); background: #2b6cb0; color: #fff; border-radius: .5rem; padding: .35rem .9rem; cursor: pointer; font-size: .9rem; }
button:disabled { opacity: .45; cursor: default; }
button.ghost { background: transparent; color: inherit; }
button.danger { background: #b3261e; }
.list { flex: 1; overflow-y: auto; display: flex; flex-direction: column; gap: .6rem; padding: .5rem 0; }
.empty { opacity: .55; text-align: center; margin-top: 4rem; }
.msg { border: 1px solid rgba(127,127,127,.25); border-radius: .7rem; padding: .55rem .8rem; background: #fff; }
@media (prefers-color-scheme: dark) { .msg { background: #1a2029; } }
.msg[data-role="user"] { background: #2b6cb022; border-color: #2b6cb066; }
.msg .role { font-size: .68rem; text-transform: uppercase; letter-spacing: .07em; opacity: .5; }
.msg .text { white-space: pre-wrap; overflow-wrap: anywhere; }
.msg .text p { margin: .35em 0; }
.thinking { font-size: .8rem; opacity: .55; border-left: 2px solid rgba(127,127,127,.4); padding-left: .6rem; margin: .3rem 0; white-space: pre-wrap; }
.tool { margin-top: .4rem; border: 1px dashed rgba(127,127,127,.4); border-radius: .5rem; padding: .35rem .6rem; font-size: .8rem; }
.tool-name { font-family: ui-monospace, monospace; }
.tool[data-status="running"] .tool-name::after { content: " …"; animation: pulse 1s infinite; }
.tool[data-status="error"] { border-color: #b3261e88; }
.tool-out { margin: .3rem 0 0; white-space: pre-wrap; overflow-wrap: anywhere; opacity: .8; max-height: 10rem; overflow-y: auto; }
@keyframes pulse { 50% { opacity: .4; } }
.typing { opacity: .5; font-size: .85rem; padding: .2rem .4rem; }
.banner { border: 1px solid #d97706aa; background: #d9770615; border-radius: .7rem; padding: .55rem .8rem; font-size: .88rem; display: flex; align-items: center; justify-content: space-between; gap: .6rem; }
.error-banner { border-color: #b3261eaa; background: #b3261e15; }
.confirm-card { border: 1px solid #d97706aa; background: #d9770615; border-radius: .7rem; padding: .6rem .8rem; }
.confirm-title { font-weight: 600; }
.confirm-msg { font-size: .85rem; opacity: .8; white-space: pre-wrap; margin: .25rem 0; }
.confirm-actions { display: flex; gap: .4rem; margin-top: .4rem; }
.composer { display: flex; gap: .5rem; align-items: flex-end; }
.composer textarea { flex: 1; resize: none; border: 1px solid rgba(127,127,127,.4); border-radius: .6rem; padding: .5rem .7rem; background: inherit; color: inherit; font: inherit; }
.composer-actions { display: flex; gap: .4rem; }
.modal-backdrop { position: fixed; inset: 0; background: rgba(0,0,0,.45); display: grid; place-items: center; }
.modal { background: #fff; color: #1c222b; border-radius: .8rem; padding: 1.2rem 1.4rem; width: min(26rem, 92vw); display: flex; flex-direction: column; gap: .6rem; }
@media (prefers-color-scheme: dark) { .modal { background: #1a2029; color: #e6e9ee; } }
.modal h2 { margin: 0; font-size: 1.05rem; }
.modal .hint { font-size: .8rem; opacity: .65; margin: 0; }
.modal label { display: flex; flex-direction: column; gap: .2rem; font-size: .85rem; }
.modal input, .modal select { border: 1px solid rgba(127,127,127,.4); border-radius: .45rem; padding: .4rem .55rem; background: inherit; color: inherit; font: inherit; }
.modal .error { color: #b3261e; font-size: .8rem; margin: 0; }
.modal-actions { display: flex; justify-content: flex-end; gap: .5rem; }
.tabs { display: flex; gap: .2rem; margin-left: .5rem; }
.tab[data-active="true"] { background: #2b6cb0; color: #fff; opacity: 1; }
</style>
