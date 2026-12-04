<script setup lang="ts">
export interface SelectOption {
  value: string;
  label: string;
}

const props = defineProps<{
  modelValue: string;
  options: SelectOption[];
  placeholder?: string;
  disabled?: boolean;
}>();
const emit = defineEmits<{ "update:modelValue": [string] }>();

function choose(event: Event) {
  const field = event.target as HTMLSelectElement;
  const value = field.value;
  field.value = props.modelValue;
  emit("update:modelValue", value);
}
</script>

<template>
  <select class="field pselect" :value="modelValue" :disabled="disabled" @change="choose">
    <option v-if="placeholder || !options.some((option) => option.value === modelValue)" value="" disabled>{{ placeholder || "—" }}</option>
    <option v-for="option in options" :key="option.value" :value="option.value">{{ option.label }}</option>
  </select>
</template>

<style scoped>
.pselect { max-width: 100%; cursor: pointer; text-overflow: ellipsis; }
.pselect:disabled { opacity: .7; cursor: default; }
</style>
