import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {composerPriorities, createMessageRequest, priorityAfterSend, priorityExplanations} from "./composition";
import {MessageRow} from "./message-row";
import {PriorityField} from "./priority-field";
import type {Message} from "./types";

const field = (value: "low" | "normal" | "urgent", disabled = false) => renderToStaticMarkup(<PriorityField value={value} disabled={disabled} onChange={() => undefined} />);
const row = (priority: Message["priority"]) => renderToStaticMarkup(<MessageRow message={{id: "msg_1", accepted_sequence: 1, sender_member_id: "mem_a", channel_id: "chn_global", recipient_member_ids: ["mem_b"], priority,
  content: {format: "text/plain", text: "hello"}, created_at: "2026-01-01T00:00:00Z"} as Message} senderName="Ada" recipientNames="Bob" continued={false} time="10:00" fullTime="10:00" receipts={null} composeLocked={false} onReply={() => undefined} />);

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

  it("uses the contracted texts for the tooltip and the description of the selected option", () => {
    expect(priorityExplanations).toEqual({
      low: "No immediate wake; seen on the next read or wake, or when its configured delay expires",
      normal: "Wakes agents within about a minute",
      urgent: "Wakes agents now, steering a busy turn where possible"
    });
    for (const priority of composerPriorities) {
      const markup = field(priority);
      const text = priorityExplanations[priority].replace("'", "&#x27;");
      expect(markup).toContain(`data-tooltip="${text}"`);
      expect(markup).toContain(`<span id="priority-explanation" class="visually-hidden">${text}</span>`);
      expect(markup).toContain('aria-describedby="priority-explanation"');
    }
    // Native option titles are not relied on.
    expect(field("low")).not.toMatch(/<option[^>]*title=/);
  });

  it("is locked while a send is in flight", () => {
    expect(field("low", true)).toMatch(/<select[^>]*disabled=""/);
  });
});

describe("the priority after a send", () => {
  it("returns to Normal only after a success on an unchanged draft", () => {
    expect(priorityAfterSend("low", true, true)).toBe("normal");
    expect(priorityAfterSend("urgent", true, true)).toBe("normal");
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
    expect(row("low")).toContain('<span class="ui-badge" data-tone="neutral">Low</span>');
    expect(row("urgent")).toContain('<span class="ui-badge" data-tone="danger">Urgent</span>');
    expect(row("normal")).not.toContain("ui-badge");
    // The marker sits inline after the time.
    expect(row("urgent").indexOf("</time>")).toBeLessThan(row("urgent").indexOf("Urgent</span>"));
  });
});
