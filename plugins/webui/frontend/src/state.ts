import type {Channel, ConnectionState, Delivery, DeliveryMethodRequest, DeliveryPage, LiveMember, LiveSnapshot, Message, MessageAdmissionResponse, MessageCreateRequest, MessagePage, RedeliveryResponse, RoomSnapshot, RoomView} from "./types";
import {RuntimeController} from "./runtime";
import {browserURL, createBrowserTransport, HTTPError, TransportResponseLostError, type BrowserSession, type EventSourceLike, type RoomTransport} from "./transport";
export {createBrowserTransport, HTTPError, TransportResponseLostError};
export type {BrowserSession, EventSourceLike, RoomTransport};

const historyPageSize = 40;
const reconnectMaximumMilliseconds = 10_000;

export async function establishBrowserSession(): Promise<BrowserSession> {
  const secret = window.location.hash.slice(1);
  window.history.replaceState(null, "", window.location.pathname);
  const response = secret
    ? await fetch(browserURL("/bootstrap"), {
        method: "POST",
        credentials: "same-origin",
        headers: {"Content-Type": "application/json"},
        body: JSON.stringify({secret})
      })
    : await fetch(browserURL("/browser-session"), {credentials: "same-origin"});
  if (!response.ok) {
    throw new Error(secret
      ? "The launch link is invalid or already used."
      : "This tab is not connected to an active Teamup launch.");
  }
  const document = await response.json() as {csrf_token?: unknown};
  if (typeof document.csrf_token !== "string" || document.csrf_token.length === 0) {
    throw new Error("The browser session response is invalid.");
  }
  return {csrfToken: document.csrf_token};
}

function activeChannels(snapshot: RoomSnapshot): Channel[] {
  return snapshot.channels.filter((channel) => channel.status !== "archived" && !channel.archived_at);
}

export function initialChannel(snapshot: RoomSnapshot, prior?: string): string | undefined {
  const channels = activeChannels(snapshot);
  if (prior && channels.some((channel) => channel.id === prior)) return prior;
  return channels.find((channel) => channel.global)?.id ?? channels[0]?.id;
}

export function replaceLiveMember(live: LiveSnapshot, member: LiveMember): LiveSnapshot {
  return {
    ...live,
    members: [...live.members.filter((current) => current.member_id !== member.member_id), member]
  };
}

function validLiveSnapshot(value: LiveSnapshot): boolean {
  return typeof value === "object" && value !== null && Array.isArray(value.members) &&
    typeof value.runtime === "object" && value.runtime !== null && typeof value.runtime.state === "string";
}

function validLiveMember(value: LiveMember): boolean {
  return typeof value === "object" && value !== null && typeof value.member_id === "string" &&
    value.member_id.length > 0 && typeof value.online === "boolean";
}

function mergeMessages(current: Message[], older: Message[]): Message[] {
  const byID = new Map<string, Message>();
  for (const message of [...older, ...current]) byID.set(message.id, message);
  return [...byID.values()].sort((left, right) => left.accepted_sequence - right.accepted_sequence);
}

function parseEvent<T>(event: MessageEvent<string>): T {
  return JSON.parse(event.data) as T;
}

export class RoomController {
  private state: RoomView = {connection: "connecting", messages: [], deliveries: {}, hasMore: false, loadingOlder: false};
  private readonly listeners = new Set<(state: RoomView) => void>();
  private source?: EventSourceLike;
  private generation = 0;
  private durableCursor = 0;
  private stopped = false;
  private retry = 0;
  private retryTimer?: number;
  private refetchTimer?: number;
  private channelRequest = 0;
  private uncertainSubmission?: {request: MessageCreateRequest; idempotencyKey: string};

  readonly runtime: RuntimeController;

  constructor(private readonly transport: RoomTransport) { this.runtime = new RuntimeController(transport); }

  subscribe(listener: (state: RoomView) => void): () => void {
    this.listeners.add(listener);
    listener(this.state);
    return () => this.listeners.delete(listener);
  }

  current(): RoomView { return this.state; }

  async start(): Promise<void> {
    await this.resynchronize("connecting");
  }

  stop(): void {
    this.stopped = true;
    this.generation++;
    this.source?.close();
    if (this.retryTimer !== undefined) this.transport.cancelLater(this.retryTimer);
    if (this.refetchTimer !== undefined) this.transport.cancelLater(this.refetchTimer);
    this.runtime.stop();
  }

