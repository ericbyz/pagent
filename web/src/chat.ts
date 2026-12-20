// Streaming chat state. pi RPC events arrive verbatim over SSE; this module
// turns them into renderable messages (docs/json.md is the wire reference).
import { reactive } from "vue";

import { API_BASE } from "./api";
import { sanitizeMarkdown, renderMarkdown } from "./markdown";

export interface ToolRun {
  toolCallId: string;
  name: string;
  argsPreview: string;
  status: "running" | "ok" | "error";
  output?: string;
  ms?: number; // wall time of the execution phase
  startedAt?: number;
}

export interface ChatMessage {
  role: "user" | "assistant" | "system";
  text: string;
  thinking: string;
  tools: ToolRun[];
}

export interface UIRequest {
  id: string;
  method: string;
  title: string;
  message?: string;
  placeholder?: string;
  options?: string[];
}

export interface ChatState {
  messages: ChatMessage[];
  liveMessage: ChatMessage | null;
  streaming: boolean;
  connected: boolean;
  uiRequests: UIRequest[];
  providerError: string;
}

export const chat = reactive<ChatState>({
  messages: [],
  liveMessage: null,
  streaming: false,
  connected: false,
  uiRequests: [],
  providerError: "",
});

// current assistant message being streamed (by contentIndex blocks)
let draft: { blocks: Map<number, { kind: string; text: string }>; tools: Map<number, ToolRun> } | null = null;
const execByCallId = new Map<string, ToolRun>();

export function clearChat() {
  chat.messages = [];
  chat.liveMessage = null;
  chat.streaming = false;
  chat.uiRequests = [];
  chat.providerError = "";
  draft = null;
  execByCallId.clear();
}

function ensureDraft() {
  if (!draft) {
    draft = { blocks: new Map(), tools: new Map() };
  }
  return draft;
}

function draftMessage(d: NonNullable<typeof draft>): ChatMessage | null {
  let text = "";
  let thinking = "";
  const blocks = [...d.blocks.entries()].sort(([a], [b]) => a - b);
  for (const [, block] of blocks) {
    if (block.kind === "text") text += block.text;
    if (block.kind === "thinking") thinking += block.text;
  }
  if (!text && !thinking && !d.tools.size) return null;
  return { role: "assistant", text, thinking, tools: [...d.tools.values()] };
}

function flushDraft() {
  const message = draft ? draftMessage(draft) : null;
  draft = null;
  chat.liveMessage = null;
  if (message) chat.messages.push(message);
}

function upsertBlock(index: number, kind: string): { kind: string; text: string } {
  const d = ensureDraft();
  let b = d.blocks.get(index);
  if (!b || b.kind !== kind) {
    b = { kind, text: "" };
    d.blocks.set(index, b);
  }
  return b;
}

export function addUserMessage(text: string) {
  chat.messages.push({ role: "user", text, thinking: "", tools: [] });
}

// Provider payloads can contain request headers. Show only actionable hints.
function providerFailure(error: unknown): string {
  const detail = typeof error === "string" ? error :
    (error as { errorMessage?: string })?.errorMessage ?? "";
  if (/supported API model names|model[_ ]not[_ ]found|invalid model/i.test(detail)) {
    return "模型 ID 不受支持，请在设置中核对模型 ID。";
  }
  if (/\b401\b|invalid api key/i.test(detail)) return "模型认证失败，请在设置中核对 API 密钥。";
  if (/\b429\b/.test(detail)) return "模型请求受限，请稍后重试或检查额度。";
  return "模型调用失败，请检查接口地址、模型 ID 和密钥。";
}

