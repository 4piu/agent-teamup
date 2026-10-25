import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process";
import { once } from "node:events";
import path from "node:path";
import { Type, type TSchema } from "@earendil-works/pi-ai";
import { defineTool, type ExtensionAPI } from "@earendil-works/pi-coding-agent";

const MAXIMUM_INPUT = 1 << 20;
const SESSION_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

type Frame = {
	kind: string;
	id?: number;
	method?: string;
	input?: unknown;
	result?: unknown;
	error?: string;
	input_id?: string;
	text?: string;
	outcome?: "succeeded" | "failed" | "outcome_unknown";
	code?: string;
	summary?: string;
	member_id?: string;
	status?: "idle" | "busy";
	observed_at?: string;
	native_subject?: string;
	child_generation?: number;
	pinned_member?: { member_id: string; authority_epoch: number };
	fresh_join?: boolean;
};

type MembershipOwner = { generation: number; pin?: { member_id: string; authority_epoch: number } };

type Pending = { resolve: (value: unknown) => void; reject: (error: Error) => void };

class TeamupConnection {
	private readonly child: ChildProcessWithoutNullStreams;
	private readonly pending = new Map<number, Pending>();
	private nextID = 0;
	private buffer = Buffer.alloc(0);
	private readyResolve!: (frame: Frame) => void;
	private readyReject!: (error: Error) => void;
	private readonly ready: Promise<Frame>;
	private readySeen = false;
	private closed = false;
	private readonly generation: number;

	constructor(private readonly pi: ExtensionAPI, executable: string, cwd: string, sessionID: string, private readonly membership: MembershipOwner) {
		this.generation = ++membership.generation;
		this.ready = new Promise<Frame>((resolve, reject) => {
			this.readyResolve = resolve;
			this.readyReject = reject;
		});
		this.child = spawn(executable, ["connector", "pi", "hold", "--session-id", sessionID], {
			cwd,
			env: process.env,
			stdio: ["pipe", "pipe", "pipe"],
			shell: false,
		});
		this.child.stdout.on("data", (chunk: Buffer) => this.consume(chunk));
		this.child.stderr.resume();
		this.child.once("error", (error) => this.fail(error));
		this.child.once("exit", (code, signal) => this.fail(new Error(`Teamup connector stopped (${code ?? signal ?? "unknown"})`)));
		this.write({ kind: "hello", native_subject: sessionID, child_generation: this.generation, pinned_member: membership.pin });
	}

	async start(sessionID: string, activity: "idle" | "busy"): Promise<string> {
		const timer = setTimeout(() => this.readyReject(new Error("Teamup connector readiness timed out")), 10_000);
		try {
			const frame = await this.ready;
			// Ready means the private stream works; a member exists only after join.
			if (frame.native_subject !== sessionID || (frame.member_id !== undefined && typeof frame.member_id !== "string")) {
				throw new Error("Teamup connector returned mismatched Pi identity evidence");
			}
			this.publishStatus(activity);
			this.write({ kind: "delivery_enable" });
			return frame.member_id ?? "";
		} finally {
			clearTimeout(timer);
		}
	}

	publishStatus(status: "idle" | "busy"): void {
		this.write({ kind: "native_status", status, observed_at: new Date().toISOString() });
	}

	async invoke(method: string, input: unknown): Promise<unknown> {
		if (this.closed) throw new Error("Teamup connector is not connected");
		const encoded = Buffer.from(JSON.stringify(input));
		if (encoded.length === 0 || encoded.length > MAXIMUM_INPUT) throw new Error("Teamup tool input exceeds 1 MiB");
		this.nextID += 1;
		const id = this.nextID;
		const result = new Promise<unknown>((resolve, reject) => this.pending.set(id, { resolve, reject }));
		try {
			this.write({ kind: "tool_request", id, method, input });
			return await result;
		} finally {
			this.pending.delete(id);
		}
	}

	async close(): Promise<void> {
		if (this.closed) return;
		this.closed = true;
		this.child.stdin.end();
		const timer = setTimeout(() => this.child.kill("SIGKILL"), 2_000);
		try {
			if (this.child.exitCode === null && this.child.signalCode === null) await once(this.child, "exit");
		} finally {
			clearTimeout(timer);
		}
	}

