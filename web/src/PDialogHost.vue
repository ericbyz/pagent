<script setup lang="ts">
// Mounted once in App.vue: renders the app's confirm/prompt modals.
import { nextTick, ref, watch } from "vue";

import { t } from "./i18n";
import { dialogState, settleConfirm, settlePrompt } from "./dialog";
import UiIcon from "./UiIcon.vue";

const confirmEl = ref<HTMLDialogElement>();
const promptEl = ref<HTMLDialogElement>();
const promptValue = ref("");
const promptInput = ref<HTMLInputElement>();

watch(() => dialogState.confirm, async (open) => {
  if (open) {
    await nextTick();
    confirmEl.value?.showModal();
  }
});
watch(() => dialogState.prompt, async (open) => {
  if (open) {
    promptValue.value = dialogState.prompt?.value ?? "";
    await nextTick();
    promptEl.value?.showModal();
    promptInput.value?.focus();
    promptInput.value?.select();
  }
});

function submitPrompt() {
  const value = promptValue.value.trim();
  if (value) settlePrompt(value);
  else settlePrompt(null); // empty input = cancel
}
// click on the backdrop (the dialog itself, outside the card) closes
function onClick(dialog: HTMLDialogElement | undefined, event: MouseEvent, fallback: () => void) {
  if (event.target === dialog) fallback();
}
</script>

<template>
  <dialog v-if="dialogState.confirm" ref="confirmEl" class="p-modal" role="alertdialog" aria-modal="true"
    :aria-label="dialogState.confirm.title"
    @cancel="settleConfirm(false)" @close="settleConfirm(false)"
    @click="onClick(confirmEl, $event, () => settleConfirm(false))">
    <div class="p-modal-head">
      <span class="p-dialog-icon" :data-danger="dialogState.confirm.danger ? 'true' : 'false'"><UiIcon :name="dialogState.confirm.danger ? 'trash' : 'info'" /></span>
      <h2 class="p-modal-title">{{ dialogState.confirm.title }}</h2>
    </div>
    <p v-if="dialogState.confirm.message" class="p-modal-msg">{{ dialogState.confirm.message }}</p>
    <div class="p-modal-actions">
      <button class="ghost outline" :autofocus="true" @click="settleConfirm(false)">{{ dialogState.confirm.cancelLabel ?? t("cancel") }}</button>
      <button :class="dialogState.confirm.danger ? 'danger' : 'primary'" @click="settleConfirm(true)">{{ dialogState.confirm.confirmLabel ?? t("dialogConfirm") }}</button>
    </div>
  </dialog>

  <form v-if="dialogState.prompt" method="dialog" @submit.prevent="submitPrompt">
    <dialog ref="promptEl" class="p-modal" role="dialog" aria-modal="true"
      :aria-label="dialogState.prompt.title"
      @cancel="settlePrompt(null)" @close="settlePrompt(null)"
      @click="onClick(promptEl, $event, () => settlePrompt(null))">
      <div class="p-modal-head">
        <h2 class="p-modal-title">{{ dialogState.prompt.title }}</h2>
        <button type="button" class="icon-button" :aria-label="t('dialogClose')" @click="settlePrompt(null)"><UiIcon name="close" /></button>
      </div>
      <p v-if="dialogState.prompt.message" class="p-modal-msg">{{ dialogState.prompt.message }}</p>
      <input ref="promptInput" v-model="promptValue" class="field" type="text" :placeholder="dialogState.prompt.placeholder" :aria-label="dialogState.prompt.title"
        @keydown.enter.prevent="submitPrompt" />
      <div class="p-modal-actions">
        <button type="button" class="ghost outline" @click="settlePrompt(null)">{{ dialogState.prompt.cancelLabel ?? t("cancel") }}</button>
        <button type="submit" class="primary" :disabled="!promptValue.trim()">{{ dialogState.prompt.confirmLabel ?? t("dialogConfirm") }}</button>
      </div>
    </dialog>
  </form>
</template>

<style scoped>
.p-dialog-icon {
  display: grid; place-items: center; flex: none; width: 2.1rem; height: 2.1rem;
  border-radius: .55rem; background: var(--accent-soft); color: var(--accent);
}
.p-dialog-icon[data-danger="true"] { background: color-mix(in srgb, var(--danger) 12%, transparent); color: var(--danger); }
.p-modal input.field { width: 100%; }
</style>
