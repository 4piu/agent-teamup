// @vitest-environment jsdom
import {afterEach, expect, it} from "vitest";
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {Dialog} from "./dialog";

// dialogs overlap now that a closing one stays on the page; the page behind stays inert while any is open and is given back by the last.
let root: Root | undefined, host: HTMLElement | undefined;
afterEach(() => { act(() => root?.unmount()); host?.remove(); root = undefined; host = undefined; document.body.innerHTML = ""; });
it("keeps the page inert until the last overlapping dialog closes", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.body.appendChild(document.createElement("div"));
  const main = document.body.appendChild(document.createElement("main"));
  root = createRoot(host);
  const show = (a: boolean, b: boolean) => root!.render(<>{a && <Dialog title="A" onClose={() => undefined}>a</Dialog>}{b && <Dialog title="B" onClose={() => undefined}>b</Dialog>}</>);
  await act(async () => show(true, false));
  expect(main.inert).toBe(true);
  await act(async () => show(true, true));
  await act(async () => show(false, true));
  expect(main.inert).toBe(true);
  await act(async () => show(false, false));
  expect(main.inert).toBe(false);
});

it("gives the page back as it was: a drawer's inert stays, Base UI's transient mark does not", async () => {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  host = document.body.appendChild(document.createElement("div"));
  const main = document.body.appendChild(document.createElement("main"));
  root = createRoot(host);
  const show = (on: boolean) => root!.render(<>{on && <Dialog title="A" onClose={() => undefined}>a</Dialog>}</>);
  main.inert = true;
  await act(async () => show(true));
  await act(async () => show(false));
  expect(main.inert).toBe(true);
  main.inert = true; main.setAttribute("data-base-ui-inert", "");
  await act(async () => show(true));
  await act(async () => show(false));
  expect(main.inert).toBe(false);
});

it("makes a dialog inert as soon as its exit starts", async () => {
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  const show = (open: boolean) => root!.render(<Dialog open={open} title="Install package?" onClose={() => undefined} />);
  await act(async () => show(true));
  const dialog = document.querySelector("dialog")!;
  expect(dialog.hasAttribute("inert")).toBe(false);

  await act(async () => show(false));
  expect(dialog.isConnected).toBe(true);
  expect(dialog.hasAttribute("inert")).toBe(true);
});
