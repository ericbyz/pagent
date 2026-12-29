<script setup lang="ts">
import { computed, onMounted, ref, watch } from "vue";

import { request } from "./api";
import { chat } from "./chat";
import { confirmDialog } from "./dialog";
import PModal from "./PModal.vue";
import UiIcon from "./UiIcon.vue";

interface Skill {
  name: string;
  dir: string;
  description: string;
  builtin: boolean;
  market?: boolean;
}

interface Listing {
  name: string;
  title: string;
  category: string;
  summary: string;
  example: string;
  repository: string;
  folder: string;
  revision: string;
  license: string;
}

const emit = defineEmits<{ use: [name: string, example: string] }>();
const skills = ref<Skill[]>([]);
const market = ref<Listing[]>([]);
const view = ref<"market" | "mine">("market");
const isAdmin = ref(false);
const loading = ref(true);
const busy = ref("");
const error = ref("");
const notice = ref("");
const pickedFile = ref<File | null>(null);
const fileInput = ref<HTMLInputElement | null>(null);
const filter = ref("");
const category = ref("");
const detail = ref<InstanceType<typeof PModal>>();
const selected = ref<Listing>();
const files = ref<Record<string, string>>({});
const preview = ref("SKILL.md");
const detailError = ref("");
const installed = computed(() => new Map(skills.value.map(s => [s.name, s])));
const listings = computed(() => new Map(market.value.map(s => [s.name, s])));
const categories = computed(() => [...new Set(market.value.map(s => s.category))]);
const query = computed(() => filter.value.trim().toLowerCase());
const searchText = (item?: Listing) => item ? [item.title, item.name, item.summary, item.category, item.repository].join(" ") : "";
const results = computed(() => market.value.filter(s => (!category.value || s.category === category.value)
  && searchText(s).toLowerCase().includes(query.value)));
const mine = computed(() => skills.value.filter(s =>
  [s.name, s.description, s.market && searchText(listings.value.get(s.name))].join(" ").toLowerCase().includes(query.value)));
const locked = computed(() => !!busy.value || chat.streaming || loading.value);
const icons: Record<string, "chat" | "edit" | "file" | "display" | "image" | "model" | "skills" | "settings"> = {
  "meeting-minutes": "file", "internal-comms": "chat", "copy-editing": "edit",
  "documentation-writer": "file", "frontend-design": "display", "brand-guidelines": "image",
  "mentoring-juniors": "model", "to-questionnaire": "settings", "wait-what": "chat",
};

watch(view, () => { filter.value = ""; category.value = ""; notice.value = ""; });

async function load() {
  loading.value = true;
  error.value = "";
  try {
    const [meta, local, catalog] = await Promise.all([
      request("/api/auth"), request("/api/skills"), request("/api/skills/market"),
    ]);
    isAdmin.value = !!(await meta.json()).user?.admin;
    skills.value = await local.json();
    market.value = await catalog.json();
  } catch (e) {
    error.value = (e as Error).message;
  } finally {
    loading.value = false;
  }
}

async function inspect(item: Listing) {
  selected.value = item;
  files.value = {};
  preview.value = "SKILL.md";
  detailError.value = "";
  detail.value?.open();
  try {
    const data = await (await request("/api/skills/market/" + item.name)).json();
    if (selected.value === item) files.value = data;
  } catch (e) {
    if (selected.value === item) detailError.value = (e as Error).message;
  }
}

async function update(id: string, action: () => Promise<Response>, message: string) {
  if (locked.value) return;
  busy.value = id;
  error.value = notice.value = "";
  try {
    await action();
    pickedFile.value = null;
    notice.value = message;
    await load();
  } catch (e) {
    error.value = (e as Error).message;
  } finally {
    busy.value = "";
  }
}

function install(item: Listing) {
  detail.value?.close();
  void update(item.name, () => request("/api/skills/market/" + item.name, { method: "POST" }),
    "已安装「" + item.title + "」，点击试用可将示例填入对话框。");
}

