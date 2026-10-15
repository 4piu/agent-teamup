import {expect, it} from "vitest";
import {renderToStaticMarkup} from "react-dom/server";
import {BrowserResources, useBrowserResource} from "./browser-resources";
function AttachmentLink() {return <a href={useBrowserResource("/api/v1/attachments/att_1?download=1")}>Download</a>;}
it("binds direct attachment links to the owning tree without a document or global selector", () => {
  const a = `/public/c/${"a".repeat(43)}/`, b = `/other/c/${"b".repeat(43)}/`;
  const markup = renderToStaticMarkup(<><BrowserResources base={a}><AttachmentLink /></BrowserResources><BrowserResources base={b}><AttachmentLink /></BrowserResources></>);
  expect(markup).toContain(`href="${a}api/v1/attachments/att_1?download=1"`);
  expect(markup).toContain(`href="${b}api/v1/attachments/att_1?download=1"`);
  expect(() => renderToStaticMarkup(<AttachmentLink />)).toThrow("Authenticated resources are unavailable");
});
