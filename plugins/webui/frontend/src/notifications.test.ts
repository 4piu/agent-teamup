import {afterEach, describe, expect, it} from "vitest";
import {bellView, notificationHint, NotificationBell, scopedTag, type NotificationApi, type PermissionEnv} from "./notifications";

it("scopes notification tags by application, project, prefix, and person", () => {
  expect(scopedTag("p1", "/same/", "h1", "message")).not.toBe(scopedTag("p2", "/same/", "h1", "message"));
  expect(scopedTag("p1", "/same/", "h1", "message")).not.toBe(scopedTag("p1", "/same/", "h2", "message"));
});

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

function deferred<T>() {
  let resolve!: (value: T) => void, reject!: (reason: unknown) => void;
  const promise = new Promise<T>((accept, decline) => { resolve = accept; reject = decline; });
  return {promise, resolve, reject};
}

describe("overlapping requests", () => {
  it("one request at a time: a second click cancels the open one and a late grant is ignored", async () => {
    const browser = fake("default");
    const open = deferred<NotificationPermission>();
    browser.api.next = () => open.promise;
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    expect(browser.api.requests).toBe(1);
    bell.toggle(); // cancels; never a second request
    expect(browser.api.requests).toBe(1);
    expect(bell.current().enabled).toBe(false);
    browser.api.permission = "granted";
    open.resolve("granted");
    await settle();
    expect(bell.current().enabled).toBe(false);
    expect(browser.preference.writes).toEqual([]);
    expect(browser.announced).toBe(0);
  });

  it("a late rejection after a cancel changes nothing", async () => {
    const browser = fake("default");
    const open = deferred<NotificationPermission>();
    browser.api.next = () => open.promise;
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    bell.toggle();
    open.reject(new Error("late"));
    await settle();
    expect(bell.current()).toMatchObject({enabled: false, requestFailed: false});
  });

  it("a request that completes in order still applies, and a later explicit off wins", async () => {
    const browser = fake("default");
    const open = deferred<NotificationPermission>();
    browser.api.next = () => open.promise;
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    browser.api.permission = "granted";
    open.resolve("granted");
    await settle();
    expect(bell.current().enabled).toBe(true);
    bell.toggle(); // deliberate off while granted
    expect(bell.current().enabled).toBe(false);
    expect(browser.preference.writes).toEqual([true, false]);
  });

  it("a refresh during an open request leaves the answer to the request", async () => {
    const browser = fake("default");
    const open = deferred<NotificationPermission>();
    browser.api.next = () => open.promise;
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    bell.refresh();
    browser.api.permission = "granted";
    open.resolve("granted");
    await settle();
    expect(bell.current().enabled).toBe(true);
  });
});

describe("reading the browser before a click means off", () => {
  it("a stored-on choice with the permission denied outside the page reconciles without rewriting it", () => {
    const browser = fake("granted", true);
    const bell = new NotificationBell(browser.env);
    expect(bell.current().enabled).toBe(true);
    browser.api.permission = "denied"; // outside, no refresh yet
    bell.toggle();
    expect(bell.current()).toMatchObject({enabled: false, support: "denied"});
    expect(browser.api.requests).toBe(0);
    expect(browser.preference.writes).toEqual([]);
    expect(browser.preference.on).toBe(true);
  });

  it("a stored-on choice with the permission reset to default asks again and keeps the choice on a refusal", async () => {
    const browser = fake("granted", true);
    const bell = new NotificationBell(browser.env);
    browser.api.permission = "default";
    browser.api.next = () => Promise.resolve<NotificationPermission>("default");
    bell.toggle();
    await settle();
    expect(browser.api.requests).toBe(1);
    expect(bell.current()).toMatchObject({enabled: false, requestFailed: false});
    expect(browser.preference.writes).toEqual([]);
  });

  it("a refusal or dismissed prompt never rewrites a stored-on choice", async () => {
    for (const answer of ["denied", "default"] as const) {
      const browser = fake("default", true);
      browser.api.next = () => { browser.api.permission = answer; return Promise.resolve<NotificationPermission>(answer); };
      const bell = new NotificationBell(browser.env);
      bell.toggle();
      await settle();
      expect(bell.current().enabled, answer).toBe(false);
      expect(browser.preference.writes, answer).toEqual([]);
      expect(browser.preference.on, answer).toBe(true);
    }
  });

  it("only a confirmed grant writes on, and only a deliberate off while granted writes off", async () => {
    const browser = fake("default");
    browser.api.next = () => { browser.api.permission = "granted"; return Promise.resolve<NotificationPermission>("granted"); };
    const bell = new NotificationBell(browser.env);
    bell.toggle();
    await settle();
    bell.toggle();
    expect(browser.preference.writes).toEqual([true, false]);
  });
});

