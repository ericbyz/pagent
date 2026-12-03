<script setup lang="ts">
import { onMounted, ref } from "vue";
import PToggle from "./pToggle.vue";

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
const busy = ref(false);
const error = ref("");
const savedFlash = ref("");
const expanded = ref<{ name: string; text: string; at: string } | null>(null);
const runningName = ref("");

const draft = ref({ name: "", interval_m: 60, prompt: "" });

async function load() {
  const resp = await fetch("/api/automations");
  if (resp.ok) tasks.value = await resp.json();
}

function genId(): string {
  return "t-" + Math.random().toString(36).slice(2, 10);
}

async function persist() {
  busy.value = true;
  error.value = "";
  savedFlash.value = "";
  const resp = await fetch("/api/automations", {
    method: "PUT",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ tasks: tasks.value }),
  });
  if (!resp.ok) {
    const j = await resp.json().catch(() => ({}));
    error.value = j.error ?? `HTTP ${resp.status}`;
  } else {
    savedFlash.value = "已保存";
  }
  busy.value = false;
}

function addTask() {
  tasks.value.push({
    id: genId(),
    name: draft.value.name || `任务 ${tasks.value.length + 1}`,
    interval_m: draft.value.interval_m,
    prompt: draft.value.prompt,
    enabled: true,
  });
  draft.value = { name: "", interval_m: 60, prompt: "" };
}

async function runNow(t: Task) {
  runningName.value = t.name;
  error.value = "";
  try {
    const resp = await fetch("/api/automations/run", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ prompt: t.prompt }),
    });
    const j = await resp.json().catch(() => ({}));
    expanded.value = { name: t.name, text: j.text ?? j.error ?? "(无返回)", at: new Date().toLocaleString() };
  } finally {
    runningName.value = "";
  }
}

function fmtTime(s?: string): string {
  if (!s) return "从未运行";
  return new Date(s).toLocaleString();
}

onMounted(load);
</script>

<template>
  <div class="auto-page">
    <section class="s-section">
      <h2>新建定时任务</h2>
      <p class="s-desc">按设定间隔自动执行一条 agent 提示词，结果记录在此页可查看。任务使用独立的 agent 会话执行。</p>
      <div class="s-card">
        <div class="s-row">
          <div class="s-info"><div class="s-title">任务名称</div><div class="s-sub">展示用途。</div></div>
          <input class="s-input" v-model="draft.name" placeholder="每日报盘" />
        </div>
        <div class="s-row">
          <div class="s-info"><div class="s-title">间隔（分钟）</div><div class="s-sub">两次执行之间的最小间隔。</div></div>
          <div class="s-input-unit">
            <input class="s-input num" v-model.number="draft.interval_m" type="number" min="1" />
            <span class="unit">min</span>
          </div>
        </div>
        <div class="s-row">
          <div class="s-info"><div class="s-title">提示词</div><div class="s-sub">到点后发给 agent 的完整指令。</div></div>
          <input class="s-input" v-model="draft.prompt" placeholder="检查 workspace 里的新文件并汇总" />
        </div>
      </div>
      <button class="primary" :disabled="!draft.name || !draft.prompt" @click="addTask">添加任务</button>
    </section>

    <section class="s-section">
      <h2>任务列表</h2>
      <div class="s-card" v-for="t in tasks" :key="t.id">
        <div class="s-row">
          <div class="s-info">
            <div class="s-title">
              {{ t.name }}
              <span class="badge" :data-on="t.enabled">{{ t.enabled ? "启用" : "停用" }}</span>
            </div>
            <div class="s-sub">
              每 {{ t.interval_m }} 分钟 · 上次运行 {{ fmtTime(t.last_run) }}
            </div>
          </div>
          <div class="ops">
            <p-toggle v-model="t.enabled" @update:model-value="persist" />
            <button class="ghost" :disabled="runningName === t.name" @click="runNow(t)">
              {{ runningName === t.name ? "运行中…" : "立即运行" }}
            </button>
            <button class="ghost danger-text" @click="tasks = tasks.filter((x) => x.id !== t.id)">删除</button>
          </div>
        </div>
        <div class="s-row" v-if="t.last_text">
          <div class="s-info">
            <div class="s-title">上次结果</div>
            <div class="s-sub result">{{ t.last_text }}</div>
          </div>
        </div>
      </div>
      <p v-if="tasks.length === 0" class="hint">还没有定时任务。</p>
    </section>

    <div v-if="expanded" class="modal-backdrop" @click.self="expanded = null">
      <div class="modal">
        <h2>{{ expanded.name }} · {{ expanded.at }}</h2>
        <pre class="result-pre">{{ expanded.text }}</pre>
        <div class="modal-actions">
          <button class="primary" @click="expanded = null">关闭</button>
        </div>
      </div>
    </div>

    <div class="save-row">
      <span v-if="savedFlash" class="saved">{{ savedFlash }}</span>
      <span v-if="error" class="err">{{ error }}</span>
      <button class="primary" :disabled="busy" @click="persist">{{ busy ? "保存中…" : "保存任务列表" }}</button>
    </div>
  </div>
</template>

<script lang="ts">
export default {};
</script>

<style scoped>
.auto-page {
  flex: 1; overflow-y: auto;
  width: 100%; max-width: 52rem; margin: 0 auto;
  padding: 1.4rem 2rem 5rem;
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
.s-info { min-width: 0; flex: 1; }
.s-title { font-weight: 600; font-size: .92rem; display: flex; align-items: center; gap: .5rem; }
.s-sub { font-size: .78rem; color: var(--text-dim); margin-top: .1rem; }
.s-sub.result { white-space: pre-wrap; max-height: 6rem; overflow-y: auto; }
.s-input { border: 1px solid var(--border); border-radius: .5rem; background: var(--bg-side); color: inherit; font: inherit; padding: .4rem .6rem; width: 15rem; max-width: 45vw; }
.s-input.num { width: 5.5rem; text-align: right; }
.s-input-unit { display: flex; align-items: center; gap: .35rem; }
.unit { font-size: .8rem; color: var(--text-dim); }
.badge { font-size: .68rem; border-radius: 999px; padding: .05rem .5rem; border: 1px solid var(--border); color: var(--text-dim); }
.badge[data-on="true"] { color: var(--accent); border-color: var(--accent); }
.ops { display: flex; align-items: center; gap: .4rem; }
.danger-text { color: var(--danger); }
.hint { opacity: .5; font-size: .88rem; }
.primary { background: var(--accent); color: #fff; border-radius: .5rem; padding: .45rem 1.2rem; }
.primary:disabled { opacity: .5; }
.saved { color: var(--accent); font-size: .85rem; }
.err { color: var(--danger); font-size: .85rem; }
.save-row { display: flex; justify-content: flex-end; align-items: center; gap: .8rem; }
.modal-backdrop { position: fixed; inset: 0; background: rgba(0,0,0,.5); display: grid; place-items: center; z-index: 20; }
.modal {
  background: var(--bg); border: 1px solid var(--border);
  border-radius: 1rem; padding: 1.3rem 1.5rem;
  width: min(40rem, 94vw); max-height: 80vh; overflow-y: auto;
  display: flex; flex-direction: column; gap: .8rem;
}
.modal h2 { margin: 0; font-size: 1.05rem; }
.modal-actions { display: flex; justify-content: flex-end; }
.result-pre {
  white-space: pre-wrap; overflow-wrap: anywhere;
  background: var(--bubble); border-radius: .6rem;
  padding: .8rem 1rem; margin: 0; font-size: .88rem;
  max-height: 24rem; overflow-y: auto;
}
</style>
