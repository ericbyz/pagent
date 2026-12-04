<script setup lang="ts">
import { computed, nextTick, ref, watch } from "vue";

import { jsonRequest, request } from "./api";
import { t } from "./i18n";
import UiIcon from "./UiIcon.vue";

interface Entry {
  name: string;
  is_dir: boolean;
  size: number;
  mtime: number;
}

interface SearchHit {
  path: string;
  score: number;
  text: string;
}

interface Preview {
  name: string;
  path: string;
  content: string;
  writable: boolean;
  loading: boolean;
  saving: boolean;
  error: string;
  saved: boolean;
}

const props = defineProps<{ workdir: string | null }>();
const emit = defineEmits<{ retryWorkspace: [] }>();
const listPath = ref("");
const entries = ref<Entry[]>([]);
const loading = ref(true);
const error = ref("");
const preview = ref<Preview | null>(null);
const creating = ref(false);
const newName = ref("");
const newNameEl = ref<HTMLInputElement | null>(null);
const fileInput = ref<HTMLInputElement | null>(null);
const mutation = ref<"" | "upload" | "create" | "remove">("");
const searchQ = ref("");
const searching = ref(false);
const searchHits = ref<SearchHit[] | null>(null);
const searchError = ref("");
let listingRequest = 0;

const TEXT_EXT = new Set([
  "txt", "md", "csv", "json", "log", "py", "go", "js", "ts", "yaml", "yml",
  "sh", "conf", "ini", "html", "css", "toml", "xml", "sql", "env", "service",
]);

const crumbs = computed(() => {
  const path = listPath.value.replaceAll("\\", "/");
  const parts = path.split("/").filter(Boolean);
  const drive = /^[A-Za-z]:/.test(path);
  let current = drive ? parts.shift() + "/" : "/";
  const result = [{ name: drive ? current : "NAS", path: current }];
  for (const part of parts) {
    current = join(current, part);
    result.push({ name: part, path: current });
  }
  return result;
});

function join(dir: string, name: string) {
  return dir.replace(/[\\/]$/, "") + "/" + name;
}

function isText(name: string) {
  return TEXT_EXT.has(name.split(".").pop()?.toLowerCase() ?? "");
}

function inWorkspace(path: string) {
  const dir = props.workdir?.replaceAll("\\", "/").replace(/\/$/, "");
  const normalized = path.replaceAll("\\", "/");
  return Boolean(props.workdir) && (normalized === dir || normalized.startsWith(dir + "/"));
}

function fmtSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 ** 2) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1024 ** 3) return `${(bytes / 1024 ** 2).toFixed(1)} MB`;
  return `${(bytes / 1024 ** 3).toFixed(1)} GB`;
}

function fmtTime(ms: number) {
  return ms ? new Date(ms).toLocaleString() : "—";
}

async function load(target = listPath.value, clearPreview = false) {
  const id = ++listingRequest;
  loading.value = true;
  error.value = "";
  try {
    const response = await jsonRequest("/api/fs/list", "POST", { path: target });
    const nextEntries = await response.json();
    if (id !== listingRequest) return;
    listPath.value = target;
    entries.value = nextEntries ?? [];
    if (clearPreview) {
      preview.value = null;
      searchHits.value = null;
      searchError.value = "";
      creating.value = false;
    }
  } catch (e) {
    if (id === listingRequest) error.value = (e as Error).message;
  } finally {
    if (id === listingRequest) loading.value = false;
  }
}

watch(() => props.workdir, (dir) => {
  if (dir && !listPath.value) void load(dir, true);
  else loading.value = dir === null;
}, { immediate: true });

async function runSearch() {
  const query = searchQ.value.trim();
  if (!query || searching.value) return;
  searching.value = true;
  searchError.value = "";
  preview.value = null;
  searchHits.value = null;
  try {
    const response = await request("/api/search?q=" + encodeURIComponent(query) + "&limit=20");
    searchHits.value = (await response.json()) ?? [];
  } catch (e) {
    searchError.value = (e as Error).message;
  } finally {
    searching.value = false;
  }
}

function enter(entry: Entry) {
  const path = join(listPath.value, entry.name);
  if (entry.is_dir) void load(path, true);
  else void openPreview(entry.name, path);
}

