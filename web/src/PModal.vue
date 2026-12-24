<script setup lang="ts">
// App-wide modal shell: <dialog> + shared .p-modal styling from theme.css.
// Native @close listeners fall through to the underlying <dialog>.
import { ref } from "vue";

import { t } from "./i18n";
import UiIcon from "./UiIcon.vue";

const props = defineProps<{ title?: string; wide?: boolean }>();
const el = ref<HTMLDialogElement>();

function open() {
  if (!el.value?.open) el.value?.showModal();
}
function close() {
  el.value?.close();
}
// click on the backdrop (the dialog itself, outside the card) closes
function onClick(event: MouseEvent) {
  if (event.target === el.value) close();
}
defineExpose({ open, close, el });
</script>

<template>
  <dialog ref="el" class="p-modal" :class="{ wide: props.wide }" @click="onClick">
    <header v-if="props.title || $slots.actions" class="p-modal-head">
      <h2 class="p-modal-title">{{ props.title }}</h2>
      <slot name="actions" />
      <button class="icon-button" :aria-label="t('dialogClose')" @click="close()"><UiIcon name="close" /></button>
    </header>
    <slot />
  </dialog>
</template>
