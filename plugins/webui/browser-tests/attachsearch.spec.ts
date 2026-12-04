import {openPhoneSearch} from "./phone-controls";
// AT-165 ATTACHSEARCH A-1 (mock-server arm): Search finds messages by their
// files' names and shows a files line. Oracles: spec AS-1, AS-2, AS-3, AS-5.
// Matching semantics themselves are proven by the real-core chat tests (U-2).
import {openPaired} from "./auth-helpers";
import {expect, test, type Page} from "./csp-test";
import {p5Receipt} from "./p5-receipt-fixture";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const panel = (page: Page) => page.getByRole("dialog", {name: "Search messages", exact: true});
const field = (page: Page) => page.getByRole("combobox", {name: "Search messages"});
const results = (page: Page) => panel(page).locator(".search-result");
const row = (page: Page, text: string) => results(page).filter({hasText: text});

let seq = 0;
function file(message: string, name: string, removed = false) {
  const id = `att_${String(++seq).padStart(26, "0").replace(/0/g, "a")}`;
  return {id, file_name: name, media_type: "application/octet-stream", size_bytes: 10, sha256: "c".repeat(64), removed, message_id: message, channel_id: "chn_global", sender_member_id: "mem_codex", created_at: "2026-10-13T12:00:00Z", accepted_sequence: 0};
}
function message(n: number, text: string, names: Array<string | [string, boolean]>, channel = "chn_global") {
  const id = `msg_as_${n}`;
  return {id, accepted_sequence: n, sender_member_id: "mem_codex", channel_id: channel, recipient_member_ids: ["human_self"], priority: "normal", reply_to_message_id: null,
    content: {format: "text/plain", text}, created_at: "2026-10-13T12:00:00Z", read_state: [p5Receipt("human_self")],
    attachments: names.map(name => Array.isArray(name) ? file(id, name[0], name[1]) : file(id, name))};
}
const long = `${"verylongreportname".repeat(11)}.pdf`; // about 200 characters
const lateName = `file-name-start-${"context-".repeat(20)}final-${"tail-".repeat(20)}report.pdf`;
const firstFocusName = `first-file-start-${"context-".repeat(20)}focusmatch-${"tail-".repeat(20)}.dat`;
const secondFocusName = `second-file-start-${"context-".repeat(20)}focusmatch-${"tail-".repeat(20)}.dat`;

