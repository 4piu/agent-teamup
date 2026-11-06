import {expect, type Page, type Request, type TestInfo} from "@playwright/test";

/** Catalog captures include the unread-summary refresh owed by each Seen write. */
export function watchCatalogMailbox(page: Page) {
  let seenVersion = 0, readVersion = -1;
  let summary: unknown;
  const pending = new Map<Request, number>();
  const isUnread = (request: Request) => request.method() === "GET" && new URL(request.url()).pathname.endsWith("/unread");
  page.on("request", request => {if (isUnread(request)) pending.set(request, seenVersion);});
  page.on("response", response => {
    const request = response.request();
    if (response.ok() && request.method() === "POST" && new URL(request.url()).pathname.endsWith("/inbox:seen")) seenVersion++;
  });
  page.on("requestfinished", async request => {
    if (!pending.has(request)) return;
    try {
      const response = await request.response();
      if (response?.ok()) {
        summary = await response.json();
        readVersion = pending.get(request)!;
      }
    } finally {pending.delete(request);}
  });
  page.on("requestfailed", request => pending.delete(request));
  return async (info: TestInfo) => {
    try {
      await expect.poll(() => ({pending: pending.size, refreshed: readVersion >= seenVersion}), {
        message: "Catalog unread summary has refreshed after every Seen write", timeout: 5000
      }).toEqual({pending: 0, refreshed: true});
    } finally {
      await info.attach("catalog-mailbox", {body: JSON.stringify({seenVersion, readVersion, pending: pending.size, summary}), contentType: "application/json"});
    }
  };
}
