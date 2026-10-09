import type {Channel, ClearQueueResult, ConnectionState, DeliveryFence, Dismissal, DismissBody, FenceResult, Delivery, DeliveryPage, LiveMember, LiveSnapshot, Message, MessageAdmissionResponse, MessageCreateRequest, MessagePage, RedeliveryResponse, RoomSnapshot, RoomView} from "./types";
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
    members: [...live.members.filter((current) => current.id !== member.id), member]
  };
}

function validLiveSnapshot(value: LiveSnapshot): boolean {
  return typeof value === "object" && value !== null && Array.isArray(value.members) && value.members.every(validLiveMember) &&
    typeof value.runtime === "object" && value.runtime !== null && typeof value.runtime.state === "string";
}

function validLiveMember(value: LiveMember): boolean {
  return typeof value === "object" && value !== null && typeof value.id === "string" && value.id.length > 0 &&
    ["active", "dismissed"].includes(value.membership) && ["idle", "busy", "unavailable", "offline", "unknown", "online"].includes(value.status) &&
    typeof value.delivery_paused === "boolean";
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
  private readonly pendingMessages = new Map<string, {request: MessageCreateRequest; idempotencyKey: string; state: "sending" | "uncertain"}>();
  private readonly pendingRedeliveries = new Map<string, {messageID: string; body: string; key: string}>();
  private readonly pendingMemberActions = new Map<string, {path: string; body: string; key?: string; kind: "clear" | "fence"}>();
  private readonly preparingMembers = new Set<string>();
  private pendingChannelCreation?: {body: string; key: string; request: {name: string; description?: string}};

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
    this.patch({selectedChannelID: channelID, submission: this.messageSubmission(channelID), messages: [], hasMore: false, olderCursor: undefined, loadingOlder: true, error: undefined});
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
    if (this.pendingMessages.has(request.channel_id)) throw new Error("Resolve the previous exact message submission before sending another message.");
    const pending = {request: structuredClone(request), idempotencyKey: crypto.randomUUID(), state: "sending" as const};
    this.pendingMessages.set(request.channel_id, pending);
    return await this.performMessageSubmission(pending);
  }

  async retryUncertainMessage(channelID = this.state.selectedChannelID): Promise<MessageAdmissionResponse> {
    const pending = this.pendingMessages.get(channelID ?? "");
    if (!pending || pending.state !== "uncertain") {
      throw new Error("There is no uncertain message submission to retry.");
    }
    return await this.performMessageSubmission(pending);
  }

  discardUncertainMessage(): void {
    if (this.state.submission?.state !== "uncertain") return;
    this.pendingMessages.delete(this.state.selectedChannelID ?? "");
    this.patch({submission: undefined});
  }

  async redeliver(message: Message, predecessor: Delivery, priority: "normal" | "priority"): Promise<{delivery: Delivery; raced: boolean}> {
    if (this.pendingRedeliveries.has(predecessor.id)) throw new Error("Resolve the existing exact redelivery request first.");
    const pending = {messageID: message.id, body: JSON.stringify({recipient_member_id: predecessor.recipient_member_id,
      predecessor_delivery_id: predecessor.id, priority}), key: crypto.randomUUID()};
    this.pendingRedeliveries.set(predecessor.id, pending);
    return this.performRedelivery(predecessor.id, pending);
  }
  async retryRedelivery(predecessorID: string): Promise<{delivery: Delivery; raced: boolean}> {
    const pending = this.pendingRedeliveries.get(predecessorID);
    if (!pending || this.state.redeliverySubmissions?.[predecessorID]?.state !== "uncertain") throw new Error("No uncertain redelivery to retry.");
    return this.performRedelivery(predecessorID, pending);
  }
  private async performRedelivery(predecessorID: string, pending: {messageID: string; body: string; key: string}): Promise<{delivery: Delivery; raced: boolean}> {
    this.patch({redeliverySubmissions: {...this.state.redeliverySubmissions, [predecessorID]: {state:"sending",message:"Submitting redelivery…"}}});
    try {
      const response = await this.transport.fetchJSON<RedeliveryResponse>(`/api/v1/messages/${encodeURIComponent(pending.messageID)}/deliveries`, {
        method:"POST", headers:{"Content-Type":"application/json","Idempotency-Key":pending.key}, body:pending.body
      });
      this.mergeDelivery(response.delivery);
      this.patch({deliveryNotice:"Redelivery admitted.",deliveryNoticeMessageID:pending.messageID});
      return {delivery:response.delivery,raced:false};
    } catch (error) {
      if (error instanceof TransportResponseLostError) {
        this.patch({redeliverySubmissions:{...this.state.redeliverySubmissions,[predecessorID]:{state:"uncertain",message:"The redelivery may have been admitted. Retry only the exact request."}}});
      } else if (error instanceof HTTPError && error.status === 409) {
        const latestID = errorLatestDeliveryID(error.document);
        if (latestID) {
          const latest = await this.transport.fetchJSON<Delivery>(`/api/v1/deliveries/${encodeURIComponent(latestID)}`);
          this.mergeDelivery(latest);
          this.patch({deliveryNotice:"Another request already created the latest delivery; showing it now.",deliveryNoticeMessageID:pending.messageID});
          return {delivery:latest,raced:true};
        }
        await this.refreshDeliveries(pending.messageID);
      }
      throw error;
    } finally {
      if (this.state.redeliverySubmissions?.[predecessorID]?.state !== "uncertain") {
        this.pendingRedeliveries.delete(predecessorID);
        const submissions = {...this.state.redeliverySubmissions}; delete submissions[predecessorID];
        this.patch({redeliverySubmissions:submissions});
      }
    }
  }

  async pendingQueue(memberID: string): Promise<Delivery[]> {
    return this.fetchMemberDeliveries(memberID, "pending");
  }
  private async fetchMemberDeliveries(memberID: string, state: string): Promise<Delivery[]> {
    const rows: Delivery[] = [];
    let after = 0;
    do {
      const query = new URLSearchParams({recipient_member_id:memberID,state,limit:"100"});
      if (after) query.set("after_creation_sequence",String(after));
      const page = await this.transport.fetchJSON<DeliveryPage>(`/api/v1/deliveries?${query}`);
      rows.push(...page.deliveries);
      const next = page.next_after_creation_sequence ?? 0;
      if (next && next <= after) throw new Error("Invalid queue cursor.");
      after = next;
    } while (after);
    return rows;
  }
  async clearQueue(memberID: string): Promise<ClearQueueResult> {
    if (this.pendingMemberActions.has(memberID) || this.preparingMembers.has(memberID)) throw new Error("Resolve the existing member action first.");
    const pending = {path:`/api/v1/members/${encodeURIComponent(memberID)}/queue:clear`,body:"{}",key:crypto.randomUUID(),kind:"clear" as const};
    this.pendingMemberActions.set(memberID,pending);
    return this.performMemberAction(memberID,pending) as Promise<ClearQueueResult>;
  }
  async setBYOCPause(memberID: string, paused: boolean): Promise<FenceResult> {
    const member = this.state.live?.members.find((item) => item.id === memberID) ?? this.state.snapshot?.members.find((item) => item.id === memberID);
    if (this.state.snapshot?.caller.role !== "operator" || member?.control_mode !== "byoc") throw new Error("Only operator BYOC delivery controls use this action.");
    if (this.pendingMemberActions.has(memberID) || this.preparingMembers.has(memberID)) throw new Error("Resolve the existing member action first.");
    this.preparingMembers.add(memberID);
    this.patch({memberActions:{...this.state.memberActions,[memberID]:{state:"sending",message:"Reading current delivery fence…"}}});
    try {
      const fence = await this.transport.fetchJSON<DeliveryFence>(`/api/v1/members/${encodeURIComponent(memberID)}/delivery-fence`);
      const pending = {path:`/api/v1/members/${encodeURIComponent(memberID)}:${paused ? "fence" : "release"}-deliveries`,
        body:JSON.stringify({expected_revision:fence.revision,operation_token:paused ? crypto.randomUUID() : fence.operation_token}),kind:"fence" as const};
      this.pendingMemberActions.set(memberID,pending);
      return await this.performMemberAction(memberID,pending) as FenceResult;
    } finally {
      this.preparingMembers.delete(memberID);
      if (!this.pendingMemberActions.has(memberID)) {
        const actions = {...this.state.memberActions}; delete actions[memberID]; this.patch({memberActions:actions});
      }
    }
  }
  async retryMemberAction(memberID: string): Promise<ClearQueueResult | FenceResult> {
    const pending = this.pendingMemberActions.get(memberID);
    if (!pending || this.state.memberActions?.[memberID]?.state !== "uncertain") throw new Error("No uncertain member action to retry.");
    return this.performMemberAction(memberID,pending);
  }
  private async performMemberAction(memberID: string, pending: {path:string;body:string;key?:string;kind:"clear"|"fence"}): Promise<ClearQueueResult | FenceResult> {
    this.patch({memberActions:{...this.state.memberActions,[memberID]:{state:"sending",message:"Applying member action…"}}});
    try {
      const response = await this.transport.fetchJSON<ClearQueueResult | FenceResult>(pending.path,{method:"POST",
        headers:{"Content-Type":"application/json",...(pending.key ? {"Idempotency-Key":pending.key} : {})},body:pending.body});
      if (pending.kind === "clear") this.patch({clearResults:{...this.state.clearResults,[memberID]:response as ClearQueueResult}});
      return response;
    } catch (error) {
      if (error instanceof TransportResponseLostError) this.patch({memberActions:{...this.state.memberActions,[memberID]:{state:"uncertain",message:"Response lost. Retry only this exact action; a new clear could erase later arrivals."}}});
      throw error;
    } finally {
      if (this.state.memberActions?.[memberID]?.state !== "uncertain") {
        this.pendingMemberActions.delete(memberID);
        const actions = {...this.state.memberActions}; delete actions[memberID]; this.patch({memberActions:actions});
      }
      // The action result is definitive before any presentation refresh.
      void this.resynchronize("reconnecting");
    }
  }

  async refreshDeliveries(messageID: string): Promise<Delivery[]> {
    const deliveries = await this.fetchDeliveries(messageID);
    this.patch({deliveries: {...this.state.deliveries, [messageID]: deliveries}, deliveryNotice: "Delivery state refreshed.", deliveryNoticeMessageID:messageID});
    return deliveries;
  }

  async createChannel(body: {name: string; description?: string}): Promise<void> {
    if (this.pendingChannelCreation) throw new Error("Resolve the previous exact channel creation before creating another channel.");
    const pending = {body: JSON.stringify(body), key: crypto.randomUUID(), request: structuredClone(body)};
    this.pendingChannelCreation = pending;
    await this.performChannelCreation(pending);
  }
  async retryChannelCreation(): Promise<void> {
    const pending = this.pendingChannelCreation;
    if (!pending || this.state.channelCreation?.state !== "uncertain") throw new Error("There is no uncertain channel creation to retry.");
    await this.performChannelCreation(pending);
  }
  private async performChannelCreation(pending: {body: string; key: string; request: {name: string; description?: string}}): Promise<void> {
    this.patch({channelCreation: {...pending.request, state: "sending", message: "Creating the original channel…"}});
    try {
      await this.transport.fetchJSON("/api/v1/channels", {method: "POST",
        headers: {"Content-Type": "application/json", "Idempotency-Key": pending.key}, body: pending.body});
    } catch (error) {
      if (error instanceof TransportResponseLostError) {
        this.patch({channelCreation: {...pending.request, state: "uncertain", message: "This channel may have been created. Retry only the original request."}});
      } else {
        this.pendingChannelCreation = undefined;
        this.patch({channelCreation: undefined});
      }
      void this.resynchronize("reconnecting");
      throw error;
    }
    this.pendingChannelCreation = undefined;
    this.patch({channelCreation: undefined});
    await this.resynchronize("reconnecting");
  }
  async updateChannel(channelID: string, body: {expected_revision: number; name: string; description: string}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}`, "PATCH", body); }
  async archiveChannel(channelID: string, body: {expected_revision: number}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}:archive`, "POST", body); }
  async deleteChannel(channelID: string, body: {expected_revision: number}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}:delete`, "POST", body); }
  async updateCohort(channelID: string, body: {expected_revision: number; member_ids: string[]}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}/cohort`, "PUT", body); }
  async updateInstruction(channelID: string, body: {expected_revision: number; text: string}): Promise<void> { await this.roomMutation(`/api/v1/channels/${encodeURIComponent(channelID)}/instructions`, "PUT", body); }
  async updateMember(memberID: string, body: {expected_revision: number; display_name: string; description: string}): Promise<void> { await this.roomMutation(`/api/v1/members/${encodeURIComponent(memberID)}`, "PATCH", body); }
  async dismissMember(memberID: string, body: DismissBody): Promise<void> { await this.roomMutation(`/api/v1/members/${encodeURIComponent(memberID)}:dismiss`, "POST", body); }
  async dismissal(memberID: string): Promise<Dismissal> { return this.transport.fetchJSON<Dismissal>(`/api/v1/members/${encodeURIComponent(memberID)}/dismissal`); }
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
      if (!validLiveSnapshot(snapshot.live) || !Array.isArray(snapshot.members) || !snapshot.members.every(validLiveMember) ||
        !Number.isSafeInteger(snapshot.send_wait_timeout_ms) || snapshot.send_wait_timeout_ms <= 0) throw new Error("The room snapshot uses an unsupported member or send-budget contract.");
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
      this.patch({snapshot, live: snapshot.live, selectedChannelID, submission: this.messageSubmission(selectedChannelID), ...historyState(page), deliveries});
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
    const channelID = pending.request.channel_id;
    this.pendingMessages.set(channelID,{...pending,state:"sending"});
    this.patch(this.state.selectedChannelID === channelID ? {submission:this.messageSubmission(channelID),error:undefined} : {});
    let response: MessageAdmissionResponse;
    try {
      response = await this.transport.fetchJSON<MessageAdmissionResponse>("/api/v1/messages", {
        method: "POST",
        headers: {"Content-Type": "application/json", "Idempotency-Key": pending.idempotencyKey},
        body: JSON.stringify(pending.request)
      });
    } catch (error) {
      if (error instanceof TransportResponseLostError) {
        this.pendingMessages.set(channelID,{...pending,state:"uncertain"});
        this.patch(this.state.selectedChannelID === channelID ? {submission:this.messageSubmission(channelID)} : {});
      } else {
        this.pendingMessages.delete(channelID);
        this.patch(this.state.selectedChannelID === channelID ? {submission:undefined} : {});
      }
      throw error;
    }
    // Admission is confirmed at this point. Follow-up presentation reads must
    // never turn that successful mutation into an apparently failed send.
    this.pendingMessages.delete(channelID);
    const messages = this.state.selectedChannelID === channelID ? mergeMessages(this.state.messages,[response.message]) : this.state.messages;
    this.patch({messages, submission:this.messageSubmission(this.state.selectedChannelID),
      recipientResults:{...this.state.recipientResults,[response.message.id]:response.recipient_results}});
    void this.fetchDeliveries(response.message.id).then((deliveries) => {
      this.patch({deliveries: {...this.state.deliveries, [response.message.id]: deliveries}});
    }).catch(() => {
      // A durable invalidation/reconnect will refresh these rows. The caller
      // may safely clear its draft because admission itself was confirmed.
    });
    return response;
  }

  private messageSubmission(channelID?: string): RoomView["submission"] {
    const pending = this.pendingMessages.get(channelID ?? "");
    return pending ? {state:pending.state,message:pending.state === "sending" ? "Waiting for message action receipts, not task completion…" :
      "The message may have been admitted. Retry only this exact request with its existing key. Sending again may duplicate."} : undefined;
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
    this.state.submission = this.messageSubmission(this.state.selectedChannelID);
    this.state.messageSubmissions = Object.fromEntries([...this.pendingMessages.keys()].map((channelID) => [channelID,this.messageSubmission(channelID)!]));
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
