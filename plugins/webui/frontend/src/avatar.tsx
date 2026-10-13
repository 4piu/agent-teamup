import {createAvatar} from "@dicebear/core";
import * as thumbs from "@dicebear/thumbs";
import {createContext, useContext} from "react";
import {localAnswer, type RoomTransport} from "./transport";

/** Pictures chosen in Edit details, saved in the Web UI's project config. */
export interface AvatarChoices { revision: number; members: Record<string, {seed: string}> }

const cache = new Map<string, string>();
function avatarURI(seed: string): string {
  let uri = cache.get(seed);
  if (!uri) {
    uri = createAvatar(thumbs, {seed, radius: 20}).toDataUri();
    cache.set(seed, uri);
  }
  return uri;
}

export const AvatarContext = createContext<AvatarChoices["members"]>({});

/** The seed a member's picture is drawn from: the chosen one, else the member ID. */
export function useAvatarSeed(memberID: string): string { return useAvatarChoice(memberID) ?? memberID; }
/** The seed chosen for a member, or null for its default picture. */
export function useAvatarChoice(memberID: string): string | null { return useContext(AvatarContext)[memberID]?.seed ?? null; }

/**
 * A member's avatar (owner, 2026-10-13): DiceBear "thumbs" (artwork CC0,
 * code MIT, bundled, no network). It is drawn from the picture chosen in
 * Edit details, or from the member's ID, so every viewer of this project sees
 * the same one. Decorative: the name beside it is the accessible text.
 */
export function Avatar({memberID, size = 32}: {memberID: string; size?: number}) {
  return <AvatarImage seed={useAvatarSeed(memberID)} size={size} />;
}

export function AvatarImage({seed, size = 32}: {seed: string; size?: number}) {
  return <img className="member-avatar" src={avatarURI(seed)} width={size} height={size} alt="" aria-hidden="true" />;
}

/** A fresh random seed for a picture option. */
export function randomSeed(): string {
  const bytes = crypto.getRandomValues(new Uint8Array(8));
  return Array.from(bytes, (byte) => byte.toString(36).padStart(2, "0")).join("").slice(0, 12);
}

/**
 * The project's picture choices, read from the Web UI process. A save names
 * the picture it replaces; if that member's picture changed elsewhere in
 * between, it is refused and the store takes the current list. Lists apply
 * forward only by revision, so a slow read never undoes a newer save.
 */
export class AvatarStore {
  private choices: AvatarChoices = {revision: 0, members: {}};
  private readonly listeners = new Set<() => void>();
  constructor(private readonly transport: RoomTransport) {}
  current(): AvatarChoices { return this.choices; }
  subscribe(listener: () => void): () => void { this.listeners.add(listener); return () => this.listeners.delete(listener); }
  private set(choices: AvatarChoices): void {
    if (choices.revision < this.choices.revision) return;
    this.choices = choices;
    for (const listener of this.listeners) listener();
  }
  private failure?: string;
  /** Why the last read failed (for example a malformed avatars.json), or undefined. */
  loadError(): string | undefined { return this.failure; }
  /** Reads the list; when it cannot, members keep their default pictures and Edit details says why. */
  async load(): Promise<void> {
    try { const choices = await this.transport.fetchJSON<AvatarChoices>("/avatars"); this.failure = undefined; this.set(choices); this.notify(); }
    catch (error) {
      const document = localAnswer(error)?.document as {error?: {message?: string}} | undefined;
      this.failure = document?.error?.message ?? "The pictures could not be read.";
      this.notify();
    }
  }
  private notify(): void { for (const listener of this.listeners) listener(); }
  /** expected: the chosen seed the editor started from, or null for the default. */
  async save(memberID: string, expected: string | null, seed: string | null): Promise<void> {
    try {
      this.set(await this.transport.fetchJSON<AvatarChoices>("/avatars", {method: "PUT", headers: {"Content-Type": "application/json"},
        body: JSON.stringify({member_id: memberID, expected_seed: expected, seed})}));
    } catch (error) {
      const answer = localAnswer(error);
      if (answer) {
        const document = answer.document as {error?: {message?: string}; current?: AvatarChoices} | undefined;
        if (document?.current) this.set(document.current);
        throw new Error(document?.error?.message ?? "The picture was not saved.");
      }
      throw error;
    }
  }
}
