import {describe, expect, it} from "vitest";
import {HTTPError, localAnswer, TransportResponseLostError} from "./transport";

describe("localAnswer", () => {
  it("keeps the Web UI process's stated failure even when a 5xx was classed as possibly lost", () => {
    const stated = new HTTPError(500, {error: {code: "project_unwritable", message: "project.json is not writable"}});
    expect(localAnswer(new TransportResponseLostError(stated))).toBe(stated);
    expect(localAnswer(stated)).toBe(stated);
  });
  it("leaves a network failure without an answer", () => {
    expect(localAnswer(new TransportResponseLostError(new TypeError("Failed to fetch")))).toBeUndefined();
    expect(localAnswer(new Error("other"))).toBeUndefined();
  });
});

describe("HTTPError", () => {
  it("names core's own reason when the response carries one (owner, 2026-10-14)", () => {
    expect(new HTTPError(400, {error: {code: "invalid_request", message: "expected_revision is required"}}).message).toBe("expected_revision is required (400)");
  });
  it("falls back to the status when there is no reason", () => {
    expect(new HTTPError(502).message).toBe("Teamup request failed (502)");
    expect(new HTTPError(400, {error: {message: "   "}}).message).toBe("Teamup request failed (400)");
    expect(new HTTPError(400, "not json").message).toBe("Teamup request failed (400)");
  });
});

