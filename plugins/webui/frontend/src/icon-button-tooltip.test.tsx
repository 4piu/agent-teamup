import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {IconButton} from "./icons";
import {t} from "./i18n";

// AT-465: a recipient chip's remove button shows the short "Remove" as its tooltip while a screen reader still hears who it removes.
describe("an icon button's tooltip", () => {
  it("is its label unless a shorter tooltip is given, and the accessible name is always the label", () => {
    const plain = renderToStaticMarkup(<IconButton icon="close" label="Remove Ada" />);
    expect(plain).toContain('aria-label="Remove Ada"'); expect(plain).toContain('data-tooltip="Remove Ada"');
    const chip = renderToStaticMarkup(<IconButton icon="close" label={t("app.remove", {name: "Ada"})} tooltip={t("app.removeTooltip")} />);
    expect(chip).toContain('aria-label="Remove Ada"'); expect(chip).toContain('data-tooltip="Remove"');
  });
});
