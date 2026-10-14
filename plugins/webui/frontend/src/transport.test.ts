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

describe("HTTPError", () => {
  it("names core's own reason when the response carries one (owner, 2026-10-14)", () => {
    expect(new HTTPError(400, {error: {code: "invalid_request", message: "expected_revision is required"}}).message).toBe("expected_revision is required (400)");
  });
  it("falls back to the status when there is no reason", () => {
    expect(new HTTPError(502).message).toBe("Teamup request failed (502)");
    expect(new HTTPError(400, {error: {message: "   "}}).message).toBe("Teamup request failed (400)");
    expect(new HTTPError(400, "not json").message).toBe("Teamup request failed (400)");
  });
});
