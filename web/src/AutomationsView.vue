<script setup lang="ts">
import { computed, nextTick, onMounted, ref } from "vue";

import { jsonRequest, request } from "./api";
import PToggle from "./pToggle.vue";
import UiIcon from "./UiIcon.vue";

interface Task {
  id: string;
  name: string;
  interval_m: number;
  prompt: string;
  enabled: boolean;
  last_run?: string;
  last_text?: string;
}

const tasks = ref<Task[]>([]);
const loading = ref(true);
const loaded = ref(false);
const busy = ref(false);
const error = ref("");
const savedFlash = ref("");
const result = ref<{ name: string; text: string; at: string } | null>(null);
const resultDialog = ref<HTMLDialogElement | null>(null);
const runningId = ref("");
const draft = ref({ name: "", interval_m: 60, prompt: "" });
const validDraft = computed(() => draft.value.name.trim() && draft.value.prompt.trim() &&
  Number.isInteger(draft.value.interval_m) && draft.value.interval_m > 0);

async function load() {
  loading.value = true;
  error.value = "";
  try {
    const response = await request("/api/automations");
    tasks.value = (await response.json()) ?? [];
    loaded.value = true;
  } catch (e) {
    error.value = (e as Error).message;
  } finally {
    loading.value = false;
  }
}

async function persist(next: Task[], feedback: string) {
  if (!loaded.value || busy.value) return false;
  busy.value = true;
  error.value = "";
  savedFlash.value = "";
  try {
    const response = await jsonRequest("/api/automations", "PUT", { tasks: next });
    tasks.value = (await response.json()) ?? [];
    savedFlash.value = feedback;
    return true;
  } catch (e) {
    error.value = (e as Error).message;
    return false;
  } finally {
    busy.value = false;
  }
}

async function addTask() {
  if (!validDraft.value) return;
  const next = {
    id: "t-" + Math.random().toString(36).slice(2, 10),
    name: draft.value.name.trim(),
    interval_m: draft.value.interval_m,
    prompt: draft.value.prompt.trim(),
    enabled: true,
  };
  if (await persist([...tasks.value, next], "任务已添加")) {
    draft.value = { name: "", interval_m: 60, prompt: "" };
  }
}

function setEnabled(task: Task, enabled: boolean) {
  void persist(tasks.value.map((item) => item.id === task.id ? { ...item, enabled } : item), enabled ? "任务已启用" : "任务已停用");
}

function remove(task: Task) {
  if (confirm(`删除任务「${task.name}」？`)) {
    void persist(tasks.value.filter((item) => item.id !== task.id), "任务已删除");
  }
}

async function runNow(task: Task) {
  if (runningId.value) return;
  runningId.value = task.id;
  error.value = "";
  savedFlash.value = "";
  try {
    const response = await jsonRequest("/api/automations/run", "POST", { prompt: task.prompt });
    const body = await response.json();
    result.value = { name: task.name, text: body.text || "本次运行没有返回内容。", at: new Date().toLocaleString() };
    await nextTick();
    resultDialog.value?.showModal();
  } catch (e) {
    error.value = (e as Error).message;
  } finally {
    runningId.value = "";
  }
}

onMounted(load);
</script>

