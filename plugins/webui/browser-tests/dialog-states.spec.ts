import { expect, test, type Locator, type Page } from "./csp-test";
import { workerFixture, fixtureHost, openAddWorker, mock } from "./worker-fixture";
import AxeBuilder from "./axe";
import { expectLayoutBounds } from "./bounds";
// at These are caller cases; real-server
// acceptance requires the reviewed combined candidate and committed assets.
test.afterEach(async ({ request }) => { await request.post(`${mock}/test/reset`); });
const select = (dialog: Locator, name: string) => dialog.getByRole("combobox", { name, exact: true });
const field = (dialog: Locator, name: string) => dialog.getByRole("textbox", { name, exact: true });
type FirstFrame = {
    height: number;
    hasForm: boolean;
    html: string;
    controls: string[];
};
async function captureFirstFrame(page: Page) {
    // The dialog is a Base UI popup (role=dialog), not a showModal() call: record its first appearance in the document, before paint.
    await page.addInitScript(() => {
        const record = () => {
            const node = document.querySelector("[role=dialog][data-slot=dialog-content][data-open]");
            if (!node || (window as unknown as {firstWorker?: FirstFrame}).firstWorker) return;
            (window as unknown as {firstWorker: FirstFrame}).firstWorker = {
                html: node.outerHTML.slice(0, 400), height: (node as HTMLElement).offsetHeight, hasForm: !!node.querySelector("form"),
                controls: [...node.querySelectorAll("input,select,textarea,button")].map(n => n.getAttribute("name") || n.tagName)
            };
        };
        // The first frame the dialog can be painted in: read at the animation frame after it joins the document.
        new MutationObserver(() => { if (document.querySelector("[role=dialog][data-slot=dialog-content][data-open]")) requestAnimationFrame(record); }).observe(document, {childList: true, subtree: true});
    });
}
async function placeholder(dialog: Locator, names: string[], text: string) {
    for (const name of names) {
        await expect(select(dialog, name)).toBeVisible();
        await expect(select(dialog, name)).toBeDisabled();
        await expect(select(dialog, name).locator("option")).toHaveText([text]);
    }
}
const status = {
    failed: "Couldn't load the agent choices. Trying again…",
    no_host: "Managed agents are starting or not running. Check them in Settings.",
    many_hosts: "More than one agent manager found. Can't choose yet.",
    no_template: "No template uses an app on this machine."
};
const noApp = "No app for agents is installed here. Install Codex, Claude Code, OpenCode, Copilot or Antigravity, then try again.";
const builtInAdapters = {
    codex: "codex-app-server",
    claude: "claude-stream-json",
    opencode: "opencode-service",
    copilot: "copilot-acp",
    antigravity: "antigravity-acp"
};