	private consume(chunk: Buffer): void {
		if (this.closed) return;
		this.buffer = Buffer.concat([this.buffer, chunk]);
		for (;;) {
			const newline = this.buffer.indexOf(0x0a);
			if (newline < 0) return;
			const line = this.buffer.subarray(0, newline);
			this.buffer = this.buffer.subarray(newline + 1);
			if (line.length === 0) return this.fail(new Error("Teamup connector returned an empty frame"));
			let frame: Frame;
			try {
				frame = JSON.parse(line.toString("utf8")) as Frame;
			} catch {
				return this.fail(new Error("Teamup connector returned invalid JSON"));
			}
			this.handle(frame);
		}
	}

	private handle(frame: Frame): void {
		if (frame.kind === "membership") {
			if (this.membership.generation !== this.generation) return;
			const pin = frame.pinned_member;
			if (frame.child_generation !== this.generation || !pin || typeof pin.member_id !== "string" ||
				!/^mem_[0123456789abcdefghjkmnpqrstvwxyz]{25}[048cgmrw]$/.test(pin.member_id) ||
				!Number.isSafeInteger(pin.authority_epoch) || pin.authority_epoch < 1 ||
				(frame.fresh_join !== undefined && typeof frame.fresh_join !== "boolean")) return this.fail(new Error("Invalid Teamup membership evidence"));
			const old = this.membership.pin;
			if (old && (old.member_id !== pin.member_id || old.authority_epoch !== pin.authority_epoch) && frame.fresh_join !== true) return this.fail(new Error("Teamup membership changed without a fresh explicit join"));
			this.membership.pin = { ...pin };
			return;
		}
		if (frame.kind === "ready") {
			if (this.readySeen) return this.fail(new Error("Teamup connector returned duplicate readiness"));
			this.readySeen = true;
			this.readyResolve(frame);
			return;
		}
		if (frame.kind === "tool_response" && Number.isSafeInteger(frame.id) && (frame.id ?? 0) > 0) {
			const pending = this.pending.get(frame.id!);
			if (!pending) return this.fail(new Error("Teamup connector returned an unknown tool response"));
			const hasError = typeof frame.error === "string" && frame.error.length > 0;
			const hasResult = Object.prototype.hasOwnProperty.call(frame, "result");
			if (hasError === hasResult) return this.fail(new Error("Teamup connector returned a malformed tool response"));
			if (hasError) pending.reject(new Error(frame.error));
			else pending.resolve(frame.result);
			return;
		}
		if (frame.kind === "delivery_request") {
			void this.deliver(frame);
			return;
		}
		this.fail(new Error("Teamup connector returned an unexpected frame"));
	}

	private async deliver(frame: Frame): Promise<void> {
		if (!Number.isSafeInteger(frame.id) || (frame.id ?? 0) <= 0 || typeof frame.input_id !== "string" || typeof frame.text !== "string" || frame.text.length === 0) {
			return this.fail(new Error("Teamup connector returned an invalid delivery request"));
		}
		// Decision: submit content-free wakes through sendUserMessage, which
		// starts an idle turn and queues a busy one (Pi 1.1.0 agent-session.js;
		// the native-source probe runs both actual methods without a model).
		// This serves idle waking; RPC follow_up alone only queues. The API is
		// fire-and-forget, so its response is no read or acceptance proof: a
		// failed asynchronous submission relies on a later server wake.
		const deliverAs = frame.method === "pi/start-wake" || frame.method === "pi/follow-up" ? "followUp" : frame.method === "pi/steer-queued" ? "steer" : undefined;
		if (!deliverAs) return this.fail(new Error("Teamup connector selected an unsupported Pi delivery method"));
		// The private ID correlates this request's response only. Wakes are
		// repeatable hints, so retain no per-input dedupe/receipt history.
		const receipt = await Promise.resolve().then((): Frame => {
			if (this.closed) return { kind: "delivery_response", outcome: "failed", code: "wake_not_submitted", summary: "The Pi attachment retired before wake submission." };
			try {
				this.pi.sendUserMessage(frame.text!, { deliverAs, expandPromptTemplates: false });
				return { kind: "delivery_response", outcome: "succeeded", code: "native_message_queued" };
			} catch (error) {
				const summary = error instanceof Error && error.message ? error.message.slice(0, 512) : "Pi wake submission could not be confirmed.";
				return { kind: "delivery_response", outcome: "outcome_unknown", code: "native_message_result_unknown", summary };
			}
		});
		// A session can shut down while a queued callback is completing.
		// Its retired child no longer needs a response; never write after close.
		if (!this.closed) this.write({ ...receipt, id: frame.id, input_id: frame.input_id });
	}