  async selectChannel(channelID: string): Promise<void> {
    if (!this.state.snapshot || this.state.selectedChannelID === channelID) return;
    if (!activeChannels(this.state.snapshot).some((channel) => channel.id === channelID)) return;
    const request = ++this.channelRequest;
    this.patch({selectedChannelID: channelID, messages: [], hasMore: false, olderCursor: undefined, loadingOlder: true, error: undefined});
    try {
      const page = await this.fetchHistory(channelID, this.state.snapshot.through_sequence);
      const deliveries = await this.fetchDeliveriesForMessages(page.messages);
      if (request !== this.channelRequest || this.stopped) return;
      this.patch({...historyState(page), deliveries});
    } catch (error) {
      if (request !== this.channelRequest || this.stopped) return;
      this.patch({loadingOlder: false, error: describeError(error)});
    }
  }

  async loadOlder(): Promise<void> {
    const {selectedChannelID, olderCursor, loadingOlder, hasMore} = this.state;
    if (!selectedChannelID || olderCursor === undefined || loadingOlder || !hasMore) return;
    const request = this.channelRequest;
    this.patch({loadingOlder: true});
    try {
      const page = await this.fetchHistory(selectedChannelID, olderCursor);
      const deliveries = await this.fetchDeliveriesForMessages(page.messages);
      if (request !== this.channelRequest || this.state.selectedChannelID !== selectedChannelID || this.stopped) return;
      this.patch({...historyState(page), messages: mergeMessages(this.state.messages, page.messages), deliveries: {...this.state.deliveries, ...deliveries}});
    } catch (error) {
      if (request !== this.channelRequest || this.state.selectedChannelID !== selectedChannelID || this.stopped) return;
      this.patch({loadingOlder: false, error: describeError(error)});
    }
  }

  async submitMessage(request: MessageCreateRequest): Promise<MessageAdmissionResponse> {
    if (this.state.submission) throw new Error("Resolve the previous exact message submission before sending another message.");
    const pending = {request: structuredClone(request), idempotencyKey: crypto.randomUUID()};
    this.uncertainSubmission = pending;
    return await this.performMessageSubmission(pending);
  }

  async retryUncertainMessage(): Promise<MessageAdmissionResponse> {
    if (!this.uncertainSubmission || this.state.submission?.state !== "uncertain") {
      throw new Error("There is no uncertain message submission to retry.");
    }
    return await this.performMessageSubmission(this.uncertainSubmission);
  }

  discardUncertainMessage(): void {
    if (this.state.submission?.state !== "uncertain") return;
    this.uncertainSubmission = undefined;
    this.patch({submission: undefined});
  }

  async redeliver(message: Message, predecessor: Delivery, method: DeliveryMethodRequest): Promise<{delivery: Delivery; raced: boolean}> {
    const idempotencyKey = crypto.randomUUID();
    try {
      const response = await this.transport.fetchJSON<RedeliveryResponse>(`/api/v1/messages/${encodeURIComponent(message.id)}/deliveries`, {
        method: "POST",
        headers: {"Content-Type": "application/json", "Idempotency-Key": idempotencyKey},
        body: JSON.stringify({
          recipient_member_id: predecessor.recipient_member_id,
          predecessor_delivery_id: predecessor.id,
          method
        })
      });
      this.mergeDelivery(response.delivery);
      this.patch({deliveryNotice: "Redelivery admitted."});
      return {delivery: response.delivery, raced: false};
    } catch (error) {
      if (error instanceof HTTPError && error.status === 409) {
        const latestID = errorLatestDeliveryID(error.document);
        if (latestID) {
          const latest = await this.transport.fetchJSON<Delivery>(`/api/v1/deliveries/${encodeURIComponent(latestID)}`);
          this.mergeDelivery(latest);
          this.patch({deliveryNotice: "Another request already created the latest delivery; showing it now."});
          return {delivery: latest, raced: true};
        }
        const refreshed = await this.fetchDeliveries(message.id);
        this.patch({deliveries: {...this.state.deliveries, [message.id]: refreshed}, deliveryNotice: "Delivery state changed before redelivery; refreshed current state."});
      }
      throw error;
    }
  }

