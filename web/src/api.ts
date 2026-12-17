/** Set by App.vue so any 401 (no/expired session) can surface the login layer. */
export let onUnauthorized: (() => void) | null = null;
export function setUnauthorizedHandler(fn: () => void): void {
  onUnauthorized = fn;
}

export async function request(path: string, options?: RequestInit): Promise<Response> {
  const opts: RequestInit = { ...options };
  const method = (opts.method ?? "GET").toUpperCase();
  if (method !== "GET" && method !== "HEAD") {
    // CSRF: mutating requests must carry this custom header (forces a CORS
    // preflight for cross-site callers) — see internal/server/auth.go.
    opts.headers = { "X-Pagent-Client": "web", ...((opts.headers as Record<string, string>) ?? {}) };
  }
  const response = await fetch(path, opts);
  if (response.status === 401 && onUnauthorized) onUnauthorized();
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
