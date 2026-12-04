import {readFileSync} from "node:fs";
import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {composerPriorities, createMessageRequest, priorityAfterSend, priorityExplanation, priorityTooltip, readLastPriority, rememberPriority, type PriorityDelays} from "./composition";
import {LocalValue} from "./local-value";
import {MessageRow} from "./message-row";
import {PriorityField} from "./priority-field";
import type {Message} from "./types";

const field = (value: "low" | "normal" | "urgent", disabled = false, delays?: PriorityDelays) => renderToStaticMarkup(<PriorityField value={value} disabled={disabled} delays={delays} onChange={() => undefined} />);
const row = (priority: Message["priority"]) => renderToStaticMarkup(<MessageRow message={{id: "msg_1", accepted_sequence: 1, sender_member_id: "mem_a", channel_id: "chn_global", recipient_member_ids: ["mem_b"], priority,
  content: {format: "text/plain", text: "hello"}, created_at: "2026-01-01T00:00:00Z"} as Message} senderName="Ada" recipientNames="Bob" continued={false} receipts={null} composeLocked={false} onReply={() => undefined} />);

describe("the composer's priority choice", () => {
  it("offers Low, Normal and Urgent, and a request carries each", () => {
    expect(composerPriorities).toEqual(["low", "normal", "urgent"]);
    expect(field("normal").match(/<option [^>]*>(\w+)<\/option>/g)?.map((option) => option.replace(/<[^>]*>/g, ""))).toEqual(["Low", "Normal", "Urgent"]);
    for (const priority of composerPriorities) {
      expect(createMessageRequest({channelID: "chn_global", recipients: ["mem_b"], priority, content: "x"}).priority).toBe(priority);
    }
  });

  it("starts at Normal selected", () => {
    expect(field("normal")).toMatch(/<option value="normal" selected="">Normal<\/option>/);
  });

  it("describes the selected option from the room's running delays (W5-8)", () => {
    const delays = {normal_delay_ms: 60_000, low_delay_ms: 1_800_000};
    for (const priority of composerPriorities) {
      const markup = field(priority, false, delays);
      const text = priorityTooltip(delays).replace(/'/g, "&#x27;");
      expect(markup).toContain(`data-tooltip="${text}"`);
      expect(markup).toContain(`<span id="priority-explanation" class="visually-hidden">${text}</span>`);
      expect(markup).toContain('aria-describedby="priority-explanation"');
    }
    // Native option titles are not relied on.
    expect(field("low")).not.toMatch(/<option[^>]*title=/);
  });

  it("B-12 lists all three priorities, in order, whichever is selected", () => {
    const delays = {normal_delay_ms: 60_000, low_delay_ms: 1_800_000};
    expect(priorityTooltip(delays).split("\n")).toEqual([
      "Urgent: Arrives now, even mid-task.",
      "Normal: Arrives in about 1 minute; an agent in the middle of a task gets it when the task ends.",
      "Low: Arrives in about 30 minutes; an agent in the middle of a task gets it when the task ends.",
    ]);
    expect(priorityTooltip({normal_delay_ms: 60_000, low_delay_ms: -1}).split("\n")[2]).toBe("Low: Arrives only with other messages.");
  });

  it("words each priority from the delay settings", () => {
    const at = (normal_delay_ms: number, low_delay_ms: number) => ({normal_delay_ms, low_delay_ms});
    const after = (when: string) => `Arrives in about ${when}; an agent in the middle of a task gets it when the task ends.`;
    expect(priorityExplanation("urgent", at(60_000, 1_800_000))).toBe("Arrives now, even mid-task.");
    expect(priorityExplanation("normal", at(60_000, 1_800_000))).toBe(after("1 minute"));
    expect(priorityExplanation("low", at(60_000, 1_800_000))).toBe(after("30 minutes"));
    expect(priorityExplanation("normal", at(1_001, 61_000))).toBe(after("2 seconds"));
    expect(priorityExplanation("low", at(1_001, 61_000))).toBe(after("61 seconds"));
    expect(priorityExplanation("normal", at(1_000, 120_000))).toBe(after("1 second"));
    expect(priorityExplanation("normal", at(0, 0))).toBe("Arrives now.");
    expect(priorityExplanation("low", at(0, 0))).toBe("Arrives now.");
    expect(priorityExplanation("low", at(60_000, -1))).toBe("Arrives only with other messages.");
    expect(priorityExplanation("normal", at(60_000, -1))).toBe(after("1 minute"));
  });

  it("uses the not-loaded text until the configuration has been read, and never says wake", () => {
    expect(priorityExplanation("normal")).toBe("Arrives after a short wait.");
    expect(priorityExplanation("low")).toBe("Arrives after a short wait.");
    for (const priority of composerPriorities) for (const delays of [undefined, {normal_delay_ms: 0, low_delay_ms: -1}, {normal_delay_ms: 5_000, low_delay_ms: 60_000}])
      expect(priorityExplanation(priority, delays)).not.toMatch(/wake/i);
  });

  it("is locked while a send is in flight", () => {
    expect(field("low", true)).toMatch(/<select[^>]*disabled=""/);
  });
});

describe("the priority after a send", () => {
  it("returns to Normal only after a success on an unchanged draft", () => {
    expect(priorityAfterSend("low", true, true)).toBe("low");
    expect(priorityAfterSend("urgent", true, true)).toBe("normal");
    expect(priorityAfterSend("urgent", true, true, "low")).toBe("low");
  });
  it("is kept after a failure or a lost response, for an exact retry", () => {
    expect(priorityAfterSend("low", false, true)).toBe("low");
    expect(priorityAfterSend("urgent", false, true)).toBe("urgent");
  });
  it("keeps the newer draft state when the draft changed during the send", () => {
    expect(priorityAfterSend("urgent", true, false)).toBe("urgent");
    expect(priorityAfterSend("low", false, false)).toBe("low");
  });
});

describe("the priority markers on a message", () => {
  it("marks Low and Urgent, and Normal shows nothing", () => {
    expect(row("low")).toMatch(/<span [^>]*data-tone="neutral"[^>]*class="[^"]*\bui-badge\b[^"]*">Low<\/span>/);
    expect(row("urgent")).toMatch(/<span [^>]*data-tone="danger"[^>]*class="[^"]*\bui-badge\b[^"]*">Urgent<\/span>/);
    expect(row("normal")).not.toContain("ui-badge");
    // The marker sits inline after the time.
    expect(row("urgent").indexOf("</time>")).toBeLessThan(row("urgent").indexOf("Urgent</span>"));
  });
});

describe("the remembered priority (M-2)", () => {
  const value = () => { const data = new Map<string, string>(); return new LocalValue("p", () => ({getItem: (key) => data.get(key) ?? null, setItem: (key, v) => void data.set(key, v)})); };
  it("starts at Normal and keeps the last non-urgent choice, never Urgent", () => {
    const store = value();
    expect(readLastPriority(store)).toBe("normal");
    rememberPriority("low", store);
    expect(readLastPriority(store)).toBe("low");
    rememberPriority("urgent", store);
    expect(readLastPriority(store)).toBe("low");
  });
  it("keeps it for the page when storage is unavailable", () => {
    const store = new LocalValue("p", () => undefined);
    rememberPriority("low", store);
    expect(readLastPriority(store)).toBe("low");
  });
});

describe("AT-457 the chevron's gap", () => {
  const css = (name: string) => readFileSync(new URL(`./${name}`, import.meta.url), "utf8");
  it("the composer's priority select reserves a clear end gap, and the phone select sizes to its choices", () => {
    expect(css("shadcn.css")).toMatch(/\.composer \.priority-field select\[data-slot="native-select"\] \{ padding-inline-end: var\(--space-10\); \}/);
    const phone = css("phone.css").split("\n").find((line) => line.includes(".composer .priority-field select {"))!;
    expect(phone).toContain("width: auto !important");
    expect(phone).toContain("padding-block: 0 !important");
    expect(phone).toContain("padding-inline: var(--space-2_5) var(--space-10) !important");
  });
});