test.describe("First-run app choices", () => {
    for (const mode of ["create", "add_existing"] as const) {
        for (const choices of ["no applied templates", "only Claude Code available", "all apps unavailable"] as const) {
            for (const theme of choices === "no applied templates" ? ["light"] as const : ["light", "dark"] as const) {
                const dialogName = mode === "create" ? "Create agent" : "Add existing conversation";

                test(`${dialogName} with ${choices} in ${theme}`, async ({ page }, info) => {
                    await page.emulateMedia({ colorScheme: theme });
                    if (info.project.name === "desktop") await page.setViewportSize({ width: 1440, height: 900 });
                    const hasBuiltIns = choices !== "no applied templates";
                    const hasAvailableApp = choices === "only Claude Code available";
                    const fixture = await workerFixture(page);
                    fixture.templates = hasBuiltIns ? Object.fromEntries(Object.entries(builtInAdapters).map(([name, adapter]) => [
                        name, { adapter, sandbox: "danger-full-access", approval_policy: "never" }
                    ])) : {};
                    const [host] = fixture.hosts;
                    const claudeReason = "Couldn't read Claude Code's models. Try again in a moment.";
                    const codexReason = "Codex isn't signed in. Sign in to Codex, then try again.";
                    const unavailable = (adapter: string, reason: string) => ({
                        adapter, available: false, unavailable_reason: reason,
                        capabilities: { compact: false, stop_task: false, change_model: false },
                        models: [], default_model: null, default_effort: null, remove_options: [], candidates: []
                    });
                    const adapters = choices === "all apps unavailable" ? [unavailable(builtInAdapters.claude, claudeReason)] : host.report.adapters;
                    const hostReport = { ...host, report: { ...host.report, adapters: [...adapters, unavailable(builtInAdapters.codex, codexReason)] } };
                    await page.route(url => url.pathname.endsWith("/api/v1/hosts"), route => route.fulfill({ json: { hosts: [hostReport] } }));
                    const registered = await page.request.post(`${mock}/test/hosts`, { data: { hosts: [hostReport] } });
                    expect(registered.ok()).toBe(true);

                    const dialog = await openAddWorker(page, mode);
                    const template = select(dialog, "Template");
                    const statusLine = dialog.getByRole("status");
                    const submit = dialog.getByRole("button", { name: mode === "create" ? "Create" : "Add", exact: true });
                    if (hasBuiltIns) {
                        await expect(statusLine).toBeEmpty();
                        await expect(template).toBeEnabled();
                        const options = template.locator("option");
                        const codexLabel = `codex · ${codexReason}`;
                        await expect(options).toHaveText(hasAvailableApp
                            ? ["claude", codexLabel]
                            : ["Choose a template", codexLabel, `claude · ${claudeReason}`]);
                        await expect(template.locator('option[value="codex"]')).toHaveJSProperty("disabled", true);
                        await expect(template.locator('option[value="claude"]')).toHaveJSProperty("disabled", !hasAvailableApp);
                        await expect(template).toHaveValue(hasAvailableApp ? "claude" : "");
                        if (!hasAvailableApp) {
                            await expect(template.locator("option:checked")).toHaveJSProperty("disabled", true);
                            await expect(dialog.getByText("App: Unavailable", { exact: true })).toBeVisible();
                            await placeholder(dialog, mode === "create" ? ["Model", "Effort", "Auto-compact"] : ["Conversation", "Auto-compact"], "Unavailable");
                            await expect(submit).toBeDisabled();
                        } else {
                            await expect(dialog.getByText("App: Claude Code", { exact: true })).toBeVisible();
                        }
                        const choicesRegion = dialog.getByRole("region", { name: "Agent choices", exact: true });
                        await expect(template).toBeInViewport({ ratio: 1 });
                        expect(await choicesRegion.evaluate(element => element.scrollTop), "Choices opens at the top").toBe(0);
                    } else {
                        await expect(statusLine).toHaveText(noApp);
                        await expect(statusLine).toBeVisible();
                        await expect(submit).toBeDisabled();
                        if (page.viewportSize()!.width === 390) {
                            await dialog.evaluate(element => Promise.all(element.getAnimations().map(animation => animation.finished.catch(() => undefined))));
                            const choicesRegion = dialog.getByRole("region", { name: "Agent choices", exact: true });
                            await expect(choicesRegion.getByRole("status")).toHaveText(noApp);
                            const geometry = await statusLine.evaluate(element => ({
                                horizontalOverflow: element.scrollWidth - element.clientWidth,
                                verticalOverflow: element.scrollHeight - element.clientHeight,
                                height: element.clientHeight,
                                lineHeight: Number.parseFloat(getComputedStyle(element).lineHeight)
                            }));
                            expect(geometry.horizontalOverflow, "blocking status fits without ellipsis").toBeLessThanOrEqual(1);
                            expect(geometry.verticalOverflow, "all status lines fit").toBeLessThanOrEqual(1);
                            expect(geometry.height, "blocking status wraps").toBeGreaterThan(geometry.lineHeight);
                            expect(await choicesRegion.evaluate(element => element.scrollTop), "Choices opens at the top").toBe(0);
                            const regionBox = (await choicesRegion.boundingBox())!;
                            const statusBox = (await statusLine.boundingBox())!;
                            const templateBox = (await template.boundingBox())!;
                            expect(statusBox.y, "blocking status starts inside Choices").toBeGreaterThanOrEqual(regionBox.y - 1);
                            expect(statusBox.y + statusBox.height, "blocking status is fully visible without scrolling").toBeLessThanOrEqual(regionBox.y + regionBox.height + 1);
                            expect(statusBox.y + statusBox.height, "blocking status precedes Template").toBeLessThanOrEqual(templateBox.y + 1);
                        }
                    }

                    const scope = ".add-agent[role=dialog][data-open]";
                    await expect(page.locator(scope)).toHaveCount(1);
                    await dialog.evaluate(element => Promise.all(element.getAnimations().map(animation => animation.finished.catch(() => undefined))));
                    await expectLayoutBounds(page, info, info.title, scope);
                    const scan = await new AxeBuilder({ page }).include(scope).options({ resultTypes: ["violations"] }).analyze();
                    expect(scan.violations).toEqual([]);
                    if (hasBuiltIns) await info.attach("dialog", { body: await page.screenshot(), contentType: "image/png" });
                    expect(fixture.posts).toHaveLength(0);
                });
            }
        }
    }
});

