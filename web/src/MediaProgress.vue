<script setup lang="ts">
import { computed } from "vue";
import { i18n } from "./i18n";
const props = defineProps<{ step: {elapsed?:number; stage:string; done:number; total:number}; low:boolean }>();
const en = computed(() => i18n.resolved === "en");
const labels: Record<string,string[]> = {
  read:["读取文件","Reading file"], probe:["探测音视频轨道","Probing streams"],
  speech:["SenseVoice · 语音转写","SenseVoice · Speech"],
  video:["PP-OCRv4 + MobileNet · 视频抽帧","PP-OCRv4 + MobileNet · Frames"],
  image:["PP-OCRv6 + MobileNet · 图片识别","PP-OCRv6 + MobileNet · Image"]
};
</script>
<template>
  <div v-if="step?.stage" class="hint" role="status">
    {{ labels[step.stage]?.[en ? 1 : 0] || step.stage }} · {{ low ? 1 : 2 }} {{ en ? "threads" : "线程" }}
    · {{ step.elapsed || 0 }} {{ en ? "s" : "秒" }}
    <template v-if="step.total">
      · {{ step.done }} / {{ step.total }} {{ step.stage === "speech" ? (en ? "segments" : "段") : (en ? "frames" : "帧") }}
      <progress :max="step.total" :value="step.done" />
    </template>
    <progress v-else />
  </div>
</template>
<style scoped>progress { display:block; width:100%; accent-color:var(--accent); margin:.5rem 0; }</style>
