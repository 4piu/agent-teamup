// PAGEPOLISH (AT-303): builds the scratch room once, seeds the data T-5 to T-9 read, and stops the room when the run ends.
import {chromium, expect} from "@playwright/test";
import {mkdirSync, writeFileSync} from "node:fs";
import {dirname, join} from "node:path";
import {PolishRoom, sendWithFiles} from "./pagepolish-fixture";

const AGENT = "Pat the Peer";
const FILE_BYTES = (i: number) => 100 + i;
const fileName = (i: number) => (i % 6 === 0 ? `invoice-${String(i).padStart(3, "0")}.pdf` : `notes-${String(i).padStart(3, "0")}.txt`);
const EMOJI = ["😀", "😃", "😄", "😁", "😆", "😅", "🤣", "😂", "🙂", "🙃", "😉", "😊", "😇", "😍", "😘", "😗", "😚", "😙", "😋", "😛", "😜", "😝", "🤑", "🤗", "🤔", "🤐",
  "😐", "😑", "😶", "😏", "😒", "🙄", "😬", "😌", "😔", "😪", "😴", "😷", "🤒", "🤕", "🤢", "🤧", "😵", "😎", "🤓", "😕", "😟", "🙁", "😮", "😯", "😲", "😳"];

export default async function setup() {
  const room = new PolishRoom();
  await room.start();
  const stop = async () => { await room.stop(); };
  try {
    const pat = await room.agent(AGENT);
    const [ada, bob, cyd, dee, fay] = await Promise.all(["Ada", "Bob", "Cyd", "Dee", "Fay"].map(name => room.agent(name)));
    const browser = await chromium.launch();
    const context = await browser.newContext({viewport: {width: 1280, height: 900}});
    const page = await context.newPage();
    await room.pair(page);
    for (let batch = 0; batch < 12; batch++) {
      const files = Array.from({length: 10}, (_, k) => { const i = batch * 10 + k; return {name: fileName(i), mimeType: "text/plain", buffer: Buffer.alloc(FILE_BYTES(i), "x")}; });
      await sendWithFiles(page, AGENT, `Files batch ${batch + 1}`, files);
    }
    const idOf = async (text: string) => (await page.locator("[data-message-id]").filter({hasText: text}).last().getAttribute("data-message-id"))!;
    await sendWithFiles(page, AGENT, "Reaction oracle", []);
    const reactionMessage = await idOf("Reaction oracle");
    await room.react(ada.handle, reactionMessage, "👍");
    for (const member of [ada, bob, cyd]) await room.react(member.handle, reactionMessage, "🎉");
    for (const member of [ada, bob, cyd, dee, fay, pat]) await room.react(member.handle, reactionMessage, "❤️");
    await sendWithFiles(page, AGENT, "Many emoji", []);
    const manyMessage = await idOf("Many emoji");
    for (const emoji of [...EMOJI, "🙈", "🙉"]) await room.react(ada.handle, manyMessage, emoji);
    await room.operator(async handle => {
      const member = await room.coreCall<{revision: number}>("GET", `/v1/members/${fay.id}`, undefined, handle);
      const dismissed = await room.coreCall("POST", `/v1/members/${fay.id}:dismiss`,
        {expected_revision: member.body.revision, confirm: true, options: {delete_native_session: false}, idempotency_key: "pagepolish-dismiss-fay"}, handle);
      expect(dismissed.status, "setup: Fay is removed from the room").toBeLessThan(300);
    });
    await browser.close();
    const statePath = join(room.artifacts, "state.json");
    mkdirSync(dirname(statePath), {recursive: true});
    writeFileSync(statePath, JSON.stringify({room: room.state(), reactionMessage, manyMessage}));
    process.env.TEAMUP_POLISH_STATE = statePath;
  } catch (error) { await stop(); throw error; }
  return stop;
}
