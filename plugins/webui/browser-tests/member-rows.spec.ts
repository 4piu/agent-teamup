import AxeBuilder from "./axe";
import {expect, test, type Locator, type Page} from "./csp-test";
import {expectPageConnected, openPaired} from "./auth-helpers";
import {boundsFindings} from "./bounds";
import {closeMemberCard, memberCard, openMemberCard} from "./member-card-helpers";
import {mock, workerCommand, workerFixture, fixtureWorker} from "./worker-fixture";

// This uses the shared browser room and its model-free host
// fixture. It never starts an agent app or calls a model.
const longName = "Long activity worker ".padEnd(60, "x");
const longActivity = "Reviewing the release readiness evidence and deliberately long activity text that must stay on one line".padEnd(120, "x");
const fixtureNow = "2026-11-28T17:00:00Z";
const names = {
  person: "Online person",
  idle: "Idle managed worker",
  busy: longName,
  pending: "Pending command worker",
  offline: "Offline agent",
  hostOffline: "Host-offline worker"
};
const pendingMemberID = "mem_00000000000000000000000001";

const phone = (page: Page) => page.viewportSize()!.width < 640;
const rows = (page: Page) => page.locator("#roster-panel .person[data-order-id]");
const row = (page: Page, name: string) => rows(page).filter({has: page.locator(".person-name", {hasText: name})});
const shownNames = (page: Page) => rows(page).locator(".person-name").allTextContents();

async function showMembers(page: Page) {
  if (!phone(page)) return;
  const toggle = page.getByRole("button", {name: "Members", exact: true});
  if (await toggle.getAttribute("aria-expanded") !== "true") await toggle.click();
  await expect.poll(() => page.locator("#roster-panel").evaluate(element => Math.round(element.getBoundingClientRect().right - innerWidth))).toBeLessThanOrEqual(0);
}

function managed(template: Record<string, any>, id: string, displayName: string, state: string, subState: string | null, activity: string | null, hostID?: string) {
  const worker = {...fixtureWorker(state, subState), ...(hostID ? {host_id: hostID} : {}), activity: activity ? {text: activity, since: fixtureNow} : null};
  return {...structuredClone(template), id, display_name: displayName, kind: "agent", membership: "active", presence: "online", control_mode: "managed", profile: "worker",
    mail_paused: false, activity: null, runtime: null, worker, revision: 1};
}

async function loadFixture(page: Page, options: {busyActivity?: boolean; fillers?: number} = {}) {
  const fixture = await workerFixture(page);
  const snapshot = await (await page.request.get(`${mock}/test/snapshot`)).json();
  const self = structuredClone(snapshot.members.find((member: any) => member.id === "human_self"));
  const personTemplate = snapshot.members.find((member: any) => member.id === "human_peer");
  const agentTemplate = snapshot.members.find((member: any) => member.id === "mem_codex");
  const managedTemplate = snapshot.members.find((member: any) => member.id === "mem_worker1");
  const now = fixtureNow;
  const roster = [
    {...structuredClone(personTemplate), id: "mem_MEMBER_ROWS_person", display_name: names.person, presence: "online", human_status: null, last_online_at: now, revision: 1},
    managed(managedTemplate, "mem_MEMBER_ROWS_idle", names.idle, "running", "idle", null),
    managed(managedTemplate, "mem_MEMBER_ROWS_busy", names.busy, "running", "busy", options.busyActivity === false ? null : longActivity),
    managed(managedTemplate, pendingMemberID, names.pending, "stopped", null, null),
    {...structuredClone(agentTemplate), id: "mem_MEMBER_ROWS_offline", display_name: names.offline, presence: "offline", last_online_at: now,
      control_mode: "byoc", worker: null, runtime: null, activity: {status: "idle", reason: null, observed_at: now, historical: true}, revision: 1},
    managed(managedTemplate, "mem_MEMBER_ROWS_host_offline", names.hostOffline, "running", "idle", null, "svc_MEMBER_ROWS_missing")
  ];
  for (let index = 0; index < (options.fillers ?? 0); index++) roster.push({...structuredClone(personTemplate), id: `mem_MEMBER_ROWS_filler_${index}`,
    display_name: `Additional scrolling member ${String(index + 1).padStart(2, "0")}`, presence: index % 2 ? "offline" : "online", last_online_at: now, revision: 1});
  snapshot.through_sequence++;
  snapshot.members = [self, ...roster];
  snapshot.live.members = structuredClone(snapshot.members);
  await page.request.post(`${mock}/test/snapshot`, {data: snapshot});

  const pending = {member_name: names.pending, command: {...workerCommand("change_model", {model: "model-a", effort: "high"}), member_id: pendingMemberID, created_at: now}};
  await page.route(url => url.pathname.endsWith("/api/v1/workers/open-commands"), route => route.fulfill({json: {items: [pending], has_more: false}}));
  await openPaired(page);
  await expectPageConnected(page);
  await showMembers(page);
  await expect(row(page, names.pending)).toContainText("Waiting for the agent manager");
  return {fixture, roster, busyWorker: roster.find(member => member.id === "mem_MEMBER_ROWS_busy")!.worker};
}

