<script setup lang="ts">
import { computed, onMounted, ref } from "vue";

import { API_BASE, request } from "./api";
import { t } from "./i18n";
import CopyText from "./CopyText.vue";
import LibraryIndex from "./LibraryIndex.vue";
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
  part?: number;
  match?: string;
  path: string;
  score: number;
  text: string;
  mtime: number;
}

type Kind = "" | "document" | "audio" | "video" | "image";

const shares = ref<Share[]>([]);
const shareTotal = ref(0);
const sharePage = ref(1);
const sharePageSize = 24;
const shareLoading = ref(false);
const shareQ = ref("");
let shareFilterTimer = 0;
let shareId = 0;
const tosReady = ref<boolean | null>(null); // null = loading
const selected = ref<Set<string>>(new Set());
const savingRoots = ref(false);
const rootsError = ref("");
const sharePageCount = computed(() => Math.max(1, Math.ceil(shareTotal.value / sharePageSize)));

const files = ref<FileRow[]>([]);
const counts = ref<Record<string, number>>({});
const total = ref(0);
const page = ref(1);
const pageSize = 100;
const roots = ref<string[]>([]);
const activeRoot = ref<string | null>(null);
let listId = 0;
let searchId = 0;
function resetResults() {
  window.clearTimeout(filterTimer);
  ++searchId;
  ++previewRequest;
  hits.value = null;
  preview.value = null;
  searching.value = false;
  searchError.value = "";
  searchQ.value = "";
  nameFilter.value = "";
  files.value = [];
  page.value = 1;
}
function enterRoot(root: string | null) {
  resetResults();
  activeRoot.value = root;
  showPicker.value = false;
  kind.value = "";
  counts.value = {};
  total.value = 0;
  void loadFiles();
}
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

// loadRoots lists one page of TOS shares. init=true also re-derives the
// selection from the server (picker just opened / just saved); page and
// filter loads keep the working Set so multi-page selections survive.
async function loadRoots(init = true) {
  const id = ++shareId;
  tosReady.value = null;
  shareLoading.value = true;
  try {
    const qs = new URLSearchParams({
      limit: String(sharePageSize), offset: String((sharePage.value - 1) * sharePageSize),
    });
    if (shareQ.value.trim()) qs.set("q", shareQ.value.trim());
    const resp = await request("/api/library/roots?" + qs.toString());
    const data = await resp.json();
    if (id !== shareId) return;
    shares.value = data.shares ?? [];
    shareTotal.value = data.total ?? shares.value.length;
    tosReady.value = Boolean(data.configured);
    if (init) {
      selected.value = new Set(shares.value.filter((sh: Share) => sh.selected).map((sh: Share) => sh.path));
    }
  } catch {
    if (id === shareId) {
      tosReady.value = false;
      shares.value = [];
      shareTotal.value = 0;
    }
  } finally {
    if (id === shareId) shareLoading.value = false;
  }
}

function shareGoto(p: number) {
  if (p < 1 || p > sharePageCount.value || p === sharePage.value) return;
  sharePage.value = p;
  void loadRoots(false);
}

function onShareFilter() {
  window.clearTimeout(shareFilterTimer);
  shareFilterTimer = window.setTimeout(() => {
    sharePage.value = 1;
    void loadRoots(false);
  }, 250);
}

function toggleShare(path: string, on: boolean) {
  if (on) selected.value.add(path);
  else selected.value.delete(path);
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
    enterRoot(null);
    void loadStatus();
  } catch (e) {
    rootsError.value = (e as Error).message;
  } finally {
    savingRoots.value = false;
  }
}

const showPicker = ref(false);

async function loadFiles() {
  const id = ++listId;
  listLoading.value = true;
  listError.value = "";
  try {
    if (activeRoot.value === null) {
      const data = await (await request("/api/search/status")).json();
      if (id === listId) roots.value = data.roots ?? [];
      return;
    }
    const offset = (page.value - 1) * pageSize;
    const qs = new URLSearchParams({
      root: activeRoot.value || "", kind: kind.value, limit: String(pageSize), offset: String(offset),
    });
    if (nameFilter.value.trim()) qs.set("q", nameFilter.value.trim());
    const resp = await request(`/api/library?${qs}`);
    const data = await resp.json();
    if (id !== listId) return;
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
    if (id === listId) listError.value = (e as Error).message;
  } finally {
    if (id === listId) listLoading.value = false;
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
    const resp = await fetch(API_BASE + "/api/search/status");
    status.value = await resp.json();
  } catch { /* offline */ }
}

