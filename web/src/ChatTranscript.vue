<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from "vue";
import type { ChatMessage } from "./chat";
import { t } from "./i18n";

const props = defineProps<{ messages: ChatMessage[]; empty: boolean }>();
const questions = computed(() => props.messages.filter(m => m.role === "user")
  .map(m => m.text.trim().replace(/\s+/g, " ").slice(0, 120)));
const list = ref<HTMLElement>();
const flow = ref<HTMLElement>();
const rail = ref<HTMLElement>();
const active = ref(0);
const preview = ref<{ index: number; top: number }>();
let anchors: HTMLElement[] = [];
let selected: number | undefined;
let observer: ResizeObserver | undefined;

function nearEnd() {
  const el = list.value;
  return !el || el.scrollHeight - el.scrollTop - el.clientHeight < 80;
}

function scrollBottom() {
  selected = undefined;
  if (list.value) list.value.scrollTop = list.value.scrollHeight;
  sync();
}

defineExpose({ nearEnd, scrollBottom });

// The question positions change when a tool expands, or an answer wraps.
// Read only the offsets needed to locate the current turn.
function sync() {
  const el = list.value;
  if (!el || !anchors.length) return;
  const bottom = el.scrollHeight - el.clientHeight;
  const top = el.scrollTop;
  // Several short turns can share the same final scroll position.
  if (selected !== undefined && top >= bottom - 1 &&
      anchors[selected]?.offsetTop - anchors[0].offsetTop >= bottom - 1) {
    active.value = selected;
    return;
  }
  selected = undefined;
  if (top >= bottom - 1) {
    active.value = anchors.length - 1;
    return;
  }
  let lo = 0, hi = anchors.length;
  const edge = top + anchors[0].offsetTop + 2;
  while (lo + 1 < hi) {
    const mid = (lo + hi) >> 1;
    if (anchors[mid].offsetTop <= edge) lo = mid;
    else hi = mid;
  }
  active.value = lo;
}

function refresh() {
  preview.value = undefined;
  selected = undefined;
  anchors = Array.from(flow.value!.querySelectorAll<HTMLElement>(':scope > .turn[data-role="user"]'));
  sync();
}

function jump(index: number) {
  const target = anchors[index];
  if (!target || !list.value) return;
  selected = index;
  list.value.scrollTop = target.offsetTop - anchors[0].offsetTop;
  sync();
  if (!window.matchMedia("(prefers-reduced-motion: reduce)").matches) {
    target.querySelector(".user-bubble")?.animate(
      [{ boxShadow: "0 0 0 2px var(--accent)" }, { boxShadow: "0 0 0 2px transparent" }],
      { duration: 850, easing: "ease-out" },
    );
  }
}

function showPreview(index: number) {
  const bar = rail.value;
  const button = bar?.children[index] as HTMLElement | undefined;
  if (!bar || !button) return;
  const rect = button.getBoundingClientRect();
  preview.value = { index, top: rect.top - list.value!.getBoundingClientRect().top + rect.height / 2 };
}

function move(event: KeyboardEvent, index: number) {
  const last = questions.value.length - 1;
  const next = { ArrowUp: Math.max(0, index - 1), ArrowDown: Math.min(last, index + 1),
    Home: 0, End: last }[event.key];
  if (next === undefined) return;
  event.preventDefault();
  (rail.value?.children[next] as HTMLElement)?.focus();
}

watch(questions, refresh, { flush: "post" });
watch(active, async index => {
  await nextTick();
  const bar = rail.value;
  const button = bar?.children[index] as HTMLElement | undefined;
  if (!bar || !button || bar.matches(":hover")) return;
  if (button.offsetTop < bar.scrollTop || button.offsetTop + button.offsetHeight > bar.scrollTop + bar.clientHeight) {
    bar.scrollTop = button.offsetTop - bar.clientHeight / 2;
  }
});

onMounted(() => {
  refresh();
  observer = new ResizeObserver(sync);
  observer.observe(list.value!);
  observer.observe(flow.value!);
});
onBeforeUnmount(() => observer?.disconnect());
</script>

<template>
  <div class="chat-viewport">
    <div ref="list" class="list" @scroll.passive="sync">
      <div ref="flow" class="chat-flow" :data-empty="empty"><slot /></div>
    </div>
    <nav v-if="questions.length > 1" ref="rail" class="chat-index" :aria-label="t('chatIndex')"
      @mouseleave="preview = undefined" @focusout="preview = undefined" @scroll.passive="preview = undefined"
      @keydown.esc="preview = undefined">
      <button v-for="(text, index) in questions" :key="index" type="button"
        :aria-label="(index + 1) + '. ' + text" :aria-current="active === index ? 'location' : undefined"
        :tabindex="active === index ? 0 : -1"
        @mouseenter="showPreview(index)" @focus="showPreview(index)" @keydown="move($event, index)"
        @click="jump(index)" />
    </nav>
    <div v-if="preview" class="index-preview" :style="{ top: preview.top + 'px' }" aria-hidden="true">
      <span>{{ preview.index + 1 }}</span>{{ questions[preview.index] }}
    </div>
  </div>
</template>

<style scoped>
.chat-viewport { position: relative; flex: 1; min-height: 0; min-width: 0; }
.list, .chat-index { overflow-y: auto; scrollbar-width: none; }
.list::-webkit-scrollbar, .chat-index::-webkit-scrollbar { display: none; }
.list { height: 100%; }
.chat-flow {
  position: relative; display: flex; flex-direction: column; gap: 1.35rem;
  min-height: 100%; max-width: var(--chat-width); margin-inline: auto;
  padding: 1.5rem var(--chat-gutter);
}
.chat-flow > :deep(*) { min-width: 0; }
.chat-flow[data-empty="true"] { justify-content: safe center; }
.chat-index {
  position: absolute; left: .15rem; top: 50%; transform: translateY(-50%);
  max-height: calc(100% - 4rem); overscroll-behavior: contain;
}
.chat-index button {
  display: flex; justify-content: flex-start; align-items: center;
  width: 2rem; height: 12px; padding: 0 0 0 .55rem;
  color: var(--text-dim); outline-offset: -2px;
}
.chat-index button::after {
  content: ""; width: 7px; height: 2px; background: currentColor; border-radius: 2px;
  opacity: .38; transition: width .14s, opacity .14s;
}
.chat-index button[aria-current]::after { width: 13px; opacity: 1; }
.chat-index button:is(:hover,:focus-visible)::after { width: 17px; opacity: 1; background: var(--accent); }
.index-preview {
  position: absolute; left: 2.4rem; transform: translateY(-50%); pointer-events: none;
  max-width: min(23rem, calc(100% - 3rem)); white-space: nowrap; overflow: hidden;
  text-overflow: ellipsis; font-size: .85rem; padding: .45rem .75rem;
  border: 1px solid var(--border); border-radius: .6rem; background: var(--bg); box-shadow: var(--shadow);
}
.index-preview span { color: var(--text-dim); margin-right: .6rem; font-variant-numeric: tabular-nums; }
@media (pointer: coarse) {
  .chat-index button { height: 24px; }
  .index-preview { display: none; }
}
</style>