function trySkill(name: string) {
  detail.value?.close();
  emit("use", name, installed.value.get(name)?.market ? listings.value.get(name)?.example ?? "" : "");
}

function pickFile(event: Event) {
  const field = event.target as HTMLInputElement;
  if (field.files?.[0]) pickedFile.value = field.files[0];
  field.value = "";
}

function upload() {
  const file = pickedFile.value;
  if (!file) return;
  const form = new FormData();
  form.append("file", file);
  void update("upload", () => request("/api/skills", { method: "POST", body: form }), "已安装 " + file.name);
}

async function remove(name: string) {
  const ok = await confirmDialog({
    title: "卸载技能", message: "「" + name + "」卸载后将不可用，同名内置技能会恢复生效。",
    confirmLabel: "卸载", danger: true,
  });
  if (ok) void update(name, () => request("/api/skills/" + encodeURIComponent(name), { method: "DELETE" }), "已卸载 " + name);
}

onMounted(load);
</script>

<template>
  <div class="page-scroll">
    <div class="page-content skills-page">
      <div class="toolbar">
        <div class="switcher">
          <button :aria-pressed="view === 'market'" @click="view = 'market'">技能市场 <small>{{ market.length }}</small></button>
          <button :aria-pressed="view === 'mine'" @click="view = 'mine'">我的技能 <small>{{ skills.length }}</small></button>
        </div>
        <label class="search field">
          <UiIcon name="search" />
          <input v-model="filter" type="search" aria-label="搜索技能" :placeholder="view === 'market' ? '搜索技能、用途或来源' : '搜索已安装的技能'" />
        </label>
        <button v-if="isAdmin" class="ghost outline upload" :disabled="locked" @click="fileInput?.click()"><UiIcon name="upload" />上传 ZIP</button>
        <input ref="fileInput" type="file" accept=".zip" hidden @change="pickFile" />
      </div>
      <div v-if="pickedFile" class="surface picker">
        <div><strong>{{ pickedFile.name }}</strong><p>压缩包根目录需包含 SKILL.md。上传会替换同名的本地技能。</p></div>
        <button class="ghost" :disabled="locked" @click="pickedFile = null">取消</button>
        <button class="primary" :disabled="locked" @click="upload">确认安装</button>
      </div>
      <p v-if="error" class="notice" data-error="true" role="alert">{{ error }}<button class="ghost" :disabled="locked" @click="load">刷新</button></p>
      <p v-else-if="notice" class="notice" role="status">{{ notice }}<button class="icon-button" aria-label="关闭提示" @click="notice = ''"><UiIcon name="close" /></button></p>
      <p v-if="chat.streaming" class="notice">对话正在生成回复，完成后可修改技能。</p>
      <div v-if="view === 'market'" class="filters">
        <button v-for="c in ['', ...categories]" :key="c" :aria-pressed="category === c" @click="category = c">{{ c || '全部' }}</button>
        <span>{{ isAdmin ? '可离线安装 · 仅当前账号生效' : '仅管理员可安装技能' }}</span>
      </div>
      <p v-if="loading && !market.length" class="surface empty-state" role="status">正在加载技能…</p>
      <template v-else-if="view === 'market'">
        <div v-if="results.length" class="skills-grid">
          <article v-for="item in results" :key="item.name" class="surface skill-card" :data-category="item.category">
            <div class="skill-top">
              <span class="skill-icon"><UiIcon :name="icons[item.name] ?? 'skills'" /></span>
              <div><h3><button @click="inspect(item)">{{ item.title }}</button></h3><code>{{ item.name }}</code></div>
              <span v-if="installed.has(item.name)" class="status-tag" data-on="true">{{ installed.get(item.name)?.market ? '已安装' : '已有同名' }}</span>
            </div>
            <p>{{ item.summary }}</p>
            <div class="card-foot">
              <button class="source" :title="item.repository" @click="inspect(item)">{{ item.repository.split('/')[0] }}</button>
              <button class="ghost" @click="inspect(item)">详情</button>
              <button v-if="installed.get(item.name)?.market" class="ghost outline" :disabled="locked" @click="trySkill(item.name)">试用<UiIcon name="forward" /></button>
              <button v-else-if="isAdmin && !installed.has(item.name)" class="install" :disabled="locked" @click="install(item)">
                <UiIcon name="plus" />{{ busy === item.name ? "安装中" : "安装" }}
              </button>
            </div>
          </article>
        </div>
        <p v-else-if="!error" class="surface empty-state">没有匹配的技能。<button class="link" @click="filter = ''; category = ''">清除筛选</button></p>
      </template>
      <template v-else>
        <div v-if="mine.length" class="skills-grid">
          <article v-for="s in mine" :key="s.dir" class="surface skill-card">
            <div class="skill-top">
              <span class="skill-icon"><UiIcon :name="icons[s.name] ?? 'skills'" /></span>
              <div><h3>{{ (s.market && listings.get(s.name)?.title) || s.name }}</h3><code v-if="s.market">{{ s.name }}</code></div>
              <span class="status-tag" :data-on="!s.builtin">{{ s.builtin ? '内置' : s.market ? '市场' : '本地' }}</span>
            </div>
            <p>{{ (s.market && listings.get(s.name)?.summary) || s.description || "暂无描述" }}</p>
            <div class="card-foot">
              <button v-if="isAdmin && !s.builtin" class="ghost danger-text" :disabled="locked" @click="remove(s.name)">卸载</button>
              <button class="ghost outline use" :disabled="locked" @click="trySkill(s.name)">试用<UiIcon name="forward" /></button>
            </div>
          </article>
        </div>
        <p v-else-if="!error" class="surface empty-state">{{ skills.length ? "没有匹配的技能" : "暂无技能" }}</p>
      </template>
    </div>
    <PModal ref="detail" :title="selected?.title" wide @close="selected = undefined">
      <div v-if="selected" class="detail">
        <div class="meta">
          <a :href="'https://github.com/' + selected.repository + '/tree/' + selected.revision + '/' + selected.folder" target="_blank" rel="noopener noreferrer">
            {{ selected.repository }} ↗
          </a>
          <code>{{ selected.revision.slice(0, 8) }}</code><span>{{ selected.license }}</span>
        </div>
        <p>{{ selected.summary }}</p>
        <div class="example"><strong>试用示例</strong><p>{{ selected.example }}</p></div>
        <div class="file-row">
          <strong>安装内容</strong>
          <select v-if="files['SKILL.md']" v-model="preview" class="field" aria-label="查看技能文件">
            <option v-for="path in ['SKILL.md', ...Object.keys(files).filter(f => f !== 'SKILL.md')]" :key="path">{{ path }}</option>
          </select>
        </div>
        <pre :key="preview">{{ detailError || files[preview] || "正在读取内容…" }}</pre>
        <div class="detail-actions">
          <span>{{ installed.has(selected.name) && !installed.get(selected.name)?.market ? '已有同名技能，不会覆盖。' : '技能沿用当前的工具权限设置。' }}</span>
          <button v-if="installed.get(selected.name)?.market" class="primary" :disabled="locked" @click="trySkill(selected.name)">在对话中试用</button>
          <button v-else-if="isAdmin && !installed.has(selected.name)" class="primary" :disabled="locked || !files['SKILL.md']" @click="install(selected)">安装技能</button>
        </div>
      </div>
    </PModal>
  </div>
