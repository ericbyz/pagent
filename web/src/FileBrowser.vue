<script setup lang="ts">
import { computed, onMounted, ref } from "vue";

import { t } from "./i18n";

interface Entry {
  name: string;
  is_dir: boolean;
  size: number;
  mtime: number;
}

const props = defineProps<{ workdir: string }>();

const path = ref(props.workdir);
const entries = ref<Entry[]>([]);
const loading = ref(false);
const error = ref("");
const preview = ref<{ name: string; path: string; content: string; writable: boolean; saving: boolean } | null>(null);
const previewError = ref("");
const creating = ref(false);
const newName = ref("");
const uploading = ref(false);
const uploadTarget = ref("");
const fileInput = ref<HTMLInputElement | null>(null);

interface SearchHit {
  path: string;
  score: number;
  text: string;
  mtime: number;
}

const searchQ = ref("");
const searching = ref(false);
const searchHits = ref<SearchHit[] | null>(null);
const searchError = ref("");

async function runSearch() {
  const q = searchQ.value.trim();
  if (!q) { searchHits.value = null; return; }
  searching.value = true;
  searchError.value = "";
  try {
    const resp = await fetch("/api/search?q=" + encodeURIComponent(q) + "&limit=20");
    const body = await resp.json().catch(() => ({}));
    if (!resp.ok) {
      searchError.value = body.error ?? ("HTTP " + resp.status);
      searchHits.value = null;
    } else {
      searchHits.value = body;
    }
  } catch (e) {
    searchError.value = String(e);
  } finally {
    searching.value = false;
  }
}

function openHit(h: SearchHit) {
  const name = h.path.split("/").pop() ?? h.path;
  preview.value = { name, path: h.path, content: "", writable: false, saving: false };
  previewError.value = "";
  fetch("/api/fs/read?path=" + encodeURIComponent(h.path))
    .then(async (resp) => {
      const body = await resp.json().catch(() => ({}));
      if (!resp.ok) { previewError.value = body.error ?? ("HTTP " + resp.status); return; }
      if (preview.value && preview.value.path === h.path) preview.value.content = body.content ?? "";
    });
}

function onUploadChange(e: Event) {
  const input = e.target as HTMLInputElement;
  const f = input.files?.[0];
  input.value = "";
  if (f) uploadFile(f);
}

const TEXT_EXT = new Set([
  "txt", "md", "csv", "json", "log", "py", "go", "js", "ts", "yaml", "yml",
  "sh", "conf", "ini", "html", "css", "toml", "xml", "sql", "env", "service",
]);

const crumbs = computed(() => {
  const parts = path.value.split("/").filter(Boolean);
  const out: { name: string; path: string }[] = [{ name: t("navFiles").includes("文件") ? "🖥️ NAS" : "🖥️ NAS", path: "/" }];
  let acc = "";
  for (const p of parts) {
    acc += "/" + p;
    out.push({ name: p, path: acc });
  }
  return out;
});

function fmtSize(n: number): string {
  if (n < 1024) return `${n} B`;
  if (n < 1024 ** 2) return `${(n / 1024).toFixed(1)} KB`;
  if (n < 1024 ** 3) return `${(n / 1024 ** 2).toFixed(1)} MB`;
  return `${(n / 1024 ** 3).toFixed(1)} GB`;
}

function fmtTime(ms: number): string {
  if (!ms) return "—";
  return new Date(ms).toLocaleString();
}

function isText(name: string): boolean {
  const ext = name.split(".").pop()?.toLowerCase() ?? "";
  return TEXT_EXT.has(ext);
}

function join(dir: string, name: string): string {
  return dir.replace(/\/$/, "") + "/" + name;
}

async function load() {
  loading.value = true;
  error.value = "";
  try {
    const resp = await fetch("/api/fs/list", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ path: path.value }),
    });
    if (!resp.ok) {
      const j = await resp.json().catch(() => ({}));
      error.value = j.error ?? `HTTP ${resp.status}`;
      entries.value = [];
      return;
    }
    entries.value = await resp.json();
  } catch (e) {
    error.value = String(e);
  } finally {
    loading.value = false;
  }
}

function enter(e: Entry) {
  if (e.is_dir) {
    preview.value = null;
    path.value = join(path.value, e.name);
    load();
  } else {
    openPreview(e);
  }
}

async function openPreview(e: Entry) {
  const p = join(path.value, e.name);
  previewError.value = "";
  if (!isText(e.name)) {
    preview.value = { name: e.name, path: p, content: "", writable: false, saving: false };
    previewError.value = "该类型不支持文本预览，可直接下载。";
    return;
  }
  const resp = await fetch("/api/fs/read?path=" + encodeURIComponent(p));
  const body = await resp.json().catch(() => ({}));
  if (!resp.ok) {
    preview.value = { name: e.name, path: p, content: "", writable: false, saving: false };
    previewError.value = body.error ?? `HTTP ${resp.status}`;
    return;
  }
  preview.value = {
    name: e.name,
    path: p,
    content: body.content ?? "",
    writable: p.startsWith(props.workdir),
    saving: false,
  };
}

