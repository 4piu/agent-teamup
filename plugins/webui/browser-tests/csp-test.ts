import {expect, test as base} from "@playwright/test";
export * from "@playwright/test";

// DSYS-1 A-2 / DS-2: every page the suite opens records any `securitypolicyviolation`, and a case that saw one fails at its end.
// The suite's specs import `test` from here, so the listener is in every context a case opens through the `page` or `context` fixture.
export const cspMarker = "__teamup_csp_violation__";
const listener = `addEventListener("securitypolicyviolation", (event) => console.error(${JSON.stringify(cspMarker)} + JSON.stringify({directive: event.violatedDirective, blocked: event.blockedURI, source: event.sourceFile, line: event.lineNumber, sample: event.sample})));`;

export const test = base.extend<{cspViolations: string[]}>({
  cspViolations: [async ({context}, use) => {
    const seen: string[] = [];
    await context.addInitScript(listener);
    context.on("console", (message) => { if (message.text().startsWith(cspMarker)) seen.push(message.text().slice(cspMarker.length)); });
    await use(seen);
    expect(seen, "content-policy violations on pages this case opened").toEqual([]);
  }, {auto: true}]
});
