<script setup lang="ts">
import { t } from "./i18n";

export interface FileIndex {
  model?: string;
  current: boolean;
  scope: "none" | "content" | "filename" | "media" | "media_empty";
  tasks?: string[];
}

defineProps<{ index?: FileIndex }>();
const scopes = { content: "libTextVec", filename: "libNameVec", media: "libMediaVec", media_empty: "libNameVec" };
const tasks: Record<string, [string, string]> = {
  sensevoice: ["libSpeech", "SenseVoice"],
  rapidocr: ["libOcr", "RapidOCR"],
  mobilenet_v2: ["libClass", "MobileNet V2"],
};
</script>

<template>
  <span v-if="index" class="badges" :aria-label="t('libModels')">
    <span v-if="index.scope === 'none'" class="badge">{{ t("libNoVector") }}</span>
    <span v-else class="badge" :class="{ current: index.current }">
      {{ t(scopes[index.scope]) }} · {{ index.model || t("libLegacy") }}
    </span>
    <span v-if="!index.current && index.model" class="badge previous">{{ t("libPrevious") }}</span>
    <span v-if="index.scope === 'media_empty'" class="badge">{{ t("libAnalyzed") }}</span>
    <template v-for="task in index.tasks" :key="task">
      <span v-if="tasks[task]" class="badge">{{ t(tasks[task][0]) }} · {{ tasks[task][1] }}</span>
    </template>
  </span>
</template>

<style scoped>
.badges { display:flex; flex-wrap:wrap; gap:.3rem; min-width:0; }
.badge { color:var(--text-dim); background:var(--bubble); padding:.16rem .45rem; font-size:.76rem; line-height:1.45; border-radius:.35rem; overflow-wrap:anywhere; }
.current { background:var(--accent-soft); color:var(--accent); }
.previous { color:var(--warn); }
</style>
