/** Set by App.vue so any 401 (no/expired TOS session) or 403 (user not
 * authorized for this app) can surface the corresponding layer. */
export let onUnauthorized: (() => void) | null = null;
export function setUnauthorizedHandler(fn: () => void): void {
  onUnauthorized = fn;
}
export let onForbidden: ((user: { name?: string } | null) => void) | null = null;
export function setForbiddenHandler(fn: (user: { name?: string } | null) => void): void {
  onForbidden = fn;
}

/** The platform proxies browser traffic: the page lives at /pagent/ (portal
 * route) while the API is reached through /v2/proxy/pagent/ (guide §8.9).
 * Everything is same-origin (the TOS web listener). */
export const API_BASE = "/v2/proxy/pagent";

/** CSRF token for the platform channel (guide §8.10): the request-level
 * X-Csrf-Token must mirror the X-Csrf-Token cookie. */
function csrfToken(): string {
  const prefix = "X-Csrf-Token=";
  for (const item of document.cookie.split(";")) {
    const trimmed = item.trim();
    if (trimmed.startsWith(prefix)) return trimmed.slice(prefix.length);
  }
  return "";
}

export async function request(path: string, options?: RequestInit): Promise<Response> {
  const opts: RequestInit = { ...options, credentials: "include" };
  const method = (opts.method ?? "GET").toUpperCase();
  opts.headers = { ...((opts.headers as Record<string, string>) ?? {}) };
  if (method !== "GET" && method !== "HEAD") {
    // CSRF: mutating requests must carry this custom header (forces a CORS
    // preflight for cross-site callers) — see internal/server/auth.go.
    opts.headers["X-Pagent-Client"] = "web";
  }
  const csrf = csrfToken();
  if (csrf) opts.headers["X-Csrf-Token"] = csrf;
  const url = path.startsWith("/") && !path.startsWith(API_BASE) ? API_BASE + path : path;
  const response = await fetch(url, opts);
  if (response.status === 401 && onUnauthorized) onUnauthorized();
  if (response.status === 403 && onForbidden) {
    const body = await response.json().catch(() => null);
    onForbidden(body?.user ?? null);
    const err = new Error(body?.error || `HTTP ${response.status}`);
    (err as Error & { silent?: boolean }).silent = true;
    throw err;
  }
  if (!response.ok) {
    const body = await response.json().catch(() => null);
    throw new Error(body?.error || `HTTP ${response.status}`);
  }
  return response;
}

export function jsonRequest(path: string, method: string, body: unknown): Promise<Response> {
  return request(path, {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
  });
}
