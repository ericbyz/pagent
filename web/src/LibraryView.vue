<script setup lang="ts">
import { computed, onMounted, ref } from "vue";

import { request } from "./api";
import { t } from "./i18n";
import UiIcon from "./UiIcon.vue";

interface Share {
  name: string;
  path: string;
  encrypted: boolean;
  hidden: boolean;
  selected: boolean;
}

interface FileRow {
  path: string;
  name: string;
  kind: string;
  size: number;
  mtime: number;
}

interface Hit {
  path: string;
  score: number;
  text: string;
  mtime: number;
}

type Kind = "" | "document" | "audio" | "video" | "image";

const shares = ref<Share[]>([]);
const tosReady = ref<boolean | null>(null); // null = loading
const selected = ref<Set<string>>(new Set());
const savingRoots = ref(false);
const rootsError = ref("");

const files = ref<FileRow[]>([]);
const counts = ref<Record<string, number>>({});
const total = ref(0);
const page = ref(1);
const pageSize = 100;
const roots = ref<string[]>([]);
const listError = ref("");
const listLoading = ref(false);
const kind = ref<Kind>("");
const nameFilter = ref("");
let filterTimer = 0;

const pageCount = computed(() => Math.max(1, Math.ceil(total.value / pageSize)));

const searchQ = ref("");
const searching = ref(false);
const hits = ref<Hit[] | null>(null);
const searchError = ref("");

const status = ref<{ chunks: number; running: boolean; model_configured: boolean } | null>(null);
const reindexing = ref(false);
const preview = ref<FileRow | null>(null);
const previewText = ref("");
const previewLoading = ref(false);
const previewError = ref("");

const KINDS: { id: Kind; label: string }[] = [
  { id: "", label: "libKindAll" },
  { id: "document", label: "libKindDocument" },
  { id: "audio", label: "libKindAudio" },
  { id: "video", label: "libKindVideo" },
  { id: "image", label: "libKindImage" },
];

const filteredFiles = computed(() => files.value); // filtering is server-side (paginated)

function kindIcon(kind: string) {
  switch (kind) {
    case "audio": return "audio";
    case "video": return "video";
    case "image": return "image";
    default: return "file";
  }
}

function fmtSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  if (bytes < 1024 ** 2) return `${(bytes / 1024).toFixed(1)} KB`;
  if (bytes < 1024 ** 3) return `${(bytes / 1024 ** 2).toFixed(1)} MB`;
  return `${(bytes / 1024 ** 3).toFixed(1)} GB`;
}

function fmtTime(sec: number) {
  return sec ? new Date(sec * 1000).toLocaleString() : "—";
}

function downloadUrl(path: string) {
  return "/api/fs/download?path=" + encodeURIComponent(path);
}

async function loadRoots() {
  tosReady.value = null;
  try {
    const resp = await fetch("/api/library/roots");
    const data = await resp.json();
    shares.value = data.shares ?? [];
    tosReady.value = Boolean(data.configured);
    selected.value = new Set(shares.value.filter((s: Share) => s.selected).map((s: Share) => s.path));
  } catch {
    tosReady.value = false;
    shares.value = [];
  }
}

async function saveRoots() {
  if (savingRoots.value) return;
  savingRoots.value = true;
  rootsError.value = "";
  try {
    await request("/api/library/roots", {
      method: "PUT",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ paths: [...selected.value] }),
    });
    showPicker.value = false;
    void loadStatus();
    void loadFiles();
  } catch (e) {
    rootsError.value = (e as Error).message;
  } finally {
    savingRoots.value = false;
  }
}

const showPicker = ref(false);

