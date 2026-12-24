<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";

import { chat, clearChat, handleEvent, loadHistory, addUserMessage } from "./chat";
import { initI18n, t } from "./i18n";
import { API_BASE, jsonRequest, request, setForbiddenHandler, setUnauthorizedHandler } from "./api";
import { SSEStream } from "./sse";
import brand from "../../images/icons/pagent.svg";
import SkillsView from "./SkillsView.vue";
import SettingsView from "./SettingsView.vue";
import LibraryView from "./LibraryView.vue";
import AutomationsView from "./AutomationsView.vue";
import ChatTurn from "./ChatTurn.vue";
import PSelect from "./pSelect.vue";
import PDialogHost from "./PDialogHost.vue";
import { confirmDialog, promptDialog } from "./dialog";
import UiIcon from "./UiIcon.vue";

interface Provider {
  index?: number;
  name?: string;
  base_url: string;
  model: string;
}

type Tab = "chat" | "files" | "skills" | "automations" | "settings";
const pages = [
  { id: "chat", label: "navChat" },
  { id: "files", label: "navFiles" },
  { id: "skills", label: "navSkills" },
  { id: "automations", label: "navAuto" },
  { id: "settings", label: "navSettings" },
] as const;
const suggestions = [
  { icon: "disk", text: "s1" },
  { icon: "files", text: "s2" },
  { icon: "search", text: "s3" },
  { icon: "automations", text: "s4" },
] as const;

const tab = ref<Tab>("chat");
const input = ref("");
const providers = ref<Provider[]>([]);
const activeIdx = ref(0);
const listEl = ref<HTMLElement | null>(null);
const composerEl = ref<HTMLTextAreaElement | null>(null);
const notConfigured = ref<boolean | null>(null);
const busySession = ref(false);
const sessionError = ref("");
const responsePending = ref("");
const uiValues = ref<Record<string, string>>({});
const stopping = ref(false);
const availableModels = ref<string[]>([]);
const currentModel = ref("");
const modelOptions = computed(() => availableModels.value.map((id) => {
  const provider = providers.value.find((item) => id === `pagent-${item.index ?? 0}/${item.model}`);
  const label = provider?.name && provider.name !== provider.model
    ? `${provider.name} · ${provider.model}`
    : provider?.model ?? id;
  return { value: id, label };
}));
const sessions = ref<{ id: string; path: string; title: string; current: boolean }[]>([]);
const settingsSection = ref("appearance");
let es: SSEStream | null = null;
let reconnect: number | undefined;
const pageTitle = computed(() => t(pages.find((page) => page.id === tab.value)!.label));
const activeSession = computed(() => sessions.value.find((session) => session.current));
const canSend = computed(() => chat.connected && notConfigured.value !== true && !chat.streaming && !busySession.value);
const chatEmpty = computed(() => !chat.messages.length && !chat.liveMessage && !chat.uiRequests.length);

function navigate(page: Tab, section = "appearance") {
  tab.value = page;
  if (page === "settings") settingsSection.value = section;
}

watch(tab, (page) => {
  if (page === "chat") void scrollBottom();
});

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
    if (saved?.fontSize) fontSize = Math.min(20, Math.max(12, Number(saved.fontSize) || 15));
  } catch {
    /* defaults */
  }
  applyUiPrefs(theme, fontSize);
}
restoreUiPrefs();

