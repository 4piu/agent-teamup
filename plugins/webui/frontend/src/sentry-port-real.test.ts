// @vitest-environment jsdom
import {expect, it} from "vitest";
import {sentryPort} from "./sentry-port";

// The real SDK, no mock: what the launcher needs in an envelope reaches the page's own transport (AT-404: the header must name the DSN).
it("AT-404 the SDK's envelope names the DSN in its header, so the launcher accepts it; AT-406 console.error keeps its own text", async () => {
  const dsn = "https://0123456789abcdef@sentry.invalid/42";
  const posted: string[] = [];
  sentryPort.start({dsn, tunnel: "/p/c/n/error-reports", post: async (body) => { posted.push(body); return 202; }});
  console.error("probe text", {detail: 1});
  console.error(new TypeError("probe error"));
  await expect.poll(() => posted.length, {timeout: 5000}).toBeGreaterThan(0);
  const events = posted.filter((body) => body.includes('"type":"event"'));
  expect(events.length).toBeGreaterThan(0);
  await expect.poll(() => posted.join("\n").includes("probe error"), {timeout: 5000}).toBe(true);
  const all = posted.join("\n");
  expect(all).toContain("probe text"); expect(all).toContain("TypeError");
  for (const body of posted) expect(JSON.parse(body.split("\n")[0]).dsn).toBe(dsn);
  sentryPort.stop();
});

// ER-1: what is logged while reporting is off is not kept for the next start.
it("AT-406 ER-1: console errors logged while off are not captured, kept as breadcrumbs or marked as seen for the next start", async () => {
  const dsn = "https://0123456789abcdef@sentry.invalid/42";
  const posted: string[] = [];
  const options = {dsn, tunnel: "/p/c/n/error-reports", post: async (body: string) => { posted.push(body); return 202; }};
  sentryPort.start(options); sentryPort.stop();
  const again = new TypeError("logged again after on");
  console.error("OFF-PERIOD-TEXT"); console.error(again);
  await new Promise((done) => setTimeout(done, 300));
  expect(posted.join("\n")).not.toContain("OFF-PERIOD-TEXT");
  sentryPort.start(options);
  console.error(again); console.error("ON-PERIOD-TEXT");
  await expect.poll(() => posted.join("\n").includes("ON-PERIOD-TEXT") && posted.join("\n").includes("logged again after on"), {timeout: 5000}).toBe(true);
  expect(posted.join("\n")).not.toContain("OFF-PERIOD-TEXT");
  sentryPort.stop();
});
