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
const fileEl = ref<HTMLInputElement | null>(null);

async function load() {
  const resp = await fetch("/api/skills");
  if (resp.ok) skills.value = await resp.json();
}

async function upload() {
  const f = fileEl.value?.files?.[0];
  if (!f) return;
  busy.value = true;
  error.value = "";
  const form = new FormData();
  form.append("file", f);
  const resp = await fetch("/api/skills", { method: "POST", body: form });
  if (!resp.ok) {
    const j = await resp.json().catch(() => ({}));
    error.value = j.error ?? `HTTP ${resp.status}`;
  } else {
    if (fileEl.value) fileEl.value.value = "";
    await load();
  }
  busy.value = false;
}

async function remove(name: string) {
  busy.value = true;
  const resp = await fetch(`/api/skills/${encodeURIComponent(name)}`, { method: "DELETE" });
  if (!resp.ok) {
    const j = await resp.json().catch(() => ({}));
    error.value = j.error ?? `HTTP ${resp.status}`;
  }
  await load();
  busy.value = false;
}

onMounted(load);
</script>

<template>
  <section class="skills">
    <div class="upload-row">
      <input ref="fileEl" type="file" accept=".zip" />
      <button :disabled="busy || !fileEl?.files?.length" @click="upload">
        {{ busy ? "Working…" : "Install skill (zip)" }}
      </button>
    </div>
    <p v-if="error" class="error">{{ error }}</p>
    <p class="hint">
      Skills are Agent Skills (SKILL.md folders) — the same format Claude Code,
      Codex and OpenClaw use. Built-in ones ship with the app; installed ones
      are yours and override built-ins on name collisions.
    </p>

    <div v-for="s in skills" :key="s.dir" class="skill">
      <div class="skill-head">
        <span class="skill-name">{{ s.name }}</span>
        <span class="badge" :data-builtin="s.builtin">{{ s.builtin ? "built-in" : "installed" }}</span>
        <button v-if="!s.builtin" class="ghost danger-btn" :disabled="busy" @click="remove(s.name)">
          Remove
        </button>
      </div>
      <p class="skill-desc">{{ s.description || "(no description)" }}</p>
    </div>
    <p v-if="skills.length === 0" class="hint">No skills discovered.</p>
  </section>
</template>

<style scoped>
.skills { flex: 1; overflow-y: auto; display: flex; flex-direction: column; gap: .6rem; padding: .5rem 0; }
.upload-row { display: flex; gap: .5rem; align-items: center; }
.upload-row input { font-size: .85rem; color: inherit; }
.hint { font-size: .8rem; opacity: .6; margin: 0; }
.error { color: #b3261e; font-size: .85rem; margin: 0; }
.skill { border: 1px solid rgba(127,127,127,.25); border-radius: .7rem; padding: .55rem .8rem; background: #fff; }
@media (prefers-color-scheme: dark) { .skill { background: #1a2029; } }
.skill-head { display: flex; align-items: center; gap: .5rem; }
.skill-name { font-weight: 600; }
.badge { font-size: .7rem; border-radius: 999px; padding: .05rem .5rem; border: 1px solid rgba(127,127,127,.4); opacity: .8; }
.badge[data-builtin="false"] { color: #1a7f4b; border-color: #1a7f4b88; }
.danger-btn { margin-left: auto; color: #b3261e; }
.skill-desc { margin: .25rem 0 0; font-size: .85rem; opacity: .8; }
</style>