async function savePreview() {
  if (!preview.value) return;
  preview.value.saving = true;
  const resp = await fetch("/api/fs/write", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ path: preview.value.path, content: preview.value.content, overwrite: true }),
  });
  if (!resp.ok) {
    const j = await resp.json().catch(() => ({}));
    previewError.value = j.error ?? `HTTP ${resp.status}`;
  } else {
    previewError.value = "";
  }
  preview.value.saving = false;
  load();
}

function download(e: Entry) {
  const p = join(path.value, e.name);
  window.open("/api/fs/download?path=" + encodeURIComponent(p), "_blank");
}

async function removeEntry(e: Entry) {
  if (!confirm(`删除 ${e.name}？`)) return;
  const p = join(path.value, e.name);
  const resp = await fetch("/api/fs/remove", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ path: p }),
  });
  if (!resp.ok) {
    const j = await resp.json().catch(() => ({}));
    error.value = j.error ?? `HTTP ${resp.status}`;
    return;
  }
  load();
}

function startCreate() {
  newName.value = "";
  creating.value = true;
}

async function createFile() {
  const name = newName.value.trim();
  if (!name) return;
  creating.value = false;
  const p = join(path.value, name);
  const resp = await fetch("/api/fs/write", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ path: p, content: "", overwrite: false }),
  });
  if (!resp.ok) {
    const j = await resp.json().catch(() => ({}));
    error.value = j.error ?? `HTTP ${resp.status}`;
    return;
  }
  await load();
  openPreview({ name, is_dir: false, size: 0, mtime: Date.now() });
}

async function uploadFile(f: File) {
  uploading.value = true;
  error.value = "";
  const form = new FormData();
  form.append("path", join(path.value, f.name));
  form.append("file", f);
  const resp = await fetch("/api/fs/upload", { method: "POST", body: form });
  if (!resp.ok) {
    const j = await resp.json().catch(() => ({}));
    error.value = j.error ?? `HTTP ${resp.status}`;
  } else {
    load();
  }
  uploading.value = false;
}

onMounted(load);
</script>

<template>
  <div class="fb">
    <div class="fb-toolbar">
      <nav class="crumbs">
        <template v-for="(c, i) in crumbs" :key="c.path">
          <span v-if="i > 0" class="crumb-sep">/</span>
          <button class="crumb" :data-last="i === crumbs.length - 1" @click="path = c.path; load()">{{ c.name }}</button>
        </template>
      </nav>
      <div class="fb-actions">
        <button class="ghost" @click="startCreate">{{ t("newFile") }}</button>
        <label class="ghost upload-btn">
          {{ uploading ? t("uploading") : t("upload") }}
          <input ref="fileInput" type="file" hidden @change="onUploadChange" />
        </label>
        <button class="ghost" @click="load">⟳</button>
      </div>
    </div>

    <div class="fb-search">
      <input
        v-model="searchQ" class="s-input" :placeholder="t('searchPlaceholder')"
        @keydown.enter="runSearch"
      />
      <button class="primary" :disabled="searching || !searchQ.trim()" @click="runSearch">
        {{ searching ? t("searching") : t("searchBtn") }}
      </button>
      <button v-if="searchHits" class="ghost" @click="searchHits = null">{{ t("clear") }}</button>
    </div>
    <p v-if="searchError" class="fb-error">{{ searchError }}</p>

    <div v-if="searchHits" class="fb-list">
      <p v-if="!searchHits.length" class="fb-error">{{ t("noMatch") }}</p>
      <div v-for="h in searchHits" :key="h.path + h.score" class="fb-row search-hit" @click="openHit(h)">
        <div class="hit-main">
          <div class="hit-path">{{ h.path }}</div>
          <div class="hit-snip">{{ h.text.slice(0, 160).replace(/\s+/g, " ") }}</div>
        </div>
        <span class="hit-score">{{ (h.score * 100).toFixed(0) }}%</span>
      </div>
    </div>

    <div v-if="creating" class="create-row">
      <input v-model="newName" class="s-input" placeholder="新文件名，如 notes.md" @keydown.enter="createFile" />
      <button class="primary" @click="createFile">创建</button>
      <button class="ghost" @click="creating = false">取消</button>
    </div>

    <p v-if="error" class="fb-error">{{ error }}</p>

    <div class="fb-list" v-if="!preview && !searchHits">
      <div class="fb-head">
        <span>{{ t("colName") }}</span><span>{{ t("colSize") }}</span><span>{{ t("colMtime") }}</span><span></span>
      </div>
      <div v-for="e in entries" :key="e.name" class="fb-row" @dblclick="enter(e)">
        <button class="fb-name" @click="enter(e)">
          <span class="fb-icon">{{ e.is_dir ? "📁" : isText(e.name) ? "📄" : "🗜️" }}</span>
          {{ e.name }}
        </button>
        <span class="fb-size">{{ e.is_dir ? "—" : fmtSize(e.size) }}</span>
        <span class="fb-time">{{ fmtTime(e.mtime) }}</span>
        <span class="fb-ops">
          <button v-if="!e.is_dir" class="ghost" @click.stop="download(e)">下载</button>
          <button class="ghost danger-text" @click.stop="removeEntry(e)">删除</button>
        </span>
      </div>
      <p v-if="entries.length === 0 && !loading" class="fb-empty">空目录</p>
    </div>

    <div v-if="preview" class="preview">
      <div class="preview-head">
        <button class="ghost" @click="preview = null">← 返回</button>
        <span class="preview-name">{{ preview.name }}</span>
        <button v-if="preview.writable && isText(preview.name)" class="primary" :disabled="preview.saving" @click="savePreview">
          {{ preview.saving ? "保存中…" : "保存" }}
        </button>
      </div>
      <p v-if="previewError" class="fb-error">{{ previewError }}</p>
      <textarea
        v-if="isText(preview.name)"
        v-model="preview.content"
        class="preview-text"
        :readonly="!preview.writable"
        spellcheck="false"
      ></textarea>
    </div>
  </div>