	private write(frame: Frame): void {
		if (this.closed || !this.child.stdin.write(`${JSON.stringify(frame)}\n`)) {
			if (this.closed) throw new Error("Teamup connector is closed");
		}
	}

	private fail(error: Error): void {
		if (this.closed) return;
		this.closed = true;
		this.readyReject(error);
		for (const pending of this.pending.values()) pending.reject(error);
		this.pending.clear();
		this.child.kill("SIGKILL");
	}
}

const empty = Type.Object({}, { additionalProperties: false });
const page = {
	after_sequence: Type.Optional(Type.Integer({ minimum: 0 })),
	at_or_before_sequence: Type.Optional(Type.Integer({ minimum: 0 })),
	limit: Type.Optional(Type.Integer({ minimum: 1, maximum: 100 })),
};
const mailboxPage = {
	after_sequence: Type.Optional(Type.Integer({ minimum: 0 })),
	channel_id: Type.Optional(Type.String()),
	limit: Type.Optional(Type.Integer({ minimum: 1, maximum: 100 })),
};
const sendFields = {
	idempotency_key: Type.String({ minLength: 1, maxLength: 128 }),
	channel_id: Type.String({ minLength: 1, maxLength: 128 }),
	recipient_member_ids: Type.Array(Type.String({ minLength: 1, maxLength: 128 }), { minItems: 1, maxItems: 128 }),
	text: Type.String({ minLength: 1, maxLength: MAXIMUM_INPUT }),
	format: Type.Optional(Type.Union([Type.Literal("text/plain"), Type.Literal("text/markdown")])),
	priority: Type.Optional(Type.String()),
	reply_to_message_id: Type.Optional(Type.String()),
	reply_by: Type.Optional(Type.Union([Type.String(), Type.Literal(null)])),
	reply_within_ms: Type.Optional(Type.Union([Type.Integer({ minimum: 1 }), Type.Literal(null)])),
};

