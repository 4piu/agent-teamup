import BaseAxeBuilder from "@axe-core/playwright";
import type {Page} from "@playwright/test";

const closingOverlay = [
  ".tooltip-layer[data-closing]",
  ".ui-popover[data-ending-style]",
  ".ui-popover[data-closing]",
  "[popover][data-closing]",
  "[data-closing][class*='popover']",
].join(", ");

/** Keep axe's configured rules and scope, but scan only the settled page. */
export default class AxeBuilder extends BaseAxeBuilder {
  private readonly teamupPage: Page;

  constructor({page, axeSource}: {page: Page; axeSource?: string}) {
    super({page, axeSource});
    this.teamupPage = page;
  }

  override async analyze() {
    // A focus or pointer event can schedule the close in React just before
    // the scan. Let that commit and its closing marker reach the page first.
    await this.teamupPage.evaluate(() => new Promise<void>(resolve =>
      requestAnimationFrame(() => requestAnimationFrame(() => resolve()))));
    await this.teamupPage.waitForFunction(selector =>
      [...document.querySelectorAll(selector)].every(layer =>
        layer.getAnimations({subtree: true}).every(animation => animation.playState !== "running")),
    closingOverlay, {timeout: 420});
    return super.analyze();
  }
}
