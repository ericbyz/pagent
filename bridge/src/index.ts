/**
 * pagent bridge extension.
 *
 * Loaded into every pi child process the host spawns (`pi -e <bridge.ts> ...`
 * or the equivalent extension setting). Three jobs:
 *
 * 1. Policy gate — every tool call is checked against the host's policy
 *    engine before execution. "confirm" falls back to an in-band pi dialog
 *    when a UI is available, and to a block when it is not (fail closed).
 * 2. Project trust — the host decides which directories pi may load project
 *    resources from, so the built-in trust prompt never blocks RPC mode.
 * 3. Host tools — NAS-side capabilities (host status today; skills, shares
 *    and automations in later milestones) exposed as regular pi tools.
 */

import type { ExtensionAPI, ProjectTrustEventResult } from "@earendil-works/pi-coding-agent";
import type { TSchema } from "typebox";

import { HostClient, type PolicyVerdict } from "./host-client.js";
import { asSchema, nasTools } from "./nas-tools.js";
import { formatTOSResult, tosEmptyParams, tosTools } from "./tos-tools.js";

// The bridge is shipped as plain compiled JS without node_modules (pi loads
// it with jiti). Type imports are erased by tsc, and the one tool schema is
// a literal, so the runtime side stays dependency-free. If a tool ever needs
// a richer TypeBox schema, bundle the bridge with esbuild instead.
const EmptyParams = { type: "object", properties: {}, required: [] } as unknown as TSchema;

