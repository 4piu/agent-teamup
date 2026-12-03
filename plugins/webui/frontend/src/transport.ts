export interface BrowserSession {
  csrfToken: string;
  tabID: string;
  loadID: string;
  wait: () => Promise<(error: unknown) => void>;
  refused: (error: unknown) => void;
  checkStream: () => Promise<void>;
  track: (stream: EventSourceLike) => () => void;
  /** Calls the listener once if this tab is replaced by a newer load (R-38), however the room learned it. */
  onReplaced?: (listener: () => void) => void;
  state: string;
}
export interface EventSourceLike {
  close(): void;
  addEventListener(type: string, listener: (event: MessageEvent<string>) => void): void;
  onopen: (() => void) | null;
  onerror: (() => void) | null;
  onmessage: (() => void) | null;
}
export interface RoomTransport {
  fetchJSON<T>(path: string, init?: RoomRequestInit): Promise<T>;
  events(path: string): EventSourceLike;
  /** Optional: calls the listener once when the transport learns outside a request that this tab was replaced (R-38). */
  onReplaced?(listener: () => void): void;
  later(callback: () => void, milliseconds: number): number;
  cancelLater(handle: number): void;
}
export type RoomRequestInit = RequestInit & {uploadProgress?: (loaded: number, total?: number) => void; decodeJSON?: (text: string) => unknown};
/**
 * A refused request. Its message is core's own one-line reason when the
 * response carries one ({error: {message}}), so a failure names its cause
 * (owner, 2026-10-14: Pause failed with only "Teamup request failed (400)").
 */
