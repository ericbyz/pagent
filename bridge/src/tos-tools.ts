// Read-only TOS system tools. Every call proxies through the host, which
// enforces the allowlist (/v2/app/list, /v2/storage/, /v2/desktop/init,
// /v2/system/) and owns the TOS credentials. Experimental: disabled unless
// the user fills in their TOS account in Settings.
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
