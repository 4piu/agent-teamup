import {expect, test, type Locator, type Page} from "./csp-test";
import {dirname, join, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {writeFileSync} from "node:fs";
import {openPaired} from "./auth-helpers";
import {mock, p6Fixture, p6Worker} from "./p6-fixture";
import {memberCard, openMemberCard, personRow, closeMemberCard} from "./member-card-helpers";
import {WorkerviewRoom, scroller} from "./workerview-fixture";
import {formatTime, fullTime} from "../frontend/src/time-format";

// AT-323 frozen CARDPOLISH: B-1..B-6. Geometry/style use controlled wire data;
// B-2 uses the shared real-room/real-host harness and the model-free Claude app.
const workerID = "mem_worker1", workerName = "Worker " + "abcdefghij".repeat(5) + "xyz"; // 60 characters
const humanName = "A person whose full name is deliberately long enough to wrap across several lines";
const phone = (page: Page) => page.viewportSize()!.width < 640;
const fact = (card: Locator, label: string) => card.locator(".fact").filter({has: card.page().locator("dt", {hasText: new RegExp(`^${label}$`)})});
const limit = (used = 42) => ({bucket_id: "claude", bucket_label: null, slot: "five_hour", kind: "five_hour", window_minutes: 300, used_percent: used, resets_at: new Date(Date.now() + 3600000).toISOString(), observed_at: new Date().toISOString(), source: "test", historical: false});
async function load(page: Page, sub = "idle", usage = false) {
  const fixture = await p6Fixture(page);
  await fixture.member({display_name: workerName, control_mode: "managed", profile: "worker", description: "CARDPOLISH current description", worker: {...p6Worker("running", sub), limits: usage ? [limit()] : []}});
  const snapshot = await (await page.request.get(`${mock}/test/snapshot`)).json();
  for (const list of [snapshot.members, snapshot.live.members]) {
    Object.assign(list.find((m: any) => m.id === "human_peer"), {display_name: humanName});
    // Isolate the usage input from seed-demo's unrelated historical windows.
    for (const m of list) if (m.runtime) m.runtime = {...m.runtime, limits: []};
  }
  await page.request.post(`${mock}/test/snapshot`, {data: snapshot});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  if (phone(page)) await page.getByRole("button", {name: "Members", exact: true}).click();
  return fixture;
}
const gauge = (page: Page, n = 42) => page.getByRole("button", {name: `Usage: ${n}% highest`, exact: true});
const usage = (page: Page) => page.getByRole("heading", {name: "Usage", level: 3, exact: true}).locator("xpath=ancestor::*[contains(@class,'ui-popover')][1]");

for (const sub of ["idle", "busy"]) test(`CARDPOLISH B-1 ${sub}: header alignment, ellipsis, value geometry and keyboard`, async ({page}) => {
  await load(page, sub);
  const row = personRow(page, workerName), card = await openMemberCard(page, row);
  const name = card.locator(".member-card-name"), identity = card.locator(".member-card-identity");
  const avatar = card.locator(".member-avatar").first(), badge = card.locator(".ui-badge").first();
  await expect(name).toHaveAttribute("title", workerName);
  const geometry = await name.evaluate(el => {const s = getComputedStyle(el); return {overflow: el.scrollWidth > el.clientWidth, lines: el.getBoundingClientRect().height / parseFloat(s.lineHeight), ellipsis: s.textOverflow, nowrap: s.whiteSpace};});
  expect(geometry.overflow).toBe(true); expect(geometry.ellipsis).toBe("ellipsis"); expect(geometry.nowrap).toBe("nowrap");
  const a = (await avatar.boundingBox())!, i = (await identity.boundingBox())!, b = (await badge.boundingBox())!, n = (await name.boundingBox())!;
  expect(a.width).toBeCloseTo(40, 0); expect(a.height).toBeCloseTo(40, 0);
  if (i.height <= a.height) expect(Math.abs(i.y + i.height / 2 - a.y - a.height / 2)).toBeLessThanOrEqual(1);
  else expect(Math.abs(i.y - a.y)).toBeLessThanOrEqual(1);
  expect(Math.abs(b.x - n.x)).toBeLessThanOrEqual(1);
  expect(await identity.locator(".ui-badge").count()).toBeGreaterThan(0);
  const header = (await card.locator(".member-card-head").boundingBox())!;
  expect((await card.getByText("CARDPOLISH current description", {exact: true}).boundingBox())!.y).toBeGreaterThanOrEqual(header.y + header.height - 1);
  await expect(card.locator('[data-icon="edit"], .member-fact-edit')).toHaveCount(0);
  for (const [label, tooltip] of [["Model", "Change model"], ["Auto-compact", "Change auto-compact limit"]]) {
    const value = fact(card, label).getByRole("button", {name: new RegExp(`^${label}: `)});
    await expect(value).toHaveAttribute("aria-haspopup", "dialog");
    await expect(value).toHaveAttribute("data-tooltip", tooltip);
    const v = (await value.boundingBox())!, term = (await fact(card, label).locator("dt").boundingBox())!;
    expect(v.y).toBeLessThan(term.y + term.height); expect(v.y + v.height).toBeGreaterThan(term.y);
    expect(v.height).toBeGreaterThanOrEqual(phone(page) ? 44 : 28);
    if (phone(page)) expect(v.width).toBeGreaterThanOrEqual(44);
  }
  if (!phone(page)) {
    await closeMemberCard(page); await row.locator(".member-avatar-button").focus(); await page.keyboard.press("ArrowDown");
    await expect(memberCard(page).getByRole("button", {name: /^Model: /})).toBeFocused();
  }
});
test("CARDPOLISH B-1 person: full long name wraps", async ({page}) => {
  await load(page); const card = await openMemberCard(page, personRow(page, humanName)), name = card.locator(".member-card-name");
  await expect(name).toHaveText(humanName);
  const metrics = await name.evaluate(el => {const range = document.createRange(); range.selectNodeContents(el); return {lines: [...range.getClientRects()].map(r => r.y), clipped: el.scrollWidth > el.clientWidth, ellipsis: getComputedStyle(el).textOverflow};});
  expect(new Set(metrics.lines).size).toBeGreaterThan(1); expect(metrics.clipped).toBe(false); expect(metrics.ellipsis).not.toBe("ellipsis");
});

test.describe("CARDPOLISH B-2 real room", () => {
  let room: WorkerviewRoom;
  test.setTimeout(120000);
  test.beforeEach(async ({}, info) => {
    const plugin = resolve(dirname(fileURLToPath(import.meta.url)), "..");
    room = new WorkerviewRoom(`cp-${info.project.name}-${info.testId.replace(/\W/g, "").slice(-10)}`, plugin);
    await room.setup(plugin);
  });
  test.afterEach(async ({}, info) => {
    if (room) {writeFileSync(join(room.evidence, "cardpolish.json"), JSON.stringify({title: info.title, status: info.status, errors: info.errors}, null, 2)); await room.cleanup();}
  });
  for (const modality of ["pointer", "keyboard"] as const) test(`CARDPOLISH B-6 real panel header, rounds and status (${modality})`, async ({page}) => {
    const check = expect.configure({soft: true, timeout: 250});
    const w = await room.create("CARDPOLISH layout worker"), today = new Date(Date.now() - 7200000).toISOString(), earlier = new Date(Date.now() - 172800000).toISOString();
    const reply = (id: string, text: string) => ({type: "assistant", uuid: id, timestamp: today, message: {role: "assistant", content: [{type: "text", text}]}});
    const records: unknown[] = [reply("opening", "Opening output before a request")];
    for (let n = 1; n <= 3; n++) {
      records.push({type: "user", uuid: `cp-p${n}`, timestamp: n === 1 ? earlier : today, message: {role: "user", content: `Request ${n} as written\nsecond line **literal**`}});
      if (n === 2) records.push({type: "user", uuid: "cp-compacted", isCompactSummary: true, message: {role: "user", content: "native compact summary"}});
      records.push(reply(`cp-r${n}`, `Round ${n} output\n\n` + Array.from({length: 12}, (_, i) => `Output paragraph ${n}.${i}`).join("\n\n")));
    }
    writeFileSync(w.history, records.map(record => JSON.stringify(record)).join("\n") + "\n");
    await room.load(page);
    const trigger = personRow(page, w.name).getByRole("button", {name: `Actions for ${w.name}`, exact: true});
    if (modality === "pointer") {await personRow(page, w.name).hover(); await trigger.click(); await page.getByRole("menuitem", {name: "Open conversation", exact: true}).click();}
    else {
      await trigger.focus(); await page.keyboard.press("Shift+F10");
      await expect(page.getByRole("menuitem", {name: "Open conversation", exact: true})).toBeFocused(); await page.keyboard.press("Enter");
    }
    const view = page.getByRole("dialog", {name: w.name, exact: true}), selected = view.getByRole("tab", {name: "Conversation", exact: true});
    await expect(selected).toBeFocused(); await expect(view.getByText("Round 3 output", {exact: true})).toBeVisible();
    const list = await scroller(view); await list.evaluate(el => {el.scrollTop = 0;});
    await expect(view.getByText("Opening output before a request", {exact: true})).toBeVisible();
    const header = await selected.evaluate(el => {
      const title = document.getElementById(el.closest('dialog,[role="dialog"]')!.getAttribute("aria-labelledby")!)!;
      let header: HTMLElement | null = el.parentElement;
      while (header && !header.contains(title)) header = header.parentElement;
      if (!header) throw new Error("No shared title/tab header");
      const tab = el.getBoundingClientRect(), name = title.getBoundingClientRect(), bounds = header.getBoundingClientRect(), style = getComputedStyle(el), rawToken = getComputedStyle(header).getPropertyValue("--space-2"), token = parseFloat(rawToken) * (rawToken.trim().endsWith("rem") ? parseFloat(getComputedStyle(document.documentElement).fontSize) : rawToken.trim().endsWith("em") ? parseFloat(getComputedStyle(header).fontSize) : 1);
      const between = [...header.querySelectorAll("*")].filter(node => {const b = node.getBoundingClientRect(), s = getComputedStyle(node); return b.top >= name.bottom && b.bottom <= tab.top && (parseFloat(s.borderTopWidth) > 0 || parseFloat(s.borderBottomWidth) > 0);}).length;
      const ring = style.outlineStyle !== "none" && parseFloat(style.outlineWidth) > 0 || style.boxShadow !== "none";
      const after = getComputedStyle(el, "::after");
      return {gap: tab.top - name.bottom, token, between, tabBottom: tab.bottom, headerBottom: bounds.bottom, underline: after.content !== "none" ? parseFloat(after.height) : parseFloat(style.borderBottomWidth), ring};
    });
    check(header.gap).toBeGreaterThanOrEqual(-1); check(header.gap).toBeLessThanOrEqual(header.token + 1);
    check(header.between).toBe(0); check(Math.abs(header.tabBottom - header.headerBottom)).toBeLessThanOrEqual(1 + 1 / 64); // one layout unit: sub-pixel placement of the tab strip reads 1.000003 px
    check(header.underline).toBe(2); check(header.ring).toBe(modality === "keyboard");
    const zone = await page.evaluate(() => ({locale: navigator.language, timeZone: Intl.DateTimeFormat().resolvedOptions().timeZone}));
    const turns = list.locator(".worker-conversation-turn"); await expect(turns).toHaveCount(4);
    await check(turns.first().locator("time")).toHaveCount(0);
    for (let n = 1; n <= 3; n++) {
      const turn = turns.nth(n), request = turn.locator(".worker-conversation-request"), time = turn.locator("time");
      await request.scrollIntoViewIfNeeded();
      await check(time).toHaveCount(1); await check(time).toHaveAttribute("datetime", n === 1 ? earlier : today);
      await check(time).toHaveText(formatTime(n === 1 ? earlier : today, zone)); await check(time).toHaveAttribute("title", fullTime(n === 1 ? earlier : today, zone));
      await check(request).toHaveText(`Request ${n} as written\nsecond line **literal**`); await check(request.getByText(/Asked/)).toHaveCount(0); await check(request.locator("time")).toHaveCount(0);
      const styles = await request.evaluate(el => {const s = getComputedStyle(el), probe = document.createElement("div"); probe.style.background = "var(--muted)"; el.append(probe); const muted = getComputedStyle(probe).backgroundColor; probe.remove(); return {background: s.backgroundColor, muted, radius: parseFloat(s.borderRadius)};});
      check(styles.background).toBe(styles.muted); check(styles.radius).toBeGreaterThan(0);
      if (await time.count()) {
        const centred = await time.evaluate(el => {const line = el.closest(".worker-conversation-divider") ?? el.parentElement!, a = el.getBoundingClientRect(), b = line.getBoundingClientRect(), s = getComputedStyle(line); return {offset: Math.abs(a.x+a.width/2-b.x-b.width/2), border: parseFloat(s.borderTopWidth)||parseFloat(getComputedStyle(line,"::before").borderTopWidth)||parseFloat(getComputedStyle(line,"::before").height)};});
        check(centred.offset).toBeLessThanOrEqual(1); check(centred.border).toBe(1);
      }
    }
    await check(list.getByText(w.name, {exact: true})).toHaveCount(0); await list.getByText("The conversation was compacted.", {exact: true}).scrollIntoViewIfNeeded(); await check(list.getByText("The conversation was compacted.", {exact: true})).toBeVisible();
    await list.evaluate(el => {el.scrollTop = el.scrollHeight;});
    const status = view.locator(".worker-conversation-status"); await expect(status).toHaveText(`${w.name} is idle`);
    const statusStyle = await status.evaluate(el => {const s=getComputedStyle(el), probe=document.createElement("div"); probe.style.background="var(--muted)"; el.append(probe); const muted=getComputedStyle(probe).backgroundColor; probe.remove(); return {background:s.backgroundColor, muted, border:parseFloat(s.borderTopWidth), dots:[...el.querySelectorAll('[aria-hidden="true"]')].filter(node=>{const b=node.getBoundingClientRect();return Math.abs(b.width-8)<0.5&&Math.abs(b.height-8)<0.5;}).length};});
    check(statusStyle.background).toBe(statusStyle.muted); check(statusStyle.background).not.toBe(await list.evaluate(el=>getComputedStyle(el).backgroundColor)); check(statusStyle.border).toBe(1); check(statusStyle.dots).toBe(1);
    await page.keyboard.press("Escape"); await expect(trigger).toBeFocused();
  });

  test("owner-run agent Edit details has no Role row and restores trigger focus", async ({page}) => {
    // Alice's addd44e ruling: B-2 edits an owner-run agent, not the room's sole human.
    const enrolled = await room.coreCall<any>("POST", "/v1/sessions/agent:join", {
      adapter_id: "cardpolish-scripted", adapter_version: "1", subject_namespace: "cardpolish", subject_value: "details-target",
      display_name: "CARDPOLISH owner-run agent", idempotency_key: "cardpolish-details-target", connector_protocol: 1});
    expect(enrolled.status, JSON.stringify(enrolled.body)).toBe(200); expect(enrolled.body.outcome).toBe("enrolled");
    await room.load(page);
    const row = personRow(page, "CARDPOLISH owner-run agent"), trigger = row.getByRole("button", {name: "Actions for CARDPOLISH owner-run agent", exact: true});
    if (phone(page)) await trigger.tap(); else await row.click({button: "right"});
    const item = page.getByRole("menuitem", {name: "Edit details", exact: true}); await expect(item).toBeVisible(); await item.click();
    const edit = page.getByRole("dialog", {name: "Edit CARDPOLISH owner-run agent", exact: true});
    await expect(edit).toBeVisible(); await expect(edit.getByText(/^Role:/)).toHaveCount(0);
    await expect(edit.getByRole("button", {name: /^(Make a coordinator|Remove coordinator role)$/})).toHaveCount(0);
    await page.keyboard.press("Escape"); await expect(trigger).toBeFocused();
  });
  test("value dialogs, standalone role confirmation, real profile PUT and device menu", async ({page}) => {
    const w = await room.create("CARDPOLISH real worker"); await room.load(page);
    const row = personRow(page, w.name), trigger = row.getByRole("button", {name: `Actions for ${w.name}`, exact: true});
    for (const state of ["idle", "busy"]) {
      if (state === "busy") {await room.say(w); await room.waitState(w.member, "running", "busy");}
      for (const [prefix, title] of [[/^Model: /, `Change ${w.name}'s model`], [/^Auto-compact: /, `Change ${w.name}'s auto-compact limit`]] as const) {
        const card = await openMemberCard(page, row); await card.getByRole("button", {name: prefix}).click();
        await expect(page.getByRole("dialog", {name: title, exact: true})).toBeVisible(); await page.keyboard.press("Escape");
      }
    }
    room.release(w, "edit"); room.release(w, "finish"); await room.waitState(w.member, "running", "idle");
    const openMenu = async () => {
      if (phone(page)) {
        const box = (await row.boundingBox())!, client = await page.context().newCDPSession(page), at = {x: box.x + box.width / 2, y: box.y + box.height / 2};
        await client.send("Input.dispatchTouchEvent", {type: "touchStart", touchPoints: [at]}); await page.waitForTimeout(650);
        await client.send("Input.dispatchTouchEvent", {type: "touchEnd", touchPoints: []}); await client.detach();
      } else await row.click({button: "right"});
      await expect(page.getByRole("menu")).toBeVisible();
      for (const move of ["Move up", "Move down"]) {
        const item = page.getByRole("menuitem", {name: move, exact: true});
        await expect(item).toHaveCount(1);
        await expect(item).toBeDisabled();
      }
    };
    await openMenu(); await page.getByRole("menuitem", {name: "Make a coordinator", exact: true}).click();
    const confirm = page.getByRole("dialog", {name: `Make ${w.name} a coordinator?`, exact: true});
    await expect(confirm).toBeVisible(); await expect(page.locator("dialog.ui-dialog[open]")).toHaveCount(1);
    await expect(page.getByRole("dialog", {name: `Edit ${w.name}`, exact: true})).toHaveCount(0);
    await confirm.getByRole("button", {name: "Cancel", exact: true}).click(); await expect(trigger).toBeFocused();
    await openMenu(); await page.getByRole("menuitem", {name: "Make a coordinator", exact: true}).click();
    const sent = page.waitForRequest(r => r.method() === "PUT" && new URL(r.url()).pathname.endsWith(`/members/${w.member}/profile`));
    await confirm.getByRole("button", {name: "Make coordinator", exact: true}).click(); expect((await sent).postDataJSON()).toMatchObject({profile: "coordinator"});
    await expect(confirm).toHaveCount(0); expect((await room.member(w.member)).profile).toBe("coordinator");
    await openMenu(); await page.getByRole("menuitem", {name: "Remove coordinator role", exact: true}).click();
    const remove = page.getByRole("dialog", {name: `Remove ${w.name}'s coordinator role?`, exact: true});
    await expect(remove).toBeVisible(); await remove.getByRole("button", {name: "Cancel", exact: true}).click();
  });
});

test("CARDPOLISH B-3 one foot and Conversation / Actions tabs, empty and failed actions", async ({page}) => {
  const fixture = await load(page); const panel = page.getByRole("dialog", {name: workerName, exact: true});
  const card = await openMemberCard(page, personRow(page, workerName));
  await expect(card.locator(".member-card-footer").getByRole("button")).toHaveText(["Conversation"]);
  await card.getByRole("button", {name: "Conversation", exact: true}).click();
  await expect(panel.getByRole("tab")).toHaveText(["Conversation", "Actions"]);
  await expect(panel.getByRole("tab", {name: "Conversation", exact: true})).toHaveAttribute("aria-selected", "true");
  await panel.getByRole("tab", {name: "Actions", exact: true}).click(); await expect(panel.getByText("No actions yet.", {exact: true})).toBeVisible();
  await page.keyboard.press("Escape"); fixture.hosts = [];
  await page.request.post(`${mock}/test/p6-event`, {data: {event_type: "host.updated", resource_type: "host", resource_id: "svc_00000000000000000000000001"}});
  await expect(personRow(page, workerName)).toContainText("Agent manager offline");
  const offline = await openMemberCard(page, personRow(page, workerName));
  await expect(offline.locator(".member-card-footer").getByRole("button")).toHaveText(["Actions"]);
  await offline.getByRole("button", {name: "Actions", exact: true}).click();
  await expect(panel.getByRole("tab")).toHaveText(["Actions"]); await expect(panel.getByRole("tab")).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("Escape");
});

test("CARDPOLISH B-3 failed actions keep Try again", async ({page}) => {
  await load(page);
  await page.route(url => url.pathname.endsWith(`/workers/${workerID}/commands`), route => route.fulfill({status: 502, json: {error: {code: "host_no_answer", message: "The host did not answer."}}}));
  const card = await openMemberCard(page, personRow(page, workerName)); await card.getByRole("button", {name: "Conversation", exact: true}).click();
  const panel = page.getByRole("dialog", {name: workerName, exact: true}); await panel.getByRole("tab", {name: "Actions", exact: true}).click();
  await expect(panel.getByText("Couldn't load the actions. Can't reach the room. Check your connection and try again.", {exact: true})).toBeVisible(); await expect(panel.getByRole("button", {name: "Try again", exact: true})).toBeVisible();
});

test("CARDPOLISH B-4 usage hover timer, pin, Escape, tap, bounds and live rows", async ({page}) => {
  const fixture = await load(page, "idle", true), button = gauge(page);
  await expect(button).toBeVisible(); await expect(page.locator("#roster-panel .usage-block")).toHaveCount(0);
  if (!phone(page)) {
    await button.hover(); await expect(usage(page)).toBeVisible();
    const pop = (await usage(page).boundingBox())!; await page.mouse.move(pop.x + pop.width / 2, pop.y + pop.height / 2);
    await page.waitForTimeout(250); await expect(usage(page)).toBeVisible();
    await page.evaluate(() => {const heading = [...document.querySelectorAll("h3")].find(el => el.textContent === "Usage")!; const root = heading.closest(".ui-popover")!;
      (window as any).__cpLeave = 0; root.addEventListener("pointerleave", () => {(window as any).__cpLeave = performance.now();}, {once: true});
      (window as any).__cpGone = new Promise<{start: number; end: number; total: number}>(resolve => {let start = 0; const obs = new MutationObserver(() => {
        if (!start && root.matches("[data-ending-style],[data-closed],[data-closing]")) start = performance.now();
        if (!root.isConnected) {obs.disconnect(); resolve({start: start - (window as any).__cpLeave, end: performance.now() - start, total: performance.now() - (window as any).__cpLeave});}
      }); obs.observe(document.body, {childList: true, attributes: true, subtree: true});});
    });
    await page.mouse.move(1, 1); await expect(usage(page)).toHaveCount(0);
    const elapsed = await page.evaluate(() => (window as any).__cpGone); expect(elapsed.start).toBeGreaterThanOrEqual(100); expect(elapsed.start).toBeLessThanOrEqual(300); // Alice ruling: the original 300 ms allowance plus Normal close (120 ms).
    expect(elapsed.total).toBeLessThanOrEqual(420);
  }
  if (phone(page)) await button.tap(); else await button.click(); await expect(usage(page)).toBeVisible(); await expect(page.getByRole("heading", {name: "Usage", level: 3, exact: true})).toBeFocused();
  if (!phone(page)) {await page.mouse.move(1, 1); await page.waitForTimeout(350); await expect(usage(page)).toBeVisible();}
  const box = (await usage(page).boundingBox())!; expect(box.x).toBeGreaterThanOrEqual(0); expect(box.x + box.width).toBeLessThanOrEqual(page.viewportSize()!.width); expect(box.y + box.height).toBeLessThanOrEqual(page.viewportSize()!.height);
  const meter = usage(page).getByRole("meter", {name: "Claude 5-hour limit", exact: true}); await expect(meter).toHaveAttribute("aria-valuenow", "42");
  await meter.evaluate(el => {(window as any).__cpMeter = el;});
  await fixture.member({worker: {...p6Worker("running", "idle"), limits: [limit(67)]}});
  await expect(gauge(page, 67)).toBeVisible(); await expect(meter).toHaveAttribute("aria-valuenow", "67"); expect(await meter.evaluate(el => el === (window as any).__cpMeter)).toBe(true);
  if (phone(page)) {await gauge(page, 67).tap(); await expect(usage(page)).toHaveCount(0); await gauge(page, 67).tap();}
  await page.keyboard.press("Escape"); await expect(usage(page)).toHaveCount(0); await expect(gauge(page, 67)).toBeFocused();
});

// Observe the first rendering opportunity after insertion, before Playwright's actionability wait settles motion.
async function watchOpening(page: Page, selector: string) {
  await page.evaluate(selector => {
    (window as any).__cpFirst = null; (window as any).__cpMotion = null;
    const live = (el: Element) => !el.closest("[data-ui-exit]") && !el.hasAttribute("data-closed") && !el.hasAttribute("data-ending-style") && el.getClientRects().length > 0 && getComputedStyle(el).visibility !== "hidden";
    const sample = () => {const root = [...document.querySelectorAll(selector)].find(live); if (!root) return;
      requestAnimationFrame(() => {if (!live(root)) return; const all = [root];
        const durations = all.flatMap(el => {const s = getComputedStyle(el); return [...s.animationDuration.split(","), ...s.transitionDuration.split(",")].map(v => parseFloat(v) * (v.trim().endsWith("ms") ? 1 : 1000));});
        const s = getComputedStyle(root);
        (window as any).__cpFirst ??= {text: root.textContent};
        // Base UI suppresses transitions while placing the initial element.
        // Keep first-visible text independent; sample the actual opening once
        // that transient inline suppression is removed (Off stays zero).
        if (root instanceof HTMLElement && root.style.transition === "none") {requestAnimationFrame(sample); return;}
        (window as any).__cpMotion = {duration: Math.max(...durations), fast: s.getPropertyValue("--duration-fast"), normal: s.getPropertyValue("--duration-normal")}; observer.disconnect();});
    }; const observer = new MutationObserver(sample); observer.observe(document.body, {childList: true, attributes: true, attributeFilter: ["data-open", "data-closed", "data-starting-style", "data-ending-style", "style"], subtree: true}); sample();
  }, selector);
}
const ms = (v: string) => parseFloat(v) * (v.trim().endsWith("ms") ? 1 : 1000);
async function opening(page: Page, root: Locator, text: string, reduced: boolean, token: "fast" | "normal" = "fast") {
  await expect.poll(() => page.evaluate(() => (window as any).__cpFirst)).not.toBeNull();
  const first = await page.evaluate(() => (window as any).__cpFirst); expect(first.text).toContain(text);
  await expect.poll(() => page.evaluate(() => (window as any).__cpMotion)).not.toBeNull();
  const motion = await page.evaluate(() => (window as any).__cpMotion);
  if (reduced) expect(motion.duration).toBeLessThanOrEqual(1); else expect(motion.duration).toBeCloseTo(ms(motion[token]), 0);
  await expect(root).toBeVisible();
}
async function closesWithMotion(page: Page, root: Locator, reduced: boolean) {
  await page.keyboard.press("Escape");
  // System follows emulated reduced motion. Normal retains the live closing element; Off remains immediate.
  if (reduced && await root.count()) expect(await root.evaluate(el => el.getAnimations({subtree: true}).filter(a => a.playState === "running").length)).toBe(0);
  await expect(root).toHaveCount(0);
}
for (const reduced of [false, true]) test(`CARDPOLISH B-5 motion and first-frame text reduced=${reduced}`, async ({page}) => {
  await page.emulateMedia({reducedMotion: reduced ? "reduce" : "no-preference"}); await load(page, "idle", true);
  await watchOpening(page, ".member-card, .member-sheet"); const card = await openMemberCard(page, personRow(page, workerName));
  await opening(page, card, workerName, reduced, phone(page) ? "normal" : "fast"); await closesWithMotion(page, card, reduced);
  await watchOpening(page, '[role="menu"]'); await personRow(page, workerName).getByRole("button", {name: `Actions for ${workerName}`, exact: true}).click();
  await opening(page, page.getByRole("menu"), "Edit details", reduced); await closesWithMotion(page, page.getByRole("menu"), reduced);
  await watchOpening(page, '.ui-popover:has(h3)'); await gauge(page).click(); await opening(page, usage(page), "Claude", reduced); await closesWithMotion(page, usage(page), reduced);
  await page.route(url => url.pathname.endsWith(`/workers/${workerID}/conversation`), route => route.fulfill({json: {conversation: "cp", older: null, newer: "cp:end", replaced: false, items: [
    {id: "p1", kind: "prompt", at: null, text: "Current request", text_bytes: 15},
    ...[1, 2].map(n => ({id: `t${n}`, kind: "tool", at: null, tool: {name: "Bash", summary: `step ${n}`, status: "done", input: "in", output: "out", input_bytes: 2, output_bytes: 3}})),
    {id: "r1", kind: "reply", at: null, text: "Current reply", text_bytes: 13}]}}));
  await openMemberCard(page, personRow(page, workerName)); await watchOpening(page, '.worker-conversation-panel');
  await memberCard(page).getByRole("button", {name: "Conversation", exact: true}).click();
  const panel = page.getByRole("dialog", {name: workerName, exact: true}); await opening(page, panel, workerName, reduced, "normal");
  await expect(panel.getByText("Current reply", {exact: true})).toBeVisible();
  const group = panel.getByRole("button", {name: "Used 2 tools", exact: true});
  await group.scrollIntoViewIfNeeded(); const before = (await group.boundingBox())!.y;
  await group.evaluate(el => {
    const root = el.parentElement!; (window as any).__cpGroupStyles = [];
    const sample = () => {for (const node of root.querySelectorAll("*")) {const s = getComputedStyle(node); (window as any).__cpGroupStyles.push({property: s.transitionProperty, duration: s.transitionDuration, fast: s.getPropertyValue("--duration-fast")});}};
    root.addEventListener("click", () => requestAnimationFrame(sample), {once: true});
  });
  await group.click(); await expect(group).toHaveAttribute("aria-expanded", "true");
  await expect(panel.getByRole("button", {name: "Details", exact: true})).toHaveCount(2);
  const styles = await page.evaluate(() => (window as any).__cpGroupStyles as Array<{property: string; duration: string; fast: string}>);
  if (reduced) for (const style of styles) for (const d of style.duration.split(",")) expect(ms(d)).toBeLessThanOrEqual(1);
  else {expect(styles.some(s => /height|all/.test(s.property) && s.duration.split(",").some(d => Math.abs(ms(d) - ms(s.fast)) < 0.5 && ms(d) > 1))).toBe(true); expect(styles.some(s => /opacity|all/.test(s.property) && s.duration.split(",").some(d => Math.abs(ms(d) - ms(s.fast)) < 0.5 && ms(d) > 1))).toBe(true);}
  await page.waitForTimeout(300); expect(Math.abs((await group.boundingBox())!.y - before)).toBeLessThanOrEqual(1);
  await group.click(); await expect(group).toHaveAttribute("aria-expanded", "false");
  await closesWithMotion(page, panel, reduced);
});
