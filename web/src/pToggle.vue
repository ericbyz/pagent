<script setup lang="ts">
// iOS-style toggle switch with an accessible checkbox underneath.
const props = defineProps<{ modelValue: boolean; disabled?: boolean }>();
const emit = defineEmits<{ "update:modelValue": [boolean] }>();

function flip() {
  if (!props.disabled) emit("update:modelValue", !props.modelValue);
}
</script>

<template>
  <button
    class="ptoggle"
    :data-on="modelValue"
    :disabled="disabled"
    role="switch"
    :aria-checked="modelValue"
    @click="flip"
  >
    <span class="ptoggle-knob"></span>
  </button>
</template>

<style scoped>
.ptoggle {
  position: relative; display: inline-block;
  width: 2.6rem; height: 1.45rem; flex-shrink: 0;
  border-radius: 999px; background: var(--border);
  transition: background .18s; padding: 0;
}
.ptoggle[data-on="true"] { background: var(--accent); }
.ptoggle:disabled { opacity: .4; cursor: default; }
.ptoggle-knob {
  position: absolute;
  width: 1.15rem; height: 1.15rem; border-radius: 50%;
  background: #fff; top: .15rem; left: .15rem;
  transition: transform .18s;
  box-shadow: 0 1px 3px rgba(0,0,0,.3);
}
.ptoggle[data-on="true"] .ptoggle-knob { transform: translateX(1.15rem); }
</style>