for (const mode of ["create", "add_existing"] as const) {
    for (const state of ["ready", "failed", "no_host", "many_hosts", "no_template"] as const) {
        test(`${mode} keeps its form, draft and geometry from loading to ${state}`, async ({ page }) => {
            if (state === "ready")
                await page.setViewportSize(page.viewportSize()!.width < 640 ? { width: 390, height: 844 } : { width: 1280, height: 800 });
            else {
                test.skip(page.viewportSize()!.width < 640, "error-state geometry is specified at desktop width");
                await page.setViewportSize({ width: 1280, height: 800 });
            }
            const fixture = await workerFixture(page);
            if (state === "no_host")
                fixture.hosts = [];
            if (state === "many_hosts")
                fixture.hosts = [fixtureHost(), fixtureHost("svc_00000000000000000000000002")];
            if (state === "no_template")
                fixture.templates = { other: { adapter: "codex-app-server" } };
            let release!: () => void;
            const gate = new Promise<void>(resolve => { release = resolve; });
            const reads: string[] = [];
            await page.route(url => /\/api\/v1\/(hosts|config)$/.test(url.pathname), async (route) => {
                reads.push(new URL(route.request().url()).pathname.split("/").at(-1)!);
                await gate;
                if (state === "failed" && new URL(route.request().url()).pathname.endsWith("/config"))
                    await route.fulfill({ status: 503, json: { error: { code: "unavailable", message: "injected config read failure" } } });
                else
                    await route.fallback();
            });
            await captureFirstFrame(page);
            try {
                const dialog = await openAddWorker(page, mode);
                const first = await page.evaluate(() => (window as unknown as {
                    firstWorker: FirstFrame;
                }).firstWorker);
                expect(first.hasForm, first.html).toBe(true);
                expect(first.controls.length).toBeGreaterThan(0);
                // Both reads must be sent even when neither has answered.
                await expect.poll(() => new Set(reads).size).toBe(2);
                const names = mode === "create" ? ["Template", "Model", "Effort"] : ["Template", "Conversation"];
                await placeholder(dialog, names, "Loading…");
                await expect(dialog.getByText("App: Loading…", { exact: true })).toBeVisible();
                await expect(dialog.getByRole("status")).toHaveText("");
                if (mode === "create") {
                    await expect(field(dialog, "Folder")).toBeDisabled();
                    await expect(field(dialog, "Folder")).toHaveValue("");
                }
                for (const name of ["Name", "Description"]) {
                    await expect(field(dialog, name)).toBeEnabled();
                    await field(dialog, name).fill(`Kept ${name}`);
                }
                const submit = dialog.getByRole("button", { name: mode === "create" ? "Create" : "Add", exact: true });
                await expect(submit).toBeDisabled();
                // The standing Create first-frame geometry is also checked before any read resolves.
                await dialog.evaluate(el => Promise.all(el.getAnimations().map(a => a.finished.catch(() => {}))));
                const loadingHeight = (await dialog.boundingBox())!.height;
                if (mode === "create")
                    expect(Math.abs(loadingHeight - first.height)).toBeLessThanOrEqual(2);
                await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveCount(0);
                const loadingPositions = {name:(await field(dialog, "Name").boundingBox())!.y, submit:(await submit.boundingBox())!.y, top:(await dialog.boundingBox())!.y};
                release();
                if (state === "ready") {
                    await expect(select(dialog, "Template")).toHaveValue("first");
                    await expect(dialog.getByRole("status")).toHaveText("");
                    if (mode === "create")
                        await expect(submit).toBeEnabled();
                    else {
                        await expect(select(dialog, "Conversation")).toBeEnabled();
                        await expect(submit).toBeDisabled();
                    }
                }
                else {
                    await placeholder(dialog, names, "Unavailable");
                    await expect(dialog.getByText("App: Unavailable", { exact: true })).toBeVisible();
                    await expect(dialog.getByRole("status")).toHaveText(status[state]);
                    await expect(submit).toBeDisabled();
                }
                for (const name of ["Name", "Description"])
                    await expect(field(dialog, name)).toHaveValue(`Kept ${name}`);
                if (state === "ready") {
                    await expect(dialog.getByRole("alert").filter({hasText:/\S/})).toHaveCount(0);
                    if (mode === "add_existing") {
                        const readyPositions = {name:(await field(dialog, "Name").boundingBox())!.y, submit:(await submit.boundingBox())!.y, top:(await dialog.boundingBox())!.y};
                        for (const key of ["name", "submit", "top"] as const) expect(Math.abs(readyPositions[key] - loadingPositions[key])).toBeLessThanOrEqual(1);
                    }
                }
                expect(Math.abs((await dialog.boundingBox())!.height - (mode === "create" ? first.height : loadingHeight))).toBeLessThanOrEqual(2);
                expect(fixture.posts).toHaveLength(0);
            }
            finally {
                release();
            }
        });
    }
    test(`${mode} retries both reads after failed/no-host states and stops after closing`, async ({ page }) => {
        const fixture = await workerFixture(page);
        fixture.hosts = [];
        let failed = true;
        const counts = { hosts: 0, config: 0 };
        await page.route(url => /\/api\/v1\/(hosts|config)$/.test(url.pathname), async (route) => {
            const key = new URL(route.request().url()).pathname.endsWith("/hosts") ? "hosts" : "config";
            counts[key]++;
            if (failed && key === "config")
                await route.abort("failed");
            else
                await route.fallback();
        });
        const dialog = await openAddWorker(page, mode);
        await expect(dialog.getByRole("status")).toHaveText(status.failed);
        await field(dialog, "Name").fill("Retained retry name");
        const before = { ...counts };
        failed = false;
        await expect(dialog.getByRole("status")).toHaveText(status.no_host, { timeout: 8000 });
        expect(counts.hosts).toBeGreaterThan(before.hosts);
        expect(counts.config).toBeGreaterThan(before.config);
        const noHost = { ...counts };
        fixture.hosts = [fixtureHost()];
        await expect(select(dialog, "Template")).toHaveValue("first", { timeout: 8000 });
        expect(counts.hosts).toBeGreaterThan(noHost.hosts);
        expect(counts.config).toBeGreaterThan(noHost.config);
        await expect(field(dialog, "Name")).toHaveValue("Retained retry name");
        await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
        const closed = { ...counts };
        await page.waitForTimeout(5500);
        expect(counts).toEqual(closed);
        expect(fixture.posts).toHaveLength(0);
    });
}
for (const state of ["many_hosts", "no_template"] as const)
    test(`${state} does not poll`, async ({ page }) => {
        const fixture = await workerFixture(page);
        if (state === "many_hosts")
            fixture.hosts = [fixtureHost(), fixtureHost("svc_00000000000000000000000002")];
        else
            fixture.templates = { other: { adapter: "codex-app-server" } };
        const reads: string[] = [];
        page.on("request", request => { if (/\/api\/v1\/(hosts|config)$/.test(new URL(request.url()).pathname))
            reads.push(request.url()); });
        const dialog = await openAddWorker(page);
        await expect(dialog.getByRole("status")).toHaveText(status[state]);
        const before = reads.length;
        await page.waitForTimeout(5500);
        expect(reads).toHaveLength(before);
        expect(fixture.posts).toHaveLength(0);
    });
