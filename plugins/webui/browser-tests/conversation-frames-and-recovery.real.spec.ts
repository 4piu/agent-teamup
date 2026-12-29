import {openPhoneSearch} from "./phone-controls";
import { randomUUID } from 'node:crypto';
import { test, expect, openRoom, navigation } from './shell-and-storage-fixture';
import type { Page } from '@playwright/test';
import type { RealBrowserRoom } from './room-connection-real-fixture';
import { clearDefaultRecipients, chooseRecipient } from './composer-helpers';
import { messageAction } from './message-actions';
const row = (page: Page, id: string) => page.locator(`#message-scroller li[data-message-id="${id}"]`);
async function operator(room: RealBrowserRoom) {
    const r = await room.coreCall<any>('POST', '/v1/sessions/operator', { connector_protocol: 1, attach_human: true });
    expect(r.status).toBe(201);
    return r.body.session_handle as string;
}
async function snapshot(room: RealBrowserRoom, h: string) {
    const r = await room.coreCall<any>('GET', '/v1/snapshot', undefined, h);
    expect(r.status).toBe(200);
    return r.body;
}
async function send(room: RealBrowserRoom, h: string, channel: string, recipients: string[], text: string, extra: object = {}) {
    const r = await room.coreCall<any>('POST', '/v1/messages', { channel_id: channel, recipient_member_ids: recipients, content: { format: 'text/plain', text }, ...extra }, h, { 'Idempotency-Key': randomUUID() });
    expect(r.status, JSON.stringify(r.body)).toBe(201);
    return r.body.message;
}
async function peer(room: RealBrowserRoom, n: number) {
    const identity = { connector_protocol: 1, adapter_id: 'fixture.local', adapter_version: '1', subject_namespace: 'fixture', subject_value: `pagefix-peer-${n}`, display_name: `Peer ${n}` };
    expect((await room.coreCall<any>('POST', '/v1/sessions/agent:join', { ...identity, idempotency_key: `peer-${n}` })).status).toBe(200);
    const r = await room.coreCall<any>('POST', '/v1/sessions/agent', identity);
    expect(r.status).toBe(201);
    return { id: r.body.member.id as string, handle: r.body.session_handle as string };
}
async function select(page: Page, name: string) {
    await navigation(page);
    await page.locator('.channel-button').filter({ hasText: `# ${name}` }).click();
    await expect(page.locator('#messages-heading')).toHaveText(`# ${name}`);
}
async function personal(page: Page, name: string) {
    await navigation(page);
    await page.getByRole('button', { name: new RegExp(`^${name}`) }).click();
}
async function create(page: Page, name: string, instruction = '') {
    await navigation(page);
    await page.getByRole('button', { name: 'New channel', exact: true }).click();
    const d = page.getByRole('dialog', { name: 'New channel', exact: true });
    await d.getByRole('textbox', { name: 'Name', exact: true }).fill(name);
    if (instruction)
        await d.getByRole('textbox', { name: 'Instruction', exact: true }).fill(instruction);
    await d.getByRole('button', { name: 'Create', exact: true }).click();
    return d;
}
const pills = (page: Page) => page.locator('.recipient-chips li');
test('create opens alpha and focuses heading', async ({ page, room }) => {
    await openRoom(page, room);
    const d = await create(page, 'alpha');
    await expect(d).toHaveCount(0);
    await expect(page.locator('#messages-heading')).toHaveText('# alpha');
    await expect(page.locator('#messages-heading')).toBeFocused();
});
test('beta opens even when instruction save fails', async ({ page, room }) => {
    await openRoom(page, room);
    let faults = 0;
    await page.route(url => url.pathname.endsWith('/instructions') && url.pathname.includes('/channels/'), route => {
        if (route.request().method() === 'PUT') {
            faults++;
            return route.fulfill({ status: 500, json: { error: { code: 'internal_error', message: 'Injected instruction refusal' } } });
        }
        return route.continue();
    });
    const d = await create(page, 'beta', 'Keep instructions');
    await expect.poll(() => faults).toBe(1);
    await expect(d).toBeVisible();
    await expect(d).toContainText("# beta was created, but its instruction was not saved");
    await expect(page.locator('#messages-heading')).toHaveText('# beta');
});
test('reload remembers last channel through a personal view', async ({ page, room }) => {
    const h = await operator(room);
    const c = await room.coreCall<any>('POST', '/v1/channels', { name: 'alpha' }, h, { 'Idempotency-Key': randomUUID() });
    expect(c.status).toBe(201);
    await openRoom(page, room);
    await select(page, 'alpha');
    await personal(page, 'For you');
    await page.reload();
    await expect(page.locator('.connection')).toHaveAttribute('data-state', 'connected');
    await expect(page.locator('#messages-heading')).toHaveText('# alpha');
});
test('archived channel and throwing preference read use global', async ({ page, room }) => {
    const h = await operator(room);
    const c = await room.coreCall<any>('POST', '/v1/channels', { name: 'alpha' }, h, { 'Idempotency-Key': randomUUID() });
    expect(c.status).toBe(201);
    await openRoom(page, room);
    await select(page, 'alpha');
    expect((await room.coreCall('POST', `/v1/channels/${c.body.id}:archive`, { expected_revision: c.body.revision }, h)).status).toBe(200);
    await page.reload();
    await expect(page.locator('#messages-heading')).toHaveText('# global');
    await page.addInitScript(() => {
        const read = Storage.prototype.getItem;
        Storage.prototype.getItem = function (k) {
            if (k.includes('last-channel'))
                throw new DOMException('Injected storage denial', 'SecurityError');
            return read.call(this, k);
        };
    });
    await page.reload();
    await expect(page.locator('#messages-heading')).toHaveText('# global');
});
// Alice's ruling: dismissing an agent keeps equality; adding a new
// active audience member breaks equality without changing old recipients.
test('own Everyone reply tracks audience equality', async ({ page, room }) => {
    const h = await operator(room);
    const agents = [];
    for (let n = 0; n < 8; n++)
        agents.push(await peer(room, n));
    const made = await room.coreCall<any>('POST', '/v1/channels', { name: 'team' }, h, { 'Idempotency-Key': randomUUID() });
    expect(made.status).toBe(201);
    const channel = made.body.id;
    expect((await room.coreCall('PUT', `/v1/channels/${channel}/cohort`, { expected_revision: made.body.revision, member_ids: agents.map(a => a.id) }, h)).status).toBe(200);
    await openRoom(page, room);
    await select(page, 'team');
    await clearDefaultRecipients(page);
    await chooseRecipient(page, '*');
    await page.getByRole('textbox', { name: 'Message', exact: true }).fill('Own everyone original');
    const response = page.waitForResponse(r => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith('/api/v1/messages'));
    await page.getByRole('button', { name: 'Send message', exact: true }).click();
    const m = (await (await response).json()).message;
    await messageAction(page, row(page, m.id), 'Reply all');
    await expect.soft(pills(page)).toHaveText(['Everyone in # team']);
    await page.getByRole('button', { name: 'Cancel reply', exact: true }).click();
    const s = await snapshot(room, h), leaving = s.members.find((m: any) => m.id === agents[7].id);
    expect((await room.coreCall('POST', `/v1/members/${leaving.id}:dismiss`, { expected_revision: leaving.revision, confirm: true, options: { delete_native_session: false }, idempotency_key: randomUUID() }, h)).status).toBe(200);
    await expect(page.locator('#roster-panel')).not.toContainText('Peer 7');
    await messageAction(page, row(page, m.id), 'Reply');
    await expect.soft(pills(page)).toHaveText(['Everyone in # team']);
    await page.getByRole('button', { name: 'Cancel reply', exact: true }).click();
    const arrived = await peer(room, 8), updated = await snapshot(room, h), c = updated.channels.find((c: any) => c.id === channel);
    expect((await room.coreCall('PUT', `/v1/channels/${channel}/cohort`, { expected_revision: c.revision, member_ids: [...agents.slice(0, 7).map(a => a.id), arrived.id] }, h)).status).toBe(200);
    await expect(page.locator('#roster-panel')).toContainText('Peer 8');
    await messageAction(page, row(page, m.id), 'Reply');
    await expect.poll(async () => (await pills(page).allTextContents()).sort()).toEqual(agents.slice(0, 7).map((_, n) => `Peer ${n}`));
});
test('Cancel restores explicit and Everyone addressing', async ({ page, room }) => {
    const h = await operator(room), a = await peer(room, 0), b = await peer(room, 1), c = await peer(room, 2), s = await snapshot(room, h), channel = s.channels.find((c: any) => c.global).id;
    const m = await send(room, c.handle, channel, [s.caller.member_id], 'Other message to reply');
    await openRoom(page, room);
    await clearDefaultRecipients(page);
    await chooseRecipient(page, a.id);
    await chooseRecipient(page, b.id);
    await messageAction(page, row(page, m.id), 'Reply');
    await page.getByRole('button', { name: 'Cancel reply', exact: true }).click();
    await expect.soft(page.getByRole('textbox', { name: 'Message', exact: true })).toBeFocused();
    await expect.soft(pills(page)).toHaveText(['Peer 0', 'Peer 1']);
    await expect(page.locator('.composer-reply')).toHaveCount(0);
    await clearDefaultRecipients(page);
    await chooseRecipient(page, '*');
    await messageAction(page, row(page, m.id), 'Reply all');
    await page.getByRole('button', { name: 'Cancel reply', exact: true }).click();
    await expect.soft(page.getByRole('textbox', { name: 'Message', exact: true })).toBeFocused();
    await expect(pills(page)).toHaveText(['Everyone in # global']);
    await expect(page.locator('.composer-reply')).toHaveCount(0);
});
test('phone Enter and reverted typing keep 40 results without reads', async ({ page, room }, info) => {
    test.skip(info.project.name !== 'phone', 'exercises the phone layout');
    const h = await operator(room), s = await snapshot(room, h), channel = s.channels.find((c: any) => c.global).id;
    const recipient = await peer(room, 0);
    for (let n = 0; n < 45; n++)
        await send(room, h, channel, [recipient.id], `pagefixneedle result ${n}`);
    await openRoom(page, room);
    await page.clock.install();
    await openPhoneSearch(page); const field = page.getByRole('combobox', { name: 'Search messages' });
    await field.fill('pagefixneedle');
    await field.press('Enter');
    const panel = page.getByRole('dialog', { name: 'Search messages', exact: true }), results = panel.locator('.search-result');
    await expect(results).toHaveCount(20);
    await panel.locator('.scroll-more').scrollIntoViewIfNeeded();
    await expect(results).toHaveCount(40);
    await page.clock.pauseAt(new Date(Date.now() + 1000));
    let reads = 0;
    await page.route(url => url.pathname.endsWith('/api/v1/messages') && url.searchParams.has('q'), route => {
        reads++;
        return route.continue();
    });
    await field.press('Enter');
    await page.clock.runFor(300);
    await expect.soft(results).toHaveCount(40);
    expect.soft(reads, 'Enter adds no room search read').toBe(0);
    await field.fill('pagefixneedlex');
    await field.fill('pagefixneedle');
    await page.clock.runFor(300);
    await expect(results).toHaveCount(40);
    expect(reads, 'reverted typing adds no room search read').toBe(0);
});
for (const mode of ['cursor_reset', 'full_resync'])
    test(`${mode} retains send in every painted frame`, async ({ page, room }, info) => {
        const h = await operator(room);
        await peer(room, 0);
        await page.addInitScript(() => {
            // Read-only React DevTools observer: count commits that replace
            // RoomView.messages, rather than unrelated badge/focus commits.
            // No controller method is called and shipping assets are unchanged.
            let previousMessages:unknown;
            (window as any).__messageCommits=[];
            (window as any).__REACT_DEVTOOLS_GLOBAL_HOOK__={
              supportsFiber:true,inject:()=>1,onCommitFiberUnmount:()=>{},
              onCommitFiberRoot:(_id:unknown,root:any)=>{
                const visit=(fiber:any):any=>{
                  if(!fiber)return undefined;
                  for(let hook=fiber.memoizedState;hook&&typeof hook==='object';hook=hook.next){
                    const value=hook.memoizedState;
                    if(value&&Array.isArray(value.messages)&&typeof value.connection==='string'&&value.snapshot){
                      if(value.messages!==previousMessages){previousMessages=value.messages;(window as any).__messageCommits.push({at:performance.now(),ids:value.messages.map((m:any)=>m.id),sequence:value.snapshot.through_sequence});}
                      return value;
                    }
                  }
                  return visit(fiber.child)||visit(fiber.sibling);
                };visit(root.current);
              }
            };
            const Native = window.EventSource;
            (window as any).__sources = [];
            (window as any).__hold = false;
            class FaultSource extends Native {
                constructor(url: string | URL, options?: EventSourceInit) {
                    super(url, options);
                    if (String(url).includes('/api/v1/events'))
                        (window as any).__sources.push(this);
                }
                addEventListener(type: string, listener: any, options?: any) {
                    super.addEventListener(type, (event: Event) => {
                        if ((window as any).__hold && type !== 'live.snapshot' && type !== 'live.member')
                            return;
                        listener.call(this, event);
                    }, options);
                }
            }
            window.EventSource = FaultSource;
            const nativeFetch = window.fetch;
            window.fetch = async (...args) => {
                const response = await nativeFetch(...args);
                const input = args[0];
                const url = typeof input === 'string' ? input : input instanceof URL ? input.href : input.url;
                if ((window as any).__hold && url.split('?')[0].endsWith('/api/v1/messages') && args[1]?.method === 'POST' && response.ok) {
                    const id = (await response.clone().json()).message.id;
                    (window as any).__watch = true;
                    (window as any).__samples = [];
                    const tick = () => {
                        if (!(window as any).__watch)
                            return;
                        const row = document.querySelector<HTMLElement>(`li[data-message-id="${id}"]`);
                        const box = row?.getBoundingClientRect();
                        (window as any).__samples.push({ at: performance.now(), present: !!row && !!box && box.width > 0 && box.height > 0 && getComputedStyle(row).visibility !== 'hidden' });
                        requestAnimationFrame(tick);
                    };
                    requestAnimationFrame(tick);
                }
                return response;
            };
        });
        await openRoom(page, room);
        const before = await snapshot(room, h);
        let snapshotReads = 0, historyReads = 0;
        await page.route(url => url.pathname.endsWith('/api/v1/snapshot'), route => {
            snapshotReads++;
            return route.fulfill({ status: 200, json: before });
        });
        await page.route(url => url.pathname.endsWith('/api/v1/messages') && url.searchParams.has('channel_id'), async (route) => {
            historyReads++;
            const response = await route.fetch();
            const doc = await response.json();
            doc.messages = doc.messages.filter((m: any) => m.accepted_sequence <= before.through_sequence);
            await route.fulfill({ response, json: doc });
        });
        await page.evaluate(() => {
            (window as any).__hold = true;
        });
        await page.getByRole('textbox', { name: 'Message', exact: true }).fill(`Recovery ${mode} retained send`);
        const admitted = page.waitForResponse(r => r.request().method() === 'POST' && new URL(r.url()).pathname.endsWith('/api/v1/messages'));
        await page.getByRole('button', { name: 'Send message', exact: true }).click();
        const message = (await (await admitted).json()).message;
        expect(message.accepted_sequence).toBeGreaterThan(before.through_sequence);
        await expect(row(page, message.id)).toBeVisible();
        const commitMark=await page.evaluate(()=>(window as any).__messageCommits.length);
        if (mode === 'cursor_reset')
            await page.evaluate(before => (window as any).__sources.at(-1).dispatchEvent(new MessageEvent('live.snapshot', { data: JSON.stringify({ ...before.live, cursor_reset: true, cursor: before.through_sequence }) })), before);
        else {
            await page.clock.install();
            await page.clock.pauseAt(new Date(Date.now() + 1000));
            await page.evaluate(() => {
                (window as any).__sources.at(-1).dispatchEvent(new MessageEvent('live.snapshot', { data: '{}' }));
                Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'hidden' });
                document.dispatchEvent(new Event('visibilitychange'));
                Object.defineProperty(document, 'visibilityState', { configurable: true, get: () => 'visible' });
                document.dispatchEvent(new Event('visibilitychange'));
            });
            await page.clock.runFor(100);
        }
        await expect.poll(() => snapshotReads, 'replacement snapshot reached').toBeGreaterThan(0);
        await expect.poll(() => historyReads, 'replacement history reached').toBeGreaterThan(0);
        if (mode === 'full_resync')
            await page.clock.runFor(100);
        await expect.soft(row(page, message.id)).toBeVisible();
        if (mode === 'full_resync')
            await page.clock.resume();
        await page.evaluate(() => new Promise<void>(done => requestAnimationFrame(() => requestAnimationFrame(() => done()))));
        const samples = await page.evaluate(() => {
            (window as any).__watch = false;
            return (window as any).__samples;
        });
        await info.attach('painted-frames', { body: Buffer.from(JSON.stringify({ snapshotReads, historyReads, bound: before.through_sequence, sequence: message.accepted_sequence, samples })), contentType: 'application/json' });
        const commits=await page.evaluate(mark=>(window as any).__messageCommits.slice(mark),commitMark);
        await info.attach('replacement-commits',{body:Buffer.from(JSON.stringify(commits)),contentType:'application/json'});
        expect(commitMark,'observer saw the initial history and send commits').toBeGreaterThan(0);
        expect(commits,'one render commits the replacement message list').toHaveLength(1);
        expect(samples.length).toBeGreaterThan(0);
        expect(samples.every((s: any) => s.present), 'no painted frame drops known send').toBe(true);
    });
