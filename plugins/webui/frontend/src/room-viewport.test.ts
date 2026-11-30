import {describe, expect, it} from "vitest";
import {roomViewportBox} from "./room-viewport";

const full = 844;
describe("roomViewportBox (PF-3)", () => {
  it("has no box while the visual viewport is as tall as the layout viewport (keyboard closed, or the layout viewport shrank)", () => {
    expect(roomViewportBox({height: 844, offsetTop: 0, scale: 1}, full)).toBeUndefined();
    expect(roomViewportBox({height: 524, offsetTop: 0, scale: 1}, 524)).toBeUndefined();
  });
  it("is the visual viewport's height at the top when only the visual viewport shrank", () => {
    expect(roomViewportBox({height: 524, offsetTop: 0, scale: 1}, full)).toEqual({height: 524, top: 0});
  });
  it("follows the visual viewport down when the browser moved it", () => {
    expect(roomViewportBox({height: 524, offsetTop: 120, scale: 1}, full)).toEqual({height: 524, top: 120});
    expect(roomViewportBox({height: 524, offsetTop: 320, scale: 1}, full)).toEqual({height: 524, top: 320});
  });
  it("never goes above the layout viewport", () => {
    expect(roomViewportBox({height: 524, offsetTop: -3, scale: 1}, full)).toEqual({height: 524, top: 0});
  });
  it("ignores pinch zoom, which magnifies the layout without reflowing it", () => {
    expect(roomViewportBox({height: 400, offsetTop: 50, scale: 2}, full)).toBeUndefined();
    expect(roomViewportBox({height: 400, offsetTop: 0, scale: 1.01}, full)).toBeUndefined();
  });
  it("keeps the fractional height a browser reports", () => {
    expect(roomViewportBox({height: 523.5, offsetTop: 0.5, scale: 1}, full)).toEqual({height: 523.5, top: 0.5});
  });
});