const textLines = (locator: Locator) => locator.evaluate(element => {
  const range = document.createRange();
  range.selectNodeContents(element);
  return new Set([...range.getClientRects()].filter(rect => rect.width > 0 && rect.height > 0).map(rect => Math.round(rect.y * 2) / 2)).size;
});

const staysOnOneLine = (locator: Locator) => locator.evaluate(element => element.scrollHeight <= element.clientHeight + 1);

const touchActionGeometry = (button: Locator) => button.evaluate(element => {
  const node = element as HTMLElement;
  const box = node.getBoundingClientRect();
  const pseudo = getComputedStyle(node, "::after");
  const pseudoWidth = pseudo.content === "none" ? 0 : parseFloat(pseudo.width) || 0;
  const pseudoHeight = pseudo.content === "none" ? 0 : parseFloat(pseudo.height) || 0;
  const width = Math.max(box.width, pseudoWidth), height = Math.max(box.height, pseudoHeight);
  const center = {x: box.left + box.width / 2, y: box.top + box.height / 2};
  const dx = width / 2 - .5, dy = height / 2 - .5;
  const points = [
    {x: center.x - dx, y: center.y - dy}, {x: center.x, y: center.y - dy}, {x: center.x + dx, y: center.y - dy},
    {x: center.x - dx, y: center.y}, {x: center.x + dx, y: center.y},
    {x: center.x - dx, y: center.y + dy}, {x: center.x, y: center.y + dy}, {x: center.x + dx, y: center.y + dy}
  ];
  const target = {left: center.x - width / 2, right: center.x + width / 2, top: center.y - height / 2, bottom: center.y + height / 2};
  const badge = node.closest(".person")?.querySelector<HTMLElement>(".person-badge")?.getBoundingClientRect();
  return {
    coarse: matchMedia("(pointer: coarse)").matches,
    width,
    height,
    perimeterHitsButton: points.every(point => document.elementFromPoint(point.x, point.y)?.closest("button") === node),
    overlapsBadge: badge ? target.left < badge.right - .5 && target.right > badge.left + .5 && target.top < badge.bottom - .5 && target.bottom > badge.top + .5 : false
  };
});

const lineGeometry = (item: Locator) => item.evaluate(element => {
  const line = element.querySelector<HTMLElement>(".person-line")!;
  const metric = (selector: string) => {
    const node = line.querySelector<HTMLElement>(selector)!;
    const box = node.getBoundingClientRect();
    return {right: box.right, clipped: node.scrollWidth > node.clientWidth + 1, overflow: getComputedStyle(node).textOverflow};
  };
  return {lineRight: line.getBoundingClientRect().right,
    badge: line.querySelector(".person-badge") ? metric(".person-badge") : null,
    seen: line.querySelector(".person-fact-time") ? metric(".person-fact-time") : null,
    fact: line.querySelector(".person-fact-text") ? metric(".person-fact-text") : null};
});

type Box = {x: number; y: number; width: number; height: number};
const rowBoxes = (item: Locator) => item.evaluate(element => {
  const selectors = [".member-avatar-button", ".person-body", ".person-head", ".person-name", ".person-dot", ".person-line", ".person-badge", ".person-fact-text", ".member-actions"];
  return Object.fromEntries(selectors.flatMap(selector => {
    const node = element.querySelector<HTMLElement>(selector);
    if (!node) return [];
    const {x, y, width, height} = node.getBoundingClientRect();
    return [[selector, {x, y, width, height}]];
  })) as Record<string, Box>;
});

