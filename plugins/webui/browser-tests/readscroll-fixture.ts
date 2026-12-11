import {setChoiceByHit} from "./choice-hit";
import {openSettings as openRoomSettings} from "./phone-controls";
import {test as base, expect, type Locator, type Page} from '@playwright/test';
import {dirname, join, resolve} from 'node:path';
import {writeFileSync} from 'node:fs';
import {fileURLToPath} from 'node:url';
import {RealBrowserRoom} from './room-connection-real-fixture';
import {openRoom, navigation} from './shell-and-storage-fixture';

const plugin = resolve(dirname(fileURLToPath(import.meta.url)), '..');
export type SeedChannel = {id: string; name: string; ids: string[]; unreadIDs: string[]; foldedIDs: string[]};
type Fixture = {readscroll: ReadscrollRoom};
export class ReadscrollRoom {
  self = ''; handle = ''; sender = ''; senderHandle = '';
  channels: SeedChannel[] = [];
  constructor(readonly room: RealBrowserRoom) {}
  async init() {
    const human = await this.room.coreCall<any>('POST', '/v1/sessions/operator', {connector_protocol: 1, attach_human: true});
    expect(human.status).toBe(201); this.handle = human.body.session_handle;
    const snapshot = await this.room.coreCall<any>('GET', '/v1/snapshot', undefined, this.handle);
    expect(snapshot.status).toBe(200); this.self = snapshot.body.caller.member_id;
    const identity = {connector_protocol: 1, adapter_id: 'fixture.local', adapter_version: '1', subject_namespace: 'fixture', subject_value: 'readscroll-sender', display_name: 'Readscroll sender'};
    expect((await this.room.coreCall('POST', '/v1/sessions/agent:join', {...identity, idempotency_key: 'readscroll-sender'})).status).toBe(200);
    const agent = await this.room.coreCall<any>('POST', '/v1/sessions/agent', identity);
    expect(agent.status).toBe(201); this.senderHandle = agent.body.session_handle; this.sender = agent.body.member.id;
  }
  async send(channelID: string, text: string, recipient = this.self) {
    const response = await this.room.coreCall<any>('POST', '/v1/messages', {channel_id: channelID, recipient_member_ids: [recipient], priority: 'normal', content: {format: 'text/plain', text}}, this.senderHandle, {'Idempotency-Key': `readscroll-${++this.sent}`});
    expect(response.status, 'real-room message fixture').toBe(201); return response.body.message;
  }
  private sent = 0;
  async seed(name: string, total: number, unread: number, folded = 0) {
    const created = await this.room.coreCall<any>('POST', '/v1/channels', {name, description: 'READSCROLL acceptance'}, this.handle, {'Idempotency-Key': `channel-${name}`});
    expect(created.status).toBe(201);
    const channel: SeedChannel = {...created.body, ids: [], unreadIDs: [], foldedIDs: []};
    // Short channel has 12/14; medium starts at message 61 and has 46/166;
    // sparse channel starts at message 61 and spreads 60 across all 7,441.
    const indices = new Set(Array.from({length: unread}, (_, i) => total === 14 ? i + 2 : total === 166 ? 60 + i * 2 : 60 + Math.floor(i * (total - 61) / (unread - 1))));
    const seen: string[] = [];
    for (let i = 0; i < total; i++) {
      const isUnread = indices.has(i), isFolded = isUnread && channel.foldedIDs.length < folded;
      const text = `${name} message ${i + 1}` + (isFolded ? '\n' + Array.from({length: 28}, (_, j) => `Long message line ${j + 1}`).join('\n') : ' · short message');
      const message = await this.send(channel.id, text);
      channel.ids.push(message.id);
      if (isUnread) {channel.unreadIDs.push(message.id); if (isFolded) channel.foldedIDs.push(message.id);} else seen.push(message.id);
    }
    for (let i = 0; i < seen.length; i += 100) expect((await this.room.coreCall('POST', `/v1/members/${this.self}/inbox:seen`, {ids: seen.slice(i, i + 100)}, this.handle)).status).toBe(200);
    this.channels.push(channel);
    const summary = await this.summary();
    expect(summary.channels.find((entry: any) => entry.channel_id === channel.id)?.unread ?? 0).toBe(unread);
    writeFileSync(join(this.room.evidence, 'readscroll-fixture.json'), JSON.stringify({channels: this.channels, initialSummary: summary}, null, 2));
    return channel;
  }
  async liveShape() {return {large: await this.seed('sparse-history', 7441, 60), medium: await this.seed('folded-history', 166, 46, 9), short: await this.seed('short-history', 14, 12)};}
  async summary() {
    const response = await this.room.coreCall<any>('GET', `/v1/members/${this.self}/unread`, undefined, this.handle);
    expect(response.status).toBe(200); return response.body;
  }
  async count(channelID: string) {return (await this.summary()).channels.find((entry: any) => entry.channel_id === channelID)?.unread ?? 0;}
  async open(page: Page) {return openRoom(page, this.room);}
}
export const test = base.extend<Fixture>({
  readscroll: async ({}, use, info) => {
    const room = new RealBrowserRoom(`rs-${info.project.name}-${info.testId.replace(/\W/g, '_')}`, plugin);
    try {await room.start(plugin); const fixture = new ReadscrollRoom(room); await fixture.init(); await use(fixture);}
    finally {await room.cleanup();}
  }
});
export const rows = (page: Page) => page.locator('#message-scroller li[data-message-id]');
export const pane = (page: Page) => page.locator('#message-scroller');
export async function paint(page: Page) {await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));}
export async function channel(page: Page, name: string) {
  await navigation(page); await page.locator('.channel-button').filter({hasText: `# ${name}`}).click();
  await expect(page.locator('#messages-heading')).toHaveText(`# ${name}`);
}
export async function menu(page: Page, name: string) {
  await navigation(page);
  const row = page.locator('.channel-row').filter({has: page.locator('.channel-button').filter({hasText: `# ${name}`})});
  await openRowMenu(page, row, name);
  return page.getByRole('menuitem', {name: 'Mark all as read', exact: true});
}
/** conversation-layout: the row's ⋯ (hover; touch: the open channel's row only), else a right-click on the row, as a long press does. */
export async function openRowMenu(page: Page, row: Locator, name: string) {
  const trigger = row.getByRole('button', {name: `Actions for # ${name}`, exact: true});
  if (!test.info().project.use.isMobile) {await row.hover(); await trigger.click();}
  else if (await trigger.isVisible()) await trigger.click();
  else {const box = (await row.boundingBox())!; await row.click({button: 'right', position: {x: Math.min(80, box.width / 2), y: box.height / 2}});}
  await expect(page.locator('[role=menu][data-open]')).toBeVisible();
}
export async function personal(page: Page) {await navigation(page); await page.getByRole('button', {name: 'For you', exact: true}).click(); await expect(page.locator('#messages-heading')).toHaveText('For you');}
export async function automatic(page: Page, on: boolean) {
  await openRoomSettings(page);
  const settings = page.getByRole('dialog', {name: 'Settings', exact: true});
  await setChoiceByHit(settings.getByRole('checkbox', {name: 'Mark read on scroll', exact: true}), on);
  await settings.getByRole('button', {name: 'Close', exact: true}).click();
}
export async function topAligned(page: Page, id: string) {
  const article = page.locator(`[data-message-id="${id}"] article`); await expect(article).toBeVisible();
  // visible scroll padding, with at most 4px of layout rounding; never above the scroller.
  await expect.poll(async () => {
    const offset = (await article.boundingBox())!.y - (await pane(page).boundingBox())!.y;
    const padding = await pane(page).evaluate(element => parseFloat(getComputedStyle(element).scrollPaddingTop));
    return Math.max(-offset, offset - padding - 4);
  }).toBeLessThanOrEqual(0);
}
/** The first unread sits at the inset or, if the tail is shorter than the viewport, at the natural end. */
export async function firstUnreadPlacement(page: Page, id: string, newestID: string, {fillsViewport = false} = {}) {
  const scroller = pane(page);
  const article = scroller.locator(`[data-message-id="${id}"] article`);
  await expect(article).toBeInViewport();
  await expect.poll(() => scroller.evaluate((element, ids) => {
    const find = (messageID: string) => element.querySelector(`[data-message-id="${CSS.escape(messageID)}"]`);
    const target = find(ids.id)?.querySelector("article")?.getBoundingClientRect();
    if (!target) return Number.POSITIVE_INFINITY;
    const top = element.getBoundingClientRect().top + element.clientTop;
    const offset = target.top - top;
    const inset = parseFloat(getComputedStyle(element).scrollPaddingTop);
    const newestRow = find(ids.newestID);
    if (!newestRow || !newestRow.parentElement) return Math.abs(offset - inset);

    // Measure the regular spacing outside the scroller so the probe cannot
    // affect its range or be mistaken for unread padding.
    const probe = document.createElement("div");
    probe.style.cssText = "position:fixed; left:0; top:0; visibility:hidden; height:var(--space-4);";
    document.body.append(probe);
    const bottomPadding = probe.getBoundingClientRect().height;
    probe.remove();
    const listMargin = parseFloat(getComputedStyle(newestRow.parentElement).marginBottom);
    const newestBottom = newestRow.getBoundingClientRect().bottom;
    const bottom = top + element.clientHeight - bottomPadding - listMargin;
    const naturalOffset = bottom - (newestBottom - target.top);
    if (naturalOffset <= inset + 1) return Math.abs(offset - inset);
    const remaining = element.scrollHeight - element.clientHeight - element.scrollTop;
    const short = !ids.fillsViewport && element.scrollHeight <= element.clientHeight;
    return Math.max(inset - offset, Math.abs(remaining), short ? 0 : Math.abs(newestBottom - bottom));
  }, {id, newestID, fillsViewport}), "unread target at its inset or the natural end").toBeLessThanOrEqual(4);
}
export {expect, navigation};
