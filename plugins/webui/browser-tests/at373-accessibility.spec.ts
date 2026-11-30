import {expect, test, type Page} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
const sizes = [
  {width: 390, height: 844},
  {width: 320, height: 568},
  {width: 640, height: 360},
];

async function loadRoom(page: Page) {
  await openPaired(page);
  await expectPageConnected(page);
  await expect(page.getByRole("textbox", {name: "Message", exact: true})).toBeVisible();
}

test.beforeEach(async ({request}) => {
  await request.post(`${mock}/test/reset`);
  await request.post(`${mock}/test/seed-demo`);
});
test.afterAll(async ({request}) => { await request.post(`${mock}/test/reset`); });

for (const size of sizes) {
  test(`AT-373 hidden file choosers are not Tab stops at ${size.width}x${size.height}`, async ({page}) => {
    await page.setViewportSize(size);
    await loadRoom(page);

    const box = page.getByRole("textbox", {name: "Message", exact: true});
    await box.fill("Tab order proof");
    const attach = page.getByRole("button", {name: "Attach files", exact: true});
    const chooser = page.getByLabel("Choose attachments", {exact: true});
    const send = page.getByRole("button", {name: "Send message", exact: true});
    await expect(send).toBeEnabled();
    await attach.focus();
    await page.keyboard.press("Tab");
    await expect(send, "the visible Send action follows Attach files").toBeFocused();
    await expect(chooser, "the message box's hidden chooser is programmatic only").not.toBeFocused();

    const gallery = new URL(page.url());
    gallery.searchParams.set("ui-primitives", "1");
    await page.goto(gallery.toString());
    await expect(page.getByRole("heading", {name: "Web UI primitives", exact: true})).toBeVisible();
    const chooseFile = page.getByRole("button", {name: "Choose file", exact: true});
    const galleryChooser = page.getByLabel("Choose attachments", {exact: true});
    const copyPath = page.getByRole("button", {name: "Copy path", exact: true});
    await chooseFile.focus();
    await page.keyboard.press("Tab");
    await expect(copyPath, "the gallery's next visible action follows Choose file").toBeFocused();
    await expect(galleryChooser, "the gallery's hidden chooser is programmatic only").not.toBeFocused();
  });
}