</template>

<style scoped>
.fb { flex: 1; display: flex; flex-direction: column; min-height: 0; gap: .6rem; }
.fb-search { display: flex; gap: .5rem; margin: .6rem 0; }
.fb-search .s-input { flex: 1; }
.hit-main { flex: 1; min-width: 0; text-align: left; }
.hit-path { font-weight: 600; font-size: .9rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.hit-snip { color: var(--muted); font-size: .82rem; margin-top: .15rem; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.hit-score { color: var(--accent); font-size: .8rem; font-weight: 600; }
.fb-toolbar { display: flex; align-items: center; justify-content: space-between; gap: .8rem; flex-wrap: wrap; }
.crumbs { display: flex; align-items: center; gap: .2rem; flex-wrap: wrap; font-size: .9rem; }
.crumb { padding: .15rem .4rem; border-radius: .4rem; color: var(--accent); }
.crumb:hover { background: var(--bg-hover); }
.crumb[data-last="true"] { color: var(--text); font-weight: 600; }
.crumb-sep { color: var(--text-dim); }
.fb-actions { display: flex; gap: .4rem; align-items: center; }
.upload-btn { cursor: pointer; }
.upload-btn:hover { background: var(--bg-hover); }
.create-row { display: flex; gap: .5rem; align-items: center; }
.s-input { border: 1px solid var(--border); border-radius: .5rem; background: var(--bg-side); color: inherit; font: inherit; padding: .35rem .6rem; }
.primary { background: var(--accent); color: #fff; border-radius: .5rem; padding: .35rem .9rem; }
.fb-error { color: var(--danger); font-size: .85rem; margin: 0; padding: .3rem 0; }
.fb-list { flex: 1; overflow-y: auto; border: 1px solid var(--border); border-radius: .7rem; }
.fb-head, .fb-row {
  display: grid;
  grid-template-columns: 1fr 6rem 11rem 8.5rem;
  gap: .6rem; align-items: center;
  padding: .45rem .8rem;
}
.fb-head {
  font-size: .75rem; color: var(--text-dim);
  border-bottom: 1px solid var(--border);
  text-transform: uppercase; letter-spacing: .05em;
}
.fb-row { border-bottom: 1px solid color-mix(in srgb, var(--border) 50%, transparent); }
.fb-row:hover { background: var(--bg-hover); }
.fb-name {
  text-align: left; display: flex; align-items: center; gap: .45rem;
  min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap;
  font-size: .92rem;
}
.fb-icon { flex-shrink: 0; }
.fb-size, .fb-time { font-size: .8rem; color: var(--text-dim); }
.fb-ops { display: flex; gap: .3rem; justify-content: flex-end; opacity: 0; transition: opacity .12s; }
.fb-row:hover .fb-ops { opacity: 1; }
.danger-text { color: var(--danger); }
.fb-empty { text-align: center; padding: 2.5rem; opacity: .5; }
.preview { flex: 1; display: flex; flex-direction: column; min-height: 0; gap: .5rem; }
.preview-head { display: flex; align-items: center; gap: .7rem; }
.preview-name { font-weight: 600; flex: 1; overflow: hidden; text-overflow: ellipsis; }
.preview-text {
  flex: 1; min-height: 0;
  border: 1px solid var(--border); border-radius: .7rem;
  background: var(--bubble); color: inherit;
  font-family: ui-monospace, "Cascadia Code", Consolas, monospace;
  font-size: .85rem; line-height: 1.5;
  padding: .8rem 1rem; resize: none; outline: none;
}
.preview-text:focus { border-color: var(--accent); }
</style>
