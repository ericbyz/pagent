<script setup lang="ts">
defineProps<{ model: string }>();
const mirrors = [
  { name: "ModelScope", base: "https://www.modelscope.cn/models/Xenova/", branch: "master" },
  { name: "Hugging Face", base: "https://huggingface.co/Xenova/", branch: "main" }
];
const files = [
  { name: "模型权重", path: "onnx/model_quantized.onnx" },
  { name: "分词器", path: "tokenizer.json" }
];
</script>

<template>
  <details class="downloads">
    <summary>手动下载</summary>
    <div v-for="mirror in mirrors" :key="mirror.name" class="mirror">
      <span>{{ mirror.name }}</span>
      <a v-for="file in files" :key="file.path" target="_blank" rel="noopener noreferrer"
        :href="mirror.base + encodeURIComponent(model) + '/resolve/' + mirror.branch + '/' + file.path + '?download=true'">
        {{ file.name }}
      </a>
    </div>
    <p>从任一来源下载两个文件到电脑。要在本机使用，请选择“下载到 NAS”。</p>
  </details>
</template>

<style scoped>
.downloads { margin-top:.35rem; font-size:.84rem; }
summary, a { color:var(--accent); cursor:pointer; }
.mirror { display:flex; align-items:baseline; flex-wrap:wrap; gap:.3rem .9rem; margin-top:.35rem; }
.mirror span { min-width:6.5rem; }
p { margin:.35rem 0 0; color:var(--text-dim); }
</style>