export default function teamup(pi: ExtensionAPI) {
	let connection: TeamupConnection | undefined;
	const memberships = new Map<string, MembershipOwner>();

	const register = (name: string, description: string, parameters: TSchema) => {
		pi.registerTool(defineTool({
			name,
			label: `Teamup ${name}`,
			description,
			parameters,
			executionMode: "sequential",
			async execute(_toolCallId, params) {
				if (!connection) throw new Error("Teamup is not attached to this Pi session");
				const result = await connection.invoke(name, params);
				// The hold has already rendered and measured mailbox text in the
				// tool_response frame. Present strings verbatim, not JSON-quoted.
				return { content: [{ type: "text", text: typeof result === "string" ? result : JSON.stringify(result) }], details: result };
			},
		}));
	};

	register("join", "Join this exact Pi session to the Teamup room deliberately, once. Use a new idempotency_key, and reuse it only to retry the same join. session_id is optional and must equal this session's ID.", Type.Object({
		idempotency_key: Type.String({ pattern: "^[A-Za-z0-9._~-]{1,128}$" }),
		session_id: Type.Optional(Type.String()),
	}, { additionalProperties: false }));
	register("status", "Report this Pi session's Teamup identity and presence. An unjoined session is told to join.", empty);
	register("read_instructions", "Read whole room instructions with room:true (exclusive with channel fields), or assigned channel instructions. Follow after_channel_id for further channel pages, or use channel_id and its expected revision to read one whole instruction. Instructions are never silently excerpted.", Type.Object({
		room: Type.Optional(Type.Boolean()),
		channel_id: Type.Optional(Type.String()),
		revision: Type.Optional(Type.Integer({ minimum: 1 })),
		after_channel_id: Type.Optional(Type.String()),
	}, { additionalProperties: false }));
	register("room_snapshot", "List Teamup members then channels in ID order, with presence, cohorts and instruction revision references. A member's presence says whether it is connected; its activity is the last observed state, with observed_at when that was observed (not how long it has lasted) and historical marking an earlier session's observation; unknown without observed_at means nothing was reported yet. runtime summarizes an agent's model, context use, limit windows, branch, running subagents, compaction and title, each with its own observed_at and historical. Results page by the configured byte budget; follow the returned cursor. Pages can reflect room changes.", Type.Object({
		cursor: Type.Optional(Type.Object({
			kind: Type.Union([Type.Literal("member"), Type.Literal("channel")]),
			after_id: Type.String(),
			through_sequence: Type.Integer({ minimum: 0 }),
			after_cohort_member_id: Type.Optional(Type.String()),
		}, { additionalProperties: false })),
	}, { additionalProperties: false }));
	register("history", "Read filtered Teamup room history with explicit excerpts and full message IDs. Follow the returned continuation; use message for whole content. Reading history never acknowledges an inbox entry.", Type.Object({ ...page,
		channel_id: Type.Optional(Type.String()), sender_member_id: Type.Optional(Type.String()), recipient_member_id: Type.Optional(Type.String()),
		reply_to_message_id: Type.Optional(Type.String()),
		priority: Type.Optional(Type.String()),
	}, { additionalProperties: false }));
	register("inbox", "Read this member's unread messages and private notices, oldest first. Follow after_sequence for entries withheld by the result budget; optional channel_id excludes notices. Reading never acknowledges. An item with complete:true already contains its whole body: skip message for it and use message only for incomplete items. After replying or taking the action that handles one or more items, batch-acknowledge exactly those handled IDs in the same model response. Never acknowledge unhandled work.", Type.Object(mailboxPage, { additionalProperties: false }));
	register("message", "Read one full message or this member's private notice by ID, with current read state. Whole content is returned even above a later-lowered result budget, marked oversized. Reading never acknowledges.", Type.Object({ id: Type.String() }, { additionalProperties: false }));
	register("send", "Send text to explicit Teamup recipients. Returns when the server durably admits it, not when recipients read or act. Offline and paused recipients keep unread entries. priority defaults to normal; urgent requests a separate best-effort wake-up, while low waits for another wake/read or its due reminder. Reuse the exact idempotency_key and content after an uncertain response. Success is silent; only a definite closing produces a private notice.", Type.Object(sendFields, { additionalProperties: false }));
	register("acknowledge", "Batch-acknowledge message or private-notice IDs after handling them, in the same model response as the reply or action that handled them. Never acknowledge unhandled work, a page cursor, skipped entry or sequence range. Reading never acknowledges. Repeating IDs preserves the first acknowledgment; closed and not_found are explicit outcomes, not acknowledgments.", Type.Object({ ids: Type.Array(Type.String(), { minItems: 1, maxItems: 100 }) }, { additionalProperties: false }));
	register("leave", "Permanently leave Teamup as this membership. Lost responses are unconfirmed.", Type.Object({idempotency_key:Type.String({pattern:"^[A-Za-z0-9._~-]{1,128}$"})}, {additionalProperties:false}));

	pi.on("session_start", async (_event, ctx) => {
		if (connection) await connection.close();
		const sessionID = ctx.sessionManager.getSessionId();
		const executable = process.env.TEAMUP_PI_TEAMUP_BINARY ?? "";
		if (!SESSION_ID.test(sessionID) || !path.isAbsolute(executable)) throw new Error("Teamup Pi extension requires an exact session ID and absolute Teamup executable");
		let membership = memberships.get(sessionID);
		if (!membership) { membership = { generation: 0 }; memberships.set(sessionID, membership); }
		const next = new TeamupConnection(pi, executable, ctx.cwd, sessionID, membership);
		await next.start(sessionID, ctx.isIdle() ? "idle" : "busy");
		connection = next;
	});

	pi.on("agent_start", async () => { connection?.publishStatus("busy"); });
	pi.on("agent_end", async () => { connection?.publishStatus("idle"); });

	pi.on("session_shutdown", async () => {
		const active = connection;
		connection = undefined;
		if (active) await active.close();
	});
}