function expectSameBoxes(before: Record<string, Box>, after: Record<string, Box>, label: string) {
  expect(Object.keys(after), `${label}: the same boxes exist`).toEqual(Object.keys(before));
  for (const [selector, first] of Object.entries(before)) for (const edge of ["x", "y", "width", "height"] as const) {
    expect(Math.abs(after[selector][edge] - first[edge]), `${label}: ${selector} ${edge}`).toBeLessThanOrEqual(.5);
  }
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

test("every member state is one 56px row with only the applicable second line", async ({page}, testInfo) => {
  const check = expect.configure({soft: true});
  const {roster} = await loadFixture(page);
  check(longName).toHaveLength(60);
  const widths = testInfo.project.name === "phone" ? [390] : [1440, 900];
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({colorScheme});
    for (const width of widths) {
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await showMembers(page);
      await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
      check(await rows(page).count(), `${colorScheme} ${width}: every fixture member`).toBe(roster.length);
      for (const member of roster) {
        const item = row(page, member.display_name), box = await item.boundingBox();
        check(box, `${colorScheme} ${width}: ${member.display_name} is visible`).not.toBeNull();
        check(box!.height, `${colorScheme} ${width}: ${member.display_name} height`).toBeGreaterThanOrEqual(55.5);
        check(box!.height, `${colorScheme} ${width}: ${member.display_name} height`).toBeLessThanOrEqual(56.5);
        const name = item.locator(".person-name"), line2 = item.locator(".person-line");
        check(await textLines(name.locator("bdi")), `${colorScheme} ${width}: ${member.display_name} name line`).toBe(1);
        check(await line2.count(), `${colorScheme} ${width}: ${member.display_name} line-2 presence`).toBe(member.kind === "agent" ? 1 : 0);
        if (member.kind === "agent") check(await staysOnOneLine(line2), `${colorScheme} ${width}: ${member.display_name} detail line`).toBe(true);
        check(await item.getByRole("button", {name: `Drag ${member.display_name} to reorder`, exact: true}).count(), `${colorScheme} ${width}: no drag handle`).toBe(0);
        if (!phone(page)) await name.hover();
        const edge = box!.x + box!.width + .5;
        for (const part of [item.locator(".person-badge").last(), item.getByRole("button", {name: `Actions for ${member.display_name}`, exact: true})]) {
          if (!await part.count()) continue;
          const partBox = await part.boundingBox();
          check(partBox, `${colorScheme} ${width}: ${member.display_name} control visible`).not.toBeNull();
          check(partBox!.x + partBox!.width, `${colorScheme} ${width}: ${member.display_name} control inside row`).toBeLessThanOrEqual(edge);
        }
        if (width === 390) {
          const action = item.getByRole("button", {name: `Actions for ${member.display_name}`, exact: true});
          const target = await touchActionGeometry(action);
          check(target.coarse, `${colorScheme} ${width}: coarse pointer media is active`).toBe(true);
          check(target.width, `${colorScheme} ${width}: ${member.display_name} action hit width`).toBeGreaterThanOrEqual(44);
          check(target.height, `${colorScheme} ${width}: ${member.display_name} action hit height`).toBeGreaterThanOrEqual(44);
          check(target.perimeterHitsButton, `${colorScheme} ${width}: ${member.display_name} complete 44px target activates the action`).toBe(true);
          check(target.overlapsBadge, `${colorScheme} ${width}: ${member.display_name} action target does not overlap its badge`).toBe(false);
        }
      }
      if (width === 390) {
        const title = await page.locator("#roster-heading").boundingBox();
        const avatar = await rows(page).first().locator(".member-avatar").boundingBox();
        check(title, `${colorScheme} ${width}: Members title is visible`).not.toBeNull();
        check(avatar, `${colorScheme} ${width}: first member avatar is visible`).not.toBeNull();
        check(Math.abs(avatar!.x - title!.x), `${colorScheme} ${width}: avatar left edge matches the Members title`).toBeLessThanOrEqual(1);
      }
      check(row(page, names.busy).locator(".person-line"), `${colorScheme} ${width}: long activity is on line 2`).toContainText(longActivity);
      check(row(page, names.pending).locator(".person-line"), `${colorScheme} ${width}: pending command is on line 2`).toContainText("Waiting for the agent manager");
      if (width === 900 || width === 390) {
        const offline = await lineGeometry(row(page, names.offline));
        check(offline.seen?.right, `${colorScheme} ${width}: Last seen stays inside line 2`).toBeLessThanOrEqual(offline.lineRight + .5);
        if (width === 900) {
          const panel = await page.locator("#roster-panel").boundingBox();
          check(panel!.width, `${colorScheme} ${width}: roster keeps the member-row-polish 288px floor`).toBeGreaterThanOrEqual(287.5);
        }
        check(offline.seen?.clipped, `${colorScheme} ${width}: Last seen stays whole`).toBe(false);

        const busy = await lineGeometry(row(page, names.busy));
        check(busy.badge?.clipped, `${colorScheme} ${width}: badge stays whole while row text can shrink`).toBe(false);
        check(busy.fact?.clipped, `${colorScheme} ${width}: row text shrinks before presence`).toBe(true);
        check(busy.fact?.overflow, `${colorScheme} ${width}: shortened row text is ellipsized`).toBe("ellipsis");
      }
      const findings = await boundsFindings(page, `member-rows ${colorScheme} ${width}`, "#roster-panel");
      await testInfo.attach(`layout-bounds-${colorScheme}-${width}.json`, {body: JSON.stringify(findings, null, 2), contentType: "application/json"});
      check(findings, `${colorScheme} ${width}: layout bounds`).toEqual([]);
      const axe = await new AxeBuilder({page}).include("#roster-panel").withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
      check(axe.violations, `${colorScheme} ${width}: accessibility`).toEqual([]);
    }
  }
});