</template>

<style scoped>
.skills-page { max-width: 86rem; margin: 0 auto; display: grid; gap: 1.25rem; grid-template-columns: minmax(0, 1fr); }
.toolbar, .switcher, .filters, .search, .skill-top, .card-foot, .picker, .meta, .file-row, .detail-actions { display: flex; align-items: center; gap: .65rem; }
.toolbar, .filters, .picker, .meta, .detail-actions { flex-wrap: wrap; }
.switcher { gap: 1.4rem; margin-right: auto; }
.switcher button { padding: .45rem 0; font-size: 1.08rem; font-weight: 650; color: var(--text-dim); border-bottom: 2px solid transparent; }
.switcher small { font-size: .8rem; font-weight: 500; }
.switcher [aria-pressed="true"] { border-color: var(--accent); color: var(--accent); }
.search { flex: 0 1 18rem; min-width: 10rem; color: var(--text-dim); }
.search:focus-within { border-color: var(--accent); }
.search input { flex: 1; min-width: 0; outline: none; color: var(--text); background: none; border: none; padding: 0; }
.filters { gap: .35rem; }
.filters button { padding: .34rem .82rem; border-radius: 1rem; color: var(--text-dim); font-size: .88rem; }
.filters button:hover { background: var(--bg-hover); }
.filters [aria-pressed="true"] { color: var(--accent); background: var(--accent-soft); font-weight: 650; }
.filters span, .detail-actions span { margin-left: auto; color: var(--text-dim); font-size: .82rem; }
.picker { padding: 1rem; }
.picker div { flex: 1; min-width: 10rem; overflow-wrap: anywhere; }
.skills-grid { display: grid; gap: 1rem; grid-template-columns: repeat(auto-fill, minmax(min(100%, 20rem), 1fr)); }
.skill-card { display: flex; flex-direction: column; gap: 1rem; padding: 1.2rem; }
.skill-card:hover { border-color: color-mix(in srgb, var(--accent) 40%, var(--border)); }
.skill-top > div { min-width: 0; overflow-wrap: anywhere; }
.skill-top h3 { margin: 0; font-size: 1.04rem; line-height: 1.4; }
.skill-top h3 button, .source { padding: 0; text-align: left; }
.skill-top h3 button:hover, .source:hover { color: var(--accent); text-decoration: underline; }
.skill-top code, .source { color: var(--text-dim); font-size: .8rem; }
.skill-top code { font-family: var(--mono); }
.skill-top .status-tag, .use { margin-left: auto; }
.skill-icon { flex: none; display: grid; place-items: center; width: 2.8rem; height: 2.8rem; border-radius: .75rem; background: var(--accent-soft); color: var(--accent); font-size: 1.25rem; }
[data-category="写作编辑"] .skill-icon { background: light-dark(#e6effe,#223a55); color: light-dark(#325d98,#a6caff); }
[data-category="学习开发"] .skill-icon { background: light-dark(#eeeaff,#35304e); color: light-dark(#7050b3,#c6baff); }
[data-category="设计创意"] .skill-icon { background: light-dark(#ffefdf,#4b3421); color: light-dark(#9c571f,#ffce97); }
p { margin: 0; overflow-wrap: anywhere; color: var(--text-dim); font-size: .9rem; line-height: 1.65; }
.card-foot { margin-top: auto; gap: .35rem; flex-wrap: wrap; }
.source { margin-right: auto; overflow-wrap: anywhere; }
.card-foot .ghost, .install { font-size: .85rem; padding: .35rem .65rem; min-height: 2rem; gap: .25rem; }
.install { display: flex; align-items: center; border-radius: .55rem; color: var(--accent); background: var(--accent-soft); font-weight: 600; }
.install:hover:not(:disabled) { background: var(--primary); color: white; }
.detail { display: grid; grid-template-columns: minmax(0, 1fr); gap: .85rem; }
.meta { font-size: .83rem; color: var(--text-dim); overflow-wrap: anywhere; }
.meta a { color: var(--accent); }
.example { background: var(--bubble); padding: .8rem; border-radius: .55rem; }
.example p { margin-top: .25rem; color: var(--text); }
.file-row { justify-content: space-between; }
.file-row select { max-width: 65%; font-size: .85rem; }
pre { margin: 0; max-height: 31vh; overflow: auto; border: 1px solid var(--border); border-radius: .55rem; padding: .8rem; white-space: pre-wrap; overflow-wrap: anywhere; font: .82rem/1.55 var(--mono); }
.detail-actions span { margin: 0 auto 0 0; }
@media(max-width: 60rem) { .switcher { width: 100%; } .filters span { width: 100%; margin-top: .35rem; } }
</style>
