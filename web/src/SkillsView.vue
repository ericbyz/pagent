<script setup lang="ts">
import { computed, onMounted, ref } from "vue";

import { API_BASE, request } from "./api";
import { confirmDialog } from "./dialog";
import UiIcon from "./UiIcon.vue";

interface Skill {
  name: string;
  dir: string;
  description: string;
  builtin: boolean;
}

const skills = ref<Skill[]>([]);
// 技能安装是全局资源（authz Phase C）：仅 TOS 管理员可见安装入口
const isAdmin = ref(false);
const loading = ref(true);
const busy = ref(false);
const error = ref("");
const savedFlash = ref("");
const pickedFile = ref<File | null>(null);
const fileInput = ref<HTMLInputElement | null>(null);
const filter = ref("");
const filteredSkills = computed(() => {
  const query = filter.value.trim().toLowerCase();
  return skills.value.filter((skill) => (skill.name + " " + skill.description).toLowerCase().includes(query));
});

async function load() {
  try {
    const meta = await fetch(API_BASE + "/api/auth", { credentials: "include" }).then((r) => r.json());
    isAdmin.value = !!meta.user?.admin;
  } catch {
    /* identity unknown: hide the admin entry (fail closed) */
  }
  loading.value = true;
  error.value = "";
  try {
    const response = await request("/api/skills");
    skills.value = (await response.json()) ?? [];
  } catch (e) {
    error.value = (e as Error).message;
  } finally {
    loading.value = false;
  }
}

function pickFile(event: Event) {
  const field = event.target as HTMLInputElement;
  if (field.files?.[0]) pickedFile.value = field.files[0];
  field.value = "";
}

async function update(action: () => Promise<unknown>, message: string) {
  if (busy.value) return false;
  busy.value = true;
  error.value = "";
  savedFlash.value = "";
  try {
    await action();
    savedFlash.value = message;
    await load();
    return true;
  } catch (e) {
    error.value = (e as Error).message;
    return false;
  } finally {
    busy.value = false;
  }
}

async function upload() {
  const file = pickedFile.value;
  if (!file) return;
  const form = new FormData();
  form.append("file", file);
  if (await update(() => request("/api/skills", { method: "POST", body: form }), `已安装 ${file.name}`)) {
    pickedFile.value = null;
  }
}

async function remove(name: string) {
  const ok = await confirmDialog({
    title: "卸载技能",
    message: `「${name}」卸载后将不可用，同名内置技能会恢复生效。`,
    confirmLabel: "卸载",
    danger: true,
  });
  if (ok) void update(() => request("/api/skills/" + encodeURIComponent(name), { method: "DELETE" }), `已卸载 ${name}`);
}

onMounted(load);
</script>

<template>
  <div class="page-scroll">
    <div class="page-content skills-page">
      <div v-if="error" class="notice" data-error="true" role="alert">{{ error }}<button class="ghost" :disabled="busy || loading" @click="load">刷新列表</button></div>
      <p v-if="savedFlash" class="notice" role="status">{{ savedFlash }}</p>

      <section v-if="isAdmin" aria-labelledby="install-label" class="surface install-card">
        <span class="install-icon"><UiIcon name="upload" /></span>
        <div class="install-text">
          <h2 id="install-label" class="section-title">安装技能</h2>
          <p>上传 Agent Skills 格式的 ZIP 文件，压缩包根目录需包含 SKILL.md。</p>
          <p v-if="pickedFile" class="selected-file"><UiIcon name="file" />{{ pickedFile.name }}</p>
        </div>
        <div class="install-actions">
          <input ref="fileInput" type="file" accept=".zip" hidden @change="pickFile" />
          <button class="ghost outline" :disabled="busy" @click="fileInput?.click()">{{ pickedFile ? "更换文件" : "选择文件" }}</button>
          <button class="primary" :disabled="busy || !pickedFile" @click="upload">{{ busy && pickedFile ? "处理中…" : "安装" }}</button>
        </div>
      </section>

      <section aria-labelledby="skills-label">
        <div class="skills-header">
          <div>
            <h2 id="skills-label" class="section-title">技能库 <span v-if="!loading" class="status-tag">{{ skills.length }}</span></h2>
            <p class="section-desc">用户安装的技能优先于同名内置技能。</p>
          </div>
          <input v-if="skills.length" v-model="filter" class="field" type="search" aria-label="筛选技能" placeholder="按名称或描述筛选" />
        </div>
        <p v-if="loading" class="surface empty-state" role="status">正在读取技能…</p>
        <div v-else-if="filteredSkills.length" class="skills-grid">
          <article v-for="skill in filteredSkills" :key="skill.dir" class="surface skill-card">
            <div class="skill-top">
              <span class="skill-icon"><UiIcon name="skills" /></span>
              <h3>{{ skill.name }}</h3>
              <span class="status-tag" :data-on="!skill.builtin">{{ skill.builtin ? "内置" : "已安装" }}</span>
            </div>
            <p>{{ skill.description || "暂无描述" }}</p>
            <button v-if="!skill.builtin" class="ghost danger-text" :disabled="busy" :aria-label="'卸载 ' + skill.name" @click="remove(skill.name)">卸载</button>
          </article>
        </div>
        <p v-else-if="!error" class="surface empty-state"><UiIcon name="skills" />{{ skills.length ? "没有匹配的技能" : "暂无技能" }}</p>
      </section>
    </div>
  </div>
</template>

<style scoped>
.skills-page { display: grid; gap: 1.3rem; }
.install-card { display: flex; align-items: center; gap: .85rem; flex-wrap: wrap; padding: 1.15rem; }
.install-icon, .skill-icon { display: grid; place-items: center; flex: none; border-radius: .55rem; background: var(--accent-soft); color: var(--accent); }
.install-icon { width: 2.75rem; height: 2.75rem; font-size: 1.2rem; }
.install-text { flex: 1 1 14rem; min-width: 0; }
.install-text p, .skill-card p { margin: .35rem 0 0; color: var(--text-dim); overflow-wrap: anywhere; }
.install-text .selected-file { display: flex; align-items: center; gap: .35rem; color: var(--accent); }
.install-actions { display: flex; flex-wrap: wrap; gap: .45rem; }
.skills-header { display: flex; flex-wrap: wrap; align-items: center; justify-content: space-between; gap: .55rem; margin-bottom: .7rem; }
.skills-header .section-desc { margin-bottom: 0; }
.skills-grid { display: grid; grid-template-columns: repeat(auto-fill, minmax(min(100%, 17rem), 1fr)); gap: .7rem; }
.skill-card { display: flex; flex-direction: column; align-items: stretch; gap: .4rem; padding: .9rem; }
.skill-top { display: flex; align-items: center; gap: .55rem; }
.skill-top h3 { flex: 1; min-width: 0; margin: 0; font: 650 .95rem/1.4 var(--mono); overflow-wrap: anywhere; }
.skill-icon { width: 2rem; height: 2rem; }
.skill-card .ghost { align-self: end; margin-top: auto; }
.skill-card p { font-size: .87rem; }
</style>