export class HTTPError extends Error {
  constructor(readonly status: number, readonly document?: unknown) { super(httpErrorMessage(status, document)); }
}
function httpErrorMessage(status: number, document: unknown): string {
  const reason = (document as {error?: {message?: unknown}} | null | undefined)?.error?.message;
  return typeof reason === "string" && reason.trim() ? `${reason.trim()} (${status})` : `Teamup request failed (${status})`;
}
export class TransportResponseLostError extends Error {
  /** `read`: the request only read, so a lost answer left nothing uncertain behind it. */
  constructor(cause?: unknown, readonly read = false) { super("The request may have reached Teamup, but its response was lost.", {cause}); }
}
export const reconnectDelay = (attempt: number): number => Math.min(250 * 2 ** attempt, 10_000);
// Decision: bind resources to an explicit authenticated prefix, not the page URL.
// Serves: a clean project address with scoped cookies. Evidence: fetch, XHR and
// SSE shared the document base. Alternative: redirects expose it. Cost: one base.
export function browserURL(path: string, authenticatedBase: string, tabID?: string, loadID?: string): string {
  const suffix=path.replace(/^\//, "");
  if (!suffix.startsWith("api/")) return `${authenticatedBase}${suffix}`;
  if (!tabID || !loadID) throw new Error("The browser tab identity is unavailable.");
  const separator=suffix.indexOf("?"), route=separator<0?suffix:suffix.slice(0,separator);
  const values=new URLSearchParams(separator<0?undefined:suffix.slice(separator+1));
  values.set("tab",tabID);values.set("load",loadID);
  return `${authenticatedBase}${route}?${values}`;
}
export function createBrowserTransport(session: BrowserSession, authenticatedBase: string): RoomTransport {
  return {
    async fetchJSON<T>(path: string, init?: RoomRequestInit): Promise<T> {
      const refused = await session.wait();
      const method = (init?.method ?? "GET").toUpperCase();
      const headers = new Headers(init?.headers);
      if (method !== "GET" && method !== "HEAD") headers.set("X-Teamup-CSRF", session.csrfToken);
      if (init?.body instanceof FormData) {
        try {return await uploadJSON<T>(browserURL(path, authenticatedBase, session.tabID, session.loadID), init, headers);}
        catch (error) {refused(error);throw error;}
      }
      let response: Response;
      try { response = await fetch(browserURL(path, authenticatedBase, session.tabID, session.loadID), {...init, method, headers, credentials: "same-origin"}); }
      catch (error) { throw new TransportResponseLostError(error, method === "GET" || method === "HEAD"); }
      if (!response.ok) {
        let document: unknown;
        try { document = init?.decodeJSON ? init.decodeJSON(await response.text()) : await response.json(); } catch { /* status remains definitive */ }
        // A proxy or core 5xx after a mutation is not proof that admission had
        // no effect. Only the proxy's explicit pre-send marker permits a new
        // request; otherwise callers retain their original body and key.
        if (method !== "GET" && method !== "HEAD" && response.status >= 500 &&
          response.headers.get("X-Teamup-Proxy-Admission") !== "not-sent") {
          throw new TransportResponseLostError(new HTTPError(response.status, document));
        }
        const error = new HTTPError(response.status, document);
        refused(error);
        throw error;
      }
      if (response.status === 204) return undefined as T;
      try { return (init?.decodeJSON ? init.decodeJSON(await response.text()) : await response.json()) as T; }
      catch (error) { throw new TransportResponseLostError(error, method === "GET" || method === "HEAD"); }
    },
    events(path: string): EventSourceLike { return sessionEvents(browserURL(path, authenticatedBase, session.tabID, session.loadID), session); },
    onReplaced(listener) { session.onReplaced?.(listener); },
    later(callback, milliseconds) { return window.setTimeout(callback, milliseconds); },
    cancelLater(handle) { window.clearTimeout(handle); }
  };
}

// Decision: XHR for multipart only, for actual encoded-body progress.
// Serves: the request progress bar. Fetch has no portable upload-progress
// event. Alternative: pretend file-read progress was transfer progress.
// Cost: a small transport with the same definitive/uncertain error rules.
function uploadJSON<T>(path: string, init: RoomRequestInit, headers: Headers): Promise<T> {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    const stop = () => xhr.abort();
    const finish = (error?: unknown, value?: T) => {
      init.signal?.removeEventListener("abort", stop);
      if (error) reject(error); else resolve(value as T);
    };
    xhr.open(init.method ?? "POST", path);
    xhr.withCredentials = true;
    headers.forEach((value, name) => xhr.setRequestHeader(name, value));
    xhr.upload.onprogress = (event) => init.uploadProgress?.(event.loaded, event.lengthComputable ? event.total : undefined);
    xhr.onerror = () => finish(new TransportResponseLostError());
    xhr.onabort = () => finish(new TransportResponseLostError());
    xhr.onload = () => {
      let document: unknown;
      let decodeError: unknown;
      try { document = xhr.responseText ? JSON.parse(xhr.responseText) : undefined; }
      catch (cause) { decodeError = cause; }
      if (xhr.status === 0) { finish(new TransportResponseLostError()); return; }
      if (xhr.status < 200 || xhr.status >= 300) {
        const error = new HTTPError(xhr.status, document);
        finish(xhr.status >= 500 && xhr.getResponseHeader("X-Teamup-Proxy-Admission") !== "not-sent"
          ? new TransportResponseLostError(error) : error);
      } else if (decodeError) finish(new TransportResponseLostError(decodeError));
      else finish(undefined, document as T);
    };
    if (init.signal?.aborted) { finish(new TransportResponseLostError()); return; }
    init.signal?.addEventListener("abort", stop, {once: true});
    xhr.send(init.body as FormData);
  });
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

// Defer stream construction behind the same gate as HTTP, and close a failed
// native stream before its browser-owned reconnect can bypass denial checks.
export function sessionEvents(path: string, session: BrowserSession, reconnect = false): EventSourceLike {
  let native: EventSource | undefined;
  let closed = false;
  let retry = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  const listeners: [string, (event: MessageEvent<string>) => void][] = [];
  let untrack: (() => void) | undefined;
  const stream: EventSourceLike = {
    onopen: null, onerror: null, onmessage: null,
    close() {closed = true; native?.close();if (timer !== undefined) clearTimeout(timer); untrack?.();},
    addEventListener(type, listener) {listeners.push([type, listener]);native?.addEventListener(type, listener as EventListener);}
  };
  untrack = session.track(stream);
  const open = async () => {
    try {
      await session.wait(); if (closed) return;
      native = new EventSource(path);
      for (const [type, listener] of listeners) native.addEventListener(type, listener as EventListener);
      native.onopen = () => {retry = 0;stream.onopen?.();};
      native.onmessage = () => stream.onmessage?.();
      native.onerror = () => {
        native?.close();
        void (async () => {
          await session.checkStream();
          if (closed || session.state === "denied") return;
          stream.onerror?.();
          if (reconnect && !closed) timer = setTimeout(() => {timer = undefined;void open();}, reconnectDelay(retry++));
        })();
      };
    } catch {if (!closed && session.state !== "denied") stream.onerror?.();}
  };
  void open();
  return stream;
}
