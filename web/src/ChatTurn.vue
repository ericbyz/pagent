<script setup lang="ts">
import { computed } from "vue";

import CopyText from "./CopyText.vue";
import brand from "../../images/icons/pagent.svg";
import { render, type ChatMessage } from "./chat";
import { t } from "./i18n";

const props = defineProps<{ message: ChatMessage }>();
const html = computed(() => render(props.message.text, "assistant"));

function toolLabel(status: string): string {
  return { running: t("toolRunning"), ok: t("toolDone"), error: t("toolFailed"), unknown: t("toolUnknown") }[status] ?? status;
}
</script>

<template>
  <div class="turn" :data-role="message.role">
    <template v-if="message.role === 'user'">
      <div class="user-bubble">{{ message.text }}</div>
      <CopyText v-if="message.text" style="align-self:flex-end" :text="message.text" />
    </template>
    <div v-else-if="message.role === 'assistant'" class="assistant-row">
      <div class="avatar"><img :src="brand" width="21" height="21" alt="pagent" /></div>
      <div class="assistant-body">
        <details v-if="message.thinking" class="thinking">
          <summary>{{ t("thinking") }}</summary>
          <div>{{ message.thinking }}</div>
        </details>
        <div v-if="message.tools.length" class="tool-flow">
          <div class="flow-label">{{ t("toolFlow") }}</div>
          <details v-for="(tool, index) in message.tools" :key="index" class="tool" :data-status="tool.status" :open="tool.status === 'running' || undefined">
            <summary>
              <span class="tool-icon" aria-hidden="true">{{ tool.status === "running" ? "⟳" : tool.status === "error" ? "✕" : tool.status === "unknown" ? "–" : "✓" }}</span>
              <span class="tool-name">{{ tool.name }}</span>
              <span class="tool-state">{{ toolLabel(tool.status) }}</span>
              <span v-if="tool.ms" class="tool-ms">{{ tool.ms >= 1000 ? (tool.ms / 1000).toFixed(1) + "s" : tool.ms + "ms" }}</span>
            </summary>
            <pre v-if="tool.argsPreview" class="tool-args">{{ tool.argsPreview }}</pre>
            <pre v-if="tool.output" class="tool-out">{{ tool.output }}</pre>
          </details>
        </div>
        <div v-if="message.text" class="md" v-html="html"></div>
        <CopyText v-if="message.text" :text="message.text" />
      </div>
    </div>
    <div v-else class="sys">{{ message.text }}</div>
  </div>
</template>
