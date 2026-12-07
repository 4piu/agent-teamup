import {expect, test, type Locator, type Page} from "./csp-test";
import {pairFromTerminal} from "./auth-helpers";
import {cardEdit, closeMemberCard, openMemberCard, personRow} from "./member-card-helpers";
import {dirname, resolve} from "node:path";
import {fileURLToPath} from "node:url";
import {RealBrowserRoom} from "./room-connection-real-fixture";

const root = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const families = ["Robots", "Thumbs", "Pixel art", "Faces", "Icons", "Identicon", "Shapes", "Initials"];
type Member = {id:string; kind:"agent"|"human"; display_name:string; description?:string; revision:number; avatar_family:string|null; avatar_seed:string|null};
type Snapshot = {caller:{member_id:string|null}; channels:Array<{id:string;global:boolean}>; members:Member[]};

let room: RealBrowserRoom;
let operator = "";
const agentHandles: string[] = [];

test.beforeEach(async ({}, info) => {
  room = new RealBrowserRoom(`picture-families-${info.project.name}-${info.testId.replace(/[^a-zA-Z0-9_-]/g, "_")}`, root);
  await room.start(root);
  const session = await room.coreCall<{session_handle:string}>("POST", "/v1/sessions/operator", {attach_human:true, connector_protocol:1});
  expect(session.status, "setup: real person attached").toBe(201);
  operator = session.body.session_handle;
});

test.afterEach(async () => {
  for (const handle of agentHandles.splice(0)) await room.coreCall("DELETE", "/v1/session", undefined, handle);
  if (operator && room?.roomID) await room.coreCall("DELETE", "/v1/session", undefined, operator);
  operator = "";
  if (room) await room.cleanup();
});

async function open(page: Page) {
  await pairFromTerminal(page, room.launchURL, () => room.browserOutput);
  await expect(page.locator(".connection"), "setup: real paired page connected").toHaveAttribute("data-state", "connected");
}

const identity = {adapter_id:"picture-families-scripted", adapter_version:"1", subject_namespace:"picture-families", subject_value:"picture-family-target",
  display_name:"Picture family target", connector_protocol:1};

async function enrolTarget(attach = false) {
  const joined = await room.coreCall<{outcome:string;member:Member}>("POST", "/v1/sessions/agent:join", {...identity, idempotency_key:"picture-families-picture-family-target"});
  expect(joined.status, "setup: model-free agent enrolled").toBe(200);
  expect(joined.body.outcome).toBe("enrolled");
  if (!attach) return {...joined.body.member, handle:""};
  const session = await room.coreCall<{session_handle:string;member:Member}>("POST", "/v1/sessions/agent", identity);
  expect(session.status, "setup: model-free agent attached").toBe(201);
  agentHandles.push(session.body.session_handle);
  return {...session.body.member, handle:session.body.session_handle};
}

async function snapshot() {
  const result = await room.coreCall<Snapshot>("GET", "/v1/snapshot", undefined, operator);
  expect(result.status, "setup/readback: snapshot").toBe(200);
  return result.body;
}

async function member(id: string) {
  const result = await room.coreCall<Member>("GET", `/v1/members/${id}`, undefined, operator);
  expect(result.status, "readback: member").toBe(200);
  return result.body;
}

async function openMembers(page: Page) {
  const button = page.getByRole("button", {name:"Members", exact:true});
  if (page.viewportSize()!.width < 600 && await button.getAttribute("aria-expanded") !== "true") await button.click();
  await expect(page.locator("#roster-panel")).toBeVisible();
}

async function editAgent(page: Page, name = identity.display_name) {
  await openMembers(page);
  await cardEdit(page, name, "Edit details");
  const dialog = page.getByRole("dialog", {name:`Edit ${name}`, exact:true});
  await expect(dialog).toBeVisible();
  return dialog;
}

async function editSelf(page: Page, name: string) {
  if (page.viewportSize()!.width < 600 && !await page.locator(".self-profile").isVisible()) {
    await page.getByRole("button", {name:"Channels", exact:true}).click();
  }
  await page.locator(".self-profile").getByRole("button", {name:"Edit profile", exact:true}).click();
  const dialog = page.getByRole("dialog", {name:`Edit ${name}`, exact:true});
  await expect(dialog).toBeVisible();
  return dialog;
}

