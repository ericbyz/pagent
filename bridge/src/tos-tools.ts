// Read-only TOS system tools. The host owns the endpoint allowlist and credentials.
import type { HostClient } from "./host-client.js";

type Schema = Record<string, unknown>;

export interface TOSSpec {
  name: string;
  label: string;
  description: string;
  path: string;
}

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
  ];
}

export const tosEmptyParams: Schema = { type: "object", properties: {}, required: [] };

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