test("Add existing with no candidates keeps a disabled Conversation row", async ({ page }) => {
    const fixture = await workerFixture(page);
    fixture.hosts[0].report.adapters[0].candidates = [];
    const dialog = await openAddWorker(page, "add_existing");
    await expect(select(dialog, "Template")).toHaveValue("first");
    await placeholder(dialog, ["Conversation"], "No conversations to add");
    await field(dialog, "Name").fill("No conversation");
    await expect(dialog.getByRole("button", { name: "Add", exact: true })).toBeDisabled();
    expect(fixture.posts).toHaveLength(0);
});
test("a closed dialog's late choices cannot replace a reopened form", async ({ page }) => {
    const fixture = await workerFixture(page);
    // Complete the page's initial reads before isolating this dialog read.
    const initial = await openAddWorker(page);
    await initial.getByRole("button", { name: "Cancel", exact: true }).click();
    let release!: () => void, delivered!: () => void;
    const held = new Promise<void>(resolve => { release = resolve; }), delivery = new Promise<void>(resolve => { delivered = resolve; });
    let reads = 0;
    await page.route(url => url.pathname.endsWith("/api/v1/hosts"), async (route) => {
        if (++reads === 1) {
            await held;
            try {
                return await route.fulfill({ json: { hosts: [] } });
            }
            finally {
                delivered();
            }
        }
        return route.fallback();
    });
    try {
        await page.getByRole("button", { name: "Add agent", exact: true }).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();
        let dialog = page.getByRole("dialog", { name: "Create agent", exact: true });
        await expect(select(dialog, "Template").locator("option")).toHaveText(["Loading…"]);
        await dialog.getByRole("button", { name: "Cancel", exact: true }).click();
        await expect(dialog).toHaveCount(0);
        await page.getByRole("button", { name: "Add agent", exact: true }).click();await page.getByRole("menuitem", {name:"Create agent", exact:true}).click();
        dialog = page.getByRole("dialog", { name: "Create agent", exact: true });
        // Host reads are shared and serialized now. The reopened form keeps
        // its own draft while the closed form's read and its queued refresh
        // finish, rather than starting an independent request.
        await expect(select(dialog, "Template").locator("option")).toHaveText(["Loading…"]);
        await field(dialog, "Name").fill("Replacement draft");
        release();
        await delivery;
        await expect(select(dialog, "Template")).toHaveValue("first");
        await expect(select(dialog, "Template").locator("option")).toHaveText(["first", "second"]);
        await expect(field(dialog, "Name")).toHaveValue("Replacement draft");
        expect(fixture.posts).toHaveLength(0);
    }
    finally {
        release();
    }
});

