<script setup lang="ts">
import MediaProgress from "./MediaProgress.vue";
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from "vue";
import { request, jsonRequest } from "./api";
import { i18n } from "./i18n";
import PProgress from "./PProgress.vue";
import UiIcon from "./UiIcon.vue";

const props = defineProps<{ roots: string[]; expanded: boolean }>();
const emit = defineEmits<{
  refresh: [];
  shares: [];
  status: [running: boolean, ready: boolean];
}>();
const tr = (zh: string, en: string) => i18n.resolved === "en" ? en : zh;
interface Progress {
  media_step: {stage:string; done:number; total:number}; low_cpu:boolean; media_empty:number; media: boolean; media_done: number; last_failure: string;
  parts: number; parts_done: number; listed: number; directory_done: number; directory_total: number; directory_eta: number;
  excluded: number; decision_id: number; slow: boolean;
  phase: string; total: number; done: number; current: string; paths: string[];
  skipped: number; failed: number; eta: number; elapsed: number;
}
const job = ref<Progress>();
const media = ref(false);
const refreshMedia = ref(false);
const mediaReady = ref(false);
const missingRuntime = ref(false);
const panel = ref<HTMLElement>();
function prepare(paths: string[], analyze: boolean) {
  if (pending.value || running.value) return;
  scope.value = [...paths];
  choosing.value = false;
  media.value = analyze && mediaReady.value;
  refreshMedia.value = false;
  error.value = analyze && !mediaReady.value ? tr("媒体组件未就绪，请先检查设置。", "Check media settings first.") : "";
  void nextTick(() => panel.value?.scrollIntoView({ block: "nearest" }));
}
defineExpose({ prepare, mediaReady });
const running = ref(false);
const pending = ref(false);
const error = ref("");
const lastError = ref("");
const choosing = ref(true);
const scope = ref<string[]>([]);
const parents = ref<string[]>([]);
const more = ref(0);
const folders = ref<string[]>([]);
const loading = ref(false);
const phase = computed(() => ({
  waiting: tr("大目录已暂停", "Large folder paused"),
  discovering: tr("正在统计文件", "Counting files"),
  indexing: tr("正在索引", "Indexing"),
  stopping: tr("正在停止", "Stopping"),
  stopped: tr("已停止", "Stopped"),
  failed: tr("索引失败", "Failed"),
  partial: tr("部分失败", "Partially failed"),
  complete: tr("已完成", "Completed"),
} as Record<string,string>)[job.value?.phase ?? ""] || tr("未开始", "Idle"));