async function openPreview(name: string, path: string, fromSearch = false) {
  const text = fromSearch || isText(name);
  preview.value = { name, path, content: "", writable: false, loading: text, saving: false, error: "", saved: false };
  const item = preview.value;
  if (!text) return;
  try {
    const response = await request("/api/fs/read?path=" + encodeURIComponent(path));
    item.content = (await response.json()).content ?? "";
    item.writable = !fromSearch && inWorkspace(path);
  } catch (e) {
    item.error = (e as Error).message;
  } finally {
    item.loading = false;
  }
}

async function savePreview() {
  const item = preview.value;
  if (!item?.writable || item.saving) return;
  item.saving = true;
  item.saved = false;
  item.error = "";
  try {
    await jsonRequest("/api/fs/write", "POST", { path: item.path, content: item.content, overwrite: true });
    item.saved = true;
    await load();
  } catch (e) {
    item.error = (e as Error).message;
  } finally {
    item.saving = false;
  }
}

function downloadUrl(path: string) {
  return "/api/fs/download?path=" + encodeURIComponent(path);
}

async function updateDirectory(kind: Exclude<typeof mutation.value, "">, action: () => Promise<unknown>) {
  if (mutation.value) return false;
  mutation.value = kind;
  error.value = "";
  try {
    await action();
    await load();
    return true;
  } catch (e) {
    error.value = (e as Error).message;
    return false;
  } finally {
    mutation.value = "";
  }
}

function removeEntry(entry: Entry) {
  if (!confirm(`删除 ${entry.name}？`)) return;
  const path = join(listPath.value, entry.name);
  void updateDirectory("remove", () => jsonRequest("/api/fs/remove", "POST", { path }));
}

async function startCreate() {
  newName.value = "";
  creating.value = true;
  await nextTick();
  newNameEl.value?.focus();
}

async function createFile() {
  const name = newName.value.trim();
  if (!name) return;
  if (name === "." || name === ".." || /[\\/]/.test(name)) {
    error.value = "请输入单个文件名，文件名中不能包含路径分隔符。";
    return;
  }
  const path = join(listPath.value, name);
  const ok = await updateDirectory("create", () => jsonRequest("/api/fs/write", "POST", { path, content: "", overwrite: false }));
  if (ok) {
    creating.value = false;
    void openPreview(name, path);
  }
}

function onUploadChange(event: Event) {
  const input = event.target as HTMLInputElement;
  const file = input.files?.[0];
  input.value = "";
  if (!file) return;
  const form = new FormData();
  form.append("path", join(listPath.value, file.name));
  form.append("file", file);
  void updateDirectory("upload", () => request("/api/fs/upload", { method: "POST", body: form }));
}
</script>