async function runSearch() {
  const query = searchQ.value.trim();
  if (!query || searching.value) return;
  const id = ++searchId;
  searching.value = true;
  searchError.value = "";
  preview.value = null;
  hits.value = null;
  try {
    const qs = new URLSearchParams({q:query, limit:"20", root:activeRoot.value || "", kind:kind.value});
    const resp = await request("/api/search?" + qs);
    const data = await resp.json();
    if (id === searchId) hits.value = data ?? [];
  } catch (e) {
    if (id === searchId) searchError.value = (e as Error).message;
  } finally {
    if (id === searchId) searching.value = false;
  }
}

const excerpt = ref("");
let previewRequest = 0;
function isMedia(path: string) {
  return /\.(mp3|wav|flac|m4a|aac|ogg|opus|wma|mp4|mkv|avi|mov|webm|wmv|flv|m4v|jpg|jpeg|png|gif|webp|bmp|heic|heif|tiff|tif)$/i.test(path);
}
async function openPreview(row: FileRow, fallback = "") {
  const id = ++previewRequest;
  excerpt.value = fallback;
  preview.value = row;
  previewText.value = "";
  previewError.value = "";
  const isText = row.kind === "document" && !row.name.toLowerCase().endsWith(".pdf");
  const media = isMedia(row.path);
  if (!isText && !media) {
    previewError.value = t("libPreviewFail");
    return;
  }
  previewLoading.value = true;
  try {
    const route = media ? "/api/library/media" : "/api/fs/read";
    const resp = await request(route + "?path=" + encodeURIComponent(row.path));
    const data = await resp.json();
    if (id !== previewRequest) return;
    previewText.value = data.content ?? "";
    if (media && !previewText.value) previewError.value = t("mediaEmpty");
  } catch (e) {
    if (id === previewRequest) previewError.value = (e as Error).message;
  } finally {
    if (id === previewRequest) previewLoading.value = false;
  }
}

