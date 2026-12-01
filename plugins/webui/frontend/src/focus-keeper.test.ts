// @vitest-environment jsdom
import {afterEach, beforeEach, describe, expect, it} from "vitest";
import {FocusKeeper, registerFocusPopup} from "./focus-keeper";

// KEEPPLACE A-8: P-9 (a removed control hands focus on), P-10 (an unavailable control lends focus to its region), P-11 (named targets win).
let keeper: FocusKeeper;
const frames: Array<() => void> = [];
const tick = async () => { await new Promise((resolve) => setTimeout(resolve, 0)); while (frames.length) frames.shift()!(); await new Promise((resolve) => setTimeout(resolve, 0)); };
const html = (markup: string) => { document.body.innerHTML = markup; };
const $ = (selector: string) => document.querySelector<HTMLElement>(selector)!;
// A browser drops focus to the page when the focused control is disabled, without an event; jsdom keeps it, so the test drops it.
const disable = (id: string) => { const control = $(id) as HTMLButtonElement; if (document.activeElement === control) control.blur(); control.disabled = true; };
const focused = () => document.activeElement === document.body ? "body" : (document.activeElement as HTMLElement).id || document.activeElement!.tagName;

beforeEach(() => {
  frames.length = 0;
  keeper = new FocusKeeper(document, {frame: (run) => frames.push(run), rendered: () => true});
});
afterEach(() => { keeper.stop(); document.body.innerHTML = ""; });

describe("removal hands focus on (P-9)", () => {
  const pills = `<main><div id="pane" style="overflow-y:auto"><button id="a">a</button><button id="b">b</button><button id="c">c</button><button id="after">after</button></div></main>`;
  it("goes to the next control, then the previous, then the region when none is left", async () => {
    html(pills); keeper.start();
    $("#b").focus(); $("#b").remove(); await tick();
    expect(focused()).toBe("c");
    $("#c").remove(); $("#after").remove(); await tick(); // c is focused: next is gone too, so the previous
    expect(focused()).toBe("a");
    $("#a").remove(); await tick();
    expect(focused()).toBe("pane");
    expect($("#pane").getAttribute("tabindex")).toBe("-1");
  });
  it("takes the next control past the end of its parent", async () => {
    html(`<main><section id="s"><div><button id="x">x</button></div></section><button id="n">n</button></main>`); keeper.start();
    $("#x").focus(); $("#x").parentElement!.remove(); await tick();
    expect(focused()).toBe("n");
  });
  it("stays inside a dialog over a pane", async () => {
    html(`<main><div id="pane" style="overflow-y:auto"><button id="behind">behind</button></div><dialog open id="d"><button id="one">one</button><button id="two">two</button></dialog></main>`); keeper.start();
    $("#one").focus(); $("#one").remove(); await tick();
    expect(focused()).toBe("two");
    $("#two").remove(); await tick();
    expect(focused()).toBe("d");
  });
  it("hands focus on when the dialog itself takes focus after the removal (a modal dialog's own handling)", async () => {
    html(`<main><dialog open id="d" tabindex="-1"><button id="one">one</button><button id="two">two</button><button id="three">three</button></dialog></main>`); keeper.start();
    $("#two").focus(); $("#two").remove(); $("#d").focus(); await tick();
    expect(focused()).toBe("three");
  });
  it("keeps the hand-on when the dialog takes focus once more just after it", async () => {
    html(`<main><dialog open id="d" tabindex="-1"><button id="one">one</button><button id="two">two</button><button id="three">three</button></dialog></main>`); keeper.start();
    $("#two").focus(); $("#two").remove(); $("#d").focus();
    await new Promise((resolve) => setTimeout(resolve, 0));
    frames.shift()!(); // the hand-on frame
    expect(focused()).toBe("three");
    $("#d").focus(); // the dialog's own handling, one frame later
    expect(focused()).toBe("three");
    await tick();
    expect(focused()).toBe("three");
  });
  it("when the region leaves too, uses the region's place in its own region", async () => {
    html(`<main><div id="pane" style="overflow-y:auto"><button id="p1">p1</button><section id="gone"><button id="in">in</button></section><button id="p2">p2</button></div></main>`); keeper.start();
    $("#in").focus(); $("#gone").remove(); await tick();
    expect(focused()).toBe("p2");
  });
  it("skips controls that are disabled or not rendered", async () => {
    html(`<main><button id="x">x</button><button id="off" disabled>off</button><button id="hid" tabindex="-1">hid</button><button id="ok">ok</button></main>`); keeper.start();
    $("#x").focus(); $("#x").remove(); await tick();
    expect(focused()).toBe("ok");
  });
});