async function loadFiles() {
  listLoading.value = true;
  listError.value = "";
  try {
    const offset = (page.value - 1) * pageSize;
    const qs = new URLSearchParams({
      kind: kind.value, limit: String(pageSize), offset: String(offset),
    });
    if (nameFilter.value.trim()) qs.set("q", nameFilter.value.trim());
    const resp = await request(`/api/library?${qs}`);
    const data = await resp.json();
    files.value = data.files ?? [];
    counts.value = data.counts ?? {};
    total.value = data.total ?? files.value.length;
    roots.value = data.roots ?? [];
    if (data.last_error) listError.value = data.last_error;
    if (files.value.length === 0 && page.value > 1) {
      page.value = Math.max(1, pageCount.value); // shrank below this page
      void loadFiles();
    }
  } catch (e) {
    listError.value = (e as Error).message;
  } finally {
    listLoading.value = false;
  }
}

function gotoPage(p: number) {
  if (p < 1 || p > pageCount.value || p === page.value) return;
  page.value = p;
  void loadFiles();
}

function onFilterInput() {
  window.clearTimeout(filterTimer);
  filterTimer = window.setTimeout(() => {
    page.value = 1;
    void loadFiles();
  }, 300);
}

async function loadStatus() {
  try {
    const resp = await fetch("/api/search/status");
    status.value = await resp.json();
  } catch { /* offline */ }
}

async function runSearch() {
  const query = searchQ.value.trim();
  if (!query || searching.value) return;
  searching.value = true;
  searchError.value = "";
  preview.value = null;
  hits.value = null;
  try {
    const resp = await request("/api/search?q=" + encodeURIComponent(query) + "&limit=20");
    hits.value = (await resp.json()) ?? [];
  } catch (e) {
    searchError.value = (e as Error).message;
  } finally {
    searching.value = false;
  }
}

async function reindex() {
  if (reindexing.value) return;
  reindexing.value = true;
  try {
    await request("/api/search/reindex", { method: "POST" });
  } catch (e) {
    listError.value = (e as Error).message;
  } finally {
    reindexing.value = false;
    void loadStatus();
  }
}

async function openPreview(row: FileRow) {
  preview.value = row;
  previewText.value = "";
  previewError.value = "";
  const isText = row.kind === "document" && !row.name.toLowerCase().endsWith(".pdf");
  if (!isText) {
    previewError.value = t("libPreviewFail");
    return;
  }
  previewLoading.value = true;
  try {
    const resp = await request("/api/fs/read?path=" + encodeURIComponent(row.path));
    previewText.value = (await resp.json()).content ?? "";
  } catch (e) {
    previewError.value = (e as Error).message;
  } finally {
    previewLoading.value = false;
  }
}

function onKindChange(next: Kind) {
  kind.value = next;
  page.value = 1;
  void loadFiles();
}

onMounted(() => {
  void loadRoots();
  void loadFiles();
  void loadStatus();
});
</script>

