<script setup lang="ts">
const paths = {
  chat: "M5 5h14a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2h-8l-6 3v-3a2 2 0 0 1-2-2V7a2 2 0 0 1 2-2Z M8 10h8 M8 14h5",
  files: "M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z",
  file: "M13 3H6a2 2 0 0 0-2 2v14a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V10Z M13 3v7h7 M8 15h8 M8 18h5",
  skills: "m12 3 9 5-9 5-9-5Z M3 12l9 5 9-5 M3 16l9 5 9-5",
  automations: "M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0Z M12 7v5l3 2",
  settings: "M5 4v16 M12 4v16 M19 4v16 M2 8h6 M9 16h6 M16 10h6",
  plus: "M12 5v14 M5 12h14",
  close: "m6 6 12 12 M18 6 6 18",
  edit: "m14 6 4 4 M4 20l4-1L20 7a2.8 2.8 0 0 0-4-4L4 15Z",
  trash: "M3 6h18 M8 6V3h8v3 M5 6l1 14h12l1-14 M10 10v6 M14 10v6",
  disk: "M4 5h16l2 10v4H2v-4Z M2 15h20 M6 17h.01 M9 17h.01",
  search: "M16.5 10a6.5 6.5 0 1 1-13 0 6.5 6.5 0 0 1 13 0Z M15 15l5 5",
  forward: "M5 12h14 M13 6l6 6-6 6",
  send: "M12 19V5 M6 11l6-6 6 6",
  stop: "M7 7h10v10H7Z",
  refresh: "M20 5v5h-5 M4 19v-5h5 M20 10a8 8 0 0 0-14-3 M4 14a8 8 0 0 0 14 3",
  upload: "M12 16V4 M7 9l5-5 5 5 M4 15v5h16v-5",
  download: "M12 4v12 M7 11l5 5 5-5 M4 16v4h16v-4",
  model: "M7 7h10v10H7Z M10 10h4v4h-4Z M9 4v3 M15 4v3 M9 17v3 M15 17v3 M4 9h3 M4 15h3 M17 9h3 M17 15h3",
  sun: "M16 12a4 4 0 1 1-8 0 4 4 0 0 1 8 0Z M12 2v2 M12 20v2 M2 12h2 M20 12h2 M5 5l1 1 M18 18l1 1 M19 5l-1 1 M6 18l-1 1",
  shield: "m12 3 8 3v6c0 4-4 7-8 9-4-2-8-5-8-9V6Z M9 12l2 2 4-4",
  info: "M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0Z M12 11v6 M12 7v.01",
  display: "M3 4h18v13H3Z M8 21h8 M12 17v4",
  audio: "M9 18a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z M9 18V5l12-2v13 M21 16a3 3 0 1 1-6 0 3 3 0 0 1 6 0Z",
  video: "M3 5h18v14H3Z M10 9l6 3-6 3Z",
  image: "M3 5h18v14H3Z M8.5 11a1.5 1.5 0 1 1 0-3 1.5 1.5 0 0 1 0 3Z M21 16l-5-5L5 19",
  layers: "M12 3c4.4 0 8 1.3 8 3v12c0 1.7-3.6 3-8 3s-8-1.3-8-3V6c0-1.7 3.6-3 8-3Z M4 9c0 1.7 3.6 3 8 3s8-1.3 8-3",
};

defineProps<{ name: keyof typeof paths }>();
</script>

<template>
  <svg class="ui-icon" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.65" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
    <path :d="paths[name]" />
  </svg>
</template>