describe("AT-397 focus inside a portalled popup (P-9 and P-10)", () => {
  beforeEach(() => {
    html(`<main><button id="unrelated">Unrelated</button></main>
      <aside id="drawer" data-focus-region>
        <button id="previous">Previous</button><button id="trigger">Open</button><button id="next">Next</button>
      </aside>
      <div id="popup" role="menu" tabindex="0">
        <div id="one" role="menuitem" tabindex="-1">One</div>
        <div id="two" role="menuitem" tabindex="-1">Two</div>
        <div id="three" role="menuitem" tabindex="-1">Three</div>
      </div>`);
    registerFocusPopup($("#popup"), $("#trigger"));
    keeper.start();
    $("#two").focus();
    expect(focused()).toBe("two");
  });

  it("A-1: hands focus to the next item when the focused item disappears", async () => {
    $("#two").remove();
    await tick();
    expect(focused()).toBe("three");
  });

  it("A-2: goes to the trigger when the popup unmounts under focus", async () => {
    $("#popup").remove();
    await tick();
    expect(focused()).toBe("trigger");
  });

  it("A-3: hands on from the removed trigger's place in its drawer", async () => {
    $("#popup").remove();
    $("#trigger").remove();
    await tick();
    expect(focused()).toBe("next");
  });

  it("A-4: lends to the disabled trigger's drawer and gives focus back", async () => {
    const trigger = $("#trigger") as HTMLButtonElement;
    $("#popup").remove();
    trigger.disabled = true;
    await tick();
    expect(focused()).toBe("drawer");
    trigger.disabled = false;
    await tick();
    expect(focused()).toBe("trigger");
  });
});

describe("an unavailable control lends focus to its region (P-10)", () => {
  const form = `<main><div id="pane" style="overflow-y:auto"><button id="go">go</button><button id="other">other</button></div></main>`;
  it("lends on disabled and gives back when enabled again while the region has focus", async () => {
    html(form); keeper.start();
    $("#go").focus(); disable("#go"); await tick();
    expect(focused()).toBe("pane");
    ($("#go") as HTMLButtonElement).disabled = false; await tick();
    expect(focused()).toBe("go");
  });
  it("AT-418 gives focus back without scrolling the pane", async () => {
    html(form); keeper.start();
    const go = $("#go") as HTMLButtonElement, calls: unknown[] = [];
    const original = go.focus.bind(go); go.focus = (options?: FocusOptions) => { calls.push(options); original(options); };
    go.focus(); calls.length = 0; disable("#go"); await tick();
    go.disabled = false; await tick();
    expect(focused()).toBe("go");
    expect(calls).toEqual([{preventScroll: true}]);
  });
  it("lends when the browser has not yet applied its fix-up and the disabled control still reads as active", async () => {
    html(form); keeper.start();
    $("#go").focus(); ($("#go") as HTMLButtonElement).disabled = true; await tick();
    expect(focused()).toBe("pane");
    ($("#go") as HTMLButtonElement).disabled = false; await tick();
    expect(focused()).toBe("go");
  });
  it("gives nothing back when the person moved focus meanwhile", async () => {
    html(form); keeper.start();
    $("#go").focus(); disable("#go"); await tick();
    $("#other").focus();
    ($("#go") as HTMLButtonElement).disabled = false; await tick();
    expect(focused()).toBe("other");
  });
  it("keeps focus on the region when the control then leaves", async () => {
    html(form); keeper.start();
    $("#go").focus(); disable("#go"); await tick();
    $("#go").remove(); await tick();
    expect(focused()).toBe("pane");
  });
});

describe("named targets win (P-11) and the cost bound", () => {
  it("does nothing when a rule already moved focus", async () => {
    html(`<main><button id="a">a</button><button id="b">b</button><button id="named">named</button></main>`); keeper.start();
    $("#a").focus(); $("#a").remove(); $("#named").focus(); await tick();
    expect(focused()).toBe("named");
  });
  it("does nothing while focus is not lost, however many rows come and go", async () => {
    html(`<main><button id="keep">keep</button><ol id="list"></ol></main>`); keeper.start();
    $("#keep").focus();
    const list = $("#list");
    for (let round = 0; round < 3; round++) {
      for (let i = 0; i < 300; i++) { const li = document.createElement("li"); li.innerHTML = `<button>row ${i}</button>`; list.append(li); }
      await tick(); expect(frames.length).toBe(0);
      list.replaceChildren(); await tick();
    }
    expect(focused()).toBe("keep");
  });
});
