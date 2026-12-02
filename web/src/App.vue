<script setup lang="ts">
import { onMounted, ref } from "vue";

interface Version {
  version: string;
  pi: string;
}

type Health = "checking" | "ok" | "down";

const health = ref<Health>("checking");
const version = ref<Version | null>(null);

onMounted(async () => {
  try {
    const [healthResp, versionResp] = await Promise.all([
      fetch("/api/health"),
      fetch("/api/version"),
    ]);
    health.value = healthResp.ok ? "ok" : "down";
    version.value = await versionResp.json();
  } catch {
    health.value = "down";
  }
});
</script>

<template>
  <main class="shell">
    <header class="header">
      <h1>pagent</h1>
      <p>NAS AI assistant, built on pi</p>
    </header>

    <section class="card">
      <h2>Host</h2>
      <dl>
        <dt>Status</dt>
        <dd :data-health="health">{{ health }}</dd>
        <dt>pagent</dt>
        <dd>{{ version?.version ?? "—" }}</dd>
        <dt>pi</dt>
        <dd>{{ version?.pi ?? "—" }}</dd>
      </dl>
    </section>

    <!-- Chat, skills, automations and search arrive with milestones M2-M5. -->
    <nav class="card placeholders" aria-label="Coming soon">
      <span>Chat</span>
      <span>Skills</span>
      <span>Automations</span>
      <span>Search</span>
    </nav>
  </main>
</template>

<style>
:root {
  color-scheme: light dark;
  font-family: system-ui, -apple-system, "Segoe UI", sans-serif;
  line-height: 1.5;
}

body {
  margin: 0;
  background: #f5f6f8;
  color: #1c222b;
}

@media (prefers-color-scheme: dark) {
  body {
    background: #12161c;
    color: #e6e9ee;
  }
}

.shell {
  max-width: 32rem;
  margin: 0 auto;
  padding: 3rem 1rem;
  display: grid;
  gap: 1rem;
}

.header h1 {
  margin: 0;
  font-size: 2rem;
}

.header p {
  margin: 0.25rem 0 0;
  opacity: 0.7;
}

.card {
  background: #fff;
  border: 1px solid rgba(127, 127, 127, 0.25);
  border-radius: 0.75rem;
  padding: 1rem 1.25rem;
}

@media (prefers-color-scheme: dark) {
  .card {
    background: #1a2029;
  }
}

.card h2 {
  margin: 0 0 0.5rem;
  font-size: 0.8rem;
  text-transform: uppercase;
  letter-spacing: 0.08em;
  opacity: 0.6;
}

dl {
  margin: 0;
  display: grid;
  grid-template-columns: auto 1fr;
  gap: 0.25rem 1rem;
}

dd {
  margin: 0;
}

dd[data-health="ok"] {
  color: #1a7f4b;
}

dd[data-health="down"] {
  color: #b3261e;
}

.placeholders {
  display: flex;
  gap: 0.5rem;
  flex-wrap: wrap;
  opacity: 0.45;
}

.placeholders span {
  border: 1px dashed currentColor;
  border-radius: 999px;
  padding: 0.15rem 0.8rem;
  font-size: 0.9rem;
}
</style>
