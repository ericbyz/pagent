<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from "vue";

import { getApiBase, request } from "./api";
import { t } from "./i18n";
import CopyText from "./CopyText.vue";
import LibraryIndex from "./LibraryIndex.vue";
import IndexBadges, { type FileIndex } from "./IndexBadges.vue";
import LibraryPager from "./LibraryPager.vue";
import PModal from "./PModal.vue";
import PSelect from "./pSelect.vue";
import UiIcon from "./UiIcon.vue";

interface Share {
  name: string;
  path: string;
  encrypted: boolean;
  hidden: boolean;
}

interface FileRow {
  path: string;
  name: string;
  kind: string;
  size: number;
  mtime: number;
  index?: FileIndex;
}

interface Hit {
  part?: number;
  match?: string;
  path: string;
  score: number;
  text: string;
  mtime: number;
  index?: FileIndex;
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
const pageSize = ref(20);
const resultPage = ref(1);
const browserPanel = ref<HTMLElement>();
const roots = ref<string[]>([]);
const activeRoot = ref("");
const picker = ref<InstanceType<typeof PModal>>();
const previewDialog = ref<InstanceType<typeof PModal>>();
const showIndex = ref(false);
const indexPanel = ref<InstanceType<typeof LibraryIndex>>();
function prepareRecognition(path: string) {
  const parent = path.slice(0, path.lastIndexOf("/"));
  if (!parent || indexRunning.value || !indexPanel.value?.mediaReady) return;
  showIndex.value = true;
  indexPanel.value.prepare([parent], true);
  previewDialog.value?.close();
}
const indexRunning = ref(false);
const modelReady = ref<boolean | null>(null);
const countsReady = ref(false);
const indexed = computed(() => Object.values(counts.value).reduce((sum, n) => sum + n, 0));
const searchMode = ref<"filename" | "content">("filename");
let listId = 0;
let searchId = 0;

function clearHits() {
  ++searchId;
  hits.value = null;
  searching.value = false;
  searchError.value = "";
  lexicalOnly.value = false;
}

function enterRoot(root: string) {
  activeRoot.value = root;
  countsReady.value = false;
  kind.value = "";
  resetQuery();
}
const listError = ref("");
const listLoading = ref(false);
const kind = ref<Kind>("");
let filterTimer = 0;

const pageCount = computed(() => Math.max(1, Math.ceil(total.value / pageSize.value)));

const rootOptions = computed(() => [
  { value: "", label: `${t("allShares")} (${roots.value.length})` },
  ...roots.value.map((root) => ({ value: root, label: root })),
]);
const searchModeOptions = computed(() => [
  { value: "filename", label: t("matchName") },
  { value: "content", label: t("libContent") },
]);

const searchQ = ref("");
const searching = ref(false);
const hits = ref<Hit[] | null>(null);
const searchError = ref("");
const lexicalOnly = ref(false);
const pageHits = computed(() => hits.value?.slice((resultPage.value - 1) * pageSize.value, resultPage.value * pageSize.value));
const pager = computed(() => ({
  total: hits.value?.length ?? total.value,
  page: hits.value ? resultPage.value : page.value,
  size: pageSize.value,
  busy: listLoading.value || searching.value,
}));

const preview = ref<FileRow | null>(null);
const previewText = ref("");
const previewLoading = ref(false);
const previewError = ref("");

const KINDS: { id: Kind; label: string }[] = [
  { id: "", label: "indexedFiles" },
  { id: "document", label: "libKindDocument" },
  { id: "audio", label: "libKindAudio" },
  { id: "video", label: "libKindVideo" },
  { id: "image", label: "libKindImage" },
];

function countLabel(id: Kind) {
  if (!countsReady.value) return "—";
  return (id ? counts.value[id] ?? 0 : indexed.value).toLocaleString();
}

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
  return getApiBase() + "/api/fs/download?path=" + encodeURIComponent(path);
}

function openPicker() {
  sharePage.value = 1;
  shareQ.value = "";
  rootsError.value = "";
  // The paginated response only contains selected flags for this page.
  selected.value = new Set(roots.value);
  picker.value?.open();
  void loadRoots();
}

