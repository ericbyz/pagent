<script setup lang="ts">
// Unified progress bar (replaces native <progress> across the app).
const props = defineProps<{ value?: number; max?: number }>();
const indeterminate = () => props.value === undefined || props.max === undefined || !(props.max > 0);
const percent = () => Math.min(100, Math.max(0, (100 * (props.value ?? 0)) / (props.max ?? 1)));
</script>

<template>
  <div class="pbar" role="progressbar"
    :data-indeterminate="indeterminate()"
    :aria-valuenow="indeterminate() ? undefined : Math.round(percent())"
    :aria-valuemin="indeterminate() ? undefined : 0"
    :aria-valuemax="indeterminate() ? undefined : 100"
  >
    <div class="pbar-fill" :style="indeterminate() ? {} : { width: percent() + '%' }"></div>
  </div>
</template>