/** Handle one raw pi event JSON. Unknown events are ignored. */
export function handleEvent(raw: string) {
  let ev: any;
  try {
    ev = JSON.parse(raw);
  } catch {
    return;
  }
  switch (ev.type) {
    case "message_update": {
      const a = ev.assistantMessageEvent ?? {};
      const d = ensureDraft();
      switch (a.type) {
        case "error":
          // provider stream failed (bad endpoint, no model, auth…)
          chat.providerError = providerFailure(a.error);
          break;
        case "text_start":
          upsertBlock(a.contentIndex, "text");
          break;
        case "text_delta":
          upsertBlock(a.contentIndex, "text").text += a.delta ?? "";
          break;
        case "text_end":
          if (typeof a.content === "string") upsertBlock(a.contentIndex, "text").text = a.content;
          break;
        case "thinking_start":
          upsertBlock(a.contentIndex, "thinking");
          break;
        case "thinking_delta":
          upsertBlock(a.contentIndex, "thinking").text += a.delta ?? "";
          break;
        case "thinking_end":
          if (typeof a.content === "string") upsertBlock(a.contentIndex, "thinking").text = a.content;
          break;
        case "toolcall_start": {
          const run = reactive<ToolRun>({
            toolCallId: a.id ?? a.partial?.content?.[a.contentIndex]?.id ?? "",
            name: a.toolName ?? "tool",
            argsPreview: "",
            status: "running",
            startedAt: Date.now(),
          });
          d.tools.set(a.contentIndex, run);
          if (run.toolCallId) execByCallId.set(run.toolCallId, run);
          break;
        }
        case "toolcall_delta": {
          const run = d.tools.get(a.contentIndex);
          if (run) run.argsPreview += a.delta ?? "";
          break;
        }
        case "toolcall_end": {
          const tc = a.toolCall ?? {};
          const run = d.tools.get(a.contentIndex) ?? execByCallId.get(tc.id ?? "");
          if (run) {
            if (tc.id && tc.id !== run.toolCallId) {
              if (run.toolCallId) execByCallId.delete(run.toolCallId);
              run.toolCallId = tc.id;
              execByCallId.set(tc.id, run);
            }
            run.name = tc.toolName ?? run.name;
            run.argsPreview = JSON.stringify(tc.arguments ?? tc.input ?? {});
          }
          break;
        }
      }
      chat.liveMessage = draftMessage(d);
      chat.streaming = true;
      break;
    }
    case "tool_execution_start": {
      const run = execByCallId.get(ev.toolCallId);
      if (run) {
        run.name = ev.toolName ?? run.name;
        run.status = "running";
        run.startedAt = Date.now(); // call→exec gap is model thinking, not runtime
      }
      break;
    }
    case "tool_execution_end": {
      const run = execByCallId.get(ev.toolCallId);
      if (run) {
        run.status = ev.isError ? "error" : "ok";
        if (run.startedAt) run.ms = Date.now() - run.startedAt;
        const parts = (ev.result?.content ?? []) as { type: string; text?: string }[];
        run.output = parts
          .filter((p) => p.type === "text")
          .map((p) => p.text ?? "")
          .join("\n")
          .slice(0, 4000);
        execByCallId.delete(ev.toolCallId);
      }
      break;
    }
    case "message_end": {
      // authoritative final message; replace the streamed draft
      const role = ev.message?.role;
      if (role === "assistant") {
        // the authoritative message replaces any streamed draft
        const d = draft;
        const tools = d ? [...d.tools.values()] : [];
        draft = null;
        chat.liveMessage = null;
        const parts = (ev.message?.content ?? []) as { type: string; text?: string; thinking?: string }[];
        let text = "";
        let thinking = "";
        for (const p of parts) {
          if (p.type === "text") text += p.text ?? "";
          if (p.type === "thinking") thinking += p.thinking ?? "";
        }
        const failed = ev.message?.stopReason === "error";
        if (failed && !text) {
          // failed retries produce empty turns — surface one error instead
          if (!chat.providerError || ev.message.errorMessage) {
            chat.providerError = providerFailure(ev.message);
          }
        } else if (text || thinking) {
          chat.messages.push({ role: "assistant", text, thinking, tools });
        } else if (tools.length > 0) {
          // tool-only turn (the next message carries the answer text)
          chat.messages.push({ role: "assistant", text: "", thinking: "", tools });
        }
      } else if (role === "user") {
        // echoed user message: dedupe against optimistic append
        const last = chat.messages[chat.messages.length - 1];
        const text = (ev.message?.content ?? []).map((p: any) => p.text ?? "").join("");
        if (!last || last.role !== "user" || last.text !== text) {
          addUserMessage(text);
        }
      }
      chat.streaming = true;
      break;
    }
    case "agent_settled":
      flushDraft();
      chat.streaming = false;
      break;
    case "extension_ui_request": {
      if (["confirm", "select", "input"].includes(ev.method) && !chat.uiRequests.some((u) => u.id === ev.id)) {
        chat.uiRequests.push({
          id: ev.id,
          method: ev.method,
          title: ev.title ?? "pagent",
          message: ev.message ?? "",
          placeholder: ev.placeholder,
          options: ev.options,
        });
      }
      break;
    }
  }
}

/** Render assistant text as sanitized markdown; plain text otherwise. */
export function render(text: string, role: string): string {
  if (role !== "assistant") return escapeHtml(text);
  return renderMarkdown(text);
}

export { sanitizeMarkdown };

function escapeHtml(s: string): string {
  return s
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;");
}

/** Load the persisted transcript from the host. */
export async function loadHistory() {
  try {
    const resp = await fetch(API_BASE + "/api/chat/history");
    if (!resp.ok) return;
    const data = await resp.json();
    const messages = (data?.messages ?? []) as any[];
    chat.messages = [];
    for (const m of messages) {
      const parts = (m.content ?? []) as { type: string; text?: string; thinking?: string }[];
      if (m.role === "user" || m.role === "assistant") {
        const text = parts.filter((p) => p.type === "text").map((p) => p.text ?? "").join("");
        const thinking = parts.filter((p) => p.type === "thinking").map((p) => p.thinking ?? "").join("");
        if (text || thinking) {
          chat.messages.push({ role: m.role, text, thinking, tools: [] });
        }
      }
    }
  } catch {
    // offline host: leave the current view as-is
  }
}