for (const view of ['For you', 'Mentions', 'Questions', 'Open the reply'])
    for (const status of [500, 404])
        test(`${view} ${status} notice and recovery`, async ({ page, room }, info) => {
            const h = await operator(room), p = await peer(room, 0), s = await snapshot(room, h), self = s.caller.member_id;
            const created = await room.coreCall<any>('POST', '/v1/channels', { name: 'target' }, h, { 'Idempotency-Key': randomUUID() });
            expect(created.status).toBe(201);
            const channel = created.body.id;
            expect((await room.coreCall('PUT', `/v1/channels/${channel}/cohort`, { expected_revision: created.body.revision, member_ids: [p.id] }, h)).status).toBe(200);
            const name = s.members.find((m: any) => m.id === self).display_name;
            const question = view === 'Questions' || view === 'Open the reply';
            const m = await send(room, p.handle, channel, [self], view === 'Mentions' ? `@${name} PAGEFIX1 mention` : 'PAGEFIX1 target', question ? { question_batch: { answerer_member_id: self, questions: [{ id: 'q1', prompt: 'Choose?', choices: [{ id: 'yes', label: 'Yes' }], multi_select: false }] } } : view === 'Mentions' ? { mentions: [{ start: 0, length: Array.from(name).length + 1, kind: 'member', id: self }] } : {});
            await openRoom(page, room);
            let target = m.id, click: () => Promise<void>;
            if (question) {
                await personal(page, 'Questions');
                await page.locator(`[data-question-id="${m.id}"] .question-row-header`).click();
                if (view === 'Open the reply') {
                    const form = page.getByRole('region', { name: 'Questions for you' });
                    await form.getByRole('radio', { name: 'Yes', exact: true }).check();
                    await form.getByRole('button', { name: 'Submit answers', exact: true }).click();
                    await expect(page.getByRole('status').filter({hasText: 'Answers sent to'})).toBeVisible();
                    const q = await room.coreCall<any>('GET', `/v1/messages/${m.id}`, undefined, h);
                    target = q.body.question_batch.reply_message_id;
                    expect(target).toBeTruthy();
                    await page.getByRole('button', { name: 'Answered', exact: true }).click();
                    await page.locator(`[data-question-id="${m.id}"] .question-row-header`).click();
                    click = () => page.getByRole('button', { name: 'Open the reply', exact: true }).click();
                }
                else
                    click = () => page.getByRole('button', { name: 'Open the message', exact: true }).click();
            }
            else {
                await personal(page, view);
                const region = page.getByRole('region', { name: view === 'For you' ? 'Messages for you' : 'Mentions', exact: true });
                await expect(region.locator('.ui-list-primary')).toHaveCount(1);
                click = () => region.locator('.ui-list-primary').click();
            }
            let faults = 0, targetReads = 0, pageReads = 0;
            // The 500 comes from a bounded history page; the 404 comes from
            // the target document. Both leave the real room unchanged.
            await page.route(url => url.pathname.endsWith(`/api/v1/messages/${target}`), route => {
                targetReads++;
                if (status !== 404)
                    return route.continue();
                faults++;
                return route.fulfill({ status: 404, json: { error: { code: 'not_found', message: 'Injected removed message' } } });
            });
            if (status === 500)
                await page.route(url => url.pathname.endsWith('/api/v1/messages') && url.searchParams.get('channel_id') === channel, route => {
                    pageReads++;
                    if (faults > 0)
                        return route.continue();
                    faults++;
                    return route.fulfill({ status: 500, json: { error: { code: 'internal_error', message: 'Injected bounded page failure' } } });
                });
            await click!();
            await expect.poll(() => faults, 'the requested read actually faulted').toBeGreaterThan(0);
            // BASEFIXPAGE supersedes row-local 404: the row leaves
            // the list and the existing list alert carries the same exact text.
            const notice = view === 'For you' ? (status === 404 ? page.locator('.for-you').getByRole('alert') : page.locator('.for-you .search-result').filter({ hasText: 'PAGEFIX1 target' })) : view === 'Mentions' ? (status === 404 ? page.locator('.mentions-view').getByRole('alert') : page.locator('.mentions-view .search-result').filter({ hasText: 'PAGEFIX1 mention' })) : view === 'Open the reply' ? page.locator('.questions-view .question-outcome') : page.locator('.questions-view');
            if (status === 500) {
                await expect(notice.getByText("Couldn't open the message.", { exact: true })).toBeVisible();
                const readsBeforeRetry = targetReads;
                await notice.getByRole('button', { name: 'Retry', exact: true }).click();
                await expect(row(page, target)).toBeVisible();
                await expect(row(page, target).locator('article')).toBeFocused();
                expect(targetReads, 'Retry repeats the whole open including target read').toBeGreaterThan(readsBeforeRetry);
                expect(pageReads).toBeGreaterThan(1);
            }
            else {
                await expect(notice.getByText("This message isn't available.", { exact: true })).toBeVisible();
                await expect(notice.getByRole('button', { name: 'Retry', exact: true })).toHaveCount(0);
                if (view === 'For you' || view === 'Mentions') {
                    const selector = view === 'For you' ? '.for-you .search-result' : '.mentions-view .search-result';
                    await expect(page.locator(selector).filter({ hasText: view === 'For you' ? 'PAGEFIX1 target' : 'PAGEFIX1 mention' })).toHaveCount(0);
                    await expect(notice.getByRole('button', { name: 'Dismiss', exact: true })).toHaveCount(0);
                }
                if (view === 'Open the reply')
                    await expect(page.getByRole('button', { name: 'Open the reply', exact: true })).toHaveCount(0);
            }
            await info.attach('faults', { body: Buffer.from(JSON.stringify({ view, status, faults, target, targetReads, pageReads })), contentType: 'application/json' });
        });
