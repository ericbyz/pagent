/** Fetch-based SSE (authz Phase C / platform .sock mode): the platform
 * proxy channel requires an X-Csrf-Token header on API calls (guide §8.10),
 * which native EventSource cannot send — so chat events ride a fetch body
 * parsed by hand. Last-Event-ID replay semantics are preserved. */

export interface SSEHandlers {
  onOpen?: () => void;
  onError?: (status: number) => void; // 401 = session dead; 0 = transport lost
  onMessage: (data: string) => void;
}

export class SSEStream {
  private abort = new AbortController();
  private lastId = "";
  private closed = false;

  constructor(private url: string, private h: SSEHandlers) {}

  start(): void {
    void this.loop();
  }

  close(): void {
    this.closed = true;
    this.abort.abort();
  }

  private async loop(): Promise<void> {
    try {
      const headers: Record<string, string> = {
        "X-Pagent-Client": "web",
        Accept: "text/event-stream",
        "Cache-Control": "no-cache",
      };
      const prefix = "X-Csrf-Token=";
      for (const item of document.cookie.split(";")) {
        const trimmed = item.trim();
        if (trimmed.startsWith(prefix)) headers["X-Csrf-Token"] = trimmed.slice(prefix.length);
      }
      if (this.lastId) headers["Last-Event-ID"] = this.lastId;
      const resp = await fetch(this.url, {
        headers,
        credentials: "include",
        cache: "no-store",
        signal: this.abort.signal,
      });
      if (resp.status === 401) {
        if (!this.closed) this.h.onError?.(401);
        return;
      }
      if (!resp.ok || !resp.body) {
        if (!this.closed) this.h.onError?.(resp.status);
        return;
      }
      this.h.onOpen?.();
      const reader = resp.body.getReader();
      const dec = new TextDecoder();
      let buf = "";
      for (;;) {
        const { done, value } = await reader.read();
        if (done || this.closed) break;
        buf += dec.decode(value, { stream: true });
        let idx: number;
        while ((idx = buf.indexOf("\n\n")) >= 0) {
          const chunk = buf.slice(0, idx);
          buf = buf.slice(idx + 2);
          let data = "";
          let id = "";
          for (const line of chunk.split("\n")) {
            if (line.startsWith("data:")) data += line.slice(5).trimStart();
            else if (line.startsWith("id:")) id = line.slice(3).trim();
          }
          if (data) {
            if (id) this.lastId = id;
            this.h.onMessage(data);
          }
        }
      }
      if (!this.closed) this.h.onError?.(0); // stream ended (restart/idle) → reconnect
    } catch {
      if (!this.closed) this.h.onError?.(0);
    }
  }
}
