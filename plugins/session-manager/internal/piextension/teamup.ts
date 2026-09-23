import { spawn, type ChildProcessWithoutNullStreams } from "node:child_process";
import { once } from "node:events";
import path from "node:path";
import { Type, type TSchema } from "@earendil-works/pi-ai";
import { defineTool, type ExtensionAPI } from "@earendil-works/pi-coding-agent";

const MAXIMUM_INPUT = 1 << 20;
const MAXIMUM_FRAME = 25 << 20;
const SESSION_ID = /^[0-9a-f]{8}-[0-9a-f]{4}-[1-8][0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

type Frame = {
	kind: string;
	id?: number;
	method?: string;
	input?: unknown;
	result?: unknown;
	error?: string;
	delivery_id?: string;
	text?: string;
	outcome?: "succeeded" | "failed" | "outcome_unknown";
	code?: string;
	summary?: string;
	member_id?: string;
	native_subject?: string;
};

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

	constructor(private readonly pi: ExtensionAPI, executable: string, cwd: string, sessionID: string) {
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
	}

	async start(sessionID: string): Promise<string> {
		const timer = setTimeout(() => this.readyReject(new Error("Teamup connector readiness timed out")), 10_000);
		try {
			const frame = await this.ready;
			if (frame.native_subject !== sessionID || typeof frame.member_id !== "string" || frame.member_id.length === 0) {
				throw new Error("Teamup connector returned mismatched Pi identity evidence");
			}
			this.write({ kind: "delivery_enable" });
			return frame.member_id;
		} finally {
			clearTimeout(timer);
		}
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
		if (this.buffer.length > MAXIMUM_FRAME) return this.fail(new Error("Teamup connector frame exceeds limit"));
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
		if (!Number.isSafeInteger(frame.id) || (frame.id ?? 0) <= 0 || typeof frame.delivery_id !== "string" || typeof frame.text !== "string" || frame.text.length === 0) {
			return this.fail(new Error("Teamup connector returned an invalid delivery request"));
		}
		const deliverAs = frame.method === "pi/follow-up" ? "followUp" : frame.method === "pi/steer-queued" ? "steer" : undefined;
		if (!deliverAs) return this.fail(new Error("Teamup connector selected an unsupported Pi delivery method"));
		try {
			this.pi.sendUserMessage(frame.text, { deliverAs, expandPromptTemplates: false });
			this.write({ kind: "delivery_response", id: frame.id, delivery_id: frame.delivery_id, outcome: "succeeded", code: "native_message_queued" });
		} catch (error) {
			const summary = error instanceof Error && error.message ? error.message.slice(0, 512) : "Pi rejected the native message before queueing it.";
			this.write({ kind: "delivery_response", id: frame.id, delivery_id: frame.delivery_id, outcome: "failed", code: "native_message_rejected", summary });
		}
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
const delivery = Type.Object({
	method_id: Type.String({ minLength: 1, maxLength: 128 }),
	contract_version: Type.Integer({ minimum: 1 }),
	arguments: Type.Object({}, { additionalProperties: false }),
}, { additionalProperties: false });
const sendFields = {
	idempotency_key: Type.String({ minLength: 1, maxLength: 128 }),
	channel_id: Type.String({ minLength: 1, maxLength: 128 }),
	recipient_member_ids: Type.Array(Type.String({ minLength: 1, maxLength: 128 }), { minItems: 1, maxItems: 64 }),
	text: Type.String({ minLength: 1, maxLength: MAXIMUM_INPUT }),
	format: Type.Optional(Type.Union([Type.Literal("text/plain"), Type.Literal("text/markdown")])),
	importance: Type.Optional(Type.Union([Type.Literal("low"), Type.Literal("normal"), Type.Literal("high"), Type.Literal("critical")])),
	correlation_id: Type.Optional(Type.String({ maxLength: 128 })),
	allow_offline_agent: Type.Optional(Type.Boolean()),
	delivery: Type.Optional(delivery),
};

export default function teamup(pi: ExtensionAPI) {
	let connection: TeamupConnection | undefined;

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
				return { content: [{ type: "text", text: JSON.stringify(result) }], details: result };
			},
		}));
	};

	register("status", "Attach this exact Pi session and report its Teamup identity and context.", empty);
	register("read_instructions", "Read current Teamup channel instructions.", empty);
	register("room_snapshot", "Read current Teamup members, channels, cohorts, instructions, presence, and inbox cursor.", empty);
	register("history", "Read bounded Teamup room history.", Type.Object({ ...page,
		channel_id: Type.Optional(Type.String()), sender_member_id: Type.Optional(Type.String()), recipient_member_id: Type.Optional(Type.String()),
		reply_to_message_id: Type.Optional(Type.String()), importance: Type.Optional(Type.String()),
	}, { additionalProperties: false }));
	register("inbox", "Read messages explicitly addressed to this member.", Type.Object(page, { additionalProperties: false }));
	register("send", "Send a Teamup message with explicit channel, recipients, and optional native delivery.", Type.Object(sendFields, { additionalProperties: false }));
	register("reply", "Reply to a Teamup message with explicit channel and recipients.", Type.Object({ message_id: Type.String({ minLength: 1, maxLength: 128 }), ...sendFields }, { additionalProperties: false }));
	register("acknowledge", "Advance this member's addressed-inbox cursor.", Type.Object({ through_sequence: Type.Integer({ minimum: 0 }) }, { additionalProperties: false }));

	pi.on("session_start", async (_event, ctx) => {
		if (connection) await connection.close();
		const sessionID = ctx.sessionManager.getSessionId();
		const executable = process.env.TEAMUP_PI_TEAMUP_BINARY ?? "";
		if (!SESSION_ID.test(sessionID) || !path.isAbsolute(executable)) throw new Error("Teamup Pi extension requires an exact session ID and absolute Teamup executable");
		const next = new TeamupConnection(pi, executable, ctx.cwd, sessionID);
		await next.start(sessionID);
		connection = next;
	});

	pi.on("session_shutdown", async () => {
		const active = connection;
		connection = undefined;
		if (active) await active.close();
	});
}
