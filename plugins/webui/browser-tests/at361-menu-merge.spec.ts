import AxeBuilder from "@axe-core/playwright";
import {expect, test} from "./csp-test";
import {openPaired, expectPageConnected} from "./auth-helpers";
import {seedCatalogRoom, surfaces, useMock, settleOpening} from "./catalog-surfaces";
import {openAttachmentSort, newestAttachments} from "./attachment-sort";

const mock = `http://127.0.0.1:${process.env.TEAMUP_MOCK_PORT ?? 4179}`;
useMock(mock);
for (const theme of ["light", "dark"] as const) {
  test(`AT-361/365 merged Attachments sort menu keeps radio names, checks and accessibility in ${theme}`, async ({page, request}, info) => {
    await seedCatalogRoom(page, request);
    await page.emulateMedia({colorScheme: theme});
    await openPaired(page); await expectPageConnected(page);
    await surfaces.find(surface => surface.id === "settings-attachments")!.open(page);
    const list = page.getByRole("region", {name: "Room attachments", exact: true});
    const choices = await openAttachmentSort(list);
    await expect(choices.filter({hasText: /^Largest first$/})).toHaveAttribute("aria-checked", "true");
    await settleOpening(page, true);
    const result = await new AxeBuilder({page}).options({resultTypes: ["violations"]})
      .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa", "wcag22aa"]).analyze();
    await info.attach("sort-menu-axe.json", {body: JSON.stringify(result.violations, null, 2), contentType: "application/json"});
    expect(result.violations).toEqual([]);
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).not.toBeVisible();
    await newestAttachments(list);
    await list.getByRole("button", {name: "Sort: Newest first", exact: true}).click();
    await expect(page.getByRole("menuitemradio", {name: "Newest first", exact: true})).toHaveAttribute("aria-checked", "true");
    await expect(page.getByRole("menuitemradio", {name: "Largest first", exact: true})).toHaveAttribute("aria-checked", "false");
    await page.keyboard.press("Escape");
    await expect(page.getByRole("menu")).not.toBeVisible();
    await expect(list.getByRole("button", {name: "Sort: Newest first", exact: true})).toBeFocused();
  });
}
