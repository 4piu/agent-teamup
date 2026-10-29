package opencodebootstrap

const pluginSource = `
// The bridge carries whole model-facing results, so its frames are sized
// from the largest configurable result (16 MiB), not a separate fixed limit.
const maxFrameBytes = 16842752;
const maxPayloadBytes = 16826368;
const maxErrorBytes = 512;
const landObservationTimeout = 30000;
const object = (properties, required = []) => ({ type: "object", properties, required, additionalProperties: false });
const integer = { type: "integer", minimum: 0 };
const limit = { type: "integer", minimum: 1, maximum: 100 };
const history = { query: { type: "string", description: "Search words, quoted phrases or trailing-star prefixes; all terms must match; at most 8192 UTF-8 bytes" }, after_sequence: integer, at_or_before_sequence: integer, limit, channel_id: { type: "string" }, sender_member_id: { type: "string" }, recipient_member_id: { type: "string" }, reply_to_message_id: { type: "string" }, priority: { type: "string" } };
const send = { idempotency_key: { type: "string" }, channel_id: { type: "string" }, recipient_member_ids: { type: "array", minItems: 1, maxItems: 128, items: { type: "string" } }, text: { type: "string" }, format: { type: "string", enum: ["text/plain", "text/markdown"] }, priority: { type: "string" }, reply_to_message_id: { type: "string" }, reply_by: { type: ["string", "null"] }, reply_within_ms: { type: ["integer", "null"], minimum: 1 }, acknowledge_ids: { type: "array", minItems: 1, maxItems: 100, items: { type: "string" } }, attachment_paths: { type: "array", items: { type: "string" }, description: "Absolute paths of files to attach, in order; text may then be empty. Each file is at most the project's max_attachment_bytes and a message carries at most max_message_attachments. A retry with the same idempotency_key must attach the same unchanged files." }, question_batch: {"additionalProperties": false, "description": "Optional questions for one recipient, answered all at once with question_batch_submit; they share max_message_bytes with the text.", "properties": {"answerer_member_id": {"type": "string"}, "questions": {"items": {"additionalProperties": false, "properties": {"choices": {"items": {"additionalProperties": false, "properties": {"id": {"type": "string"}, "label": {"type": "string"}, "recommended": {"type": "boolean"}}, "required": ["id", "label"], "type": "object"}, "type": "array"}, "id": {"type": "string"}, "multi_select": {"type": "boolean"}, "prompt": {"type": "string"}}, "required": ["id", "prompt"], "type": "object"}, "minItems": 1, "type": "array"}}, "required": ["answerer_member_id", "questions"], "type": "object"}, mentions: {"description": "Optional mentions: for each @member or #channel you address or refer to in text, the mention's exact text and the member_id or channel_id it names, plus occurrence (counting from 1) when the same text appears more than once.", "items": {"additionalProperties": false, "properties": {"channel_id": {"type": "string"}, "member_id": {"type": "string"}, "occurrence": {"minimum": 1, "type": "integer"}, "text": {"type": "string"}}, "required": ["text"], "type": "object"}, "type": "array"} };
const join = { idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" }, session_id: { type: ["string", "null"] } };
const snapshotCursor = object({ kind: { type: "string", enum: ["member", "channel"] }, after_id: { type: "string" }, through_sequence: integer, after_cohort_member_id: { type: "string" } }, ["kind", "after_id", "through_sequence"]);
const instructions = { room: { type: "boolean" }, channel_id: { type: "string" }, revision: { type: "integer", minimum: 1 }, after_channel_id: { type: "string" } };
const instructionsSchema = { ...object(instructions), not: { required: ["room"], properties: { room: { const: true } }, anyOf: [{ required: ["channel_id"] }, { required: ["revision"] }, { required: ["after_channel_id"] }] } };
const managedMode = process.env.TEAMUP_OPENCODE_MANAGED === "1";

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

export default {
  id: "teamup.opencode",
  async setup(ctx) {
    const projectRoot = ctx.location.project.canonical;

    const bridges = new Map();
	// Host-owned state survives every ensureBridge child replacement.
	const memberships = new Map();
	const childGenerations = new Map();
	const managedContexts = new Map();
    // These wake/drain structures serve the managed predecessor route only.
    const drainingSessions = new Set();
    const nativeIdleSessions = new Set();
    // The latest wake-up submission per session; each awaits the previous.
    const nativeSubmissions = new Map();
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
        this.sequence = 0;
        this.buffer = Buffer.alloc(0);
        this.readyState = false;
        this.stopping = false;
        this.onboarded = false;
        // Runtime telemetry: at most one read-and-send in flight, and one
        // coalesced follow-up for boundaries that arrive meanwhile.
        this.runtimeBusy = false;
        this.runtimeAgain = false;
        this.contextTail = Promise.resolve();
        this.landing = undefined;
        this.resolveReady = undefined;
        this.rejectReady = undefined;
        this.ready = new Promise((resolve, reject) => { this.resolveReady = resolve; this.rejectReady = reject; });
        void this.ready.catch(() => {});
        this.child = spawn(teamupExecutable, ["connector", "opencode", "bridge"], {
          cwd: projectRoot,
		  env: managedMode ? { ...process.env, TEAMUP_MANAGED_CONTEXT: JSON.stringify(managedContexts.get(sessionID)) } : process.env,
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
			child_generation: this.generation, ...(managedMode ? {} : { pinned_member: memberships.get(sessionID) }) },
        });
      }

      write(frame) {
        if (!this.child.stdin.destroyed && this.child.stdin.writable) this.child.stdin.write(JSON.stringify(frame) + "\n");
      }

      // options.onTimeout makes a timeout advisory: the entry stays pending
      // as expired and the bridge keeps running, so the operation settles
      // only when its late reply arrives (or the bridge stops). A late
      // reply passes the same shape checks as any other.
      request(method, payload = {}, signal, timeout = 10000, options = {}) {
        if (this.stopping || !this.readyState) return Promise.reject(new Error("Teamup chat is unavailable"));
        const id = "request-" + (++this.sequence);
        return new Promise((resolve, reject) => {
          const timer = setTimeout(() => {
            if (options.onTimeout) {
              const pending = this.pending.get(id);
              if (pending) pending.expired = true;
              options.onTimeout();
              return;
            }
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
            if (line.length + 1 > maxFrameBytes || (frame?.payload !== undefined && Buffer.byteLength(JSON.stringify(frame.payload), "utf8") > maxPayloadBytes)) throw new Error("oversized payload");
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
            // An attached bridge reads once when ready: a managed one always
            // is; a BYOC one only if this conversation already joined.
            if (managedMode || memberships.has(this.sessionID)) wantRuntime(this);
            continue;
          }
          if (this.readyState && hasExactKeys(frame, ["version", "kind", "method", "payload"]) &&
              managedMode && frame.version === 1 && frame.kind === "event" && frame.method === "room.instructions.changed") {
            if (!hasExactKeys(frame.payload, ["prompt"]) || typeof frame.payload.prompt !== "string" || !frame.payload.prompt) {
              this.stop(new Error("Teamup connector sent an invalid room policy hint")); return;
            }
            submitWake(this.sessionID, frame.payload.prompt, "", "policy");
            continue;
          }
          if (this.readyState && hasExactKeys(frame, ["version", "kind", "method", "payload"]) &&
              managedMode && frame.version === 1 && frame.kind === "event" && frame.method === "mailbox.wake") {
            const wake = frame.payload;
            if (!(hasExactKeys(wake, ["prompt", "kind"]) || hasExactKeys(wake, ["prompt", "content", "kind"])) || typeof wake.prompt !== "string" || wake.prompt.length === 0 ||
                (wake.content !== undefined && typeof wake.content !== "string") || (wake.kind !== "normal" && wake.kind !== "priority")) {
              this.stop(new Error("Teamup connector sent an invalid mailbox wake-up")); return;
            }
            submitWake(this.sessionID, wake.prompt, wake.content ?? "", wake.kind);
            continue;
          }
          if (this.readyState && !managedMode && hasExactKeys(frame, ["version", "kind", "method", "payload"]) &&
              frame.version === 1 && frame.kind === "event" && frame.method === "mail.land") {
            const land = frame.payload;
            if (!hasExactKeys(land, ["batch_id", "prompt", "delivery"]) ||
                !/^bat_[0123456789abcdefghjkmnpqrstvwxyz]{25}[048cgmrw]$/.test(land.batch_id) ||
                typeof land.prompt !== "string" || !land.prompt || (land.delivery !== "queue" && land.delivery !== "steer")) {
              this.stop(new Error("Teamup connector sent an invalid mail landing")); return;
            }
            submitLand(this, land);
            continue;
          }
		  if (this.readyState && hasExactKeys(frame, ["version", "kind", "method", "payload"]) &&
			  frame.version === 1 && frame.kind === "event" && frame.method === "bridge.membership") {
			const value = frame.payload;
			if (!hasExactKeys(value, ["child_generation", "pinned_member", "fresh_join"]) ||
				!Number.isSafeInteger(value.child_generation) || value.child_generation !== this.generation ||
				typeof value.fresh_join !== "boolean" || !hasExactKeys(value.pinned_member, ["member_id", "authority_epoch"]) ||
				!/^mem_[0123456789abcdefghjkmnpqrstvwxyz]{25}[048cgmrw]$/.test(value.pinned_member.member_id) ||
				!Number.isSafeInteger(value.pinned_member.authority_epoch) || value.pinned_member.authority_epoch < 1 || managedMode) {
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

      async decoratePrompt(event) {
        this.contextTail = this.contextTail.then(async () => {
          if (!this.onboarded) {
            // Identity and guidance only: channel instructions accompany the
            // first Teamup tool result.
            const onboard = await this.request("chat.onboard", {});
            if (typeof onboard?.hint === "string") {
              const policy = onboard.room_instructions ? "\n\n" + JSON.stringify({room_instructions: onboard.room_instructions, guidance: onboard.guidance}) : "";
              event.prompt.text = onboard.hint + policy + "\n\n" + event.prompt.text;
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

      signal(kind) {
        if (this.readyState && !this.stopping) void this.request("session.signal", { kind }).catch(() => {});
      }

      stop(reason = new Error("Teamup bridge stopped")) {
        if (this.stopping) return this.exitPromise ?? Promise.resolve();
        this.stopping = true;
        this.readyState = false;
        clearTimeout(this.startupTimer);
        if (this.landing) { clearTimeout(this.landing.timer); this.landing = undefined; }
        if (this.pingTimer) clearInterval(this.pingTimer);
        this.rejectReady(reason);
        for (const pending of this.pending.values()) {
          clearTimeout(pending.timer);
          pending.signal?.removeEventListener("abort", pending.abort);
          pending.reject(reason);
        }
        this.pending.clear();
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
        if (this.landing) { clearTimeout(this.landing.timer); this.landing = undefined; }
        clearTimeout(this.terminateTimer);
        clearTimeout(this.killTimer);
        if (this.stopping) return;
        this.stopping = true;
        this.readyState = false;
        clearTimeout(this.startupTimer);
        if (this.pingTimer) clearInterval(this.pingTimer);
        const reason = new Error(this.startupDiagnostic || "Teamup connector exited (" + (code ?? signal ?? "unknown") + ")");
        this.rejectReady(reason);
        for (const pending of this.pending.values()) {
          clearTimeout(pending.timer);
          pending.signal?.removeEventListener("abort", pending.abort);
          pending.reject(reason);
        }
        this.pending.clear();
        const current = bridges.get(this.sessionID);
        if (current === this) bridges.delete(this.sessionID);
      }
    }

    // Runtime telemetry: read the exact native root session and send what
    // it reports to the bridge. It never controls the bridge's lifecycle: a
    // slow read or send warns and holds only this bridge's telemetry slot.
    function warnRuntime(sessionID, step, error) {
      if (!closing) console.warn(boundedError("Teamup: OpenCode session " + sessionID + " runtime " + step + " failed: " + (error?.message ?? error)));
    }

    function warnAfter(promise, sessionID, step) {
      const timer = setTimeout(() => warnRuntime(sessionID, step, "no answer within 10 seconds"), 10000);
      timer.unref();
      return promise.finally(() => clearTimeout(timer));
    }

    // wantRuntime only marks the bridge and returns, so the event loop never
    // waits on telemetry; a boundary during a read sets one follow-up.
    function wantRuntime(bridge) {
      if (closing || bridge.stopping || !bridge.readyState) return;
      if (bridge.runtimeBusy) { bridge.runtimeAgain = true; return; }
      bridge.runtimeBusy = true;
      void readRuntime(bridge).catch(() => {}).finally(() => {
        bridge.runtimeBusy = false;
        if (bridge.runtimeAgain) { bridge.runtimeAgain = false; wantRuntime(bridge); }
      });
    }

    async function readRuntime(bridge) {
      const sessionID = bridge.sessionID, generation = bridge.generation;
      let info;
      try {
        info = await warnAfter(Promise.resolve().then(() => ctx.session.get({ sessionID })), sessionID, "session.get");
      } catch (error) {
        warnRuntime(sessionID, "session.get", error);
        return;
      }
      // A read that outlived its bridge is stale by design: drop it.
      if (bridges.get(sessionID) !== bridge || childGenerations.get(sessionID) !== generation || bridge.stopping || !bridge.readyState) return;
      // Only the exact root session's own record is reported; any other
      // answer is dropped with a warning and the bridge carries on.
      if (info?.id !== sessionID || info.parentID !== undefined) {
        warnRuntime(sessionID, "session.get", "OpenCode returned another or a child session");
        return;
      }
      const model = info.model;
      const payload = {
        observed_at: new Date().toISOString(),
        model_id: typeof model?.providerID === "string" && model.providerID !== "" && typeof model?.id === "string" && model.id !== "" ? model.providerID + "/" + model.id : null,
        variant: typeof model?.variant === "string" && model.variant !== "" ? model.variant : null,
        cost_usd: typeof info.cost === "number" && Number.isFinite(info.cost) && info.cost >= 0 ? info.cost : null,
      };
      // After its one timeout warning, the late reply (success or error) is
      // discarded: it only settles the send and frees the slot.
      let expired = false;
      try {
        await bridge.request("session.runtime", payload, undefined, 10000, { onTimeout: () => {
          expired = true;
          warnRuntime(sessionID, "session.runtime", "no answer within 10 seconds");
        } });
      } catch (error) {
        if (!expired) warnRuntime(sessionID, "session.runtime", error);
      }
    }

    // Own-session landings use the native inbox ID as their idempotency key.
    // A late result cannot settle a newer attempt, even for the same batch.
    function submitLand(bridge, land) {
      if (bridge.landing) clearTimeout(bridge.landing.timer);
      const attempt = { id: "msg_" + land.batch_id.slice(4) };
      bridge.landing = attempt;
      const current = () => !closing && !bridge.stopping && bridges.get(bridge.sessionID) === bridge && bridge.landing === attempt;
      const finish = (payload) => {
        if (!current()) return;
        clearTimeout(attempt.timer);
        bridge.landing = undefined;
        if (payload) bridge.write({version: 1, kind: "event", method: "mail.land_result", payload: {batch_id: land.batch_id, ...payload}});
      };
      attempt.timer = setTimeout(() => finish(), landObservationTimeout);
      attempt.timer.unref();
      void Promise.resolve().then(() => ctx.session.prompt({sessionID: bridge.sessionID, id: attempt.id, text: land.prompt, delivery: land.delivery, resume: false})).then((item) => {
        if (item?.id === attempt.id && item?.sessionID === bridge.sessionID) finish({outcome: "accepted"});
      }, (error) => {
        // Cut by UTF-8 bytes, retaining complete characters.
        let reason = "", bytes = 0;
        for (const character of String(error?.message ?? error)) {
          bytes += Buffer.byteLength(character, "utf8");
          if (bytes > maxErrorBytes) break;
          reason += character;
        }
        finish({outcome: "refused", reason});
      });
    }

    // Managed-only wake-up path, retained until the host adapter replaces it.
    // Decision: submit each wake-up as one native user prompt with resume,
    // routing a priority wake as delivery "steer" and a normal wake as "queue".
    // Serves: waking an idle session, and best-effort steering of a busy one
    // for priority mail, with no Teamup report back (mailbox model route table:
    // OpenCode wakes via plugin session.prompt).
    // Evidence: installed OpenCode 2.0.22 (opencode-beta 2.0.22-1, /usr/bin/opencode,
    // a Bun single-file build embedding its minified source; sha256
    // 9c8ea9e2caaae3171fca0cb9da83fa4e1fd42468063af53dd03b50dd077df995).
    // The plugin's session.prompt is the Session service's "Session.prompt":
    // it admits one inbox item with the given delivery and, unless resume is
    // false, calls the session runner's wake. wake starts a run when none is
    // active, so an idle session starts a turn for either delivery; during an
    // active run it only marks a pending wake. "SessionRunner.drain" promotes
    // steer items between the steps of a continuing turn and queue items only
    // once the turn ends ("input" versus "steer" promotable items). The env-gated
    // TestLiveOpenCodeWakeSourceEvidence re-checks these source facts, model-free.
    // Alternatives: queue every wake (priority mail never reaches a running
    // turn); steer every wake (normal mail lands mid-turn); interrupt-and-steer
    // (aborts the agent's work for a content-free hint).
    // Cost: steering is best effort and submission is fire-and-forget: a failed
    // or uncertain submission is logged, never retried; unread mail stays in
    // the inbox and a later server wake-up repeats the hint.
    function submitWake(sessionID, prompt, content, kind) {
      if (closing || drainingSessions.has(sessionID) || (kind === "policy" && !nativeIdleSessions.has(sessionID))) return;
      const delivery = kind === "priority" ? "steer" : "queue";
      const previous = nativeSubmissions.get(sessionID) ?? Promise.resolve();
      const task = previous.then(async () => {
        // A drain fences submissions synchronously, including queued ones.
        if (closing || drainingSessions.has(sessionID) || (kind === "policy" && !nativeIdleSessions.has(sessionID))) return;
        // OpenCode exposes only queue/steer wake routes. Neither is the
        // contract's explicit idle-start route, even when public activity was
        // last observed idle, so private inbox content never enters native.
        await ctx.session.prompt({ sessionID, text: prompt, delivery, resume: true });
      }).catch((error) => {
        if (!closing) console.warn("Teamup: OpenCode wake-up submission failed: " + boundedError(error?.message ?? error));
      });
      nativeSubmissions.set(sessionID, task);
      void task.then(() => { if (nativeSubmissions.get(sessionID) === task) nativeSubmissions.delete(sessionID); });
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
	  if (managedMode && !managedContexts.has(sessionID)) {
		if (strict) throw new Error("The exact managed acquisition is not armed for room attachment");
		return undefined;
	  }
      if (!eventHealthy) throw new Error("Teamup OpenCode event observation is unavailable until the plugin reloads");
      const existing = bridges.get(sessionID);
      if (existing && !existing.stopping) {
        await existing.ready;
        return existing;
      }
      if (managedMode && drainingSessions.has(sessionID)) {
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
      // Attachment setup is bounded at 20 seconds inside the bridge; a send
      // returns at admission.
      const result = await bridge.request("chat." + method, args ?? {}, context.signal, 30000);
      // A join that left the conversation ready gives a newly joined member
      // its first runtime observation.
      if (method === "join" && result?.outcome === "joined_ready") wantRuntime(bridge);
      // Rendered results arrive as text, already measured in the response
      // frame: present strings verbatim and structured results as JSON.
      return { content: typeof result === "string" ? result : JSON.stringify(result) };
    }

    async function observeEvents() {
      try {
        for await (const event of ctx.event.subscribe({ signal: eventAbort.signal })) {
          if (closing) return;
          const sessionID = event?.data?.sessionID;
          if (!validSessionID(sessionID)) continue;
          const bridge = bridges.get(sessionID);
          if (!bridge) continue;
          if (!managedMode && event.type === "session.inbox.enqueued" && typeof event.data.inboxID === "string") {
            console.warn("Teamup: OpenCode inbox enqueued " + boundedError(event.data.inboxID) + " in " + sessionID);
          } else if (event.type === "session.execution.started") {
            nativeIdleSessions.delete(sessionID);
            bridge.signal("working");
            wantRuntime(bridge);
          } else if (event.type === "session.execution.succeeded" || event.type === "session.execution.failed" || event.type === "session.execution.interrupted") {
            nativeIdleSessions.add(sessionID);
            bridge.signal("idle");
            wantRuntime(bridge);
          } else if (event.type === "session.deleted") {
            nativeIdleSessions.delete(sessionID);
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

    if (managedMode) {
      registrations.push(await ctx.rpc.register({
        id: "teamup",
        methods: {
          attach: {
            input: object({ session_id: { type: "string" }, managed_context: { type: "object" } }, ["session_id", "managed_context"]),
            output: object({ member_id: { type: "string" }, native_subject: { type: "string" }, error: object({ code: { type: "string" } }, ["code"]) }, []),
          },
          drain: {
            input: object({ session_id: { type: "string" } }, ["session_id"]),
            output: object({ drained: { type: "boolean" }, native_subject: { type: "string" } }, ["drained", "native_subject"]),
          },
        },
        events: {},
      }, {
        attach: async (input) => {
		  const managed = input.managed_context;
		  if (!managed || managed.subject_namespace !== "opencode" || managed.subject_value !== input.session_id || typeof managed.session_handle !== "string" || !managed.session_handle || managed.owner?.control_mode !== "managed" || !managed.owner.binding_id || !managed.owner.acquisition_id || !Number.isSafeInteger(managed.owner.revision) || managed.owner.revision < 1) throw new Error("Invalid managed OpenCode bootstrap context");
		  const old = managedContexts.get(input.session_id);
		  if (old && ["control_mode", "service_id", "enablement_revision", "binding_id", "acquisition_id", "revision"].some((field) => old.owner[field] !== managed.owner[field])) throw new Error("The managed OpenCode acquisition changed");
		  managedContexts.set(input.session_id, managed);
          // A definite connect failure is a typed reply, not a thrown error: OpenCode turns a thrown error into an
          // opaque HTTP 500, which the manager can only treat as an unknown outcome.
          let identity;
          try {
            const bridge = await ensureBridge(input.session_id, true);
            identity = await bridge.request("bridge.identity", {});
          } catch {
            return { error: { code: "connect_failed" } };
          }
          // The bridge's identity is exactly {member_id, native_subject, authority_epoch}; the epoch is only shape-checked
          // here (core and the bridge fence it), and attach still returns the two declared keys to the manager. Contract
          // tests run this plugin against the real bridge reply so the two cannot drift apart unnoticed.
          if (!hasExactKeys(identity, ["member_id", "native_subject", "authority_epoch"]) || typeof identity.member_id !== "string" ||
              identity.member_id.length === 0 || identity.native_subject !== input.session_id ||
              !Number.isSafeInteger(identity.authority_epoch) || identity.authority_epoch < 1) {
            return { error: { code: "identity_mismatch" } };
          }
          return { member_id: identity.member_id, native_subject: identity.native_subject };
        },
        drain: async (input) => {
          if (!validSessionID(input.session_id) || !managedContexts.has(input.session_id)) throw new Error("The exact managed OpenCode acquisition is not attached");
          // The fence is synchronous: no wake-up, hook, or reattachment can
          // submit another native prompt while this request waits for the
          // submission already in flight.
          drainingSessions.add(input.session_id);
          const pending = starting.get(input.session_id);
          if (pending) await pending;
          const task = nativeSubmissions.get(input.session_id);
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
      if (!managedMode) add("join", "Join this OpenCode conversation to the Teamup room deliberately, once. Use a new idempotency_key, and reuse it only to retry the same join. session_id is optional and must equal this conversation's ID.", object(join, ["idempotency_key"]));
      add("status", "Report this conversation's Teamup identity and presence. An unjoined conversation is told to join.", object({}));
      add("read_instructions", "Use room:true to read the whole current room policy only (no channel_id, revision or after_channel_id). Otherwise read assigned channel instructions. Follow after_channel_id for further pages, or use channel_id and its expected revision to read one whole instruction. A changed revision or removal is explicit; instructions are never silently excerpted.", instructionsSchema);
      add("room_snapshot", "List Teamup members then channels in ID order, with presence, cohorts and instruction revision references. A member's presence says whether it is connected; its activity is the last observed state, with observed_at when that was observed (not how long it has lasted) and historical marking an earlier session's observation; unknown without observed_at means nothing was reported yet. runtime summarizes an agent's model, context use, limit windows, branch, running subagents, compaction and title, each with its own observed_at and historical. Results page by the configured byte budget; follow the returned cursor. Pages can reflect room changes.", object({ cursor: snapshotCursor }));
      add("history", "Read filtered Teamup room history with explicit excerpts and full message IDs. Optional query searches words, quoted phrases and trailing-star prefixes; all terms must match (8192 UTF-8 bytes maximum). Matches appear as ⟦text⟧ in a search excerpt. Follow the returned continuation with the same query and filters; use message for whole content. Reading history never acknowledges an inbox entry.", object(history));
      add("inbox", "Read this member's unread messages and private notices, oldest first. Follow after_sequence for entries withheld by the result budget; optional channel_id excludes notices. Reading never acknowledges. An item with complete:true already contains its whole body: skip message for it and use message only for incomplete items. After replying or taking the action that handles one or more items, batch-acknowledge exactly those handled IDs in the same model response. Never acknowledge unhandled work.", object({ after_sequence: integer, channel_id: { type: "string" }, limit }));
      add("message", "Read one full message or this member's private notice by ID, with current read state. Whole content is returned even above a later-lowered result budget, marked oversized. Reading never acknowledges.", object({ id: { type: "string" } }, ["id"]));
      add("send", "Send text, and optionally files by absolute path (text may then be empty), to explicit Teamup recipients. Returns when the server durably admits it, not when recipients read or act. Offline and paused recipients keep unread entries. priority defaults to normal; urgent requests a separate best-effort wake-up, while low waits for another wake/read or its due reminder. Reuse the exact idempotency_key and content after an uncertain response. Success is silent; only a definite closing produces a private notice. Use acknowledge_ids when replying to items you handled; those IDs are acknowledged only if this send is accepted, atomically with the message. Optional question_batch asks one recipient questions to answer with question_batch_submit; its answers come back to you as an ordinary reply. When you address or refer to a member or channel by @name or #name, add it to mentions with its ID, so that member's Mentions tab finds the message; readers always see the current name.", object(send, ["idempotency_key", "channel_id", "recipient_member_ids", "text"]));
      add("acknowledge", "Batch-acknowledge message or private-notice IDs after handling them, in the same model response as the reply or action that handled them. Never acknowledge unhandled work, a page cursor, skipped entry or sequence range. Reading never acknowledges. Repeating IDs preserves the first acknowledgment; closed and not_found are explicit outcomes, not acknowledgments.", object({ ids: { type: "array", minItems: 1, maxItems: 100, items: { type: "string" } } }, ["ids"]));
      add("leave", "Permanently leave Teamup as this membership. History remains; ordinary room access ends immediately. Use a new idempotency_key. A lost response leaves the request outcome unconfirmed.", object({ idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }, ["idempotency_key"]));
      add("create_channel", "Create a Teamup channel (coordinators only). Reuse the exact idempotency_key and fields after an uncertain response. Set its instruction afterwards with set_instruction at expected_revision 0, and its agents with set_channel_agents.", object({ idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" }, name: { type: "string" }, description: { type: "string" } }, ["idempotency_key", "name"]));
      add("update_channel", "Rename a channel or change its description (coordinators only). expected_revision is the channel revision from room_snapshot; a stale one is refused, and room_snapshot shows the current values.", object({ channel_id: { type: "string" }, expected_revision: { type: "integer", minimum: 1 }, name: { type: "string" }, description: { type: "string" } }, ["channel_id", "expected_revision"]));
      add("set_instruction", "Replace a channel's instruction; empty text clears it (coordinators only). expected_revision is the instruction revision from read_instructions or room_snapshot, 0 when the channel has none; a stale one is refused.", object({ channel_id: { type: "string" }, expected_revision: integer, text: { type: "string" } }, ["channel_id", "expected_revision", "text"]));
      add("set_room_instructions", "Replace the whole room policy; empty text clears it (coordinators only). expected_revision is the room policy revision from read_instructions with room:true or room_snapshot. Returns the whole revised policy; a stale revision is refused.", object({ expected_revision: integer, text: { type: "string" } }, ["expected_revision", "text"]));
      add("set_channel_agents", "Set exactly which agents are in a channel (coordinators only). member_ids replaces the whole list; an empty list removes all. expected_revision is the channel revision from room_snapshot; a stale one is refused.", object({ channel_id: { type: "string" }, expected_revision: { type: "integer", minimum: 1 }, member_ids: { type: "array", uniqueItems: true, items: { type: "string" } } }, ["channel_id", "expected_revision", "member_ids"]));
      add("archive_channel", "Archive a channel: it becomes read-only and its history is kept (coordinators only). Deleting a channel is left to the room owner. expected_revision is the channel revision from room_snapshot.", object({ channel_id: { type: "string" }, expected_revision: { type: "integer", minimum: 1 } }, ["channel_id", "expected_revision"]));
      add("worker_conversation", "For coordinators: read a managed worker's conversation or processes. view \"conversation\" (the default) reads native history joined to Teamup's turn log; \"turns\" reads the turn log alone; \"item\" reads one item; \"processes\" reads a separate bounded process snapshot. Conversation pages hold at most 50 turns; process pages at most 200 rows. Continue either with next_cursor. Non-coordinators are refused.", object({ binding_id: { type: "string" }, view: { type: "string", enum: ["conversation", "turns", "item", "processes"] }, limit: { type: "integer", minimum: 1, maximum: 200 }, cursor: { type: "string" }, turn_key: { type: "string" }, item_id: { type: "string" } }, ["binding_id"]));
      add("worker_message", "For coordinators: send a managed worker a direct message (not a room message). It waits behind a running turn and never interrupts one. action \"send\" (the default) takes binding_id, text and idempotency_key; \"cancel\" takes a pending turn_id; \"resend\" takes an uncertain turn_id plus a new idempotency_key; \"discard\" takes an uncertain turn_id. Non-coordinators are refused.", object({ action: { type: "string", enum: ["send", "cancel", "resend", "discard"] }, binding_id: { type: "string" }, text: { type: "string" }, turn_id: { type: "string" }, idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }));
      add("worker_add", "Add a managed worker (coordinators only). Takes the worker.spawn inputs, or worker.enroll inputs when native_conversation_id is supplied. Reuse the exact idempotency_key and inputs after a lost response.", object({ harness_id: { type: "string" }, model: { type: ["string", "null"] }, reasoning_effort: { type: ["string", "null"] }, profile_id: { type: "string" }, native_conversation_id: { type: "string" }, display_name: { type: ["string", "null"] }, description: { type: ["string", "null"] }, idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }, ["harness_id", "idempotency_key"]));
      add("worker_remove", "Remove a managed worker (coordinators only). Takes worker.remove inputs including conversation keep, archive or delete and its confirmation. Reuse the exact idempotency_key and inputs after a lost response.", object({ binding_id: { type: "string" }, expected_revision: { type: "integer", minimum: 1 }, conversation: { type: "string", enum: ["keep", "archive", "delete"] }, confirm: { type: "string" }, confirm_upgrade: object({ control_id: { type: "string" }, revision: { type: "integer", minimum: 1 }, ownership_revision: { type: "integer", minimum: 1 }, acknowledge_external_use: { type: "boolean" } }, ["control_id", "revision", "ownership_revision", "acknowledge_external_use"]), idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }, ["binding_id", "expected_revision", "conversation", "idempotency_key"]));
      add("worker_clear", "Clear an idle worker's conversation (coordinators only), preserving its member, name, settings and history. A running worker starts again with a new conversation and normal onboarding. Takes binding_id, expected_revision and idempotency_key; reuse that key after a lost response.", object({ binding_id: { type: "string" }, expected_revision: { type: "integer", minimum: 1 }, idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }, ["binding_id", "expected_revision", "idempotency_key"]));
      add("worker_compact", "Compact an idle worker's conversation once using its app's native compaction (coordinators only). Apps without native compaction refuse; use Clear instead. Takes binding_id, expected_revision and idempotency_key; reuse that key after a lost response.", object({ binding_id: { type: "string" }, expected_revision: { type: "integer", minimum: 1 }, idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }, ["binding_id", "expected_revision", "idempotency_key"]));
      add("react_add", "Add your emoji reaction to a Teamup message: exactly one standard emoji, fully qualified (❤️ is U+2764 U+FE0F). A reaction notifies and wakes no one, so it is no substitute for a reply someone has to act on. Adding one already there changes nothing. Reuse the exact idempotency_key and fields after an uncertain response.", object({ message_id: { type: "string" }, emoji: { type: "string" }, idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }, ["message_id", "emoji", "idempotency_key"]));
      add("react_remove", "Remove your emoji reaction from a Teamup message. Removing one that is not there changes nothing. Reuse the exact idempotency_key and fields after an uncertain response.", object({ message_id: { type: "string" }, emoji: { type: "string" }, idempotency_key: { type: "string", pattern: "^[A-Za-z0-9._~-]{1,128}$" } }, ["message_id", "emoji", "idempotency_key"]));
      add("reactions", "List a Teamup message's reactions: without emoji, every emoji with its count and first reactors; with emoji, who reacted with it, with member IDs. Follow the returned cursor for more; if the reactions changed meanwhile, start again without it. A reaction notifies and wakes no one, so it is no substitute for a reply someone has to act on.", object({ message_id: { type: "string" }, emoji: { type: "string" }, cursor: { type: "string" } }, ["message_id"]));
      add("question_batch_submit", "Answer a Teamup question batch addressed to you, all at once: one answer per question, each with the chosen choice IDs and/or custom text, using the IDs shown with the questions; each is a JSON string in brackets, like [\"q1\"], so pass \"q1\". This saves your answers, closes the batch as answered and sends the asker one ordinary reply. It cannot be changed afterwards. Reuse the exact idempotency_key and answers after an uncertain response.", {"additionalProperties": false, "properties": {"answers": {"items": {"additionalProperties": false, "properties": {"choice_ids": {"items": {"type": "string"}, "type": "array"}, "question_id": {"type": "string"}, "text": {"type": "string"}}, "required": ["question_id"], "type": "object"}, "minItems": 1, "type": "array"}, "idempotency_key": {"pattern": "^[A-Za-z0-9._~-]{1,128}$", "type": "string"}, "message_id": {"type": "string"}}, "required": ["message_id", "answers", "idempotency_key"], "type": "object"});
      add("question_batch_withdraw", "Withdraw a question batch you asked that is still open. Nothing is sent. It cannot be reopened; ask again with a new message. Reuse the exact idempotency_key after an uncertain response.", {"additionalProperties": false, "properties": {"idempotency_key": {"pattern": "^[A-Za-z0-9._~-]{1,128}$", "type": "string"}, "message_id": {"type": "string"}}, "required": ["message_id", "idempotency_key"], "type": "object"});
      add("question_batches", "List the question batches waiting for your answer, oldest first (state open by default; answered and withdrawn are for reference). Follow the returned after_sequence for more. Answer with question_batch_submit.", {"additionalProperties": false, "properties": {"after_sequence": {"minimum": 0, "type": "integer"}, "limit": {"maximum": 100, "minimum": 1, "type": "integer"}, "state": {"enum": ["open", "answered", "withdrawn"], "type": "string"}}, "required": [], "type": "object"});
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
