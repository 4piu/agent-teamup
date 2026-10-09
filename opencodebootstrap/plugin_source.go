package opencodebootstrap

const pluginSource = `
const maxFrameBytes = 256 * 1024;
const maxPayloadBytes = 240 * 1024;
const maxErrorBytes = 512;
const object = (properties, required = []) => ({ type: "object", properties, required, additionalProperties: false });
const integer = { type: "integer", minimum: 0 };
const history = { after_sequence: integer, at_or_before_sequence: integer, limit: { type: "integer", minimum: 1, maximum: 100 }, channel_id: { type: "string" }, sender_member_id: { type: "string" }, recipient_member_id: { type: "string" }, reply_to_message_id: { type: "string" }, priority: { type: "string", enum: ["normal", "priority"] } };
const send = { idempotency_key: { type: "string" }, channel_id: { type: "string" }, recipient_member_ids: { type: "array", minItems: 1, items: { type: "string" } }, text: { type: "string" }, format: { type: "string", enum: ["text/plain", "text/markdown"] }, priority: { type: "string", enum: ["normal", "priority"] }, reply_to_message_id: { type: "string" } };
const join = { idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" }, session_id: { type: ["string", "null"] } };
const managerToken = process.env.TEAMUP_OPENCODE_MANAGER_TOKEN;
// Liveness ceiling for an exact steer receipt that OpenCode never reports
// promoting; it is not a bound on a normal step.
const steerDeliveryTimeoutMs = 600000;
const maxUnconfirmedSteers = 64;

function boundedError(value) {
  return String(value).replace(/[\u0000-\u001f\u007f]+/g, " ").trim().slice(0, maxErrorBytes);
}

function hasExactKeys(value, keys) {
  if (value === null || typeof value !== "object" || Array.isArray(value)) return false;
  const actual = Object.keys(value).sort();
  const expected = [...keys].sort();
  return actual.length === expected.length && actual.every((key, index) => key === expected[index]);
}

function validSessionID(value) {
  return typeof value === "string" && /^ses_[A-Za-z0-9]{16,128}$/.test(value);
}

function validNativeMessageID(value) {
  return typeof value === "string" && value.startsWith("msg_") && value.length <= 256 && !/\s/.test(value);
}

export default {
  id: "teamup.opencode",
  async setup(ctx) {
    const projectRoot = ctx.location.project.canonical;

    const bridges = new Map();
	// Host-owned state survives every ensureBridge child replacement.
	const memberships = new Map();
	const childGenerations = new Map();
	const managedContexts = new Map();
    const drainingSessions = new Set();
    const nativeDeliveries = new Map();
    const starting = new Map();
    const registrations = [];
    const eventAbort = new AbortController();
    let closing = false;
    let eventHealthy = true;

    class Bridge {
      constructor(sessionID) {
        this.sessionID = sessionID;
		this.generation = (childGenerations.get(sessionID) ?? 0) + 1;
		childGenerations.set(sessionID, this.generation);
        this.pending = new Map();
        this.waiters = new Map();
        this.sequence = 0;
        this.buffer = Buffer.alloc(0);
        this.readyState = false;
        this.stopping = false;
        this.nativeInputLedger = new Map();
        this.unconfirmedSteers = new Set();
        this.onboarded = false;
        this.contextTail = Promise.resolve();
        this.resolveReady = undefined;
        this.rejectReady = undefined;
        this.ready = new Promise((resolve, reject) => { this.resolveReady = resolve; this.rejectReady = reject; });
        void this.ready.catch(() => {});
        this.child = spawn(teamupExecutable, ["connector", "opencode", "bridge"], {
          cwd: projectRoot,
		  env: managerToken ? { ...process.env, TEAMUP_MANAGED_CONTEXT: JSON.stringify(managedContexts.get(sessionID)) } : process.env,
          stdio: ["pipe", "pipe", "pipe"],
        });
        this.startupTimer = setTimeout(() => this.stop(new Error("Teamup connector did not become ready within 5 seconds")), 5000);
        this.startupTimer.unref();
        this.child.stdout.on("data", (chunk) => this.consume(chunk));
        this.startupStderr = "";
        this.startupDiagnostic = "";
        this.child.stderr.on("data", (chunk) => {
          if (this.readyState) return;
          this.startupStderr = boundedError(this.startupStderr + chunk.toString("utf8"));
          const diagnostic = this.startupStderr;
          if (diagnostic.includes("connector belongs to Teamup room") || diagnostic.includes("no valid expected Teamup room ID")) this.startupDiagnostic = diagnostic;
        });
        this.child.stdin.on("error", () => {});
        this.child.once("error", (error) => this.stop(new Error("Could not start Teamup connector: " + boundedError(error.message))));
        this.child.once("exit", (code, signal) => this.onExit(code, signal));
        this.write({
          version: 1,
          kind: "hello",
          payload: { session_id: sessionID, project_root: projectRoot, plugin_pid: process.pid, expected_room_id: expectedTeamupRoomID,
			child_generation: this.generation, ...(managerToken ? {} : { pinned_member: memberships.get(sessionID) }) },
        });
      }

      write(frame) {
        if (!this.child.stdin.destroyed && this.child.stdin.writable) this.child.stdin.write(JSON.stringify(frame) + "\n");
      }

      request(method, payload = {}, signal, timeout = 10000) {
        if (this.stopping || !this.readyState) return Promise.reject(new Error("Teamup chat is unavailable"));
        const id = "request-" + (++this.sequence);
        return new Promise((resolve, reject) => {
          const timer = setTimeout(() => {
            this.pending.delete(id);
            reject(new Error("Teamup bridge request timed out"));
            this.stop(new Error("Teamup bridge request timed out"));
          }, timeout);
          timer.unref();
          const abort = () => {
            const pending = this.pending.get(id);
            if (!pending) return;
            this.pending.delete(id);
            clearTimeout(timer);
            reject(new Error("Teamup tool call was cancelled"));
          };
          this.pending.set(id, { resolve, reject, timer, signal, abort });
          signal?.addEventListener("abort", abort, { once: true });
          if (signal?.aborted) abort();
          else this.write({ version: 1, kind: "request", id, method, payload });
        });
      }

      consume(chunk) {
        if (this.stopping) return;
        this.buffer = Buffer.concat([this.buffer, chunk]);
        for (;;) {
          const newline = this.buffer.indexOf(10);
          if (newline < 0) {
            return;
          }
          const line = this.buffer.subarray(0, newline);
          this.buffer = this.buffer.subarray(newline + 1);
          if (line.length === 0 || line.includes(13)) {
            this.stop(new Error("Teamup connector sent an invalid frame"));
            return;
          }
          let frame;
          try {
            frame = JSON.parse(line.toString("utf8"));
            const input = frame?.payload?.input;
            const nativeInput = frame?.kind === "response" && frame?.error === undefined && hasExactKeys(frame.payload, ["input"]) &&
              hasExactKeys(input, ["generation", "input_id", "prompt", "native_message_id", "delivery", "operation"]) &&
              typeof input.generation === "string" && input.generation.length > 0 && typeof input.input_id === "string" && input.input_id.length > 0 &&
              typeof input.prompt === "string" && input.prompt.length > 0 && validNativeMessageID(input.native_message_id);
            if (!nativeInput && (line.length + 1 > maxFrameBytes || (frame?.payload !== undefined && Buffer.byteLength(JSON.stringify(frame.payload), "utf8") > maxPayloadBytes))) throw new Error("oversized payload");
          } catch {
            this.stop(new Error("Teamup connector sent invalid JSON"));
            return;
          }
          if (!this.readyState && hasExactKeys(frame, ["version", "kind", "method", "payload"]) &&
              frame.version === 1 && frame.kind === "event" && frame.method === "bridge.ready" &&
              hasExactKeys(frame.payload, ["adapter_id", "adapter_version", "native_subject", "chat_enabled"]) &&
              frame.payload.adapter_id === "teamup.opencode" && frame.payload.adapter_version === "1" &&
              frame.payload.native_subject === this.sessionID && frame.payload.chat_enabled === true) {
            this.readyState = true;
            clearTimeout(this.startupTimer);
            this.resolveReady();
            this.pingTimer = setInterval(() => { void this.request("bridge.ping", {}).catch(() => {}); }, 5000);
            this.pingTimer.unref();
            this.deliveryTimer = setInterval(() => { void this.processDelivery(); }, 250);
            this.deliveryTimer.unref();
            continue;
          }
		  if (this.readyState && hasExactKeys(frame, ["version", "kind", "method", "payload"]) &&
			  frame.version === 1 && frame.kind === "event" && frame.method === "bridge.membership") {
			const value = frame.payload;
			if (!hasExactKeys(value, ["child_generation", "pinned_member", "fresh_join"]) ||
				!Number.isSafeInteger(value.child_generation) || value.child_generation !== this.generation ||
				typeof value.fresh_join !== "boolean" || !hasExactKeys(value.pinned_member, ["member_id", "authority_epoch"]) ||
				!/^mem_[0123456789abcdefghjkmnpqrstvwxyz]{25}[048cgmrw]$/.test(value.pinned_member.member_id) ||
				!Number.isSafeInteger(value.pinned_member.authority_epoch) || value.pinned_member.authority_epoch < 1 || managerToken) {
			  this.stop(new Error("Teamup connector sent invalid membership evidence")); return;
			}
			// Old children cannot undo a fresh explicit join in the current child.
			if (childGenerations.get(this.sessionID) !== this.generation) continue;
			const old = memberships.get(this.sessionID), pin = value.pinned_member;
			if (old && (old.member_id !== pin.member_id || old.authority_epoch !== pin.authority_epoch) && !value.fresh_join) {
			  this.stop(new Error("Teamup membership changed without a fresh explicit join")); return;
			}
			memberships.set(this.sessionID, { ...pin });
			continue;
		  }
          if (this.readyState && frame?.version === 1 && frame?.kind === "response" && typeof frame.id === "string" && this.pending.has(frame.id)) {
            const pending = this.pending.get(frame.id);
            this.pending.delete(frame.id);
            clearTimeout(pending.timer);
            pending.signal?.removeEventListener("abort", pending.abort);
            if ((frame.payload === undefined) === (frame.error === undefined)) {
              pending.reject(new Error("Teamup connector returned an invalid response"));
              this.stop(new Error("Teamup connector returned an invalid response"));
              return;
            }
            if (frame.error !== undefined) {
              if (!hasExactKeys(frame.error, ["code", "message"]) || typeof frame.error.code !== "string" ||
                  !/^[a-z][a-z0-9_]{0,63}$/.test(frame.error.code) || typeof frame.error.message !== "string") {
                pending.reject(new Error("Teamup connector returned an invalid error"));
                this.stop(new Error("Teamup connector returned an invalid error"));
                return;
              }
              pending.reject(new Error(boundedError(frame.error.message) || "Teamup connector request failed"));
            } else {
              pending.resolve(frame.payload);
            }
            continue;
          }
          this.stop(new Error(this.readyState ? "Teamup connector sent an unexpected frame" : "Teamup connector did not send bridge.ready first"));
          return;
        }
      }

      delivered(nativeMessageID) {
        const waiter = this.waiters.get(nativeMessageID);
        if (!waiter) {
          // A promotion after the deadline settled the input: diagnose that
          // old ID once; it never settles or affects any other input.
          if (this.unconfirmedSteers.delete(nativeMessageID)) {
            console.warn("Teamup: OpenCode promoted steering message " + nativeMessageID + " after its confirmation deadline expired");
          }
          return;
        }
        waiter.resolve("delivered");
      }

      // One waiter per steering message. Its first settlement (delivered,
      // deadline, cancellation or bridge stop) is final and clears its timer.
      waitForDelivery(nativeMessageID) {
        const waiter = { settled: false, timer: undefined };
        waiter.promise = new Promise((resolve, reject) => {
          const settle = (finish) => (value) => {
            if (waiter.settled) return;
            waiter.settled = true;
            clearTimeout(waiter.timer);
            if (this.waiters.get(nativeMessageID) === waiter) this.waiters.delete(nativeMessageID);
            finish(value);
          };
          waiter.resolve = settle(resolve);
          waiter.reject = settle(reject);
        });
        void waiter.promise.catch(() => {});
        this.waiters.set(nativeMessageID, waiter);
        return waiter;
      }

      // Called only after every exact native receipt validated. An already
      // delivered message wins without arming the deadline.
      awaitSteer(nativeMessageID, waiter) {
        if (!waiter.settled) {
          waiter.timer = setTimeout(() => {
            if (this.stopping) return;
            if (!waiter.settled) {
              this.unconfirmedSteers.add(nativeMessageID);
              while (this.unconfirmedSteers.size > maxUnconfirmedSteers) this.unconfirmedSteers.delete(this.unconfirmedSteers.values().next().value);
            }
            waiter.resolve("deadline");
          }, steerDeliveryTimeoutMs);
        }
        return waiter.promise;
      }

      cancelDeliveryWait(nativeMessageID, error) {
        const waiter = this.waiters.get(nativeMessageID);
        if (!waiter) return;
        this.waiters.delete(nativeMessageID);
        waiter.reject(error);
      }

      async decoratePrompt(event) {
        this.contextTail = this.contextTail.then(async () => {
          if (!this.onboarded) {
            const onboard = await this.request("chat.onboard", {});
            if (onboard?.attached === true) {
              event.prompt.text = "Teamup project chat is attached. Recipients and delivery behavior are explicit. Current pinned channel instructions follow.\n" + JSON.stringify(onboard.attachment) + "\n\n" + event.prompt.text;
            } else if (typeof onboard?.hint === "string") {
              event.prompt.text = onboard.hint + "\n\n" + event.prompt.text;
            }
            this.onboarded = true;
            return;
          }
          const update = await this.request("chat.instruction_updates", {});
          if (hasExactKeys(update, ["changed"]) && update.changed === true) {
            event.prompt.text = "Teamup channel instructions changed. Call teamup_read_instructions before relying on prior channel guidance.\n\n" + event.prompt.text;
          }
        });
        return this.contextTail;
      }

      processDelivery() {
        if (this.stopping || !this.readyState || drainingSessions.has(this.sessionID) || nativeDeliveries.has(this.sessionID)) return;
        const task = this.executeDelivery();
        nativeDeliveries.set(this.sessionID, task);
        const finished = () => {
          if (nativeDeliveries.get(this.sessionID) === task) nativeDeliveries.delete(this.sessionID);
        };
        void task.then(finished, finished);
        return task;
      }

      async executeDelivery() {
        let claimed;
        let effectStarted = false;
        let wait;
        let terminal;
        try {
          const response = await this.request("delivery.claim", {});
          if (!hasExactKeys(response, ["input"])) throw new Error("invalid input claim response");
          claimed = response.input;
          if (claimed === null) return;
          if (!hasExactKeys(claimed, ["generation", "input_id", "prompt", "native_message_id", "delivery", "operation"]) ||
              typeof claimed.generation !== "string" || claimed.generation.length === 0 ||
              typeof claimed.input_id !== "string" || claimed.input_id.length === 0 ||
              typeof claimed.prompt !== "string" || claimed.prompt.length === 0 ||
              !validNativeMessageID(claimed.native_message_id) ||
              (claimed.delivery !== "queue" && claimed.delivery !== "steer") ||
              !["queue", "steer", "interrupt_and_steer"].includes(claimed.operation) ||
              (claimed.operation === "queue") !== (claimed.delivery === "queue") ||
              (claimed.operation === "interrupt_and_steer" && claimed.delivery !== "steer")) throw new Error("invalid claimed delivery");
          const prior = this.nativeInputLedger.get(claimed.input_id);
          if (prior) {
            if (prior.proof) { await this.request("delivery.finish", prior.proof); return; }
            this.stop(new Error("Native input invocation knowledge is incomplete; retiring the logical session"));
            return;
          }
          const ledger = { invoked: false, proof: undefined };
          this.nativeInputLedger.set(claimed.input_id, ledger);
          if (claimed.delivery === "steer") wait = this.waitForDelivery(claimed.native_message_id);
          const begun = await this.request("delivery.effect_started", { generation: claimed.generation, input_id: claimed.input_id });
          if (!hasExactKeys(begun, ["accepted"]) || begun.accepted !== true) throw new Error("native effect fence was not accepted");
          effectStarted = true;
          ledger.invoked = true;
          const result = await ctx.session.prompt({
            sessionID: this.sessionID,
            id: claimed.native_message_id,
            text: claimed.prompt,
            metadata: { teamup_input_id: claimed.input_id },
            delivery: claimed.delivery,
            resume: claimed.operation !== "interrupt_and_steer",
          });
          if (result?.id !== claimed.native_message_id || result?.sessionID !== this.sessionID || result?.type !== "user" || result?.delivery !== claimed.delivery) {
            throw new Error("OpenCode returned a mismatched inbox receipt");
          }
          let interrupted;
          if (claimed.operation === "interrupt_and_steer") {
            const result = await ctx.session.interrupt({ sessionID: this.sessionID, resume: true });
            if (!hasExactKeys(result, ["interrupted"]) || typeof result.interrupted !== "boolean") {
              throw new Error("OpenCode returned an invalid interrupt receipt");
            }
            interrupted = result.interrupted;
          }
          let settlement = "delivered";
          if (wait) settlement = await this.awaitSteer(claimed.native_message_id, wait);
          // An unconfirmed steer keeps its exact receipt; it is never
          // reported as a success or rewritten to a generic unknown.
          terminal = {
            generation: claimed.generation,
            input_id: claimed.input_id,
            outcome: settlement === "deadline" ? "steer_unconfirmed" : "succeeded",
            native_message_id: claimed.native_message_id,
            delivery: claimed.delivery,
            ...(interrupted === undefined ? {} : { interrupted }),
          };
          ledger.proof = Object.freeze({ ...terminal });
          await this.request("delivery.finish", terminal);
        } catch (error) {
          if (claimed?.native_message_id) this.cancelDeliveryWait(claimed.native_message_id, error);
          if (claimed) {
            try {
              const ledger = this.nativeInputLedger.get(claimed.input_id);
              terminal = terminal ?? {
                generation: claimed.generation,
                input_id: claimed.input_id,
                outcome: effectStarted ? "outcome_unknown" : "failed",
              };
              if (ledger) ledger.proof = Object.freeze({ ...terminal });
              await this.request("delivery.finish", terminal);
            } catch {
              this.stop(new Error("Teamup could not record the OpenCode delivery outcome"));
            }
          }
        }
      }

      signal(kind) {
        if (this.readyState && !this.stopping) void this.request("session.signal", { kind }).catch(() => {});
      }

      stop(reason = new Error("Teamup bridge stopped")) {
        if (this.stopping) return this.exitPromise ?? Promise.resolve();
        this.stopping = true;
        this.readyState = false;
        clearTimeout(this.startupTimer);
        if (this.pingTimer) clearInterval(this.pingTimer);
        if (this.deliveryTimer) clearInterval(this.deliveryTimer);
        this.rejectReady(reason);
        for (const pending of this.pending.values()) {
          clearTimeout(pending.timer);
          pending.signal?.removeEventListener("abort", pending.abort);
          pending.reject(reason);
        }
        this.pending.clear();
        for (const waiter of this.waiters.values()) waiter.reject(reason);
        this.waiters.clear();
        const current = bridges.get(this.sessionID);
        if (current === this) bridges.delete(this.sessionID);
        this.exitPromise = new Promise((resolve) => this.child.once("exit", resolve));
        const canSayGoodbye = !this.child.stdin.destroyed && this.child.stdin.writable;
        if (canSayGoodbye) this.child.stdin.end(JSON.stringify({ version: 1, kind: "goodbye" }) + "\n");
        else this.child.kill("SIGTERM");
        this.terminateTimer = setTimeout(() => {
          this.child.kill("SIGTERM");
          this.killTimer = setTimeout(() => this.child.kill("SIGKILL"), 250);
          this.killTimer.unref();
        }, canSayGoodbye ? 750 : 0);
        this.terminateTimer.unref();
        return this.exitPromise;
      }

      onExit(code, signal) {
        clearTimeout(this.terminateTimer);
        clearTimeout(this.killTimer);
        if (this.stopping) return;
        this.stopping = true;
        this.readyState = false;
        clearTimeout(this.startupTimer);
        if (this.pingTimer) clearInterval(this.pingTimer);
        if (this.deliveryTimer) clearInterval(this.deliveryTimer);
        const reason = new Error(this.startupDiagnostic || "Teamup connector exited (" + (code ?? signal ?? "unknown") + ")");
        this.rejectReady(reason);
        for (const pending of this.pending.values()) {
          clearTimeout(pending.timer);
          pending.signal?.removeEventListener("abort", pending.abort);
          pending.reject(reason);
        }
        this.pending.clear();
        for (const waiter of this.waiters.values()) waiter.reject(reason);
        this.waiters.clear();
        const current = bridges.get(this.sessionID);
        if (current === this) bridges.delete(this.sessionID);
      }
    }

    async function rootSession(sessionID, strict) {
      if (!validSessionID(sessionID)) {
        if (strict) throw new Error("OpenCode did not provide an exact native session ID");
        return undefined;
      }
      const info = await ctx.session.get({ sessionID });
      if (info?.id !== sessionID) throw new Error("OpenCode returned a mismatched native session");
      if (info.parentID !== undefined) {
        if (strict) throw new Error("Teamup tools are restricted to root OpenCode sessions");
        return undefined;
      }
      return info;
    }

    async function ensureBridge(sessionID, strict = true) {
	  if (managerToken && !managedContexts.has(sessionID)) {
		if (strict) throw new Error("The exact managed acquisition is not armed for room attachment");
		return undefined;
	  }
      if (!eventHealthy) throw new Error("Teamup OpenCode event observation is unavailable until the plugin reloads");
      const existing = bridges.get(sessionID);
      if (existing && !existing.stopping) {
        await existing.ready;
        return existing;
      }
      if (drainingSessions.has(sessionID)) {
        if (strict) throw new Error("The managed OpenCode session is draining; no connector may be recreated");
        return undefined;
      }
      const pending = starting.get(sessionID);
      if (pending) return pending;
      const start = (async () => {
        const info = await rootSession(sessionID, strict);
        if (!info) return undefined;
        const bridge = new Bridge(sessionID);
        bridges.set(sessionID, bridge);
        try {
          await bridge.ready;
          return bridge;
        } catch (error) {
          bridge.stop(error instanceof Error ? error : new Error("Teamup bridge failed"));
          throw error;
        }
      })();
      starting.set(sessionID, start);
      try { return await start; } finally { if (starting.get(sessionID) === start) starting.delete(sessionID); }
    }

    async function invokeTeamup(method, args, context) {
      const bridge = await ensureBridge(context.sessionID, true);
      // Attachment setup is bounded at 20 seconds inside the bridge.
      let timeout = 30000;
      if (method === "send") {
        const budgetResult = await bridge.request("chat.send_budget", {}, context.signal, 30000);
        const budget = budgetResult?.send_wait_timeout_ms;
        if (!Number.isSafeInteger(budget) || budget <= 0 || budget > 2147473647) throw new Error("Teamup send wait timeout is unavailable or invalid");
        timeout = budget + 30000;
      }
      const result = await bridge.request("chat." + method, args ?? {}, context.signal, timeout);
      return { content: JSON.stringify(result) };
    }

    async function observeEvents() {
      try {
        for await (const event of ctx.event.subscribe({ signal: eventAbort.signal })) {
          if (closing) return;
          const sessionID = event?.data?.sessionID;
          if (!validSessionID(sessionID)) continue;
          const bridge = bridges.get(sessionID);
          if (!bridge) continue;
          if (event.type === "session.inbox.delivered" && validNativeMessageID(event.data.inboxID)) {
            bridge.delivered(event.data.inboxID);
          } else if (event.type === "session.execution.started") {
            bridge.signal("working");
          } else if (event.type === "session.execution.succeeded" || event.type === "session.execution.failed" || event.type === "session.execution.interrupted") {
            bridge.signal("idle");
          } else if (event.type === "session.deleted") {
            void bridge.stop(new Error("The bound OpenCode session was deleted"));
          }
        }
        if (!closing) throw new Error("OpenCode event stream ended");
      } catch (error) {
        if (closing) return;
        eventHealthy = false;
        await Promise.allSettled(Array.from(bridges.values(), (bridge) => bridge.stop(error instanceof Error ? error : new Error("OpenCode event stream failed"))));
      }
    }
    void observeEvents();

    registrations.push(await ctx.session.hook("prompt", async (event) => {
      // Teamup context is optional here: it never fails the user's prompt.
      try {
        const bridge = await ensureBridge(event.sessionID, false);
        if (bridge) await bridge.decoratePrompt(event);
      } catch {}
    }));

    if (managerToken) {
      registrations.push(await ctx.rpc.register({
        id: "teamup",
        methods: {
          attach: {
            input: object({ token: { type: "string" }, session_id: { type: "string" }, managed_context: { type: "object" } }, ["token", "session_id", "managed_context"]),
            output: object({ member_id: { type: "string" }, native_subject: { type: "string" } }, ["member_id", "native_subject"]),
          },
          drain: {
            input: object({ token: { type: "string" }, session_id: { type: "string" } }, ["token", "session_id"]),
            output: object({ drained: { type: "boolean" }, native_subject: { type: "string" } }, ["drained", "native_subject"]),
          },
        },
        events: {},
      }, {
        attach: async (input) => {
          if (input.token !== managerToken) throw new Error("Teamup manager token is invalid");
		  const managed = input.managed_context;
		  if (!managed || managed.subject_namespace !== "opencode" || managed.subject_value !== input.session_id || typeof managed.session_handle !== "string" || !managed.session_handle || managed.owner?.control_mode !== "managed" || !managed.owner.binding_id || !managed.owner.acquisition_id || !Number.isSafeInteger(managed.owner.revision) || managed.owner.revision < 1) throw new Error("Invalid managed OpenCode bootstrap context");
		  const old = managedContexts.get(input.session_id);
		  if (old && ["control_mode", "service_id", "enablement_revision", "binding_id", "acquisition_id", "revision"].some((field) => old.owner[field] !== managed.owner[field])) throw new Error("The managed OpenCode acquisition changed");
		  managedContexts.set(input.session_id, managed);
          const bridge = await ensureBridge(input.session_id, true);
          const identity = await bridge.request("bridge.identity", {});
          if (!hasExactKeys(identity, ["member_id", "native_subject"]) || typeof identity.member_id !== "string" ||
              identity.member_id.length === 0 || identity.native_subject !== input.session_id) {
            throw new Error("Teamup bridge returned a mismatched attachment identity");
          }
          return identity;
        },
        drain: async (input) => {
          if (input.token !== managerToken) throw new Error("Teamup manager token is invalid");
          if (!validSessionID(input.session_id) || !managedContexts.has(input.session_id)) throw new Error("The exact managed OpenCode acquisition is not attached");
          // The fence is synchronous: no timer, hook, or reattachment can admit
          // another native input while this request waits for existing work.
          drainingSessions.add(input.session_id);
          const pending = starting.get(input.session_id);
          if (pending) await pending;
          const bridge = bridges.get(input.session_id);
          if (bridge?.deliveryTimer) clearInterval(bridge.deliveryTimer);
          const task = nativeDeliveries.get(input.session_id);
          if (task) await task;
          return { drained: true, native_subject: input.session_id };
        },
      }));
    }

    registrations.push(await ctx.tool.transform((editor) => {
      editor.namespace({ name: "teamup", description: "Communicate through the project Teamup room. Recipients and delivery behavior are explicit." });
      const add = (name, description, input, method = name) => editor.add({
        name, description, input, options: { namespace: "teamup" },
        execute: (args, context) => invokeTeamup(method, args, context),
      });
      if (!managerToken) add("join", "Join this OpenCode conversation to the Teamup room deliberately, once. Use a new idempotency_key, and reuse it only to retry the same join. session_id is optional and must equal this conversation's ID.", object(join, ["idempotency_key"]));
      add("status", "Report this conversation's Teamup member, channels, instructions, and native delivery capabilities. An unjoined conversation is told to join.", object({}));
      add("read_instructions", "Read current pinned instructions for this member's assigned Teamup channels.", object({}));
      add("room_snapshot", "Read current Teamup members, channels, cohorts, instructions, presence, and inbox cursor.", object({}));
      add("history", "Read bounded Teamup room history. Channels organize context and are not read boundaries.", object(history));
      add("inbox", "Read messages explicitly addressed to this member; acknowledge after processing.", object({ after_sequence: integer, at_or_before_sequence: integer, limit: { type: "integer", minimum: 1, maximum: 100 } }));
      add("send", "Send a Teamup message with explicit channel and recipients. Reuse idempotency_key after an uncertain result.", object(send, ["idempotency_key", "channel_id", "recipient_member_ids", "text"]));
      add("acknowledge", "Advance this member's addressed-inbox cursor through a processed durable sequence.", object({ through_sequence: integer }, ["through_sequence"]));
	  add("leave", "Permanently leave Teamup as this membership. Lost responses are unconfirmed.", object({ idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }, ["idempotency_key"]));
    }));

    return async () => {
      closing = true;
      eventAbort.abort();
      await Promise.allSettled(registrations.map((registration) => registration.dispose()));
      await Promise.allSettled(Array.from(bridges.values(), (bridge) => bridge.stop(new Error("OpenCode plugin unloaded"))));
    };
  },
};
`
