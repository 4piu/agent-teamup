import {settleSeen} from "./seen-helpers";
import {watchCatalogMailbox} from "./catalog-mailbox";
import {dialog, expectChannelSettled, prepareWorkerCard, seedCatalogRoom, settleOpening, settleScroll, surfaces, useMock} from "./catalog-surfaces";
import {expect, test, type Locator, type Page, type TestInfo} from "@playwright/test";
import {mkdirSync, readdirSync, readFileSync, writeFileSync} from "node:fs";
import {openPaired} from "./auth-helpers";
import {runDetectors, detectorNames, type Finding} from "./detectors";

// The catalog (UI-7 §7.3): every surface x state on the `real` seed, at desktop 1440 and phone 390, in dark and light. For
// each it runs the detectors, saves a screenshot, and compares the dark one with its committed baseline. At the end it writes
// contact sheets and one detector report, so a review looks at the sheets and the report, not hundreds of files.
// Run it with `npm run test:browser:catalog` (its own port, 4188; TEAMUP_MOCK_PORT changes only the port).

const port = Number(process.env.TEAMUP_MOCK_PORT ?? 4188);
const mock = `http://127.0.0.1:${port}`;
useMock(mock);
const out = process.env.TEAMUP_BROWSER_OUTPUT_DIR ? `${process.env.TEAMUP_BROWSER_OUTPUT_DIR}/catalog` : "test-results/catalog";
const themes = ["dark", "light"] as const;
const worker = "opencode-worker a1b2c3";


test.beforeEach(async ({page, request}) => seedCatalogRoom(page, request));

const safe = (value: string) => value.replace(/[^a-z0-9-]+/gi, "-");
for (const surface of surfaces) for (const theme of themes) {
  test(`${surface.id} ${theme}`, async ({page}, info: TestInfo) => {
    if (surface.id === "member-card-worker") await prepareWorkerCard(page);
    const settleMailbox = watchCatalogMailbox(page);
    await openPaired(page);
    await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
    await page.evaluate((value) => { document.documentElement.dataset.theme = value; }, theme);
    if (surface.id === "dialog-new-channel") await page.evaluate(() => {
      const events: unknown[] = [];
      (window as Window & {catalogFocus?: unknown[]}).catalogFocus = events;
      document.addEventListener("focusin", event => {
        const target = event.target as HTMLElement;
        events.push({tag: target.tagName, label: target.getAttribute("aria-label"), id: target.id,
          text: target.textContent?.slice(0, 80), visible: target.matches(":focus-visible")});
      });
    });
    await settleOpening(page);
    await surface.open(page);
    // W-1: a scene that opens a channel itself takes its picture only after that opening has settled too.
    await settleOpening(page, true);
    if (surface.id === "member-card-worker") {
      // L-15: this scene shows the same two usage windows through worker.limits.
      const profile = page.locator(".member-card, .member-sheet");
      await expect(profile.getByRole("meter", {name: "5-hour limit", exact: true})).toHaveAttribute("aria-valuenow", "42");
      await expect(profile.getByRole("meter", {name: "Weekly limit", exact: true})).toHaveAttribute("aria-valuenow", "71");
    }
    await settleSeen(page);
    await settleMailbox(info);
    await page.waitForTimeout(250);
    await settleScroll(page);
    let findings: Finding[] | undefined;
    if (surface.id === "settings-access") {
      // Axe uses timers too: finish its unchanged checks before pausing capture time.
      findings = await runDetectors(page, surface.scope ?? "body");
      // Only after mailbox timers settle, trigger Access's normal 10s refresh at
      // a deterministic instant and capture two elapsed seconds after its reply.
      const refreshed = page.waitForResponse(response => new URL(response.url()).pathname.endsWith("/pairing-code") && response.ok());
      await page.clock.pauseAt(new Date("2026-10-12T12:30:30Z"));
      await refreshed;
      await expect(page.locator(".pairing-code-expiry")).toHaveText("Expires in 10:00");
      await page.clock.runFor(2000);
      await expect(page.locator(".pairing-code-expiry")).toHaveText("Expires in 9:58");
    }
    if (surface.id === "dialog-new-channel") {
      await expect(dialog(page, "New channel").getByRole("button", {name: "Close", exact: true})).toBeFocused();
      await info.attach("catalog-dialog-focus", {body: JSON.stringify(await page.evaluate(() => {
        const active = document.activeElement as HTMLElement;
        return {tag: active.tagName, label: active.getAttribute("aria-label"), id: active.id,
          visible: active.matches(":focus-visible"), insideDialog: Boolean(active.closest("dialog[open]")),
          events: (window as Window & {catalogFocus?: unknown[]}).catalogFocus};
      })), contentType: "application/json"});
    }
    if (surface.id === "roster") await info.attach("mailbox-calls", {
      body: JSON.stringify(await (await page.request.get(`${mock}/test/mailbox-calls`)).json()), contentType: "application/json"
    });
    if (surface.id === "emoji-picker" && page.viewportSize()!.width === 1440 && page.viewportSize()!.height === 900) {
      // W5-T9/W5-9: collision handling must keep the picker in its message column.
      const picker = page.getByRole("dialog", {name: "Reactions", exact: true});
      const pane = (await page.locator("#message-scroller").boundingBox())!;
      const box = (await picker.boundingBox())!;
      await info.attach("W5-T9-geometry", {body: JSON.stringify({pane, picker: box}), contentType: "application/json"});
      expect(box.x, "W5-T9: picker left stays inside message pane").toBeGreaterThanOrEqual(pane.x);
      expect(box.x + box.width, "W5-T9: picker right stays inside message pane").toBeLessThanOrEqual(pane.x + pane.width);
      await expect(picker).toBeInViewport({ratio: 1});
    }
    const tag = `${info.project.name}-${theme}-${surface.id}`;
    if (surface.openedMessage) {
      await expectChannelSettled(page, surface.openedMessage);
      await info.attach("catalog-channel-settled", {body: JSON.stringify(await page.evaluate(() => ({
        focusedMessage: document.activeElement?.closest("[data-message-id]")?.getAttribute("data-message-id"),
        nextUnread: document.querySelector(".next-unread")?.textContent,
        channel: document.querySelector("#messages-heading")?.textContent
      }))), contentType: "application/json"});
    }
    mkdirSync(`${out}/shots`, {recursive: true});
    mkdirSync(`${out}/findings`, {recursive: true});
    await page.screenshot({path: `${out}/shots/${tag}.png`});
    findings ??= await runDetectors(page, surface.scope ?? "body");
    writeFileSync(`${out}/findings/${tag}.json`, JSON.stringify({surface: surface.id, project: info.project.name, theme, findings}, null, 1));
    if (theme === "dark") {
      try {
        await expect(page).toHaveScreenshot(`${surface.id}.png`);
      } finally {
        // C-1: retain the settled assertion state even for a new reference on
        // the runner's read-only checkout. The screenshot oracle stays above.
        mkdirSync(`${out}/references/${info.project.name}`, {recursive: true});
        await page.screenshot({path: `${out}/references/${info.project.name}/${surface.id}.png`, animations: "disabled", caret: "hide"});
      }
    }
  });
}

