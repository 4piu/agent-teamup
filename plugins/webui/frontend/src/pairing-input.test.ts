import {expect, it} from "vitest";
import {defaultBrowserName, normalizedPairingCode} from "./pairing-input";
it("accepts only the server alphabet and ASCII separators without truncating or converting lookalikes", () => {
  expect(normalizedPairingCode("ab12-cd34")).toBe("AB12CD34");
  expect(normalizedPairingCode(" ab12 cd34 ")).toBe("AB12CD34");
  for (const value of ["AB12CD345", "AB12CD3", "AB12_CD34", "AB12\tCD34", "AB12\u00a0CD34", "AB12CD3O", "AB12CD3I", "ＡB12CD34", "AB12CD3ß", "AB12CDß"]) {
    expect(() => normalizedPairingCode(value)).toThrow("eight-character code");
  }
});
it("uses coarse browser precedence and best-effort OS labels without versions", () => {
  expect(defaultBrowserName({userAgent:"Windows Chrome/123 Safari/4 Edg/123"})).toBe("Windows - Edge");
  expect(defaultBrowserName({userAgent:"Android Chrome/123 OPR/4"})).toBe("Android - Opera");
  expect(defaultBrowserName({userAgent:"iPhone Mac OS X AppleWebKit CriOS/123 Safari/4"})).toBe("iOS - Chrome");
  expect(defaultBrowserName({userAgent:"Macintosh Safari/123",platform:"MacIntel",maxTouchPoints:5})).toBe("iOS - Safari");
  expect(defaultBrowserName({userAgent:"Linux Firefox/123"})).toBe("Linux - Firefox");
  expect(defaultBrowserName({userAgent:"Windows unknown"})).toBe("Windows");
  expect(defaultBrowserName({userAgent:""})).toBe("Browser");
});
