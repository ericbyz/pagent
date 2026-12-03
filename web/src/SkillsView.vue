<script setup lang="ts">
import { onMounted, ref } from "vue";

interface Skill {
  name: string;
  dir: string;
  description: string;
  builtin: boolean;
}

const skills = ref<Skill[]>([]);
const busy = ref(false);
const error = ref("");
const savedFlash = ref("");
const pickedName = ref("");

async function load() {
  const resp = await fetch("/api/skills");
  if (resp.ok) skills.value = await resp.json();
}

const pickedFile = ref<File | null>(null);

const pickedFileInput = ref<HTMLInputElement | null>(null);

function pickFile(e: Event) {
  const input = e.target as HTMLInputElement;
  const f = input.files?.[0];
  if (!f) return;
  pickedName.value = f.name;
  pickedFile.value = f;
}

async function upload() {
  if (!pickedFile.value) return;
  busy.value = true;
  error.value = "";
  savedFlash.value = "";
  const form = new FormData();
  form.append("file", pickedFile.value);
  const resp = await fetch("/api/skills", { method: "POST", body: form });
  if (!resp.ok) {
    const j = await resp.json().catch(() => ({}));
    error.value = j.error ?? `HTTP ${resp.status}`;
  } else {
    savedFlash.value = `已安装 ${pickedName.value}`;
    pickedFile.value = null;
    pickedName.value = "";
    if (pickedFileInput.value) pickedFileInput.value.value = "";
    await load();
  }
  busy.value = false;
}

async function remove(name: string) {
  if (!confirm(`卸载技能 ${name}？`)) return;
  busy.value = true;
  error.value = "";
  savedFlash.value = "";
  const resp = await fetch(`/api/skills/${encodeURIComponent(name)}`, { method: "DELETE" });
  if (!resp.ok) {
    const j = await resp.json().catch(() => ({}));
    error.value = j.error ?? `HTTP ${resp.status}`;
  } else {
    savedFlash.value = `已卸载 ${name}`;
  }
  await load();
  busy.value = false;
}

onMounted(load);
</script>

<template>
  <div class="skills-page">
    <section class="s-section">
      <h2>安装技能</h2>
      <p class="s-desc">
        技能是 Agent Skills 格式（含 SKILL.md 的目录打包为 zip）——与 Claude Code、
        Codex、OpenClaw 生态通用。安装后 agent 立即可用，同名覆盖内置技能。
      </p>
      <div class="s-card">
        <div class="s-row">
          <div class="s-info">
            <div class="s-title">{{ pickedName || "选择技能包（.zip）" }}</div>
            <div class="s-sub">上传前会校验包结构与路径安全，SKILL.md 必须位于压缩包根目录。</div>
          </div>
          <div class="upload-cluster">
            <label class="primary upload-label">
              选择文件
              <input ref="pickedFileInput" type="file" accept=".zip" hidden @change="pickFile($event)" />
            </label>
            <button class="primary" :disabled="busy || !pickedFile" @click="upload">
              {{ busy ? "安装中…" : "安装" }}
            </button>
          </div>
        </div>
      </div>
    </section>

    <section class="s-section">
      <h2>已装技能</h2>
      <p class="s-desc">内置技能随应用发布（只读）；已装技能可卸载，同名时优先于内置技能生效。</p>
      <div class="s-card" v-for="s in skills" :key="s.dir">
        <div class="s-row">
          <div class="s-info">
            <div class="s-title">
              {{ s.name }}
              <span class="badge" :data-builtin="s.builtin">{{ s.builtin ? "内置" : "已安装" }}</span>
            </div>
            <div class="s-sub">{{ s.description || "（无描述）" }}</div>
          </div>
          <button v-if="!s.builtin" class="ghost danger-text" :disabled="busy" @click="remove(s.name)">卸载</button>
        </div>
      </div>
      <p v-if="skills.length === 0" class="s-desc">尚未发现任何技能。</p>
    </section>

    <div class="flash-row">
      <span v-if="savedFlash" class="saved">{{ savedFlash }}</span>
      <span v-if="error" class="err">{{ error }}</span>
    </div>
  </div>
</template>

<style scoped>
.skills-page {
  flex: 1; overflow-y: auto;
  width: 100%; max-width: 52rem; margin: 0 auto;
  padding: 1.4rem 2rem 3rem;
  display: flex; flex-direction: column; gap: 1.4rem;
}
.s-section h2 { margin: 0 0 .2rem; font-size: 1.05rem; }
.s-desc { margin: 0 0 .7rem; font-size: .84rem; color: var(--text-dim); }
.s-card {
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: .9rem;
  padding: 0 .2rem;
  margin-bottom: .7rem;
}
.s-row {
  display: flex; align-items: center; justify-content: space-between;
  gap: 1rem; padding: .75rem .9rem;
}
.s-row + .s-row { border-top: 1px solid var(--border); }
.s-info { min-width: 0; }
.s-title { font-weight: 600; font-size: .92rem; display: flex; align-items: center; gap: .5rem; }
.s-sub { font-size: .78rem; color: var(--text-dim); margin-top: .1rem; }
.badge {
  font-size: .68rem; font-weight: 400;
  border-radius: 999px; padding: .05rem .5rem;
  border: 1px solid var(--border); color: var(--text-dim);
}
.badge[data-builtin="false"] { color: var(--accent); border-color: var(--accent); }
.upload-cluster { display: flex; align-items: center; gap: .5rem; }
.upload-label {
  background: var(--bg-side); border: 1px solid var(--border);
  border-radius: .5rem; padding: .42rem .8rem;
  cursor: pointer; font-size: .88rem;
}
.upload-label:hover { border-color: var(--accent); }
.primary { background: var(--accent); color: #fff; border-radius: .5rem; padding: .42rem 1rem; }
.primary:disabled { opacity: .5; cursor: default; }
.danger-text { color: var(--danger); }
.flash-row { display: flex; flex-direction: column; gap: .3rem; }
.saved { color: var(--accent); font-size: .85rem; }
.err { color: var(--danger); font-size: .85rem; }
</style>
