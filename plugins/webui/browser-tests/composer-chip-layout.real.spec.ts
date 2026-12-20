import AxeBuilder from "./axe";
import {expectLayoutBounds} from "./bounds";
import {expect, test, type Page} from "./csp-test";
import {PolishRoom} from "./pagepolish-fixture";

const editor = (page: Page) => page.getByRole("textbox", {name: "Message", exact: true});
const memberChoices = (page: Page) => page.getByRole("listbox", {name: "Members to mention", exact: true});

test("plain text, the mention picker and chip states fit the composer at every width", async ({page}, info) => {
  const room = new PolishRoom();
  try {
    await room.start();
    const {id: roomMemberID} = await room.agent("PM");
    await room.pair(page);
    const box = editor(page);
    const chip = box.locator(".mention-chip");
    await expect(box).toHaveAttribute("id", "composer-text");
    await expect(box).toHaveAttribute("aria-multiline", "true");
    const touchOnly = await page.evaluate(() => matchMedia("(not (any-pointer: fine)) and (any-hover: none)").matches);
    if (touchOnly) {
      await expect(box).not.toHaveAttribute("aria-describedby", /.+/);
      await expect(page.locator("#composer-keys")).toHaveCount(0);
    } else {
      await expect(box).toHaveAttribute("aria-describedby", "composer-keys");
      await expect(page.locator("#composer-keys")).not.toBeEmpty();
    }
    const closePicker = async () => {
      await box.press("Escape");
      await expect(memberChoices(page)).toHaveCount(0);
    };
    const check = async (state: string) => {
      for (const width of info.project.name.endsWith("-phone") ? [390] : [1440, 900]) {
        await page.setViewportSize({width, height: width === 390 ? 844 : 900});
        for (const theme of ["light", "dark"] as const) {
          await page.emulateMedia({colorScheme: theme});
          await page.evaluate(value => { document.documentElement.dataset.theme = value; }, theme);
          const name = `${state}-${width}-${theme}`;
          await expectLayoutBounds(page, info, name, ".composer");
          const results = await new AxeBuilder({page}).include(".composer")
            .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag22aa"]).analyze();
          expect(results.violations, name).toEqual([]);
          // The visual review uses the shipping capture set. Keep the
          // scan result here without injecting screenshot styles.
          await info.attach(name, {body: JSON.stringify(results.violations), contentType: "application/json"});
        }
      }
    };

    const self = await room.operator(async handle => {
      const list = await room.coreCall<{members: Array<{kind: string; display_name: string}>}>(
        "GET", "/v1/members", undefined, handle,
      );
      expect(list.status).toBe(200);
      const humans = list.body.members.filter(member => member.kind === "human");
      expect(humans).toHaveLength(1);
      return humans[0].display_name;
    });
    await box.pressSequentially(`Hi @PM , check #global and @${self} , plus @nobody`);
    await closePicker();
    await expect(chip).toHaveText(["@PM", "#global", `@${self}`]);
    await expect(chip.filter({hasText: `@${self}`})).toHaveAttribute("data-self", "");
    await expect.poll(() => chip.evaluateAll(nodes => nodes.every(node => (node as HTMLElement).tabIndex < 0))).toBe(true);
    await check("chips-and-plain-text");

    await box.pressSequentially(" and @P");
    await expect(memberChoices(page).getByRole("option", {name: /\bPM\b/})).toBeVisible();
    await expect(box).toHaveAttribute("aria-haspopup", "listbox");
    await expect(box).toHaveAttribute("aria-controls", (await memberChoices(page).getAttribute("id"))!);
    const active = await box.getAttribute("aria-activedescendant");
    expect(active).toBeTruthy();
    await expect(memberChoices(page).locator(`[id="${active}"]`)).toHaveCount(1);
    await check("picker");
    await closePicker();

    await box.fill("");
    await box.pressSequentially("Hi @PM ");
    await expect(chip).toHaveCount(1);
    await box.press("ArrowLeft");
    await box.press("Shift+ArrowLeft");
    await expect.poll(() => page.evaluate(() => getSelection()?.toString())).toBe("@PM");
    await expect(chip).toHaveCSS("outline-width", "2px");
    await expect(chip).toHaveCSS("outline-style", "solid");
    await check("selected-chip");

    await room.operator(async handle => {
      const id = roomMemberID;
      const member = await room.coreCall<{revision: number}>("GET", `/v1/members/${id}`, undefined, handle);
      expect(member.status).toBe(200);
      const dismissed = await room.coreCall("POST", `/v1/members/${id}:dismiss`, {
        expected_revision: member.body.revision, confirm: true,
        options: {delete_native_session: false}, idempotency_key: "dismiss-mentioned-pm",
      }, handle);
      expect(dismissed.status).toBeLessThan(300);
    });
    await box.press("ArrowRight");
    await expect.poll(() => chip.evaluate(element => {
      const style = getComputedStyle(element);
      const muted = getComputedStyle(document.documentElement).getPropertyValue("--muted-foreground").trim();
      const expected = document.createElement("span");
      expected.style.color = muted;
      document.body.append(expected);
      const color = getComputedStyle(expected).color;
      expected.remove();
      return style.color === color;
    })).toBe(true);
    await check("dismissed-member");
  } finally {
    await room.stop();
  }
});