test.beforeEach(async ({page, request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
  const snapshot = await (await request.get(`${mock}/test/snapshot`)).json();
  const history = [
    message(1, "quarterly numbers", ["Q3 report.pdf"]),
    message(2, "see attached", ["Résumé final.docx"]),
    message(3, "budget", ["Q3 report.pdf", "notes.v2.tar.gz"]),
    message(4, "", ["report-a.txt"]),
    message(5, "four files", ["report-1.txt", "report-2.txt", "report-3.txt", "report-4.txt"]),
    message(6, "removed one", [["old report.pdf", true]], "chn_webui"),
    message(7, "no files at all report", []),
    message(8, "long name", [long, lateName]),
    message(9, "two late file matches", [firstFocusName, secondFocusName]),
  ];
  await request.post(`${mock}/test/mailbox`, {data: {history, inbox: {messages: [], has_more: false, unseen_total: 0, unseen_urgent: 0, next_after_sequence: 0}}});
  await request.post(`${mock}/test/snapshot`, {data: {...snapshot, through_sequence: 9}});
  await openPaired(page);
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

async function search(page: Page, text: string) {
  await openPhoneSearch(page);
  await field(page).click();
  await openPhoneSearch(page);
  await field(page).fill(text);
  await openPhoneSearch(page);
  await field(page).press("Enter");
  await expect(panel(page).locator(".search-results")).toHaveAttribute("data-stale", "false");
}

const filesLine = (r: ReturnType<typeof row>) => r.locator('[title*="."]').filter({has: r.page().locator("mark")});

test("a file-name word finds the messages and each row shows its marked names (AS-1, AS-3, AS-5)", async ({page}) => {
  await search(page, "report");
  await expect(results(page)).toHaveCount(7); // 1,3,4,5,6 and 8 by name; 7 by text
  await expect(results(page).first()).toContainText("long name"); // message 8 is the newest matching message
  const one = row(page, "quarterly numbers");
  await expect(one).toContainText("Q3 report.pdf");
  await expect(one.locator("mark")).toHaveText(["report"]); // excerpt has no marks: text did not match
  await expect(filesLine(one)).toHaveAttribute("title", "Q3 report.pdf");
  expect((await filesLine(one).textContent())!.startsWith("Q3 ")).toBe(true);
  await expect(row(page, "no files at all")).not.toContainText(".pdf");
  await expect(filesLine(row(page, "no files at all"))).toHaveCount(0);
  // A removed file's name is still searchable (CO-18).
  await expect(row(page, "removed one")).toContainText("old report.pdf");
});

test("accents fold, phrases and trailing-star prefixes match names, text and names combine (AS-1)", async ({page}) => {
  await search(page, "resume");
  await expect(results(page)).toHaveCount(1);
  await expect(results(page).first().locator("mark")).toHaveText(["Résumé"]);
  await search(page, "budget pdf");
  await expect(results(page)).toHaveCount(1);
  await expect(results(page).first().locator("mark")).toHaveText(["budget", "pdf"]);
  await expect(results(page).first()).not.toContainText("notes.v2.tar.gz"); // the unmatched second file is not listed
  await expect(filesLine(results(page).first())).toHaveAttribute("title", "Q3 report.pdf");
  await search(page, "report.pdf");
  await expect(results(page).locator("mark").first()).toHaveText("report.pdf");
  await search(page, "gz");
  await expect(results(page)).toHaveCount(1);
});

test("an empty text shows the files line in place of the excerpt, named by the first matched file (AS-5)", async ({page}) => {
  await search(page, "report-a");
  const only = results(page).first();
  await expect(results(page)).toHaveCount(1);
  await expect(only).not.toContainText("No excerpt for this result");
  await expect(only.locator(".search-excerpt")).toHaveCount(0);
  await expect(only).toContainText("report-a.txt");
  await expect(only.getByRole("button").first()).toHaveAccessibleName(/: report-a\.txt$/);
});

test("more than three matching names list three and the count, the title lists all (layout sheet)", async ({page}) => {
  await search(page, "report");
  const r = row(page, "four files");
  await expect(r).toContainText("report-1.txt, report-2.txt, report-3.txt and 1 more");
  await expect(r).not.toContainText("report-4.txt");
  await expect(filesLine(r)).toHaveAttribute("title", "report-1.txt, report-2.txt, report-3.txt, report-4.txt");
});

test("the files line is one ellipsized line at phone width (layout sheet)", async ({page}) => {
  await page.setViewportSize({width: 360, height: 800});
  await search(page, "verylongreportname*");
  const line = filesLine(results(page).first());
  const labels = line.locator(".search-file-labels");
  await expect(line).toHaveCount(1);
  const box = (await labels.boundingBox())!;
  expect(box.height).toBeLessThan(30);
  expect(await panel(page).evaluate(element => element.scrollWidth - element.clientWidth)).toBeLessThanOrEqual(1);
  expect(await labels.evaluate(element => element.scrollWidth > element.clientWidth)).toBe(true);
});

test("a long file name brings a late match into view with an unclipped mark", async ({page}) => {
  await search(page, "final");
  const line = filesLine(row(page, "long name"));
  const labels = line.locator(".search-file-labels");
  await expect(results(page)).toHaveCount(2); // message 2 matches "final" too
  const mark=labels.locator("mark");await expect(mark).toHaveText(["final"]);
  const shown=(await labels.textContent())!,lead=Array.from(shown.slice(1,shown.indexOf("final"))).length;
  expect(shown.startsWith("…")).toBe(true);expect(lead).toBe(16);expect(shown).not.toContain("file-name-start-");
  expect(await labels.evaluate(element => {const style=getComputedStyle(element);return {overflow:style.overflow,textOverflow:style.textOverflow,whiteSpace:style.whiteSpace,clipped:element.scrollWidth>element.clientWidth};})).toEqual({overflow:"hidden",textOverflow:"ellipsis",whiteSpace:"nowrap",clipped:true});
  const [lineBox,markBox]=await Promise.all([labels.boundingBox(),mark.boundingBox()]);expect(markBox!.x).toBeGreaterThan(lineBox!.x);expect(markBox!.x+markBox!.width).toBeLessThanOrEqual(lineBox!.x+lineBox!.width);
});

test("only the first matched file name windows a late match; the second keeps its start", async ({page}) => {
  await search(page,"focusmatch");
  const line=filesLine(results(page).first()),shown=(await line.textContent())!;
  await expect(results(page)).toHaveCount(1);await expect(line.locator("mark")).toHaveText(["focusmatch","focusmatch"]);
  expect(shown.startsWith("…")).toBe(true);expect(shown).toContain(`, ${secondFocusName}`);expect(shown).not.toContain(`, …${secondFocusName}`);
});

test("the one-channel scope keeps only that channel's file matches, and opening a result opens its message (AS-2)", async ({page}) => {
  await search(page, "report");
  await panel(page).getByRole("radio", {name: /This channel/}).check();
  await expect(panel(page).locator(".search-results")).toHaveAttribute("data-stale", "false");
  await expect(results(page)).toHaveCount(6); // message 6 lives in another channel; message 8 also matches
  await expect(row(page, "removed one")).toHaveCount(0);
  await expect(row(page, "quarterly numbers")).toContainText("Q3 report.pdf"); // the files line stays in this scope
  await row(page, "quarterly numbers").getByRole("button").first().click();
  await expect(page.getByText("quarterly numbers").first()).toBeVisible();
});