<template>
  <div class="page-scroll">
    <div class="page-content library-page">
      <!-- search + status -->
      <section class="surface search-panel" :aria-label="t('semanticSearch')">
        <form class="lib-search" @submit.prevent="runSearch">
          <div class="search-field">
            <UiIcon name="search" />
            <input v-model="searchQ" class="field" :aria-label="t('semanticSearch')" :placeholder="t('searchPlaceholder')" />
          </div>
          <button class="primary" :disabled="searching || !searchQ.trim()">{{ searching ? t("searching") : t("searchBtn") }}</button>
        </form>
        <div class="lib-status">
          <span class="status-chip" :data-ok="status?.model_configured ? 'true' : 'false'" :title="status?.model_configured ? '' : t('libModelHint')">
            <UiIcon name="model" />{{ status?.model_configured ? t("libModelIndexed") : t("libModelMissing") }}
          </span>
          <span v-if="status" class="status-chip"><UiIcon name="layers" />{{ status.chunks }} {{ t("libChunks") }}</span>
          <span class="status-chip" :title="roots.join('\n')"><UiIcon name="files" />{{ roots.length }} {{ t("libFolders") }}</span>
          <button class="ghost" :disabled="reindexing || status?.running" @click="reindex">
            <UiIcon name="refresh" />{{ status?.running || reindexing ? t("libScanning") : t("libScanNow") }}
          </button>
        </div>
        <p v-if="status && !status.model_configured" class="hint">{{ t("libModelHint") }}</p>
      </section>

      <p v-if="searchError" class="notice" data-error="true" role="alert">{{ searchError }}</p>

      <!-- search results -->
      <section v-if="hits" class="surface file-list" aria-labelledby="results-label">
        <div class="list-toolbar">
          <h2 class="section-title">{{ t("searchResults") }} <span class="status-tag">{{ hits.length }}</span></h2>
          <button class="ghost" @click="hits = null">{{ t("clear") }}</button>
        </div>
        <p v-if="!hits.length" class="empty-state"><UiIcon name="search" />{{ t("noMatch") }}</p>
        <button v-for="(hit, index) in hits" :key="index" class="hit" :title="hit.path" @click="openPreview({ path: hit.path, name: hit.path.split(/[\\/]/).pop() || hit.path, kind: 'document', size: 0, mtime: hit.mtime })">
          <UiIcon name="file" />
          <span class="hit-main"><strong>{{ hit.path.split(/[\\/]/).pop() }}</strong><span>{{ hit.text }}</span></span>
          <span class="status-tag" :title="t('relevance')">{{ (hit.score * 100).toFixed(0) }}%</span>
        </button>
      </section>

      <!-- preview -->
      <section v-else-if="preview" class="surface preview" :aria-label="preview.name">
        <div class="list-toolbar">
          <button class="ghost" @click="preview = null">← {{ t("clear") }}</button>
          <h2 class="preview-name" :title="preview.path">{{ preview.name }}</h2>
          <a class="ghost" :href="downloadUrl(preview.path)" :aria-label="t('libDownload')" :title="t('libDownload')"><UiIcon name="download" /></a>
        </div>
        <p v-if="previewError" class="notice" data-error="true" role="alert">{{ previewError }}</p>
        <p v-else-if="previewLoading" class="empty-state" role="status">…</p>
        <textarea v-else class="field preview-text" :value="previewText" readonly :aria-label="preview.name" spellcheck="false"></textarea>
      </section>

      <!-- library browser -->
      <section v-else class="surface file-list" :aria-label="t('libTitle')" :aria-busy="listLoading">
        <div class="list-toolbar">
          <h2 class="section-title">{{ t("libTitle") }}</h2>
          <button class="ghost outline" @click="showPicker = !showPicker; tosReady === false && loadRoots()">
            <UiIcon name="files" />{{ t("libPickFolders") }}
          </button>
        </div>

        <!-- folder picker -->
        <div v-if="showPicker" class="picker" role="group" :aria-label="t('libFolders')">
          <p class="hint">{{ t("libPickHint") }}</p>
          <p v-if="tosReady === null" class="empty-state" role="status">…</p>
          <p v-else-if="!tosReady" class="notice" data-warn="true">{{ t("libNoTos") }}</p>
          <label v-for="share in shares" :key="share.path" class="share-row">
            <input type="checkbox" :checked="selected.has(share.path)" @change="($event.target as HTMLInputElement).checked ? selected.add(share.path) : selected.delete(share.path)" />
            <UiIcon name="files" />
            <span class="share-name">{{ share.name }}</span>
            <code class="share-path">{{ share.path }}</code>
            <span v-if="share.encrypted" class="status-tag warn">{{ t("libEncrypted") }}</span>
            <span v-if="share.hidden" class="status-tag">{{ t("libHidden") }}</span>
          </label>
          <div class="picker-actions">
            <span v-if="rootsError" class="notice" data-error="true">{{ rootsError }}</span>
            <button class="primary" :disabled="savingRoots || tosReady !== true" @click="saveRoots">
              {{ savingRoots ? t("libSaving") : t("libSave") }}
            </button>
          </div>
        </div>

        <!-- kind filter -->
        <div class="kind-bar" role="tablist" :aria-label="t('libTitle')">
          <button v-for="k in KINDS" :key="k.id" class="kind-chip" role="tab"
            :aria-selected="kind === k.id" @click="onKindChange(k.id)">
            {{ t(k.label) }}<span v-if="k.id && counts[k.id]" class="count">{{ counts[k.id] }}</span>
          </button>
        </div>

        <div class="filter-row">
          <input v-model="nameFilter" class="field" :placeholder="t('colName')" :aria-label="t('colName')" @input="onFilterInput" />
        </div>

        <p v-if="listError" class="notice" data-error="true" role="alert">{{ listError }}</p>
        <p v-if="listLoading" class="empty-state" role="status">…</p>
        <p v-else-if="!roots.length" class="empty-state"><UiIcon name="files" />{{ t("libNone") }}</p>
        <p v-else-if="!filteredFiles.length" class="empty-state"><UiIcon name="files" />{{ t("libEmpty") }}</p>
        <table v-else class="files-table">
          <thead><tr><th scope="col">{{ t("colName") }}</th><th scope="col">{{ t("colSize") }}</th><th scope="col">{{ t("colMtime") }}</th><th scope="col"><span class="sr-only">{{ t("preview") }}</span></th></tr></thead>
          <tbody>
            <tr v-for="f in filteredFiles" :key="f.path">
              <td>
                <button class="file-name" @click="openPreview(f)" :title="f.path">
                  <UiIcon :name="kindIcon(f.kind)" /><span>{{ f.name }}</span>
                </button>
              </td>
              <td>{{ fmtSize(f.size) }}</td>
              <td>{{ fmtTime(f.mtime) }}</td>
              <td>
                <div class="row-actions">
                  <button v-if="f.kind === 'document' && !f.name.toLowerCase().endsWith('.pdf')" class="icon-button" :aria-label="t('preview')" :title="t('preview')" @click="openPreview(f)"><UiIcon name="file" /></button>
                  <a class="icon-button" :href="downloadUrl(f.path)" :aria-label="t('libDownload')" :title="t('libDownload')"><UiIcon name="download" /></a>
                </div>
              </td>
            </tr>
          </tbody>
        </table>

        <div v-if="total > pageSize" class="pager">
          <button class="ghost" :disabled="page <= 1" @click="gotoPage(page - 1)">‹ {{ t("libPagePrev") }}</button>
          <span class="pager-info">{{ (page - 1) * pageSize + 1 }}–{{ Math.min(page * pageSize, total) }} / {{ total }} {{ t("libTotalItems") }}</span>
          <button class="ghost" :disabled="page >= pageCount" @click="gotoPage(page + 1)">{{ t("libPageNext") }} ›</button>
        </div>
      </section>
    </div>
  </div>