const duration = (s: number) => {
  if (s < 0) return tr("估算中…", "Estimating…");
  if (s < 60) return s + tr(" 秒", "s");
  if (s < 3600) return Math.ceil(s / 60) + tr(" 分钟", " min");
  return (s / 3600).toFixed(1) + tr(" 小时", " h");
};
let timer = 0;
let unmounted = false;
let serial = 0;
async function poll() {
  clearTimeout(timer);
  const n = ++serial;
  try {
    const result = await (await request("/api/search/status")).json();
    if (unmounted || n !== serial) return;
    const finished = running.value && !result.running;
    running.value = result.running;
    emit("status", running.value, Boolean(result.model_configured));
    mediaReady.value = Boolean(result.media_ready);
    missingRuntime.value = result.media_gate?.worker && result.media_gate.runtime === false;
    if (!mediaReady.value) media.value = false;
    job.value = result.progress;
    lastError.value = result.last_error;
    if (finished) emit("refresh");
  } catch (e) { lastError.value = (e as Error).message; }
  finally {
    if (!unmounted && n === serial) timer = window.setTimeout(poll, running.value ? 1500 : 12000);
  }
}
onMounted(poll);
onUnmounted(() => { unmounted = true; clearTimeout(timer); });
let browseId = 0;
watch(() => props.roots.join("\n"), () => {
  ++browseId;
  loading.value = false;
  scope.value = [];
  parents.value = [];
  more.value = 0;
});
async function browse(next: string[], offset = 0) {
  const id = ++browseId;
  error.value = "";
  loading.value = true;
  try {
    const path = next[next.length - 1];
    const res = path ? await request("/api/library/folders?path=" + encodeURIComponent(path) + "&offset=" + offset) : null;
    const rows: string[] = res ? await res.json() : [];
    if (id !== browseId) return;
    folders.value = offset ? folders.value.concat(rows) : rows;
    more.value = Number(res?.headers.get("X-Next-Offset") || 0);
    parents.value = next;
  } catch (e) { if (id === browseId) error.value = (e as Error).message; }
  finally { if (id === browseId) loading.value = false; }
}
function toggle(path: string) {
  const had = scope.value.includes(path);
  scope.value = scope.value.filter(p => p !== path && !p.startsWith(path + "/") && !path.startsWith(p + "/"));
  if (!had) scope.value.push(path);
}
async function decide(action: "skip" | "slow" | "continue") {
  pending.value = true;
  error.value = "";
  try {
    await jsonRequest("/api/search/decision", "POST", { id: job.value?.decision_id, action });
  } catch (e) { error.value = (e as Error).message; }
  finally { await poll(); pending.value = false; }
}
async function action(stop: boolean) {
  pending.value = true;
  error.value = "";
  try {
    if (stop) await request("/api/search/stop", { method: "POST" });
    else {
      await jsonRequest("/api/search/reindex", "POST", { paths: scope.value, media: media.value, low_cpu: localStorage.getItem("pagent.media.lowCPU") === "1", refresh_media: media.value && refreshMedia.value });
      refreshMedia.value = false;
      running.value = true;
      choosing.value = true;
    }
    await poll();
  } catch (e) { error.value = (e as Error).message; }
  finally { pending.value = false; }
}
</script>

