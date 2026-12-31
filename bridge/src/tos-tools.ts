// Read-only TOS system tools. The host owns the endpoint allowlist and credentials.
import type { HostClient } from "./host-client.js";

type Schema = Record<string, unknown>;

export interface TOSSpec {
  name: string;
  label: string;
  description: string;
  path: string;
  // cli: true registers a pagent_tos_cli tool whose single parameter is an
  // enum over CLI_COMMANDS (host-side allowlist, internal/toscli — keep the
  // two lists in sync). Regular entries proxy /api/tos/get with `path`.
  cli?: boolean;
}

// Mirror of internal/toscli allowlist keys. The host rejects anything else,
// so a stale bridge only loses commands, never gains them.
export const CLI_COMMANDS = [
  "info",
  "fan status",
  "user list",
  "shared-folder list",
  "service list",
  "app list",
  "ssh status",
  "log view",
  "disk list",
  "volume list",
  "storage info",
  "array list",
  "network info",
] as const;

export function tosTools(): TOSSpec[] {
  return [
    {
      name: "pagent_tos_apps",
      label: "TOS app list",
      description:
        "List the apps installed on this TOS system (name, id, version, running " +
        "state). Experimental: requires the TOS account to be configured in " +
        "pagent Settings.",
      path: "/v2/app/list",
    },
    {
      name: "pagent_tos_storage",
      label: "TOS storage",
      description:
        "List storage volumes and disks of this TOS system. Experimental: " +
        "requires the TOS account to be configured in pagent Settings.",
      path: "/v2/storage/list/volume",
    },
    {
      name: "pagent_tos_desktop",
      label: "TOS desktop init",
      description:
        "Fetch the TOS desktop init payload (system name, user role, language " +
        "settings). Experimental: requires the TOS account in pagent Settings.",
      path: "/v2/desktop/init",
    },
    {
      name: "pagent_tos_cli",
      label: "TOS system query",
      description:
        "Read-only TOS system query via the local CLI. Pick one command from " +
        "the enum. Guidance: 'info' = CPU/memory usage, temperatures, uptime, fan; " +
        "'disk list' = physical disks with health and temperature; 'volume list' = " +
        "volumes with capacity and usage percent; 'storage info' = storage summary; " +
        "'array list' = RAID arrays; 'shared-folder list' = SMB shares; 'service list' " +
        "= system services and state; 'app list' = installed app-center apps; " +
        "'user list' = TOS accounts; 'ssh status' = SSH service; 'fan status' = cooling; " +
        "'log view' = recent system log entries; 'network info' = interfaces. " +
        "Use it for any hardware/system status question; do not guess values.",
      path: "__cli__",
      cli: true,
    },
  ];
}

export const tosEmptyParams: Schema = { type: "object", properties: {}, required: [] };

export const tosCLIParams: Schema = {
  type: "object",
  properties: {
    command: {
      type: "string",
      enum: [...CLI_COMMANDS],
      description: "The read-only TOS CLI query to run",
    },
  },
  required: ["command"],
} as unknown as Schema;

// TOS includes the online store and long release notes in the app response.
// Keep the installed inventory complete and the tool result valid JSON.
export function formatTOSResult(name: string, raw: Record<string, unknown>): string {
  if (raw.code === false || raw.is_login === false) {
    throw new Error(String(raw.msg || "TOS rejected the request; check account settings"));
  }
  if (name === "pagent_tos_apps") {
    const data = raw.data as { install_list?: Record<string, Record<string, unknown>> } | undefined;
    if (data?.install_list) {
      const installed = Object.entries(data.install_list).map(([key, app]) => ({
        id: app.id ?? key,
        name: app.name,
        version: app.local_version || app.version,
        is_running: app.is_running,
      }));
      return JSON.stringify({ installed });
    }
  }
  return JSON.stringify(raw);
}
