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
    expect(markup).not.toContain('aria-label="Browser name"');expect(markup).toContain('>Pair browser</button>');
    expect(markup).not.toContain('Windows - Chrome');
  } finally {vi.unstubAllGlobals();}
});
it("a proof-only retry exposes no code redemption action", () => {
  vi.stubGlobal("navigator", {userAgent:"Windows Chrome/123 Safari/4"});
  try {
    const markup = renderToStaticMarkup(<PairingView entry={{projectID:"p",publicPrefix:"/public/"}} retryLocator={`/public/c/${"n".repeat(43)}/`} initialError="Could not return to the project. Try again." onComplete={() => {}} />);
    expect(markup).toContain('aria-label="Return to project"');expect(markup).toContain('>Try again</button>');
    expect(markup).not.toContain('aria-label="Enter code"');expect(markup).not.toContain('>Pair browser</button>');
  } finally {vi.unstubAllGlobals();}
});

it("IBF X-8 keeps code entry available beside the memory-only storage notice",()=>{
 vi.stubGlobal("navigator",{userAgent:"Chrome"});
 try {
  const notice="This browser cannot remember the project address. This tab can continue; reloading may require pairing again.";
  const markup=renderToStaticMarkup(<PairingView entry={{projectID:"p",publicPrefix:"/p/"}} initialNotice={notice} onComplete={()=>{}}/>);
  expect(markup).toContain(notice);expect(markup).toContain('role="status"');
  expect(markup).toContain('>Pair browser</button>');expect(markup).not.toContain('role="alert"');
 }finally{vi.unstubAllGlobals();}
});