<template>
  <div class="page-scroll">
    <div class="page-content file-page">
      <section class="search-panel surface" aria-labelledby="search-label">
        <h2 id="search-label" class="section-title">{{ t("semanticSearch") }}</h2>
        <form class="fb-search" @submit.prevent="runSearch">
          <div class="search-field">
            <UiIcon name="search" />
            <input v-model="searchQ" class="field" :aria-label="t('semanticSearch')" :placeholder="t('searchPlaceholder')" />
          </div>
          <button class="primary" :disabled="searching || !searchQ.trim()">{{ searching ? t("searching") : t("searchBtn") }}</button>
        </form>
      </section>
      <p v-if="searchError" class="notice" data-error="true" role="alert">{{ searchError }}</p>
      <p v-if="error" class="notice" data-error="true" role="alert">{{ error }}</p>

      <section v-if="preview" class="surface preview" :aria-label="preview.name">
        <div class="file-toolbar">
          <button class="ghost" @click="preview = null">← 返回</button>
          <h2 class="preview-name" :title="preview.path">{{ preview.name }}</h2>
          <a class="ghost" :href="downloadUrl(preview.path)" :aria-label="'下载 ' + preview.name" title="下载"><UiIcon name="download" /></a>
          <button v-if="preview.writable" class="primary" :disabled="preview.saving" @click="savePreview">{{ preview.saving ? "保存中…" : "保存" }}</button>
        </div>
        <p v-if="preview.error" class="notice" data-error="true" role="alert">{{ preview.error }}</p>
        <p v-else-if="preview.loading" class="empty-state" role="status">正在读取文件…</p>
        <textarea v-else-if="isText(preview.name) || searchHits" v-model="preview.content" class="field preview-text" :readonly="!preview.writable || preview.saving" :aria-label="preview.name" spellcheck="false" @input="preview.saved = false"></textarea>
        <p v-else class="empty-state">此格式仅支持下载。</p>
        <p v-if="preview.saved" class="notice" role="status">已保存</p>
      </section>

      <section v-else-if="searchHits" class="surface file-list" aria-labelledby="results-label">
        <div class="file-toolbar">
          <h2 id="results-label" class="section-title">{{ t("searchResults") }} <span class="status-tag">{{ searchHits.length }}</span></h2>
          <button class="ghost" @click="searchHits = null">{{ t("clear") }}</button>
        </div>
        <p v-if="!searchHits.length" class="empty-state"><UiIcon name="search" />{{ t("noMatch") }}</p>
        <button v-for="(hit, index) in searchHits" :key="index" class="hit" @click="openPreview(hit.path.split(/[\\/]/).pop() || hit.path, hit.path, true)">
          <UiIcon name="file" />
          <span class="hit-main"><strong>{{ hit.path }}</strong><span>{{ hit.text }}</span></span>
          <span class="status-tag" :title="t('relevance')">{{ (hit.score * 100).toFixed(0) }}%</span>
        </button>
      </section>

      <section v-else class="surface file-list" :aria-label="t('navFiles')" :aria-busy="loading">
        <div class="file-toolbar">
          <nav class="crumbs" :aria-label="t('folderPath')">
            <UiIcon name="files" />
            <template v-for="(crumb, index) in crumbs" :key="crumb.path">
              <span v-if="index" aria-hidden="true">/</span>
              <button class="crumb" :aria-current="index === crumbs.length - 1 ? 'location' : undefined" :disabled="!!mutation" @click="load(crumb.path, true)">{{ crumb.name }}</button>
            </template>
          </nav>
          <div class="file-actions">
            <button class="icon-button outline" :aria-label="t('refresh')" :title="t('refresh')" :disabled="loading || !!mutation" @click="listPath ? load() : props.workdir ? load(props.workdir) : emit('retryWorkspace')"><UiIcon name="refresh" /></button>
            <input ref="fileInput" type="file" hidden @change="onUploadChange" />
            <button class="ghost outline" :disabled="loading || !!mutation || !listPath" @click="fileInput?.click()"><UiIcon name="upload" />{{ mutation === "upload" ? t("uploading") : t("upload") }}</button>
            <button class="primary" :disabled="loading || !!mutation || !listPath" @click="startCreate"><UiIcon name="plus" />{{ t("newFile") }}</button>
          </div>
        </div>

        <form v-if="creating" class="create-row" @submit.prevent="createFile">
          <input ref="newNameEl" v-model="newName" class="field" aria-label="新文件名" placeholder="文件名，如 notes.md" @keydown.esc="creating = false" />
          <button class="primary" :disabled="!newName.trim() || !!mutation">{{ mutation === "create" ? "创建中…" : "创建" }}</button>
          <button type="button" class="ghost" :disabled="!!mutation" @click="creating = false">{{ t("cancel") }}</button>
        </form>
        <p v-if="loading" class="empty-state" role="status">正在读取目录…</p>
        <p v-else-if="!props.workdir" class="empty-state">工作目录暂不可用，请刷新重试。</p>
        <p v-else-if="!entries.length && !error" class="empty-state"><UiIcon name="files" />此目录为空</p>
        <table v-else-if="entries.length" class="files-table">
          <thead><tr><th scope="col">{{ t("colName") }}</th><th scope="col">{{ t("colSize") }}</th><th scope="col">{{ t("colMtime") }}</th><th scope="col"><span class="sr-only">文件操作</span></th></tr></thead>
          <tbody>
            <tr v-for="entry in entries" :key="entry.name">
              <td>
                <button class="file-name" :disabled="!!mutation" @click="enter(entry)">
                  <UiIcon :name="entry.is_dir ? 'files' : 'file'" />
                  <span>{{ entry.name }}</span>
                </button>
              </td>
              <td>{{ entry.is_dir ? "—" : fmtSize(entry.size) }}</td>
              <td>{{ fmtTime(entry.mtime) }}</td>
              <td><div class="file-actions">
                <a v-if="!entry.is_dir" class="icon-button" :href="downloadUrl(join(listPath, entry.name))" :aria-label="'下载 ' + entry.name" title="下载"><UiIcon name="download" /></a>
                <button class="icon-button danger-text" :disabled="!!mutation" :aria-label="'删除 ' + entry.name" title="删除" @click="removeEntry(entry)"><UiIcon name="trash" /></button>
              </div></td>
            </tr>
          </tbody>
        </table>
      </section>
    </div>
  </div>
