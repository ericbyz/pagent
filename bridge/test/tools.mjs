// Invoked by TestRegisteredTools through a private, temporary pagent host.
// Only use the test workspace and the test host's short-lived bridge token.
import assert from "node:assert/strict";
import path from "node:path";
import register from "../dist/index.js";

const root = process.env.PAGENT_ROOT_DIR;
assert.equal(new URL(process.env.PAGENT_HOST_URL).hostname, "127.0.0.1");
assert.ok(process.env.PAGENT_BRIDGE_TOKEN);
const tools = new Map();
const called = new Set();
let gate;
register({
  registerTool(tool) { tools.set(tool.name, tool); },
  on(name, fn) { if (name === "tool_call") gate = fn; },
  registerCommand() {},
});

async function call(name, input, expected) {
  const toolName = "pagent_" + name;
  const decision = await gate({ toolName, input }, { hasUI: true, ui: { confirm: async () => true } });
  assert.equal(decision?.block, undefined, toolName + " blocked " + decision?.reason);
  const result = await tools.get(toolName).execute("test", input);
  const text = result.content[0].text;
  assert.ok(!result.isError, toolName + " failed " + text.slice(0, 150));
  assert.match(text, expected, toolName);
  called.add(toolName);
  console.log(toolName, "ok");
}

const dir = path.join(root, "tool-check");
const file = path.join(dir, "sample.txt");
const moved = path.join(dir, "moved.txt");
await call("host_info", {}, /pagent host/);
await call("fs_usage", { path: root }, /GiB/);
await call("fs_mkdir", { path: dir }, /created/);
await call("fs_write", { path: file, content: "会议纪要 & + sample" }, /written/);
await call("fs_list", { path: dir }, /sample.txt/);
await call("fs_read", { path: file }, /会议纪要/);
await call("fs_search", { path: dir, query: "会议纪要 & +" }, /sample.txt:1/);
await call("fs_search", { path: dir, query: "absent" }, /no matches/);
await call("fs_move", { from: file, to: moved }, /moved/);
await call("fs_remove", { path: moved }, /removed/);
await call("fs_remove", { path: dir }, /removed/);
await call("search", { q: "会议纪要" }, /Embedding service unavailable.*\nno matches/);
await call("tos_apps", {}, /installed/);
await call("tos_storage", {}, /"code":true/);
await call("tos_desktop", {}, /"code":true/);
// pagent_tos_cli runs /usr/bin/tos on TOS 7 units; elsewhere it must fail
// gracefully with the actionable not-configured message (never throw).
{
  const toolName = "pagent_tos_cli";
  const decision = await gate({ toolName, input: { command: "info" } }, { hasUI: true, ui: { confirm: async () => true } });
  assert.equal(decision?.block, undefined, toolName + " blocked " + decision?.reason);
  const result = await tools.get(toolName).execute("test", { command: "info" });
  const text = result.content[0].text;
  if (result.isError) {
    assert.match(text, /TOS CLI/, toolName + " graceful degradation");
  } else {
    assert.match(text, /tos_version|cpu_model|memory/, toolName + " payload");
  }
  called.add(toolName);
  console.log(toolName, "ok");
}
assert.deepEqual(called, new Set(tools.keys()));
// Confirmation timers in the extension live for two minutes.
process.exit(0);
