import {describe, expect, it} from "vitest";
import {HTTPError, localAnswer, TransportResponseLostError} from "./transport";

describe("localAnswer", () => {
  it("keeps the Web UI process's stated failure even when a 5xx was classed as possibly lost", () => {
    const stated = new HTTPError(500, {error: {code: "project_unwritable", message: "project.json is not writable"}});
    expect(localAnswer(new TransportResponseLostError(stated))).toBe(stated);
    expect(localAnswer(stated)).toBe(stated);
  });
  it("leaves a network failure without an answer", () => {
    expect(localAnswer(new TransportResponseLostError(new TypeError("Failed to fetch")))).toBeUndefined();
    expect(localAnswer(new Error("other"))).toBeUndefined();
  });
});