export default function pagentBridge(pi: ExtensionAPI) {
  const host = new HostClient(process.env.PAGENT_HOST_URL);
  // The host runs pi with its own cwd; honoring it keeps the gate honest
  // about where file-touching tools can act.
  const rootDir = process.env.PAGENT_ROOT_DIR ?? process.cwd();
  const trustAuto = process.env.PAGENT_TRUST_AUTO === "yes";

  // -- 1. policy gate ------------------------------------------------------

  pi.on("tool_call", async (event, ctx) => {
    let verdict: PolicyVerdict;
    try {
      verdict = await host.decide({ tool: event.toolName, input: event.input });
    } catch (err) {
      // Fail closed: an unreachable host must not silently open the gates.
      return { block: true, reason: `pagent host unreachable: ${String(err)}` };
    }

    switch (verdict.decision) {
      case "allow":
        return undefined;
      case "deny":
        return { block: true, reason: verdict.reason ?? "blocked by pagent policy" };
      case "confirm":
        break;
    }

    if (!ctx.hasUI) {
      return { block: true, reason: "confirmation required but no UI available" };
    }
    const summary = describeCall(event.toolName, event.input);
    const ok = await ctx.ui.confirm(
      "pagent: confirm tool call",
      `${summary}\n\n${verdict.reason ?? "Requested by the agent."}`,
    );
    if (!ok) {
      return { block: true, reason: "denied by user in pagent" };
    }
    return undefined;
  });

  // -- 1b. reply language ----------------------------------------------------

  // The web UI archives a language preference (auto/zh-CN/en); the host
  // passes the resolved instruction via env. Appended through
  // before_agent_start so the model answers in the user's language.
  const localeInstruction = [
    process.env.PAGENT_LOCALE_INSTRUCTION,
    "Use pagent_tos_apps, pagent_tos_storage and pagent_tos_desktop for TOS system queries. The host manages endpoints and login. Never guess API addresses or retry with shell requests.",
  ].filter(Boolean).join("\n");
  pi.on("before_agent_start", (event) => ({
    systemPrompt: `${event.systemPrompt}\n\n${localeInstruction}`,
  }));

  // -- 2. project trust ----------------------------------------------------

  pi.on("project_trust", (_event, _ctx): ProjectTrustEventResult => {
    // The host only spawns pi inside directories it manages, and the web UI
    // cannot answer TUI prompts anyway. A future policy-driven trust config
    // can flip this to per-directory decisions from the host.
    return trustAuto ? { trusted: "yes", remember: false } : { trusted: "undecided" };
  });

  // -- 3. host tools -------------------------------------------------------

  pi.registerTool({
    name: "pagent_host_info",
    label: "pagent host info",
    description:
      "Report the pagent host version, the pi version it embeds, and the managed NAS " +
      "directory. Use it to check that the pagent backend is reachable.",
    parameters: EmptyParams,
    async execute() {
      try {
        const info = await host.info();
        return {
          content: [
            {
              type: "text",
              text:
                `pagent host: ${info.version}\n` +
                `pi: ${info.pi}\n` +
                `managed directory: ${rootDir}`,
            },
          ],
          details: { ...info, rootDir },
        };
      } catch (err) {
        return {
          content: [{ type: "text", text: `pagent host unreachable: ${String(err)}` }],
          details: undefined,
          isError: true,
        };
      }
    },
  });

  // NAS file tools (list/read/write/mkdir/move/remove/usage). The host's
  // fence enforces where they can touch; the policy gate above already
  // confirmed each call before execute runs.
  for (const tool of nasTools(host)) {
    pi.registerTool({
      name: tool.name,
      label: tool.label,
      description: tool.description,
      parameters: asSchema(tool.parameters),
      annotations: tool.name.startsWith("pagent_fs_remove")
        ? { readOnlyHint: false, destructiveHint: true }
        : { readOnlyHint: tool.name.endsWith("_read") || tool.name.endsWith("_list") || tool.name.endsWith("_usage") || tool.name.endsWith("_search") },
      async execute(_toolCallId, params) {
        try {
          const text = await tool.run(host, params as Record<string, unknown>);
          return { content: [{ type: "text", text }], details: undefined };
        } catch (err) {
          return {
            content: [{ type: "text", text: `pagent fs error: ${String(err)}` }],
            details: undefined,
            isError: true,
          };
        }
      },
    });
  }

  // semantic search over the AI library (host does embedding + ranking)
  pi.registerTool({
    name: "pagent_search",
    label: "semantic search",
    description:
      "Search the AI library (the shared folders the user selected on the Files " +
      "page) by MEANING, not by filename — e.g. 'backup retention policy' finds " +
      "documents about that topic even without those words. Covers documents " +
      "(text + PDF bodies) and media files by name (audio/video/image). Requires " +
      "the host to have an embedding model configured; falls back with an error " +
      "otherwise.",
    parameters: {
      type: "object",
      properties: {
        q: { type: "string", description: "Natural-language search query" },
        limit: { type: "number", description: "Max results (default 8, max 50)" },
      },
      required: ["q"],
    } as unknown as TSchema,
    annotations: { readOnlyHint: true },
    async execute(_toolCallId, params) {
      try {
        const hits = await host.search<{ path: string; score: number; text: string }[]>({
          q: String((params as Record<string, unknown>).q ?? ""),
          limit: String((params as Record<string, unknown>).limit ?? 8),
        });
        if (hits.length === 0) {
          return { content: [{ type: "text", text: "no matches in the index" }], details: undefined };
        }
        const lines = hits.map(
          (h, i) =>
            `${i + 1}. ${h.path} (score ${h.score.toFixed(3)})\n   ` +
            h.text.slice(0, 200).replace(/\s+/g, " "),
        );
        return {
          content: [{ type: "text", text: lines.join("\n") }],
          details: undefined,
        };
      } catch (err) {
        return {
          content: [{ type: "text", text: `pagent search error: ${String(err)}` }],
          details: undefined,
          isError: true,
        };
      }
    },
  });

  // -- diagnostics ---------------------------------------------------------

  pi.registerCommand("pagent-status", {
    description: "Check the pagent host connection",
    handler: async (_args, ctx) => {
      try {
        const info = await host.info();
        ctx.ui.notify(`pagent ${info.version} (pi ${info.pi}) reachable`, "info");
      } catch (err) {
        ctx.ui.notify(`pagent host unreachable: ${String(err)}`, "error");
      }
    },
  });

  // Read-only TOS system tools (experimental; disabled until configured).
  for (const tool of tosTools()) {
    pi.registerTool({
      name: tool.name,
      label: tool.label,
      description: tool.description,
      parameters: tosEmptyParams as never,
      annotations: { readOnlyHint: true },
      async execute() {
        try {
          const raw = await host.tosGet(tool.path);
          const text = formatTOSResult(tool.name, raw);
          return { content: [{ type: "text", text }], details: undefined };
        } catch (err) {
          return {
            content: [{ type: "text", text: `TOS API error: ${String(err)}` }],
            details: undefined,
            isError: true,
          };
        }
      },
    });
  }
}

function describeCall(tool: string, input: unknown): string {
  if (tool === "bash" && input && typeof input === "object" && "command" in input) {
    return `bash: ${String((input as { command: unknown }).command)}`;
  }
  if ((tool === "read" || tool === "write" || tool === "edit") && input && typeof input === "object" && "path" in input) {
    return `${tool}: ${String((input as { path: unknown }).path)}`;
  }
  return `${tool}: ${JSON.stringify(input).slice(0, 200)}`;
}