function onKindChange(next: Kind) {
  resetResults();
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
      <section class="surface file-list">
        <div class="list-toolbar">
          <h2 class="section-title" v-if="activeRoot === null">{{ t("libFolders") }} <span class="status-tag">{{ roots.length }}</span></h2>
          <div v-else class="crumb">
            <button class="ghost" @click="enterRoot(null)">← {{ t("libFolders") }}</button>
            <strong>{{ activeRoot || t("allShares") }}</strong>
          </div>
          <button class="ghost outline" @click="showPicker = !showPicker; showPicker && loadRoots(true)">
            <UiIcon name="files" />{{ t("libPickFolders") }}
          </button>
        </div>

        <!-- folder picker: search + card grid + pager -->
        <div v-if="showPicker" class="picker" role="group" :aria-label="t('libFolders')">
          <p class="hint">{{ t("libPickHint") }}</p>
          <div class="picker-head">
            <div class="search-field">
              <UiIcon name="search" />
              <input v-model="shareQ" class="field" :placeholder="t('libShareSearch')"
                :aria-label="t('libShareSearch')" @input="onShareFilter" />
            </div>
            <span class="status-chip"><UiIcon name="files" />{{ t("libSelected") }} {{ selected.size }}</span>
          </div>
          <p v-if="tosReady === null || shareLoading" class="empty-state" role="status">…</p>
          <p v-else-if="!tosReady" class="notice" data-warn="true">{{ t("libNoTos") }}</p>
          <p v-else-if="!shares.length" class="empty-state"><UiIcon name="files" />{{ t("libShareNone") }}</p>
          <div v-else class="share-grid">
            <label v-for="share in shares" :key="share.path" class="share-card" :data-on="selected.has(share.path) ? 'true' : 'false'">
              <input type="checkbox" :checked="selected.has(share.path)" @change="($event.target as HTMLInputElement).checked ? toggleShare(share.path, true) : toggleShare(share.path, false)" />
              <UiIcon name="files" />
              <span class="share-main">
                <span class="share-name">{{ share.name }}</span>
                <code class="share-path">{{ share.path }}</code>
              </span>
              <span class="share-tags">
                <span v-if="share.encrypted" class="status-tag warn">{{ t("libEncrypted") }}</span>
                <span v-if="share.hidden" class="status-tag">{{ t("libHidden") }}</span>
              </span>
            </label>
          </div>
          <div v-if="sharePageCount > 1 && !shareLoading && tosReady" class="pager">
            <button class="ghost" :disabled="sharePage <= 1" @click="shareGoto(sharePage - 1)">‹ {{ t("libPagePrev") }}</button>
            <span class="pager-info">{{ sharePage }} / {{ sharePageCount }} · {{ t("libShareCount").replace("{n}", String(shareTotal)) }}</span>
            <button class="ghost" :disabled="sharePage >= sharePageCount" @click="shareGoto(sharePage + 1)">{{ t("libPageNext") }} ›</button>
          </div>
          <div class="picker-actions">
            <span v-if="rootsError" class="notice" data-error="true">{{ rootsError }}</span>
            <button class="primary" :disabled="savingRoots || tosReady !== true" @click="saveRoots">
              {{ savingRoots ? t("libSaving") : t("libSave") }}
            </button>
          </div>
        </div>


        <template v-if="activeRoot === null && !showPicker">
          <div v-if="roots.length" class="root-grid">
            <button v-for="root in roots" :key="root" class="root-card" @click="enterRoot(root)">
              <UiIcon name="files" />
              <span><strong>{{ root.split('/').pop() }}</strong><small>{{ root }}</small></span>
            </button>
          </div>
          <button v-if="roots.length" class="ghost all-shares" @click="enterRoot('')">{{ t("allShares") }} →</button>
          <p v-else class="empty-state">{{ listLoading ? '…' : listError || t("libNone") }}</p>
        </template>
        <template v-if="activeRoot !== null">
        <!-- kind filter -->
        <div class="kind-bar" role="tablist" :aria-label="t('libTitle')">
          <button v-for="k in KINDS" :key="k.id" class="kind-chip" role="tab"
            :aria-selected="kind === k.id" @click="onKindChange(k.id)">
            {{ t(k.label) }}<span v-if="k.id" class="count">{{ counts[k.id] || 0 }}</span>
          </button>
        </div>

        </template>
      </section>
      <LibraryIndex :overview="activeRoot === null" :key="activeRoot ?? 'home'" :roots="activeRoot ? [activeRoot] : roots" @refresh="loadStatus(); loadFiles()" @shares="hits = null; preview = null; showPicker = true; loadRoots()" />
      <template v-if="activeRoot !== null">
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
          <span v-if="status && !activeRoot" class="status-chip"><UiIcon name="layers" />{{ status.chunks }} {{ t("libChunks") }}</span>
          <span v-if="!activeRoot" class="status-chip" :title="roots.join('\n')"><UiIcon name="files" />{{ roots.length }} {{ t("libFolders") }}</span>
        </div>
        <p v-if="status && !status.model_configured" class="hint">{{ t("libModelHint") }}</p>
      </section>

      <p v-if="searchError" class="notice" data-error="true" role="alert">{{ searchError }}</p>

      <!-- search results -->
      <section v-if="hits && !preview" class="surface file-list" aria-labelledby="results-label">
        <div class="list-toolbar">
          <h2 class="section-title">{{ t("searchResults") }} <span class="status-tag">{{ hits.length }}</span></h2>
          <button class="ghost" @click="hits = null">{{ t("clear") }}</button>
        </div>
        <p v-if="!hits.length" class="empty-state"><UiIcon name="search" />{{ t("noMatch") }}</p>
        <div v-for="(hit, index) in hits" :key="index" class="hit" :title="hit.path">
          <UiIcon name="file" />
          <span class="hit-main"><strong>{{ hit.path.split(/[\\/]/).pop() }}{{ hit.part ? ' · #' + hit.part : '' }}</strong><span>{{ hit.path }}</span><span>{{ hit.text }}</span></span>
          <span class="status-tag" :title="t('relevance')">{{ hit.match === "filename" ? t("matchName") : hit.match === "keyword" ? t("matchText") : t("matchSemantic") }}</span>
          <CopyText :text="hit.text" />
          <button class="ghost" @click="openPreview({ path: hit.path, name: hit.path.split('/').pop() || hit.path, kind: 'document', size: 0, mtime: hit.mtime }, hit.match === 'filename' ? '' : hit.text)">{{ t("preview") }}</button>
        </div>
      </section>

      <!-- preview -->
      <section v-else-if="preview" class="surface preview" :aria-label="preview.name">
        <div class="list-toolbar">
          <button class="ghost" @click="preview = null">← {{ t("clear") }}</button>
          <h2 class="preview-name" :title="preview.path">{{ preview.name }}</h2>
          <CopyText v-if="previewText || excerpt" :text="previewText || excerpt" />
          <a class="ghost" :href="downloadUrl(preview.path)" :aria-label="t('libDownload')" :title="t('libDownload')"><UiIcon name="download" /></a>
        </div>
        <template v-if="previewError && excerpt">
          <p class="hint">{{ t("indexedExcerpt") }}</p>
          <textarea class="field preview-text" :value="excerpt" readonly :aria-label="preview.name" />
        </template>
        <p v-else-if="previewError" class="notice" data-error="true" role="alert">{{ previewError }}</p>
        <p v-else-if="previewLoading" class="empty-state" role="status">…</p>
        <textarea v-else class="field preview-text" :value="previewText" readonly :aria-label="preview.name" spellcheck="false"></textarea>
      </section>

      <!-- library browser -->
      <section v-else class="surface file-list" :aria-label="t('libTitle')" :aria-busy="listLoading">
        <div class="list-toolbar">
          <h2 class="section-title">{{ t("indexedFiles") }} <span class="status-tag">{{ total }}</span></h2>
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
                  <button v-if="!f.name.toLowerCase().endsWith('.pdf')" class="icon-button" :aria-label="t('preview')" :title="t('preview')" @click="openPreview(f)"><UiIcon name="file" /></button>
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
      </template>
    </div>
  </div>
</template>

<style scoped>
.root-grid { display:grid; grid-template-columns:repeat(auto-fit,minmax(min(100%,15rem),1fr)); gap:.65rem; padding:.2rem 1rem .8rem; }
.root-card { display:flex; gap:.8rem; align-items:center; padding:1rem; text-align:left; color:inherit; background:var(--bg-side); border:1px solid var(--border); border-radius:.75rem; cursor:pointer; overflow-wrap:anywhere; }
.root-card:hover { border-color:var(--accent); background:var(--accent-soft); }
.root-card .ui-icon { color:var(--accent); width:1.6rem; height:1.6rem; flex-shrink:0; }
.root-card small { display:block; margin-top:.3rem; color:var(--text-dim); }
.all-shares { margin:0 1rem .75rem; }
.crumb { display:flex; flex-wrap:wrap; align-items:center; gap:.6rem; overflow-wrap:anywhere; }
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
.picker { display: grid; gap: .55rem; padding: .6rem 1rem .9rem; background: var(--bg-side); }
.picker-head { display: flex; flex-wrap: wrap; align-items: center; gap: .6rem; }
.picker-head .search-field { flex: 1 1 14rem; min-width: 0; position: relative; }
.picker-head .search-field .ui-icon { position: absolute; top: 50%; left: .65rem; transform: translateY(-50%); color: var(--text-dim); pointer-events: none; }
.picker-head .search-field .field { width: 100%; padding-left: 2.25rem; }
.share-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 19rem), 1fr)); gap: .5rem; }
.share-card {
  display: flex; align-items: center; gap: .55rem; min-height: 3.1rem;
  padding: .45rem .6rem; text-align: left; cursor: pointer;
  background: var(--bg); border: 1px solid var(--border); border-radius: .6rem;
}
.share-card:hover { border-color: var(--accent); }
.share-card[data-on="true"] { border-color: var(--accent); background: var(--accent-soft); }
.share-card .ui-icon { color: var(--accent); flex-shrink: 0; }
.share-card input { flex-shrink: 0; accent-color: var(--accent); }
.share-main { flex: 1; min-width: 0; display: grid; gap: .1rem; }
.share-name { font-weight: 600; overflow-wrap: anywhere; }
.share-path { color: var(--text-dim); font-size: .76rem; overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
.share-tags { display: flex; flex-direction: column; gap: .2rem; align-items: flex-end; flex-shrink: 0; }
.status-tag.warn { color: var(--warn); }
.picker-actions { display: flex; justify-content: flex-end; align-items: center; gap: .6rem; margin-top: .2rem; }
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
.hit { display: flex; flex-wrap:wrap; align-items: center; width: 100%; gap: .7rem; padding: .7rem 1rem; text-align: left; border-top: 1px solid var(--border); }
.hit:hover { background: var(--canvas); }
.hit > .ui-icon { color: var(--accent); }
.hit-main { flex: 1 1 15rem; min-width: 0; display: grid; gap: .15rem; }
.hit-main > * { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
.hit-main > span:last-child { white-space:pre-wrap; overflow-wrap:anywhere; }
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
