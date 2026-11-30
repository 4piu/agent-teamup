import { expect, test, type Page, type APIRequestContext } from "./csp-test";
import { openPaired } from "./auth-helpers";
import { openMemberCard, closeMemberCard, personRow } from "./member-card-helpers";
import { mock, p6Command } from "./p6-fixture";
const member = "mem_worker1", name = "opencode-worker a1b2c3";
async function current(request: APIRequestContext) { const snapshot = await (await request.get(`${mock}/test/snapshot`)).json(); return snapshot.members.find((m: {
    id: string;
}) => m.id === member); }
async function load(page: Page) { await openPaired(page); await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected"); if (page.viewportSize()!.width < 640)
    await page.getByRole("button", { name: "Members", exact: true }).click(); }
const fact = (page: Page, card: ReturnType<typeof personRow>, label: string) => card.locator(".fact").filter({ has: page.locator("dt", { hasText: new RegExp(`^${label}$`) }) });
test.beforeEach(async ({ request }) => { await request.post(`${mock}/test/reset`); await request.post(`${mock}/test/seed-demo`); });
test.afterEach(async ({ request }) => { await request.post(`${mock}/test/reset`); });
test("P6 R-27/R-36: confirmed model wins over connector runtime and a pending request", async ({ page, request }) => {
    const pending = { ...p6Command("change_model", { model: "requested/model", effort: "low" }), member_id: member };
    await page.route(url => url.pathname.endsWith("/api/v1/workers/open-commands"), route => route.fulfill({ json: { items: [{ command: pending, member_name: name }], has_more: false } }));
    const record = await current(request);
    await request.post(`${mock}/test/worker`, { data: { member_id: member, worker: { ...record.worker, model: "confirmed/model", effort: "high" }, runtime: { ...record.runtime, model: { id: "connector/stale-model", effort: "low", historical: false, source: "fixture.report", observed_at: new Date().toISOString() } } } });
    await load(page);
    const card = await openMemberCard(page, personRow(page, name));
    await expect(fact(page, card, "Model")).toContainText("confirmed/model · high");
    await expect(fact(page, card, "Model")).not.toContainText("connector/stale-model");
    await expect(fact(page, card, "Model")).not.toContainText("requested/model");
    await expect(card.getByText("Model changes to requested/model · low after this turn", { exact: true })).toBeVisible();
    await request.post(`${mock}/test/worker`, { data: { member_id: member, worker: { ...record.worker, model: "confirmed/next-model", effort: null } } });
    await expect(fact(page, card, "Model")).toContainText("confirmed/next-model");
    await expect(fact(page, card, "Model")).not.toContainText("high");
});
test("AUTORESUME L-15/R-37: limits show each window without links and mark historical rows", async ({ page, request }) => {
    const now = new Date("2026-10-29T12:00:00Z");
    await page.clock.setFixedTime(now);
    const record = await current(request);
    const limits = [
        {bucket_id:"claude",bucket_label:null,slot:"primary",kind:"five_hour",window_minutes:300,used_percent:37,resets_at:new Date(now.getTime()+3600000).toISOString(),observed_at:new Date(now.getTime()-14*60000).toISOString(),source:"fixture.report",historical:false},
        {bucket_id:"claude",bucket_label:null,slot:"primary",kind:"weekly",window_minutes:10080,used_percent:12,resets_at:new Date(now.getTime()+86400000).toISOString(),observed_at:new Date(now.getTime()-16*60000).toISOString(),source:"fixture.report",historical:true}
    ];
    await request.post(`${mock}/test/worker`, { data: { member_id: member, worker: { ...record.worker, resumes_at:null, limits } } });
    await load(page);
    const card = await openMemberCard(page, personRow(page, name));
    // WU-3: one Usage fact, one block per window; a historical window greys its own block.
    const usage = fact(page, card, "Usage");
    const first = usage.getByRole("meter", {name:"5-hour limit",exact:true}), second = usage.getByRole("meter", {name:"Weekly limit",exact:true});
    await expect(first).toHaveAttribute("aria-valuetext", /^37% used, resets /);
    await expect(second).toHaveAttribute("aria-valuetext", /^12% used, resets /);
    await expect(first).toHaveAttribute("aria-valuenow", "37");
    await expect(second).toHaveAttribute("aria-valuenow", "12");
    // The fact itself reads as historical when any window is (WU-3); each block carries its own mark.
    const segment = (meter: typeof first) => meter.locator("xpath=ancestor::*[contains(@class,'member-usage-block')][1]");
    await expect(segment(second)).toHaveAttribute("data-historical", "true");
    await expect(segment(first)).not.toHaveAttribute("data-historical", "true");
    await expect(usage.locator("a")).toHaveCount(0);
});
for (const adapter of ["claude-stream-json", "codex-app-server", "copilot-acp", "opencode-service"] as const)
    test(`AUTORESUME L-15/R-37: empty limits names ${adapter}'s app`, async ({ page, request }) => {
        const record = await current(request), app = { "claude-stream-json": "Claude Code", "codex-app-server": "Codex", "copilot-acp": "Copilot", "opencode-service": "OpenCode" }[adapter];
        await request.post(`${mock}/test/worker`, { data: { member_id: member, worker: { ...record.worker, adapter, resumes_at:null, limits: [] } } });
        await load(page);
        const card = await openMemberCard(page, personRow(page, name));
        await expect(fact(page, card, "Limits")).toContainText(`not reported by ${app}`);
    });
