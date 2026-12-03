<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from "vue";

// Lightweight custom dropdown: styled panel, hover highlight, click-outside
// and Escape to close. No third-party dependency.
export interface SelectOption {
  value: string;
  label: string;
}

const props = defineProps<{
  modelValue: string;
  options: SelectOption[];
  placeholder?: string;
}>();
const emit = defineEmits<{ "update:modelValue": [string] }>();

const open = ref(false);
const rootEl = ref<HTMLElement | null>(null);

const current = () =>
  props.options.find((o) => o.value === props.modelValue)?.label ??
  props.placeholder ??
  "Select…";

function choose(v: string) {
  emit("update:modelValue", v);
  open.value = false;
}

function onDocClick(e: MouseEvent) {
  if (rootEl.value && !rootEl.value.contains(e.target as Node)) open.value = false;
}
function onKey(e: KeyboardEvent) {
  if (e.key === "Escape") open.value = false;
}
onMounted(() => {
  document.addEventListener("click", onDocClick);
  document.addEventListener("keydown", onKey);
});
onBeforeUnmount(() => {
  document.removeEventListener("click", onDocClick);
  document.removeEventListener("keydown", onKey);
});
</script>

<template>
  <div class="pselect" ref="rootEl">
    <button class="pselect-btn" :data-open="open" @click="open = !open">
      <span class="pselect-label">{{ current() }}</span>
      <span class="pselect-arrow" :data-open="open">▾</span>
    </button>
    <div class="pselect-panel" v-if="open">
      <button
        v-for="o in options"
        :key="o.value"
        class="pselect-item"
        :data-selected="o.value === modelValue"
        @click="choose(o.value)"
      >
        {{ o.label }}
        <span v-if="o.value === modelValue" class="pselect-check">✓</span>
      </button>
    </div>
  </div>
</template>

<style scoped>
.pselect { position: relative; display: inline-block; }
.pselect-btn {
  display: flex; align-items: center; justify-content: space-between; gap: .6rem;
  width: 100%; min-width: 10rem;
  border: 1px solid var(--border); border-radius: .5rem;
  background: var(--bg-side); color: inherit;
  padding: .42rem .6rem; font: inherit; font-size: .88rem;
  transition: border-color .15s;
}
.pselect-btn:hover, .pselect-btn[data-open="true"] { border-color: var(--accent); }
.pselect-label { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
.pselect-arrow { font-size: .7rem; color: var(--text-dim); transition: transform .15s; }
.pselect-arrow[data-open="true"] { transform: rotate(180deg); }
.pselect-panel {
  position: absolute; top: calc(100% + .25rem); left: 0; right: 0;
  background: var(--bg); border: 1px solid var(--border);
  border-radius: .6rem; overflow: hidden;
  box-shadow: 0 6px 20px rgba(0,0,0,.18);
  z-index: 40; max-height: 16rem; overflow-y: auto;
}
.pselect-item {
  display: flex; align-items: center; justify-content: space-between;
  width: 100%; text-align: left;
  padding: .45rem .7rem; font-size: .88rem;
}
.pselect-item:hover { background: var(--bg-hover); }
.pselect-item[data-selected="true"] { color: var(--accent); font-weight: 600; }
.pselect-check { margin-left: .5rem; }
</style>