test("dots, badge-first line 2, fixed Busy/Idle width and hover-stable boxes", async ({page}, testInfo) => {
  const {roster} = await loadFixture(page);
  const widths = testInfo.project.name === "phone" ? [390] : [1440];
  for (const colorScheme of ["light", "dark"] as const) {
    await page.emulateMedia({colorScheme});
    for (const width of widths) {
      await page.setViewportSize({width, height: width === 390 ? 844 : 900});
      await showMembers(page);
      const person = row(page, names.person), offline = row(page, names.offline), busy = row(page, names.busy), idle = row(page, names.idle);
      const onlineName = person.getByRole("img", {name: "Online", exact: true});
      const offlineName = offline.getByRole("img", {name: "Offline", exact: true});
      await expect(onlineName).toHaveAttribute("data-presence", "online");
      await expect(offlineName).toHaveAttribute("data-presence", "offline");
      const onlineDot = person.locator(".member-avatar-button .presence-dot");
      const offlineDot = offline.locator(".member-avatar-button .presence-dot");
      for (const dot of [onlineDot, offlineDot]) {
        await expect(dot).toHaveCSS("width", "10px");
        await expect(dot).toHaveCSS("height", "10px");
      }
      expect(await onlineDot.evaluate(node => ({background: getComputedStyle(node).backgroundColor, border: getComputedStyle(node).borderWidth}))).toEqual(expect.objectContaining({border: "0px"}));
      expect(await onlineDot.evaluate(node => getComputedStyle(node).backgroundColor)).not.toBe("rgba(0, 0, 0, 0)");
      const offlineStyle = await offlineDot.evaluate(node => ({background: getComputedStyle(node).backgroundColor, panel: getComputedStyle(node.closest("#roster-panel")!).backgroundColor, border: getComputedStyle(node).borderWidth}));
      expect(offlineStyle.border).toBe("2px");
      expect(offlineStyle.background).toBe(offlineStyle.panel);

      await expect(person.locator(".person-line")).toHaveCount(0);
      await expect(busy.locator(".person-line")).toHaveText(`Busy · ${longActivity}`);
      await expect(busy.locator(".person-line")).not.toContainText(/Online|Offline/);
      await expect(offline.locator(".person-line")).toHaveText(/^Last seen /);
      await expect(offline.locator(".person-line")).not.toContainText("Offline");
      const busyBadge = busy.locator(".person-badge");
      const busyDot = busyBadge.locator(".ui-badge-dot");
      await expect(busyDot).toHaveCount(1);
      await expect(busyDot).toHaveAttribute("aria-hidden", "true");
      await expect(busyDot).toHaveCSS("width", "6px");
      await expect(busyDot).toHaveCSS("height", "6px");
      await expect(busyBadge.locator(".ui-badge-spinner")).toHaveCount(0);
      await expect(idle.locator(".person-badge").locator(".ui-badge-dot, .ui-badge-spinner")).toHaveCount(0);
      const badgeWidths = await Promise.all([busy, idle].map(async item => (await item.locator(".person-badge").boundingBox())!.width));
      expect(Math.abs(badgeWidths[0] - badgeWidths[1]), `${colorScheme} ${width}: Busy and Idle widths ${badgeWidths.join("/")}`).toBeLessThanOrEqual(.5);

      if (testInfo.project.name === "desktop") {
        await page.mouse.move(0, 0);
        const before = await rowBoxes(busy);
        await busy.locator(".person-name").hover();
        const hovered = await rowBoxes(busy);
        await page.mouse.move(0, 0);
        const after = await rowBoxes(busy);
        expectSameBoxes(before, hovered, `${colorScheme} ${width}: hover`);
        expectSameBoxes(before, after, `${colorScheme} ${width}: no hover`);
      }

      const card = await (async () => {
        const target = roster.find(member => member.display_name === names.busy)!;
        expect(target.worker.sub_state).toBe("busy");
        return openMemberCard(page, busy);
      })();
      const cardBadge = card.locator(".member-card-chips .ui-badge").filter({hasText: /^Busy$/}).first();
      await expect(cardBadge).toHaveText("Busy");
      await expect(cardBadge).toHaveAttribute("data-fixed", "true");
      await expect(cardBadge.locator(".ui-badge-dot")).toHaveCount(1);
      await expect(cardBadge.locator(".ui-badge-dot")).toHaveAttribute("aria-hidden", "true");
      await expect(cardBadge.locator(".ui-badge-spinner")).toHaveCount(0);
      await closeMemberCard(page);
    }
  }
});