// ---- The contact sheets and the detector report: written once, after every surface ---------------------------------------

const sheetSize = 6;
const heading = (text: string) => text.replace(/-/g, " ");
const dataURI = (path: string) => `data:image/png;base64,${readFileSync(path).toString("base64")}`;

// Reporting is a project teardown task, not a product acceptance case.
test.afterAll(async ({browser}, info) => {
  test.setTimeout(180_000);
  const page = await browser.newPage();
  try {
    const shots = readdirSync(`${out}/shots`).filter((name) => name.startsWith(`${info.project.name}-`)).sort();
    mkdirSync(`${out}/sheets`, {recursive: true});
    for (const theme of themes) {
      const names = shots.filter((name) => name.startsWith(`${info.project.name}-${theme}-`));
      for (let start = 0, sheet = 1; start < names.length; start += sheetSize, sheet++) {
        const group = names.slice(start, start + sheetSize);
        const columns = info.project.name.startsWith("phone") ? 6 : 3;
        const html = `<!doctype html><meta charset="utf-8"><style>body{margin:0;padding:12px;background:#222;color:#eee;font:14px sans-serif}
          .grid{display:grid;grid-template-columns:repeat(${columns},minmax(0,1fr));gap:12px}figure{margin:0}figcaption{padding:4px 0}img{width:100%;display:block;border:1px solid #555}</style>
          <h1 style="font-size:16px;margin:0 0 8px">${info.project.name} · ${theme} · sheet ${sheet}</h1><div class="grid">${group.map((name) => `<figure><figcaption>${heading(name.replace(`${info.project.name}-${theme}-`, "").replace(".png", ""))}</figcaption><img src="${dataURI(`${out}/shots/${name}`)}"></figure>`).join("")}</div>`;
        await page.setViewportSize({width: info.project.name.startsWith("phone") ? 2400 : 1800, height: 800});
        await page.setContent(html);
        await page.screenshot({path: `${out}/sheets/${info.project.name}-${theme}-${String(sheet).padStart(2, "0")}.png`, fullPage: true});
      }
    }
    // The detector report: every finding, by surface, with a count per detector.
    const reports = readdirSync(`${out}/findings`).filter((name) => name.startsWith(`${info.project.name}-`)).sort()
      .map((name) => JSON.parse(readFileSync(`${out}/findings/${name}`, "utf8")) as {surface: string; project: string; theme: string; findings: Finding[]});
    const lines = [`# Detector report: ${info.project.name}`, ""];
    const totals = Object.fromEntries(detectorNames.map((name) => [name, 0])) as Record<string, number>;
    for (const report of reports) for (const finding of report.findings) totals[finding.detector]++;
    lines.push("| detector | findings |", "|---|---|", ...detectorNames.map((name) => `| ${name} | ${totals[name]} |`), "");
    for (const report of reports.filter((item) => item.findings.length > 0)) {
      lines.push(`## ${report.surface} (${report.theme})`, "");
      const seen = new Set<string>();
      for (const finding of report.findings) {
        const line = `- **${finding.detector}** \`${finding.selector}\` ${finding.text ? `"${finding.text}" ` : ""}: ${finding.note}`;
        if (!seen.has(line)) { seen.add(line); lines.push(line); }
      }
      lines.push("");
    }
    writeFileSync(`${out}/report-${info.project.name}.md`, lines.join("\n"));
    writeFileSync(`${out}/report-${info.project.name}.json`, JSON.stringify({totals, surfaces: reports.map((report) => ({surface: report.surface, theme: report.theme, count: report.findings.length}))}, null, 1));
  } finally {
    await page.close();
  }
});
