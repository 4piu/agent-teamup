// @vitest-environment jsdom
import {act, useState} from "react";
import {createRoot} from "react-dom/client";
import {expect, it} from "vitest";
import {Tab, Tabs} from "./tabs";

async function mount(node: React.ReactNode) {
  (globalThis as {IS_REACT_ACT_ENVIRONMENT?: boolean}).IS_REACT_ACT_ENVIRONMENT = true;
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  await act(async () => root.render(node));
  return {host, done: async () => { await act(async () => root.unmount()); host.remove(); }};
}
const press = (key: string) => act(async () => { (document.activeElement as HTMLElement).dispatchEvent(new KeyboardEvent("keydown", {key, bubbles: true, cancelable: true})); });
const tabs = (host: HTMLElement) => [...host.querySelectorAll<HTMLElement>('[role="tab"]')];

function Strip({own}: {own?: boolean}) {
  const [at, setAt] = useState(1);
  return <Tabs aria-label="Sections" onKeyDown={own ? (event) => { if (event.key === "ArrowRight") { event.preventDefault(); setAt(0); } } : undefined}>
    {["One", "Two", "Three"].map((name, index) => <Tab key={name} aria-selected={index === at} onClick={() => setAt(index)}>{name}</Tab>)}</Tabs>;
}

it("only the selected tab is in the Tab order", async () => {
  const {host, done} = await mount(<Strip />);
  expect(tabs(host).map((tab) => tab.tabIndex)).toEqual([-1, 0, -1]);
  await done();
});
it("arrows move focus and wrap; Home and End go to the ends; focus moving does not select", async () => {
  const {host, done} = await mount(<Strip />);
  const [one, two, three] = tabs(host);
  two.focus();
  await press("ArrowRight"); expect(document.activeElement).toBe(three);
  await press("ArrowRight"); expect(document.activeElement).toBe(one);
  await press("ArrowLeft"); expect(document.activeElement).toBe(three);
  await press("Home"); expect(document.activeElement).toBe(one);
  await press("End"); expect(document.activeElement).toBe(three);
  expect(tabs(host).map((tab) => tab.getAttribute("aria-selected"))).toEqual(["false", "true", "false"]);
  await done();
});
it("a strip that handles a key itself and calls preventDefault is left alone", async () => {
  const {host, done} = await mount(<Strip own />);
  const [, two, three] = tabs(host);
  two.focus();
  await press("ArrowRight");
  expect(document.activeElement).toBe(two);
  expect(tabs(host)[0].getAttribute("aria-selected")).toBe("true");
  await press("End"); expect(document.activeElement).toBe(three);
  await done();
});
