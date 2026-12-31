/**
 * Client for the pagent host's bridge API.
 *
 * The extension runs inside the pi child process; the Go host is reachable
 * over loopback HTTP (PAGENT_HOST_URL, default http://127.0.0.1:18260).
 * Every call is best-effort with a short timeout: a broken host must fail
 * closed (deny), never hang the agent turn.
 */

const DEFAULT_HOST_URL = "http://127.0.0.1:18260";
const POLICY_TIMEOUT_MS = 5000;
const TOOL_TIMEOUT_MS = 60000;
// The host mints this per spawn and hands it over through the environment;
// loopback alone is not accepted (SEC-3).
const BRIDGE_TOKEN = process.env.PAGENT_BRIDGE_TOKEN ?? "";

export type PolicyDecision = "allow" | "confirm" | "deny";

export interface PolicyRequest {
  tool: string;
  input: unknown;
}

export interface PolicyVerdict {
  decision: PolicyDecision;
  reason?: string;
}

export interface HostInfo {
  version: string;
  pi: string;
}

export class HostClient {
  private readonly baseUrl: string;

  constructor(baseUrl?: string) {
    this.baseUrl = (baseUrl ?? process.env.PAGENT_HOST_URL ?? DEFAULT_HOST_URL).replace(/\/$/, "");
  }

  async info(): Promise<HostInfo> {
    return this.get<HostInfo>("/api/bridge/info");
  }

  async decide(req: PolicyRequest): Promise<PolicyVerdict> {
    return this.post<PolicyVerdict>("/api/bridge/policy", req);
  }

  /** Call one fenced file operation on the host (see /api/fs/*). */
  async fs<T = Record<string, unknown>>(op: string, body: Record<string, unknown>): Promise<T> {
    return this.post<T>(`/api/fs/${op}`, body);
  }

  /** Whitelisted read from the TOS web API. */
  async tosGet<T = Record<string, unknown>>(path: string): Promise<T> {
    return this.post<T>("/api/tos/get", { path });
  }

  /** One allowlisted read-only TOS CLI query (internal/toscli). */
  async tosCLI<T = unknown>(command: string): Promise<T> {
    return this.post<T>("/api/tos/cli", { command });
  }

  /** Read variant goes over GET with a query parameter. */
  async fsGet<T = Record<string, unknown>>(op: string, query: Record<string, string>): Promise<T> {
    const qs = new URLSearchParams(query).toString();
    return this.get<T>(`/api/fs/${op}?${qs}`);
  }

  /** Semantic search over the host's embedding index. */
  async search<T>(query: Record<string, string>): Promise<{ hits: T; degraded: boolean }> {
    const qs = new URLSearchParams(query).toString();
    const resp = await this.fetchWithTimeout("/api/search?" + qs, { method: "GET" });
    return {
      hits: await this.parse<T>(resp),
      degraded: resp.headers.get("X-Pagent-Search-Mode") === "lexical",
    };
  }

  private async get<T>(path: string): Promise<T> {
    const resp = await this.fetchWithTimeout(path, { method: "GET" });
    return this.parse<T>(resp);
  }

  private async post<T>(path: string, body: unknown): Promise<T> {
    const resp = await this.fetchWithTimeout(path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body),
    });
    return this.parse<T>(resp);
  }

  private async fetchWithTimeout(path: string, init: RequestInit): Promise<Response> {
    const timeout = path === "/api/bridge/policy" ? POLICY_TIMEOUT_MS : TOOL_TIMEOUT_MS;
    const headers = { ...init.headers } as Record<string, string>;
    if (BRIDGE_TOKEN) {
      headers["X-Pagent-Token"] = BRIDGE_TOKEN;
    }
    try {
      return await fetch(`${this.baseUrl}${path}`, { ...init, headers, signal: AbortSignal.timeout(timeout) });
    } catch (err) {
      const cause = err instanceof Error ? err.message : String(err);
      throw new Error(`pagent ${path.split("?")[0]}: ${cause}`);
    }
  }

  private async parse<T>(resp: Response): Promise<T> {
    if (!resp.ok) {
      const body = await resp.json().catch(() => null) as { error?: unknown } | null;
      const detail = typeof body?.error === "string" ? body.error.slice(0, 512) : resp.statusText;
      throw new Error(`${new URL(resp.url).pathname} (HTTP ${resp.status}): ${detail}`);
    }
    return (await resp.json()) as T;
  }
}
