import {renderToStaticMarkup} from "react-dom/server";
import {describe, expect, it} from "vitest";
import {MessageRow, ReplyQuote} from "./message-row";
import type {Message} from "./types";

const base: Message = {id: "msg_1", accepted_sequence: 1, sender_member_id: "mem_a", channel_id: "chn_1", recipient_member_ids: ["mem_b"], priority: "normal",
  content: {format: "text/plain", text: "hello"}, created_at: "2026-01-01T00:00:00Z"};
const row = (message: Message, extra: Partial<Parameters<typeof MessageRow>[0]> = {}) => renderToStaticMarkup(<MessageRow message={message} senderName="Ada" recipientNames="Bob"
  continued={false} time="10:00" fullTime="10:00" receipts={null} composeLocked={false} onReply={() => undefined} {...extra} />);
const mail: Message = {...base, id: "msg_mail", sender_label: "Teamup", regarding_message_id: "msg_original"};

describe("W5-3 the end marker", () => {
  it("sits after the body and attachments and before reactions and the footer, unique to its message", () => {
    const markup = row(base, {attachments: <i className="attachments" />, reactions: <i className="reactions" />, receipts: <i className="receipts" />});
    const marker = '<span class="seen-marker" aria-hidden="true" data-seen-id="msg_1"></span>';
    expect(markup).toContain(marker);
    expect(markup.match(/seen-marker/g)).toHaveLength(1);
    expect(markup).not.toContain("data-message-id");
    expect(markup.indexOf('class="attachments"')).toBeLessThan(markup.indexOf(marker));
    expect(markup.indexOf(marker)).toBeLessThan(markup.indexOf('class="reactions"'));
    expect(markup.indexOf('class="reactions"')).toBeLessThan(markup.indexOf("<footer>"));
  });
});

describe("W5-4 missing originals", () => {
  it("says the original isn't available", () => {
    const markup = renderToStaticMarkup(<ReplyQuote reply={{state: "missing"}} />);
    expect(markup).toContain("The original message isn&#x27;t available.");
    expect(markup).not.toContain("no longer exists");
  });
});

describe("W5-5 Teamup mail's link", () => {
  it("shows Open the message only for mail about a message, between the body and the attachments", () => {
    const markup = row(mail, {onOpenRegarding: async () => true, attachments: <i className="attachments" />});
    expect(markup).toContain(">Open the message</button>");
    expect(markup.indexOf("message-body")).toBeLessThan(markup.indexOf("Open the message"));
    expect(markup.indexOf("Open the message")).toBeLessThan(markup.indexOf('class="attachments"'));
    expect(row(base, {onOpenRegarding: async () => true})).not.toContain("Open the message");
  });
});

describe("W5-6 no answering Teamup", () => {
  it("disables Reply and Reply all with the refusal as tooltip and description, and only for Teamup mail", () => {
    const text = "Messages from Teamup can&#x27;t be answered.";
    const markup = row(mail);
    for (const name of ["Reply", "Reply all"]) {
      const button = new RegExp(`<button[^>]*aria-label="${name}"[^>]*>`).exec(markup)![0];
      expect(button).toContain("disabled");
      expect(button).toContain(`data-tooltip="${text}"`);
      expect(button).toMatch(/aria-describedby="[^"]+"/);
    }
    const id = /aria-describedby="([^"]+)"/.exec(markup)![1];
    expect(markup).toContain(`<span id="${id}" class="visually-hidden" aria-hidden="true">${text}</span>`);
    expect(row(base)).not.toContain("aria-describedby");
  });
});

describe("W5-7 pre-landing copy", () => {
  it("keeps the Low badge and has no wake line", () => {
    const markup = row({...base, priority: "low"});
    expect(markup).toContain(">Low</span>");
    expect(markup).not.toContain("low-explanation");
    expect(markup).not.toContain("next read or wake");
  });
});