describe("pressing the bell", () => {
  it.each([
    {secure: false, present: false, permission: "default", note: "Notifications can't work at this address. Open the page with https, or on this computer."},
    {secure: true, present: false, permission: "default", note: "Unavailable here: this browser cannot show notifications."},
    {secure: true, present: true, permission: "denied", note: "Blocked in browser site settings."},
  ] as const)("returns the status note for $note", ({secure, present, permission, note}) => {
    const browser = fake("granted");
    const bell = new NotificationBell(browser.env);
    browser.secure = secure;
    browser.present = present;
    browser.api.permission = permission;

    expect(bell.toggle()).toBe(note);
    expect(bellView(bell.current()).status).toBe(note);
    expect(browser.api.requests).toBe(0);
    expect(browser.preference.writes).toEqual([]);
  });

  it("toggles available notifications without a note", async () => {
    const browser = fake("granted");
    const bell = new NotificationBell(browser.env);
    expect(bell.toggle()).toBeUndefined();
    await settle();
    expect(bell.current().enabled).toBe(true);
    expect(bell.toggle()).toBeUndefined();
    expect(bell.current().enabled).toBe(false);
    expect(browser.preference.writes).toEqual([true, false]);
  });
});

describe("what the bell says", () => {
  const view = (patch: Partial<{enabled: boolean; support: "unsupported" | "insecure" | "denied" | "available"; requestFailed: boolean}>) =>
    bellView({enabled: false, support: "available", requestFailed: false, ...patch});

  it("blocked in the browser is its own explicit message, distinct from a failed request", () => {
    expect(view({support: "denied"})).toEqual({tooltip: "Notifications are blocked in browser site settings", status: "Blocked in browser site settings."});
    expect(view({requestFailed: true})).toEqual({tooltip: "Couldn't turn notifications on. Click to try again.", status: "Off. The last request failed; try again."});
    expect(view({support: "denied"}).status).not.toBe(view({requestFailed: true}).status);
  });

  it("gives the insecure bell a plain-language tooltip", () => {
    expect(view({support: "insecure"}).tooltip).toBe("Notifications can't work at this address");
  });

  it("every state has a distinct accessible status and the on and off texts are unchanged", () => {
    const statuses = [view({}), view({enabled: true}), view({support: "denied"}), view({support: "insecure"}), view({support: "unsupported"}), view({requestFailed: true})].map((item) => item.status);
    expect(new Set(statuses).size).toBe(statuses.length);
    expect(view({}).tooltip).toBe("Notifications off");
    expect(view({enabled: true}).tooltip).toBe("Notifications on");
  });
});

// AT-144 D2 #8: Settings says why notifications are off, in plain words.
it("says in plain words why notifications are off, and nothing when they are on", () => {
  expect(notificationHint({enabled: false, support: "denied", requestFailed: false})).toBe("Your browser blocked notifications for this page.");
  expect(notificationHint({enabled: false, support: "insecure", requestFailed: false})).toBe("Notifications can't work at this address. Open the page with https, or on this computer.");
  expect(notificationHint({enabled: false, support: "unsupported", requestFailed: false})).toBe("This browser cannot show notifications.");
  expect(notificationHint({enabled: false, support: "available", requestFailed: true})).toBe("Couldn't turn notifications on. Try again.");
  expect(notificationHint({enabled: false, support: "available", requestFailed: false})).toBeUndefined();
  expect(notificationHint({enabled: true, support: "available", requestFailed: false})).toBeUndefined();
});