function onPickerClose() {
  ++shareId;
  window.clearTimeout(shareFilterTimer);
}

async function loadRoots() {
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
  void loadRoots();
}

function onShareFilter() {
  window.clearTimeout(shareFilterTimer);
  shareFilterTimer = window.setTimeout(() => {
    sharePage.value = 1;
    void loadRoots();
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
    picker.value?.close();
    showIndex.value = selected.value.size > 0;
    enterRoot("");
  } catch (e) {
    rootsError.value = (e as Error).message;
  } finally {
    savingRoots.value = false;
  }
}

async function loadFiles(refreshCounts = false) {
  const id = ++listId;
  listLoading.value = true;
  listError.value = "";
  const filter = searchMode.value === "filename" ? searchQ.value.trim() : "";
  try {
    const offset = (page.value - 1) * pageSize.value;
    const qs = new URLSearchParams({
      root: activeRoot.value, kind: kind.value, limit: String(pageSize.value), offset: String(offset),
    });
    if (filter) qs.set("q", filter);
    // Counts include q but ignore kind. Refresh the unfiltered totals after
    // indexing without replacing them with the number of filename matches.
    const summary = (refreshCounts || !countsReady.value) && filter
      ? request("/api/library?" + new URLSearchParams({ root: activeRoot.value, limit: "1" })).then(r => r.json())
      : null;
    const [data, overview] = await Promise.all([request("/api/library?" + qs).then(r => r.json()), summary]);
    if (id !== listId) return;
    files.value = data.files ?? [];
    if (!filter || overview) {
      counts.value = (overview ?? data).counts ?? {};
      countsReady.value = true;
    }
    total.value = data.total ?? files.value.length;
    roots.value = data.roots ?? [];
    if (files.value.length === 0 && page.value > 1) {
      page.value = Math.min(page.value - 1, pageCount.value); // shrank below this page
      void loadFiles();
    }
  } catch (e) {
    if (id !== listId) return;
    listError.value = (e as Error).message;
    files.value = [];
    total.value = 0;
  } finally {
    if (id === listId) listLoading.value = false;
  }
}

function scrollToResults() {
  const panel = browserPanel.value;
  const scroller = panel?.closest(".page-scroll");
  if (panel && scroller && panel.getBoundingClientRect().top < scroller.getBoundingClientRect().top) {
    panel.scrollIntoView({ block: "start" });
  }
}

function gotoPage(p: number) {
  if (p === pager.value.page || p < 1 || p > Math.ceil(pager.value.total / pageSize.value)) return;
  scrollToResults();
  if (hits.value) {
    resultPage.value = p;
    return;
  }
  page.value = p;
  void loadFiles();
}

function setPageSize(size: number) {
  scrollToResults();
  pageSize.value = size;
  page.value = resultPage.value = 1;
  void loadFiles();
}

function resetQuery() {
  window.clearTimeout(filterTimer);
  clearHits();
  searchQ.value = "";
  page.value = 1;
  void loadFiles();
}

function onFilterInput() {
  clearHits();
  window.clearTimeout(filterTimer);
  if (searchMode.value === "filename") {
    filterTimer = window.setTimeout(() => {
      page.value = 1;
      void loadFiles();
    }, 300);
  }
}

function refreshLibrary() {
  void loadFiles(true);
  if (hits.value && !preview.value) void runSearch();
}

async function runSearch() {
  if (searchMode.value === "filename") {
    window.clearTimeout(filterTimer);
    page.value = 1;
    await loadFiles();
    return;
  }
  const query = searchQ.value.trim();
  if (!query || searching.value) return;
  resultPage.value = 1;
  const id = ++searchId;
  searching.value = true;
  searchError.value = "";
  lexicalOnly.value = false;
  hits.value = null;
  try {
    const qs = new URLSearchParams({ q: query, limit: "50", root: activeRoot.value, kind: kind.value });
    const resp = await request("/api/search?" + qs);
    const data = await resp.json();
    if (id === searchId) {
      lexicalOnly.value = resp.headers.get("X-Pagent-Search-Mode") === "lexical";
      hits.value = data ?? [];
    }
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
  previewLoading.value = false;
  previewDialog.value?.open();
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
  if (next === kind.value) return;
  window.clearTimeout(filterTimer);
  kind.value = next;
  page.value = 1;
  const repeatSearch = hits.value !== null || searching.value;
  clearHits();
  void loadFiles();
  if (repeatSearch) void runSearch();
}

onMounted(() => {
  void loadFiles();
  // Also refresh the TOS session used by background indexing.
  void loadRoots();
});
onUnmounted(() => {
  window.clearTimeout(filterTimer);
  window.clearTimeout(shareFilterTimer);
});
</script>

<template>
  <div class="page-scroll">
    <div class="page-content library-page">
      <div class="library-side">
      <div class="scope-bar">
        <label class="scope-select">
          <UiIcon name="files" />
          <PSelect :model-value="activeRoot" :options="rootOptions" :aria-label="t('libFolders')"
            :disabled="!roots.length" @update:model-value="enterRoot" />
        </label>
        <div class="actions">
          <button class="ghost outline" :disabled="!countsReady || indexRunning" @click="openPicker">
            <UiIcon name="settings" />{{ t("libSources") }}
          </button>
          <button v-if="!indexRunning" class="primary" :aria-expanded="showIndex" :disabled="!roots.length" @click="showIndex = !showIndex">
            <UiIcon name="layers" />{{ showIndex ? t("libCollapse") : t("libIndex") }}
          </button>
        </div>
      </div>
      <div class="summary" role="group" :aria-label="t('indexedFiles')">
        <button v-for="k in KINDS" :key="k.id" class="stat" :data-kind="k.id" :aria-pressed="kind === k.id"
          @click="onKindChange(k.id)">
          <span><UiIcon :name="k.id ? kindIcon(k.id) : 'layers'" />{{ t(k.label) }}</span>
          <strong>{{ countLabel(k.id) }}</strong>
        </button>
      </div>

      <PModal ref="picker" :title="t('libPickFolders')" wide @close="onPickerClose">
        <div class="picker">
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
            <button class="ghost" :disabled="savingRoots" @click="picker?.close()">{{ t("cancel") }}</button>
            <span v-if="rootsError" class="notice" data-error="true">{{ rootsError }}</span>
            <button class="primary" :disabled="savingRoots || tosReady !== true" @click="saveRoots">
              {{ savingRoots ? t("libSaving") : t("libSave") }}
            </button>
          </div>
        </div>
      </PModal>

      <LibraryIndex ref="indexPanel" :expanded="showIndex" :roots="activeRoot ? [activeRoot] : roots"
        @refresh="refreshLibrary" @shares="openPicker" @status="(running, ready) => { indexRunning = running; modelReady = ready }" />
      </div>

      <section ref="browserPanel" class="surface file-list" :aria-label="t('libTitle')" :aria-busy="listLoading || searching">
        <form class="lib-search" @submit.prevent="runSearch">
          <PSelect v-model="searchMode" class="mode-select" :options="searchModeOptions"
            :aria-label="t('libSearchMode')" @update:model-value="resetQuery" />
          <div class="search-field">
            <UiIcon name="search" />
            <input v-model="searchQ" class="field" :placeholder="searchMode === 'filename' ? t('libFilter') : t('searchPlaceholder')"
              :aria-label="t('searchBtn')" @input="onFilterInput" @keydown.esc="resetQuery" />
            <button v-if="searchQ" class="icon-button clear" type="button" :aria-label="t('clear')" @click="resetQuery"><UiIcon name="close" /></button>
          </div>
          <button v-if="searchMode === 'content'" class="primary" :disabled="searching || !searchQ.trim()">{{ searching ? t("searching") : t("searchBtn") }}</button>
          <button v-else class="icon-button" type="button" :aria-label="t('refresh')" :title="t('refresh')" @click="refreshLibrary"><UiIcon name="refresh" /></button>
        </form>
        <p v-if="searchMode === 'content' && modelReady === false" class="hint">{{ t("libModelHint") }}</p>
        <p v-if="lexicalOnly" class="notice" role="status">{{ t("libLexicalOnly") }}</p>
        <p v-if="searchError" class="notice" data-error="true" role="alert">{{ searchError }}</p>
        <LibraryPager v-if="pager.total && !searching" v-bind="pager" @page="gotoPage" @size="setPageSize" />
        <template v-if="hits">
          <div class="list-toolbar">
            <h2 class="section-title">{{ t("searchResults") }} <span class="status-tag">{{ hits.length }}</span></h2>
            <span v-if="hits.length === 50" class="hint">{{ t("libRanked") }}</span>
            <button class="ghost" @click="resetQuery">{{ t("clear") }}</button>
          </div>
          <p v-if="!hits.length" class="empty-state"><UiIcon name="search" />{{ t("noMatch") }}</p>
          <div v-for="hit in pageHits" :key="hit.path" class="hit" :title="hit.path">
            <UiIcon name="file" />
            <span class="hit-main"><strong>{{ hit.path.split(/[\\/]/).pop() }}{{ hit.part ? ' · #' + hit.part : '' }}</strong><span>{{ hit.path }}</span><IndexBadges :index="hit.index" /><span>{{ hit.text }}</span></span>
            <span class="status-tag" :title="t('relevance')">{{ hit.match === "filename" ? t("matchName") : hit.match === "keyword" ? t("matchText") : t("matchSemantic") }}</span>
            <CopyText :text="hit.text" />
            <button class="ghost" @click="openPreview({ path: hit.path, name: hit.path.split('/').pop() || hit.path, kind: 'document', size: 0, mtime: hit.mtime, index: hit.index }, hit.match === 'filename' ? '' : hit.text)">{{ t("preview") }}</button>
          </div>
        </template>
        <p v-else-if="searching" class="empty-state" role="status">{{ t("searching") }}</p>
        <template v-else>
          <p v-if="listError" class="notice" data-error="true" role="alert">{{ listError }}</p>
          <p v-if="listLoading" class="empty-state" role="status">…</p>
          <div v-else-if="!listError && !roots.length" class="empty-state">
            <UiIcon name="files" /><p>{{ t("libNone") }}</p>
            <button class="primary" @click="openPicker">{{ t("libPickFolders") }}</button>
          </div>
          <div v-else-if="!listError && !indexed && !indexRunning" class="empty-state">
            <UiIcon name="layers" /><p>{{ t("libNoIndex") }}</p>
            <button v-if="!showIndex" class="ghost outline" @click="showIndex = true">{{ t("libIndex") }}</button>
          </div>
          <p v-else-if="!files.length && !listError" class="empty-state">{{ t("libEmpty") }}</p>
          <table v-else-if="files.length" class="files-table">
            <thead><tr><th scope="col">{{ t("colName") }}</th><th scope="col" class="model-cell">{{ t("libModels") }}</th><th scope="col">{{ t("colSize") }}</th><th scope="col">{{ t("colMtime") }}</th><th scope="col"><span class="sr-only">{{ t("preview") }}</span></th></tr></thead>
            <tbody>
              <tr v-for="f in files" :key="f.path">
                <td>
                  <button class="file-name" @click="openPreview(f)" :title="f.path">
                    <UiIcon :name="kindIcon(f.kind)" /><span>{{ f.name }}<small>{{ f.path.slice(0, f.path.lastIndexOf('/')) }}</small></span>
                  </button>
                  <IndexBadges class="compact-model" :index="f.index" />
                </td>
                <td class="model-cell"><IndexBadges :index="f.index" /></td>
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

        </template>
        <LibraryPager v-if="pager.total > pageSize && !pager.busy" v-bind="pager" @page="gotoPage" @size="setPageSize" />
      </section>

      <PModal ref="previewDialog" class="preview" wide :title="preview?.name" @close="preview = null; ++previewRequest">
        <template #actions>
          <template v-if="preview">
            <CopyText v-if="previewText || excerpt" :text="previewText || excerpt" />
            <a class="ghost" :href="downloadUrl(preview.path)" :aria-label="t('libDownload')" :title="t('libDownload')"><UiIcon name="download" /></a>
          </template>
        </template>
        <template v-if="preview">
          <IndexBadges :index="preview.index" />
          <p class="preview-path">{{ preview.path }}</p>
          <template v-if="previewError && excerpt">
            <p class="hint">{{ t("indexedExcerpt") }}</p>
            <textarea class="field preview-text" :value="excerpt" readonly :aria-label="preview.name" />
          </template>
          <p v-else-if="previewError" class="notice" :data-error="previewError !== t('mediaEmpty') || undefined" role="status">{{ previewError }}</p>
          <p v-else-if="previewLoading" class="empty-state" role="status">…</p>
          <textarea v-else class="field preview-text" :value="previewText" readonly :aria-label="preview.name" spellcheck="false"></textarea>
          <button v-if="previewError && isMedia(preview.path) && !indexRunning && indexPanel?.mediaReady && previewError !== t('mediaEmpty')" class="ghost outline" @click="prepareRecognition(preview.path)">{{ t("libPrepareMedia") }}</button>
        </template>
      </PModal>
    </div>
  </div>
</template>

<style scoped>
.library-page { display:grid; gap:1rem; grid-template-columns:minmax(16rem, 20rem) minmax(0, 1fr); align-items:start; }
.library-side { display:grid; gap:1rem; min-width:0; }
.scope-bar, .actions, .lib-search { display:flex; align-items:center; gap:.6rem; }
.scope-bar { justify-content:space-between; flex-wrap:wrap; }
.scope-select { min-width:0; max-width:100%; position:relative; flex:1 1 100%; }
.scope-select .ui-icon { position:absolute; top:50%; left:.8rem; transform:translateY(-50%); color:var(--accent); pointer-events:none; }
.scope-select select { max-width:100%; padding-left:2.45rem; font-weight:600; text-overflow:ellipsis; }
.summary { display:grid; grid-template-columns:repeat(2,minmax(0,1fr)); gap:.5rem; }
.stat { text-align:left; border:1px solid var(--border); border-radius:var(--radius); padding:.85rem 1rem; background:var(--bg); }
.stat span { display:flex; align-items:center; gap:.5rem; color:var(--text-dim); font-size:.86rem; }
.stat strong { display:block; font-size:clamp(1.25rem,2.6cqi,1.65rem); line-height:1.2; margin-top:.55rem; font-variant-numeric:tabular-nums; overflow-wrap:anywhere; }
.stat .ui-icon { color:var(--accent); font-size:1.05rem; }
.stat[data-kind="document"] .ui-icon { color:light-dark(#346bbb,#96bfff); }
.stat[data-kind="audio"] .ui-icon { color:light-dark(#8853be,#ccadff); }
.stat[data-kind="video"] .ui-icon { color:light-dark(#bd5229,#ffa779); }
.stat:hover { border-color:var(--accent); }
.stat[aria-pressed=true] { background:var(--accent-soft); border-color:var(--accent); }
.stat[aria-pressed=true] :is(strong,span) { color:var(--accent); }
.lib-search { padding:1rem; }
.search-field { flex:1; min-width:0; position:relative; }
.search-field > .ui-icon { position:absolute; top:50%; left:.7rem; transform:translateY(-50%); color:var(--text-dim); pointer-events:none; }
.search-field .field { width:100%; padding-inline:2.3rem; }
.clear { position:absolute; right:0; top:50%; transform:translateY(-50%); }
.status-chip { display:inline-flex; align-items:center; gap:.35rem; font-size:.85rem; color:var(--accent); }
.file-list .hint { margin:0 1rem 1rem; }
.hint { color: var(--text-dim); font-size: .8rem; margin: .5rem 0 0; }
.list-toolbar { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: .65rem; padding: .8rem 1rem; }
.section-title { margin: 0; font-size: 1rem; }
.file-list { min-width: 0; overflow: hidden; container-type: inline-size; }
.picker { display: grid; gap: .55rem; }
.picker-head { display: flex; flex-wrap: wrap; align-items: center; gap: .6rem; }
.picker-head .search-field { flex: 1 1 14rem; min-width: 0; position: relative; }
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
.files-table { table-layout: fixed; width: 100%; border-collapse: collapse; }
.files-table th, .files-table td { padding: .45rem .7rem; border-top: 1px solid var(--border); text-align: left; }
.files-table th { background: var(--bg-side); color: var(--text-dim); font-size: .78rem; }
.files-table th:nth-child(3) { width: 6rem; }
.files-table th:nth-child(4) { width: 11rem; }
.files-table th:last-child { width: 6.7rem; }
.files-table .model-cell { width:32%; }
.files-table .compact-model { display:none; }
@container (max-width: 55rem) {
  .files-table .compact-model { display:flex; padding:.2rem .3rem; }
  .files-table .model-cell { display:none; }
}
.files-table td:nth-child(3), .files-table td:nth-child(4) { color: var(--text-dim); font-size: .84rem; font-variant-numeric: tabular-nums; }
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
.hit-main > :not(.badges) { overflow: hidden; white-space: nowrap; text-overflow: ellipsis; }
.hit-main > span:last-child { white-space:pre-wrap; overflow-wrap:anywhere; }
.hit-main > span:not(.badges) { color: var(--text-dim); font-size: .85rem; }
.preview { display: grid; gap: .55rem; }
.preview-text { display: block; width: 100%; min-height: 16rem; height: clamp(16rem, 42vh, 36rem); resize: vertical; font: .9rem/1.55 var(--mono); background: var(--canvas); }
.preview-path { font-size:.85rem; color:var(--text-dim); margin:0; overflow-wrap:anywhere; }
.pager { display: flex; align-items: center; justify-content: center; gap: .9rem; padding: .7rem 1rem .9rem; border-top: 1px solid var(--border); }
.pager-info { color: var(--text-dim); font-size: .82rem; font-variant-numeric: tabular-nums; }
.pager .ghost { min-height: 2rem; font-size: .82rem; }
.picker-actions { display:flex; justify-content:flex-end; align-items:center; flex-wrap:wrap; gap:.6rem; }
.share-grid { max-height:50dvh; overflow:auto; }
.file-name small { display:block; font-size:.78rem; color:var(--text-dim); overflow:hidden; white-space:nowrap; text-overflow:ellipsis; }
.preview-path { font-size:.85rem; color:var(--text-dim); margin:0 0 .8rem; overflow-wrap:anywhere; }
@container (max-width: 44rem) {
  .stat { padding:.7rem; }
  .summary { gap:.45rem; }
  .files-table :is(td,th):nth-child(4) { display:none; }
  .scope-select, .scope-select select { width:100%; }
  .actions { flex-wrap:wrap; }
}
@container (max-width: 34rem) {
  .summary { grid-template-columns:repeat(2,minmax(0,1fr)); }
  .stat { display:flex; align-items:center; justify-content:space-between; flex-wrap:wrap; gap:.25rem; }
  .stat:first-child { grid-column:1 / -1; }
  .stat strong { margin:0; font-size:1.1rem; }
  .lib-search { flex-wrap:wrap; padding:.7rem; gap:.4rem; }
  .lib-search .search-field { flex:1 1 7rem; }
  .lib-search .primary { padding-inline:.5rem; }
  .lib-search select { padding-inline:.35rem; }
  .files-table :is(td,th):nth-child(3) { display:none; }
  .pager { flex-wrap:wrap; gap:.3rem; }
  .pager .ghost { padding-inline:.35rem; }
}
@media (max-width:40rem) {
  .library-page { padding-block:1rem; gap:.7rem; }
  .actions { width:100%; }
  .actions > button { flex:1; }
}
@media (max-width:68rem) {
  .library-page { grid-template-columns:minmax(0, 1fr); }
  .summary { grid-template-columns:repeat(5,minmax(0,1fr)); gap:.7rem; }
}
</style>
