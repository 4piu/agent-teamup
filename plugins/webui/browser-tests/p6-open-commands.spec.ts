import { expect, test, type Page } from "./csp-test";
import { openPaired } from "./auth-helpers";
import { openMemberCard, closeMemberCard, personRow } from "./member-card-helpers";
import { mock, p6Command } from "./p6-fixture";
// R-13/R-47, dev-notes 7ab7d6e. Wire caller tests; role checks and
// persisted command storage remain real-server acceptance obligations.
const member = "mem_worker1", name = "opencode-worker a1b2c3";
type OpenItem = {
    command: ReturnType<typeof p6Command>;
    member_name: string;
};
const command = (kind: string, id = 1, created = new Date().toISOString()): OpenItem => ({ command: { ...p6Command(kind, kind === "change_model" ? {model:"model-b", effort:"high"} : {}, `cmd_${String(id).padStart(26, "0")}`), member_id: member, created_at: created }, member_name: name });
async function wire(page: Page, initial: OpenItem[]) {
    const state = { items: initial, reads: [] as Array<string | null> };
    await page.route(url => url.pathname.endsWith("/api/v1/workers/open-commands"), route => {
        const url = new URL(route.request().url()), before = url.searchParams.get("before");
        state.reads.push(before);
        const start = before ? state.items.findIndex(item => item.command.command_id === before) + 1 : 0;
        const limit = Number(url.searchParams.get("limit") ?? 50), items = state.items.slice(start, start + limit);
        return route.fulfill({ json: { items, has_more: start + items.length < state.items.length } });
    });
    return state;
}
async function load(page: Page) { await openPaired(page); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected"); if (page.viewportSize()!.width < 640)
    await page.getByRole("button", { name: "Members", exact: true }).click(); }
async function reload(page: Page) { await page.reload(); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected"); if (page.viewportSize()!.width < 640 && !await page.locator("#roster-panel").isVisible())
    await page.getByRole("button", { name: "Members", exact: true }).click(); }
