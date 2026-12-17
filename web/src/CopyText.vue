<script setup lang="ts">
import { ref, onUnmounted } from "vue";
import { i18n } from "./i18n";

const props = defineProps<{ text: string }>();
const state = ref<"idle" | "copied" | "error">("idle");
let timer = 0;
onUnmounted(() => clearTimeout(timer));

// LAN HTTP and embedded TOS frames may not expose the async Clipboard API.
function legacyCopy() {
  const focus = document.activeElement;
  const field = document.createElement("textarea");
  field.value = props.text;
  field.readOnly = true;
  field.style.cssText = "position:fixed;left:0;top:0;opacity:0;pointer-events:none";
  document.body.appendChild(field);
  try {
    field.select();
    return document.execCommand("copy");
  } finally {
    field.remove();
    if (focus instanceof HTMLElement) focus.focus({ preventScroll: true });
  }
}

async function copy() {
  try {
    await navigator.clipboard.writeText(props.text);
    state.value = "copied";
  } catch {
    try { state.value = legacyCopy() ? "copied" : "error"; }
    catch { state.value = "error"; }
  }
  clearTimeout(timer);
  timer = window.setTimeout(() => { state.value = "idle"; }, 2200);
}
</script>

<template>
  <button type="button" class="copy-text" aria-live="polite" @click.stop="copy">
    <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" aria-hidden="true">
      <rect x="8" y="8" width="13" height="13" rx="2" /><path d="M15 5V4a1 1 0 0 0-1-1H5a2 2 0 0 0-2 2v9a1 1 0 0 0 1 1h1" />
    </svg>
    {{ i18n.resolved === "en" ? { idle:"Copy", copied:"Copied", error:"Select and copy manually" }[state] : { idle:"复制", copied:"已复制", error:"请选中文字手动复制" }[state] }}
  </button>
</template>

<style scoped>
.copy-text { display:inline-flex; align-items:center; gap:.3rem; padding:.3rem .45rem; border-radius:.4rem; font-size:.8rem; color:var(--text-dim); align-self:flex-start; }
.copy-text:hover { color:var(--accent); background:var(--bubble); }
svg { width:1rem; height:1rem; }
</style>
