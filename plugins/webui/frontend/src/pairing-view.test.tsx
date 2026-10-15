import {expect, it, vi} from "vitest";
import {renderToStaticMarkup} from "react-dom/server";
import {PairingView} from "./pairing-view";
it("verification exposes one native raw code field and no device-name field before verification", () => {
  vi.stubGlobal("navigator", {userAgent:"Windows Chrome/123 Safari/4"});
  try {
    const markup = renderToStaticMarkup(<PairingView entry={{projectID:"p",publicPrefix:"/public/"}} onComplete={() => {}} />);
    expect(markup.match(/<input /g)).toHaveLength(1);
    expect(markup).toContain('placeholder="XXXX-XXXX"');expect(markup).toContain('autoComplete="one-time-code"');
    expect(markup).toContain('inputMode="text"');expect(markup).not.toContain('maxLength=');
    expect(markup).not.toContain('aria-label="Browser name"');expect(markup).toContain('>Verify</button>');
    expect(markup).not.toContain('Windows - Chrome');
  } finally {vi.unstubAllGlobals();}
});