async function expectFamily(dialog: Locator, family: string) {
  await expect(dialog.getByRole("tab")).toHaveText(families);
  await expect(dialog.getByRole("tab", {name:family, exact:true})).toHaveAttribute("aria-selected", "true");
}

async function choiceSource(choice: Locator) {
  return choice.evaluate(node => node.closest("label")!.querySelector("img")!.src);
}

function writes(page: Page, id: string) {
  const result: unknown[] = [];
  page.on("request", request => {
    if (request.method() === "PATCH" && new URL(request.url()).pathname.endsWith(`/api/v1/members/${id}`)) result.push(request.postDataJSON());
  });
  return result;
}

test("fresh agents use Robots and a person's default Initials follow a rename", async ({page}) => {
  const target = await enrolTarget();
  const initial = await snapshot();
  const person = initial.members.find(item => item.id === initial.caller.member_id)!;
  expect(person.kind, "setup: attached caller is the person").toBe("human");
  await open(page);

  const agentDialog = await editAgent(page);
  await expectFamily(agentDialog, "Robots");
  const agentDefault = agentDialog.getByRole("radio", {name:"Default picture", exact:true});
  await expect(agentDefault).toBeChecked();
  const agentDefaultSource = await choiceSource(agentDefault);
  await agentDialog.getByRole("button", {name:"Cancel", exact:true}).click();
  await expect(personRow(page, target.display_name).locator("img.member-avatar")).toHaveAttribute("src", agentDefaultSource);

  const seeded = await room.coreCall("PATCH", `/v1/members/${target.id}`, {expected_revision:target.revision, avatar_family:"thumbs", avatar_seed:"kept-picture-families"}, operator);
  expect(seeded.status, "setup: chosen picture stored before rename").toBe(200);
  await expect(personRow(page, target.display_name).locator("img.member-avatar"), "the page observed the seeded member revision before Edit").not.toHaveAttribute("src", agentDefaultSource);
  const chosenDialog = await editAgent(page);
  await expectFamily(chosenDialog, "Thumbs");
  await expect(chosenDialog.getByRole("radio", {name:"Current picture", exact:true})).toBeChecked();
  await chosenDialog.getByRole("textbox", {name:"Name", exact:true}).fill("Renamed picture target");
  const agentWrites = writes(page, target.id);
  await chosenDialog.getByRole("button", {name:"Save", exact:true}).click();
  await expect(chosenDialog).toHaveCount(0);
  expect(agentWrites).toEqual([{expected_revision:target.revision + 1, display_name:"Renamed picture target", description:target.description ?? ""}]);
  expect(await member(target.id)).toMatchObject({display_name:"Renamed picture target", avatar_family:"thumbs", avatar_seed:"kept-picture-families"});

  if (page.viewportSize()!.width < 600) await page.keyboard.press("Escape");
  const selfDialog = await editSelf(page, person.display_name);
  await expectFamily(selfDialog, "Initials");
  const selfDefault = selfDialog.getByRole("radio", {name:"Default picture", exact:true});
  await expect(selfDefault).toBeChecked();
  const before = await choiceSource(selfDefault);
  await expect(page.locator(".self-profile img.member-avatar")).toHaveAttribute("src", before);
  await selfDialog.getByRole("textbox", {name:"Name", exact:true}).fill("Ada Lovelace");
  const sent = writes(page, person.id);
  await selfDialog.getByRole("button", {name:"Save", exact:true}).click();
  await expect(selfDialog).toHaveCount(0);

  expect(sent).toEqual([{expected_revision:person.revision, display_name:"Ada Lovelace", description:person.description ?? ""}]);
  expect(await member(person.id)).toMatchObject({display_name:"Ada Lovelace", avatar_family:null, avatar_seed:null});
  await expect(page.locator(".self-profile img.member-avatar")).not.toHaveAttribute("src", before);
  const renamedDialog = await editSelf(page, "Ada Lovelace");
  await expectFamily(renamedDialog, "Initials");
  const after = await choiceSource(renamedDialog.getByRole("radio", {name:"Default picture", exact:true}));
  expect(after, "the renamed person's initials artwork changes").not.toBe(before);
  await expect(page.locator(".self-profile img.member-avatar")).toHaveAttribute("src", after);
});