<template>
  <div class="page-scroll">
    <div class="page-content automation-page">
      <div v-if="error || savedFlash" class="notice" :data-error="!!error" :role="error ? 'alert' : 'status'">
        {{ error || savedFlash }}
        <button v-if="!loaded && !loading" class="ghost" @click="load">重试</button>
        <button v-else class="icon-button" aria-label="关闭提示" @click="error = ''; savedFlash = ''"><UiIcon name="close" /></button>
      </div>
      <div class="automation-grid">
        <section aria-labelledby="new-task-label">
          <h2 id="new-task-label" class="section-title">新建定时任务</h2>
          <p class="section-desc">在独立会话中按间隔运行提示词。</p>
          <form class="surface task-form" @submit.prevent="addTask">
            <label>任务名称<input v-model="draft.name" class="field" placeholder="例如：每日巡检" :disabled="busy" required /></label>
            <label>间隔（分钟）<input v-model.number="draft.interval_m" class="field" type="number" min="1" step="1" :disabled="busy" required /></label>
            <label>提示词<textarea v-model="draft.prompt" class="field" rows="4" placeholder="检查 workspace 里的新文件并汇总" :disabled="busy" required></textarea></label>
            <button class="primary" :disabled="!validDraft || !loaded || busy"><UiIcon name="plus" />{{ busy ? "保存中…" : "添加任务" }}</button>
          </form>
        </section>

        <section aria-labelledby="tasks-label">
          <h2 id="tasks-label" class="section-title">任务列表</h2>
          <p class="section-desc">{{ loaded ? tasks.length + " 项任务" : "查看运行状态与最近结果。" }}</p>
          <p v-if="loading" class="surface empty-state" role="status">正在读取任务…</p>
          <p v-else-if="loaded && !tasks.length" class="surface empty-state"><UiIcon name="automations" />暂无定时任务</p>
          <article v-for="task in tasks" :key="task.id" class="surface task-card">
            <div class="task-top">
              <h3>{{ task.name }}</h3>
              <span class="status-tag" :data-on="task.enabled">{{ task.enabled ? "启用" : "停用" }}</span>
              <PToggle :model-value="task.enabled" :disabled="busy" :aria-label="'启用 ' + task.name" @update:model-value="setEnabled(task, $event)" />
            </div>
            <p class="task-meta">每 {{ task.interval_m }} 分钟 · {{ task.last_run ? "上次运行 " + new Date(task.last_run).toLocaleString() : "从未运行" }}</p>
            <p class="task-prompt">{{ task.prompt }}</p>
            <details v-if="task.last_text" class="task-result">
              <summary>上次运行结果</summary>
              <pre>{{ task.last_text }}</pre>
            </details>
            <div class="task-actions">
              <button class="ghost outline" :disabled="!!runningId || busy" @click="runNow(task)">{{ runningId === task.id ? "运行中…" : "立即运行" }}</button>
              <button class="icon-button danger-text" :disabled="busy || runningId === task.id" :aria-label="'删除 ' + task.name" title="删除任务" @click="remove(task)"><UiIcon name="trash" /></button>
            </div>
          </article>
        </section>
      </div>
    </div>

    <dialog ref="resultDialog" class="result-dialog surface" aria-labelledby="result-title" @close="result = null">
      <template v-if="result">
        <h2 id="result-title" class="section-title">{{ result.name }}</h2>
        <p class="task-meta">{{ result.at }}</p>
        <pre class="run-result">{{ result.text }}</pre>
        <form method="dialog" class="task-actions"><button class="primary">关闭</button></form>
      </template>
    </dialog>
  </div>
</template>

<style scoped>
.automation-page { display: grid; gap: 1rem; }
.automation-grid { display: grid; grid-template-columns: minmax(0, 2fr) minmax(0, 3fr); gap: 1.4rem; align-items: start; }
.task-form, .task-card { display: grid; gap: .7rem; padding: 1rem; }
.task-form label { display: grid; gap: .35rem; font-weight: 600; }
.task-form textarea { resize: vertical; min-height: 5rem; }
.task-form .primary { justify-self: end; }
.task-card + .task-card { margin-top: .65rem; }
.task-top, .task-actions { display: flex; align-items: center; gap: .5rem; }
.task-top h3 { flex: 1; min-width: 0; overflow-wrap: anywhere; margin: 0; font-size: 1rem; }
.task-meta, .task-prompt { margin: 0; color: var(--text-dim); font-size: .85rem; overflow-wrap: anywhere; }
.task-prompt { white-space: pre-wrap; }
.task-result { border-top: 1px solid var(--border); padding-top: .55rem; }
.task-result summary { cursor: pointer; color: var(--accent); }
.task-result pre, .run-result { white-space: pre-wrap; overflow-wrap: anywhere; background: var(--canvas); border-radius: .55rem; padding: .7rem; font: .86rem/1.6 var(--mono); }
.task-result pre { max-height: 14rem; overflow: auto; margin: .5rem 0 0; }
.task-actions { justify-content: flex-end; }
.result-dialog { width: min(38rem, calc(100vw - 2rem)); max-height: 85dvh; color: var(--text); padding: 1.15rem; }
.result-dialog::backdrop { background: #08140eb0; }
.result-dialog .task-meta { margin-top: .35rem; }
</style>