async function refreshConfigured() {
  try {
    const resp = await fetch(API_BASE + "/api/models");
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
  const fromConfig = providers.value
    .filter((p: Provider) => p.base_url && p.model)
    .map((p) => `pagent-${p.index ?? 0}/${p.model}`);
  // secondary: whatever the live session reports
  let fromPi: string[] = [];
  try {
    const resp = await fetch(API_BASE + "/api/chat/models");
    if (resp.ok) {
      const data = await resp.json();
      const list: any[] = Array.isArray(data) ? data : (data.models ?? []);
      fromPi = list
        .map((m) => (typeof m === "string" ? m : `${m.provider ?? ""}/${m.id ?? m.model ?? m.name ?? ""}`))
        .filter((s) => s.length > 1);
    }
  } catch { /* ignore */ }
  const merged = [...new Set([...fromPi, ...fromConfig])];
  availableModels.value = merged;
  if (!merged.includes(currentModel.value)) {
    // reflect the configured default (Settings → active provider)
    const act = providers.value.find((x) => (x.index ?? 0) === activeIdx.value);
    const def = act ? `pagent-${act.index ?? 0}/${act.model}` : "";
    currentModel.value = merged.includes(def) ? def : merged[0] ?? "";
  }
}

const policyMode = ref<"read-only" | "balanced" | "full">("balanced");
const POLICY_MODES = [
  { mode: "full", label: "modeAuto" },
  { mode: "balanced", label: "modeConfirm" },
  { mode: "read-only", label: "modeRO" },
] as const;
const MODE_HINT = computed(() => ({
  "full": t("hintFull"),
  "balanced": t("hintBalanced"),
  "read-only": t("hintRO"),
}));
async function loadPolicy() {
  try {
    const resp = await fetch(API_BASE + "/api/policy");
    if (!resp.ok) return;
    const p = await resp.json();
    if (p.preset) policyMode.value = p.preset;
  } catch { /* offline */ }
}
async function setPolicy(mode: "read-only" | "balanced" | "full") {
  if (policyMode.value === mode || savingPolicy.value) return;
  savingPolicy.value = true;
  try {
    await jsonRequest("/api/policy", "PUT", { preset: mode });
    policyMode.value = mode;
  } catch (e) {
    chat.providerError = (e as Error).message;
  } finally {
    savingPolicy.value = false;
  }
}

const savingPolicy = ref(false);
const switchingModel = ref(false);
async function switchModel(model: string) {
  if (!model || switchingModel.value) return;
  switchingModel.value = true;
  try {
    await jsonRequest("/api/chat/model", "POST", { model });
    currentModel.value = model;
  } catch (e) {
    chat.providerError = (e as Error).message;
  } finally {
    switchingModel.value = false;
  }
}

async function scrollBottom() {
  await nextTick();
  listEl.value?.scrollTo({ top: listEl.value.scrollHeight });
}

// ---- identity (authz Phase C: there is no pagent login — access is the
// TOS session itself. This layer only appears when the server answers 401
// (not logged into TOS / session expired) or 403 (not authorized).) ----
const authNeeded = ref(false); // 401: TOS session missing/expired
const authForbidden = ref(false); // 403: logged in but not authorized
const authUser = ref<{ name?: string; admin?: boolean } | null>(null);

async function checkAuth(): Promise<boolean> {
  authForbidden.value = false;
  try {
    const meta = await fetch(API_BASE + "/api/auth", { credentials: "include" }).then((r) => r.json());
    const probe = await fetch(API_BASE + "/api/chat/sessions", { credentials: "include" });
    if (probe.status === 403) {
      // logged into TOS but not authorized for this app (guide §8.9: 403
      // must stop all rendering, never fall back to the login flow)
      const body = await probe.json().catch(() => null);
      handleForbidden(body?.user ?? null);
      return false;
    }
    authNeeded.value = probe.status === 401;
    if (!authNeeded.value) authUser.value = meta.user ?? null;
    return !authNeeded.value;
  } catch {
    authNeeded.value = true; // offline: show the layer rather than a dead UI
    return false;
  }
}

function tosLoginUrl(): string {
  // the platform login page; when we are the top window, going there is the
  // documented 401 path. Inside the TOS desktop iframe we never navigate —
  // the desktop owns the session.
  return "/tos/?id=pagent#/";
}
const inIframe = window.self !== window.top;
function reloadPage(): void {
  window.location.reload();
}

function handleUnauthorized() {
  authNeeded.value = true;
  authForbidden.value = false;
}
function handleForbidden(user: { name?: string } | null) {
  authForbidden.value = true;
  authNeeded.value = false;
  authUser.value = user;
}
setUnauthorizedHandler(handleUnauthorized);
setForbiddenHandler(handleForbidden);

function connect() {
  window.clearTimeout(reconnect);
  es?.close();
  chat.connected = false;
  es = new SSEStream(API_BASE + "/api/chat/events", {
    onOpen: () => {
      chat.connected = true;
      void refreshAvailableModels();
      void loadSessions();
    },
    onError: (status) => {
      chat.connected = false;
      if (status === 401) {
        handleUnauthorized();
        return;
      }
      if (notConfigured.value !== true) {
        reconnect = window.setTimeout(connect, 4000);
      }
    },
    onMessage: (data) => {
      const list = listEl.value;
      const nearEnd = !list || list.scrollHeight - list.scrollTop - list.clientHeight < 80;
      const wasStreaming = chat.streaming;
      handleEvent(data);
      if (nearEnd) void scrollBottom();
      if (wasStreaming && !chat.streaming) void loadSessions();
    },
  });
  es.start();
}

async function send(preset?: string) {
  const text = (preset ?? input.value).trim();
  if (!text || !canSend.value) return;
  if (preset === undefined) input.value = "";
  chat.providerError = "";
  addUserMessage(text);
  const message = chat.messages.at(-1);
  chat.streaming = true;
  void scrollBottom();
  try {
    await jsonRequest("/api/chat/prompt", "POST", { message: text });
    // the first prompt spawns the child; fetch its model list for the picker
    if (!availableModels.value.length) window.setTimeout(() => void refreshAvailableModels(), 1500);
  } catch (e) {
    chat.providerError = (e as Error).message;
    chat.streaming = false;
    const index = message ? chat.messages.indexOf(message) : -1;
    if (index >= 0) chat.messages.splice(index, 1);
    if (!input.value) input.value = text;
    if (chat.providerError.includes("no chat model")) await refreshConfigured();
  }
}

function composerKeydown(event: KeyboardEvent) {
  if (event.shiftKey || event.altKey || event.ctrlKey || event.metaKey || event.isComposing || event.keyCode === 229) return;
  event.preventDefault();
  void send();
}

function autoGrow() {
  const el = composerEl.value;
  if (!el) return;
  el.style.height = "auto";
  if (el.value) el.style.height = Math.min(el.scrollHeight, 160) + "px";
}

watch([input, composerEl], autoGrow, { flush: "post" });

async function abort() {
  if (stopping.value) return;
  stopping.value = true;
  const ctrl = new AbortController();
  const timeout = window.setTimeout(() => ctrl.abort(), 4000);
  try {
    await request("/api/chat/abort", { method: "POST", signal: ctrl.signal });
    chat.streaming = false;
  } catch (e) {
    chat.providerError = (e as Error).message;
  } finally {
    window.clearTimeout(timeout);
    stopping.value = false;
  }
}

async function newChat() {
  if (notConfigured.value && !chat.messages.length) {
    navigate("chat");
    return;
  }
  await changeSession(async () => {
    await request("/api/chat/new", { method: "POST" });
    clearChat();
    input.value = "";
    navigate("chat");
  });
}

async function loadSessions() {
  try {
    const resp = await fetch(API_BASE + "/api/chat/sessions");
    if (resp.ok) sessions.value = await resp.json();
  } catch { /* ignore */ }
}

async function renameSession(s: { path: string; title: string }) {
  const name = await promptDialog({ title: t("renameTitle"), value: s.title, confirmLabel: t("save") });
  if (!name) return;
  await changeSession(async () => {
    await jsonRequest("/api/chat/session/rename", "POST", { path: s.path, name });
    if (activeSession.value?.path !== s.path) await showSession();
  });
}

async function deleteSession(s: { path: string; title: string; current: boolean }) {
  const ok = await confirmDialog({
    title: t("deleteTitle"),
    message: s.title,
    confirmLabel: t("deleteTitle"),
    danger: true,
  });
  if (!ok) return;
  await changeSession(async () => {
    await request("/api/chat/sessions?path=" + encodeURIComponent(s.path), { method: "DELETE" });
    if (s.current) {
      clearChat();
      input.value = "";
      await request("/api/chat/new", { method: "POST" });
    }
  });
}

async function switchSession(path: string) {
  if (activeSession.value?.path === path) {
    navigate("chat");
    return;
  }
  await changeSession(async () => {
    await jsonRequest("/api/chat/session/switch", "POST", { path });
    await showSession();
  });
}

async function showSession() {
  clearChat();
  input.value = "";
  await loadHistory();
  navigate("chat");
  void scrollBottom();
}

async function changeSession(action: () => Promise<void>) {
  if (busySession.value || chat.streaming) return;
  sessionError.value = "";
  busySession.value = true;
  try {
    await action();
  } catch (e) {
    sessionError.value = (e as Error).message;
  } finally {
    await loadSessions();
    busySession.value = false;
  }
}

async function answerUI(id: string, value: unknown, cancelled = false) {
  if (responsePending.value) return;
  responsePending.value = id;
  try {
    await jsonRequest("/api/chat/ui-response", "POST", { id, value, cancelled });
    chat.uiRequests = chat.uiRequests.filter((r) => r.id !== id);
    delete uiValues.value[id];
  } catch (e) {
    chat.providerError = (e as Error).message;
  } finally {
    responsePending.value = "";
  }
}

async function settingsChanged(section: string) {
  if (section === "policy") await loadPolicy();
  if (section !== "models") return;
  await refreshConfigured();
  currentModel.value = "";
  connect();
}

onMounted(async () => {
  void initI18n();
  void loadPolicy();
  if (!(await checkAuth())) return;
  await refreshConfigured();
  if (!notConfigured.value) await loadHistory();
  connect();
  void loadSessions();
  void scrollBottom();
});
onBeforeUnmount(() => {
  es?.close();
  window.clearTimeout(reconnect);
});
</script>

<template>
  <div class="app" :data-page="tab">
    <aside class="sidebar">
      <div class="side-head">
        <span class="brand-mark"><img :src="brand" width="24" height="24" alt="" /></span>
        <span class="logo">pagent</span>
      </div>
      <button class="new-chat" :disabled="busySession || chat.streaming" @click="newChat"><UiIcon name="plus" />{{ t("newChat") }}</button>
      <nav class="side-nav" :aria-label="t('workspaceNav')">
        <button v-for="page in pages.slice(0, -1)" :key="page.id" class="side-item" :aria-current="tab === page.id ? 'page' : undefined" @click="navigate(page.id)">
          <UiIcon :name="page.id" />{{ t(page.label) }}
        </button>
      </nav>
      <section class="side-sessions" :aria-label="t('conversations')">
        <h2 class="side-label">{{ t("conversations") }}</h2>
        <p v-if="!sessions.length" class="no-sessions">{{ t("noSessions") }}</p>
        <div v-for="s in sessions" :key="s.path" class="session-row">
          <button
            class="session" :aria-current="s.current && tab === 'chat' ? 'true' : undefined" :disabled="busySession || chat.streaming"
            @click="switchSession(s.path)" :title="s.title"
          ><UiIcon name="chat" /><span>{{ s.title }}</span></button>
          <button class="session-action" :title="t('renameTitle')" :aria-label="t('renameTitle') + ' · ' + s.title" :disabled="busySession || chat.streaming"
            @click="renameSession(s)"><UiIcon name="edit" /></button>
          <button class="session-action" :title="t('deleteTitle')" :aria-label="t('deleteTitle') + ' · ' + s.title" :disabled="busySession || chat.streaming"
            @click="deleteSession(s)"><UiIcon name="trash" /></button>
        </div>
      </section>
      <div class="side-foot">
        <button class="side-item" :aria-current="tab === 'settings' ? 'page' : undefined" @click="navigate('settings')">
          <UiIcon name="settings" />{{ t("navSettings") }}
        </button>
      </div>
    </aside>

    <main class="main">
      <header class="topbar">
        <UiIcon :name="tab" class="page-icon" />
        <h1>{{ pageTitle }}</h1>
        <span v-if="tab === 'chat' && activeSession" class="active-session" :title="activeSession.title">{{ activeSession.title }}</span>
        <div class="top-actions" v-if="tab === 'chat'">
          <PSelect v-if="availableModels.length" class="model-picker"
            :model-value="currentModel" :options="modelOptions"
            :aria-label="t('model')" :disabled="switchingModel || !chat.connected || chat.streaming || busySession"
            @update:model-value="switchModel"
          />
          <span class="conn" :data-on="chat.connected" role="status">{{ chat.connected ? t("online") : notConfigured === null ? t("connecting") : t("offline") }}</span>
        </div>
      </header>

      <div v-if="authNeeded" class="auth-layer" role="dialog" aria-modal="true">
        <div class="auth-card">
          <img :src="brand" alt="" class="auth-icon" />
          <h2>{{ t("needTosLogin") }}</h2>
          <p class="auth-hint">{{ inIframe ? t("needTosLoginIframe") : t("needTosLoginTop") }}</p>
          <div class="auth-actions">
            <button type="button" class="primary" @click="checkAuth()">{{ t("retryAuth") }}</button>
            <a v-if="!inIframe" class="ghost outline" :href="tosLoginUrl()">{{ t("goTosLogin") }}</a>
            <button type="button" class="ghost outline" @click="reloadPage()">{{ t("reloadPage") }}</button>
          </div>
        </div>
      </div>

      <div v-if="authForbidden" class="auth-layer" role="dialog" aria-modal="true">
        <div class="auth-card">
          <img :src="brand" alt="" class="auth-icon" />
          <h2>{{ t("notAuthorized") }}</h2>
          <p class="auth-hint">
            {{ authUser?.name ? t("notAuthorizedAs").replace("{name}", authUser.name) : t("notAuthorizedHint") }}
          </p>
          <div class="auth-actions">
            <button type="button" class="primary" @click="checkAuth()">{{ t("retryAuth") }}</button>
          </div>
        </div>
      </div>

      <PDialogHost />

      <div v-if="sessionError" class="notice session-error" data-error="true" role="alert">
        {{ sessionError }}
        <button class="icon-button" :aria-label="t('dismiss')" @click="sessionError = ''"><UiIcon name="close" /></button>
      </div>

      <SkillsView v-if="tab === 'skills'" />
      <AutomationsView v-else-if="tab === 'automations'" />
      <LibraryView v-else-if="tab === 'files'" />

      <SettingsView v-else-if="tab === 'settings'" :initial-section="settingsSection" @changed="settingsChanged" />

      <template v-else-if="tab === 'chat'">
        <div ref="listEl" class="list" :data-empty="chatEmpty">
          <div v-if="chatEmpty" class="empty">
            <div class="hero-mark"><img :src="brand" width="40" height="40" alt="" /></div>
            <h2>{{ t("emptyTitle") }}</h2>
            <p class="empty-tag">{{ t("emptyTag") }}</p>
            <div v-if="notConfigured === false" class="suggest-grid">
              <button v-for="item in suggestions" :key="item.text" class="suggest" :disabled="!canSend" @click="send(t(item.text))">
                <span class="suggest-icon"><UiIcon :name="item.icon" /></span>
                <span>{{ t(item.text) }}</span>
                <UiIcon class="suggest-arrow" name="forward" />
              </button>
            </div>
            <button v-else-if="notConfigured" class="primary" @click="navigate('settings', 'models')">
              <UiIcon name="model" />{{ t("configureModel") }}<UiIcon name="forward" />
            </button>
          </div>

          <ChatTurn v-for="(message, index) in chat.messages" :key="index" :message="message" />
          <ChatTurn v-if="chat.liveMessage" :message="chat.liveMessage" data-streaming="true" />

          <div v-for="r in chat.uiRequests" :key="r.id" class="confirm-card">
            <div class="confirm-title">{{ r.title }}</div>
            <div class="confirm-msg">{{ r.message }}</div>
            <form v-if="r.method === 'input'" class="confirm-input" :id="'confirm-' + r.id" @submit.prevent="answerUI(r.id, uiValues[r.id] ?? '')">
              <input v-model="uiValues[r.id]" class="field" :aria-label="r.title" :placeholder="r.placeholder" />
            </form>
            <div class="confirm-actions">
              <template v-if="r.method === 'confirm'">
                <button class="primary" :disabled="!!responsePending" @click="answerUI(r.id, true)">{{ t("allow") }}</button>
                <button class="ghost" :disabled="!!responsePending" @click="answerUI(r.id, false)">{{ t("deny") }}</button>
              </template>
              <template v-else-if="r.method === 'select'">
                <button v-for="opt in r.options ?? []" :key="opt" class="ghost outline" :disabled="!!responsePending" @click="answerUI(r.id, opt)">{{ opt }}</button>
              </template>
              <button v-else-if="r.method === 'input'" type="submit" :form="'confirm-' + r.id" class="primary" :disabled="!!responsePending">{{ t("send") }}</button>
              <button class="ghost" :disabled="!!responsePending" @click="answerUI(r.id, undefined, true)">{{ t("cancel") }}</button>
            </div>
          </div>

          <div v-if="chat.streaming" class="typing" role="status"><span></span><span></span><span></span><strong class="sr-only">{{ t("generating") }}</strong></div>
        </div>

        <div class="composer-wrap">
          <div v-if="chat.providerError" class="notice err-line" data-error="true" role="alert">
            <span>{{ chat.providerError }}</span>
            <button class="icon-button" :aria-label="t('dismiss')" @click="chat.providerError = ''"><UiIcon name="close" /></button>
          </div>
          <div class="composer">
            <textarea
              ref="composerEl" v-model="input"
              :disabled="!chat.connected || notConfigured === true"
              rows="1"
              :aria-label="t('composerHint')"
              :placeholder="t(notConfigured ? 'configureModel' : chat.connected ? 'composerHint' : 'waitingConnection')"
              @keydown.enter="composerKeydown"
            ></textarea>
            <button v-if="chat.streaming" class="primary send stop" :disabled="stopping" :aria-label="t('stop')" :title="t('stop')" @click="abort"><UiIcon name="stop" /></button>
            <button v-else class="primary send" :disabled="!input.trim() || !canSend" :aria-label="t('send')" :title="t('send')" @click="send()"><UiIcon name="send" /></button>
          </div>
          <div class="composer-footer">
            <div class="mode-bar" role="group" :aria-label="t('toolPolicy')">
              <UiIcon name="shield" />
              <button
                v-for="pm in POLICY_MODES" :key="pm.mode"
                class="mode-chip" :aria-pressed="policyMode === pm.mode"
                :title="MODE_HINT[pm.mode]" :disabled="savingPolicy"
                @click="setPolicy(pm.mode)"
              >{{ t(pm.label) }}</button>
            </div>
            <span class="mode-hint">{{ MODE_HINT[policyMode] }}</span>
          </div>
        </div>
      </template>
    </main>

  </div>
</template>

<style>
.app { display: flex; height: 100%; }
.sidebar {
  width: 16rem; flex: none; min-height: 0; padding: 1.15rem .8rem .8rem;
  display: flex; flex-direction: column; gap: .95rem;
  background: var(--nav-bg); color: var(--nav-text);
}
.sidebar :focus-visible { outline-color: var(--nav-accent); outline-offset: -2px; }
.side-head { display: flex; align-items: center; gap: .65rem; padding: .15rem .4rem .25rem; }
.brand-mark, .hero-mark, .avatar { display: grid; place-items: center; flex: none; }
.brand-mark { width: 2.25rem; height: 2.25rem; border-radius: .65rem; background: #d9ebff; }
.logo { font-size: 1.35rem; font-weight: 750; letter-spacing: -.045em; }
.new-chat {
  display: flex; align-items: center; gap: .65rem; width: 100%; min-height: 2.75rem;
  padding: .5rem .8rem; border-radius: .6rem; text-align: left;
  background: var(--nav-accent); color: #142820; font-weight: 700;
}
.new-chat:hover:not(:disabled) { background: #b6efd2; }
.side-nav { display: grid; gap: .15rem; }
.side-item {
  position: relative; display: flex; align-items: center; gap: .7rem; width: 100%; min-height: 2.65rem;
  padding: .45rem .75rem; border-radius: .55rem; text-align: left; color: var(--nav-dim); font-weight: 600;
}
.side-item:hover, .session-row:hover, .session-row:focus-within { background: var(--nav-hover); color: var(--nav-text); }
.side-item[aria-current="page"], .session-row:has(.session[aria-current]) { background: var(--nav-active); color: var(--nav-text); }
.side-item[aria-current="page"] > .ui-icon { color: var(--nav-accent); }
.side-sessions { flex: 1; min-height: 0; overflow: auto; border-top: 1px solid var(--nav-border); padding-top: .9rem; }
.side-label { margin: 0 0 .45rem .75rem; color: var(--nav-dim); font-size: .75rem; font-weight: 650; }
.no-sessions { margin: .4rem .75rem; color: var(--nav-dim); font-size: .8rem; }
.session-row { display: flex; align-items: center; border-radius: .55rem; color: var(--nav-dim); }
.session { display: flex; align-items: center; gap: .55rem; flex: 1; min-width: 0; min-height: 2.3rem; padding: .3rem .5rem; text-align: left; }
.session > span { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.session-action { flex: none; width: 1.9rem; min-height: 1.9rem; padding: 0; color: var(--nav-dim); border-radius: .4rem; }
.session-action:hover { color: var(--nav-text); background: var(--nav-active); }
.side-foot { padding-top: .55rem; border-top: 1px solid var(--nav-border); }

.main { flex: 1; display: flex; flex-direction: column; min-width: 0; min-height: 0; }
.topbar {
  display: flex; align-items: center; gap: .7rem; flex: none; min-height: 4.25rem;
  padding: .55rem var(--page-gutter); border-bottom: 1px solid var(--border); background: var(--bg);
}
.topbar h1 { margin: 0; font-size: 1.1rem; letter-spacing: -.02em; line-height: 1.25; }
.page-icon { color: var(--accent); font-size: 1.05rem; }
.active-session {
  min-width: 0; overflow: hidden; white-space: nowrap; text-overflow: ellipsis;
  padding-left: .7rem; border-left: 1px solid var(--border); color: var(--text-dim); font-size: .84rem;
}
.top-actions { display: flex; align-items: center; gap: .6rem; margin-left: auto; min-width: 0; }
.model-picker { min-width: 0; width: min(16rem, 32vw); font-size: .85rem; }
.conn {
  display: inline-flex; align-items: center; gap: .4rem; white-space: nowrap; flex: none;
  color: var(--text-dim); background: var(--bubble); border-radius: 999px; padding: .25rem .65rem; font-size: .76rem;
}
.conn::before { content: ""; width: .45rem; height: .45rem; border-radius: 50%; background: currentColor; }
.conn[data-on="true"] { color: var(--accent); background: var(--accent-soft); }
.session-error { margin: .65rem var(--page-gutter) 0; }
.list { flex: 1; min-height: 0; overflow-y: auto; display: flex; flex-direction: column; gap: 1.35rem; padding: 1.5rem var(--page-gutter); }
.list > * { width: 100%; min-width: 0; }
.list[data-empty="true"] { justify-content: safe center; }
.empty { padding-block: 1rem; }
.hero-mark {
  width: 4rem; height: 4rem; margin-bottom: 1.2rem; border-radius: 1.1rem;
  background: #d9ebff; border: 1px solid #b6d3f4;
}
.empty h2 { margin: 0; font-size: clamp(1.85rem, 4.6vw, 3.2rem); line-height: 1.15; letter-spacing: -.045em; }
.empty-tag { color: var(--text-dim); margin: .65rem 0 1.65rem; font-size: 1rem; }
.suggest-grid { display: grid; grid-template-columns: repeat(2, minmax(0, 1fr)); gap: .7rem; }
.suggest {
  display: flex; align-items: center; gap: .65rem; min-width: 0; min-height: 4rem;
  padding: .65rem .8rem; border: 1px solid var(--border); border-radius: var(--radius);
  background: var(--bg); text-align: left; font-weight: 600;
  transition: background .15s, border-color .15s;
}
.suggest:hover:not(:disabled) { border-color: var(--accent); background: var(--accent-soft); }
.suggest > span:nth-child(2) { overflow-wrap: anywhere; }
.suggest-icon { display: grid; place-items: center; flex: none; width: 2.15rem; height: 2.15rem; border-radius: .55rem; background: var(--accent-soft); color: var(--accent); }
.suggest-arrow { margin-left: auto; color: var(--text-dim); }
.turn { display: flex; flex-direction: column; }
.user-bubble {
  align-self: flex-end; max-width: 84%; padding: .65rem .95rem;
  background: var(--bubble-strong); border-radius: .85rem .85rem .25rem .85rem;
  white-space: pre-wrap; overflow-wrap: anywhere;
}
.assistant-row { display: flex; gap: .75rem; }
.avatar { width: 2rem; height: 2rem; border-radius: .6rem; background: #d9ebff; }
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
.tool-flow { margin: .2rem 0 .55rem; min-width: 0; }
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


.md > :first-child { margin-top: .2rem; }
.md img { max-width: 100%; height: auto; }
.md table { display: block; width: max-content; max-width: 100%; overflow: auto; }
.thinking { overflow-wrap: anywhere; }
.tool summary { flex-wrap: wrap; }
.tool summary::after { content: '›'; color: var(--text-dim); font-size: 1rem; line-height: 1; }
.tool[open] summary::after { transform: rotate(90deg); }
.tool-name { overflow-wrap: anywhere; min-width: 0; }
.confirm-msg { overflow-wrap: anywhere; }
.confirm-input .field { width: 100%; }
.confirm-actions { flex-wrap: wrap; }
.composer-wrap { flex: none; width: 100%; min-width: 0; padding: .55rem var(--page-gutter) .9rem; }
.err-line { margin-bottom: .55rem; max-height: 7rem; overflow: auto; }
.composer {
  display: flex; align-items: flex-end; gap: .6rem; padding: .55rem;
  border: 1px solid var(--border); border-radius: 1rem; background: var(--bg); box-shadow: var(--shadow);
}
.composer:focus-within { border-color: var(--accent); }
.composer textarea {
  flex: 1; min-width: 0; min-height: 2.55rem; max-height: 160px; padding: .55rem .45rem;
  border: 0; outline: none; resize: none; background: transparent; overflow-y: auto;
}
.composer textarea::placeholder { color: var(--text-dim); }
.send { width: 2.55rem; height: 2.55rem; flex: none; padding: 0; }
.send.stop { background: light-dark(#a83039, #a23a45); }
.composer-footer { display: flex; align-items: center; flex-wrap: wrap; gap: .4rem .7rem; margin-top: .55rem; }
.mode-bar { display: flex; align-items: center; gap: .1rem; background: var(--bg); color: var(--text-dim); border: 1px solid var(--border); border-radius: .6rem; padding: .18rem; }
.mode-bar > .ui-icon { margin: 0 .35rem; }
.mode-chip { font-size: .8rem; min-height: 1.85rem; padding: .15rem .48rem; border-radius: .4rem; white-space: nowrap; }
.mode-chip:hover { background: var(--bg-hover); }
.mode-chip[aria-pressed="true"] { color: var(--accent); background: var(--accent-soft); font-weight: 650; }
.mode-hint { color: var(--text-dim); font-size: .78rem; }


/* auth layer: shares the unified modal look (.p-modal tokens) */
.auth-layer {
  position: fixed; inset: 0; z-index: 60;
  background: rgb(8 14 12 / .55); backdrop-filter: blur(3px);
  display: flex; align-items: center; justify-content: center;
  animation: p-backdrop-in .16s ease-out;
}
.auth-card {
  background: var(--bg); color: var(--text);
  border: 1px solid var(--border); border-radius: var(--radius);
  box-shadow: 0 24px 64px #00000059, 0 4px 16px #0000002e;
  padding: 1.5rem 1.6rem; width: min(24rem, 92vw);
  display: flex; flex-direction: column; gap: .6rem;
  animation: p-modal-in .16s ease-out;
}
.auth-icon { width: 2.2rem; height: 2.2rem; border-radius: .6rem; background: var(--accent-soft); }
.auth-card h2 { margin: 0; font-size: 1.05rem; letter-spacing: -.02em; }
.auth-hint { margin: 0; font-size: .85rem; color: var(--text-dim); overflow-wrap: anywhere; }
.auth-actions { display: flex; flex-wrap: wrap; gap: .5rem; margin-top: .4rem; }
.auth-actions a { text-decoration: none; }

@media (max-width: 40rem) {
  .app[data-page="files"] { flex-direction: column; }
  .app[data-page="files"] .sidebar {
    flex-direction: row; width: 100%; padding: .45rem; gap: .15rem; overflow-x: auto;
  }
  .app[data-page="files"] :is(.side-head, .new-chat, .side-sessions) { display: none; }
  .app[data-page="files"] .side-nav { display: flex; flex: 1; }
  .app[data-page="files"] .side-item {
    flex-direction: column; gap: .15rem; padding: .3rem .55rem; font-size: .8rem;
    white-space: nowrap; justify-content: center;
  }
  .app[data-page="files"] .side-foot { padding: 0; border: 0; }
  .app[data-page="files"] .topbar { min-height: 3rem; }
}
</style>
