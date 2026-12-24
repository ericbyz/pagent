import assert from "node:assert/strict";
import test from "node:test";
import { createServer } from "vite";

// Run from web/ with node --test test/chat.test.mjs. Load the same TS module
// as the browser without installing another bundler or DOM implementation.
test("tool calls survive transcript reloads and later execution events", async (t) => {
  const vite = await createServer({
    configFile: false,
    server: { middlewareMode: true, hmr: false, watch: null },
    optimizeDeps: { noDiscovery: true },
  });
  t.after(() => vite.close());
  const { chat, clearChat, loadHistory, handleEvent } = await vite.ssrLoadModule("/src/chat.ts");
  const emit = event => handleEvent(JSON.stringify(event));
  const call = (id, name) => ({ type: "toolCall", id, name, arguments: { q: id } });
  const result = (toolCallId, text, isError = false) => ({
    role: "toolResult", toolCallId, isError, content: [{ type: "text", text }],
  });
  const messages = [
    { role: "user", content: "find" },
    { role: "assistant", content: [
      { type: "thinking", thinking: "checking" }, call("a", "lookup"), call("b", "read"),
    ] },
    result("b", "denied", true),
    result("a", "found"),
    { role: "assistant", content: [call("c", "list")] },
    { role: "assistant", content: [{ type: "text", text: "answer" }] },
  ];
  t.mock.method(globalThis, "fetch", async () => Response.json({ messages }));
  await loadHistory();
  await loadHistory();
  assert.equal(chat.messages.length, 4);
  assert.equal(chat.messages[1].thinking, "checking");
  assert.deepEqual(chat.messages[1].tools.map(r => [r.name, r.argsPreview, r.status, r.output]), [
    ["lookup", '{"q":"a"}', "ok", "found"],
    ["read", '{"q":"b"}', "error", "denied"],
  ]);
  assert.equal(chat.messages[3].text, "answer");
  const pending = chat.messages[2].tools[0];
  assert.equal(pending.status, "unknown");
  emit({ type: "tool_execution_end", toolCallId: "c", result: result("c", "x".repeat(4100)) });
  assert.equal(pending.status, "ok");
  assert.equal(pending.output.length, 4000);

  clearChat();
  emit({ type: "message_update", assistantMessageEvent: { type: "toolcall_start", id: "a", contentIndex: 1 } });
  emit({ type: "message_end", message: messages[1] });
  emit({ type: "message_end", message: result("a", "found") });
  emit({ type: "tool_execution_end", toolCallId: "b", isError: true, result: result("b", "denied") });
  assert.deepEqual(chat.messages[0].tools.map(r => [r.name, r.status]), [["lookup", "ok"], ["read", "error"]]);
});
