// pair the desktop and phone storages against the current pairing code in <run>/webui.out
import {chromium, newContext, pairIfNeeded, launchURL} from "./lib.mjs";
const browser = await chromium.launch({headless: true, channel: "chromium"});
for (const viewport of ["desktop", "phone"]) {
  const {context, storageFile} = await newContext(browser, {name: "pair", viewport});
  const page = await context.newPage();
  await page.goto(launchURL());
  console.log(viewport, "paired now:", await pairIfNeeded(page, context, storageFile, `room-ui-scale ${viewport}`));
  await context.storageState({path: storageFile});
  await context.close();
}
await browser.close();
