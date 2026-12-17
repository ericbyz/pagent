<script setup lang="ts">
defineProps<{
  model: { id: string; size: number; installed: boolean };
  profile?: [string, string, string];
  active: boolean;
}>();
</script>

<template>
  <div class="s-row local-row">
    <span class="local-mark" aria-hidden="true">{{ profile?.[0] ?? model.id.charAt(0) }}</span>
    <div class="model-info">
      <div class="model-title">{{ profile?.[1] ?? model.id }}</div>
      <div v-if="profile" class="model-sub">{{ profile[2] }}</div>
      <div class="model-sub">{{ model.id }}<template v-if="model.size"> · {{ (model.size / 1e6).toFixed(1) }} MB</template></div>
      <slot name="details" />
    </div>
    <span v-if="model.installed && active" class="status-tag" data-on="true">使用中</span>
    <slot v-else>
      <span class="status-tag">{{ model.installed ? "未启用" : "组件缺失" }}</span>
    </slot>
  </div>
</template>

<style scoped>
.local-row { flex-wrap:wrap; }
.local-mark { flex:none; display:grid; place-items:center; width:2.35rem; height:2.35rem; background:color-mix(in srgb, var(--accent) 10%, transparent); color:var(--accent); border-radius:.7rem; font-weight:700; }
.model-info { flex:1; min-width:0; overflow-wrap:anywhere; }
.model-title { font-weight:650; }
.model-sub { color:var(--text-dim); font-size:.84rem; }
.status-tag { flex:none; }
@media(max-width:680px) { .model-info { flex-basis:70%; } }
@media(max-width:520px) { .local-mark { display:none; } }
</style>