</template>

<style scoped>
.library-page { display: grid; align-content: start; gap: 1rem; }
.search-panel { padding: 1rem 1.1rem; }
.lib-search { display: flex; gap: .55rem; }
.search-field { flex: 1; min-width: 0; position: relative; }
.search-field .ui-icon { position: absolute; top: 50%; left: .65rem; transform: translateY(-50%); color: var(--text-dim); pointer-events: none; }
.search-field .field { width: 100%; padding-left: 2.25rem; }
.lib-status { display: flex; flex-wrap: wrap; align-items: center; gap: .45rem; margin-top: .7rem; }
.status-chip {
  display: inline-flex; align-items: center; gap: .35rem;
  padding: .2rem .6rem; border-radius: 999px;
  background: var(--bubble); color: var(--text-dim); font-size: .78rem;
}
.status-chip[data-ok="true"] { color: var(--accent); background: var(--accent-soft); }
.status-chip[data-ok="false"] { color: var(--warn); background: color-mix(in srgb, var(--warn) 10%, transparent); }
.lib-status .ghost { margin-left: auto; min-height: 1.9rem; font-size: .8rem; }
.hint { color: var(--text-dim); font-size: .8rem; margin: .5rem 0 0; }
.list-toolbar { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: .65rem; padding: .8rem 1rem; }
.section-title { margin: 0; font-size: 1rem; }
.file-list { min-width: 0; overflow: hidden; }
.picker { display: grid; gap: .35rem; padding: .6rem 1rem .9rem; background: var(--bg-side); }
.share-row { display: flex; align-items: center; gap: .6rem; min-height: 2.3rem; padding: .2rem .4rem; border-radius: .5rem; cursor: pointer; }
.share-row:hover { background: var(--bg); }
.share-row .ui-icon { color: var(--accent); }
.share-name { font-weight: 600; }
.share-path { color: var(--text-dim); font-size: .8rem; overflow-wrap: anywhere; }
.status-tag.warn { color: var(--warn); }
.picker-actions { display: flex; justify-content: flex-end; align-items: center; gap: .6rem; margin-top: .4rem; }
.kind-bar { display: flex; flex-wrap: wrap; gap: .3rem; padding: .55rem 1rem 0; }
.kind-chip { font-size: .82rem; min-height: 2rem; padding: .2rem .7rem; border-radius: 999px; border: 1px solid var(--border); color: var(--text-dim); }
.kind-chip[aria-selected="true"] { color: var(--accent); border-color: var(--accent); background: var(--accent-soft); font-weight: 650; }
.kind-chip .count { margin-left: .3rem; font-size: .74rem; opacity: .8; }
.filter-row { padding: .55rem 1rem 0; }
.filter-row .field { max-width: 16rem; }
.files-table { table-layout: fixed; width: 100%; border-collapse: collapse; }
.files-table th, .files-table td { padding: .45rem .7rem; border-top: 1px solid var(--border); text-align: left; }
.files-table th { background: var(--bg-side); color: var(--text-dim); font-size: .78rem; }
.files-table th:nth-child(2) { width: 6rem; }
.files-table th:nth-child(3) { width: 11rem; }
.files-table th:last-child { width: 6rem; }
.files-table td:nth-child(2), .files-table td:nth-child(3) { color: var(--text-dim); font-size: .84rem; font-variant-numeric: tabular-nums; }
.files-table tbody tr:hover { background: var(--canvas); }
.file-name { display: flex; align-items: center; min-height: 2.4rem; width: 100%; gap: .55rem; text-align: left; border-radius: .45rem; padding: .4rem .3rem; }
.file-name .ui-icon { color: var(--accent); }
.file-name span { min-width: 0; overflow-wrap: anywhere; }
.row-actions { display: flex; gap: .2rem; justify-content: flex-end; }
.icon-button[href] { text-decoration: none; }
.hit { display: flex; align-items: center; width: 100%; gap: .7rem; padding: .7rem 1rem; text-align: left; border-top: 1px solid var(--border); }
.hit:hover { background: var(--canvas); }
.hit > .ui-icon { color: var(--accent); }
.hit-main { flex: 1; min-width: 0; display: grid; gap: .15rem; }
.hit-main > * { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
.hit-main > span { color: var(--text-dim); font-size: .85rem; }
.preview { padding: 0 .9rem .9rem; min-width: 0; }
.preview .list-toolbar { padding-inline: 0; }
.preview-name { flex: 1; min-width: 4rem; margin: 0; font-size: 1rem; overflow-wrap: anywhere; }
.preview-text { display: block; width: 100%; min-height: 16rem; height: clamp(16rem, 42vh, 36rem); resize: vertical; font: .9rem/1.55 var(--mono); background: var(--canvas); }
.preview .notice { margin-top: .65rem; }
.pager { display: flex; align-items: center; justify-content: center; gap: .9rem; padding: .7rem 1rem .9rem; border-top: 1px solid var(--border); }
.pager-info { color: var(--text-dim); font-size: .82rem; font-variant-numeric: tabular-nums; }
.pager .ghost { min-height: 2rem; font-size: .82rem; }
</style>