async function hint(page: Page, id: string) { expect((await page.request.post(`${mock}/test/p6-event`, { data: { event_type: "worker.command", resource_type: "member", resource_id: member, correlation_id: id } })).ok()).toBe(true); }
test.beforeEach(async ({ request }) => {
    await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`);
    // R-22: these pending-command cases start with a running, busy worker.
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    expect(snapshot.members.find((item: {id:string}) => item.id === member).worker).toMatchObject({state:"running", sub_state:"busy"});
});
async function busyModel(card: ReturnType<typeof personRow>) {
    // R-22/M-7: the newest busy model command names its requested pair, without age.
    await expect(card.getByText("Model changes to model-b · high after this turn", {exact:true})).toBeVisible();
    await expect(card.getByText("Changing model…", {exact:true})).toHaveCount(0);
    await expect(card.getByText(/^Waiting for the agent manager/)).toHaveCount(0);
}
test.afterEach(async ({ request }) => { await request.post(`${mock}/test/reset`); });
for (const kind of ["create", "add_existing", "change_model", "start", "stop", "clear", "compact", "stop_task"]) {
    test(`P6 R-47: ${kind} pending status is read from the page and survives reload`, async ({ page }) => {
        const item = command(kind), state = await wire(page, [item]);
        await load(page);
        await expect.poll(() => state.reads.length).toBeGreaterThan(0);
        for (let pass = 0; pass < 2; pass++) {
            const card = await openMemberCard(page, personRow(page, name));
            if (kind === "create" || kind === "add_existing")
                await expect(card.getByText(`Creating ${name}…`, { exact: true })).toBeVisible();
            else if (kind === "change_model")
                await busyModel(card);
            else {
                await expect(card.getByText(/^Creating .*…$/)).toHaveCount(0);
                await expect(card.getByText("Changing model…", { exact: true })).toHaveCount(0);
            }
            if (kind !== "change_model") await expect(card.getByText(/^Waiting for the agent manager · \d+[smh]$/)).toBeVisible();
            await closeMemberCard(page);
            if (!pass) {
                const before = state.reads.length;
                await reload(page);
                await expect.poll(() => state.reads.length).toBeGreaterThan(before);
            }
        }
    });
}
test("P6 R-47: reads all pages, shows the newest pending command, and removes a stale line on a hint", async ({ page }) => {
    const created = new Date().toISOString();
    const items = Array.from({ length: 101 }, (_, index) => command(index === 0 ? "change_model" : "create", 101 - index, created));
    const state = await wire(page, items);
    await load(page);
    await expect.poll(() => state.reads.filter(value => value !== null).length).toBe(2);
    expect(state.reads).toContain(items[49].command.command_id);
    expect(state.reads).toContain(items[99].command.command_id);
    let card = await openMemberCard(page, personRow(page, name));
    await busyModel(card);
    await expect(card.getByText(`Creating ${name}…`, { exact: true })).toHaveCount(0);
    await closeMemberCard(page);
    state.items = [items[1]];
    const before = state.reads.length;
    await hint(page, items[0].command.command_id);
    await expect.poll(() => state.reads.length).toBeGreaterThan(before);
    card = await openMemberCard(page, personRow(page, name));
    await expect(card.getByText(`Creating ${name}…`, { exact: true })).toBeVisible();
    await expect(card.getByText("Changing model…", { exact: true })).toHaveCount(0);
    await closeMemberCard(page);
    state.items = [];
    await hint(page, items[1].command.command_id);
    card = await openMemberCard(page, personRow(page, name));
    await expect(card.getByText(/^Waiting for the agent manager/)).toHaveCount(0);
    await expect(card.getByText(/^Creating /)).toHaveCount(0);
    await expect(card.getByText(/^Model changes to/)).toHaveCount(0);
});
test("P6 R-13/R-47: pending age floors whole seconds, minutes and hours and ticks without another command read", async ({ page, request }) => {
    // R-22: non-busy pending model changes retain both ordinary status and age.
    const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
    for (const members of [snapshot.members, snapshot.live.members]) members.find((item: {id:string}) => item.id === member).worker.sub_state = "idle";
    expect((await request.post(`${mock}/test/snapshot`, {data:snapshot})).ok()).toBe(true);
    const now = new Date("2026-10-29T12:00:00Z");
    await page.clock.setFixedTime(now);
    const state = await wire(page, [command("change_model", 1, now.toISOString())]);
    await load(page);
    const card = await openMemberCard(page, personRow(page, name));
    await expect(card.getByText("Changing model…", {exact:true})).toBeVisible();
    await expect(card.getByText(/^Model changes to/)).toHaveCount(0);
    const reads = state.reads.length;
    for (const [seconds, label] of [[0, "0s"], [59, "59s"], [60, "1m"], [3599, "59m"], [3600, "1h"], [108000, "30h"]] as const) {
        await page.clock.setFixedTime(new Date(now.getTime() + seconds * 1000));
        await expect(card.getByText(`Waiting for the agent manager · ${label}`, { exact: true })).toBeVisible({ timeout: 2200 });
    }
    expect(state.reads).toHaveLength(reads);
});
for (const stateName of ["pending", "failed"] as const)
    test(`P6 C-9/C-21/R-47: dismissed removal ${stateName} survives reload in the removal area`, async ({ page, request }) => {
        const item = command("remove");
        item.command.state = stateName;
        item.command.result_text = stateName === "failed" ? "Couldn't delete the conversation." : null;
        item.member_name = "Saved member name";
        const state = await wire(page, [item]);
        await request.post(`${mock}/test/worker`, { data: { member_id: member, display_name: "Saved member name", membership: "dismissed", presence: "offline", dismissed_at: new Date().toISOString() } });
        await load(page);
        // W4-4 / dev-notes 68ec779: removal area reuses WorkerCommandStatus.
        const text = stateName === "pending" ? /^Removing Saved member name… Waiting for the agent manager · \d+s$/ : "Removing Saved member name: Couldn't delete the conversation.";
        const area = page.locator(".worker-removals");
        const outcome = area.getByRole(stateName === "pending" ? "status" : "alert");
        await expect(personRow(page, name)).toHaveCount(0);
        await expect(personRow(page, "Saved member name")).toHaveCount(0);
        await expect(outcome).toBeVisible();
        await expect(outcome).toHaveText(text);
        const before = state.reads.length;
        await reload(page);
        await expect(outcome).toBeVisible();
        await expect(outcome).toHaveText(text);
        await expect.poll(() => state.reads.length).toBeGreaterThan(before);
        state.items = [];
        await hint(page, item.command.command_id);
        await expect(area).toHaveCount(0);
    });
test("P6 R-47: reconnect re-reads open commands without a worker.command hint", async ({ page, request }) => {
    const state = await wire(page, []);
    await load(page);
    await expect.poll(() => state.reads.length).toBeGreaterThan(0);
    await request.post(`${mock}/test/core-down`);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "lost");
    const before = state.reads.length;
    state.items = [command("change_model")];
    await request.post(`${mock}/test/core-up`);
    // The core-up fixture restores the stream automatically; the disconnected
    // alert can already be gone before a manual retry click.
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected", { timeout: 15000 });
    await expect.poll(() => state.reads.length).toBeGreaterThan(before);
    const card = await openMemberCard(page, personRow(page, name));
    await busyModel(card);
});