test("Pixel art saves atomically, projects everywhere, reloads and clears as one default", async ({page}) => {
  test.setTimeout(90_000);
  const target = await enrolTarget(true);
  const initial = await snapshot();
  const personID = initial.caller.member_id!;
  const channel = initial.channels.find(item => item.global) ?? initial.channels[0];
  const posted = await room.coreCall("POST", "/v1/messages", {channel_id:channel.id, recipient_member_ids:[personID], priority:"normal",
    content:{format:"text/plain", text:"picture-families picture projection"}}, target.handle, {"Idempotency-Key":"picture-families-picture-projection"});
  expect(posted.status, "setup: target message admitted").toBe(201);
  await open(page);
  await expect(page.getByText("picture-families picture projection", {exact:true})).toBeVisible();

  const dialog = await editAgent(page);
  await expectFamily(dialog, "Robots");
  const robotSources = await dialog.getByRole("radio").evaluateAll(nodes => nodes.map(node => node.closest("label")!.querySelector("img")!.src));
  const sent = writes(page, target.id);
  await dialog.getByRole("tab", {name:"Pixel art", exact:true}).click();
  await expectFamily(dialog, "Pixel art");
  await expect(dialog.getByRole("radio")).toHaveCount(7);
  const pixelSources = await dialog.getByRole("radio").evaluateAll(nodes => nodes.map(node => node.closest("label")!.querySelector("img")!.src));
  expect(pixelSources, "changing family replaces the shown choices").not.toEqual(robotSources);
  expect(sent, "changing family does not save").toEqual([]);
  const picture = dialog.getByRole("radio", {name:"Picture 3", exact:true});
  const chosenSource = await choiceSource(picture);
  await picture.check();
  await dialog.getByRole("button", {name:"Save", exact:true}).click();
  await expect(dialog).toHaveCount(0);

  expect(sent).toEqual([{expected_revision:target.revision, avatar_family:"pixel", avatar_seed:expect.any(String)}]);
  const saved = await member(target.id);
  expect(saved).toMatchObject({avatar_family:"pixel", avatar_seed:(sent[0] as {avatar_seed:string}).avatar_seed});
  await openMembers(page);
  const row = personRow(page, target.display_name);
  await expect(row.locator("img.member-avatar")).toHaveAttribute("src", chosenSource);
  if (page.viewportSize()!.width < 600) await page.keyboard.press("Escape");
  const message = page.getByText("picture-families picture projection", {exact:true}).locator("xpath=ancestor::*[@data-message-id]");
  await expect(message.locator(".message-avatar img.member-avatar")).toHaveAttribute("src", chosenSource);
  await openMembers(page);
  const card = await openMemberCard(page, personRow(page, target.display_name));
  await expect(card.locator("img.member-avatar").first()).toHaveAttribute("src", chosenSource);
  await closeMemberCard(page);

  await page.reload();
  await expect(page.locator(".connection")).toHaveAttribute("data-state", "connected");
  await expect(page.getByText("picture-families picture projection", {exact:true}).locator("xpath=ancestor::*[@data-message-id]").locator(".message-avatar img.member-avatar")).toHaveAttribute("src", chosenSource);
  const persistedDialog = await editAgent(page);
  await expectFamily(persistedDialog, "Pixel art");
  await expect(persistedDialog.getByRole("radio", {name:"Current picture", exact:true})).toBeChecked();
  await persistedDialog.getByRole("radio", {name:"Default picture", exact:true}).check();
  const cleared = writes(page, target.id);
  await persistedDialog.getByRole("button", {name:"Save", exact:true}).click();
  await expect(persistedDialog).toHaveCount(0);
  expect(cleared).toEqual([{expected_revision:target.revision + 1, avatar_family:"", avatar_seed:""}]);
  expect(await member(target.id)).toMatchObject({avatar_family:null, avatar_seed:null});
  const defaultDialog = await editAgent(page);
  await expectFamily(defaultDialog, "Robots");
  await expect(defaultDialog.getByRole("radio", {name:"Default picture", exact:true})).toBeChecked();
});
