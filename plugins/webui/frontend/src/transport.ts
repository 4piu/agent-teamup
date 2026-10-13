export interface BrowserSession { csrfToken: string }
export interface EventSourceLike {
  close(): void;
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void): void;
  onopen: (() => void) | null;
  onerror: (() => void) | null;
  onmessage: (() => void) | null;
}
export interface RoomTransport {
  fetchJSON<T>(path: string, init?: RequestInit): Promise<T>;
  events(path: string): EventSourceLike;
  later(callback: () => void, milliseconds: number): number;
  cancelLater(handle: number): void;
}
export class HTTPError extends Error {
  constructor(readonly status: number, readonly document?: unknown) { super(`Teamup request failed (${status})`); }
}
export class TransportResponseLostError extends Error {
  constructor(cause?: unknown) { super("The request may have reached Teamup, but its response was lost.", {cause}); }
}
export function browserURL(path: string): string {
  const suffix = path.replace(/^\//, "");
  if (typeof document === "undefined") return `/${suffix}`;
  return new URL(suffix, new URL("./", document.baseURI)).pathname + (path.includes("?") ? `?${path.split("?").slice(1).join("?")}` : "");
}
export function createBrowserTransport(session: BrowserSession): RoomTransport {
  return {
    async fetchJSON<T>(path: string, init?: RequestInit): Promise<T> {
      const method = (init?.method ?? "GET").toUpperCase();
      const headers = new Headers(init?.headers);
      if (method !== "GET" && method !== "HEAD") headers.set("X-Teamup-CSRF", session.csrfToken);
      let response: Response;
      try { response = await fetch(browserURL(path), {...init, method, headers, credentials: "same-origin"}); }
      catch (error) { throw new TransportResponseLostError(error); }
      if (!response.ok) {
        let document: unknown;
        try { document = await response.json(); } catch { /* status remains definitive */ }
        // A proxy or core 5xx after a mutation is not proof that admission had
        // no effect. Only the proxy's explicit pre-send marker permits a new
        // request; otherwise callers retain their original body and key.
        if (method !== "GET" && method !== "HEAD" && response.status >= 500 &&
          response.headers.get("X-Teamup-Proxy-Admission") !== "not-sent") {
          throw new TransportResponseLostError(new HTTPError(response.status, document));
        }
        throw new HTTPError(response.status, document);
      }
      if (response.status === 204) return undefined as T;
      try { return await response.json() as T; }
      catch (error) { throw new TransportResponseLostError(error); }
    },
    events(path: string): EventSourceLike { return new EventSource(browserURL(path)) as EventSourceLike; },
    later(callback, milliseconds) { return window.setTimeout(callback, milliseconds); },
    cancelLater(handle) { window.clearTimeout(handle); }
  };
}

/**
 * The Web UI process's own answer to a settings save. Its handlers answer
 * definitely (they write a local file, not the room), so a 5xx is their
 * stated failure, not a lost response.
 */
export function localAnswer(error: unknown): HTTPError | undefined {
  if (error instanceof HTTPError) return error;
  if (error instanceof TransportResponseLostError && error.cause instanceof HTTPError) return error.cause;
  return undefined;
}
