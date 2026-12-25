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

// Paths supplied by callers already include /api. Match the page's own
// route first. A static portal can expose only the platform proxy channel.
let apiBase = "";
export function getApiBase(): string {
  return apiBase;
}

export function tosLoginUrl(location: Location): string {
  const url = new URL("/tos/?id=pagent#/", location.origin);
  if (location.port === "18260") {
    url.port = location.protocol === "https:" ? "5443" : "8181";
  }
  return url.href;
}

type AuthResult =
  | { state: "ready" | "login" | "offline" }
  | { state: "forbidden"; user?: { name?: string } };

export async function initApiBase(path = window.location.pathname): Promise<AuthResult> {
  const proxy = "/v2/proxy/pagent";
  const bases = path.startsWith("/pagent/") ? ["/pagent", proxy]
    : path.startsWith(proxy + "/") ? [proxy, "/pagent"] : [""];
  for (const base of bases) {
    const ctrl = new AbortController();
    const timeout = setTimeout(() => ctrl.abort(), 10000);
    try {
      const resp = await fetch(base + "/api/auth", {
        headers: apiHeaders(), credentials: "include", cache: "no-store", signal: ctrl.signal,
      });
      if (resp.status === 401) return { state: "login" };
      const body = await resp.json().catch(() => null);
      if (resp.status === 403 && body?.reason === "app_not_authorized") {
        return { state: "forbidden", user: body.user };
      }
      if (resp.status === 404 || (resp.ok && !body)) continue;
      if (!resp.ok) return { state: "offline" };
      // TOS can return a 200 JSON login failure from /v2/proxy.
      if (body.authenticated === false || body.is_login === false) return { state: "login" };
      if (body.authenticated === true && body.user?.name) {
        apiBase = base;
        return { state: "ready" };
      }
    } catch {
      return { state: "offline" };
    } finally {
      clearTimeout(timeout);
    }
  }
  return { state: "offline" };
}

/** CSRF token for the platform channel (guide §8.10): the request-level
 * X-Csrf-Token must mirror the X-Csrf-Token cookie. */
function csrfToken(): string {
  if (typeof document === "undefined") return "";
  const prefix = "X-Csrf-Token=";
  for (const item of document.cookie.split(";")) {
    const trimmed = item.trim();
    if (trimmed.startsWith(prefix)) return trimmed.slice(prefix.length);
  }
  return "";
}

export function apiHeaders(initial?: HeadersInit): Headers {
  const headers = new Headers(initial);
  const csrf = csrfToken();
  if (csrf) headers.set("X-Csrf-Token", csrf);
  headers.set("X-Pagent-Client", "web");
  return headers;
}

export async function request(path: string, options?: RequestInit): Promise<Response> {
  if (!path.startsWith("/api/")) throw new Error("Invalid API path");
  const response = await fetch(apiBase + path, {
    ...options, credentials: "include", headers: apiHeaders(options?.headers),
  });
  if (response.status === 401) onUnauthorized?.();
  if (!response.ok) {
    const body = await response.json().catch(() => null);
    const err = new Error(body?.error || `HTTP ${response.status}`);
    // A denied admin action must not lock the user out of the entire app.
    if (response.status === 403 && body?.reason === "app_not_authorized") {
      onForbidden?.(body.user ?? null);
      (err as Error & { silent?: boolean }).silent = true;
    }
    throw err;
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