  async refreshDeliveries(messageID: string): Promise<Delivery[]> {
    const deliveries = await this.fetchDeliveries(messageID);
    this.patch({deliveries: {...this.state.deliveries, [messageID]: deliveries}, deliveryNotice: "Delivery state refreshed."});
    return deliveries;
  }

  async createChannel(body: {name: string; description?: string}): Promise<void> { await this.roomMutation("/api/v1/channels", "POST", body, crypto.randomUUID()); }
  async updateChannel(channelID: string, body: {expected_revision: number; name: string; description: string}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}`, "PATCH", body); }
  async archiveChannel(channelID: string, body: {expected_revision: number}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}:archive`, "POST", body); }
  async deleteChannel(channelID: string, body: {expected_revision: number}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}:delete`, "POST", body); }
  async updateCohort(channelID: string, body: {expected_revision: number; member_ids: string[]}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}/cohort`, "PUT", body); }
  async updateInstruction(channelID: string, body: {expected_revision: number; text: string}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}/instructions`, "PUT", body); }
  async updateMember(memberID: string, body: {expected_revision: number; display_name: string; description: string}): Promise<void> { await this.roomMutation(`/api/v1/members/${encodeURIComponent(memberID)}`, "PATCH", body); }
  async dismissMember(memberID: string): Promise<void> { await this.roomMutation(`/api/v1/members/${encodeURIComponent(memberID)}:dismiss`, "POST"); }
  async restoreMember(memberID: string): Promise<void> { await this.roomMutation(`/api/v1/members/${encodeURIComponent(memberID)}:restore`, "POST"); }
  async updateMemberProfile(memberID: string, body: {expected_revision: number; profile: "worker" | "coordinator"}): Promise<void> { await this.roomMutation(`/api/v1/members/${encodeURIComponent(memberID)}/profile`, "PUT", body); }

  private async roomMutation(path: string, method: string, body?: unknown, idempotencyKey?: string): Promise<void> {
    let failure: unknown;
    try { await this.transport.fetchJSON(path, {method, headers: {...(body === undefined ? {} : {"Content-Type": "application/json"}), ...(idempotencyKey ? {"Idempotency-Key": idempotencyKey} : {})}, ...(body === undefined ? {} : {body: JSON.stringify(body)})}); }
    catch (error) { failure = error; }
    await this.resynchronize("reconnecting");
    if (failure) throw failure;
  }

  private async resynchronize(connection: ConnectionState): Promise<void> {
    if (this.retryTimer !== undefined) {
      this.transport.cancelLater(this.retryTimer);
      this.retryTimer = undefined;
    }
    if (this.refetchTimer !== undefined) {
      this.transport.cancelLater(this.refetchTimer);
      this.refetchTimer = undefined;
    }
    const generation = ++this.generation;
    this.source?.close();
    this.source = undefined;
    const channelRequest = ++this.channelRequest;
    this.patch({connection, error: undefined});
    try {
      const snapshot = await this.transport.fetchJSON<RoomSnapshot>("/api/v1/snapshot");
      if (generation !== this.generation || this.stopped) return;
      const selectedChannelID = initialChannel(snapshot, this.state.selectedChannelID);
      const page = selectedChannelID
        ? await this.fetchHistory(selectedChannelID, snapshot.through_sequence)
        : {messages: [], has_more: false} satisfies MessagePage;
      const deliveries = await this.fetchDeliveriesForMessages(page.messages);
      if (generation !== this.generation || this.stopped) return;
      if (channelRequest !== this.channelRequest) {
        // A user selection made while history was in flight owns the visible
        // channel. Restarting also invalidates that older selection request
        // and binds the latest choice to one fresh snapshot watermark.
        void this.resynchronize("reconnecting");
        return;
      }
      this.durableCursor = snapshot.through_sequence;
      this.patch({snapshot, live: snapshot.live, selectedChannelID, ...historyState(page), deliveries});
      this.openEvents(generation, snapshot.through_sequence);
    } catch (error) {
      if (generation !== this.generation || this.stopped) return;
      this.patch({connection: "disconnected", error: describeError(error)});
      this.scheduleReconnect(generation);
    }
  }

  private async fetchHistory(channelID: string, atOrBefore: number): Promise<MessagePage> {
    const query = new URLSearchParams({
      channel_id: channelID,
      at_or_before_sequence: String(atOrBefore),
      limit: String(historyPageSize)
    });
    return await this.transport.fetchJSON<MessagePage>(`/api/v1/messages?${query}`);
  }

  private async fetchDeliveriesForMessages(messages: Message[]): Promise<Record<string, Delivery[]>> {
    const entries = await Promise.all(messages.map(async (message) => [message.id, await this.fetchDeliveries(message.id)] as const));
    return Object.fromEntries(entries);
  }

  private async fetchDeliveries(messageID: string): Promise<Delivery[]> {
    const deliveries: Delivery[] = [];
    let after = 0;
    do {
      const query = new URLSearchParams({message_id: messageID, limit: "100"});
      if (after > 0) query.set("after_creation_sequence", String(after));
      const page = await this.transport.fetchJSON<DeliveryPage>(`/api/v1/deliveries?${query}`);
      deliveries.push(...page.deliveries);
      const next = page.next_after_creation_sequence ?? 0;
      if (next > 0 && next <= after) throw new Error("Teamup returned an invalid delivery cursor.");
      after = next;
    } while (after > 0);
    return deliveries.sort((left, right) => left.creation_sequence - right.creation_sequence);
  }

  private async performMessageSubmission(pending: {request: MessageCreateRequest; idempotencyKey: string}): Promise<MessageAdmissionResponse> {
    this.patch({submission: {state: "sending", message: "Sending message…"}, error: undefined});
    let response: MessageAdmissionResponse;
    try {
      response = await this.transport.fetchJSON<MessageAdmissionResponse>("/api/v1/messages", {
        method: "POST",
        headers: {"Content-Type": "application/json", "Idempotency-Key": pending.idempotencyKey},
        body: JSON.stringify(pending.request)
      });
    } catch (error) {
      if (error instanceof TransportResponseLostError) {
        this.patch({submission: {state: "uncertain", message: "The message may have been admitted. Retry only this exact request with its existing idempotency key. Discarding the retry token and sending again may create a duplicate."}});
      } else {
        this.uncertainSubmission = undefined;
        this.patch({submission: undefined});
      }
      throw error;
    }
    // Admission is confirmed at this point. Follow-up presentation reads must
    // never turn that successful mutation into an apparently failed send.
    this.uncertainSubmission = undefined;
    const messages = mergeMessages(this.state.messages, [response.message]);
    this.patch({messages, submission: undefined});
    try {
      const deliveries = await this.fetchDeliveries(response.message.id);
      this.patch({deliveries: {...this.state.deliveries, [response.message.id]: deliveries}});
    } catch {
      // A durable invalidation/reconnect will refresh these rows. The caller
      // may safely clear its draft because admission itself was confirmed.
    }
    return response;
  }

  private mergeDelivery(delivery: Delivery): void {
    const current = this.state.deliveries[delivery.message_id] ?? [];
    const merged = [...current.filter((item) => item.id !== delivery.id), delivery]
      .sort((left, right) => left.creation_sequence - right.creation_sequence);
    this.patch({deliveries: {...this.state.deliveries, [delivery.message_id]: merged}});
  }

  private openEvents(generation: number, cursor: number): void {
    const source = this.transport.events(`/api/v1/events?after_sequence=${encodeURIComponent(cursor)}`);
    this.source = source;
    let first = true;
    const current = () => generation === this.generation && !this.stopped && this.source === source;
    const requireSnapshotFirst = (kind: string): boolean => {
      if (!first) return true;
      if (kind === "live.snapshot") {
        first = false;
        return true;
      }
      this.recoverStream(generation, "The room stream did not begin with a live snapshot.");
      return false;
    };

    source.onopen = () => {
      if (current()) this.patch({connection: "reconnecting"});
    };
    source.addEventListener("live.snapshot", (event) => {
      if (!current() || !requireSnapshotFirst("live.snapshot")) return;
      try {
        const live = parseEvent<LiveSnapshot>(event);
        if (!validLiveSnapshot(live)) throw new Error();
        this.retry = 0;
        this.patch({live, connection: "connected", error: undefined});
      } catch {
        this.recoverStream(generation, "The room sent an invalid live snapshot.");
      }
    });
    source.addEventListener("live.member", (event) => {
      if (!current() || !requireSnapshotFirst("live.member") || !this.state.live) return;
      try {
        const member = parseEvent<LiveMember>(event);
        if (!validLiveMember(member)) throw new Error();
        this.patch({live: replaceLiveMember(this.state.live, member)});
      }
      catch { this.recoverStream(generation, "The room sent an invalid member update."); }
    });
    source.addEventListener("live.runtime", (event) => {
      if (!current() || !requireSnapshotFirst("live.runtime") || !this.state.live) return;
      try {
        const runtime = parseEvent<LiveSnapshot["runtime"]>(event);
        if (typeof runtime !== "object" || runtime === null || typeof runtime.state !== "string") throw new Error();
        this.patch({live: {...this.state.live, runtime}});
      }
      catch { this.recoverStream(generation, "The room sent an invalid runtime update."); }
    });
    source.addEventListener("durable.event", (event) => {
      if (!current() || !requireSnapshotFirst("durable.event")) return;
      try {
        const document = parseEvent<{sequence: number}>(event);
        if (!Number.isSafeInteger(document.sequence) || document.sequence < this.durableCursor) throw new Error();
        // The durable stream is at-least-once. An equal sequence is the last
        // event observed again and has no new invalidation to apply.
        if (document.sequence === this.durableCursor) return;
        this.durableCursor = document.sequence;
        this.scheduleAuthoritativeRefetch(generation);
      } catch { this.recoverStream(generation, "The room sent an invalid durable event."); }
    });
    source.addEventListener("durable.cursor", (event) => {
      if (!current() || !requireSnapshotFirst("durable.cursor")) return;
      try {
        const document = parseEvent<{through_sequence: number}>(event);
        if (!Number.isSafeInteger(document.through_sequence) || document.through_sequence < this.durableCursor) throw new Error();
        this.durableCursor = document.through_sequence;
      } catch { this.recoverStream(generation, "The room sent an invalid durable cursor."); }
    });
    source.onmessage = () => {
      if (current()) this.recoverStream(generation, "The room sent an unsupported stream event.");
    };
    source.onerror = () => {
      if (current()) this.recoverStream(generation);
    };
  }

  private recoverStream(generation: number, error?: string): void {
    if (generation !== this.generation || this.stopped) return;
    this.source?.close();
    this.source = undefined;
    this.patch({connection: "disconnected", error});
    this.scheduleReconnect(generation);
  }

  private scheduleReconnect(generation: number): void {
    if (this.retryTimer !== undefined || this.stopped) return;
    const delay = Math.min(250 * (2 ** this.retry++), reconnectMaximumMilliseconds);
    this.retryTimer = this.transport.later(() => {
      this.retryTimer = undefined;
      if (generation === this.generation && !this.stopped) void this.resynchronize("reconnecting");
    }, delay);
  }

  private scheduleAuthoritativeRefetch(generation: number): void {
    if (this.refetchTimer !== undefined || this.stopped) return;
    this.refetchTimer = this.transport.later(() => {
      this.refetchTimer = undefined;
      if (generation === this.generation && !this.stopped) void this.resynchronize("reconnecting");
    }, 50);
  }

  private patch(patch: Partial<RoomView>): void {
    this.state = {...this.state, ...patch};
    for (const listener of this.listeners) listener(this.state);
  }
}

function historyState(page: MessagePage): Pick<RoomView, "messages" | "hasMore" | "olderCursor" | "loadingOlder"> {
  return {
    messages: [...page.messages].sort((left, right) => left.accepted_sequence - right.accepted_sequence),
    hasMore: page.has_more,
    olderCursor: page.next_at_or_before_sequence ?? undefined,
    loadingOlder: false
  };
}

function describeError(error: unknown): string {
  return error instanceof Error ? error.message : "The project room is unavailable.";
}

function errorLatestDeliveryID(document: unknown): string | undefined {
  if (typeof document !== "object" || document === null) return undefined;
  const error = (document as {error?: unknown}).error;
  if (typeof error !== "object" || error === null) return undefined;
  const details = (error as {details?: unknown}).details;
  if (typeof details !== "object" || details === null) return undefined;
  const id = (details as {latest_delivery_id?: unknown}).latest_delivery_id;
  return typeof id === "string" && id.length > 0 ? id : undefined;
}