test("live activity appearing and clearing does not move another row", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "one desktop live-update proof");
  const {busyWorker} = await loadFixture(page, {busyActivity: false});
  const otherIDs = (await rows(page).evaluateAll(items => items.map(item => (item as HTMLElement).dataset.orderId!))).filter(id => id !== "mem_MEMBER_ROWS_busy");
  const tops = async () => Object.fromEntries(await Promise.all(otherIDs.map(async id => [id, (await page.locator(`[data-order-id="${id}"]`).boundingBox())!.y] as const)));
  const before = await tops();
  await page.request.post(`${mock}/test/member`, {data: {member_id: "mem_MEMBER_ROWS_busy", worker: {...busyWorker, activity: {text: longActivity, since: fixtureNow}}}});
  await expect(row(page, names.busy)).toContainText(longActivity);
  const shown = await tops();
  await page.request.post(`${mock}/test/member`, {data: {member_id: "mem_MEMBER_ROWS_busy", worker: {...busyWorker, activity: null}}});
  await expect(row(page, names.busy)).not.toContainText(longActivity);
  const cleared = await tops();
  const deltas = otherIDs.map(id => ({id, appeared: shown[id] - before[id], cleared: cleared[id] - before[id]}));
  expect(Math.max(...deltas.flatMap(delta => [Math.abs(delta.appeared), Math.abs(delta.cleared)])), JSON.stringify(deltas)).toBeLessThanOrEqual(.5);
});

test("the row itself distinguishes a drag from a two-pixel click", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "mouse flow");
  await loadFixture(page);
  const before = await shownNames(page), sourceName = before[0], targetName = before[1];
  const source = row(page, sourceName), target = row(page, targetName), label = source.locator(".person-name");
  const start = (await label.boundingBox())!, targetBox = (await target.boundingBox())!;
  await page.mouse.move(start.x + Math.min(20, start.width / 2), start.y + start.height / 2);
  await page.mouse.down();
  await page.mouse.move(start.x + Math.min(20, start.width / 2), targetBox.y + 30, {steps: 6});
  await page.mouse.up();
  await expect.poll(() => shownNames(page)).toEqual([targetName, sourceName, ...before.slice(2)]);
  await expect(page.getByRole("status").filter({hasText: `Moved ${sourceName}`})).toBeAttached();
  await expect(memberCard(page)).toHaveCount(0);
  await expect.poll(async () => (await (await request.get(`${mock}/test/sidebar-order`)).json()).document.revision).toBe(1);

  const movedLabel = row(page, sourceName).locator(".person-name"), click = (await movedLabel.boundingBox())!;
  await page.mouse.move(click.x + Math.min(20, click.width / 2), click.y + click.height / 2);
  await page.mouse.down();
  await page.mouse.move(click.x + Math.min(20, click.width / 2), click.y + click.height / 2 + 2);
  await page.mouse.up();
  await expect(memberCard(page)).toBeVisible();
  await expect.poll(() => shownNames(page)).toEqual([targetName, sourceName, ...before.slice(2)]);
  const saved = await (await request.get(`${mock}/test/sidebar-order`)).json();
  expect(saved.puts).toHaveLength(1);
});

