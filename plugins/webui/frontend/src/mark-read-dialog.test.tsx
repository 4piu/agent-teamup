// @vitest-environment jsdom
import {act, useState} from "react";
import {createRoot} from "react-dom/client";
import {expect, it, vi} from "vitest";
import {MarkEverythingDialog} from "./mark-read";

vi.mock("./ui", async original => ({...await original<typeof import("./ui")>(),
  Dialog: ({children}: {children: import("react").ReactNode}) => <div role="dialog">{children}</div>}));

it("READSCROLL R-10 a closed dialog's late answer does not close a dialog opened after it", async () => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  let answer!: () => void;
  const sends: Array<Promise<void>> = [new Promise<void>(resolve => { answer = resolve; }), new Promise<void>(() => undefined)];
  const send = vi.fn(() => sends.shift()!);
  const host = document.createElement("div"); document.body.append(host); const root = createRoot(host);
  function View() {
    const [generation, setGeneration] = useState(0), [open, setOpen] = useState(false);
    return <><button onClick={() => { setGeneration(count => count + 1); setOpen(true); }}>Open</button><button onClick={() => setOpen(false)}>Close</button>
      {open && <MarkEverythingDialog key={generation} inbox={undefined} capture={() => ({through: generation})} send={send} onClose={() => setOpen(false)}/>}</>;
  }
  const click = async (label: string) => act(async () => { [...host.querySelectorAll("button")].find(element => element.textContent === label)!.click(); });
  try {
    await act(async () => root.render(<View/>));
    await click("Open"); await click("Mark all as read");
    await click("Close");
    await click("Open"); await click("Mark all as read");
    await act(async () => { answer(); await Promise.resolve(); });
    expect(host.querySelector('[role="dialog"]')).not.toBeNull();
    expect(send.mock.calls.map(call => (call as unknown as [{through: number}])[0].through)).toEqual([1, 2]);
  } finally { act(() => root.unmount()); host.remove(); vi.unstubAllGlobals(); }
});
