// @vitest-environment jsdom
import {expect, it} from "vitest";
import {sentryPort} from "./sentry-port";

// The real SDK, no mock: what the launcher needs in an envelope reaches the page's own transport (AT-404: the header must name the DSN).
it("AT-404 the SDK's envelope names the DSN in its header, so the launcher accepts it", async () => {
  const dsn = "https://0123456789abcdef@sentry.invalid/42";
  const posted: string[] = [];
  sentryPort.start({dsn, tunnel: "/p/c/n/error-reports", post: async (body) => { posted.push(body); return 202; }});
  sentryPort.capture(new Error("probe"));
  await expect.poll(() => posted.length, {timeout: 5000}).toBeGreaterThan(0);
  const events = posted.filter((body) => body.includes('"type":"event"'));
  expect(events.length).toBeGreaterThan(0);
  for (const body of posted) expect(JSON.parse(body.split("\n")[0]).dsn).toBe(dsn);
  sentryPort.stop();
});
