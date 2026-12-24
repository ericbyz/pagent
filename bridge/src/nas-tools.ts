// NAS file tools exposed to the agent. Every call goes through the host's
// fenced file service (/api/fs/*), which enforces the path fence and the
// policy engine; the tools here are thin typed wrappers.
import type { TSchema } from "typebox";

import type { HostClient } from "./host-client.js";

// Literal JSON schemas: the bridge ships without node_modules, so TypeBox
// values cannot be constructed at runtime (type-only import, erased by tsc).
type Schema = Record<string, unknown>;
const schema = (properties: Schema, required: string[]): Schema => ({
  type: "object",
  properties,
  required,
});

const str = (description: string) => ({ type: "string", description });

export interface ToolSpec {
  name: string;
  label: string;
  description: string;
  parameters: Schema;
  run: (host: HostClient, input: Record<string, unknown>) => Promise<string>;
}

export function nasTools(host: HostClient): ToolSpec[] {
  return [
    {
      name: "pagent_fs_list",
      label: "list directory",
      description:
        "List a directory on the NAS (fenced: the managed workdir and configured " +
        "shared roots). Returns entries with type and size. Use this to explore " +
        "before any file operation.",
      parameters: schema({ path: str("Absolute directory path, e.g. /Volume1/photos") }, ["path"]),
      run: async (h, i) => {
        const entries = await h.fs<{ name: string; is_dir: boolean; size: number }[]>("list", {
          path: String(i.path),
        });
        return entries
          .map((e) => (e.is_dir ? `[dir]  ${e.name}` : `[file] ${e.name} (${e.size} bytes)`))
          .join("\n");
      },
    },
    {
      name: "pagent_fs_read",
      label: "read file",
      description:
        "Read a text file from the fenced NAS roots. Returns up to 1 MiB per call. " +
        "For larger files pass offset/limit (byte window) to page through; the " +
        "response size field is the full file size.",
      parameters: schema(
        {
          path: str("Absolute file path"),
          offset: { type: "number", description: "Byte offset to start reading from (default 0)" },
          limit: { type: "number", description: "Max bytes to return in this call (max 1 MiB)" },
        },
        ["path"],
      ),
      run: async (h, i) => {
        const q: Record<string, string> = { path: String(i.path) };
        if (i.offset != null) {
          q.offset = String(i.offset);
        }
        if (i.limit != null) {
          q.limit = String(i.limit);
        }
        const r = await h.fsGet<{ content: string; size: number }>("read", q);
        return r.content;
      },
    },
    {
      name: "pagent_fs_write",
      label: "write file",
      description:
        "Create or overwrite a text file inside a writable root (the managed " +
        "workdir, or roots marked rw in the pagent config). Shared roots are " +
        "read-only by default.",
      parameters: schema(
        {
          path: str("Absolute file path inside a writable root"),
          content: str("Full file content to write"),
          overwrite: { type: "boolean", description: "Replace an existing file" },
        },
        ["path", "content"],
      ),
      run: async (h, i) => {
        await h.fs("write", {
          path: String(i.path),
          content: String(i.content ?? ""),
          overwrite: Boolean(i.overwrite),
        });
        return `written: ${i.path}`;
      },
    },
    {
      name: "pagent_fs_mkdir",
      label: "create directory",
      description: "Create a directory (with parents) inside a writable root.",
      parameters: schema({ path: str("Absolute directory path") }, ["path"]),
      run: async (h, i) => {
        await h.fs("mkdir", { path: String(i.path) });
        return `created: ${i.path}`;
      },
    },
    {
      name: "pagent_fs_move",
      label: "move / rename",
      description:
        "Rename or move a file or directory. Both paths must stay inside the " +
        "fenced roots and the destination must be in a writable root.",
      parameters: schema(
        { from: str("Absolute source path"), to: str("Absolute destination path") },
        ["from", "to"],
      ),
      run: async (h, i) => {
        await h.fs("move", { from: String(i.from), to: String(i.to) });
        return `moved ${i.from} -> ${i.to}`;
      },
    },
    {
      name: "pagent_fs_remove",
      label: "delete",
      description:
        "Delete a file or an EMPTY directory inside a writable root. Non-empty " +
        "directories are refused: delete their files individually so every " +
        "removal is confirmed. Destructive operation.",
      parameters: schema({ path: str("Absolute path to delete") }, ["path"]),
      run: async (h, i) => {
        await h.fs("remove", { path: String(i.path) });
        return `removed: ${i.path}`;
      },
    },
    {
      name: "pagent_fs_usage",
      label: "disk usage",
      description:
        "Report total and free bytes of the filesystem containing a fenced path. " +
        "Use it before large writes or to answer storage questions.",
      parameters: schema({ path: str("Absolute path inside a fenced root") }, ["path"]),
      run: async (h, i) => {
        const u = await h.fsGet<{ total: number; free: number }>("usage", {
          path: String(i.path),
        });
        const gb = (n: number) => (n / 1024 ** 3).toFixed(1);
        return `total ${gb(u.total)} GiB, free ${gb(u.free)} GiB`;
      },
    },
    {
      name: "pagent_fs_search",
      label: "search text",
      description:
        "Full-text search inside a fenced root: case-insensitive substring match " +
        "across text files (binaries, hidden dirs and node_modules are skipped). " +
        "Returns up to 50 hits with file, line number and matching line. Use it " +
        "to find documents or notes by keyword.",
      parameters: schema(
        {
          path: str("Absolute root path to search under"),
          query: str("Text to search for (case-insensitive)"),
        },
        ["path", "query"],
      ),
      run: async (h, i) => {
        const hits = await h.fsGet<{ path: string; line: number; text: string }[] | null>("search", {
          path: String(i.path),
          query: String(i.query),
        });
        if (!hits?.length) return "no matches";
        return hits.map((x) => `${x.path}:${x.line}: ${x.text}`).join("\n");
      },
    },
  ];
}

// Type guard helper: pi's ToolDefinition wants a TSchema; our literals satisfy
// the shape at runtime and are cast once here.
export const asSchema = (s: Schema) => s as unknown as TSchema;