for (const kind of ["clear", "compact"] as const)
    test(`P6 R-28/R-36: ${kind} context changes only on a new member document`, async ({ page, request }) => {
        const record = await current(request), now = new Date().toISOString();
        await request.post(`${mock}/test/worker`, { data: { member_id: member, worker: {...record.worker, state:"running", sub_state:"idle", ...(kind === "compact"?{adapter:"codex-app-server"}:{}), context:{used_tokens:80000,window_tokens:200000}}, runtime: { ...record.runtime, context: { used_tokens: 160000, window_tokens: 200000, historical: false, source: "fixture.report", observed_at: now } } } });
        await load(page);
        const row = personRow(page, name);
        let card = await openMemberCard(page, row);
        await expect(fact(page, card, "Context")).toContainText("40%");
        await closeMemberCard(page);
        await row.hover();
        await row.getByRole("button", { name: `Actions for ${name}`, exact: true }).click();
        const label = kind === "clear" ? "Clear conversation" : "Compact";
        await page.getByRole("menuitem", { name: label, exact: true }).click();
        // P7 D-R21/R-24 (Alice 2bc1352): Clear is offered for idle and uses its own confirmation.
        const dialog = page.getByRole("dialog", { name: kind === "clear" ? `Clear ${name}?` : `Compact ${name}'s conversation?`, exact: true });
        await dialog.getByRole("button", { name: kind === "clear" ? "Clear" : label, exact: true }).click();
        const { posts } = await (await request.get(`${mock}/test/worker-posts`)).json();
        expect(posts).toHaveLength(1);
        expect(posts[0]).toMatchObject({ member_id: member, kind, args: {} });
        await request.post(`${mock}/test/finish-command`, { data: { command_id: posts[0].command_id, state: "done" } });
        await expect(dialog).toHaveCount(0);
        card = await openMemberCard(page, row);
        await expect(fact(page, card, "Context")).toContainText("40%");
        await request.post(`${mock}/test/worker`, { data: { member_id: member, worker: {...record.worker, state:"running", sub_state:"idle", ...(kind === "compact"?{adapter:"codex-app-server"}:{}), context:{used_tokens:20000,window_tokens:200000}}, runtime: { ...record.runtime, context: { used_tokens: 160000, window_tokens: 200000, historical: false, source: "fixture.report", observed_at: new Date().toISOString() } } } });
        await expect(fact(page, card, "Context")).toContainText("10%");
        expect((await current(request)).id).toBe(member);
    });