<template>
  <section ref="panel" v-if="expanded || running" class="surface index-panel">
    <div class="line">
      <h2 class="section-title">{{ tr("文件索引", "File indexing") }}</h2>
      <span class="status-tag" role="status">{{ phase }}</span>
      <button v-if="running" class="ghost outline push" :disabled="pending || job?.phase === 'stopping'" @click="action(true)">{{ tr("停止索引", "Stop") }}</button>
      <template v-else>
        <button class="ghost outline push" @click="roots.length ? choosing = !choosing : emit('shares')">
          <UiIcon name="files" />{{ choosing ? tr("隐藏目录", "Hide folders") : tr("选择文件夹", "Choose folders") }}
        </button>
        <button class="primary" :disabled="pending || !scope.length" @click="action(false)">{{ tr("开始索引", "Start indexing") }}</button>
      </template>
    </div>
    <p v-if="!running" class="hint">{{ tr("只扫描所选目录及子目录。文件未变且模型相同、索引完整时自动跳过。", "Only selected folders and their children are scanned. Unchanged files with complete indexes for the same model are skipped.") }}</p>
    <div v-if="!running" class="media-options">
      <label class="line">
        <input v-model="media" type="checkbox" :disabled="!mediaReady || pending" />
        {{ tr("本地媒体识别", "Local media analysis") }}
      </label>
      <p v-if="missingRuntime" class="notice" data-error="true">{{ tr("媒体运行依赖加载失败。请让管理员修复媒体组件，无需重复下载模型。", "Media dependencies failed to load. Ask an administrator to repair the runtime.") }}</p>
      <p class="hint" v-else-if="!mediaReady">{{ tr("需要本地媒体组件和本机向量模型。", "Requires the media worker and local embeddings.") }}</p>
      <p class="hint" v-else>{{ tr("图片和视频抽帧用 RapidOCR 识字、MobileNet 分类，音轨用 SenseVoice 转写。每个文件上限 1 GiB，音视频最长 1 小时。", "RapidOCR and MobileNet read and label images and sampled frames. SenseVoice transcribes speech. Up to 1 GiB and 1 hour per file.") }}</p>
      <label v-if="media" class="line"><input type="checkbox" v-model="refreshMedia" :disabled="pending" />{{ tr("本次重新识别所选目录中未变化的媒体", "Reprocess unchanged media in selected folders this time") }}</label>
      <p v-if="media" class="hint">{{ tr("仅在 NAS 上建立索引。聊天搜索命中的片段会发给当前聊天模型。", "Indexing runs on this NAS. Chat sends matching passages to the selected chat model.") }}</p>
    </div>
    <div v-if="choosing && !running" class="browse">
      <div class="line">
        <button class="ghost" :disabled="loading || !parents.length" @click="browse(parents.slice(0,-1))">← {{ tr("上一级", "Up") }}</button>
        <code>{{ parents[parents.length - 1] || tr("共享文件夹", "Shared folders") }}</code>
      </div>
      <p v-if="loading" role="status">{{ tr("正在读取目录…", "Loading…") }}</p>
      <p v-else-if="parents.length && !folders.length && !more" class="hint">{{ tr("没有子目录，返回上一级可勾选当前目录。","No children. Go up to select this folder.") }}</p>
      <div v-else class="folder-list">
        <div v-for="path in parents.length ? folders : roots" :key="path" class="line folder">
          <label><input type="checkbox" :checked="scope.includes(path)" @change="toggle(path)" /> {{ parents.length ? path.split('/').pop() : path }}</label>
          <button class="ghost" @click="browse([...parents,path])">{{ tr("子目录", "Open") }} →</button>
        </div>
      </div>
      <button v-if="more && !loading" class="ghost outline" @click="browse(parents, more)">
        {{ tr("继续查找子目录", "Look for more folders") }} · {{ more.toLocaleString() }} {{ tr("项已检查", "entries checked") }}
      </button>
    </div>
    <div v-if="scope.length && !running" class="line selection">
      <button v-for="p in scope" :key="p" class="ghost outline" @click="toggle(p)">{{ p }} ×</button>
    </div>
    <div v-if="job && job.phase !== 'idle'" class="metrics">
      <div class="hint">{{ tr("任务范围", "Scope") }} · {{ job.paths.join(" · ") }}</div>
      <div v-if="job.phase === 'waiting'" class="warning" role="alert">
        <strong>{{ tr("检测到超大目录", "Large folder detected") }} · {{ job.directory_total.toLocaleString() }} {{ tr("项", "entries") }}</strong>
        <p>{{ job.current }}</p>
        <p>{{ tr("遍历可能使文件管理器占用较高 CPU。跳过不会清除已有索引。低速模式会限制本次任务后续请求频率。", "Listing may use significant CPU. Skipping keeps existing index entries. Slow mode throttles the rest of this job.") }}</p>
        <div class="line">
          <button class="primary" :disabled="pending" @click="decide('skip')">{{ tr("跳过此目录", "Skip folder") }}</button>
          <button class="ghost outline" :disabled="pending" @click="decide('slow')">{{ tr("低速扫描", "Slow scan") }}</button>
          <button v-if="!job.slow" class="ghost" :disabled="pending" @click="decide('continue')">{{ tr("继续扫描", "Continue") }}</button>
        </div>
      </div>
      <template v-if="job.phase === 'discovering' || job.phase === 'waiting'">
        <PProgress v-if="job.directory_total" :max="job.directory_total" :value="job.directory_done" />
        <PProgress v-else />
        <div v-if="job.directory_total" class="line">
          <strong>{{ tr("当前目录", "This folder") }} {{ job.directory_done.toLocaleString() }} / {{ job.directory_total.toLocaleString() }} · {{ Math.floor(100 * job.directory_done / job.directory_total) }}%</strong>
          <span v-if="job.phase !== 'waiting' && job.directory_done < job.directory_total">{{ tr("本目录剩余", "Folder ETA") }} {{ duration(job.directory_eta) }}</span>
        </div>
      </template>
      <PProgress v-else :max="job.total || 1" :value="job.done" />
      <div class="line">
        <span>{{ tr("累计列出", "Listed") }} {{ job.listed.toLocaleString() }}</span>
        <strong v-if="job.phase === 'discovering' || job.phase === 'waiting'">{{ tr("可索引文件", "Eligible files") }} {{ job.total }}</strong>
        <strong v-else-if="!job.total">{{ tr("无可索引文件", "No eligible files") }}</strong>
        <strong v-else>{{ tr("已检查", "Checked") }} {{ job.done }} / {{ job.total }} · {{ job.total ? Math.floor(job.done * 100 / job.total) : 0 }}%</strong>
        <span v-if="job.excluded">{{ tr("已跳过目录", "Skipped folders") }} {{ job.excluded }}</span>
        <span v-if="job.slow && running" class="status-tag">{{ tr("低速", "Slow") }}</span>
        <span>{{ tr("本次成功", "Succeeded") }} {{ job.done - job.skipped - job.failed }}</span>
        <span>{{ tr("复用已有索引", "Reused indexes") }} {{ job.skipped }}</span>
        <span v-if="job.media">{{ tr("已识别媒体", "Media processed") }} {{ job.media_done }}</span>
        <span v-if="job.media_empty">{{ tr("无识别内容", "Empty results") }} {{ job.media_empty }}</span>
        <span v-if="job.failed">{{ tr("处理失败", "Failed") }} {{ job.failed }}</span>
        <span>{{ tr("已用", "Elapsed") }} {{ duration(job.elapsed) }}</span>
        <span v-if="job.phase === 'indexing'">{{ tr("预计剩余", "Remaining") }} {{ duration(job.eta) }}</span>
      </div>
      <MediaProgress v-if="job.media_step?.stage" :step="job.media_step" :low="job.low_cpu" />
      <div v-if="job.phase === 'indexing' && job.parts > 1" class="hint">
        {{ tr("当前文件分块", "Current file chunks") }} {{ job.parts_done }} / {{ job.parts }}
        <PProgress :value="job.parts_done" :max="job.parts" />
      </div>
      <button v-if="!running && job.failed && job.paths?.length" class="ghost outline" :disabled="pending || (job.media && !mediaReady)" @click="prepare(job.paths, job.media)">{{ tr("按原范围准备重试", "Prepare retry for the same folders") }}</button>
      <p v-if="job.last_failure" class="hint">{{ job.last_failure }}</p>
      <div v-if="job.current && job.phase !== 'waiting'" class="hint">{{ job.current }}</div>
    </div>
    <p v-if="error || lastError" role="alert" class="notice" data-error="true">{{ error || lastError }}</p>
  </section>
</template>

<style scoped>
.media-options { margin-block: .75rem; }
.media-options label { font-weight: 600; cursor: pointer; }
.media-options input { width: 1rem; height: 1rem; }
.media-options p { margin: .3rem 0 0 1.55rem; }
.warning { border: 1px solid #bf862c; border-radius: .7rem; padding: .9rem; margin: .7rem 0; background: #d9a1290f; }
.warning p { margin: .5rem 0; }
.index-panel { padding: 1rem 1.1rem; min-width: 0; overflow-wrap: anywhere; }
.line { display:flex; flex-wrap:wrap; align-items:center; gap:.55rem; }
.push { margin-left:auto; }
.hint { font-size:.84rem; opacity:.76; margin:.6rem 0 0; }
.browse,.metrics { border-top:1px solid var(--border); margin-top:.8rem; padding-top:.6rem; }
.folder-list { max-height:16rem; overflow:auto; }
.folder label { flex:1; min-width:0; cursor:pointer; padding:.45rem; }
.folder input,progress { accent-color:var(--accent); }
.selection { margin-top:.6rem; }
.selection button { white-space:normal; word-break:break-all; }
.metrics { font-size:.85rem; }
progress { display:block; width:100%; height:.8rem; margin:.65rem 0; }
</style>