describe("activation transport boundary", () => {
  it("makes no HTTP request or multipart encoder before activation succeeds", async () => {
    const {vi} = await import("vitest");
    const {createBrowserTransport} = await import("./transport");
    let release!: () => void;
    const wait = new Promise<void>(done => {release = done;});
    const fetcher = vi.fn().mockResolvedValue(new Response(JSON.stringify({ok:true})));
    vi.stubGlobal("fetch", fetcher);
    let xhrCount = 0;
    class XHR {
      upload = {};
      status = 200;
      responseText = '{"ok":true}';
      onload?: () => void;
      constructor() {xhrCount++;}
      open() {}
      setRequestHeader() {}
      send() {this.onload?.();}
    }
    vi.stubGlobal("XMLHttpRequest", XHR);
    try {
      const transport = createBrowserTransport({tabID:"0123456789abcdef0123456789abcdef",loadID:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",csrfToken:"token",state:"ready",wait:async()=>{await wait;return ()=>{};},refused:()=>{},checkStream:async()=>{},track:()=>()=>{}}, `/test/c/${"n".repeat(43)}/`);
      const read = transport.fetchJSON("/api/v1/snapshot");
      const form = new FormData();form.append("file",new Blob(["data"]),"a.txt");
      const upload = transport.fetchJSON("/api/v1/attachments",{method:"POST",body:form});
      expect(fetcher).not.toHaveBeenCalled();expect(xhrCount).toBe(0);
      release();await Promise.all([read,upload]);expect(fetcher).toHaveBeenCalledTimes(1);expect(xhrCount).toBe(1);
    } finally {vi.unstubAllGlobals();}
  });
  // AT-144 A6 (P4): only a read that lost its answer to a fetch failure says the room can't be reached.
  it("marks a lost answer as a read only for GET and HEAD, so the page can say the room can't be reached", async () => {
    const {vi} = await import("vitest");
    const {createBrowserTransport, TransportResponseLostError} = await import("./transport");
    vi.stubGlobal("fetch", vi.fn().mockRejectedValue(new TypeError("Failed to fetch")));
    try {
      const transport = createBrowserTransport({tabID:"0123456789abcdef0123456789abcdef",loadID:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",csrfToken:"token",state:"ready",wait:async()=>()=>{},refused:()=>{},checkStream:async()=>{},track:()=>()=>{}}, `/test/c/${"n".repeat(43)}/`);
      const lost = async (path: string, method?: string) => transport.fetchJSON(path, method ? {method} : undefined).catch((error) => error as TransportResponseLostError);
      for (const method of [undefined, "GET", "HEAD"]) expect(await lost("/api/v1/snapshot", method)).toMatchObject({read: true});
      for (const method of ["POST", "PUT", "DELETE"]) expect(await lost("/api/v1/messages", method)).toMatchObject({read: false});
    } finally {vi.unstubAllGlobals();}
  });
  it("presence reconnects passively after a positive auth check and stops when retired", async () => {
    const {vi} = await import("vitest");const {sessionEvents} = await import("./transport");
    vi.useFakeTimers();const sources: {onerror?:()=>void;close:()=>void}[]=[];
    class Source {onerror?:()=>void;onopen?:()=>void;onmessage?:()=>void;close=vi.fn();addEventListener(){}constructor(){sources.push(this);}}
    vi.stubGlobal("EventSource",Source);
    const checkStream=vi.fn().mockResolvedValue(undefined),wait=vi.fn().mockResolvedValue(undefined);
    try {
      const stream=sessionEvents("/presence",{tabID:"0123456789abcdef0123456789abcdef",loadID:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",csrfToken:"token",wait,checkStream,state:"ready",refused:()=>{},track:()=>()=>{}},true);
      await Promise.resolve();sources[0].onerror?.();await Promise.resolve();await Promise.resolve();expect(checkStream).toHaveBeenCalledTimes(1);
      await vi.advanceTimersByTimeAsync(250);expect(sources).toHaveLength(2);expect(wait).toHaveBeenCalledTimes(2);
      sources[1].onerror?.();await Promise.resolve();await Promise.resolve();stream.close();await vi.advanceTimersByTimeAsync(1000);expect(sources).toHaveLength(2);
    } finally {vi.useRealTimers();vi.unstubAllGlobals();}
  });
});

it("keeps independent transport bases for fetch, multipart and events while the document stays public", async () => {
  const {vi} = await import("vitest");
  const {createBrowserTransport} = await import("./transport");
  const paths: string[] = [];
  const fetcher = vi.fn(async (path: string) => {paths.push(path);return new Response('{"ok":true}');});
  const session = {tabID:"0123456789abcdef0123456789abcdef",loadID:"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",csrfToken:"token",state:"ready",wait:async()=>()=>{},refused:()=>{},checkStream:async()=>{},track:()=>()=>{}};
  class XHR {
    upload = {};status = 200;responseText = '{"ok":true}';onload?:()=>void;
    open(_method: string, path: string) {paths.push(path);}
    setRequestHeader() {} send() {this.onload?.();}
  }
  class Source {
    onopen = null;onerror = null;onmessage = null;
    constructor(path: string) {paths.push(path);}
    close() {} addEventListener() {}
  }
  vi.stubGlobal("fetch", fetcher);vi.stubGlobal("XMLHttpRequest", XHR);vi.stubGlobal("EventSource", Source);
  vi.stubGlobal("document", {baseURI:"http://localhost/public/"});
  try {
    const a = `/public/c/${"a".repeat(43)}/`, b = `/other/c/${"b".repeat(43)}/`;
    const first = createBrowserTransport(session, a), second = createBrowserTransport(session, b);
    await first.fetchJSON("/api/v1/snapshot");await second.fetchJSON("/trusted-clients");
    const body = new FormData();body.append("file",new Blob(["data"]),"a.txt");
    await first.fetchJSON("/api/v1/attachments", {method:"POST",body});
    const one = first.events("/api/v1/events?after=9"), two = second.events("/api/v1/events?after=8");
    await Promise.resolve();await Promise.resolve();
    expect(paths).toEqual([`${a}api/v1/snapshot?tab=${session.tabID}&load=${session.loadID}`,`${b}trusted-clients`,`${a}api/v1/attachments?tab=${session.tabID}&load=${session.loadID}`,`${a}api/v1/events?after=9&tab=${session.tabID}&load=${session.loadID}`,`${b}api/v1/events?after=8&tab=${session.tabID}&load=${session.loadID}`]);
    expect(document.baseURI).toBe("http://localhost/public/");one.close();two.close();
  } finally {vi.unstubAllGlobals();}
});