for (const option of ["keep", "archive", "delete"] as const)
    test(`P6 R-31/R-46: Remove offers and admits reported ${option} with Keep as default`, async ({ page, request }) => {
        const { hosts } = await (await request.get(`${mock}/test/room/api/v1/hosts`)).json();
        hosts[0].report.adapters.find((a: {
            adapter: string;
        }) => a.adapter === "opencode-service").remove_options = ["keep", "archive", "delete"];
        await request.post(`${mock}/test/hosts`, { data: { hosts } });
        await load(page);
        const row = personRow(page, name);
        await row.hover();
        await row.getByRole("button", { name: `Actions for ${name}`, exact: true }).click();
        await page.getByRole("menuitem", { name: "Remove from room", exact: true }).click();
        const dialog = page.getByRole("dialog", { name: `Remove ${name} from the room?`, exact: true });
        const conversation = dialog.getByRole("combobox", { name: "Conversation", exact: true });
        await expect(conversation).toHaveValue("keep");
        await expect(conversation.locator("option")).toHaveText(["Keep", "Archive", "Delete"]);
        await expect(dialog.getByRole("button", { name: "Cancel", exact: true })).toBeFocused();
        await conversation.selectOption(option);
        await dialog.getByRole("button", { name: "Remove from room", exact: true }).click();
        await expect(row).toHaveCount(0);
        const { posts } = await (await request.get(`${mock}/test/worker-posts`)).json();
        expect(posts).toHaveLength(1);
        expect(posts[0]).toMatchObject({ member_id: member, kind: "remove", args: { conversation: option } });
        expect((await current(request)).membership).toBe("dismissed");
        const removalName = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
        await expect(page.locator('.worker-removals p[role="status"]').filter({ hasText: new RegExp(`^Removing ${removalName}… Waiting for the host · \\d+s$`) })).toBeVisible();
        // D-SM2 / C-9 / C-21: completion must not release an active BYOC remnant.
        const finished = await request.post(`${mock}/test/finish-command`, { data: { command_id: posts[0].command_id, state: "done" } });
        expect(finished.ok()).toBe(true);
        await expect(page.getByText(new RegExp(`^Removing ${removalName}(?:…|:)`))).toHaveCount(0);
        await expect(row).toHaveCount(0);
        expect(await current(request)).toMatchObject({ id: member, membership: "dismissed", control_mode: "managed" });
        await page.reload();
        await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
        if (page.viewportSize()!.width < 640)
            await page.getByRole("button", { name: "Members", exact: true }).click();
        // Verify a populated roster so absence cannot pass on an unopened drawer.
        await expect.poll(() => page.locator("#roster-panel .person").count()).toBeGreaterThan(0);
        await expect(row).toHaveCount(0);
        await expect(page.getByRole("button", { name: `Actions for ${name}`, exact: true })).toHaveCount(0);
        await expect(page.getByText(new RegExp(`^Removing ${removalName}(?:…|:)`))).toHaveCount(0);
        expect(await current(request)).toMatchObject({ id: member, membership: "dismissed", control_mode: "managed" });
    });

// R-36 at3327a0a: a managed host is the only context reporter.
for (const context of [null, {used_tokens:5000,window_tokens:null}]) test(`P6 R-36: managed context ${context === null ? "absent" : "unknown window"} never falls back to connector context`, async({page,request})=>{
 const record=await current(request);
 await request.post(`${mock}/test/worker`,{data:{member_id:member,worker:{...record.worker,context},runtime:{...record.runtime,context:{used_tokens:160000,window_tokens:200000,historical:false,source:"fixture.report",observed_at:new Date().toISOString()}}}});
 await load(page);const card=await openMemberCard(page,personRow(page,name));
 if(context===null)await expect(fact(page,card,"Context")).toHaveCount(0);
 else {await expect(fact(page,card,"Context")).toContainText("5k tokens");await expect(fact(page,card,"Context")).not.toContainText("80%");}
});
