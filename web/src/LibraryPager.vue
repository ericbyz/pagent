<script setup lang="ts">
import { computed } from "vue";
import { t } from "./i18n";

const props = defineProps<{ page: number; size: number; total: number; busy: boolean }>();
const emit = defineEmits<{ page: [n: number]; size: [n: number] }>();
const pages = computed(() => Math.max(1, Math.ceil(props.total / props.size)));
const start = computed(() => (props.page - 1) * props.size + 1);

function jump(input: HTMLInputElement) {
  const n = input.valueAsNumber;
  input.value = String(props.page);
  if (Number.isInteger(n)) emit("page", Math.max(1, Math.min(n, pages.value)));
}
</script>

<template>
  <nav class="pagination" :aria-label="t('libPages')">
    <span>{{ start }}–{{ Math.min(page * size, total) }} / {{ total.toLocaleString() }} {{ t("libTotalItems") }}</span>
    <select class="field" :disabled="busy" :value="size" :aria-label="t('libPageSize').replace('{n}', String(size))"
      @change="emit('size', Number(($event.target as HTMLSelectElement).value))">
      <option v-for="n in [10, 20, 50, 100]" :key="n" :value="n">{{ t("libPageSize").replace("{n}", String(n)) }}</option>
    </select>
    <div v-if="pages > 1" class="jump">
      <button class="ghost" :disabled="busy || page <= 1" :aria-label="t('libPagePrev')" @click="emit('page', page - 1)">‹</button>
      <input class="field" type="number" min="1" :max="pages" :value="page" :disabled="busy"
        :aria-label="t('libJump')" @change="jump($event.target as HTMLInputElement)" @keydown.enter.prevent="($event.target as HTMLInputElement).blur()" />
      <span>/ {{ pages }}</span>
      <button class="ghost" :disabled="busy || page >= pages" :aria-label="t('libPageNext')" @click="emit('page', page + 1)">›</button>
    </div>
  </nav>
</template>

<style scoped>
.pagination,.jump { display:flex; align-items:center; gap:.55rem; }
.pagination { flex-wrap:wrap; padding:.55rem 1rem; justify-content:flex-end; color:var(--text-dim); font-size:.84rem; font-variant-numeric:tabular-nums; border-top:1px solid var(--border); }
.pagination > span { margin-right:auto; }
.field,.ghost { min-height:2rem; padding:.2rem .45rem; }
.ghost { min-width:2rem; font-size:1.3rem; line-height:1; }
input { width:4.2rem; text-align:center; appearance:textfield; }
input::-webkit-inner-spin-button { appearance:none; }
@container (max-width: 25rem) { .jump { flex:1 0 100%; justify-content:center; } }
</style>
