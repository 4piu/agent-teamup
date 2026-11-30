import {describe, expect, it, vi} from "vitest";
import {formatResumeTime, formatTime, fullTime} from "./time-format";

const utc = {timeZone: "UTC", locale: "en-GB"};
const now = Date.parse("2026-10-20T14:30:00Z"); // a Tuesday
const at = (value: string, extra: object = {}) => formatTime(value, {...utc, now, ...extra});
const ago = (milliseconds: number) => formatTime(now - milliseconds, {...utc, now});

describe("formatTime", () => {
  it("says now within 45 s either way", () => {
    expect(ago(0)).toBe("now");
    expect(ago(44_000)).toBe("now");
    expect(ago(-44_000)).toBe("now");
  });
  it("counts minutes from 45 s, at least one, up to an hour", () => {
    expect(ago(45_000)).toBe("1 min");
    expect(ago(59_000)).toBe("1 min");
    expect(ago(60_000)).toBe("1 min");
    expect(ago(119_000)).toBe("1 min");
    expect(ago(120_000)).toBe("2 min");
    expect(ago(59 * 60_000 + 59_000)).toBe("59 min");
  });
  it("switches to the local time at 60 min on the same day", () => {
    expect(ago(60 * 60_000)).toBe("13:30");
    expect(at("2026-10-20T00:00:00Z")).toBe("00:00");
  });
  it("never writes a future time as in N min: past 45 s it is absolute", () => {
    expect(at("2026-10-20T14:31:00Z")).toBe("14:31");
    expect(at("2026-10-21T09:00:00Z")).toBe("21 Oct");
    expect(at("2027-01-05T09:00:00Z")).toBe("5 Jan 2027");
  });
  it("uses the weekday and time for an earlier day within the previous 6 local days, and the date from the 7th", () => {
    expect(at("2026-10-19T14:02:00Z")).toBe("Mon 14:02");
    expect(at("2026-10-14T23:59:00Z")).toBe("Wed 23:59"); // 6 days back
    expect(at("2026-10-13T23:59:00Z")).toBe("13 Oct"); // 7 days back
  });
  it("starts a new local day at local midnight", () => {
    const early = Date.parse("2026-10-20T00:20:00Z");
    expect(formatTime("2026-10-19T23:50:00Z", {...utc, now: early})).toBe("30 min");
    expect(formatTime("2026-10-19T22:00:00Z", {...utc, now: early})).toBe("Mon 22:00");
    expect(formatTime("2026-10-20T00:01:00Z", {...utc, now: Date.parse("2026-10-20T01:30:00Z")})).toBe("00:01");
  });
  it("uses the date in the same year and the year across a year change", () => {
    expect(at("2026-01-02T09:00:00Z")).toBe("2 Jan");
    expect(at("2025-12-31T09:00:00Z")).toBe("31 Dec 2025");
    expect(formatTime("2025-12-31T23:00:00Z", {...utc, now: Date.parse("2026-01-01T09:00:00Z")})).toBe("Wed 23:00");
  });
  it("counts local days by date, not by 24-hour blocks, across a DST change", () => {
    const newYork = {timeZone: "America/New_York", locale: "en-US"};
    // DST began at 02:00 on Sunday 2026-03-08, so that local day was 23 hours long.
    const sunday = Date.parse("2026-03-08T16:00:00Z"); // 12:00 EDT
    expect(formatTime("2026-03-07T17:00:00Z", {...newYork, now: sunday})).toBe("Sat 12:00 PM");
    expect(formatTime("2026-03-08T05:30:00Z", {...newYork, now: sunday})).toBe("12:30 AM");
    expect(formatTime("2026-03-02T17:00:00Z", {...newYork, now: sunday})).toBe("Mon 12:00 PM"); // 6 local days back, though only 6 days less an hour
    expect(formatTime("2026-03-01T17:00:00Z", {...newYork, now: sunday})).toBe("Mar 1"); // 7 local days back
  });
  it("follows the viewer's time zone for the day", () => {
    const tokyo = {timeZone: "Asia/Tokyo", locale: "en-GB", now: Date.parse("2026-10-20T16:00:00Z")}; // 01:00 on the 21st in Tokyo
    expect(formatTime("2026-10-20T14:30:00Z", tokyo)).toBe("Tue 23:30");
  });
  it("returns an unparseable value as given", () => {
    expect(formatTime("not a time", {now})).toBe("not a time");
  });
  it("accepts a Date and an epoch number", () => {
    expect(formatTime(new Date(now - 5 * 60_000), {...utc, now})).toBe("5 min");
    expect(formatTime(now - 5 * 60_000, {...utc, now: new Date(now)})).toBe("5 min");
  });
});

describe("fullTime", () => {
  it("is the full localised date and time", () => {
    expect(fullTime("2026-10-20T14:02:00Z", {...utc})).toBe("Tuesday, 20 October 2026 at 14:02");
    expect(fullTime("2026-10-20T14:02:00Z", {timeZone: "UTC", locale: "en-US"})).toBe("Tuesday, October 20, 2026 at 2:02 PM");
  });
  it("returns an unparseable value as given", () => expect(fullTime("nope")).toBe("nope"));
});

describe("formatResumeTime (AUTORESUME L-15)", () => {
  it("is the clock time on the same local day, and weekday plus clock time on another", () => {
    expect(formatResumeTime("2026-10-20T16:00:00Z", {...utc, now})).toBe("16:00");
    expect(formatResumeTime("2026-10-21T08:05:00Z", {...utc, now})).toBe("Wed 08:05");
    expect(formatResumeTime("2026-10-26T08:05:00Z", {...utc, now})).toBe("Mon 08:05");
  });
  it("is given a time within the next minute as that time, never as now", () => {
    expect(formatResumeTime("2026-10-20T14:30:20Z", {...utc, now})).toBe("14:30");
  });
});

describe("AT-399 formatter reuse", () => {
  it("builds each Intl.DateTimeFormat once however many times are shown", () => {
    const real = Intl.DateTimeFormat;
    let built = 0;
    vi.stubGlobal("Intl", {...Intl, DateTimeFormat: function (this: unknown, ...args: ConstructorParameters<typeof Intl.DateTimeFormat>) { built++; return new real(...args); }});
    try {
      const options = {now: Date.parse("2026-11-30T12:00:00Z"), timeZone: "Asia/Tokyo", locale: "en-US"};
      const first = [formatTime("2026-11-30T08:00:00Z", options), fullTime("2026-11-30T08:00:00Z", options)];
      const afterFirst = built;
      expect(afterFirst, "the first use builds them").toBeGreaterThan(0);
      for (let index = 0; index < 50; index++) expect([formatTime("2026-11-30T08:00:00Z", options), fullTime("2026-11-30T08:00:00Z", options)]).toEqual(first);
      expect(built, "no formatter is built for repeated times").toBe(afterFirst);
    } finally { vi.unstubAllGlobals(); }
  });
});
