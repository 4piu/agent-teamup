import {HTTPError, TransportResponseLostError} from "./transport";
import {locatorStorageKey} from "./browser-storage";

export interface ProjectEntry {projectID: string; publicPrefix: string}
export interface EntryRoute {entry: ProjectEntry; authenticatedPath?: string}
export const uncertainPairing = "Pairing may have succeeded. Try returning to the project; otherwise enter the current code again.";
export const storageNotice = "This browser cannot remember the project address. This tab can continue; reloading may require pairing again.";
export class BrowserStorageUnavailableError extends Error {
  constructor() {super("Browser storage is unavailable. Enter the current code to pair.");}
}
export type Fetcher = typeof fetch;
export function locatorKey(entry: ProjectEntry): string {
  return locatorStorageKey(entry);
}
export function validPrefix(value: unknown): value is string {
  return typeof value === "string" && value.startsWith("/") && !value.startsWith("//") && value.endsWith("/") &&
    !/[\\%?#\u0000-\u0020]/.test(value) && !value.split("/").some(part => part === "." || part === "..");
}
export function validLocator(value: unknown, entry: ProjectEntry): value is string {
  if (typeof value !== "string" || !validPrefix(value) || !value.startsWith(entry.publicPrefix)) return false;
  return /^c\/[A-Za-z0-9_-]{43}\/$/.test(value.slice(entry.publicPrefix.length));
}
export async function launcherJSON<T>(fetcher: Fetcher, path: string, init?: RequestInit): Promise<T> {
  let response: Response;
  try {response = await fetcher(path, {...init, credentials: "same-origin", cache: "no-store"});}
  catch (cause) {throw new TransportResponseLostError(cause);}
  let value: unknown;
  try {value = await response.json();} catch (cause) {
    if (!response.ok) throw new HTTPError(response.status);
    throw new TransportResponseLostError(cause);
  }
  if (!response.ok) throw new HTTPError(response.status, value);
  return value as T;
}
/** Auth surfaces show the launcher's safe reason, not internal HTTP suffixes. */
export function authMessage(error: unknown, fallback: string): string {
  console.warn("Teamup entry failed", error);
  if (error instanceof HTTPError) {
    const message = (error.document as {error?: {message?: unknown}})?.error?.message;
    return typeof message === "string" && message.trim() ? message.trim() : fallback;
  }
  if (error instanceof TransportResponseLostError) return fallback;
  return error instanceof Error ? error.message : fallback;
}
function entryFailure(reason: unknown, message: string): Error {
  console.warn("Teamup entry check failed", reason);
  return new Error(message);
}
const notProjectAddress = "This isn't a Teamup project address. Open the address Teamup printed when it started.";
async function metadata(fetcher: Fetcher, prefix: string): Promise<ProjectEntry> {
  const data = await launcherJSON<{project_id?: unknown; public_prefix?: unknown}>(fetcher, `${prefix}entry`);
  if (!data || typeof data.project_id !== "string" || !data.project_id || !validPrefix(data.public_prefix) || data.public_prefix !== prefix) throw entryFailure({reason: "The project entry response is invalid.", data}, "Could not connect. Try the project address again.");
  return {projectID: data.project_id, publicPrefix: data.public_prefix};
}
// Decision: metadata before pathname syntax; serves legal public prefixes that
// themselves end in c/<namespace>/. Evidence: P/entry exists, A/entry is 404.
// Alternative: suffix-only classification mistakes P for A. Cost: one 404 at A.
export async function resolveEntry(path: string, fetcher: Fetcher): Promise<EntryRoute> {
  if (!validPrefix(path)) throw entryFailure({reason: "Not a project address", path}, notProjectAddress);
  try {return {entry: await metadata(fetcher, path)};}
  catch (error) {if (!(error instanceof HTTPError && error.status === 404)) throw error;}
  const match = /^(.*\/)c\/[A-Za-z0-9_-]{43}\/$/.exec(path);
  if (!match) throw entryFailure({reason: "Not a project address", path}, notProjectAddress);
  return {entry: await metadata(fetcher, match[1]), authenticatedPath: path};
}
export async function proveLocator(path: string, entry: ProjectEntry, fetcher: Fetcher): Promise<void> {
  if (!validLocator(path, entry)) throw new Error("The remembered project address is invalid. Enter the current code again.");
  const proof = await launcherJSON<{project_id?: unknown; client_id?: unknown; activation_required?: unknown}>(fetcher, `${path}browser-session`);
  if (!proof || proof.project_id !== entry.projectID || typeof proof.client_id !== "string" || !/^wcl_[0-9a-f]{32}$/.test(proof.client_id) || proof.activation_required !== true) throw entryFailure({reason: "The remembered address does not match this project.", proof}, "Pair this browser again with the current code.");
}
export function browserStorage(): Storage {
  try {return window.localStorage;} catch {throw new BrowserStorageUnavailableError();}
}
export function readLocator(storage: Storage, entry: ProjectEntry): string | null {
  let value: string | null;
  try {value = storage.getItem(locatorKey(entry));} catch {throw new BrowserStorageUnavailableError();}
  if (value !== null && !validLocator(value, entry)) throw new Error("The remembered project address is invalid. Enter the current code again.");
  return value;
}
export async function pairBrowser(entry: ProjectEntry, name: string, code: string, fetcher: Fetcher): Promise<string> {
  let result: {authenticated_path?: unknown; client_id?: unknown};
  try {result = await launcherJSON(fetcher, `${entry.publicPrefix}pair`, {method: "POST", headers: {"Content-Type": "application/json"}, body: JSON.stringify({name, code})});}
  catch (error) {
    const definitive = error instanceof HTTPError && ["trust_unwritable", "pairing_unavailable", "stopping"].includes((error.document as {error?: {code?: string}})?.error?.code ?? "");
    if (error instanceof TransportResponseLostError || (error instanceof HTTPError && error.status >= 500 && !definitive)) throw new Error(uncertainPairing);
    throw error;
  }
  if (!result || !validLocator(result.authenticated_path, entry) || typeof result.client_id !== "string" || !/^wcl_[0-9a-f]{32}$/.test(result.client_id)) throw new Error(uncertainPairing);
  return result.authenticated_path;
}