test("desktop menu Move down and Alt+Up each move once and retain row focus", async ({page, request}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop keyboard flow");
  await loadFixture(page);
  const before = await shownNames(page), moving = before[0], movingID = await row(page, moving).getAttribute("data-order-id");
  await row(page, moving).locator(".person-name").hover();
  await row(page, moving).getByRole("button", {name: `Actions for ${moving}`, exact: true}).click();
  await page.getByRole("menuitem", {name: "Move down", exact: true}).click();
  await expect.poll(() => shownNames(page)).toEqual([before[1], moving, ...before.slice(2)]);
  await expect.poll(async () => (await (await request.get(`${mock}/test/sidebar-order`)).json()).document.revision).toBe(1);
  const focusedRow = () => page.evaluate(() => document.activeElement?.closest<HTMLElement>("[data-order-id]")?.dataset.orderId ?? null);
  await expect.poll(focusedRow).toBe(movingID);
  await page.keyboard.press("Alt+ArrowUp");
  await expect.poll(() => shownNames(page)).toEqual(before);
  await expect.poll(async () => (await (await request.get(`${mock}/test/sidebar-order`)).json()).document.revision).toBe(2);
  await expect.poll(focusedRow).toBe(movingID);
});

test("/ hover-card: pointer-returned focus hides the action without moving the row", async ({page}, testInfo) => {
  test.skip(testInfo.project.name !== "desktop", "desktop pointer flow");
  await loadFixture(page);
  await page.route(url => url.pathname.endsWith("/api/v1/workers/mem_MEMBER_ROWS_idle/conversation"), route => route.fulfill({json: {
    conversation: "member-row-polish", older: null, newer: "member-row-polish:end", replaced: false, items: []
  }}));
  const item = row(page, names.idle);
  const actions = item.locator(".member-actions");
  const action = item.getByRole("button", {name: `Actions for ${names.idle}`, exact: true});
  await page.mouse.move(page.viewportSize()!.width - 10, 10);
  const before = await rowBoxes(item);
  await item.locator(".person-name").hover();
  await action.click();
  await page.getByRole("menuitem", {name: "Open conversation", exact: true}).click();
  const panel = page.getByRole("dialog", {name: names.idle, exact: true});
  await panel.getByRole("button", {name: "Close", exact: true}).click();
  await expect(panel).toHaveCount(0);
  await page.mouse.move(page.viewportSize()!.width - 10, 10);

  await expect.poll(() => actions.evaluate(element => getComputedStyle(element).opacity)).toBe("0");
  expectSameBoxes(before, await rowBoxes(item), "pointer-returned focus");
});

test("a touch swipe from a member row scrolls without changing order", async ({page, request, context}, testInfo) => {
  test.skip(testInfo.project.name !== "phone", "touch flow");
  await loadFixture(page, {fillers: 14});
  const before = await shownNames(page), panel = page.locator("#roster-panel > ul");
  expect(await panel.evaluate(element => element.scrollHeight)).toBeGreaterThan(await panel.evaluate(element => element.clientHeight));
  const point = await rows(page).evaluateAll(items => {
    const frame = document.querySelector("#roster-panel > ul")!.getBoundingClientRect();
    const boxes = items.map(item => item.getBoundingClientRect()).filter(box => box.top > frame.top + 100 && box.bottom < frame.bottom - 20);
    const box = boxes.at(-1)!;
    return {x: box.left + box.width / 2, y: box.top + box.height / 2};
  });
  const cdp = await context.newCDPSession(page);
  await cdp.send("Input.dispatchTouchEvent", {type: "touchStart", touchPoints: [point]});
  for (let step = 1; step <= 6; step++) {
    await cdp.send("Input.dispatchTouchEvent", {type: "touchMove", touchPoints: [{x: point.x, y: point.y - step * 30}]});
    await page.waitForTimeout(16);
  }
  await cdp.send("Input.dispatchTouchEvent", {type: "touchEnd", touchPoints: []});
  await expect.poll(() => panel.evaluate(element => element.scrollTop)).toBeGreaterThan(20);
  await expect.poll(() => shownNames(page)).toEqual(before);
  const saved = await (await request.get(`${mock}/test/sidebar-order`)).json();
  expect(saved.document.revision).toBe(0);
  expect(saved.puts).toEqual([]);
});
