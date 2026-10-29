// @vitest-environment jsdom
import {act} from "react";
import {createRoot, type Root} from "react-dom/client";
import {afterEach,beforeEach,expect,it,vi} from "vitest";
import {PairingView} from "./pairing-view";
(globalThis as {IS_REACT_ACT_ENVIRONMENT?:boolean}).IS_REACT_ACT_ENVIRONMENT=true;
let host: HTMLDivElement, root: Root;
beforeEach(()=>{host=document.createElement("div");document.body.append(host);root=createRoot(host);});
afterEach(async()=>{await act(async()=>root.unmount());host.remove();vi.restoreAllMocks();vi.useRealTimers();});
async function attempt(answer:()=>Promise<Response>) {
  const fetcher=vi.fn(answer);
  await act(async()=>root.render(<PairingView entry={{projectID:"p",publicPrefix:"/p/"}} fetcher={fetcher} onComplete={()=>{}}/>));
  const input=host.querySelector("input")!;
  await act(async()=>{Object.getOwnPropertyDescriptor(HTMLInputElement.prototype,"value")!.set!.call(input,"ABCD-EFGH");input.dispatchEvent(new Event("input",{bubbles:true}));});
  await act(async()=>host.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));
  return fetcher;
}
it("R-17 disables Pair browser and shows Pairing until the refusal arrives beside the code",async()=>{
  let finish!:(value:Response)=>void;
  const fetcher=await attempt(()=>new Promise(resolve=>{finish=resolve;}));
  expect(host.querySelector("button")!.textContent).toBe("Pairing…");expect(host.querySelector("button")!.disabled).toBe(true);
  await act(async()=>host.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));expect(fetcher).toHaveBeenCalledTimes(1);
  await act(async()=>finish(new Response(JSON.stringify({error:{code:"pairing_code_invalid",message:"That pairing code is not correct. Check the code the Web UI shows and try again."}}),{status:403})));
  expect(host.textContent).toContain("That pairing code is not correct. Check the code the Web UI shows and try again.");expect(host.querySelector("button")!.disabled).toBe(false);
  const input=host.querySelector("input")!;expect(input.value).toBe("ABCD-EFGH");expect(document.activeElement).toBe(input);expect([input.selectionStart,input.selectionEnd]).toEqual([0,9]);
});
it("R-17 pairing_locked uses local clock time from reset_at",async()=>{
  vi.useFakeTimers();vi.setSystemTime(new Date("2026-10-29T09:41:00Z"));
  const reset="2026-10-29T09:42:00Z";
  const fetcher=await attempt(async()=>new Response(JSON.stringify({error:{code:"pairing_locked",message:"internal lock text",reset_at:reset}}),{status:429}));
  const local=new Intl.DateTimeFormat(undefined,{timeStyle:"short"}).format(new Date(reset));
  expect(host.textContent).toContain(`Too many wrong pairing codes. Pairing reopens at ${local}.`);expect(host.textContent).not.toContain("internal lock text");
  expect(host.querySelector("button")!.disabled).toBe(true);await act(async()=>host.querySelector("form")!.dispatchEvent(new Event("submit",{bubbles:true,cancelable:true})));expect(fetcher).toHaveBeenCalledTimes(1);
  await act(async()=>vi.advanceTimersByTime(59999));expect(host.querySelector("button")!.disabled).toBe(true);await act(async()=>vi.advanceTimersByTime(1));expect(host.querySelector("button")!.disabled).toBe(false);
});