</template>

<style scoped>
.file-page { display: grid; align-content: start; gap: 1rem; }
.search-panel { padding: 1rem 1.1rem; }
.fb-search { display: flex; gap: .55rem; margin-top: .65rem; }
.search-field { flex: 1; min-width: 0; position: relative; }
.search-field .ui-icon { position: absolute; top: 50%; left: .65rem; transform: translateY(-50%); color: var(--text-dim); pointer-events: none; }
.search-field .field { width: 100%; padding-left: 2.25rem; }
.file-toolbar { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: .65rem; padding: .8rem 1rem; }
.crumbs, .file-actions { display: flex; align-items: center; flex-wrap: wrap; gap: .3rem; }
.crumbs { min-width: 0; color: var(--text-dim); }
.crumbs > .ui-icon { color: var(--accent); margin-right: .15rem; }
.crumb { padding: .35rem; border-radius: .35rem; color: var(--accent); text-align: left; overflow-wrap: anywhere; }
.crumb:hover { background: var(--bg-hover); }
.crumb[aria-current="location"] { color: var(--text); font-weight: 650; }
.file-list { min-width: 0; overflow: hidden; }
.files-table { table-layout: fixed; width: 100%; border-collapse: collapse; }
.files-table th, .files-table td { padding: .45rem .7rem; border-top: 1px solid var(--border); text-align: left; }
.files-table th { background: var(--bg-side); color: var(--text-dim); font-size: .78rem; }
.files-table th:nth-child(2) { width: 6rem; }
.files-table th:nth-child(3) { width: 11rem; }
.files-table th:last-child { width: 6.6rem; }
.files-table td:nth-child(2), .files-table td:nth-child(3) { color: var(--text-dim); font-size: .84rem; font-variant-numeric: tabular-nums; }
.files-table .file-actions { flex-wrap: nowrap; justify-content: flex-end; }
.files-table tbody tr:hover { background: var(--canvas); }
.file-name { display: flex; align-items: center; min-height: 2.4rem; width: 100%; gap: .55rem; text-align: left; border-radius: .45rem; padding: .4rem .3rem; }
.file-name .ui-icon { color: var(--accent); }
.file-name span { min-width: 0; overflow-wrap: anywhere; }
.ghost[href], .icon-button[href] { text-decoration: none; }
.create-row { display: flex; flex-wrap: wrap; gap: .45rem; padding: .8rem 1rem; background: var(--bg-side); }
.create-row .field { flex: 1; }
.hit { display: flex; align-items: center; width: 100%; gap: .7rem; padding: .7rem 1rem; text-align: left; border-top: 1px solid var(--border); }
.hit:hover { background: var(--canvas); }
.hit > .ui-icon { color: var(--accent); }
.hit-main { flex: 1; min-width: 0; display: grid; gap: .15rem; }
.hit-main > * { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
.hit-main > span { color: var(--text-dim); font-size: .85rem; }
.preview { padding: 0 .9rem .9rem; min-width: 0; }
.preview .file-toolbar { padding-inline: 0; }
.preview-name { flex: 1; min-width: 4rem; margin: 0; font-size: 1rem; overflow-wrap: anywhere; }
.preview-text { display: block; width: 100%; min-height: 16rem; height: clamp(16rem, 42vh, 36rem); resize: vertical; font: .9rem/1.55 var(--mono); background: var(--canvas); }
.preview .notice { margin-top: .65rem; }
</style>