// Forms reopen as fresh instances, unlike
// stateless reversing menus/lists. Record the interruption in the page so
// Playwright actionability does not wait for the close to finish first.
test("a Create dialog reopened mid-close starts fresh with open motion", async ({page}) => {
    await page.emulateMedia({reducedMotion: "no-preference"});
    await workerFixture(page);
    const dialog = await openAddWorker(page);
    await dialog.evaluate(el => Promise.all(el.getAnimations().map(a => a.finished.catch(() => {}))));
    await field(dialog, "Name").fill("Discard this closing form");
    await field(dialog, "Description").fill("Discard this draft");
    await dialog.evaluate(el => {(window as any).__popoverMotionOldForm = el;});
    await page.keyboard.press("Escape");
    const interrupted = await page.evaluate(() => new Promise<number>((resolve, reject) => {
        const old = (window as any).__popoverMotionOldForm as HTMLElement;
        const timer = setTimeout(() => reject(new Error("no mid-close form frame")), 1000);
        const tick = () => {
            const opacity = Number(getComputedStyle(old).opacity);
            if (old.isConnected && opacity > 0 && opacity < 1) {
                clearTimeout(timer);
                const observer = new MutationObserver(() => {
                    const option = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find(el => el.textContent?.trim() === "Create agent");
                    if (option) {observer.disconnect(); option.click();}
                });
                observer.observe(document.body, {childList:true, subtree:true});
                const add = [...document.querySelectorAll<HTMLButtonElement>("button")].find(el => el.getAttribute("aria-label") === "Add agent" || el.textContent?.trim() === "Add agent");
                if (!add) {observer.disconnect(); reject(new Error("Add agent trigger missing")); return;}
                const motion = {frames: [] as number[], durations: [] as number[], done: false};
                (window as any).__popoverMotionFreshMotion = motion;
                const began = performance.now();
                const sample = () => {
                    const fresh = [...document.querySelectorAll<HTMLElement>('[role="dialog"].add-agent')].find(el => el !== old);
                    if (fresh) {
                        motion.frames.push(Number(getComputedStyle(fresh).opacity));
                        for (const a of fresh.getAnimations()) motion.durations.push(Number(a.effect?.getComputedTiming().duration));
                    }
                    if (performance.now() - began < 500) requestAnimationFrame(sample); else motion.done = true;
                };
                requestAnimationFrame(sample);
                add.click(); resolve(opacity);
            } else requestAnimationFrame(tick);
        };
        requestAnimationFrame(tick);
    }));
    expect(interrupted).toBeGreaterThan(0); expect(interrupted).toBeLessThan(1);
    await expect(dialog).toHaveCount(1);
    await expect(field(dialog, "Name")).toHaveValue("");
    await expect(field(dialog, "Description")).toHaveValue("");
    expect(await dialog.evaluate(el => el !== (window as any).__popoverMotionOldForm && !(window as any).__popoverMotionOldForm.isConnected)).toBe(true);
    await expect.poll(() => page.evaluate(() => (window as any).__popoverMotionFreshMotion.done)).toBe(true);
    const motion = await page.evaluate(() => (window as any).__popoverMotionFreshMotion as {frames:number[];durations:number[]});
    expect(motion.frames.filter(opacity => opacity > 0 && opacity < 1).length, "fresh open paints multiple intermediate frames").toBeGreaterThan(1);
    expect(motion.durations.length).toBeGreaterThan(0);
    for (const duration of motion.durations) expect(duration).toBe(180);
    await page.keyboard.press("Escape");
    await expect(dialog).toHaveCount(0);
});
