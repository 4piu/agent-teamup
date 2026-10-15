import {createContext, useContext, type ReactNode} from "react";
import {browserURL} from "./transport";
const ResourceBase = createContext<string | null>(null);
// Decision: a tree owns its attachment base. Serves: independent authenticated
// sessions. Evidence: links bypass the transport. Alternative: a global selector
// leaks between trees. Cost: one provider at authenticated boot.
export function BrowserResources({base, children}: {base: string; children: ReactNode}) {
  return <ResourceBase.Provider value={base}>{children}</ResourceBase.Provider>;
}
export function useBrowserResource(path: string): string {
  const base = useContext(ResourceBase);
  if (base === null) throw new Error("Authenticated resources are unavailable.");
  return browserURL(path, base);
}
