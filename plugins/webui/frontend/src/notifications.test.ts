import {afterEach, describe, expect, it} from "vitest";
import {NotificationBell, type NotificationApi, type PermissionEnv} from "./notifications";

// The bell's state is the app's own preference plus the browser's permission,
// which can change outside the page (owner's Safari report, AT-16).
interface Fake {
  env: PermissionEnv;
  api: {permission: NotificationPermission; requests: number; next: () => Promise<NotificationPermission> | NotificationPermission};
  preference: {on: boolean; writes: boolean[]};
  announced: number;
  secure: boolean;
  present: boolean;
}
function fake(permission: NotificationPermission, preference = false): Fake {
  const state: Fake = {
    api: {permission, requests: 0, next: () => state.api.permission},
    preference: {on: preference, writes: []}, announced: 0, secure: true, present: true,
    env: undefined as unknown as PermissionEnv
  };
  const api: NotificationApi = {
    get permission() { return state.api.permission; },
    requestPermission() { state.api.requests++; return state.api.next(); }
  };
  state.env = {
    api: () => state.present ? api : undefined,
    secure: () => state.secure,
    readPreference: () => state.preference.on,
    writePreference: (on) => { state.preference.on = on; state.preference.writes.push(on); },
    prepare: () => {}, announce: () => { state.announced++; }
  };
  return state;
}
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

describe("the bell follows the browser's permission", () => {
  it("recovers when permission is granted outside the page, on focus or return", () => {
    const browser = fake("denied");
    const bell = new NotificationBell(browser.env);
    expect(bell.current()).toMatchObject({enabled: false, support: "denied"});
    browser.api.permission = "granted";
    bell.refresh();
    expect(bell.current()).toMatchObject({enabled: false, support: "available"});
  });

  it("returns to on when the stored choice was on and permission comes back", () => {
    const browser = fake("granted", true);
    const bell = new NotificationBell(browser.env);
    expect(bell.current().enabled).toBe(true);
    browser.api.permission = "denied";
    bell.refresh();
    expect(bell.current()).toMatchObject({enabled: false, support: "denied"});
    expect(browser.preference.writes).toEqual([]);
    browser.api.permission = "granted";
    bell.refresh();
    expect(bell.current()).toMatchObject({enabled: true, support: "available"});
  });

  it("keeps a deliberate off off after the permission is granted", () => {
    const browser = fake("default", false);
    const bell = new NotificationBell(browser.env);
    browser.api.permission = "granted";
    bell.refresh();
    expect(bell.current()).toMatchObject({enabled: false, support: "available"});
  });

  it("a click while denied makes no request, even if the page last saw it available", () => {
    const browser = fake("default");
    const bell = new NotificationBell(browser.env);
    browser.api.permission = "denied";
    bell.toggle();
    expect(browser.api.requests).toBe(0);
    expect(bell.current()).toMatchObject({enabled: false, support: "denied"});
  });

  it("a click after an outside grant is not blocked by an older denial", async () => {
    const browser = fake("denied");
    const bell = new NotificationBell(browser.env);
    browser.api.permission = "granted";
    bell.toggle();
    await settle();
    expect(browser.api.requests).toBe(1);
    expect(bell.current()).toMatchObject({enabled: true, support: "available", requestFailed: false});
  });
});

describe("asking for permission", () => {
  it("a normal grant turns it on, remembers it and announces once", async () => {
    const browser = fake("default");
    browser.api.next = () => { browser.api.permission = "granted"; return Promise.resolve<NotificationPermission>("granted"); };
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    await settle();
    expect(bell.current()).toMatchObject({enabled: true, support: "available", requestFailed: false});
    expect(browser.preference.writes).toEqual([true]);
    expect(browser.announced).toBe(1);
  });

  it("a refusal shows denied and keeps it off", async () => {
    const browser = fake("default");
    browser.api.next = () => { browser.api.permission = "denied"; return Promise.resolve<NotificationPermission>("denied"); };
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    await settle();
    expect(bell.current()).toMatchObject({enabled: false, support: "denied", requestFailed: false});
    expect(browser.announced).toBe(0);
  });

  it("a request that throws is handled and can be tried again", async () => {
    const browser = fake("default");
    browser.api.next = () => { throw new Error("denied by policy"); };
    const bell = new NotificationBell(browser.env);
    expect(() => bell.toggle()).not.toThrow();
    await settle();
    expect(bell.current()).toMatchObject({enabled: false, support: "available", requestFailed: true});
    browser.api.next = () => { browser.api.permission = "granted"; return Promise.resolve<NotificationPermission>("granted"); };
    bell.toggle();
    await settle();
    expect(bell.current()).toMatchObject({enabled: true, requestFailed: false});
  });

  describe("a request that rejects", () => {
    // The node process, reached without node's type definitions (none installed).
    const nodeProcess = (globalThis as unknown as {process: {on(event: string, listener: (reason: unknown) => void): void; off(event: string, listener: (reason: unknown) => void): void}}).process;
    const unhandled: unknown[] = [];
    const record = (reason: unknown) => { unhandled.push(reason); };
    afterEach(() => { nodeProcess.off("unhandledRejection", record); unhandled.length = 0; });
    it("is handled with no unhandled rejection", async () => {
      nodeProcess.on("unhandledRejection", record);
      const browser = fake("default");
      browser.api.next = () => Promise.reject(new Error("prompt failed"));
      const bell = new NotificationBell(browser.env);
      bell.toggle();
      await settle(); await settle();
      expect(unhandled).toEqual([]);
      expect(bell.current()).toMatchObject({enabled: false, support: "available", requestFailed: true});
      expect(browser.preference.writes).toEqual([]);
    });
  });

  it("a granted answer the page can't confirm does not turn it on", async () => {
    const browser = fake("default");
    // The promise says granted while the page's own reading says denied.
    browser.api.next = () => { browser.api.permission = "denied"; return Promise.resolve<NotificationPermission>("granted"); };
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    await settle();
    expect(bell.current().enabled).toBe(false);
    expect(browser.preference.writes).not.toContain(true);
    expect(browser.announced).toBe(0);
  });

  it("a dismissed prompt stays off and is not a failure", async () => {
    const browser = fake("default");
    browser.api.next = () => Promise.resolve<NotificationPermission>("default");
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    await settle();
    expect(bell.current()).toMatchObject({enabled: false, support: "available", requestFailed: false});
  });

  it("turning it off needs no request and is remembered", () => {
    const browser = fake("granted", true);
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    expect(bell.current().enabled).toBe(false);
    expect(browser.api.requests).toBe(0);
    expect(browser.preference.writes).toEqual([false]);
  });
});

describe("support that is not the browser's permission", () => {
  it("is unsupported without the API and insecure off a secure origin", () => {
    const missing = fake("default");
    missing.present = false;
    expect(new NotificationBell(missing.env).current().support).toBe("unsupported");
    const insecure = fake("default");
    insecure.secure = false;
    const bell = new NotificationBell(insecure.env);
    expect(bell.current().support).toBe("insecure");
    bell.toggle();
    expect(insecure.api.requests).toBe(0);
  });

  it("tells every listener about a change", () => {
    const browser = fake("denied");
    const bell = new NotificationBell(browser.env);
    const seen: boolean[] = [];
    const stop = bell.subscribe((state) => seen.push(state.support === "available"));
    browser.api.permission = "granted";
    bell.refresh();
    stop();
    browser.api.permission = "denied";
    bell.refresh();
    expect(seen).toEqual([true]);
  });
});
