import {expect, test} from "./csp-test";
import {cspMarker} from "./csp-test";

// DSYS-1 A-2: the listener itself. A page whose policy forbids inline script must be recorded; the fixture's own check is then
// satisfied by emptying its list, so this case proves the detector sees a violation and does not itself fail the run.
test("the content-policy listener records a violation", async ({page, cspViolations}) => {
  await page.route("**/csp-selftest", (route) => route.fulfill({status: 200, contentType: "text/html", headers: {"content-security-policy": "script-src 'none'"}, body: "<!doctype html><title>x</title><script>window.ran = true</script>"}));
  await page.goto("http://127.0.0.1:1/csp-selftest").catch(() => undefined);
  await expect.poll(() => cspViolations.length, {timeout: 5000}).toBeGreaterThan(0);
  expect(cspViolations[0]).toContain("script-src");
  expect(cspMarker.length).toBeGreaterThan(0);
  cspViolations.length = 0;
});
